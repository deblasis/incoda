//go:build windows

package fleet

import (
	"os/exec"
	"syscall"
)

// hideConsole gives cmd no console window of its own. The fleet server runs
// detached, without a console (DetachServer), so a console program it spawns
// would otherwise have Windows allocate a new console - on an interactive
// desktop, a terminal window that steals the foreground. Every console child
// the server can start goes through this.
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
