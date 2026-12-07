package fleet

import (
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
	"github.com/deblasis/incoda/internal/textsafe"
)

// SanitizeReport makes a peer's report safe to paint. A remote instance is
// authenticated, not trusted with the controller's terminal: any string it
// returns can carry control or bidi characters, and the watch screen writes
// those bytes straight to the terminal. Every human-readable field is escaped
// before rendering; keys and states stay verbatim because the view matches on
// them.
func SanitizeReport(r *report.Report) *report.Report {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Version = esc(r.Version)
	cp.StateDir = esc(r.StateDir)
	cp.StateDirSource = esc(r.StateDirSource)
	cp.Host = esc(r.Host)
	cp.Banner = esc(r.Banner)
	cp.Memory = sanitizeMemory(r.Memory)
	cp.CPU = sanitizeCPU(r.CPU)
	if r.Warnings != nil {
		cp.Warnings = make([]string, len(r.Warnings))
		for i, w := range r.Warnings {
			cp.Warnings[i] = esc(w)
		}
	}
	cp.Queues = make([]report.Queue, len(r.Queues))
	for i, q := range r.Queues {
		q.Dir = esc(q.Dir)
		q.ConfigError = esc(q.ConfigError)
		q.ProbeError = esc(q.ProbeError)
		q.Config.Description = esc(q.Config.Description)
		q.Config.Closed = esc(q.Config.Closed)
		q.Holders = sanitizeEntries(q.Holders)
		q.Waiting = sanitizeEntries(q.Waiting)
		if q.RecentEvents != nil {
			ev := make([]string, len(q.RecentEvents))
			for j, e := range q.RecentEvents {
				ev[j] = esc(e)
			}
			q.RecentEvents = ev
		}
		if q.UpstreamWaiting != nil {
			up := make([]report.UpstreamWaiting, len(q.UpstreamWaiting))
			for j, u := range q.UpstreamWaiting {
				u.Lane = esc(u.Lane)
				up[j] = u
			}
			q.UpstreamWaiting = up
		}
		cp.Queues[i] = q
	}
	return &cp
}

func sanitizeEntries(in []lane.Entry) []lane.Entry {
	if in == nil {
		return nil
	}
	out := make([]lane.Entry, len(in))
	for i, e := range in {
		e.PayloadError = esc(e.PayloadError)
		e.Ticket.Reason = esc(e.Ticket.Reason)
		e.Ticket.Owner = esc(e.Ticket.Owner)
		e.Ticket.Hostname = esc(e.Ticket.Hostname)
		e.Ticket.Dir = esc(e.Ticket.Dir)
		e.Ticket.Wait = esc(e.Ticket.Wait)
		if e.Ticket.Command != nil {
			cmd := make([]string, len(e.Ticket.Command))
			for j, c := range e.Ticket.Command {
				cmd[j] = esc(c)
			}
			e.Ticket.Command = cmd
		}
		if e.ProgramStatus != nil {
			r := *e.ProgramStatus
			r.App = esc(r.App)
			r.Title = esc(r.Title)
			r.Msg = esc(r.Msg)
			e.ProgramStatus = &r
		}
		out[i] = e
	}
	return out
}

func sanitizeMemory(m sysinfo.Memory) sysinfo.Memory {
	m.Source = esc(m.Source)
	return m
}

func sanitizeCPU(c sysinfo.CPU) sysinfo.CPU {
	c.Source = esc(c.Source)
	return c
}

func esc(s string) string {
	if s == "" {
		return s
	}
	return textsafe.Escape(s)
}
