package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/colorize"
	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/textsafe"
)

// remoteView loads the local dispatch history and asks the peers what those
// jobs are doing now. It is best-effort: a slow peer is one row, never a
// blocked local command.
func remoteView(ctx context.Context) (fleet.RemoteView, bool) {
	dir, cfg, err := fleetConfig()
	if err != nil {
		return fleet.RemoteView{}, false
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	v := fleet.RemoteJobs(c, dir, cfg, fleet.PeerName(), fleet.DiscoverDeps{})
	return v, len(v.Jobs) > 0
}

// renderRemoteJobs is the human remote section of status. Every row says
// REMOTE, so a remote job can never be mistaken for a local one.
func renderRemoteJobs(w io.Writer, p colorize.Palette, v fleet.RemoteView) {
	jobs, hidden := visibleRemoteJobs(v)
	if len(jobs) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", p.Bold("remote (dispatched from this machine):"))
	if hidden > 0 {
		fmt.Fprintf(w, "  %s\n", p.Dim(fmt.Sprintf("%d older finished job(s) not shown; status --json has them", hidden)))
	}
	for _, j := range jobs {
		state := j.State
		switch j.State {
		case "running":
			state = p.Green(j.State)
		case "waiting":
			state = p.Yellow(j.State)
		case "unreachable", "refused", "failed":
			state = p.Red(j.State)
			if j.Error != "" {
				state += " " + p.Dim(textsafe.Escape(j.Error))
			}
		default:
			state = p.Dim(j.State)
		}
		cmd := textsafe.Escape(strings.Join(j.Command, " "))
		if len(cmd) > 60 {
			cmd = cmd[:57] + "..."
		}
		fmt.Fprintf(w, "  %s %s/%s  pid %d  %s  %s\n",
			p.BoldYellow("REMOTE"), textsafe.Escape(j.Peer), textsafe.Escape(j.Queue), j.PID, state, p.Dim(cmd))
		fmt.Fprintf(w, "         %s\n", p.Dim("job "+j.Job+" · output: incoda peers "+j.Peer+" --job "+j.Job))
	}
}

// visibleRemoteJobs keeps the section readable: every active or failed job,
// plus the five newest finished ones. status --json still carries the whole
// bounded history.
func visibleRemoteJobs(v fleet.RemoteView) ([]fleet.RemoteJob, int) {
	const finishedKeep = 5
	if len(v.Jobs) <= finishedKeep+7 {
		return v.Jobs, 0
	}
	keep := make([]bool, len(v.Jobs))
	finished := 0
	for i := len(v.Jobs) - 1; i >= 0; i-- {
		if v.Jobs[i].State != "finished" {
			keep[i] = true
			continue
		}
		if finished < finishedKeep {
			keep[i] = true
			finished++
		}
	}
	out := make([]fleet.RemoteJob, 0, len(v.Jobs))
	for i, j := range v.Jobs {
		if keep[i] {
			out = append(out, j)
		}
	}
	return out, len(v.Jobs) - len(out)
}

// renderRemoteQueues is the compact remote section of `queues`.
func renderRemoteQueues(w io.Writer, p colorize.Palette, v fleet.RemoteView) {
	jobs, _ := visibleRemoteJobs(v)
	if len(jobs) == 0 {
		return
	}
	byPeer := map[string][]fleet.RemoteJob{}
	var names []string
	for _, j := range jobs {
		key := j.Peer
		if _, ok := byPeer[key]; !ok {
			names = append(names, key)
		}
		byPeer[key] = append(byPeer[key], j)
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	fmt.Fprintln(w)
	for _, name := range names {
		parts := make([]string, 0, len(byPeer[name]))
		for _, j := range byPeer[name] {
			part := fmt.Sprintf("%s pid %d %s", textsafe.Escape(j.Queue), j.PID, j.State)
			if j.State == "running" {
				part = p.Green(part)
			} else if j.State == "waiting" {
				part = p.Yellow(part)
			}
			parts = append(parts, part)
		}
		fmt.Fprintf(w, "  %s %s  %s\n", p.BoldYellow("REMOTE"), p.Bold(textsafe.Escape(name)), strings.Join(parts, " · "))
	}
}
