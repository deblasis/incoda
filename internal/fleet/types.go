package fleet

import (
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Source says where a peer entry came from. A peer can be both discovered and
// configured; the manual entry then supplies the token.
type Source string

const (
	SourceTailscale  Source = "tailscale"
	SourceManual     Source = "manual"
	SourceDiscovered Source = "tailscale+manual"
)

// Candidate is one addressable instance before it is probed.
type Candidate struct {
	Name   string
	Host   string
	Port   int
	Token  string
	Source Source
}

// Address is the dialable host:port.
func (c Candidate) Address() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// URL is the HTTP origin of the peer.
func (c Candidate) URL() string { return "http://" + c.Address() }

// RemoteLabel is the short, human-facing description of where the peer is.
func (c Candidate) RemoteLabel() string {
	switch c.Source {
	case SourceManual:
		return "manual"
	case SourceDiscovered:
		return "tailscale+manual"
	case SourceTailscale:
		return "tailscale"
	default:
		return string(c.Source)
	}
}

// Health is the public answer every instance gives about itself. It carries
// no job data, so discovery can probe peers before either side is trusted.
type Health struct {
	Schema        int    `json:"schema"`
	Name          string `json:"name"`
	Version       string `json:"version"`
	RemoteControl bool   `json:"remote_control"`
	Fleet         bool   `json:"fleet"`
	// Instance identifies the state directory behind the listener. A local
	// command never adopts a server with a different id, even when the port
	// and version happen to match.
	Instance string `json:"instance,omitempty"`
}

// Probe is one candidate's reachability as seen by discovery.
type Probe struct {
	Candidate
	Reachable     bool
	Version       string
	RemoteControl bool
	Latency       time.Duration
	Err           string
}

// PrivateTransportHost reports whether requests to host stay on a path that
// is already confidential: loopback, or a Tailscale address (the 100.64/10
// CGNAT range or the fd7a:115c:a1e0::/48 ULA range). Anything else gets a
// plaintext warning when a token is configured for it.
func PrivateTransportHost(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1]&0xc0 == 64 // 100.64.0.0/10
	}
	return ip.To16() != nil && ip[0] == 0xfd && ip[1] == 0x7a && ip[2] == 0x11 && ip[3] == 0x5c && ip[4] == 0xa1 && ip[5] == 0xe0 // fd7a:115c:a1e0::/48
}

// HostName is this machine's name as peers will show it.
func HostName() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "unknown"
	}
	return h
}

// PeerName is the display name of this instance.
func PeerName() string { return HostName() }
