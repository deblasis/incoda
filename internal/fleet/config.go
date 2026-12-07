// Package fleet connects incoda instances across machines: discovery of
// peers, a read-only view of their queues, and opt-in remote control.
//
// State is per user and lives under <state>/fleet/. Nothing here changes the
// lane layout: tickets stay the only source of truth for what is running, and
// a remote run is an ordinary local run started on the peer.
package fleet

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/deblasis/incoda/internal/atomicfile"
	"github.com/deblasis/incoda/internal/textsafe"
)

// Schema is the on-disk config shape. It is bumped only for a breaking change.
const Schema = 1

// DefaultPort is the fleet listener's port. It is deliberately uncommon so an
// accidental collision with a development server is unlikely.
const DefaultPort = 47811

// Config is <state>/fleet/config.json. The zero value is a disabled fleet,
// which is what an existing installation has until it opts in.
type Config struct {
	Schema        int  `json:"schema"`
	Enabled       bool `json:"enabled"`
	RemoteControl bool `json:"remote_control"`
	// Discovery defaults to true when omitted. A pointer keeps "never set"
	// distinct from an explicit false.
	Discovery *bool    `json:"discovery,omitempty"`
	Port      int      `json:"port,omitempty"`
	Bind      []string `json:"bind,omitempty"`
	Peers     []Peer   `json:"peers,omitempty"`
}

// Peer is a manually configured instance. It is also where a token for a
// discovered peer lives: discovery supplies the address, the manual entry
// supplies the credential.
type Peer struct {
	Name  string `json:"name"`
	Host  string `json:"host"`
	Port  int    `json:"port,omitempty"`
	Token string `json:"token,omitempty"`
}

// DiscoveryEnabled reports the effective discovery setting.
func (c Config) DiscoveryEnabled() bool {
	return c.Discovery == nil || *c.Discovery
}

// EffectivePort is the configured port, or DefaultPort.
func (c Config) EffectivePort() int {
	if c.Port >= 1 && c.Port <= 65535 {
		return c.Port
	}
	return DefaultPort
}

// Fingerprint covers the settings a running server must restart to pick up.
// RemoteControl is read per request, but including it keeps one restart rule
// for every config edit.
func (c Config) Fingerprint() string {
	type fp struct {
		Enabled       bool
		RemoteControl bool
		Port          int
		Bind          []string
	}
	b, _ := json.Marshal(fp{c.Enabled, c.RemoteControl, c.EffectivePort(), c.Bind})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// instanceID names the state directory a server belongs to. Two users on one
// machine can run their own incoda on the same port; the id keeps one user's
// autostart, health probe or stop from adopting the other's server. It is a
// hash of the path, never a secret.
func instanceID(stateDir string) string {
	p := strings.ToLower(filepath.Clean(stateDir))
	sum := sha256.Sum256([]byte(p))
	return hex.EncodeToString(sum[:8])
}

// Dir is the fleet state directory.
func Dir(stateDir string) string { return filepath.Join(stateDir, "fleet") }

// ConfigPath is the fleet configuration file.
func ConfigPath(stateDir string) string { return filepath.Join(Dir(stateDir), "config.json") }

// TokenPath is this instance's inbound token.
func TokenPath(stateDir string) string { return filepath.Join(Dir(stateDir), "token") }

// ServerPath records the running server, when one is up.
func ServerPath(stateDir string) string { return filepath.Join(Dir(stateDir), "server.json") }

// JobsDir holds fleet-dispatched job captures and their index.
func JobsDir(stateDir string) string { return filepath.Join(Dir(stateDir), "jobs") }

// LogPath is the detached server's log.
func LogPath(stateDir string) string { return filepath.Join(Dir(stateDir), "server.log") }

// LoadConfig reads and validates the fleet configuration. A missing file is
// a disabled fleet, not an error: fleet is opt-in.
func LoadConfig(stateDir string) (Config, error) {
	c, err := ReadConfig(stateDir)
	if err != nil {
		return Config{}, err
	}
	if err := c.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", ConfigPath(stateDir), err)
	}
	return c, nil
}

// ReadConfig parses the fleet configuration without the cross-entry rules.
// `fleet rm` and `fleet status` use it so a config that breaks one of those
// rules (two peers on one address, a reserved name) can still be inspected
// and repaired instead of locking every fleet command out with 122.
func ReadConfig(stateDir string) (Config, error) {
	path := ConfigPath(stateDir)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{Schema: Schema}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if c.Schema == 0 {
		c.Schema = Schema
	}
	if c.Schema != Schema {
		return Config{}, fmt.Errorf("%s: unsupported fleet config schema %d (this incoda speaks %d)", path, c.Schema, Schema)
	}
	return c, nil
}

// SaveConfig writes the configuration atomically, creating <state>/fleet.
func SaveConfig(stateDir string, c Config) error {
	if c.Schema == 0 {
		c.Schema = Schema
	}
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(Dir(stateDir), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(ConfigPath(stateDir), b, 0o600)
}

// ReservedPeerNames are the names a manual peer may not take: `local`
// always, because `incoda peers local` is this machine's own view, and
// whatever the caller says this machine is called.
func ReservedPeerNames(self string) []string {
	return []string{"local", strings.TrimSpace(self)}
}

// Validate refuses a config that would make discovery ambiguous or bind an
// invalid address. Unknown/extra JSON fields are tolerated for forward
// compatibility.
//
// Two manual entries may not share an address under different names: the
// merge keeps one row per address, so the second would silently hide the
// first, and `fleet add` would still report success for it.
func (c Config) Validate() error {
	return c.validate(nil)
}

// ValidateWithSelf is Validate plus the reserved names of this machine.
func (c Config) ValidateWithSelf(self string) error {
	return c.validate(ReservedPeerNames(self))
}

func (c Config) validate(reserved []string) error {
	if c.Port != 0 && (c.Port < 1 || c.Port > 65535) {
		return fmt.Errorf("fleet port %d is outside 1-65535", c.Port)
	}
	for _, b := range c.Bind {
		host, port, err := SplitAddress(b, c.EffectivePort())
		if err != nil {
			return fmt.Errorf("fleet bind %q: %w", b, err)
		}
		if host == "" {
			return fmt.Errorf("fleet bind %q has no host", b)
		}
		if port < 1 || port > 65535 {
			return fmt.Errorf("fleet bind %q has an invalid port", b)
		}
	}
	seen := map[string]bool{}
	byAddr := map[string]string{}
	reservedNames := map[string]bool{}
	for _, r := range reserved {
		if r != "" {
			reservedNames[strings.ToLower(r)] = true
		}
	}
	for i, p := range c.Peers {
		if strings.TrimSpace(p.Name) == "" {
			return fmt.Errorf("fleet peer %d has no name", i+1)
		}
		if strings.TrimSpace(p.Host) == "" {
			return fmt.Errorf("fleet peer %q has no host", p.Name)
		}
		if err := textsafe.CheckWrite("fleet peer name", p.Name); err != nil {
			return err
		}
		if err := textsafe.CheckWrite("fleet peer host", p.Host); err != nil {
			return err
		}
		if p.Port != 0 && (p.Port < 1 || p.Port > 65535) {
			return fmt.Errorf("fleet peer %q has port %d outside 1-65535", p.Name, p.Port)
		}
		key := strings.ToLower(p.Name)
		if seen[key] {
			return fmt.Errorf("fleet peer name %q is listed twice", p.Name)
		}
		seen[key] = true
		if reservedNames[key] {
			return fmt.Errorf("fleet peer name %q is reserved: it names this machine's own view; choose another name", p.Name)
		}
		port := p.Port
		if port == 0 {
			port = c.EffectivePort()
		}
		addr := hostPortKey(p.Host, port)
		if addr != "" {
			if owner, taken := byAddr[addr]; taken {
				return fmt.Errorf("fleet peer %q has the same address as %q; one address is one peer (remove one, or give them different ports)", p.Name, owner)
			}
			byAddr[addr] = p.Name
		}
	}
	return nil
}

// AddPeer inserts or replaces a manual peer by case-insensitive name.
func (c *Config) AddPeer(p Peer) {
	p.Name = strings.TrimSpace(p.Name)
	for i := range c.Peers {
		if strings.EqualFold(c.Peers[i].Name, p.Name) {
			c.Peers[i] = p
			return
		}
	}
	c.Peers = append(c.Peers, p)
	sort.Slice(c.Peers, func(i, j int) bool {
		return strings.ToLower(c.Peers[i].Name) < strings.ToLower(c.Peers[j].Name)
	})
}

// RemovePeer deletes a manual peer by case-insensitive name.
func (c *Config) RemovePeer(name string) bool {
	out := c.Peers[:0]
	removed := false
	for _, p := range c.Peers {
		if strings.EqualFold(p.Name, name) {
			removed = true
			continue
		}
		out = append(out, p)
	}
	c.Peers = out
	return removed
}

// FindPeer matches a manual peer by name, case-insensitively.
func (c Config) FindPeer(name string) (Peer, bool) {
	for _, p := range c.Peers {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return Peer{}, false
}

// SetEnabled flips the instance on or off.
func (c *Config) SetEnabled(on bool) {
	c.Enabled = on
	if on && c.Port == 0 {
		c.Port = DefaultPort
	}
}

// SetDiscovery flips automatic Tailscale discovery.
func (c *Config) SetDiscovery(on bool) {
	v := on
	c.Discovery = &v
}

// clone returns a deep-enough copy for editing: Bind and Peers are slices the
// caller can replace without touching the original.
func (c Config) clone() Config {
	c.Bind = append([]string(nil), c.Bind...)
	c.Peers = append([]Peer(nil), c.Peers...)
	return c
}

// SplitAddress accepts "host", "host:port", "[v6]" and "[v6]:port". A bare
// host gets defPort; a bare host with defPort 0 keeps port 0.
func SplitAddress(raw string, defPort int) (host string, port int, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, fmt.Errorf("empty address")
	}
	if strings.Contains(raw, "://") {
		return "", 0, fmt.Errorf("use host:port, not a URL")
	}
	if h, p, e := net.SplitHostPort(raw); e == nil {
		n, err := strconv.Atoi(p)
		if err != nil {
			return "", 0, fmt.Errorf("port %q is not a number", p)
		}
		return h, n, nil
	}
	// No port separator. A bracketed IPv6 address without a port is still a
	// host; so is a plain IP or DNS name.
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]"), defPort, nil
	}
	return raw, defPort, nil
}

// NormalizeHost is the identity used for dedupe: lowercase, no trailing dot,
// and an IPv6 address in its canonical form.
func NormalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		return ip.String()
	}
	return h
}
