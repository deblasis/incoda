package cli

import (
	"os"
	"strings"
	"testing"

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

func hasTestFlag() bool {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-test.") {
			return true
		}
	}
	return false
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
