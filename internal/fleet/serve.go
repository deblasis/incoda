package fleet

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/deblasis/incoda/internal/report"
)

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
	var self []string
	if t, err := TailnetStatus(ctx); err == nil {
		self = t.Self
	} else {
		fmt.Fprintf(stderr, "fleet: tailscale discovery unavailable: %v\n", err)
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
