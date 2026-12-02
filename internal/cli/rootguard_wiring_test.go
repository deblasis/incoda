package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/tripwire"
)

type checkerFunc func(io.Writer)

func (f checkerFunc) Check(w io.Writer) { f(w) }

// TestRootGuardRunHelper is the child process used by the run wiring tests.
// In a normal test run the marker is absent and it returns at once.
func TestRootGuardRunHelper(t *testing.T) {
	if dir := os.Getenv("HELPER_MKDIR"); dir != "" {
		if err := os.MkdirAll(filepath.Join(dir, "newstray"), 0o755); err != nil {
			t.Fatal(err)
		}
		if code := os.Getenv("HELPER_EXIT"); code != "" {
			n, err := strconv.Atoi(code)
			if err != nil {
				t.Fatal(err)
			}
			os.Exit(n)
		}
		return
	}
	if os.Getenv("INCODA_ROOTGUARD_HELPER") != "1" || os.Getenv("HELPER_OUT") == "" {
		return
	}
	out := os.Getenv("HELPER_OUT")
	if out == "" {
		t.Fatal("HELPER_OUT is empty")
	}
	path := os.Getenv("PATH")
	first := ""
	if parts := strings.Split(path, string(os.PathListSeparator)); len(parts) > 0 {
		first = parts[0]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "path=%s\nfirst=%s\n", path, first)
	if name := os.Getenv("HELPER_SHIM_NAME"); name != "" {
		_, err := os.Stat(filepath.Join(first, name))
		fmt.Fprintf(&b, "shim=%v\n", err)
	}
	if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wiringRepo(t *testing.T, manifest string) {
	t.Helper()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, tripwire.FileName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	t.Setenv("INCODA_DIR", t.TempDir())
}

func helperEnv(t *testing.T, out, shim string) {
	t.Helper()
	saved := startEnv
	extra := []string{"INCODA_ROOTGUARD_HELPER=1", "HELPER_OUT=" + out}
	if shim != "" {
		extra = append(extra, "HELPER_SHIM_NAME="+shim)
	}
	startEnv = append(append([]string(nil), startEnv...), extra...)
	t.Cleanup(func() { startEnv = saved })
}

func runHelper(t *testing.T, extraArgs ...string) (code int, stderr string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"run", "--queue", "builds", "--pty=false"}, extraArgs...)
	args = append(args, "--", exe, "-test.run=^TestRootGuardRunHelper$")
	var errBuf bytes.Buffer
	code = Main(args, io.Discard, &errBuf)
	return code, errBuf.String()
}

func TestRunConstructsRootGuardFromManifest(t *testing.T) {
	t.Run("trusted", func(t *testing.T) {
		wiringRepo(t, "[root_guard]\nenabled = true\nallow = [\"keep\"]\n")
		out := filepath.Join(t.TempDir(), "child.txt")
		helperEnv(t, out, "")

		saved := rootGuardNew
		defer func() { rootGuardNew = saved }()
		var got tripwire.RootGuard
		checks := 0
		sawChild := false
		rootGuardNew = func(cfg tripwire.RootGuard) rootChecker {
			got = cfg
			return checkerFunc(func(io.Writer) {
				checks++
				if _, err := os.Stat(out); err == nil {
					sawChild = true
				}
			})
		}
		code, stderr := runHelper(t, "--trust-tripwires")
		if code != 0 {
			t.Fatalf("run exit %d:\n%s", code, stderr)
		}
		if !got.Enabled || len(got.Allow) != 1 || got.Allow[0] != "keep" {
			t.Fatalf("guard config = %+v", got)
		}
		if checks != 1 {
			t.Fatalf("guard Check ran %d times, want 1", checks)
		}
		if !sawChild {
			t.Fatal("guard Check ran before the child wrote its marker")
		}
	})

	t.Run("untrusted", func(t *testing.T) {
		wiringRepo(t, "[root_guard]\nenabled = true\nallow = [\"keep\"]\n")
		out := filepath.Join(t.TempDir(), "child.txt")
		helperEnv(t, out, "")

		saved := rootGuardNew
		defer func() { rootGuardNew = saved }()
		called := false
		rootGuardNew = func(tripwire.RootGuard) rootChecker {
			called = true
			return checkerFunc(func(io.Writer) {})
		}
		code, stderr := runHelper(t, "--trust-tripwires=false")
		if code != 0 {
			t.Fatalf("run exit %d:\n%s", code, stderr)
		}
		if called {
			t.Fatal("untrusted run constructed the root guard")
		}
		if !strings.Contains(stderr, "ignoring") {
			t.Fatalf("untrusted run did not say it ignored the manifest:\n%s", stderr)
		}
	})
}

func TestRunInjectsShimDirectoryDuringChild(t *testing.T) {
	wiringRepo(t, "[[shim]]\nname = \"probe\"\nbody = \"#!/bin/sh\\nexit 0\\n\"\n")
	out := filepath.Join(t.TempDir(), "child.txt")
	helperEnv(t, out, "probe")

	code, stderr := runHelper(t, "--trust-tripwires")
	if code != 0 {
		t.Fatalf("run exit %d:\n%s", code, stderr)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			fields[k] = v
		}
	}
	first := fields["first"]
	if !strings.Contains(first, "incoda-tripwires-") {
		t.Fatalf("first PATH entry = %q, want the shim directory\n%s", first, data)
	}
	if fields["shim"] != "<nil>" {
		t.Fatalf("shim file missing during the child: shim=%s\n%s", fields["shim"], data)
	}
	if parts := strings.Split(fields["path"], string(os.PathListSeparator)); len(parts) == 0 || parts[0] != first {
		t.Fatalf("PATH does not start with the shim directory: first=%q path=%q", first, fields["path"])
	}
}

// TestRunGuardReportsThroughProductionSeam exercises the real rootGuardNew
// seam, not a replacement. TestMain pins the guard's roots to a temp
// directory, so the only drive root it can see is that directory.
func TestRunGuardReportsThroughProductionSeam(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the root guard is inert outside Windows")
	}
	wiringRepo(t, "[root_guard]\nenabled = true\nallow = []\n")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HELPER_MKDIR", rootGuardTestRoot)
	saved := startEnv
	startEnv = append(append([]string(nil), startEnv...), "HELPER_MKDIR="+rootGuardTestRoot)
	t.Cleanup(func() { startEnv = saved })
	var out, errOut bytes.Buffer
	code := Main([]string{
		"run", "--queue", "builds", "--pty=false", "--trust-tripwires", "--",
		exe, "-test.run=^TestRootGuardRunHelper$",
	}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("run exit %d, want %d: %s", code, ExitOK, errOut.String())
	}
	if !strings.Contains(errOut.String(), "newstray") {
		t.Fatalf("guard did not report the new root child; stderr=%q", errOut.String())
	}
	_ = os.RemoveAll(filepath.Join(rootGuardTestRoot, "newstray"))
}

// A report must not change the child's exit code.
func TestRunGuardKeepsChildExitCode(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the root guard is inert outside Windows")
	}
	wiringRepo(t, "[root_guard]\nenabled = true\nallow = []\n")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	saved := startEnv
	startEnv = append(append([]string(nil), startEnv...),
		"HELPER_MKDIR="+rootGuardTestRoot, "HELPER_EXIT=7")
	t.Cleanup(func() { startEnv = saved })

	var out, errOut bytes.Buffer
	code := Main([]string{
		"run", "--queue", "builds", "--pty=false", "--trust-tripwires", "--",
		exe, "-test.run=^TestRootGuardRunHelper$",
	}, &out, &errOut)
	if code != 7 {
		t.Fatalf("run exit %d, want the child's 7: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "newstray") {
		t.Fatalf("guard did not report the stray: %q", errOut.String())
	}
	_ = os.RemoveAll(filepath.Join(rootGuardTestRoot, "newstray"))
}

// A repository name with a bidi override must not reach stderr raw, in the
// untrusted notice or the trusted parse error.
func TestManifestPathsAreEscaped(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo\u202Eevil")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, tripwire.FileName), []byte("bogus = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	t.Setenv("INCODA_DIR", t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := func(trust bool) []string {
		a := []string{"run", "--queue", "builds", "--pty=false"}
		if trust {
			a = append(a, "--trust-tripwires")
		}
		return append(a, "--", exe, "-test.run=^TestRootGuardRunHelper$")
	}

	var out, errOut bytes.Buffer
	if code := Main(args(false), &out, &errOut); code != 0 {
		t.Fatalf("untrusted run exit %d, want 0: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), `\u{202E}`) || strings.Contains(errOut.String(), "\u202e") {
		t.Fatalf("untrusted notice did not escape the path: %q", errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if code := Main(args(true), &out, &errOut); code != ExitUsage {
		t.Fatalf("trusted malformed exit %d, want %d: %s", code, ExitUsage, errOut.String())
	}
	if !strings.Contains(errOut.String(), `\u{202E}`) || strings.Contains(errOut.String(), "\u202e") {
		t.Fatalf("trusted parse error did not escape the path: %q", errOut.String())
	}
}
