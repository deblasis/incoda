// Package rootguard watches the direct children of the fixed drive roots on
// Windows. A run snapshots the names before it takes a lane, compares them
// after the command returns, and reports the names that appeared. The
// standalone command lists and sweeps lookalike children without the
// manifest.
package rootguard

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/textsafe"
	"github.com/deblasis/incoda/internal/tripwire"
)

// DefaultMaxAge is how old a root-strays candidate must be before --sweep
// --yes removes it, and the default for --older-than.
const DefaultMaxAge = 24 * time.Hour

// defaultWalkFileCap bounds the tree walk. A larger candidate is reported
// with Truncated set and is never swept.
const defaultWalkFileCap = 100_000

// walkFileCap is the bound inspect applies. Tests lower it.
var walkFileCap = defaultWalkFileCap

// inspectPath is the measurement seam. Tests replace it to force an
// uninspectable candidate.
var inspectPath = inspect

// fixedRootsHook is the test hook: a test points it at t.TempDir roots so
// no test enumerates or reads a real drive. Production leaves it nil.
var fixedRootsHook func() ([]string, error)

// fixedRootsNotesHook lets a test attach the volume notes the production
// enumeration would report, so the Candidates merge path is observed.
var fixedRootsNotesHook func() []string

// FixedRootsForTest replaces the root enumeration for tests in other
// packages and returns the previous function. The cli package uses it so a
// test that builds the real guard can never enumerate a real drive.
func FixedRootsForTest(fn func() ([]string, error)) func() {
	old := fixedRootsHook
	fixedRootsHook = fn
	return func() { fixedRootsHook = old }
}

// SetWalkFileCapForTest lowers the walk bound for tests in other packages
// and returns a restore. The cli tests use it to build a real truncated
// candidate without a hundred thousand files.
func SetWalkFileCapForTest(n int) func() {
	old := walkFileCap
	walkFileCap = n
	return func() { walkFileCap = old }
}

// fixedRoots returns the roots the guard watches. Tests use the hook; the
// production path also carries notes for drives it could not identify.
func fixedRoots() ([]string, error) {
	roots, _, err := fixedRootsAll()
	return roots, err
}

// fixedRootsAll returns the roots and human notes for fixed drives whose
// volume could not be identified.
func fixedRootsAll() ([]string, []string, error) {
	if fixedRootsHook != nil {
		roots, err := fixedRootsHook()
		var notes []string
		if fixedRootsNotesHook != nil {
			notes = fixedRootsNotesHook()
		}
		return roots, notes, err
	}
	return fixedRootsOS()
}

// Candidate is one direct child of a drive root.
type Candidate struct {
	Root        string    `json:"root"`
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	Dir         bool      `json:"dir"`
	Size        int64     `json:"size"`
	Files       int       `json:"files"`
	Newest      time.Time `json:"newest"`
	Removed     bool      `json:"removed"`
	WouldRemove bool      `json:"would_remove"`
	Truncated   bool      `json:"truncated,omitempty"`
	Unreadable  bool      `json:"unreadable,omitempty"`
	Skipped     int       `json:"skipped,omitempty"`
	Error       string    `json:"error,omitempty"`
}

// ScanError reports roots that could not be read. Callers keep the
// candidates from the roots that were readable; Failed == Attempted means no
// root could be read.
type ScanError struct {
	Attempted int
	Failed    int
	Errs      []error
	Notes     []string
}

func (e *ScanError) Error() string {
	parts := make([]string, 0, len(e.Errs)+len(e.Notes))
	for _, err := range e.Errs {
		parts = append(parts, err.Error())
	}
	parts = append(parts, e.Notes...)
	return strings.Join(parts, "; ")
}

func (e *ScanError) Unwrap() []error { return e.Errs }

// Guard is a pre-lane snapshot of the direct children of the fixed roots.
// A nil Guard is inert. Check only reports; it never removes anything.
type Guard struct {
	allow  map[string]bool
	before map[string]map[string]bool
	seen   map[string]bool
	notes  []string
	roots  func() ([]string, []string, error)
	// snapshotErr records an enumeration failure at New. Without a
	// snapshot every root would look new at Check, so Check names the
	// failure instead of claiming the roots appeared.
	snapshotErr error
}

// New snapshots the fixed roots for the current platform. It returns a nil
// Guard when the table is disabled or the platform is not Windows. An
// enumeration or per-root read failure becomes a note printed by Check, so a
// flaky drive does not block a run.
func New(cfg tripwire.RootGuard) *Guard {
	return newGuard(cfg, runtime.GOOS, fixedRootsAll)
}

// newGuard is New with the platform and enumeration injected. Tests pass a
// temporary directory as a root; nothing here touches a real drive.
func newGuard(cfg tripwire.RootGuard, goos string, roots func() ([]string, []string, error)) *Guard {
	if !cfg.Enabled || goos != "windows" {
		return nil
	}
	g := &Guard{
		allow:  make(map[string]bool, len(cfg.Allow)),
		before: make(map[string]map[string]bool),
		seen:   make(map[string]bool),
		roots:  roots,
	}
	for _, a := range cfg.Allow {
		g.allow[foldName(a)] = true
	}
	rs, notes, err := roots()
	if err != nil {
		g.snapshotErr = err
		return g
	}
	g.notes = append(g.notes, notes...)
	for _, root := range rs {
		g.seen[root] = true
		names, err := childNames(root)
		if err != nil {
			g.notes = append(g.notes, fmt.Sprintf("root guard: cannot read %s: %s; not watched", textsafe.Escape(root), textsafe.Escape(err.Error())))
			continue
		}
		g.before[root] = names
	}
	return g
}

// Check compares the roots with the snapshot and prints one line per stray.
// It also warns about roots that were not in the snapshot, roots that cannot
// be read, and roots the snapshot could not read. Nothing is removed.
func (g *Guard) Check(w io.Writer) {
	if g == nil {
		return
	}
	for _, note := range g.notes {
		fmt.Fprintf(w, "incoda: %s\n", note)
	}
	if g.snapshotErr != nil {
		fmt.Fprintf(w, "incoda: root guard: cannot enumerate drive roots at the snapshot: %s; not watched\n", textsafe.Escape(g.snapshotErr.Error()))
	} else if g.roots != nil {
		rs, notes, err := g.roots()
		if err != nil {
			fmt.Fprintf(w, "incoda: root guard: cannot enumerate drive roots: %s; not watched\n", textsafe.Escape(err.Error()))
		} else {
			known := make(map[string]bool, len(g.notes))
			for _, note := range g.notes {
				known[note] = true
			}
			for _, note := range notes {
				if !known[note] {
					fmt.Fprintf(w, "incoda: %s\n", note)
				}
			}
			for _, root := range rs {
				if !g.seen[root] {
					fmt.Fprintf(w, "incoda: root guard: %s appeared after the snapshot; not watched\n", textsafe.Escape(root))
				}
			}
		}
	}
	for _, root := range sortedRoots(g.before) {
		before := g.before[root]
		entries, err := os.ReadDir(root)
		if err != nil {
			fmt.Fprintf(w, "incoda: root guard: cannot read %s: %s; not watched\n", textsafe.Escape(root), textsafe.Escape(err.Error()))
			continue
		}
		for _, e := range entries {
			folded := foldName(e.Name())
			if before[folded] || g.allow[folded] {
				continue
			}
			path := filepath.Join(root, e.Name())
			fmt.Fprintf(w, "incoda: root guard: stray %s (appeared during this run's window; creator not identified; add the name to [root_guard].allow or remove it)\n", textsafe.Escape(path))
		}
	}
}

// Candidates lists the direct children of the fixed roots that look like
// strays. It reads only; nothing is changed. An enumeration failure is a
// *ScanError with every attempted root failed.
func Candidates() ([]Candidate, error) {
	roots, notes, err := fixedRootsAll()
	if err != nil {
		return nil, &ScanError{
			Attempted: 1,
			Failed:    1,
			Errs:      []error{fmt.Errorf("cannot enumerate drive roots: %s", textsafe.Escape(err.Error()))},
			Notes:     notes,
		}
	}
	cands, scanErr := Scan(roots)
	if len(notes) == 0 {
		return cands, scanErr
	}
	var se *ScanError
	if errors.As(scanErr, &se) {
		se.Notes = append(se.Notes, notes...)
		return cands, se
	}
	return cands, &ScanError{Attempted: len(roots), Notes: notes}
}

// Scan lists the lookalike direct children of roots. A root that cannot be
// read is left out and reported in a *ScanError; the other roots still
// contribute their candidates. A walk that reaches walkFileCap sets
// Truncated and keeps the counts gathered so far.
func Scan(roots []string) ([]Candidate, error) {
	var out []Candidate
	var errs []error
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot read %s: %s", textsafe.Escape(root), textsafe.Escape(err.Error())))
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !LooksStray(name) {
				continue
			}
			full := filepath.Join(root, name)
			c, err := inspectPath(full)
			if err != nil {
				c = Candidate{Root: root, Name: name, Path: full, Unreadable: true, Error: err.Error()}
				if fi, statErr := os.Lstat(full); statErr == nil {
					c.Dir = fi.IsDir()
				}
				out = append(out, c)
				continue
			}
			c.Root = root
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if len(errs) > 0 {
		return out, &ScanError{Attempted: len(roots), Failed: len(errs), Errs: errs}
	}
	return out, nil
}

// SweepResult is what a sweep did: the entries it removed, and the entries
// it did not remove because they could not be measured or renamed.
type SweepResult struct {
	Removed []Candidate
	Skipped []Candidate
}

// Sweep removes the candidates whose newest file and directory timestamps
// are at least olderThan old. A candidate must still be a direct child of
// its root with a stray name, and it is inspected again immediately before
// removal. A truncated or uninspectable candidate is never removed. Removal
// first renames the entry to a sibling `<name>.incoda-sweep-<pid>`; that
// rename is atomic, so a failed purge cannot leave a half-deleted tree under
// the stray's original name.
func Sweep(cands []Candidate, olderThan time.Duration, now time.Time) (SweepResult, error) {
	var res SweepResult
	var errs []error
	for _, c := range cands {
		info, ok, _ := removable(c, olderThan, now)
		info.Root, info.Name = c.Root, c.Name
		if !ok {
			if info.Unreadable || info.Error != "" || info.Truncated {
				res.Skipped = append(res.Skipped, info)
			}
			continue
		}
		moved := fmt.Sprintf("%s.incoda-sweep-%d", c.Path, os.Getpid())
		if err := os.Rename(c.Path, moved); err != nil {
			c.Error = fmt.Sprintf("rename to %s: %v", moved, err)
			res.Skipped = append(res.Skipped, c)
			errs = append(errs, fmt.Errorf("%s: %w", textsafe.Escape(c.Path), err))
			continue
		}
		if afterRename != nil {
			afterRename(moved)
		}
		c = info
		c.Removed = true
		c.Size, c.Files, c.Newest = info.Size, info.Files, info.Newest
		if err := os.RemoveAll(moved); err != nil {
			c.Error = fmt.Sprintf("removal incomplete at %s: %v", moved, err)
			errs = append(errs, fmt.Errorf("%s: %w", textsafe.Escape(moved), err))
		}
		res.Removed = append(res.Removed, c)
	}
	return res, errors.Join(errs...)
}

// afterRename runs between the atomic rename and the purge. Tests use it to
// hold a file open the way another program would during a real sweep.
var afterRename func(moved string)

// RemovableDetail is Removable with the fresh inspection: the returned
// candidate reflects what a sweep would decide on now, so a caller can clear
// a scan-time error that no longer applies.
func RemovableDetail(c Candidate, olderThan time.Duration, now time.Time) (Candidate, bool) {
	info, ok, _ := removable(c, olderThan, now)
	return info, ok
}

// Removable reports whether Sweep would remove c at now. It re-inspects the
// path, and a truncated candidate is not removable.
func Removable(c Candidate, olderThan time.Duration, now time.Time) bool {
	_, ok, _ := removable(c, olderThan, now)
	return ok
}

func removable(c Candidate, olderThan time.Duration, now time.Time) (Candidate, bool, string) {
	if c.Root == "" || c.Name == "" || c.Path == "" {
		return c, false, "not a direct child"
	}
	if filepath.Base(c.Path) != c.Name || !sameDir(filepath.Dir(c.Path), c.Root) {
		return c, false, "not a direct child"
	}
	if !LooksStray(c.Name) {
		return c, false, "not a stray name"
	}
	info, err := inspectPath(c.Path)
	if err != nil {
		c.Unreadable = true
		c.Error = err.Error()
		return c, false, "cannot measure"
	}
	if info.Truncated {
		return info, false, "too large to verify"
	}
	if info.Unreadable || info.Skipped > 0 {
		return info, false, "cannot measure every entry"
	}
	if !oldEnough(c.Path, info.Newest, now, olderThan) {
		return info, false, "younger than threshold"
	}
	return info, true, ""
}

// LooksStray is the name rule the inventories used: one ASCII letter, or a
// directory name that Unix tooling resolves against a drive root by mistake.
func LooksStray(name string) bool {
	switch foldName(name) {
	case "tmp", "mnt", "home", "usr", "var", "opt", "etc", "proc", "dev", "sys":
		return true
	}
	if len(name) != 1 {
		return false
	}
	c := name[0]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// foldName folds the names Windows already compares without case.
func foldName(s string) string { return strings.ToLower(s) }

func sameDir(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func sortedRoots(m map[string]map[string]bool) []string {
	out := make([]string, 0, len(m))
	for root := range m {
		out = append(out, root)
	}
	sort.Strings(out)
	return out
}

// oldEnough reports whether a candidate may be removed: the newest file is
// at least age old, a directory's own modification time is too, and, when
// the platform reports one, a directory's creation time is too. The creation
// check keeps a directory made moments ago even if its timestamps were
// preserved from elsewhere.
func oldEnough(path string, newest, now time.Time, age time.Duration) bool {
	if now.Sub(newest) < age {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if fi.IsDir() {
		if now.Sub(fi.ModTime()) < age {
			return false
		}
		if created, ok := creationTime(fi); ok && now.Sub(created) < age {
			return false
		}
	}
	return true
}

// childNames returns the case-folded names of the direct children of root.
func childNames(root string) (map[string]bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		names[foldName(e.Name())] = true
	}
	return names, nil
}

// inspect measures one direct child. Size and Files cover the subtree up to
// walkFileCap; Truncated records that the walk stopped there. Newest is the
// newest file in the subtree; a directory with no files uses its own
// modification time.
func inspect(path string) (Candidate, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return Candidate{}, err
	}
	c := Candidate{Name: fi.Name(), Path: path, Dir: fi.IsDir()}
	if !c.Dir {
		c.Size = fi.Size()
		c.Files = 1
		c.Newest = fi.ModTime()
		return c, nil
	}
	dirTime := fi.ModTime()
	visited := 0
	walk(path, &c, &visited)
	if c.Files == 0 {
		c.Newest = dirTime
	}
	if c.Skipped > 0 {
		c.Unreadable = true
	}
	return c, nil
}

// walk measures the subtree under dir into c. It stops at walkFileCap and
// marks the candidate Truncated. An entry it cannot stat or read, such as a
// trailing-dot name, is counted in Skipped and named in Error: it may be
// newer than anything measured, so the candidate is never swept. The
// measurements gathered before it are kept.
func walk(dir string, c *Candidate, visited *int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		c.Skipped++
		c.noteUnmeasured(dir, err)
		return
	}
	for _, e := range entries {
		if c.Truncated {
			return
		}
		*visited++
		if *visited > walkFileCap {
			c.Truncated = true
			return
		}
		full := filepath.Join(dir, e.Name())
		info, err := os.Lstat(full)
		if err != nil {
			c.Skipped++
			c.noteUnmeasured(full, err)
			continue
		}
		if info.IsDir() {
			walk(full, c, visited)
			continue
		}
		c.Files++
		c.Size += info.Size()
		if info.ModTime().After(c.Newest) {
			c.Newest = info.ModTime()
		}
	}
}

// noteUnmeasured records the first entry that could not be measured.
func (c *Candidate) noteUnmeasured(path string, err error) {
	if c.Error != "" {
		return
	}
	c.Error = fmt.Sprintf("%s: %s", textsafe.Escape(path), textsafe.Escape(err.Error()))
}
