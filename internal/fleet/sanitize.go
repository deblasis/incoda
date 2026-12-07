package fleet

import (
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
	"github.com/deblasis/incoda/internal/textsafe"
)

// SanitizeReport makes a peer's report safe to paint and safe to hold. A
// remote instance is authenticated, not trusted with the controller's
// terminal or its filesystem, so two different things happen here.
//
// Display: every human-readable field is escaped, because the watch screen
// and the status renderer write those bytes straight to the terminal and a
// control or bidi character would otherwise act on it. A queue key is the
// one string that stays verbatim, and it is safe to: lane.ValidateKey admits
// only letters, digits, '-', '_' and '.', so no key that survives can carry
// an escape. Validation is what makes it safe, not escaping.
//
// Filesystem: the report must not name a path the controller can open. A
// local report's queue directory is where its job captures live, and the
// status renderers read them; a peer's directory is the peer's, so it is
// cleared. A queue whose key is not a valid key is dropped, because the TUI
// derives a lane directory from the key and a traversal key would aim that
// at the controller's disk.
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
	queues := make([]report.Queue, 0, len(r.Queues))
	for _, q := range r.Queues {
		// The key is an identity the local view would turn into a path
		// (lane directory, status cache). Anything that is not a real key
		// is not a queue this controller can reason about.
		if err := lane.ValidateKey(q.Key); err != nil {
			continue
		}
		// A local report's Dir is its lane directory, where the job captures
		// live and where the status renderers read them. A peer's is the
		// peer's own path: it names nothing on the controller, and leaving it
		// in would let a peer aim the controller's file reads.
		q.Dir = ""
		q.ConfigError = esc(q.ConfigError)
		q.ProbeError = esc(q.ProbeError)
		q.Config.Description = esc(q.Config.Description)
		q.Config.Closed = esc(q.Config.Closed)
		q.Config.Pools = escAll(q.Config.Pools)
		q.Holders = sanitizeEntries(q.Holders)
		q.Waiting = sanitizeEntries(q.Waiting)
		q.RecentEvents = escAll(q.RecentEvents)
		if q.UpstreamWaiting != nil {
			up := make([]report.UpstreamWaiting, len(q.UpstreamWaiting))
			for j, u := range q.UpstreamWaiting {
				u.Lane = esc(u.Lane)
				up[j] = u
			}
			q.UpstreamWaiting = up
		}
		queues = append(queues, q)
	}
	cp.Queues = queues
	return &cp
}

func sanitizeEntries(in []lane.Entry) []lane.Entry {
	if in == nil {
		return nil
	}
	out := make([]lane.Entry, len(in))
	for i, e := range in {
		e.PayloadError = esc(e.PayloadError)
		e.Ticket.Queue = esc(e.Ticket.Queue)
		e.Ticket.Reason = esc(e.Ticket.Reason)
		e.Ticket.Owner = esc(e.Ticket.Owner)
		e.Ticket.Hostname = esc(e.Ticket.Hostname)
		e.Ticket.Dir = esc(e.Ticket.Dir)
		e.Ticket.Wait = esc(e.Ticket.Wait)
		e.Ticket.Via = escAll(e.Ticket.Via)
		e.Ticket.Command = escAll(e.Ticket.Command)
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
	m.Err = esc(m.Err)
	return m
}

func sanitizeCPU(c sysinfo.CPU) sysinfo.CPU {
	c.Source = esc(c.Source)
	c.Err = esc(c.Err)
	return c
}

func esc(s string) string {
	if s == "" {
		return s
	}
	return textsafe.Escape(s)
}

func escAll(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = esc(s)
	}
	return out
}
