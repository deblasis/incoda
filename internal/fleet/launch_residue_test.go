//go:build windows

package fleet

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// reapLaunchResidue removes this state directory's scheduler task and stops
// any stand-in still parked for it, whichever way the test ended. Registered
// before the test can fail, so a failing run leaves nothing behind.
func reapLaunchResidue(dir string) {
	_ = exec.Command("schtasks.exe", "/Delete", "/TN", schedulerTaskName(dir), "/F").Run()
	marker := strings.ReplaceAll(filepath.Join(dir, "server.pid"), "'", "''")
	q := fmt.Sprintf(`Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*%s*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`, marker)
	_ = exec.Command("powershell.exe", "-NoProfile", "-Command", q).Run()
}

// A start younger than launchResidueGrace may still be about to run, so a
// later start must not sweep its task and batch. A stale one must go.
func TestSweepSkipsFreshResidue(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	bat := filepath.Join(Dir(dir), "serve.cmd")
	if err := os.WriteFile(bat, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sweepStaleLaunchResidue(dir)
	if _, err := os.Stat(bat); err != nil {
		t.Fatalf("a fresh batch file must not be swept: %v", err)
	}
	old := time.Now().Add(-launchResidueGrace - time.Minute)
	if err := os.Chtimes(bat, old, old); err != nil {
		t.Fatal(err)
	}
	sweepStaleLaunchResidue(dir)
	if _, err := os.Stat(bat); !os.IsNotExist(err) {
		t.Fatalf("a stale batch file must be swept, err=%v", err)
	}
}

// cmd.exe can hold the batch file open for a moment after the task has
// finished. One os.Remove then fails with a sharing violation; the removal
// must retry rather than leave the file behind. A PowerShell handle opened
// with FileShare.None is that hold: it blocks deletion until it closes.
func TestCleanLaunchResidueRetriesWhileTheBatchIsOpen(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	bat := filepath.Join(Dir(dir), "serve.cmd")
	if err := os.WriteFile(bat, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "held")
	script := fmt.Sprintf(
		`$f=[System.IO.File]::Open('%s','Open','Read','None'); [System.IO.File]::WriteAllText('%s','x'); Start-Sleep -Milliseconds 900; $f.Close()`,
		strings.ReplaceAll(bat, "'", "''"), strings.ReplaceAll(ready, "'", "''"))
	holder := exec.Command("powershell.exe", "-NoProfile", "-Command", script)
	holder.Stdout, holder.Stderr = nil, nil
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Wait() }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the holder never opened the batch file")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cleanLaunchResidue(dir, io.Discard); err != nil {
		t.Fatalf("the removal must retry until the file can be removed: %v", err)
	}
	if _, err := os.Stat(bat); !os.IsNotExist(err) {
		t.Fatalf("the batch file must be gone, err=%v", err)
	}
}

// The fork guard: a launch of this test binary with no -test.* flag must exit
// at once and reach no test. The helper is given INCODA_GUARD_PROBE, so with
// the guard removed this fails on the marker instead of running a suite.
func TestABareLaunchExitsAtOnce(t *testing.T) {
	out := filepath.Join(t.TempDir(), "reached")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "INCODA_GUARD_PROBE="+out)
	cmd.Stdout, cmd.Stderr = nil, nil
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("a bare launch must exit cleanly and at once, got %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("the guard let a bare launch reach the suite")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("a bare launch took %s; the guard must exit at once", took)
	}
}

// SEC-5-2: cmd.exe reads the UTF-8 batch in the console's code page, so a
// non-ASCII path reaches the server as a different path. batchSafe refuses
// that, and every character a batch line cannot carry.
func TestBatchSafeRefusesWhatCmdExeCannotCarry(t *testing.T) {
	if err := batchSafe(`C:\Users\A B\AppData\Local\incoda`); err != nil {
		t.Fatalf("a plain ASCII path must be accepted: %v", err)
	}
	bad := []string{
		"",
		`C:\with"quote`,
		`C:\with%percent`,
		`C:\with&amp`,
		`C:\with|pipe`,
		`C:\with<lt`,
		`C:\with>gt`,
		`C:\with^caret`,
		`C:\with!bang`,
		`C:\with$dollar`,
		"C:\\with\rreturn",
		"C:\\with\nline",
		`C:/forward`,
		"C:\\with\xc3\xa9",
		"C:\\with\xe6\x97\xa5",
	}
	for _, p := range bad {
		if err := batchSafe(p); err == nil {
			t.Errorf("must refuse %q", p)
		}
	}
}
