//go:build !windows

package fleet

import (
	"os/exec"
	"syscall"
)

// detach puts the job in its own session so it outlives the server and is not
// tied to a terminal that closed.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
