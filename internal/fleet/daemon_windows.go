//go:build windows

package fleet

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	createDetachedProcess  = 0x00000008 // DETACHED_PROCESS
	createBreakawayFromJob = 0x01000000 // CREATE_BREAKAWAY_FROM_JOB
)

// detachedFlags is what every direct start of the server asks for.
const detachedFlags = createDetachedProcess | createNewProcessGroup | createNoWindow

// DetachServer configures the server's start so that it has no console and
// its own process group. The caller still calls cmd.Start.
//
// On its own this does not make the server outlive the session that started
// it: see startDetached.
func DetachServer(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedFlags}
}

func detachDaemon(cmd *exec.Cmd) { DetachServer(cmd) }

// startDetached starts the server so that it outlives the process and the
// session that launched it, which a console-less start alone does not do.
//
// A process started by Windows OpenSSH, by a scheduled task or by an agent's
// shell is inside a job object with KILL_ON_JOB_CLOSE, and every child it
// creates joins that job. Closing the session closes the job and takes a
// merely console-less server with it. That is how `fleet enable` over SSH
// left a listener that was gone before the next command looked. (Measured:
// a process in an OpenSSH session on this fleet reports IsProcessInJob=true.)
//
// A child cannot leave a job from inside: assigning it to a new job only
// nests it in both, which the reproduction test proved. So there are two
// ways out, tried in order:
//
//  1. CREATE_BREAKAWAY_FROM_JOB. Clean, leaves nothing behind. Windows
//     refuses it with access denied, before creating any process, when the
//     job does not permit breakaway.
//  2. Ask the Task Scheduler to start the server. The scheduler's service
//     creates the process, outside the caller's job. The task is registered
//     for this one start and unregistered at once; only the process remains.
//
// It returns the started command, or nil when the scheduler started the
// server: that process is not a child of this one, so there is no exit to
// wait for and the caller must poll for readiness. The second result is a
// cleanup for the scheduler's task and batch file, nil for a direct start;
// the caller runs it once the server is confirmed up. build is called once per
// attempt and must return a new command each time, because an exec.Cmd can
// be started once and a refused start still marks it started.
func startDetached(build func() *exec.Cmd) (*exec.Cmd, func(), error) {
	cmd := build()
	detachDaemon(cmd)
	cmd.SysProcAttr.CreationFlags |= createBreakawayFromJob
	err := cmd.Start()
	if err == nil {
		return cmd, nil, nil
	}
	if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		return nil, nil, err
	}
	// The launching job forbids breakaway: the scheduler starts it instead.
	cmd = build()
	cleanup, serr := startViaScheduler(cmd)
	if serr != nil {
		return nil, nil, fmt.Errorf("breakaway refused (%v) and the scheduler start failed: %w", err, serr)
	}
	return nil, cleanup, nil
}

// schedulerArgs is the server's command line after the executable. %s is the
// state directory. The server takes it as an argument because the scheduler
// starts the server with none of the launcher's environment.
var schedulerArgs = []string{"fleet-serve", "--dir", "%s"}

// schedulerTaskName is unique per state directory, so two instances on one
// machine (two state dirs, or two users) never share a task.
func schedulerTaskName(stateDir string) string {
	return "incoda-fleet-" + instanceID(stateDir)
}

// startViaScheduler registers a one-shot task that runs the server, asks the
// scheduler to run it, and returns a cleanup that removes the task and the
// batch file. The server, once started, is not in the caller's job.
//
// The task does not carry the command itself. schtasks /TR is limited to 261
// characters, which a real install path and state directory can exceed. So
// the command is written to a small batch file under the fleet state
// directory and the task runs that file. Only the server process is meant to
// remain; the task and the batch file are removed by the cleanup.
//
// The cleanup is deliberately NOT run here. `/Run` only requests the launch:
// the scheduler opens the batch file some time after /Run returns. Deleting
// it on return is a race the scheduler sometimes loses, and the server then
// never starts (measured). The caller runs the cleanup once it has confirmed
// the server is up, or has given up on it.
func startViaScheduler(cmd *exec.Cmd) (cleanup func(), err error) {
	stateDir := ""
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "INCODA_DIR=") {
			stateDir = strings.TrimPrefix(kv, "INCODA_DIR=")
		}
	}
	if stateDir == "" {
		return nil, errors.New("no INCODA_DIR in the command's environment")
	}
	if err := os.MkdirAll(Dir(stateDir), 0o700); err != nil {
		return nil, err
	}
	// The server takes its state directory as an argument, because the
	// scheduler starts it with none of the launcher's environment. The
	// command has a fixed shape, so these are the only two values that can
	// vary, and each must be safe inside a quoted batch line.
	exe := filepath.Clean(cmd.Path)
	if err := batchSafe(exe); err != nil {
		return nil, fmt.Errorf("executable path: %w", err)
	}
	stateDir = filepath.Clean(stateDir)
	if err := batchSafe(stateDir); err != nil {
		return nil, fmt.Errorf("state directory: %w", err)
	}
	task := schedulerTaskName(stateDir)
	bat := filepath.Join(Dir(stateDir), "serve.cmd")
	// schedulerArgs is the server's command line after the executable, with
	// %s standing for the state directory. A test substitutes arguments its
	// own binary accepts; production always runs the real server.
	var args []string
	for _, a := range schedulerArgs {
		args = append(args, strings.ReplaceAll(a, "%s", stateDir))
	}
	line := "@echo off\r\n\"" + exe + "\""
	for _, a := range args {
		if err := batchSafe(a); err != nil {
			_ = os.Remove(bat)
			return nil, fmt.Errorf("scheduler argument %q: %w", a, err)
		}
		line += " \"" + a + "\""
	}

	if err := os.WriteFile(bat, []byte(line), 0o600); err != nil {
		return nil, err
	}

	run := func(args ...string) error {
		out, err := schtasks(args...)
		if err != nil {
			return fmt.Errorf("schtasks %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	// /RL LIMITED: the server runs as this user with this user's rights, not
	// elevated. /IT: interactive, so no password is stored anywhere.
	// The run value is one quoted path: schtasks stores /TR verbatim and the
	// Task Scheduler splits an unquoted one at the first space, so a state
	// directory under a profile with a space in its name would start a
	// program named after the first word of the path. Quoting is how schtasks
	// is told the whole value is the program.
	if err := run("/Create", "/TN", task, "/TR", `"`+bat+`"`, "/SC", "ONCE", "/ST", "00:00",
		"/F", "/RL", "LIMITED", "/IT"); err != nil {
		_ = os.Remove(bat)
		return nil, err
	}
	cleanup = func() {
		_ = run("/Delete", "/TN", task, "/F")
		_ = os.Remove(bat)
	}
	if err := run("/Run", "/TN", task); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

// schtasks runs the Task Scheduler's command-line tool. It is a variable so a
// test can record what the launcher asks for without creating a task.
var schtasks = func(args ...string) ([]byte, error) {
	return schtasksCommand(args...).CombinedOutput()
}

// schtasksCommand builds an schtasks call. The server itself (cleanLaunchResidue,
// sweepStaleLaunchResidue) runs schtasks while detached, without a console, so
// the child must not be given one (see hideConsole).
func schtasksCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("schtasks.exe", args...)
	hideConsole(cmd)
	return cmd
}

// launchResidueGrace is how long a launcher's task and batch file are left
// alone by a later start. A scheduler start younger than this may still be
// about to run; its own server removes both when it starts, at any age, and a
// start that is dead by then is swept on the one after.
const launchResidueGrace = 2 * time.Minute

// sweepStaleLaunchResidue removes what an earlier start left, unless the
// batch file is young enough that the scheduler may still be about to run it.
// Deleting a live start's task and batch is what made a slow scheduler's
// start fail.
func sweepStaleLaunchResidue(stateDir string) {
	bat := filepath.Join(Dir(stateDir), "serve.cmd")
	if st, err := os.Stat(bat); err == nil && time.Since(st.ModTime()) < launchResidueGrace {
		return
	}
	_ = cleanLaunchResidue(stateDir, io.Discard)
}

// cleanLaunchResidue removes the scheduler task and batch file that a
// scheduler start of this server leaves behind. It is idempotent: a direct
// start never created them, and a task that does not exist is not an error.
func cleanLaunchResidue(stateDir string, stderr io.Writer) error {
	task := schedulerTaskName(stateDir)
	if out, err := schtasksCommand("/Delete", "/TN", task, "/F").CombinedOutput(); err != nil {
		// "cannot find the file" is the normal answer for a direct start.
		if !strings.Contains(strings.ToLower(string(out)), "cannot find") {
			fmt.Fprintf(stderr, "fleet: schtasks /Delete %s: %v: %s\n", task, err, strings.TrimSpace(string(out)))
		}
	}
	bat := filepath.Join(Dir(stateDir), "serve.cmd")
	// cmd.exe can still hold the batch open for a moment after the task has
	// finished, and a single os.Remove then fails with a sharing violation and
	// leaves the file this is meant to remove. Retry briefly.
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := os.Remove(bat)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// batchSafe reports whether a path is safe inside a double-quoted argument
// of a cmd.exe batch file. A batch file has no general escaping: a double
// quote would end the argument, a percent would be expanded as a variable,
// and the rest could start a command or a redirection.
//
// Non-ASCII is refused too. The batch is written as UTF-8 and cmd.exe reads
// it in the console's OEM code page, so a path with a character outside
// ASCII reaches the server as a different path: the scheduler start then
// fails with "fleet is disabled", which names the wrong cause and is what a
// non-ASCII profile directory used to meet. Refusing here names it.
func batchSafe(path string) error {
	if path == "" {
		return errors.New("is empty")
	}
	if strings.ContainsAny(path, "\"%&|<>^!$\r\n") {
		return errors.New("contains a character that is not safe in a batch file")
	}
	// cmd.exe does not reliably start a program, or open a file, whose
	// quoted path uses forward slashes.
	if strings.Contains(path, "/") {
		return errors.New("uses '/' separators; a batch file needs backslashes")
	}
	for _, r := range path {
		if r > 127 {
			return errors.New("contains a non-ASCII character, which cmd.exe cannot carry through a batch file; set INCODA_DIR to an ASCII path")
		}
	}
	return nil
}
