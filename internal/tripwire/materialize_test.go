package tripwire

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestPrepareInert(t *testing.T) {
	if s, err := Prepare(nil, runtime.GOOS); err != nil || s != nil {
		t.Fatalf("nil manifest: %v %v", s, err)
	}
	if s, err := Prepare(&Manifest{}, runtime.GOOS); err != nil || s != nil {
		t.Fatalf("empty manifest: %v %v", s, err)
	}
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	m, err := parseText(t, t.TempDir(), "[[shim]]\nname = \"x\"\nbody = \"b\"\nos = [\""+other+"\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Prepare(m, runtime.GOOS); err != nil || s != nil {
		t.Fatalf("other OS: %v %v", s, err)
	}
}

func TestPrepareWritesShimAndCompanions(t *testing.T) {
	m, err := parseText(t, t.TempDir(), `
[[shim]]
name = "x"
body = "#!/bin/sh\nexit 0\n"
allow = ["ok", "Users"]
exec = "/bin/true"
`)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Prepare(m, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	if s == nil || s.Dir == "" {
		t.Fatal("nothing materialised")
	}
	dir := s.Dir
	defer s.Cleanup()

	shim := filepath.Join(dir, "x")
	body, err := os.ReadFile(shim)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("body = %q", body)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(shim)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o111 == 0 {
			t.Fatalf("shim is not executable: %v", fi.Mode())
		}
	}
	allow, err := os.ReadFile(shim + ".allow")
	if err != nil {
		t.Fatal(err)
	}
	if string(allow) != "ok\nUsers\n" {
		t.Fatalf("allow = %q", allow)
	}
	exec, err := os.ReadFile(shim + ".exec")
	if err != nil {
		t.Fatal(err)
	}
	if string(exec) != "/bin/true\n" {
		t.Fatalf("exec = %q", exec)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("shim directory survived cleanup: %v", err)
	}
}

func TestPrepareCopiesPath(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "scripts", "shim.sh"), "#!/bin/sh\nexit 3\n")
	m, err := parseText(t, root, "[[shim]]\nname = \"tee\"\npath = \"scripts/shim.sh\"\n")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Prepare(m, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cleanup()
	body, err := os.ReadFile(filepath.Join(s.Dir, "tee"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "#!/bin/sh\nexit 3\n" {
		t.Fatalf("body = %q", body)
	}
}

func TestPrepareCleansUpOnError(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	m := &Manifest{Root: tmp, Shims: []Shim{{Name: "x", Path: "missing.sh"}}}
	if _, err := Prepare(m, runtime.GOOS); err == nil {
		t.Fatal("want an error")
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "incoda-tripwires-") {
			t.Fatalf("partial shim directory left behind: %s", e.Name())
		}
	}
}

func TestInjectPath(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		dir  string
		fold bool
		sep  string
		want []string
	}{
		{
			name: "prepends and keeps order",
			env:  []string{"A=1", "PATH=/usr/bin", "B=2"},
			dir:  "/shims",
			sep:  ":",
			want: []string{"A=1", "PATH=/shims:/usr/bin", "B=2"},
		},
		{
			name: "empty dir is inert",
			env:  []string{"A=1", "PATH=/usr/bin"},
			want: []string{"A=1", "PATH=/usr/bin"},
		},
		{
			name: "empty PATH value",
			env:  []string{"PATH="},
			dir:  "/shims",
			sep:  ":",
			want: []string{"PATH=/shims"},
		},
		{
			name: "missing PATH",
			env:  []string{"A=1"},
			dir:  "/shims",
			sep:  ":",
			want: []string{"A=1", "PATH=/shims"},
		},
		{
			name: "windows folding keeps the key spelling",
			env:  []string{"Path=C:\\Windows"},
			dir:  `C:\shims`,
			fold: true,
			sep:  ";",
			want: []string{`Path=C:\shims;C:\Windows`},
		},
		{
			name: "unix does not fold",
			env:  []string{"Path=/x"},
			dir:  "/shims",
			sep:  ":",
			want: []string{"Path=/x", "PATH=/shims"},
		},
		{
			name: "duplicate PATH collapses to the last value",
			env:  []string{"A=1", "PATH=/a", "B=2", "PATH=/b"},
			dir:  "/shims",
			sep:  ":",
			want: []string{"A=1", "B=2", "PATH=/shims:/b"},
		},
		{
			name: "case-folded duplicates collapse to the last value",
			env:  []string{"Path=C:\\a", "OTHER=1", "PATH=C:\\b"},
			dir:  `C:\shims`,
			fold: true,
			sep:  ";",
			want: []string{"OTHER=1", `PATH=C:\shims;C:\b`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := slices.Clone(tt.env)
			got := injectPath(tt.env, tt.dir, tt.fold, tt.sep)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("got %v want %v", got, tt.want)
			}
			if !slices.Equal(tt.env, before) {
				t.Fatalf("InjectPath mutated its input: %v", tt.env)
			}
		})
	}
}

func TestInjectPathPublicInert(t *testing.T) {
	env := []string{"A=1", "PATH=/usr/bin"}
	got := InjectPath(env, "")
	if !slices.Equal(got, env) {
		t.Fatalf("got %v want %v", got, env)
	}
}

func TestPrepareWindowsRejectsCaseCollidingNames(t *testing.T) {
	m := &Manifest{
		Root:  t.TempDir(),
		Shims: []Shim{{Name: "x", Body: "b"}, {Name: "X", Body: "b"}},
	}
	if _, err := Prepare(m, "windows"); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("err = %v, want a case collision", err)
	}
}

func TestPrepareRefusesPathOutsideRoot(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.sh")
	writeFile(t, outside, "#!/bin/sh\nexit 0\n")
	for _, rel := range []string{outside, filepath.Join("..", "outside.sh")} {
		m := &Manifest{Root: root, Shims: []Shim{{Name: "x", Path: rel}}}
		if _, err := Prepare(m, runtime.GOOS); err == nil {
			t.Fatalf("path %q: want a refusal", rel)
		}
	}
	link := filepath.Join(root, "link.sh")
	if err := os.Symlink(outside, link); err == nil {
		m := &Manifest{Root: root, Shims: []Shim{{Name: "x", Path: "link.sh"}}}
		if _, err := Prepare(m, runtime.GOOS); err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Fatalf("symlink escape err = %v, want an outside-root refusal", err)
		}
	}
}
