package fleet

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/report"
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

// Tailscale installed and answering, but with no address of its own: logged
// out, stopped, or not up yet. `tailscale status --json` exits 0 in that
// state and prints an empty Self, so this is not the error case. The
// condition to refuse is "no address to bind", whichever way it is reached.
func TestTailnetAddressesRefusesWhenTailscaleNamesNoAddress(t *testing.T) {
	self, err := TailnetAddresses(context.Background(), Config{Port: 5000}, lookup(nil, nil))
	if err == nil {
		t.Fatalf("a tailscale that names no address must be refused, got %v", self)
	}
	if len(self) != 0 {
		t.Fatalf("a refusal returns no addresses, got %v", self)
	}
	for _, want := range []string{"tailscale", "fleet bind"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must mention %q: %v", want, err)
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

// A tailnet address that was named but cannot be bound must not leave a
// server that is up on loopback and invisible to the fleet. With no explicit
// bind, binding none of the tailnet addresses is a startup failure: nothing is
// published, and the error names the address.
func TestServeRefusesWhenNoTailnetAddressBinds(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	dir := t.TempDir()
	// 192.0.2.1 is TEST-NET-1: never assigned to this machine, so the bind fails.
	s := NewServer(ServerOptions{
		StateDir: dir, Version: "t", Config: Config{Enabled: true, Port: port},
		Token: "t", TailnetIPs: []string{"192.0.2.1"},
		Report: func() (*report.Report, error) { return &report.Report{}, nil },
		Logf:   func(string, ...any) {},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = s.Serve(ctx)
	if err == nil {
		t.Fatal("a server that bound none of its tailnet addresses must not report running")
	}
	if !strings.Contains(err.Error(), "192.0.2.1") {
		t.Fatalf("the refusal must name the address that could not be bound: %v", err)
	}
	if _, serr := ReadServerState(dir); serr == nil {
		t.Fatal("server.json must not be published with only loopback bound")
	}
	if c, derr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond); derr == nil {
		_ = c.Close()
		t.Fatal("nothing may keep listening after the refusal")
	}
}
