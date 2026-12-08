package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/rootguard"
)

// This binary is also what `fleet-serve --dir` re-execs: under `go test` that
// is os.Executable(), the test binary. A test binary started with arguments it
// does not recognise runs the whole suite, and this suite hands off again, so
// each copy starts the next: a process every few seconds, for as long as
// nothing stops it. That happened once on the development machine.
//
// So the guard does not depend on the test framework at all. init() runs
// before testing.Main, before flag parsing and before any test is selected:
// a launch that carries no -test.* flag is not a `go test` run, and exits at
// once. `go test` always passes at least -test.paniconexit0, so its absence
// is what identifies a launch that must not run the suite.
func init() {
	if !hasTestFlag() {
		os.Exit(0)
	}
}

// Guard-probe: with INCODA_GUARD_PROBE set, a launch that got past the guard
// above records that it did and exits before any test runs. The test that
// sets it launches this binary with no -test.* flag, so the guard alone
// decides whether the marker appears: nothing else in the binary writes it.
// Declared after the guard's init, so it runs after it.
func init() {
	out := os.Getenv("INCODA_GUARD_PROBE")
	if out == "" {
		return
	}
	_ = os.WriteFile(out, []byte("the suite was reached"), 0o600)
	os.Exit(0)
}

func hasTestFlag() bool {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-test.") {
			return true
		}
	}
	return false
}

// The fork guard: a launch of this test binary with no -test.* flag must exit
// at once and reach no test. The helper is given INCODA_GUARD_PROBE, so with
// the guard removed this fails on the marker instead of running a suite.
func TestABareLaunchExitsAtOnce(t *testing.T) {
	out := filepath.Join(t.TempDir(), "reached")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "INCODA_GUARD_PROBE="+out)
	cmd.Stdout, cmd.Stderr = nil, nil
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("a bare launch must exit cleanly and at once, got %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("the guard let a bare launch reach the suite")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("a bare launch took %s; the guard must exit at once", took)
	}
}

// TestMain makes it impossible for a test in this package to remove a real
// drive-root entry. rootStrayScan returns an empty list unless a test replaces
// it with its own stub, so the command has nothing to act on.
// rootGuardTestRoot is the only root the real guard may enumerate in this
// package. TestMain pins it; a test that builds the real guard acts under it.
var rootGuardTestRoot string

func TestMain(m *testing.M) {
	rootStrayScan = func() ([]rootguard.Candidate, error) { return nil, nil }
	root, err := os.MkdirTemp("", "cli-rootguard-*")
	if err != nil {
		panic(err)
	}
	rootGuardTestRoot = root
	restoreRoots := rootguard.FixedRootsForTest(func() ([]string, error) {
		return []string{root}, nil
	})
	code := m.Run()
	restoreRoots()
	_ = os.RemoveAll(root)
	os.Exit(code)
}
