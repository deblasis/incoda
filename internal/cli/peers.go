package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/colorize"
	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/textsafe"
)

// peersDiscoveryDeps is the seam CLI tests use for a fake tailnet and fake
// peer transport. Production leaves it zero, so every field takes its default.
var peersDiscoveryDeps fleet.DiscoverDeps

// cmdPeers lists the fleet as this instance sees it, or opens one peer's
// queues. Every remote row is labelled REMOTE; the local instance is LOCAL.
// A remote view is read-only unless the peer is configured with a token and
// has remote control enabled.
func cmdPeers(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("peers", stderr)
	asJSON := fs.Bool("json", false, "emit the machine-readable peer list")
	job := fs.String("job", "", "print a fleet-dispatched job's captured output from this peer")
	timeout := fs.Duration("timeout", 8*time.Second, "how long to wait for the peer")
	noColor := fs.Bool("no-color", false, "never emit ANSI color, even on a terminal (the NO_COLOR environment variable does the same)")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: incoda peers [NAME] [--json] [--job ID] [--timeout 8s]\n\n")
		fs.PrintDefaults()
	}
	// The name may come before the flags, as in `incoda peers hermes --json`.
	// Go's flag package stops at the first positional, so lift it out first.
	name := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name = strings.TrimSpace(args[0])
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: "bad flags for peers"}
	}
	if fs.NArg() > 1 || (name != "" && fs.NArg() > 0) {
		return usagef("peers takes at most one peer name")
	}
	if name == "" && fs.NArg() == 1 {
		name = strings.TrimSpace(fs.Arg(0))
	}
	dir, err := lane.StateDir()
	if err != nil {
		return exitWith(ExitState, "cannot resolve state directory: %v", err)
	}
	cfg, err := fleet.LoadConfig(dir)
	if err != nil {
		return exitWith(ExitState, "%v", err)
	}
	ensureFleetServer(stderr)
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	p := paletteFor(stdout, *noColor)

	if *job != "" {
		if name == "" {
			return usagef("peers --job needs the peer name too")
		}
		return peersOutput(ctx, dir, cfg, name, *job, stdout)
	}
	if name != "" {
		return peersDetail(ctx, dir, cfg, name, stdout, stderr, p)
	}
	d := fleet.Discover(ctx, cfg, fleet.PeerName(), peersDiscoveryDeps)
	if *asJSON {
		return peersJSONOut(dir, cfg, d, stdout)
	}
	renderPeers(stdout, p, dir, cfg, d)
	return nil
}

func peersJSONOut(dir string, cfg fleet.Config, d fleet.Discovery, stdout io.Writer) error {
	type row struct {
		Name          string `json:"name"`
		Address       string `json:"address,omitempty"`
		Source        string `json:"source"`
		Local         bool   `json:"local,omitempty"`
		Reachable     bool   `json:"reachable"`
		Version       string `json:"version,omitempty"`
		RemoteControl bool   `json:"remote_control,omitempty"`
		Token         bool   `json:"token_configured,omitempty"`
		Error         string `json:"error,omitempty"`
	}
	out := struct {
		Local     row    `json:"local"`
		Peers     []row  `json:"peers"`
		Discovery string `json:"discovery_warning,omitempty"`
	}{Peers: []row{}}
	localHealth, localUp := fleet.LocalHealth(context.Background(), dir)
	out.Local = row{
		Name:      fleet.PeerName(),
		Source:    "local",
		Local:     true,
		Reachable: localUp,
		Version:   localHealth.Version,
	}
	out.Discovery = d.Tailscale
	for _, pr := range d.Peers {
		out.Peers = append(out.Peers, row{
			Name:          pr.Name,
			Address:       pr.Address(),
			Source:        string(pr.Source),
			Reachable:     pr.Reachable,
			Version:       pr.Version,
			RemoteControl: pr.RemoteControl,
			Token:         pr.Token != "",
			Error:         pr.Err,
		})
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func renderPeers(w io.Writer, p colorize.Palette, dir string, cfg fleet.Config, d fleet.Discovery) {
	localHealth, localUp := fleet.LocalHealth(context.Background(), dir)
	localAddr := "127.0.0.1"
	if st, err := fleet.ReadServerState(dir); err == nil {
		if a, ok := st.LoopbackAddr(); ok {
			localAddr = a
		}
	}
	localState := "fleet disabled"
	if cfg.Enabled {
		if localUp {
			localState = "running"
		} else {
			localState = "server not running"
		}
	}
	fmt.Fprintf(w, "%s  %s\n", p.Bold("incoda peers"), p.Dim("· local instance on "+fleet.PeerName()))
	if d.Tailscale != "" {
		fmt.Fprintf(w, "%s\n", p.Dim("tailscale discovery unavailable: "+textsafe.Escape(d.Tailscale)))
	}
	if len(d.Peers) == 0 {
		fmt.Fprintf(w, "\n%s\n", p.Dim("no remote peers discovered; add one with: incoda fleet add NAME HOST[:PORT] [--token TOKEN]"))
	} else {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "%s %s %s %s %s %s %s\n",
			p.Bold(pad("KIND", 8)), p.Bold(pad("NAME", 20)), p.Bold(pad("SOURCE", 17)),
			p.Bold(pad("ADDRESS", 24)), p.Bold(pad("INCODA", 8)), p.Bold(pad("CONTROL", 10)), p.Bold("STATE"))
	}
	fmt.Fprintf(w, "%s %s %s %s %s %s %s\n",
		p.BoldGreen(pad("LOCAL", 8)), p.Bold(pad(fleet.PeerName(), 20)),
		p.Dim(pad("this node", 17)), p.Dim(pad(localAddr, 24)),
		pad(shortVersion(localHealth.Version), 8), p.Dim(pad("local", 10)), localState)
	for _, pr := range d.Peers {
		kind, state := p.BoldYellow(pad("REMOTE", 8)), p.Green("ready")
		if !pr.Reachable {
			kind, state = p.Yellow(pad("REMOTE", 8)), p.Red("unreachable")
		}
		control := p.Dim(pad("read-only", 10))
		if pr.Token != "" && pr.RemoteControl {
			control = p.Green(pad("control", 10))
		} else if pr.Token != "" {
			control = p.Yellow(pad("token, off", 10))
		}
		safeName := textsafe.Escape(pr.Name)
		fmt.Fprintf(w, "%s %s %s %s %s %s %s\n",
			kind, p.Bold(pad(safeName, 20)), p.Dim(pad(pr.RemoteLabel(), 17)),
			pad(textsafe.Escape(pr.Address()), 24), pad(shortVersion(textsafe.Escape(pr.Version)), 8), control, state)
		if pr.Err != "" {
			fmt.Fprintf(w, "         %s\n", p.Dim(textsafe.Escape(pr.Err)))
		}
	}
	fmt.Fprintf(w, "\n%s\n", p.Dim("detail: incoda peers NAME · output: incoda peers NAME --job ID · control needs the peer's token"))
}

// pad keeps the CLI table aligned after color is applied: the escapes are
// added around an already-padded cell, so %-*s byte counting never sees them.
func pad(s string, w int) string {
	if len(s) >= w {
		return s
	}
	return s + strings.Repeat(" ", w-len(s))
}

func peersDetail(ctx context.Context, dir string, cfg fleet.Config, name string, stdout, stderr io.Writer, p colorize.Palette) error {
	if strings.EqualFold(name, "local") || strings.EqualFold(name, fleet.PeerName()) {
		rep, err := buildReport("", true, 8)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s  %s  %s\n\n", p.BoldGreen("LOCAL"), p.Bold(rep.Host), p.Dim(rep.Version+" · this machine"))
		renderReport(stdout, p, rep, nil)
		return nil
	}
	pr, _ := fleet.Resolve(ctx, cfg, fleet.PeerName(), name, peersDiscoveryDeps)
	if pr.Name == "" {
		return usagef("no peer named %q; run incoda peers to see what is discoverable", name)
	}
	if !pr.Reachable {
		return exitWith(ExitPeerUnreachable, "REMOTE %s at %s is unreachable: %s", textsafe.Escape(pr.Name), textsafe.Escape(pr.Address()), textsafe.Escape(pr.Err))
	}
	cl := fleet.NewClient(pr.Candidate)
	defer cl.Close()
	statusCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rep, err := cl.Status(statusCtx)
	if err != nil {
		return fleetError(err, pr.Name)
	}
	rep = fleet.SanitizeReport(rep)
	badge := p.BoldYellow("REMOTE")
	if pr.Token == "" || !pr.RemoteControl {
		badge += " " + p.Dim("(read-only)")
	}
	fmt.Fprintf(stdout, "%s  %s  %s\n\n", badge, p.Bold(textsafe.Escape(pr.Name)), p.Dim(textsafe.Escape(pr.Address())+" · incoda "+versionOrDash(rep.Version)))
	renderReport(stdout, p, rep, nil)
	return nil
}

func peersOutput(ctx context.Context, dir string, cfg fleet.Config, name, job string, stdout io.Writer) error {
	if !fleet.ValidJobID(job) {
		return usagef("invalid job id %q", job)
	}
	if strings.EqualFold(name, "local") || strings.EqualFold(name, fleet.PeerName()) {
		b, err := readLocalJobOutput(dir, job)
		if err != nil {
			return err
		}
		_, err = stdout.Write(b)
		return err
	}
	pr, _ := fleet.Resolve(ctx, cfg, fleet.PeerName(), name, peersDiscoveryDeps)
	if pr.Name == "" {
		return usagef("no peer named %q", name)
	}
	if !pr.Reachable {
		return exitWith(ExitPeerUnreachable, "REMOTE %s is unreachable: %s", textsafe.Escape(pr.Name), textsafe.Escape(pr.Err))
	}
	cl := fleet.NewClient(pr.Candidate)
	defer cl.Close()
	b, err := cl.Output(ctx, job)
	if err != nil {
		return fleetError(err, pr.Name)
	}
	_, err = stdout.Write(b)
	return err
}

func readLocalJobOutput(dir, job string) ([]byte, error) {
	b, err := os.ReadFile(fleet.JobsDir(dir) + "/" + job + ".log")
	if err != nil {
		return nil, exitWith(ExitState, "cannot read job output: %v", err)
	}
	// A job capture is the job's own bytes, printed as it wrote them, the
	// same as attach and the remote path. Escaping here mangled tabs and
	// doubled backslashes; the metadata around it is what gets escaped.
	return b, nil
}

func fleetError(err error, peer string) error {
	// Every branch below prints the name; escaping once here is what keeps
	// one of them from being the one that forgot.
	peer = textsafe.Escape(peer)
	var ae *fleet.APIError
	if errors.As(err, &ae) {
		switch {
		case ae.IsUnauthorized():
			return exitWith(ExitFleetRefused, "REMOTE %s needs this peer's token on this machine: incoda fleet add %s <host[:port]> --token - (%s)", peer, peer, ae.Message)
		case ae.IsForbidden() && !ae.IsRemoteDisabled():
			return exitWith(ExitFleetRefused, "REMOTE %s refused: %s", peer, ae.Message)
		case ae.IsRemoteDisabled():
			return exitWith(ExitFleetRefused, "REMOTE %s refused: %s", peer, ae.Message)
		case ae.Status == 400:
			return exitWith(ExitUsage, "REMOTE %s rejected the request: %s", peer, ae.Message)
		}
		// Any other HTTP status is still an answer: the peer is up and said
		// no (or could not serve the request). 134 is reserved for a peer
		// that did not answer at all.
		return exitWith(ExitFleetRefused, "REMOTE %s answered with an error: %s", peer, ae.Message)
	}
	return exitWith(ExitPeerUnreachable, "REMOTE %s: %v", peer, err)
}

func versionOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

// shortVersion is the table's width: a dev build's full pseudoversion would
// push every column off the row, and the release line is what identifies it.
func shortVersion(v string) string {
	v = strings.TrimSpace(versionOrDash(v))
	if i := strings.IndexByte(v, '-'); i > 0 {
		v = v[:i]
	}
	if len(v) > 12 {
		v = v[:11] + "…"
	}
	return v
}
