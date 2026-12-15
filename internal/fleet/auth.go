package fleet

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"
)

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// isLoopback accepts "host:port" or a bare host.
func isLoopback(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func remoteIP(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

type tailnetEntry struct {
	ok    bool
	until time.Time
}

type tailnetCache struct {
	mu   sync.Mutex
	seen map[string]tailnetEntry
}

func newTailnetCache() *tailnetCache {
	return &tailnetCache{seen: map[string]tailnetEntry{}}
}

// ok caches positive answers for two minutes and negatives for thirty
// seconds. `tailscale whois` is a process spawn; a status screen polling a
// peer should not pay it on every request.
func (c *tailnetCache) ok(ctx context.Context, ip string, check func(context.Context, string) bool) bool {
	now := time.Now()
	c.mu.Lock()
	if e, found := c.seen[ip]; found && now.Before(e.until) {
		c.mu.Unlock()
		return e.ok
	}
	c.mu.Unlock()
	ok := check(ctx, ip)
	ttl := 30 * time.Second
	if ok {
		ttl = 2 * time.Minute
	}
	c.mu.Lock()
	c.seen[ip] = tailnetEntry{ok: ok, until: time.Now().Add(ttl)}
	c.mu.Unlock()
	return ok
}

// TailnetWhois answers whether ip belongs to a node the local tailscaled
// knows. The address is already the WireGuard-authenticated source; whois adds
// the daemon's own confirmation and fails closed when tailscale is absent.
func TailnetWhois(ctx context.Context, ip string) bool {
	bin, ok := tailscaleBinary()
	if !ok || net.ParseIP(ip) == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := whoisCommand(ctx, bin, ip).Output()
	if err != nil {
		return false
	}
	return ParseWhois(out)
}

// whoisCommand builds the `tailscale whois` call. The fleet server runs without
// a console, so the child must not be given one (see hideConsole).
func whoisCommand(ctx context.Context, bin, ip string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, "whois", "--json", ip)
	hideConsole(cmd)
	return cmd
}

// ParseWhois accepts the daemon's answer as either a numeric node ID (the
// shape tailscale 1.104 emits) or a string ID (older releases). An empty or
// missing Node fails closed.
func ParseWhois(out []byte) bool {
	var v struct {
		Node struct {
			ID json.RawMessage `json:"ID"`
		} `json:"Node"`
	}
	if json.Unmarshal(out, &v) != nil {
		return false
	}
	id := strings.TrimSpace(string(v.Node.ID))
	return id != "" && id != "null" && id != `""`
}
