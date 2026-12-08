//go:build !windows

package fleet

import (
	"io"
	"os/exec"
	"syscall"
)

// DetachServer puts the server in a new session with no controlling terminal.
// On Unix that is already what makes it outlive the session that started it:
// verified on Linux and on macOS, where the server stays alive, reparented
// to init, after the SSH session that enabled it ends.
func DetachServer(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func detachDaemon(cmd *exec.Cmd) { DetachServer(cmd) }

// startDetached on Unix: setsid is the whole of it, so one attempt is all
// there is. The result is always a child of this process.
func startDetached(build func() *exec.Cmd) (*exec.Cmd, func(), error) {
	cmd := build()
	detachDaemon(cmd)
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd, nil, nil
}

// cleanLaunchResidue has nothing to do on Unix: setsid leaves no task and no
// batch file behind.
func cleanLaunchResidue(stateDir string, stderr io.Writer) error { return nil }

// sweepStaleLaunchResidue has nothing to sweep on Unix.
func sweepStaleLaunchResidue(stateDir string) {}
