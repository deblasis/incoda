package fleet

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func foreignServer(t *testing.T) (*httptest.Server, *bool) {
	t.Helper()
	stopped := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Health{Schema: Schema, Name: "other", Version: "test", Fleet: true, Instance: "not-ours"})
	})
	mux.HandleFunc("POST /v1/shutdown", func(w http.ResponseWriter, r *http.Request) {
		stopped = true
		_, _ = w.Write([]byte(`{}`))
	})
	return httptest.NewServer(mux), &stopped
}

func writeForeignState(t *testing.T, dir string, srv *httptest.Server) {
	t.Helper()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if err := WriteServerState(dir, ServerState{
		PID:     1,
		Version: "test",
		Addrs:   []string{net.JoinHostPort("127.0.0.1", port)},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStopServerRefusesAnotherInstanceState(t *testing.T) {
	srv, stopped := foreignServer(t)
	defer srv.Close()
	dir := t.TempDir()
	writeForeignState(t, dir, srv)
	did, err := StopServer(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "another incoda instance") {
		t.Fatalf("want the ownership refusal, got %v", err)
	}
	if did {
		t.Fatal("nothing of this instance was stopped")
	}
	if *stopped {
		t.Fatal("another instance's shutdown endpoint must never be called")
	}
}

func TestEnsureServerRefusesAPortHeldByAnotherInstance(t *testing.T) {
	srv, stopped := foreignServer(t)
	defer srv.Close()
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: 47811}
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	writeForeignState(t, dir, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := EnsureServer(ctx, dir, "test")
	if err == nil || !strings.Contains(err.Error(), "another incoda instance") {
		t.Fatalf("want the port refusal, got %v", err)
	}
	if *stopped {
		t.Fatal("autostart must not stop a foreign server")
	}
}

func TestInstanceIDIsPerStateDirectory(t *testing.T) {
	a, b := instanceID("C:/state/a"), instanceID("C:/state/b")
	if a == "" || a == b {
		t.Fatalf("ids: %q %q", a, b)
	}
	if a != instanceID("C:/state/a") {
		t.Fatal("id must be stable")
	}
}

// ownServer is a listener that answers as this state directory's instance
// and, like the real server, stops answering once it is asked to shut down.
// Without that the stop would wait out its whole timeout for a server that
// is never going away, and the test would measure the fake, not the code.
func ownServer(t *testing.T, stateDir string) (*httptest.Server, *bool) {
	t.Helper()
	did := false
	var down atomic.Bool
	own := instanceID(stateDir)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			return // the connection is closed below
		}
		_ = json.NewEncoder(w).Encode(Health{Schema: Schema, Name: "self", Version: "test", Fleet: true, Instance: own})
	})
	mux.HandleFunc("POST /v1/shutdown", func(w http.ResponseWriter, r *http.Request) {
		did = true
		_, _ = w.Write([]byte(`{}`))
		down.Store(true)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &did
}

// A detached server whose server.json was deleted keeps serving. StopServer
// must still find it on the configured port and stop it, and say it did.
func TestStopServerWithoutStateStopsAServerOnTheConfiguredPort(t *testing.T) {
	dir := t.TempDir()
	srv, did := ownServer(t, dir)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	p, _ := strconv.Atoi(port)
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: p}); err != nil {
		t.Fatal(err)
	}
	// No server.json at all: this is the state a deleted or never-written
	// state file leaves behind.
	stopped, err := StopServer(context.Background(), dir)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !stopped || !*did {
		t.Fatalf("the server on the configured port must be stopped and reported: stopped=%v shutdown=%v", stopped, *did)
	}
}

// With nothing of this instance listening, stop must not claim a stop.
func TestStopServerWithNothingListeningReportsNoStop(t *testing.T) {
	dir := t.TempDir()
	// A port nothing listens on: bind and release one to reserve the number.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	p, _ := strconv.Atoi(port)
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: p}); err != nil {
		t.Fatal(err)
	}
	stopped, err := StopServer(context.Background(), dir)
	if err != nil || stopped {
		t.Fatalf("nothing was listening: stopped=%v err=%v", stopped, err)
	}
}

// A second state directory on a port another instance already holds must not
// report success. Its own server cannot bind, and the health answer on that
// port belongs to the other instance.
func TestEnsureServerDoesNotAdoptAPortHeldByAnotherInstance(t *testing.T) {
	srv, stopped := foreignServer(t)
	defer srv.Close()
	dir := t.TempDir()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	p, _ := strconv.Atoi(port)
	// No server.json: a fresh state directory that happens to name a port
	// another instance is already serving on.
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: p}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	st, err := EnsureServer(context.Background(), dir, "test")
	if err == nil {
		t.Fatalf("must not report a server for a port it does not own: %+v", st)
	}
	if !strings.Contains(err.Error(), "another incoda instance") || !strings.Contains(err.Error(), "fleet port") {
		t.Fatalf("the error must name the cause and the remedy: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("the refusal must be immediate, not after a spawn timeout: %v", time.Since(start))
	}
	if *stopped {
		t.Fatal("the other instance must never be stopped")
	}
	if _, err := os.Stat(ServerPath(dir)); !os.IsNotExist(err) {
		t.Fatal("no server state may be published for a server that never ran")
	}
}
