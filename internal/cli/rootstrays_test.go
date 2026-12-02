package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/rootguard"
	"github.com/deblasis/incoda/internal/textsafe"
)

func rootStrayFixture(t *testing.T, now time.Time) (root, old, young string) {
	t.Helper()
	root = t.TempDir()
	mkdirFixture(t, filepath.Join(root, "projects"))
	old = filepath.Join(root, "tmp")
	young = filepath.Join(root, "mnt")
	mkdirFixture(t, old)
	mkdirFixture(t, young)
	oldTime := now.Add(-72 * time.Hour)
	writeFixture(t, filepath.Join(old, "file"), oldTime)
	if err := os.Chtimes(old, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(young, "file"), now)
	return root, old, young
}

func mkdirFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeFixture(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func stubCandidates(t *testing.T, cands []rootguard.Candidate, scanErr error) {
	t.Helper()
	scan, now := rootStrayScan, rootStrayNow
	t.Cleanup(func() { rootStrayScan, rootStrayNow = scan, now })
	rootStrayScan = func() ([]rootguard.Candidate, error) { return cands, scanErr }
}

func stubRootStrays(t *testing.T, roots ...string) {
	t.Helper()
	cands, err := rootguard.Scan(roots)
	if err != nil {
		t.Fatal(err)
	}
	stubCandidates(t, cands, nil)
}

func TestCmdRootStraysPlainLineFormat(t *testing.T) {
	newest := time.Date(2026, 12, 1, 10, 11, 12, 0, time.UTC)
	c := rootguard.Candidate{Root: `R:\`, Name: "tmp", Path: `R:\tmp`, Size: 7, Files: 2, Newest: newest}
	stubCandidates(t, []rootguard.Candidate{c}, nil)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays(nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	want := textsafe.Escape(c.Path) + "  size=7  files=2  newest=" + newest.Format(time.RFC3339) + "\n"
	if out.String() != want {
		t.Fatalf("line = %q, want %q", out.String(), want)
	}
}

func TestCmdRootStraysJSON(t *testing.T) {
	now := time.Now()
	root, _, _ := rootStrayFixture(t, now)
	stubRootStrays(t, root)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--json"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"removed": false`) {
		t.Fatalf("JSON does not carry removed false:\n%s", out.String())
	}
	if !strings.Contains(out.String(), `"would_remove": false`) {
		t.Fatalf("JSON does not carry would_remove false:\n%s", out.String())
	}
	var report rootStraysReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("bad JSON %q: %v", out.String(), err)
	}
	if len(report.Candidates) != 2 {
		t.Fatalf("got %d candidates: %+v", len(report.Candidates), report.Candidates)
	}
	if report.Warnings == nil {
		t.Fatal("warnings is null; want an array")
	}
	for _, c := range report.Candidates {
		if c.Size != 1 || c.Files != 1 || c.Newest.IsZero() || c.Removed || c.WouldRemove {
			t.Fatalf("candidate = %+v", c)
		}
	}
}

func TestCmdRootStraysSweepRequiresYes(t *testing.T) {
	now := time.Now().Add(72 * time.Hour)
	root, old, young := rootStrayFixture(t, now)
	stubRootStrays(t, root)
	rootStrayNow = func() time.Time { return now }

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--sweep", "--older-than", "24h"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("dry run removed the old entry: %v", err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("dry run removed the young entry: %v", err)
	}
	if !strings.Contains(out.String(), "would remove") {
		t.Fatalf("dry run does not say would remove:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "kept") {
		t.Fatalf("dry run does not say kept:\n%s", out.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, textsafe.Escape(old)) && !strings.Contains(line, "would remove") {
			t.Fatalf("old entry not marked would remove: %q", line)
		}
		if strings.Contains(line, textsafe.Escape(young)) && !strings.Contains(line, "kept") {
			t.Fatalf("young entry not marked kept: %q", line)
		}
	}
}

func TestCmdRootStraysSweepHonoursOlderThan(t *testing.T) {
	now := time.Now().Add(72 * time.Hour)
	root, old, young := rootStrayFixture(t, now)
	stubRootStrays(t, root)
	rootStrayNow = func() time.Time { return now }

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--sweep", "--yes", "--older-than", "24h"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old stray survived: %v", err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("young stray removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "projects")); err != nil {
		t.Fatalf("non-stray removed: %v", err)
	}
	if !strings.Contains(out.String(), "removed") || !strings.Contains(out.String(), "kept") {
		t.Fatalf("sweep output lacks removed/kept:\n%s", out.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, textsafe.Escape(old)) && !strings.Contains(line, "removed") {
			t.Fatalf("old entry not marked removed: %q", line)
		}
		if strings.Contains(line, textsafe.Escape(young)) && !strings.Contains(line, "kept") {
			t.Fatalf("young entry not marked kept: %q", line)
		}
	}
}

func TestCmdRootStraysOlderThanFlag(t *testing.T) {
	now := time.Now().Add(72 * time.Hour)
	strayTwoHoursOld := func(t *testing.T) (root, dir string) {
		t.Helper()
		root = t.TempDir()
		dir = filepath.Join(root, "tmp")
		mkdirFixture(t, dir)
		at := now.Add(-2 * time.Hour)
		writeFixture(t, filepath.Join(dir, "file"), at)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
		return root, dir
	}

	t.Run("one hour sweeps", func(t *testing.T) {
		root, dir := strayTwoHoursOld(t)
		stubRootStrays(t, root)
		rootStrayNow = func() time.Time { return now }
		var out, errOut bytes.Buffer
		if err := cmdRootStrays([]string{"--sweep", "--yes", "--older-than", "1h"}, &out, &errOut); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("two hour old entry survived a one hour sweep: %v", err)
		}
	})

	t.Run("24 hours keeps", func(t *testing.T) {
		root, dir := strayTwoHoursOld(t)
		stubRootStrays(t, root)
		rootStrayNow = func() time.Time { return now }
		var out, errOut bytes.Buffer
		if err := cmdRootStrays([]string{"--sweep", "--yes", "--older-than", "24h"}, &out, &errOut); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("two hour old entry removed by a 24 hour sweep: %v", err)
		}
	})
}

func TestCmdRootStraysJSONRemovedFlag(t *testing.T) {
	now := time.Now().Add(72 * time.Hour)
	root, _, _ := rootStrayFixture(t, now)
	stubRootStrays(t, root)
	rootStrayNow = func() time.Time { return now }

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--sweep", "--yes", "--older-than", "24h", "--json"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	var report rootStraysReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("bad JSON %q: %v", out.String(), err)
	}
	byName := map[string]rootguard.Candidate{}
	for _, c := range report.Candidates {
		byName[c.Name] = c
	}
	if !byName["tmp"].Removed {
		t.Fatalf("removed entry does not say removed:\n%s", out.String())
	}
	if byName["mnt"].Removed {
		t.Fatalf("kept entry says removed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), `"removed": false`) {
		t.Fatalf("kept entry omits removed false:\n%s", out.String())
	}
}

func TestCmdRootStraysReadOnlyByDefault(t *testing.T) {
	now := time.Now()
	root, old, young := rootStrayFixture(t, now)
	stubRootStrays(t, root)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays(nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("read-only run removed an old stray: %v", err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("read-only run removed a young stray: %v", err)
	}
}

func TestCmdRootStraysPartialScanWarnsAndLists(t *testing.T) {
	c := rootguard.Candidate{Root: `R:\`, Name: "tmp", Path: `R:\tmp`, Size: 1, Files: 1, Newest: time.Now()}
	scanErr := &rootguard.ScanError{
		Attempted: 2,
		Failed:    1,
		Errs:      []error{errors.New("cannot read S:\\")},
	}
	stubCandidates(t, []rootguard.Candidate{c}, scanErr)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays(nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), textsafe.Escape(c.Path)) {
		t.Fatalf("readable root's list missing:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), "cannot read S:") {
		t.Fatalf("partial warning missing:\n%s", errOut.String())
	}
}

func TestCmdRootStraysAllRootsFailed(t *testing.T) {
	scanErr := &rootguard.ScanError{
		Attempted: 1,
		Failed:    1,
		Errs:      []error{errors.New("cannot read S:\\")},
	}
	stubCandidates(t, nil, scanErr)

	var out, errOut bytes.Buffer
	err := cmdRootStrays(nil, &out, &errOut)
	var ec *exitCode
	if !errors.As(err, &ec) || ec.code != ExitState {
		t.Fatalf("error = %v, want exit %d", err, ExitState)
	}
}

func TestCmdRootStraysEscapesPath(t *testing.T) {
	c := rootguard.Candidate{Root: `R:\`, Name: "tmp\u202Eevil", Path: "R:\\tmp\u202Eevil", Size: 1, Files: 1, Newest: time.Now()}
	stubCandidates(t, []rootguard.Candidate{c}, nil)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays(nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `\u{202E}`) {
		t.Fatalf("bidi override not escaped:\n%q", out.String())
	}
	if strings.Contains(out.String(), "\u202E") {
		t.Fatalf("raw bidi override reached the output:\n%q", out.String())
	}
}

func TestCmdRootStraysTruncatedKept(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdirFixture(t, dir)
	for _, name := range []string{"a", "b", "c"} {
		mkdirFixture(t, filepath.Join(dir, name))
	}
	restore := rootguard.SetWalkFileCapForTest(2)
	t.Cleanup(restore)
	stubRootStrays(t, root)
	rootStrayNow = func() time.Time { return time.Now().Add(72 * time.Hour) }

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--sweep"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "kept (too large to verify)") {
		t.Fatalf("truncated entry not named as kept:\n%s", out.String())
	}
}

func TestCmdRootStraysJSONDryRunWouldRemove(t *testing.T) {
	now := time.Now().Add(72 * time.Hour)
	root, _, _ := rootStrayFixture(t, now)
	stubRootStrays(t, root)
	rootStrayNow = func() time.Time { return now }

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--sweep", "--json"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	var report rootStraysReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("bad JSON %q: %v", out.String(), err)
	}
	byName := map[string]rootguard.Candidate{}
	for _, c := range report.Candidates {
		byName[c.Name] = c
	}
	if !byName["tmp"].WouldRemove || byName["tmp"].Removed {
		t.Fatalf("old entry = %+v, want would_remove and not removed", byName["tmp"])
	}
	if byName["mnt"].WouldRemove || byName["mnt"].Removed {
		t.Fatalf("young entry = %+v, want neither action", byName["mnt"])
	}
}

func TestCmdRootStraysJSONWarnings(t *testing.T) {
	unread := rootguard.Candidate{
		Root: `R:\`, Name: "tmp", Path: `R:\tmp`, Unreadable: true, Error: "boom",
	}
	truncated := rootguard.Candidate{
		Root: `R:\`, Name: "mnt", Path: `R:\mnt`, Truncated: true, Files: 3, Newest: time.Now(),
	}
	scanErr := &rootguard.ScanError{
		Attempted: 2,
		Failed:    1,
		Errs:      []error{errors.New("cannot read S:\\")},
		Notes:     []string{"root guard: cannot identify volume for R:; not watched"},
	}
	stubCandidates(t, []rootguard.Candidate{unread, truncated}, scanErr)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays([]string{"--json"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	var report rootStraysReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("bad JSON %q: %v", out.String(), err)
	}
	if len(report.Candidates) != 2 {
		t.Fatalf("candidates = %+v", report.Candidates)
	}
	want := []string{
		"cannot read S:",
		"cannot identify volume for R:",
		"cannot measure " + textsafe.Escape(unread.Path) + ": boom",
		"truncated " + textsafe.Escape(truncated.Path),
	}
	joined := strings.Join(report.Warnings, "\n")
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Fatalf("warnings lack %q:\n%s", w, joined)
		}
	}
}

func TestCmdRootStraysUnreadableHuman(t *testing.T) {
	c := rootguard.Candidate{
		Root: `R:\`, Name: "tmp", Path: `R:\tmp`, Unreadable: true, Error: "boom",
	}
	stubCandidates(t, []rootguard.Candidate{c}, nil)

	var out, errOut bytes.Buffer
	if err := cmdRootStrays(nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), textsafe.Escape(c.Path)) {
		t.Fatalf("unreadable candidate printed as a list line:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), "cannot measure "+textsafe.Escape(c.Path)+": boom") {
		t.Fatalf("unreadable candidate note missing:\n%s", errOut.String())
	}
}

func TestRootStraysUsageExits(t *testing.T) {
	// No real root is in play: even with a refusal mutated away, the
	// command has nothing to remove.
	stubCandidates(t, nil, nil)
	tests := [][]string{
		{"root-strays", "--older-than", "-1h"},
		{"root-strays", "--sweep", "--yes", "--older-than", "-1h"},
		{"root-strays", "--sweep", "--older-than", "0"},
		{"root-strays", "--sweep", "--yes", "--older-than", "0"},
		{"root-strays", "--yes"},
	}
	for _, args := range tests {
		var out, errOut bytes.Buffer
		if code := Main(args, &out, &errOut); code != ExitUsage {
			t.Fatalf("%v: exit %d, want %d", args, code, ExitUsage)
		}
		if out.Len() != 0 {
			t.Fatalf("%v: wrote %q, want no listing", args, out.String())
		}
	}
}

func TestCmdRootStraysJSONEmpty(t *testing.T) {
	stubCandidates(t, nil, nil)
	var out, errOut bytes.Buffer
	if code := Main([]string{"root-strays", "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, want 0: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"candidates": []`) {
		t.Fatalf("empty scan emitted %q, want an empty candidates array", out.String())
	}
}

func TestCmdRootStraysSweepErrorExitsState(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "c")
	old := time.Now().Add(-48 * time.Hour)
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	// The rename target already exists, so the atomic rename must fail on
	// every platform and the sweep must report the entry as kept.
	moved := fmt.Sprintf("%s.incoda-sweep-%d", file, os.Getpid())
	if err := os.Mkdir(moved, 0o755); err != nil {
		t.Fatal(err)
	}
	stubRootStrays(t, root)

	var out, errOut bytes.Buffer
	code := Main([]string{"root-strays", "--sweep", "--yes", "--older-than", "1h"}, &out, &errOut)
	if code != ExitState {
		t.Fatalf("exit %d, want %d; stdout=%q stderr=%q", code, ExitState, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "rename") {
		t.Fatalf("stderr does not name the refused rename: %q", errOut.String())
	}
}

// A scan-time error that no longer applies must not survive the dry run:
// the fresh measurement decides, and no stale warning is printed.
func TestCmdRootStraysDryRunRemeasures(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdirFixture(t, dir)
	file := filepath.Join(dir, "a")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	stubCandidates(t, []rootguard.Candidate{{
		Root: root, Name: "tmp", Path: dir, Dir: true, Unreadable: true, Error: "locked at scan",
	}}, nil)
	rootStrayNow = func() time.Time { return time.Now().Add(72 * time.Hour) }

	var out, errOut bytes.Buffer
	if code := Main([]string{"root-strays", "--sweep", "--older-than", "1h"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, want 0: %s", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "cannot measure") {
		t.Fatalf("stale scan state produced a warning: %q", errOut.String())
	}
	if !strings.Contains(out.String(), "would remove") {
		t.Fatalf("fresh measurement did not mark the entry: %q", out.String())
	}
}
