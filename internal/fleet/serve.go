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
