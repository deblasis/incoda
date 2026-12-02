package lane

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A state directory at a volume root would make state housekeeping operate
// on the drive root itself, so it is refused; a dedicated directory is not.
func TestStateDirRefusesVolumeRoot(t *testing.T) {
	root := "/"
	if runtime.GOOS == "windows" {
		root = filepath.VolumeName(os.TempDir()) + `\`
	}
	t.Setenv("INCODA_DIR", root)
	if _, err := StateDir(); err == nil {
		t.Fatalf("StateDir(%q) = nil error, want a refusal", root)
	}
	t.Setenv("INCODA_DIR", t.TempDir())
	if _, err := StateDir(); err != nil {
		t.Fatalf("a dedicated directory was refused: %v", err)
	}
}
