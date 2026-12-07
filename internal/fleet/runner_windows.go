//go:build windows

package fleet

import (
	"os/exec"
	"syscall"
)

// detach starts the job without a console window and outside the server's
// process group, so closing the server's console does not end a running job.
const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow | createNewProcessGroup,
	}
}
