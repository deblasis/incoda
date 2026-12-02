package cli

import (
	"os"
	"testing"

	"github.com/deblasis/incoda/internal/rootguard"
)

// TestMain makes it impossible for a test in this package to sweep a real
// drive root. rootStrayScan returns an empty list unless a test replaces it
// with its own stub, so `root-strays --sweep --yes` has nothing to remove
// even when a refusal under test is mutated away. A test that needs
// candidates stubs rootStrayScan and passes roots under t.TempDir().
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
