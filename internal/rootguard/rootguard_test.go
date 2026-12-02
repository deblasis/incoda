package rootguard

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/textsafe"
	"github.com/deblasis/incoda/internal/tripwire"
)

func rootsStub(roots ...string) func() ([]string, []string, error) {
	return func() ([]string, []string, error) { return roots, nil, nil }
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func chtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func writeAt(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	chtime(t, path, at)
}

func TestGuardReportsNewChildOnly(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "Users"))
	g := newGuard(tripwire.RootGuard{Enabled: true, Allow: []string{"build"}}, "windows", rootsStub(root))
	mkdir(t, filepath.Join(root, "tmp"))
	mkdir(t, filepath.Join(root, "build"))

	var b strings.Builder
	g.Check(&b)
	out := b.String()
	if !strings.Contains(out, textsafe.Escape(filepath.Join(root, "tmp"))) {
		t.Fatalf("new child not reported:\n%s", out)
	}
	if !strings.Contains(out, "appeared during this run's window; creator not identified") {
		t.Fatalf("stray line does not state the window:\n%s", out)
	}
	if strings.Contains(out, textsafe.Escape(filepath.Join(root, "build"))) {
		t.Fatalf("allow-listed child reported:\n%s", out)
	}
	if strings.Contains(out, textsafe.Escape(filepath.Join(root, "Users"))) {
		t.Fatalf("pre-existing child reported:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "tmp")); err != nil {
		t.Fatalf("report removed the stray: %v", err)
	}
}

func TestGuardNeverDeletesEvenWithOldTimestamps(t *testing.T) {
	root := t.TempDir()
	g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", rootsStub(root))
	dir := filepath.Join(root, "tmp")
	mkdir(t, dir)
	old := time.Now().Add(-48 * time.Hour)
	writeAt(t, filepath.Join(dir, "file"), old)
	chtime(t, dir, old)

	var b strings.Builder
	g.Check(&b)
	if !strings.Contains(b.String(), textsafe.Escape(dir)) {
		t.Fatalf("new child not reported:\n%s", b.String())
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("report deleted the stray: %v", err)
	}
}

func TestGuardSnapshotFoldsCase(t *testing.T) {
	tests := []struct {
		name string
		from string
		to   string
	}{
		{"lower to upper", "tmp", "TMP"},
		{"upper to lower", "TMP", "tmp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			mkdir(t, filepath.Join(root, tt.from))
			g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", rootsStub(root))
			mid := filepath.Join(root, "rename-mid")
			if err := os.Rename(filepath.Join(root, tt.from), mid); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(mid, filepath.Join(root, tt.to)); err != nil {
				t.Fatal(err)
			}

			var b strings.Builder
			g.Check(&b)
			if strings.Contains(b.String(), "stray") {
				t.Fatalf("case-only rename reported as stray:\n%s", b.String())
			}
		})
	}
}

func TestGuardAllowFoldsCase(t *testing.T) {
	tests := []struct {
		name  string
		allow string
		child string
	}{
		{"upper allow hides lower", "TMP", "tmp"},
		{"lower allow hides upper", "tmp", "TMP"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			g := newGuard(tripwire.RootGuard{Enabled: true, Allow: []string{tt.allow}}, "windows", rootsStub(root))
			mkdir(t, filepath.Join(root, tt.child))

			var b strings.Builder
			g.Check(&b)
			if strings.Contains(b.String(), "stray") {
				t.Fatalf("allow %q did not hide %q:\n%s", tt.allow, tt.child, b.String())
			}
		})
	}
}

func TestGuardLateRootWarnedNotRead(t *testing.T) {
	root := t.TempDir()
	late := filepath.Join(t.TempDir(), "late")
	calls := 0
	roots := func() ([]string, []string, error) {
		calls++
		if calls == 1 {
			return []string{root}, nil, nil
		}
		return []string{root, late}, nil, nil
	}
	g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", roots)
	mkdir(t, filepath.Join(root, "tmp"))

	var b strings.Builder
	g.Check(&b)
	out := b.String()
	if !strings.Contains(out, textsafe.Escape(filepath.Join(root, "tmp"))) {
		t.Fatalf("stray not reported:\n%s", out)
	}
	if !strings.Contains(out, textsafe.Escape(late)+" appeared after the snapshot; not watched") {
		t.Fatalf("late root not warned:\n%s", out)
	}
	if strings.Contains(out, "cannot read "+textsafe.Escape(late)) {
		t.Fatalf("late root was read:\n%s", out)
	}
	if calls != 2 {
		t.Fatalf("roots called %d times, want 2", calls)
	}
}

func TestGuardRootNotes(t *testing.T) {
	t.Run("enumeration once", func(t *testing.T) {
		g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", func() ([]string, []string, error) {
			return nil, nil, errors.New("no drives")
		})
		if g == nil {
			t.Fatal("enumeration error returned a nil guard")
		}
		var b strings.Builder
		g.Check(&b)
		if got := strings.Count(b.String(), "cannot enumerate drive roots"); got != 1 {
			t.Fatalf("enumeration note printed %d times, want 1:\n%s", got, b.String())
		}
	})
	t.Run("volume note", func(t *testing.T) {
		note := "root guard: cannot identify volume for R:; not watched"
		g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", func() ([]string, []string, error) {
			return nil, []string{note}, nil
		})
		var b strings.Builder
		g.Check(&b)
		if got := strings.Count(b.String(), note); got != 1 {
			t.Fatalf("volume note printed %d times, want 1:\n%s", got, b.String())
		}
	})
	t.Run("candidates merge notes", func(t *testing.T) {
		root := t.TempDir()
		old := fixedRootsHook
		fixedRootsHook = func() ([]string, error) { return []string{root}, nil }
		fixedRootsNotesHook = func() []string { return []string{"cannot identify volume for R:"} }
		t.Cleanup(func() { fixedRootsHook = old; fixedRootsNotesHook = nil })
		_, err := Candidates()
		var se *ScanError
		if !errors.As(err, &se) || len(se.Notes) != 1 {
			t.Fatalf("Candidates error = %v, want one merged note", err)
		}
	})
	t.Run("unreadable at snapshot", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", rootsStub(missing))
		var b strings.Builder
		g.Check(&b)
		if !strings.Contains(b.String(), "cannot read "+textsafe.Escape(missing)) || !strings.Contains(b.String(), "not watched") {
			t.Fatalf("missing snapshot read note:\n%s", b.String())
		}
	})
	t.Run("root became unreadable", func(t *testing.T) {
		root := t.TempDir()
		g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", rootsStub(root))
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		g.Check(&b)
		if !strings.Contains(b.String(), "cannot read "+textsafe.Escape(root)) || !strings.Contains(b.String(), "not watched") {
			t.Fatalf("missing check read note:\n%s", b.String())
		}
	})
}

func TestGuardInertOnOtherPlatforms(t *testing.T) {
	called := false
	g := newGuard(tripwire.RootGuard{Enabled: true}, "linux", func() ([]string, []string, error) {
		called = true
		return nil, nil, nil
	})
	if g != nil || called {
		t.Fatalf("got %v, called %v; want inert", g, called)
	}
	var nilGuard *Guard
	nilGuard.Check(io.Discard)
}

func TestGuardDisabledInert(t *testing.T) {
	called := false
	g := newGuard(tripwire.RootGuard{}, "windows", func() ([]string, []string, error) {
		called = true
		return nil, nil, nil
	})
	if g != nil || called {
		t.Fatalf("got %v, called %v; want inert", g, called)
	}
}

func TestGuardEscapesPath(t *testing.T) {
	root := t.TempDir()
	g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", rootsStub(root))
	name := "tmp\u202Eevil"
	mkdir(t, filepath.Join(root, name))

	var b strings.Builder
	g.Check(&b)
	out := b.String()
	if !strings.Contains(out, `\u{202E}`) {
		t.Fatalf("bidi override not escaped:\n%q", out)
	}
	if strings.Contains(out, "\u202E") {
		t.Fatalf("raw bidi override reached the output:\n%q", out)
	}
}

func TestCandidatesUsesFixedRootsHook(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "tmp"))
	mkdir(t, filepath.Join(root, "projects"))
	saved := fixedRootsHook
	fixedRootsHook = func() ([]string, error) { return []string{root}, nil }
	defer func() { fixedRootsHook = saved }()

	got, err := Candidates()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "tmp" {
		t.Fatalf("candidates = %+v", got)
	}
}

func TestLooksStray(t *testing.T) {
	yes := []string{"tmp", "TMP", "mnt", "home", "usr", "var", "opt", "etc", "proc", "dev", "sys", "c", "D"}
	for _, name := range yes {
		if !LooksStray(name) {
			t.Fatalf("%q should look like a stray", name)
		}
	}
	no := []string{"", "projects", "tmp2", "ab", "Users", "Temp", "build", "\u00e9", ".."}
	for _, name := range no {
		if LooksStray(name) {
			t.Fatalf("%q should not look like a stray", name)
		}
	}
}

func TestScanListsLookalikesOnly(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"tmp", "mnt", "home", "usr", "var", "opt", "etc", "proc", "dev", "sys", "c", "D", "projects", "ab", "tmp2"} {
		mkdir(t, filepath.Join(root, name))
	}
	got, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 12 {
		t.Fatalf("got %d candidates: %+v", len(got), got)
	}
	for _, c := range got {
		if !LooksStray(c.Name) || c.Root != root {
			t.Fatalf("unexpected candidate %+v", c)
		}
	}
}

func TestScanKeepsReadableRoots(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "tmp"))
	missing := filepath.Join(t.TempDir(), "missing")
	got, err := Scan([]string{root, missing})
	if len(got) != 1 || got[0].Name != "tmp" {
		t.Fatalf("candidates = %+v", got)
	}
	var se *ScanError
	if !errors.As(err, &se) {
		t.Fatalf("error %T, want *ScanError: %v", err, err)
	}
	if se.Attempted != 2 || se.Failed != 1 {
		t.Fatalf("scan error = %+v", se)
	}

	got, err = Scan([]string{missing})
	if len(got) != 0 || !errors.As(err, &se) || se.Failed != se.Attempted {
		t.Fatalf("all-failed scan: %+v, %v", got, err)
	}
}

func TestScanKeepsUninspectableCandidate(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdir(t, dir)
	saved := inspectPath
	inspectPath = func(path string) (Candidate, error) {
		if path == dir {
			return Candidate{}, errors.New("measure failed")
		}
		return inspect(path)
	}
	defer func() { inspectPath = saved }()

	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || !cands[0].Unreadable || !strings.Contains(cands[0].Error, "measure failed") {
		t.Fatalf("uninspectable candidate = %+v", cands)
	}
	if !cands[0].Dir {
		t.Fatal("uninspectable directory reported dir=false")
	}
}

func TestWalkCapCountsDirectories(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdir(t, dir)
	now := time.Now().Add(72 * time.Hour)
	old := now.Add(-48 * time.Hour)
	for i := range 6 {
		mkdir(t, filepath.Join(dir, "sub-"+string(rune('a'+i))))
	}
	chtime(t, dir, old)

	saved := walkFileCap
	walkFileCap = 3
	defer func() { walkFileCap = saved }()

	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || !cands[0].Truncated || cands[0].Files != 0 {
		t.Fatalf("directories-only candidate = %+v", cands)
	}
}

// A forged candidate whose Name is a stray but whose Path points at a
// non-stray sibling must not be removed.

// A path that stops being measurable between scan and sweep is skipped
// visibly, never removed with stale counts.

// A candidate with an unmeasured entry, or with no identity at all, is not
// removable even when its re-inspection succeeds.

// A candidate unreadable at scan but measurable at sweep is removed with
// fresh state: the stale error and unreadable flag are gone.

// A snapshot enumeration failure is named as such; the roots found at check
// time are not claimed to have appeared.
func TestGuardNamesSnapshotEnumerationFailure(t *testing.T) {
	root := t.TempDir()
	calls := 0
	g := newGuard(tripwire.RootGuard{Enabled: true}, "windows", func() ([]string, []string, error) {
		calls++
		if calls == 1 {
			return nil, nil, errors.New("no drives")
		}
		return []string{root}, nil, nil
	})
	var b strings.Builder
	g.Check(&b)
	if !strings.Contains(b.String(), "at the snapshot") {
		t.Fatalf("snapshot failure not named:\n%s", b.String())
	}
	if strings.Contains(b.String(), "appeared after the snapshot") {
		t.Fatalf("snapshot failure reported as late roots:\n%s", b.String())
	}
}

// Scan returns candidates ordered by path across roots, not in root order.
func TestScanOrdersCandidates(t *testing.T) {
	base := t.TempDir()
	early, late := filepath.Join(base, "r1"), filepath.Join(base, "r2")
	mkdir(t, early)
	mkdir(t, late)
	old := time.Now().Add(-48 * time.Hour)
	writeAt(t, filepath.Join(early, "z"), old)
	writeAt(t, filepath.Join(late, "a"), old)
	cands, err := Scan([]string{late, early})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 2 || cands[0].Path != filepath.Join(early, "z") || cands[1].Path != filepath.Join(late, "a") {
		t.Fatalf("candidates = %+v, want early/z then late/a", cands)
	}
}

// The cap bounds entries: exactly the cap measures, one more truncates.
func TestWalkCapBoundary(t *testing.T) {
	old := walkFileCap
	walkFileCap = 2
	defer func() { walkFileCap = old }()
	timeAt := time.Now().Add(-48 * time.Hour)
	exact := t.TempDir()
	mkdir(t, filepath.Join(exact, "tmp"))
	for _, n := range []string{"a", "b"} {
		writeAt(t, filepath.Join(exact, "tmp", n), timeAt)
	}
	c, err := inspect(filepath.Join(exact, "tmp"))
	if err != nil || c.Truncated {
		t.Fatalf("exact cap: %+v, %v; want measured", c, err)
	}
	over := t.TempDir()
	mkdir(t, filepath.Join(over, "tmp"))
	for _, n := range []string{"a", "b", "c"} {
		writeAt(t, filepath.Join(over, "tmp", n), timeAt)
	}
	c, err = inspect(filepath.Join(over, "tmp"))
	if err != nil || !c.Truncated {
		t.Fatalf("over cap: %+v, %v; want truncated", c, err)
	}
}
