//go:build windows

package rootguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An open handle must stop a sweep before anything is renamed: the tree
// stays whole under its own name and is reported kept.

// One entry that ReadDir lists but Lstat cannot stat, such as a trailing-dot
// name from a Go cache, must not discard the measurement. The counts made
// before it are kept, the entry is named, and the tree is never swept.
func TestScanKeepsTreeWithUnstatableEntry(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "d")
	mkdir(t, dir)
	now := time.Now().Add(72 * time.Hour)
	old := now.Add(-48 * time.Hour)
	for _, name := range []string{"a", "b"} {
		writeAt(t, filepath.Join(dir, name), old)
	}
	// Sorts before "._." so a walk that discarded its measurements on the
	// error would lose this file.
	writeAt(t, filepath.Join(dir, "!"), old)
	chtime(t, dir, old)
	dot := `\\?\` + filepath.Join(dir, "._.")
	f, err := os.Create(dot)
	if err != nil {
		t.Skipf("cannot create a trailing-dot entry here: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.RemoveAll(dir) })

	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %+v, want one", cands)
	}
	c := cands[0]
	if !c.Dir || !c.Unreadable || c.Skipped != 1 || c.Files != 3 || c.Size != 3 {
		t.Fatalf("candidate = %+v, want an unreadable directory with three measured files and one skipped entry", c)
	}
	if !strings.Contains(c.Error, `._.`) {
		t.Fatalf("error does not name the unstatable entry: %q", c.Error)
	}
}

// A single-letter file at a root is a stray too: it is measured as one
// file of its own size and is swept like a directory.
func TestScanMeasuresFileStray(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "c")
	now := time.Now().Add(72 * time.Hour)
	if err := os.WriteFile(file, []byte("three"), 0o644); err != nil {
		t.Fatal(err)
	}
	chtime(t, file, now.Add(-48*time.Hour))

	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %+v, want one", cands)
	}
	c := cands[0]
	if c.Dir || c.Files != 1 || c.Size != 5 {
		t.Fatalf("candidate = %+v, want a file with one entry of five bytes", c)
	}
}
