package cli

import (
	"bytes"
	"encoding/json"
	"errors"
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
	scan := rootStrayScan
	t.Cleanup(func() { rootStrayScan = scan })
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
	var report rootStraysReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("bad JSON %q: %v", out.String(), err)
	}
	if strings.Contains(out.String(), `"removed"`) || strings.Contains(out.String(), `"would_remove"`) {
		t.Fatalf("JSON still carries removal state:\n%s", out.String())
	}
	if len(report.Candidates) != 2 {
		t.Fatalf("got %d candidates: %+v", len(report.Candidates), report.Candidates)
	}
	if report.Warnings == nil {
		t.Fatal("warnings is null; want an array")
	}
	for _, c := range report.Candidates {
		if c.Size != 1 || c.Files != 1 || c.Newest.IsZero() {
			t.Fatalf("candidate = %+v", c)
		}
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

	var out, errOut bytes.Buffer
	if err := cmdRootStrays(nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "truncated") || !strings.Contains(errOut.String(), "counts incomplete") {
		t.Fatalf("truncated entry not named:\nstdout=%s\nstderr=%s", out.String(), errOut.String())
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
	// Removal flags no longer exist; every one is a usage error and the
	// command never reaches the scan.
	stubCandidates(t, nil, nil)
	tests := [][]string{
		{"root-strays", "--sweep"},
		{"root-strays", "--sweep", "--yes"},
		{"root-strays", "--older-than", "1h"},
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

// A scan-time error that no longer applies must not survive the dry run:
// the fresh measurement decides, and no stale warning is printed.
