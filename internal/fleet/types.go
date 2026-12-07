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
