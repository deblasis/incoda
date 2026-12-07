//go:build !windows

package fleet

import (
	"os/exec"
	"syscall"
)

// detachDaemon puts the server in a new session with no controlling terminal.
func detachDaemon(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
