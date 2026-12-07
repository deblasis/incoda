//go:build windows

package fleet

import (
	"os/exec"
	"syscall"
)

// detachDaemon starts the server without a console, in its own process group,
// so the terminal that triggered the autostart can close without taking the
// instance's fleet endpoint with it.
func detachDaemon(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
		CreationFlags: 0x00000008 | // DETACHED_PROCESS
			0x00000200 | // CREATE_NEW_PROCESS_GROUP
			0x08000000, // CREATE_NO_WINDOW
	}
}
