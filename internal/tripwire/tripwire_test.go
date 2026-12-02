package tripwire

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func parseText(t *testing.T, root, text string) (*Manifest, error) {
	t.Helper()
	return Parse(strings.NewReader(text), root)
}

func TestParseManifest(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "scripts", "mkdir.sh"), "#!/bin/sh\n")

	text := `
# A shim may name a committed script.
[[shim]]
name = "mkdir" # the executable name on PATH
os = ["windows", "linux",]
path = "scripts/mkdir.sh"
allow = ["Users", "Windows"]
exec = "/usr/bin/mkdir"

[[shim]]
name = "tee"
body = "#!/bin/sh\nexit 1\n"
`
	m, err := parseText(t, root, text)
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if m.Root != wantRoot {
		t.Fatalf("root %q want %q", m.Root, wantRoot)
	}
	if len(m.Shims) != 2 {
		t.Fatalf("got %d shims", len(m.Shims))
	}
	mkdir := m.Shims[0]
	if mkdir.Name != "mkdir" || mkdir.Path != filepath.Join("scripts", "mkdir.sh") {
		t.Fatalf("mkdir = %+v", mkdir)
	}
	if got := strings.Join(mkdir.OS, ","); got != "windows,linux" {
		t.Fatalf("os = %q", got)
	}
	if got := strings.Join(mkdir.Allow, ","); got != "Users,Windows" {
		t.Fatalf("allow = %q", got)
	}
	if mkdir.Exec != "/usr/bin/mkdir" {
		t.Fatalf("exec = %q", mkdir.Exec)
	}
	if m.Shims[1].Name != "tee" || m.Shims[1].Body != "#!/bin/sh\nexit 1\n" {
		t.Fatalf("tee = %+v", m.Shims[1])
	}
}

func TestParseManifestInertEmpty(t *testing.T) {
	m, err := parseText(t, t.TempDir(), "# only comments\n\n")
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || len(m.Shims) != 0 {
		t.Fatalf("got %+v", m)
	}
}

func TestParseEmptyArrays(t *testing.T) {
	m, err := parseText(t, t.TempDir(), "[[shim]]\nname = \"x\"\nbody = \"b\"\nos = []\nallow = []\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Shims) != 1 {
		t.Fatalf("got %d shims", len(m.Shims))
	}
	if len(m.Shims[0].OS) != 0 || len(m.Shims[0].Allow) != 0 {
		t.Fatalf("got os=%v allow=%v", m.Shims[0].OS, m.Shims[0].Allow)
	}
}

func TestParseManifestErrors(t *testing.T) {
	fileRoot := t.TempDir()
	writeFile(t, filepath.Join(fileRoot, "ok.sh"), "#!/bin/sh\n")
	if err := os.Mkdir(filepath.Join(fileRoot, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "outside.sh"), "#!/bin/sh\n")
	link := filepath.Join(fileRoot, "link.sh")
	if err := os.Symlink(filepath.Join(outside, "outside.sh"), link); err != nil {
		t.Logf("symlink unavailable: %v", err)
	}

	type badCase struct {
		name string
		text string
		want string
	}
	tests := []badCase{
		{"key outside shim", `name = "x"`, "outside a [[shim]]"},
		{"unknown table", "[other]\nname = \"x\"", "unknown table"},
		{"unknown key", "[[shim]]\nname = \"x\"\nbogus = \"y\"\nbody = \"b\"", `unknown key "bogus"`},
		{"duplicate key", "[[shim]]\nname = \"x\"\nname = \"y\"\nbody = \"b\"", "duplicate key"},
		{"missing name", "[[shim]]\nbody = \"b\"", "missing name"},
		{"bad name", "[[shim]]\nname = \"../x\"\nbody = \"b\"", "one path component"},
		{"duplicate name", "[[shim]]\nname = \"x\"\nbody = \"a\"\n[[shim]]\nname = \"x\"\nbody = \"b\"", "already used"},
		{"both path and body", "[[shim]]\nname = \"x\"\nbody = \"b\"\npath = \"ok.sh\"", "exactly one"},
		{"neither", "[[shim]]\nname = \"x\"", "exactly one"},
		{"empty body", "[[shim]]\nname = \"x\"\nbody = \"  \"", "body is empty"},
		{"unknown os", "[[shim]]\nname = \"x\"\nbody = \"b\"\nos = [\"beos\"]", "unknown os"},
		{"bad allow", "[[shim]]\nname = \"x\"\nbody = \"b\"\nallow = [\"a/b\"]", "one path component"},
		{"exec newline", `[[shim]]` + "\nname = \"x\"\nbody = \"b\"\nexec = \"a\\nb\"", "exec must be one line"},
		{"exec relative", "[[shim]]\nname = \"x\"\nbody = \"b\"\nexec = \"usr/bin/mkdir\"", "must be an absolute path"},
		{"exec dot relative", "[[shim]]\nname = \"x\"\nbody = \"b\"\nexec = \"./mkdir\"", "must be an absolute path"},
		{"exec drive relative", "[[shim]]\nname = \"x\"\nbody = \"b\"\nexec = \"C:mkdir\"", "must be an absolute path"},
		{"hex escape", `[[shim]]` + "\n" + `name = "x"` + "\n" + `body = "\x41"`, "unsupported escape"},
		{"octal escape", `[[shim]]` + "\n" + `name = "x"` + "\n" + `body = "\101"`, "unsupported escape"},
		{"bell escape", `[[shim]]` + "\n" + `name = "x"` + "\n" + `body = "\a"`, "unsupported escape"},
		{"vertical tab escape", `[[shim]]` + "\n" + `name = "x"` + "\n" + `body = "\v"`, "unsupported escape"},
		{"short unicode escape", `[[shim]]` + "\n" + `name = "x"` + "\n" + `body = "\u12"`, "short unicode"},
		{"surrogate escape", `[[shim]]` + "\n" + `name = "x"` + "\n" + `body = "\uD800"`, "not a scalar"},
		{"spaced table", `[ [ shim ] ]` + "\n" + `name = "x"`, "unknown table"},
		{"unquoted string", "[[shim]]\nname = x\nbody = \"b\"", "double-quoted"},
		{"array wanted", "[[shim]]\nname = \"x\"\nbody = \"b\"\nos = \"windows\"", "array of strings"},
		{"absolute path", "[[shim]]\nname = \"x\"\npath = \"/etc/passwd\"", "must be relative"},
		{"escaping path", "[[shim]]\nname = \"x\"\npath = \"../outside.sh\"", "leaves the repository"},
		{"missing path", "[[shim]]\nname = \"x\"\npath = \"missing.sh\"", "missing.sh"},
		{"directory path", "[[shim]]\nname = \"x\"\npath = \"adir\"", "not a regular file"},
	}
	if _, err := os.Lstat(link); err == nil {
		tests = append(tests, badCase{"symlink escape", "[[shim]]\nname = \"x\"\npath = \"link.sh\"", "outside the repository"})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseText(t, fileRoot, tt.text)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestRepoRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RepoRoot(nested)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantRoot {
		t.Fatalf("got %q want %q", got, wantRoot)
	}

	plain := t.TempDir()
	wantPlain, err := filepath.Abs(plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err = RepoRoot(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantPlain {
		t.Fatalf("outside a repo got %q want %q", got, wantPlain)
	}
}

func TestRepoRootGitFile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".git"), "gitdir: elsewhere\n")
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := RepoRoot(sub)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestLoadInertWithoutManifest(t *testing.T) {
	m, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if m != nil {
		t.Fatalf("got %+v, want nil", m)
	}
}

func TestLoadRequiresRepoRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "sub", FileName), "[[shim]]\nname = \"x\"\nbody = \"b\"\n")

	m, err := Load(filepath.Join(root, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if m != nil {
		t.Fatalf("a manifest below the repo root must be ignored, got %+v", m)
	}

	writeFile(t, filepath.Join(root, FileName), "[[shim]]\nname = \"x\"\nbody = \"b\"\n")
	m, err = Load(filepath.Join(root, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || len(m.Shims) != 1 {
		t.Fatalf("got %+v", m)
	}
}

func TestApplies(t *testing.T) {
	tests := []struct {
		os   []string
		goos string
		want bool
	}{
		{nil, "windows", true},
		{nil, "linux", true},
		{[]string{"windows"}, "windows", true},
		{[]string{"windows"}, "linux", false},
		{[]string{"unix"}, "linux", true},
		{[]string{"unix"}, "darwin", true},
		{[]string{"unix"}, "windows", false},
		{[]string{"linux", "darwin"}, "darwin", true},
	}
	for _, tt := range tests {
		if got := (Shim{OS: tt.os}).Applies(tt.goos); got != tt.want {
			t.Errorf("os %v goos %s = %v want %v", tt.os, tt.goos, got, tt.want)
		}
	}
}

func TestParsePreservesCRLF(t *testing.T) {
	root := t.TempDir()
	text := "[[shim]]\r\nname = \"x\"\r\nbody = \"b\"\r\n"
	m, err := parseText(t, root, text)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Shims) != 1 || m.Shims[0].Name != "x" {
		t.Fatalf("got %+v", m)
	}
}

func TestParseStringEscapes(t *testing.T) {
	got, err := parseString("\"\\b\\t\\n\\f\\r\\\"\\\\\\u00e9\\U0001F600\"")
	if err != nil {
		t.Fatal(err)
	}
	want := "\b\t\n\f\r\"\\\u00e9\U0001F600"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	for _, bad := range []string{`"a" b`, `"\x41"`, `"\a"`, `"\101"`, `"\u12"`, `"\uD800"`, `"\U00110000"`, `"unterminated`} {
		if _, err := parseString(bad); err == nil {
			t.Fatalf("%s: want an error", bad)
		}
	}
}

func TestParseEmptyExecAccepted(t *testing.T) {
	m, err := parseText(t, t.TempDir(), "[[shim]]\nname = \"x\"\nbody = \"b\"\nexec = \"\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Shims) != 1 || m.Shims[0].Exec != "" {
		t.Fatalf("got %+v", m)
	}
}

func TestCheckNamesCaseFold(t *testing.T) {
	m := &Manifest{Shims: []Shim{{Name: "mkdir"}, {Name: "MKDIR"}}}
	if err := m.checkNames(false); err != nil {
		t.Fatalf("case-sensitive check refused distinct names: %v", err)
	}
	err := m.checkNames(true)
	if err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("case-folded check err = %v, want a collision", err)
	}
}

func TestParseRejectsCaseCollidingNamesOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("name collisions are only refused on Windows")
	}
	text := "[[shim]]\nname = \"mkdir\"\nbody = \"b\"\n[[shim]]\nname = \"MKDIR\"\nbody = \"b\"\n"
	_, err := parseText(t, t.TempDir(), text)
	if err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("err = %v, want a collision", err)
	}
}

func TestLoadRejectsSymlinkManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.toml")
	writeFile(t, outside, "[[shim]]\nname = \"x\"\nbody = \"b\"\n")
	link := filepath.Join(root, FileName)
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	m, err := Load(root)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Load = %+v, %v; want a symlink refusal", m, err)
	}
}
