package tripwire

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func shellForShim(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"sh", "bash"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		// The shim is a POSIX script for the Windows POSIX layer (Git
		// Bash/MSYS). WSL's bash cannot run a script by its C:/... path.
		if runtime.GOOS == "windows" && strings.Contains(strings.ToLower(p), `\windows\system32\`) {
			continue
		}
		return p
	}
	t.Skip("no Git Bash/MSYS POSIX shell on PATH; the mkdir shim is a POSIX script")
	return ""
}

func tomlString(s string) string {
	return strconv.Quote(filepath.ToSlash(s))
}

func TestMkdirTripwire(t *testing.T) {
	shell := shellForShim(t)
	pkg, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	fake := filepath.Join(t.TempDir(), "bin", "mkdir")
	if err := os.MkdirAll(filepath.Dir(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	// The fake records its arguments in the working directory, so every
	// subtest can tell a hand-off from a refusal without a real mkdir.
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > fake.log\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fake, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		allow   []string
		args    []string
		refuse  bool
		wantMsg string
	}{
		{name: "relative path passes", args: []string{"rel/x"}},
		{name: "deeper path under allowed component passes", allow: []string{"ok"}, args: []string{"/ok/deep"}},
		{name: "allowlist is case-insensitive", allow: []string{"OK"}, args: []string{"-p", "/ok/x"}},
		{name: "drive root itself passes", args: []string{"/"}},
		{name: "UNC share passes", args: []string{"//server/share"}},
		{name: "refuses tmp", allow: []string{"ok"}, args: []string{"/tmp/x"}, refuse: true, wantMsg: "/tmp"},
		{name: "refuses d under -p", allow: []string{"ok"}, args: []string{"-p", "/d/wt/x"}, refuse: true, wantMsg: "/d"},
		{name: "refuses drive-qualified path", args: []string{"D:/tmp"}, refuse: true, wantMsg: "D:/tmp"},
		{name: "refuses backslash drive-qualified path", args: []string{`D:\tmp`}, refuse: true, wantMsg: "D:/tmp"},
		{name: "refuses a path that climbs back to the drive root", allow: []string{"tmp"}, args: []string{"/tmp/../d"}, refuse: true, wantMsg: "/d"},
		{name: "normalizes to an allowed first component", allow: []string{"c"}, args: []string{"/c/Users/../x"}},
		{name: "refuses root-relative backslash path", args: []string{`\tmp`}, refuse: true, wantMsg: "/tmp"},
		{name: "option argument is not a path", args: []string{"-m", "755", "/tmp"}, refuse: true, wantMsg: "/tmp"},
		{name: "empty allowlist refuses tmp", args: []string{"/tmp/x"}, refuse: true, wantMsg: "/tmp"},
		{name: "empty allowlist refuses a drive letter", args: []string{"/c/x"}, refuse: true, wantMsg: "/c"},
		{name: "empty allowlist allows a non-reserved name", args: []string{"/ok/x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := t.TempDir()
			allow := make([]string, len(tt.allow))
			for i, a := range tt.allow {
				allow[i] = tomlString(a)
			}
			manifest := fmt.Sprintf(`[[shim]]
name = "mkdir"
path = "testdata/mkdir.sh"
allow = [%s]
exec = %s
`, strings.Join(allow, ","), tomlString(fake))
			m, err := Parse(strings.NewReader(manifest), pkg)
			if err != nil {
				t.Fatal(err)
			}
			s, err := Prepare(m, runtime.GOOS)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cleanup()
			shim := filepath.Join(s.Dir, "mkdir")

			args := append([]string{filepath.ToSlash(shim)}, tt.args...)
			cmd := exec.Command(shell, args...)
			cmd.Dir = work
			cmd.Env = os.Environ()
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			runErr := cmd.Run()
			code := 0
			if runErr != nil {
				ee, ok := runErr.(*exec.ExitError)
				if !ok {
					t.Fatalf("run shim: %v", runErr)
				}
				code = ee.ExitCode()
			}

			if tt.refuse {
				if code == 0 {
					t.Fatalf("shim exited 0, want refusal; stderr=%q", stderr.String())
				}
				msg := stderr.String()
				if !strings.Contains(msg, tt.wantMsg) {
					t.Fatalf("message %q does not name %q", msg, tt.wantMsg)
				}
				tripwireLines := 0
				for _, line := range strings.Split(strings.TrimSpace(msg), "\n") {
					if strings.Contains(line, "incoda tripwire:") {
						tripwireLines++
					}
				}
				if tripwireLines != 1 {
					t.Fatalf("tripwire message is not one line: %q", msg)
				}
				if _, err := os.Stat(filepath.Join(work, "fake.log")); !os.IsNotExist(err) {
					t.Fatalf("a refused call was handed off to the real mkdir: %v", err)
				}
				return
			}

			if code != 0 {
				t.Fatalf("shim exited %d, want 0; stderr=%q", code, stderr.String())
			}
			log, err := os.ReadFile(filepath.Join(work, "fake.log"))
			if err != nil {
				t.Fatalf("real mkdir was not called: %v (stderr %q)", err, stderr.String())
			}
			if got, want := strings.TrimSpace(string(log)), strings.Join(tt.args, " "); got != want {
				t.Fatalf("real mkdir got %q want %q", got, want)
			}
		})
	}
}
