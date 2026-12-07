//go:build windows

package fleet

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows detachment bug: `fleet enable` over SSH produced a listener
// that was gone before the next command looked. A process in an OpenSSH
// session is inside a job object with KILL_ON_JOB_CLOSE (measured with
// IsProcessInJob on this fleet), every child joins it, and closing the
// session kills the lot. A console-less start does not change that.
//
// These tests put a helper inside such a job, have it start a "server"
// through the production startDetached, then end the session and check the
// server is still there. The server is this test binary parked in a sleep,
// selected by a command-line flag: the scheduler strips the environment, so
// nothing can be passed that way.

// This file's "server" is the test binary itself, started by the Task
// Scheduler. That is dangerous: a test binary given arguments it does not
// recognise runs the whole suite, and this suite starts servers, which
// register tasks, which run the suite again. An earlier version of this
// test did exactly that and put 142 processes and 21 scheduled tasks on the
// machine. cmd.exe also mangles `-test.run=^Name$` patterns, so a pattern
// is not a reliable guard.
//
// So the guard does not depend on the test framework at all. init() runs
// before testing.Main, before flag parsing and before any test is selected:
//
//   - started by the scheduler (the marker argument is present): report the
//     pid and park forever. The test framework is never entered.
//   - started any other way that is not a normal `go test` run (no -test.*
//     flag at all): exit at once. Nothing can make this binary run the suite
//     by accident.
func init() {
	if marker := argValue("-fleet.park="); marker != "" {
		// The stand-in server does what the real one does first (Serve):
		// it removes the launcher's task and batch file itself, so a
		// launcher killed before readiness leaves nothing behind. The state
		// directory is the marker file's parent's parent: <state>/server.pid
		// is how the tests name it.
		if stateDir := filepath.Dir(marker); stateDir != "" && stateDir != "." {
			_ = cleanLaunchResidue(stateDir, os.Stderr)
		}
		_ = os.WriteFile(marker, []byte(strconv.Itoa(os.Getpid())), 0o600)
		for {
			time.Sleep(time.Hour)
		}
	}
	if !hasTestFlag() {
		// Not `go test`, not the scheduler's server: refuse to be a fork.
		// This includes "no arguments at all": `go test` always passes at
		// least -test.paniconexit0 and friends, so the absence of every
		// -test.* flag is what identifies a launch that is not a test run.
		// (An earlier version required at least one argument, which let a
		// bare launch fall through into the whole suite.)
		os.Exit(0)
	}
}

func argValue(prefix string) string {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

func hasTestFlag() bool {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-test.") {
			return true
		}
	}
	return false
}

// TestHelperSessionJob is not a test. Run as a child, it puts itself in a
// KILL_ON_JOB_CLOSE job that forbids breakaway (what OpenSSH does), starts
// one server through the production path, reports, and parks until the job
// is closed. It is the SSH session.
func TestHelperSessionJob(t *testing.T) {
	if os.Getenv("INCODA_FLEET_SESSION_HELPER") != "1" {
		t.Skip("helper process only")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		os.Exit(91)
	}
	// No BREAKAWAY_OK: the strict case, so CreateProcess cannot break away
	// and the scheduler route has to carry it.
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		os.Exit(92)
	}
	self, _ := windows.GetCurrentProcess()
	if err := windows.AssignProcessToJobObject(job, self); err != nil {
		os.Exit(93)
	}
	defer windows.CloseHandle(job) // closing the job IS the session ending

	dir := os.Getenv("INCODA_DIR")
	// What the scheduler must run, passed in by the parent: only the marker,
	// so the parked server never reaches the test framework. No -test.run
	// pattern for cmd.exe to mangle, and no way for this command to run the
	// suite (init() refuses anything that is not a test run).
	marker := os.Getenv("INCODA_FLEET_SCHEDULER_ARG")
	if marker == "" {
		_ = os.WriteFile(filepath.Join(dir, "start.err"), []byte("no scheduler argument was passed to the session helper"), 0o600)
		os.Exit(95)
	}
	schedulerArgs = []string{marker}
	// The production launcher's command, with the test binary as the server.
	build := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "INCODA_DIR="+dir)
		cmd.Stdout, cmd.Stderr, cmd.Stdin = nil, nil, nil
		return cmd
	}
	started, cleanup, err := startDetached(build)
	if err != nil {
		_ = os.WriteFile(filepath.Join(dir, "start.err"), []byte(err.Error()), 0o600)
		os.Exit(94)
	}
	route := "scheduler"
	if started != nil {
		route = "child"
	}
	_ = os.WriteFile(filepath.Join(dir, "route"), []byte(route), 0o600)
	// Deliberately NOT cleaned up here. This helper models a launcher that
	// is killed before it sees the server up (an interrupted SSH session),
	// which is the worst case for leftovers. The server removes the task
	// and the batch file itself; the test checks that it did.
	_ = cleanup
	waitPid(t, filepath.Join(dir, "server.pid"))
	time.Sleep(time.Hour)
}

// TestDetachedServerSurvivesTheSessionJob is the bug itself. It stays red
// until a server started from inside a session job outlives that job.
func TestDetachedServerSurvivesTheSessionJob(t *testing.T) {
	dir := t.TempDir()
	session := runSessionJob(t, dir)
	awaitServer(t, dir)

	serverPID := readPid(t, filepath.Join(dir, "server.pid"))
	if !processAlive(serverPID) {
		t.Fatalf("server pid %d is not alive while the session is open", serverPID)
	}
	if route := read(t, filepath.Join(dir, "route")); route != "scheduler" && route != "child" {
		t.Fatalf("unknown start route %q", route)
	}
	t.Logf("start route: %s, server pid %d", read(t, filepath.Join(dir, "route")), serverPID)

	// Ending the SSH session.
	endSession(t, session)

	if !processAlive(serverPID) {
		t.Fatalf("the fleet server (pid %d) died with the session's job: a detached server did not detach", serverPID)
	}
	t.Logf("server pid %d survived the session job", serverPID)

	// The launcher never ran its cleanup (it was killed). The server must
	// have removed the scheduler's task and batch file itself.
	requireNoLaunchResidue(t, dir)
	killProcess(serverPID)
}

// requireNoLaunchResidue waits for the server's own cleanup to land and then
// checks that neither the scheduler task nor the batch file is left.
func requireNoLaunchResidue(t *testing.T, dir string) {
	t.Helper()
	task := schedulerTaskName(dir)
	bat := filepath.Join(Dir(dir), "serve.cmd")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, taskErr := exec.Command("schtasks.exe", "/Query", "/TN", task).CombinedOutput()
		_, batErr := os.Stat(bat)
		if taskErr != nil && errors.Is(batErr, os.ErrNotExist) {
			t.Logf("the server removed its launch residue (task %s, batch file)", task)
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	_, taskErr := exec.Command("schtasks.exe", "/Query", "/TN", task).CombinedOutput()
	_, batErr := os.Stat(bat)
	t.Fatalf("launch residue left behind: task query err=%v, batch file err=%v", taskErr, batErr)
}

// TestSchedulerCleanupLeavesNothingBehind checks the other half: the
// scheduler's task and batch file are removed, and not before the server
// exists (removing them on /Run's return is a race the scheduler loses).
func TestSchedulerCleanupLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	session := runSessionJob(t, dir)
	awaitServer(t, dir)
	serverPID := readPid(t, filepath.Join(dir, "server.pid"))
	_ = serverPID
	// The launcher is killed before it could clean up: only the server can
	// have removed the task and the batch file.
	endSession(t, session)
	requireNoLaunchResidue(t, dir)
	killProcess(readPid(t, filepath.Join(dir, "server.pid")))
}

// runSessionJob starts the session helper, which must put itself in the job
// and then start the server through the production path. The server reports
// into dir so the test can find it without the helper's environment.
func runSessionJob(t *testing.T, dir string) *exec.Cmd {
	t.Helper()

	helper := exec.Command(os.Args[0], "-test.run=TestHelperSessionJob")
	// schedulerArgs is package state: it does not cross into the helper's
	// process. So the helper is told what the scheduler must run, here.
	helper.Env = append(os.Environ(),
		"INCODA_FLEET_SESSION_HELPER=1",
		"INCODA_DIR="+dir,
		"INCODA_FLEET_SCHEDULER_ARG=-fleet.park="+filepath.Join(dir, "server.pid"),
	)
	helper.Stdout, helper.Stderr, helper.Stdin = nil, nil, nil
	if err := helper.Start(); err != nil {
		t.Fatalf("start the session helper: %v", err)
	}
	// Only a safety net: a test must end the session itself through
	// endSession, before it checks that the server survived it.
	t.Cleanup(func() { _ = helper.Process.Kill() })
	return helper
}

// awaitServer waits for the server to report its pid, and fails with the
// starter's own reason if the start was refused. Starting through the
// scheduler takes seconds, so reading the pid file at once would only race.
func awaitServer(t *testing.T, dir string) {
	t.Helper()
	pid := filepath.Join(dir, "server.pid")
	startErr := filepath.Join(dir, "start.err")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(startErr); err == nil {
			t.Fatalf("the session helper could not start the server: %s", strings.TrimSpace(string(b)))
		}
		if b, err := os.ReadFile(pid); err == nil && strings.TrimSpace(string(b)) != "" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the server never reported its pid within 30s (start route so far: %q)", readOrNone(filepath.Join(dir, "route")))
}

func readOrNone(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "<none>"
	}
	return strings.TrimSpace(string(b))
}

// endSession is the SSH session ending. Killing the holder closes its job
// handle, and a KILL_ON_JOB_CLOSE job takes every process still in it.
// It returns once that has happened, so a later liveness check is not a
// race against the kill.
func endSession(t *testing.T, helper *exec.Cmd) {
	t.Helper()
	if err := helper.Process.Kill(); err != nil {
		t.Fatalf("end the session: %v", err)
	}
	_ = helper.Wait()
	// The job's kill is asynchronous; give it time to land before the
	// caller decides whether the server is still alive.
	time.Sleep(1500 * time.Millisecond)
}

func waitPid(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if b, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(b)) != "" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(read(t, path)))
	if err != nil {
		t.Fatalf("%s does not hold a pid: %q", path, read(t, path))
	}
	return n
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.TrimSpace(string(b))
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == 259 // STILL_ACTIVE
}

func killProcess(pid int) {
	if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
		_ = windows.TerminateProcess(h, 1)
		_ = windows.CloseHandle(h)
	}
}
