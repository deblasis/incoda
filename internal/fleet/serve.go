package fleet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/deblasis/incoda/internal/report"
)

// TailnetAddresses returns the tailnet addresses this server should listen on,
// or why it must not start.
//
// Three cases, and the difference between the first two is the one that
// matters. Tailscale not installed is normal: fleet never requires it, and the
// server binds loopback only and starts. Tailscale installed but not answering
// is a fault: a server that came up on loopback here would be running and
// invisible to the fleet, and `fleet status` would report it running, which is
// what a peer sees when this node silently drops out of the fleet. So that case
// refuses, with tailscale's own error and the way out.
//
// An explicit bind names the addresses, so it never consults tailscale.
func TailnetAddresses(ctx context.Context, cfg Config, tailnet func(context.Context) (Tailnet, error)) ([]string, error) {
	if len(cfg.Bind) > 0 {
		return nil, nil
	}
	t, err := tailnet(ctx)
	if err != nil && !errors.Is(err, ErrTailscaleAbsent) {
		return nil, fmt.Errorf("tailscale is installed but did not answer, so there is no tailnet address to bind (%v); "+
			"start tailscale, or name the addresses with: incoda fleet bind", err)
	}
	// Tailscale absent is normal: fleet never requires it, and the server
	// binds loopback only. Tailscale present but naming no address is a
	// fault: `tailscale status --json` exits 0 with an empty Self when the
	// node is logged out or stopped, and a server that came up on loopback
	// here would be running and invisible to the fleet. So the condition to
	// refuse is "no address to bind", whichever way it is reached.
	if len(t.Self) == 0 && !errors.Is(err, ErrTailscaleAbsent) {
		return nil, errors.New("tailscale is installed but names no address for this machine (logged out, stopped, or not up yet), " +
			"so there is no tailnet address to bind; start tailscale, or name the addresses with: incoda fleet bind")
	}
	return t.Self, nil
}

// Serve runs this instance's fleet endpoint in the foreground. The CLI calls
// it from the hidden `fleet-serve` command that EnsureServer spawns; a person
// can also run it under their own supervisor.
func Serve(ctx context.Context, stateDir, version string, stderr io.Writer) error {
	// First act: remove whatever launching us left behind. On Windows a
	// start from inside a session job goes through the Task Scheduler, which
	// leaves a task definition and a batch file; the launcher removes them
	// once it sees us up, but it can be killed before that (an interrupted
	// SSH session, a Ctrl-C). We are the one process that knows we started,
	// so we tidy up ourselves and no launcher has to survive us.
	if err := cleanLaunchResidue(stateDir, stderr); err != nil {
		fmt.Fprintf(stderr, "fleet: could not remove the launcher's leftovers: %v\n", err)
	}
	cfg, err := LoadConfig(stateDir)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return ErrDisabled
	}
	tok, err := EnsureToken(stateDir)
	if err != nil {
		return err
	}
	self, err := TailnetAddresses(ctx, cfg, TailnetStatus)
	if err != nil {
		return err
	}
	s := NewServer(ServerOptions{
		StateDir:   stateDir,
		Version:    version,
		Config:     cfg,
		Token:      tok,
		TailnetIPs: self,
		TailnetOK:  TailnetWhois,
		Report: func() (*report.Report, error) {
			return report.Build(stateDir, version, nil, true, 8)
		},
		Runner: &ExecRunner{Exe: execSelf(), StateDir: stateDir},
		Logf: func(format string, args ...any) {
			fmt.Fprintf(stderr, "fleet: "+format+"\n", args...)
		},
	})
	return s.Serve(ctx)
}

func execSelf() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return "incoda"
}
