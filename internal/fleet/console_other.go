//go:build !windows

package fleet

import "os/exec"

// hideConsole is a no-op where a child has no console window to suppress.
func hideConsole(cmd *exec.Cmd) {}
