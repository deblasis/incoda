//go:build windows

package fleet

import (
	"context"
	"os/exec"
	"testing"
)

// The fleet server runs detached, with no console (DetachServer). A console
// program it starts without CREATE_NO_WINDOW is given a console of its own by
// Windows, which on an interactive desktop is a new terminal window. Every
// child the server can spawn must therefore carry HideWindow and CREATE_NO_WINDOW.
func requireNoConsole(t *testing.T, name string, cmd *exec.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatalf("%s: no command", name)
	}
	if cmd.SysProcAttr == nil {
		t.Fatalf("%s: SysProcAttr is nil; the child would get a console window of its own", name)
	}
	if !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("%s: want HideWindow and CREATE_NO_WINDOW, got %+v", name, cmd.SysProcAttr)
	}
}

func TestFleetSpawnsCarryNoConsoleWindow(t *testing.T) {
	ctx := context.Background()
	const exe = `C:\Program Files\Tailscale\tailscale.exe`
	requireNoConsole(t, "whois", whoisCommand(ctx, exe, "100.105.249.52"))
	requireNoConsole(t, "tailscale status", tailnetStatusCommand(ctx, exe))
	requireNoConsole(t, "kill", killCommand(ctx, `C:\Program Files\incoda\incoda.exe`,
		[]string{"kill", "--queue", "q", "--pid", "1", "--reason", "r"}))
	requireNoConsole(t, "schtasks", schtasksCommand("/Query", "/TN", "t"))
}
