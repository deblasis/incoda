package fleet

import (
	"os"
	"runtime"
	"testing"
)

func TestConfigMissingIsDisabled(t *testing.T) {
	dir := t.TempDir()
	c, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled || c.RemoteControl {
		t.Fatalf("a missing config must be a disabled fleet: %+v", c)
	}
	if !c.DiscoveryEnabled() {
		t.Fatal("discovery must default on")
	}
	if c.EffectivePort() != DefaultPort {
		t.Fatalf("port: %d", c.EffectivePort())
	}
}

func TestConfigRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	c := Config{Enabled: true, RemoteControl: true, Port: 5000}
	c.SetDiscovery(false)
	c.AddPeer(Peer{Name: "hermes", Host: "100.117.227.41", Port: 5000, Token: "tok"})
	if err := SaveConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || !got.RemoteControl || got.DiscoveryEnabled() || got.Port != 5000 {
		t.Fatalf("round trip changed the config: %+v", got)
	}
	if p, ok := got.FindPeer("HERMES"); !ok || p.Token != "tok" {
		t.Fatalf("peer lookup: %+v %v", p, ok)
	}
	if got.RemovePeer("hermes") == false {
		t.Fatal("remove failed")
	}
}

func TestConfigRefusesAmbiguousPeers(t *testing.T) {
	c := Config{Schema: Schema, Peers: []Peer{
		{Name: "a", Host: "x"},
		{Name: "A", Host: "y"},
	}}
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate peer names must be refused")
	}
	c = Config{Schema: Schema, Port: 70000}
	if err := c.Validate(); err == nil {
		t.Fatal("an out-of-range port must be refused")
	}
	c = Config{Schema: Schema, Bind: []string{"http://x:1"}}
	if err := c.Validate(); err == nil {
		t.Fatal("a URL bind must be refused")
	}
	c = Config{Schema: Schema, Port: 5000, Bind: []string{"192.168.1.5"}}
	if err := c.Validate(); err != nil {
		t.Fatalf("a bare bind host takes the fleet port: %v", err)
	}
}

func TestConfigFingerprintTracksRestartSettings(t *testing.T) {
	a := Config{Enabled: true, Port: DefaultPort}
	b := a
	b.RemoteControl = true
	if a.Fingerprint() == b.Fingerprint() {
		t.Fatal("remote control must change the fingerprint")
	}
	c := a
	c.Peers = []Peer{{Name: "x", Host: "y"}}
	if a.Fingerprint() != c.Fingerprint() {
		t.Fatal("peers do not require a server restart")
	}
}

func TestTokenIsCreatedOnceAndStays(t *testing.T) {
	dir := t.TempDir()
	tok, err := EnsureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 64 {
		t.Fatalf("token length %d", len(tok))
	}
	again, err := EnsureToken(dir)
	if err != nil || again != tok {
		t.Fatalf("token must be stable: %q %v", again, err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(TokenPath(dir))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("token is world/group readable: %v", st.Mode().Perm())
		}
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"Ryzen9.":             "ryzen9",
		" 100.105.249.52 ":    "100.105.249.52",
		"[fd7a:115c:a1e0::1]": "fd7a:115c:a1e0::1",
	}
	for in, want := range cases {
		if got := NormalizeHost(in); got != want {
			t.Errorf("NormalizeHost(%q) = %q, want %q", in, got, want)
		}
	}
}
