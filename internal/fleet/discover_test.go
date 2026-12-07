package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func fakePeer(t *testing.T, name string, remote bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Health{Schema: Schema, Name: name, Version: "test", RemoteControl: remote, Fleet: true})
	})
	return httptest.NewServer(mux)
}

func serverPort(t *testing.T, s *httptest.Server) int {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiscoverMergesTailscaleAndManual(t *testing.T) {
	peer := fakePeer(t, "hermes", true)
	defer peer.Close()
	port := serverPort(t, peer)
	cfg := Config{Enabled: true, Port: port}
	cfg.AddPeer(Peer{Name: "hermes", Host: "127.0.0.1", Port: port, Token: "tok"})
	cfg.AddPeer(Peer{Name: "ghost", Host: "127.0.0.1", Port: 1})
	deps := DiscoverDeps{
		Tailnet: func(context.Context) (Tailnet, error) {
			return Tailnet{
				Self:  []string{"100.105.249.52"},
				Peers: []Candidate{{Name: "hermes", Host: "127.0.0.1", Port: port, Source: SourceTailscale}},
			}, nil
		},
		Timeout: 500 * time.Millisecond,
	}
	d := Discover(context.Background(), cfg, "Ryzen9", deps)
	if d.Tailscale != "" {
		t.Fatalf("unexpected discovery warning: %s", d.Tailscale)
	}
	if len(d.Peers) != 2 {
		t.Fatalf("want the merged peer and the manual ghost, got %+v", d.Peers)
	}
	found := false
	for _, p := range d.Peers {
		if p.Name == "hermes" {
			found = true
			if !p.Reachable || p.Token != "tok" || p.Source != SourceDiscovered {
				t.Fatalf("merged peer lost its token/source/health: %+v", p)
			}
			if !p.RemoteControl {
				t.Fatal("health must report remote control")
			}
		}
	}
	if !found {
		t.Fatalf("hermes missing: %+v", d.Peers)
	}
}

func TestDiscoverManualOnlyWithoutTailscale(t *testing.T) {
	peer := fakePeer(t, "lab", false)
	defer peer.Close()
	port := serverPort(t, peer)
	cfg := Config{Enabled: true, Port: port}
	cfg.AddPeer(Peer{Name: "lab", Host: "127.0.0.1", Port: port})
	deps := DiscoverDeps{
		Tailnet: func(context.Context) (Tailnet, error) { return Tailnet{}, ErrTailscaleAbsent },
	}
	d := Discover(context.Background(), cfg, "Ryzen9", deps)
	if d.Tailscale == "" {
		t.Fatal("the reason discovery was skipped must be visible")
	}
	if len(d.Peers) != 1 || !d.Peers[0].Reachable {
		t.Fatalf("manual peers must still work: %+v", d.Peers)
	}
	if d.Peers[0].Name != "lab" || d.Peers[0].RemoteControl {
		t.Fatalf("health name/control: %+v", d.Peers[0])
	}
}

func TestProbeUnreachableIsPerPeer(t *testing.T) {
	peer := fakePeer(t, "up", false)
	defer peer.Close()
	cfg := Config{Enabled: true, Port: serverPort(t, peer)}
	cfg.AddPeer(Peer{Name: "up", Host: "127.0.0.1", Port: serverPort(t, peer)})
	cfg.AddPeer(Peer{Name: "down", Host: "127.0.0.1", Port: 1})
	cfg.SetDiscovery(false)
	d := Discover(context.Background(), cfg, "Ryzen9", DiscoverDeps{Timeout: 300 * time.Millisecond})
	if len(d.Peers) != 2 {
		t.Fatalf("want both peers: %+v", d.Peers)
	}
	byName := map[string]Probe{}
	for _, p := range d.Peers {
		byName[p.Name] = p
	}
	if !byName["up"].Reachable || byName["down"].Reachable {
		t.Fatalf("reachability: %+v", d.Peers)
	}
	if byName["down"].Err == "" {
		t.Fatal("an unreachable peer must carry its reason")
	}
}

func TestDiscoverExcludesSelfFromTailscale(t *testing.T) {
	cfg := Config{Enabled: true, Port: 47811}
	deps := DiscoverDeps{Tailnet: func(context.Context) (Tailnet, error) {
		return Tailnet{
			Self: []string{"100.1.1.1"},
			Peers: []Candidate{
				{Name: "Ryzen9", Host: "100.1.1.1", Port: 47811, Source: SourceTailscale},
				{Name: "other", Host: "100.2.2.2", Port: 47811, Source: SourceTailscale},
			},
		}, nil
	}, Timeout: 50 * time.Millisecond}
	d := Discover(context.Background(), cfg, "Ryzen9", deps)
	for _, p := range d.Peers {
		if p.Name == "Ryzen9" {
			t.Fatal("the local node must not appear as a remote peer")
		}
	}
}

func TestErrorsAreNotDiscoveryFailures(t *testing.T) {
	if errors.Is(ErrTailscaleAbsent, context.Canceled) {
		t.Fatal("sentinel collision")
	}
}
