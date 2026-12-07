package fleet

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/report"
)

// RemoteJob is one dispatched job as the local machine can still describe it
// after the dispatch command exited.
type RemoteJob struct {
	Peer    string   `json:"peer"`
	Queue   string   `json:"queue"`
	Job     string   `json:"job"`
	PID     int      `json:"pid"`
	State   string   `json:"state"` // running, waiting, finished, unreachable, unknown
	Command []string `json:"command,omitempty"`
	Started string   `json:"started,omitempty"`
	At      int64    `json:"at,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// RemoteView is the additive `fleet` object in status --json and the source
// of the human remote section.
type RemoteView struct {
	Jobs []RemoteJob `json:"jobs"`
}

// RemoteJobs polls the peers this machine dispatched to and resolves each
// job's current state. It never fails the caller: an unreachable peer is one
// row with its reason, not an empty view.
func RemoteJobs(ctx context.Context, stateDir string, cfg Config, localName string, deps DiscoverDeps) RemoteView {
	var out RemoteView
	list, err := LoadDispatched(stateDir)
	if err != nil || len(list) == 0 {
		return out
	}
	statuses := map[string]*report.Report{}
	errs := map[string]string{}
	clients := map[string]*Client{}
	defer func() {
		for _, c := range clients {
			c.Close()
		}
	}()
	seen := map[string]bool{}
	for _, d := range list {
		key := strings.ToLower(d.Peer)
		if seen[key] {
			continue
		}
		seen[key] = true
		c, ok := candidateForPeer(ctx, cfg, d.Peer)
		if !ok {
			errs[key] = "peer is no longer discoverable; add it with incoda fleet add"
			continue
		}
		pr := ProbeAll(ctx, []Candidate{c}, deps)
		if len(pr) == 0 || !pr[0].Reachable {
			if len(pr) > 0 {
				errs[key] = pr[0].Err
			} else {
				errs[key] = "unreachable"
			}
			continue
		}
		cl := NewClient(pr[0].Candidate)
		clients[key] = cl
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		rep, err := cl.Status(pctx)
		cancel()
		if err != nil {
			errs[key] = err.Error()
			continue
		}
		statuses[key] = rep
	}
	for _, d := range list {
		job := RemoteJob{
			Peer: d.Peer, Queue: d.Queue, Job: d.Job, PID: d.PID,
			Command: d.Command, Started: d.Started, At: d.At,
		}
		key := strings.ToLower(d.Peer)
		if e, bad := errs[key]; bad {
			job.State, job.Error = "unreachable", e
			out.Jobs = append(out.Jobs, job)
			continue
		}
		rep := statuses[key]
		if rep == nil {
			job.State = "unknown"
			out.Jobs = append(out.Jobs, job)
			continue
		}
		// Still in a queue: that is the truth, whatever an end record says.
		state := ""
		for _, q := range rep.Queues {
			for _, e := range q.Holders {
				if e.Ticket.PID == d.PID {
					state, job.Queue, job.Command = "running", q.Key, e.Ticket.Command
				}
			}
			for _, e := range q.Waiting {
				if e.Ticket.PID == d.PID {
					state, job.Queue, job.Command = "waiting", q.Key, e.Ticket.Command
				}
			}
		}
		if state == "" {
			// Gone from the queues. How it ended decides the word: a job the
			// peer's own run refused never ran, and must not read as one that
			// finished.
			state = "finished"
			jctx, jcancel := context.WithTimeout(ctx, 2*time.Second)
			end, ended, jerr := clients[key].Job(jctx, d.Job)
			jcancel()
			switch {
			case jerr != nil:
				state = "unknown"
				job.Error = jerr.Error()
			case ended && end.Refused:
				state = "refused"
				job.Error = "the peer's run refused the job before it took a lane; read why with: incoda peers " + d.Peer + " --job " + d.Job
			case ended && end.Exit != 0:
				state = "failed"
				job.Error = fmt.Sprintf("exit %d", end.Exit)
			}
		}
		job.State = state
		out.Jobs = append(out.Jobs, job)
	}
	return out
}

// candidateForPeer resolves one name without probing the whole tailnet: a
// manual entry first, then the tailscale status.
func candidateForPeer(ctx context.Context, cfg Config, name string) (Candidate, bool) {
	if p, ok := cfg.FindPeer(name); ok {
		port := p.Port
		if port == 0 {
			port = cfg.EffectivePort()
		}
		return Candidate{Name: p.Name, Host: p.Host, Port: port, Token: p.Token, Source: SourceManual}, true
	}
	if !cfg.DiscoveryEnabled() {
		return Candidate{}, false
	}
	t, err := TailnetStatus(ctx)
	if err != nil {
		return Candidate{}, false
	}
	for _, c := range t.Peers {
		if strings.EqualFold(c.Name, name) {
			c.Port = cfg.EffectivePort()
			return c, true
		}
	}
	return Candidate{}, false
}
