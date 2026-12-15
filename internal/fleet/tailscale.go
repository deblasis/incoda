package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/textsafe"
)

// ErrTailscaleAbsent is returned when no tailscale binary can be found. It is
// not a failure of the fleet feature: manual peers are the fallback.
var ErrTailscaleAbsent = errors.New("tailscale is not installed or not on PATH")

// Tailnet is one `tailscale status --json` answer in the shape discovery and
// the listener need: this node's addresses and the online peers.
type Tailnet struct {
	Self  []string
	Peers []Candidate
}

type tsNode struct {
	HostName     string   `json:"HostName"`
	DNSName      string   `json:"DNSName"`
	OS           string   `json:"OS"`
	Online       bool     `json:"Online"`
	TailscaleIPs []string `json:"TailscaleIPs"`
}

type tsStatus struct {
	Self tsNode            `json:"Self"`
	Peer map[string]tsNode `json:"Peer"`
}

// ParseTailnetStatus turns the tailscale JSON into candidates. Only online
// peers with an address survive; an offline node's incoda cannot answer.
func ParseTailnetStatus(b []byte) (Tailnet, error) {
	var st tsStatus
	if err := json.Unmarshal(b, &st); err != nil {
		return Tailnet{}, fmt.Errorf("tailscale status: %w", err)
	}
	t := Tailnet{Self: cleanIPs(st.Self.TailscaleIPs)}
	for _, p := range st.Peer {
		if !p.Online {
			continue
		}
		ip := preferredIP(p.TailscaleIPs)
		if ip == "" {
			continue
		}
		name := strings.TrimSpace(p.HostName)
		if name == "" {
			// The DNS name is a full tailnet FQDN; the first label is the
			// node a person and a manual config entry call it.
			dns := strings.TrimSuffix(strings.TrimSpace(p.DNSName), ".")
			if i := strings.IndexByte(dns, '.'); i > 0 {
				dns = dns[:i]
			}
			name = dns
		}
		if name == "" {
			name = ip
		}
		t.Peers = append(t.Peers, Candidate{
			Name:   textsafe.Escape(name),
			Host:   ip,
			Port:   DefaultPort,
			Source: SourceTailscale,
		})
	}
	return t, nil
}

func cleanIPs(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
			out = append(out, ip.String())
		}
	}
	return out
}

// preferredIP picks IPv4 when both families are present: an IPv4 tailnet
// address is the one every listener binds without extra quoting, and the
// transport is the same WireGuard path either way.
func preferredIP(in []string) string {
	var v6 string
	for _, s := range in {
		ip := net.ParseIP(strings.TrimSpace(s))
		if ip == nil {
			continue
		}
		if ip.To4() != nil {
			return ip.String()
		}
		if v6 == "" {
			v6 = ip.String()
		}
	}
	return v6
}

// TailnetStatus shells out to the local tailscale client. The call is bounded
// so a wedged daemon cannot hang a command.
func TailnetStatus(ctx context.Context) (Tailnet, error) {
	bin, ok := tailscaleBinary()
	if !ok {
		return Tailnet{}, ErrTailscaleAbsent
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	b, err := tailnetStatusCommand(ctx, bin).Output()
	if err != nil {
		return Tailnet{}, fmt.Errorf("tailscale status: %w", err)
	}
	return ParseTailnetStatus(b)
}

// tailnetStatusCommand builds the `tailscale status` call. The fleet server
// runs without a console, so the child must not be given one (see hideConsole).
func tailnetStatusCommand(ctx context.Context, bin string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, "status", "--json")
	cmd.Stderr = nil
	hideConsole(cmd)
	return cmd
}

// tailscaleBinary finds the client without relying on the shell's PATH alone.
// The Windows installer does not add itself to PATH, and the macOS app ships
// the CLI inside the bundle, so both get an explicit fallback.
func tailscaleBinary() (string, bool) {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p, true
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			candidates = append(candidates, filepath.Join(pf, "Tailscale", "tailscale.exe"))
		}
		candidates = append(candidates, `C:\Program Files\Tailscale\tailscale.exe`)
	case "darwin":
		candidates = append(candidates, "/Applications/Tailscale.app/Contents/MacOS/Tailscale")
	default:
		candidates = append(candidates, "/usr/bin/tailscale", "/usr/local/bin/tailscale", "/opt/homebrew/bin/tailscale")
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return "", false
}

// ManualCandidates is the configured peer list in candidate form.
func ManualCandidates(cfg Config) []Candidate {
	out := make([]Candidate, 0, len(cfg.Peers))
	for _, p := range cfg.Peers {
		port := p.Port
		if port == 0 {
			port = cfg.EffectivePort()
		}
		out = append(out, Candidate{
			Name:   strings.TrimSpace(p.Name),
			Host:   strings.TrimSpace(p.Host),
			Port:   port,
			Token:  p.Token,
			Source: SourceManual,
		})
	}
	return out
}

// MergeCandidates dedupes discovered and manual peers. A manual entry that
// matches a discovered peer by name or address wins the address and supplies
// the token; the result is one row, never two.
func MergeCandidates(discovered, manual []Candidate) []Candidate {
	var out []Candidate
	byName := map[string]int{}
	byHost := map[string]int{}

	add := func(c Candidate, allowReplace bool) {
		key := strings.ToLower(strings.TrimSpace(c.Name))
		hkey := hostPortKey(c.Host, c.Port)
		idx := -1
		if key != "" {
			if i, ok := byName[key]; ok {
				idx = i
			}
		}
		if idx < 0 && hkey != "" {
			if i, ok := byHost[hkey]; ok {
				idx = i
			}
		}
		if idx < 0 {
			out = append(out, c)
			idx = len(out) - 1
			if key != "" {
				byName[key] = idx
			}
			if hkey != "" {
				byHost[hkey] = idx
			}
			return
		}
		if !allowReplace {
			return
		}
		// The manual entry is the explicit one: its address is dialled, and
		// its token is the credential for a peer discovery also found.
		prev := out[idx]
		// The manual entry is what the user typed and what fleet add/rm
		// address. It wins the display name as well as the token.
		if c.Name != "" {
			prev.Name = c.Name
		}
		if c.Host != "" {
			prev.Host = c.Host
		}
		if c.Port != 0 {
			prev.Port = c.Port
		}
		if c.Token != "" {
			prev.Token = c.Token
		}
		if prev.Source == SourceTailscale && c.Source == SourceManual {
			prev.Source = SourceDiscovered
		}
		out[idx] = prev
		if key != "" {
			byName[strings.ToLower(c.Name)] = idx
		}
		if hkey != "" {
			byHost[hkey] = idx
		}
	}

	for _, c := range discovered {
		add(c, false)
	}
	for _, c := range manual {
		add(c, true)
	}
	return out
}

// hostPortKey is the address identity for dedupe. Two instances can share a
// host (loopback with different ports, or two services on one box), so the
// port is part of the identity rather than noise.
func hostPortKey(host string, port int) string {
	h := NormalizeHost(host)
	if h == "" {
		return ""
	}
	return h + ":" + strconv.Itoa(port)
}

// ExcludeSelf removes the local node from a discovered list so `peers` does
// not show the machine the command runs on twice.
func ExcludeSelf(cs []Candidate, selfIPs []string, selfName string) []Candidate {
	self := map[string]bool{NormalizeHost(selfName): true}
	for _, ip := range selfIPs {
		self[NormalizeHost(ip)] = true
	}
	out := cs[:0]
	for _, c := range cs {
		if self[NormalizeHost(c.Host)] || self[NormalizeHost(c.Name)] {
			continue
		}
		out = append(out, c)
	}
	return out
}
