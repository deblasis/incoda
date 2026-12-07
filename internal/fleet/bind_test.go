package fleet

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// lookup returns a fixed answer in place of `tailscale status`.
func lookup(self []string, err error) func(context.Context) (Tailnet, error) {
	return func(context.Context) (Tailnet, error) { return Tailnet{Self: self}, err }
}

var errDaemonDown = errors.New("tailscale status: exit status 1")

// Tailscale not installed: no tailnet addresses and no error, so the server
// binds loopback only and starts. Fleet never requires Tailscale.
func TestTailnetAddressesWithoutTailscaleIsEmptyAndNotAnError(t *testing.T) {
	self, err := TailnetAddresses(context.Background(), Config{Port: 5000}, lookup(nil, ErrTailscaleAbsent))
	if err != nil {
		t.Fatalf("no tailscale must not be an error: %v", err)
	}
	if len(self) != 0 {
		t.Fatalf("without tailscale there are no tailnet addresses, got %v", self)
	}
}

// Tailscale installed but not answering. A server that came up on loopback here
// would be running and invisible to the fleet, and `fleet status` would report
// it running. It must refuse instead, and say why.
func TestTailnetAddressesRefusesWhenTailscaleIsInstalledButFailing(t *testing.T) {
	self, err := TailnetAddresses(context.Background(), Config{Port: 5000}, lookup(nil, errDaemonDown))
	if err == nil {
		t.Fatalf("a failing tailscale must be refused, got addresses %v", self)
	}
	if len(self) != 0 {
		t.Fatalf("a refusal returns no addresses, got %v", self)
	}
	if !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("the refusal must carry tailscale's own error: %v", err)
	}
	for _, want := range []string{"tailscale", "fleet bind"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must mention %q so the user knows the way out: %v", want, err)
		}
	}
}

// Tailscale healthy: its own addresses are the ones to bind.
func TestTailnetAddressesWithTailscaleAreItsOwn(t *testing.T) {
	self, err := TailnetAddresses(context.Background(), Config{Port: 5000}, lookup([]string{"100.1.1.1", "fd7a::1"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"100.1.1.1", "fd7a::1"}
	if len(self) != len(want) {
		t.Fatalf("tailnet addresses: got %v want %v", self, want)
	}
	for i := range want {
		if self[i] != want[i] {
			t.Fatalf("tailnet addresses: got %v want %v", self, want)
		}
	}
}

// An explicit bind names the addresses, so the lookup is not consulted at all:
// a user who set `fleet bind` is never blocked by a stopped tailscaled.
func TestTailnetAddressesExplicitBindNeverConsultsTailscale(t *testing.T) {
	called := false
	l := func(context.Context) (Tailnet, error) { called = true; return Tailnet{}, errDaemonDown }
	self, err := TailnetAddresses(context.Background(), Config{Port: 5000, Bind: []string{"0.0.0.0:5000"}}, l)
	if err != nil {
		t.Fatalf("an explicit bind must not fail on tailscale: %v", err)
	}
	if called {
		t.Fatal("an explicit bind must not consult tailscale")
	}
	if len(self) != 0 {
		t.Fatalf("an explicit bind leaves the tailnet list empty, got %v", self)
	}
}
