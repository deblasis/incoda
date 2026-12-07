package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/colorize"
	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/textsafe"
)

type remoteRunParams struct {
	Peer      string
	Dir       string
	Keys      []string
	Pools     []string
	Slots     int
	Exclusive bool
	Reason    string
	Owner     string
	Command   []string
	Wait      string
	MaxRun    string
	Stall     string
	MaxCPUPct float64
	IdleFor   string
}

// dispatchRemote sends a job to a peer and records it locally so `status`
// and `queues` can name the remote work afterward. The job outlives this
// command; the peer's ticket is the source of truth from here.
//
// Every string that came off the peer is escaped before it is printed or
// stored: the peer is authenticated, not trusted with this terminal.
func dispatchRemote(ctx context.Context, params remoteRunParams, stderr io.Writer, p colorize.Palette) error {
	dir, cfg, err := fleetConfig()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	pr, _ := fleet.Resolve(ctx, cfg, fleet.PeerName(), params.Peer, fleet.DiscoverDeps{})
	name := textsafe.Escape(pr.Name)
	if pr.Name == "" {
		return usagef("no peer named %q; run incoda peers to see what is discoverable", params.Peer)
	}
	if !pr.Reachable {
		return exitWith(ExitPeerUnreachable, "REMOTE %s at %s is unreachable: %s", name, textsafe.Escape(pr.Address()), textsafe.Escape(pr.Err))
	}
	if pr.Token == "" {
		hint := fmt.Sprintf("incoda fleet add %s %s --token -", name, textsafe.Escape(pr.Address()))
		return exitWith(ExitFleetRefused, "REMOTE %s has no token on this machine; add one first: %s", name, hint)
	}
	if !pr.RemoteControl {
		return exitWith(ExitFleetRefused, "REMOTE %s has remote control disabled (on that machine: incoda fleet remote on)", name)
	}
	req := fleet.RunRequest{
		Queues: params.Keys, Pools: params.Pools, Slots: params.Slots, Exclusive: params.Exclusive,
		Reason: params.Reason, Owner: params.Owner, Dir: params.Dir, Command: params.Command,
		Wait: params.Wait, MaxRun: params.MaxRun, Stall: params.Stall,
		MaxCPUPct: params.MaxCPUPct, IdleFor: params.IdleFor,
	}
	cl := fleet.NewClient(pr.Candidate)
	defer cl.Close()
	res, err := cl.Run(ctx, req)
	if err != nil {
		return fleetError(err, pr.Name)
	}
	// The client refused anything malformed, so what is recorded and printed
	// here is a real job id, a valid queue key and a positive pid.
	rec := fleet.Dispatched{
		Peer: name, Job: res.Job, Queue: res.Queue, PID: res.PID,
		Command: params.Command, Owner: params.Owner, Started: textsafe.Escape(res.Started),
		At: time.Now().UnixNano(),
	}
	if err := fleet.RecordDispatched(dir, rec); err != nil {
		fmt.Fprintf(stderr, "incoda: could not record the remote job locally: %v\n", err)
	}
	fmt.Fprintf(stderr, "%s job %s started on %s %s (queue %s, pid %d)\n",
		p.BoldYellow("fleet:"), p.Bold(res.Job), p.BoldYellow("REMOTE"), p.Bold(name), res.Queue, res.PID)
	fmt.Fprintf(stderr, "%s\n", p.Dim("output: incoda peers "+name+" --job "+res.Job+" · status: incoda peers "+name))
	return nil
}

// killRemote sends a kill to a peer. The peer's own `incoda kill` exit code
// is passed through unchanged, so a caller sees the same 120/124/125 it would
// see locally; its output is escaped on the way past.
func killRemote(peer, queue string, pid int, reason string, wait time.Duration, force bool, stdout io.Writer) error {
	_, cfg, err := fleetConfig()
	if err != nil {
		return err
	}
	// The peer gives a kill MaxRemoteKillWait+5s, so the controller must not cut
	// the request before a wait the peer accepted could finish.
	ctx, cancel := context.WithTimeout(context.Background(), fleet.MaxRemoteKillWait+15*time.Second)
	defer cancel()
	pr, _ := fleet.Resolve(ctx, cfg, fleet.PeerName(), peer, fleet.DiscoverDeps{})
	name := textsafe.Escape(pr.Name)
	if pr.Name == "" {
		return usagef("no peer named %q; run incoda peers", peer)
	}
	if !pr.Reachable {
		return exitWith(ExitPeerUnreachable, "REMOTE %s at %s is unreachable: %s", name, textsafe.Escape(pr.Address()), textsafe.Escape(pr.Err))
	}
	if pr.Token == "" {
		hint := fmt.Sprintf("incoda fleet add %s %s --token -", name, textsafe.Escape(pr.Address()))
		return exitWith(ExitFleetRefused, "REMOTE %s has no token on this machine; add one first: %s", name, hint)
	}
	if wait > fleet.MaxRemoteKillWait {
		return usagef("--wait %s is longer than a remote kill can honour (at most %s); run the kill on %s itself", wait, fleet.MaxRemoteKillWait, name)
	}
	cl := fleet.NewClient(pr.Candidate)
	defer cl.Close()
	res, err := cl.Kill(ctx, fleet.KillRequest{
		Queue: queue, PID: pid, Reason: reason, Force: force, Wait: wait.String(),
	})
	if err != nil {
		return fleetError(err, pr.Name)
	}
	if res.Output != "" {
		// Line by line: a newline is structure, not an escape sequence, and
		// escaping it printed a normal multi-line kill result as one line of
		// \x0a. Everything else a peer sends is still escaped.
		for _, line := range strings.Split(strings.TrimSuffix(res.Output, "\n"), "\n") {
			fmt.Fprintln(stdout, textsafe.Escape(line))
		}
	}
	if res.ExitCode != 0 {
		return &exitCode{code: res.ExitCode, msg: fmt.Sprintf("REMOTE %s: kill exited %d", name, res.ExitCode)}
	}
	fmt.Fprintf(stdout, "REMOTE %s: kill accepted\n", name)
	return nil
}

func fleetConfig() (string, fleet.Config, error) {
	dir, err := lane.StateDir()
	if err != nil {
		return "", fleet.Config{}, exitWith(ExitState, "cannot resolve state directory: %v", err)
	}
	cfg, err := fleet.LoadConfig(dir)
	if err != nil {
		return "", fleet.Config{}, exitWith(ExitState, "%v", err)
	}
	return dir, cfg, nil
}
