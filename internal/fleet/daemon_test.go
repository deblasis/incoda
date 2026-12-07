package fleet

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
	err := StopServer(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "another incoda instance") {
		t.Fatalf("want the ownership refusal, got %v", err)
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
