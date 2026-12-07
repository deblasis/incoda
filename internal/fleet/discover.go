package fleet

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"
)

// DiscoverDeps are the seams discovery takes so a test never needs a tailnet,
// a real peer, or a network.
type DiscoverDeps struct {
	Tailnet     func(context.Context) (Tailnet, error)
	HTTP        *http.Client
	Concurrency int
	Timeout     time.Duration
}

// Discover builds the peer list: Tailscale when enabled and available, then
// manual entries, deduped. Tailscale failure is reported per call but never
// removes the manual peers.
type Discovery struct {
	Peers     []Probe
	Tailscale string // "" or the reason discovery was skipped/failed
}

// Discover probes every candidate and returns the reachable state. The local
// node is excluded by address and name.
func Discover(ctx context.Context, cfg Config, localName string, deps DiscoverDeps) Discovery {
	res := Discovery{}
	var manual []Candidate
	if cfg.DiscoveryEnabled() {
		deps = deps.withDefaults()
		t, err := deps.Tailnet(ctx)
		if err != nil {
			res.Tailscale = err.Error()
		} else {
			manual = ManualCandidates(cfg)
			cands := ExcludeSelf(t.Peers, t.Self, localName)
			merged := MergeCandidates(cands, manual)
			res.Peers = ProbeAll(ctx, merged, deps)
			return res
		}
	}
	res.Peers = ProbeAll(ctx, ManualCandidates(cfg), deps.withDefaults())
	return res
}

// Resolve returns the candidate for one peer name, probing the list first.
func Resolve(ctx context.Context, cfg Config, localName, peer string, deps DiscoverDeps) (Probe, Discovery) {
	d := Discover(ctx, cfg, localName, deps)
	for _, p := range d.Peers {
		if equalFold(p.Name, peer) {
			return p, d
		}
	}
	return Probe{}, d
}

func (d DiscoverDeps) withDefaults() DiscoverDeps {
	if d.Tailnet == nil {
		d.Tailnet = TailnetStatus
	}
	if d.HTTP == nil {
		d.HTTP = defaultHTTPClient()
	}
	if d.Concurrency <= 0 {
		d.Concurrency = 16
	}
	if d.Timeout <= 0 {
		d.Timeout = 600 * time.Millisecond
	}
	return d
}

// ProbeAll asks every candidate for its public health, bounded in parallel.
// The result order is stable (by name) so output does not depend on timing.
func ProbeAll(ctx context.Context, cs []Candidate, deps DiscoverDeps) []Probe {
	deps = deps.withDefaults()
	out := make([]Probe, len(cs))
	sem := make(chan struct{}, deps.Concurrency)
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Add(1)
		go func(i int, c Candidate) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = probe(ctx, c, deps)
		}(i, c)
	}
	wg.Wait()
	// A tailnet peer with no fleet listener is just a machine that does not
	// run incoda; listing it would bury the peers that do. Manual entries
	// stay even when down: the user asked for that address and needs the
	// failure named.
	kept := out[:0]
	for _, p := range out {
		if !p.Reachable && p.Source == SourceTailscale {
			continue
		}
		kept = append(kept, p)
	}
	out = kept
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Name, out[j].Name
		if equalFold(a, b) {
			return out[i].Address() < out[j].Address()
		}
		return lower(a) < lower(b)
	})
	return out
}

func probe(ctx context.Context, c Candidate, deps DiscoverDeps) Probe {
	p := Probe{Candidate: c}
	pctx, cancel := context.WithTimeout(ctx, deps.Timeout)
	defer cancel()
	start := time.Now()
	cl := NewClientURL(c.URL(), c.Token)
	cl.SetHTTP(deps.HTTP)
	h, err := cl.Health(pctx)
	p.Latency = time.Since(start)
	if err != nil {
		p.Err = err.Error()
		return p
	}
	p.Reachable = true
	p.Version = h.Version
	p.RemoteControl = h.RemoteControl
	// The configured name is the address a person uses (incoda peers NAME,
	// fleet add/rm). The health name is informational only: letting it
	// rename a manual entry would make the entry unaddressable.
	return p
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func equalFold(a, b string) bool { return lower(a) == lower(b) }
