package rootguard

import (
	"os"
	"testing"
)

// TestMain pins the root set to a temporary directory for the whole package,
// so no test can enumerate, inspect or remove a real drive root. A test that
// needs other roots replaces fixedRootsHook itself.
func TestMain(m *testing.M) {
	scratch, err := os.MkdirTemp("", "rootguard-roots-*")
	if err != nil {
		panic(err)
	}
	fixedRootsHook = func() ([]string, error) { return []string{scratch}, nil }
	code := m.Run()
	_ = os.RemoveAll(scratch)
	os.Exit(code)
}
