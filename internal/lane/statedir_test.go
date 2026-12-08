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

// A relative path is resolved against the working directory; ".." from a
// root child must then be refused like the root itself. The check is run on
// a temp tree, where the parent is not a volume root, so acceptance is the
// correct result there; the volume-root forms are the table below.
func TestStateDirResolvesRelativePaths(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
	if err := os.Chdir(child); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INCODA_DIR", "..")
	got, err := StateDir()
	if err != nil {
		t.Fatalf("relative path refused: %v", err)
	}
	// Both sides are compared with symlinks resolved. StateDir does not
	// resolve them, and on macOS the temp directory is reached through one
	// (/var is a link to /private/var), so comparing the raw strings failed
	// there while the path was resolved exactly as intended.
	want, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	if got, err = filepath.EvalSymlinks(got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("StateDir(..) = %q, want %q", got, want)
	}
}

func TestIsVolumeRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		for _, d := range []string{`D:\`, `D:/`, `D:`, `D:\d`, `D:\d\`} {
			want := d != `D:\d` && d != `D:\d\`
			if got := isVolumeRoot(d); got != want {
				t.Fatalf("isVolumeRoot(%q) = %v, want %v", d, got, want)
			}
		}
	}
	if !isVolumeRoot("/") {
		t.Fatal("isVolumeRoot(/) = false")
	}
	if isVolumeRoot("/tmp") {
		t.Fatal("isVolumeRoot(/tmp) = true")
	}
}
