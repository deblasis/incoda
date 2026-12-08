//go:build windows

package cli

import (
	"os/exec"
	"testing"
)

// assertStartedDetached is the Windows half of the check that the scheduler's
// server is started with no console: the start asks for DETACHED_PROCESS.
// The flag has no equivalent field on Unix, so it is asserted only here.
func assertStartedDetached(t *testing.T, built *exec.Cmd) {
	t.Helper()
	if built.SysProcAttr == nil || built.SysProcAttr.CreationFlags&0x00000008 == 0 {
		t.Fatalf("the server must be started detached from any console, got %+v", built.SysProcAttr)
	}
}
