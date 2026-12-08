//go:build !windows

package cli

import (
	"os/exec"
	"testing"
)

// assertStartedDetached is the Unix half of the check that the scheduler's
// server is started detached: the start asks for a session of its own, which
// is what makes it outlive the session that started it. Windows uses a
// creation flag instead, asserted in fleet_serve_windows_test.go.
func assertStartedDetached(t *testing.T, built *exec.Cmd) {
	t.Helper()
	if built.SysProcAttr == nil || !built.SysProcAttr.Setsid {
		t.Fatalf("the server must be started in a session of its own, got %+v", built.SysProcAttr)
	}
}
