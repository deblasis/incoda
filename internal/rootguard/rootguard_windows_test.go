//go:build windows

package rootguard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSweepKeepsRecentCreationWithOldTimestamps(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdir(t, dir)
	old := time.Now().Add(-48 * time.Hour)
	writeAt(t, filepath.Join(dir, "file"), old)
	chtime(t, dir, old)

	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	removed, err := Sweep(cands, DefaultMaxAge, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(removed.Removed) != 0 {
		t.Fatalf("recently created directory swept: %+v", removed.Removed)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("recently created directory gone: %v", err)
	}
}

func TestSweepReportsPartialPurge(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdir(t, dir)
	now := time.Now().Add(72 * time.Hour)
	old := now.Add(-48 * time.Hour)
	for _, name := range []string{"a", "held", "c"} {
		writeAt(t, filepath.Join(dir, name), old)
	}
	chtime(t, dir, old)

	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}

	// A file opened before the rename blocks it, so the rename already
	// protects a tree that is in use. What is left is a file opened between
	// the rename and the purge, by a program racing the cleaner. The purge
	// then removes what it can and fails on that file.
	var held *os.File
	afterRename = func(moved string) {
		h, err := os.Open(filepath.Join(moved, "held"))
		if err != nil {
			t.Fatal(err)
		}
		held = h
	}
	t.Cleanup(func() {
		afterRename = nil
		if held != nil {
			held.Close()
		}
	})

	res, err := Sweep(cands, 0, now)
	if err == nil {
		t.Fatal("a partial purge must return an error")
	}
	if len(res.Skipped) != 0 {
		t.Fatalf("rename must succeed; skipped = %+v", res.Skipped)
	}
	if len(res.Removed) != 1 || !res.Removed[0].Removed {
		t.Fatalf("partial purge result = %+v", res)
	}
	moved := fmt.Sprintf("%s.incoda-sweep-%d", dir, os.Getpid())
	if !strings.Contains(res.Removed[0].Error, moved) {
		t.Fatalf("removed error does not name the rename target %q: %q", moved, res.Removed[0].Error)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("original name still present after the atomic rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(moved, "held")); err != nil {
		t.Fatalf("held file is not recorded under the rename target: %v", err)
	}
	for _, name := range []string{"a", "c"} {
		if _, err := os.Stat(filepath.Join(moved, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should have been purged before the failure: %v", name, err)
		}
	}
	held.Close()
	held = nil
	if err := os.RemoveAll(moved); err != nil {
		t.Fatal(err)
	}
}

// An open handle must stop a sweep before anything is renamed: the tree
// stays whole under its own name and is reported kept.
func TestSweepRenameRefusalKeepsTree(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	mkdir(t, dir)
	now := time.Now().Add(72 * time.Hour)
	old := now.Add(-48 * time.Hour)
	writeAt(t, filepath.Join(dir, "a"), old)
	chtime(t, dir, old)
	cands, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	res, err := Sweep(cands, 0, now)
	if err == nil {
		t.Fatal("a refused rename must return an error")
	}
	if len(res.Removed) != 0 || len(res.Skipped) != 1 {
		t.Fatalf("result = %+v, want one skipped and none removed", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); err != nil {
		t.Fatalf("tree was disturbed by a refused rename: %v", err)
	}
}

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
	if Removable(c, 0, now) {
		t.Fatal("a tree with an unmeasured entry must never be swept")
	}
	res, err := Sweep(cands, 0, now)
	if err != nil || len(res.Removed) != 0 || len(res.Skipped) != 1 {
		t.Fatalf("sweep = %+v, %v; want one skipped and none removed", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); err != nil {
		t.Fatalf("tree was disturbed: %v", err)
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
	res, err := Sweep(cands, 0, now)
	if err != nil || len(res.Removed) != 1 {
		t.Fatalf("sweep = %+v, %v; want the file removed", res, err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file stray still present: %v", err)
	}
}
