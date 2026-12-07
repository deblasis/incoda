package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
)

type fakePeer struct {
	srv        *httptest.Server
	port       int
	runs       []fleet.RunRequest
	kills      []fleet.KillRequest
	runStatus  int
	runAnswer  fleet.RunResult
	killAnswer fleet.KillResult
	remoteCtl  bool
	report     report.Report
}

func newFakePeer(t *testing.T) *fakePeer {
	t.Helper()
	return newFakePeerNamed(t, "lab")
}

func newFakePeerNamed(t *testing.T, name string) *fakePeer {
	t.Helper()
	fp := &fakePeer{
		remoteCtl:  true,
		runAnswer:  fleet.RunResult{Peer: "lab", Queue: "builds", Job: "0123456789abcdef0001", PID: 4242, Started: "now"},
		killAnswer: fleet.KillResult{ExitCode: 0, Output: "kill accepted\n"},
		report: report.Report{Schema: 1, Host: name, Version: "test", Queues: []report.Queue{{
			Key:     "builds",
			Free:    false,
			Holders: []lane.Entry{{Ticket: lane.Ticket{PID: 7, Queue: "builds", Command: []string{"zig", "build"}}}},
		}}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fleet.Health{Schema: 1, Name: name, Version: "test", RemoteControl: fp.remoteCtl, Fleet: true})
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fp.report)
	})
	mux.HandleFunc("POST /v1/run", func(w http.ResponseWriter, r *http.Request) {
		var req fleet.RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		fp.runs = append(fp.runs, req)
		if fp.runStatus != 0 {
			w.WriteHeader(fp.runStatus)
			_, _ = w.Write([]byte(`{"error":"remote control is disabled on this instance","code":"remote_disabled"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(fp.runAnswer)
	})
	mux.HandleFunc("POST /v1/kill", func(w http.ResponseWriter, r *http.Request) {
		var req fleet.KillRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		fp.kills = append(fp.kills, req)
		_ = json.NewEncoder(w).Encode(fp.killAnswer)
	})
	fp.srv = httptest.NewServer(mux)
	_, ps, _ := net.SplitHostPort(fp.srv.Listener.Addr().String())
	fp.port, _ = strconv.Atoi(ps)
	t.Cleanup(fp.srv.Close)
	return fp
}

func setupFleet(t *testing.T, peers ...fleet.Peer) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("INCODA_DIR", dir)
	if code := Main([]string{"config", "seed"}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("migrate: %d", code)
	}
	cfg := fleet.Config{Schema: fleet.Schema}
	cfg.SetDiscovery(false)
	for _, p := range peers {
		cfg.AddPeer(p)
	}
	if err := fleet.SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPeersListsLocalAndRemoteOnce(t *testing.T) {
	fp := newFakePeer(t)
	setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port})
	var out, errb bytes.Buffer
	if code := Main([]string{"peers", "--no-color"}, &out, &errb); code != 0 {
		t.Fatalf("peers: %d %s", code, errb.String())
	}
	text := out.String()
	if !strings.Contains(text, "LOCAL") || !strings.Contains(text, "REMOTE") {
		t.Fatalf("both kinds must be visible:\n%s", text)
	}
	if strings.Count(text, "REMOTE") != 1 {
		t.Fatalf("the peer must appear once:\n%s", text)
	}
	out.Reset()
	if code := Main([]string{"peers", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("peers json: %d", code)
	}
	var got struct {
		Local struct {
			Name  string `json:"name"`
			Local bool   `json:"local"`
		} `json:"local"`
		Peers []struct {
			Name  string `json:"name"`
			Token bool   `json:"token_configured"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if !got.Local.Local || len(got.Peers) != 1 || got.Peers[0].Name != "lab" {
		t.Fatalf("json peers: %+v", got)
	}
}

func TestPeersDedupesTailscaleAndManual(t *testing.T) {
	fp := newFakePeer(t)
	other := newFakePeerNamed(t, "remote-only")
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	cfg, _ := fleet.LoadConfig(dir)
	cfg.SetDiscovery(true)
	if err := fleet.SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	saved := peersDiscoveryDeps
	peersDiscoveryDeps = fleet.DiscoverDeps{Tailnet: func(ctx context.Context) (fleet.Tailnet, error) {
		return fleet.Tailnet{Peers: []fleet.Candidate{
			{Name: "lab", Host: "127.0.0.1", Port: fp.port, Source: fleet.SourceTailscale},
			{Name: "remote-only", Host: "127.0.0.1", Port: other.port, Source: fleet.SourceTailscale},
		}}, nil
	}}
	defer func() { peersDiscoveryDeps = saved }()

	var out, errb bytes.Buffer
	if code := Main([]string{"peers", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("peers: %d %s", code, errb.String())
	}
	var got struct {
		Peers []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
			Token  bool   `json:"token_configured"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Peers) != 2 {
		t.Fatalf("one merged peer plus one discovery-only peer: %+v", got.Peers)
	}
	byName := map[string]struct {
		Source string
		Token  bool
	}{}
	for _, p := range got.Peers {
		byName[p.Name] = struct {
			Source string
			Token  bool
		}{p.Source, p.Token}
	}
	if byName["lab"].Source != "tailscale+manual" || !byName["lab"].Token {
		t.Fatalf("merge: %+v", byName)
	}
	if byName["remote-only"].Source != "tailscale" || byName["remote-only"].Token {
		t.Fatalf("discovery-only peer: %+v", byName)
	}
}

func TestPeersDetailShowsRemote(t *testing.T) {
	fp := newFakePeer(t)
	setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port})
	var out, errb bytes.Buffer
	if code := Main([]string{"peers", "lab", "--no-color"}, &out, &errb); code != 0 {
		t.Fatalf("peers lab: %d %s", code, errb.String())
	}
	text := out.String()
	if !strings.Contains(text, "REMOTE") || !strings.Contains(text, "builds") {
		t.Fatalf("remote detail:\n%s", text)
	}
}

func TestRunOnDispatches(t *testing.T) {
	fp := newFakePeer(t)
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	var errb bytes.Buffer
	code := Main([]string{"run", "--on", "lab", "--dir", dir, "--queue", "builds", "--reason", "fleet test", "--", "zig", "build"}, io.Discard, &errb)
	if code != 0 {
		t.Fatalf("run --on: %d %s", code, errb.String())
	}
	if len(fp.runs) != 1 {
		t.Fatalf("peer runs: %d", len(fp.runs))
	}
	req := fp.runs[0]
	if len(req.Queues) != 1 || req.Queues[0] != "builds" || req.Reason != "fleet test" || req.Dir != dir {
		t.Fatalf("request: %+v", req)
	}
	if strings.Join(req.Command, " ") != "zig build" {
		t.Fatalf("command: %v", req.Command)
	}
	list, err := fleet.LoadDispatched(dir)
	if err != nil || len(list) != 1 || list[0].PID != 4242 || list[0].Peer != "lab" {
		t.Fatalf("dispatch history: %+v %v", list, err)
	}
	if !strings.Contains(errb.String(), "REMOTE") {
		t.Fatalf("dispatch must say REMOTE:\n%s", errb.String())
	}
}

func TestRunOnRefusalIsNamed(t *testing.T) {
	fp := newFakePeer(t)
	fp.runStatus = http.StatusForbidden
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	var errb bytes.Buffer
	code := Main([]string{"run", "--on", "lab", "--dir", dir, "--queue", "builds", "--", "true"}, io.Discard, &errb)
	if code != ExitFleetRefused {
		t.Fatalf("want %d, got %d: %s", ExitFleetRefused, code, errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "disabled") {
		t.Fatalf("the refusal must be named: %s", errb.String())
	}
	list, _ := fleet.LoadDispatched(dir)
	if len(list) != 0 {
		t.Fatalf("a refused dispatch must not be recorded: %+v", list)
	}
}

func TestKillOnPassesExitCode(t *testing.T) {
	fp := newFakePeer(t)
	fp.killAnswer = fleet.KillResult{ExitCode: 124, Output: "peer: killed by tester\n"}
	setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	var out, errb bytes.Buffer
	code := Main([]string{"kill", "--on", "lab", "--queue", "builds", "--pid", "7", "--reason", "test"}, &out, &errb)
	if code != 124 {
		t.Fatalf("want the peer's 124, got %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "killed by tester") {
		t.Fatalf("peer output: %s", out.String())
	}
	if len(fp.kills) != 1 || fp.kills[0].PID != 7 || fp.kills[0].Reason != "test" {
		t.Fatalf("kill request: %+v", fp.kills)
	}
}

func TestStatusShowsRemoteJob(t *testing.T) {
	fp := newFakePeer(t)
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port})
	if err := fleet.RecordDispatched(dir, fleet.Dispatched{
		Peer: "lab", Job: "0123456789abcdef0001", Queue: "builds", PID: 7,
		Command: []string{"zig", "build"}, Started: "now",
	}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"status", "--all", "--no-color"}, &out, &errb); code != 0 {
		t.Fatalf("status: %d %s", code, errb.String())
	}
	text := out.String()
	if !strings.Contains(text, "remote (dispatched from this machine)") || !strings.Contains(text, "REMOTE lab/builds") {
		t.Fatalf("remote section missing:\n%s", text)
	}
	out.Reset()
	if code := Main([]string{"status", "--all", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("status json: %d", code)
	}
	var got struct {
		Fleet *struct {
			Jobs []fleet.RemoteJob `json:"jobs"`
		} `json:"fleet"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Fleet == nil || len(got.Fleet.Jobs) != 1 || got.Fleet.Jobs[0].State != "running" {
		t.Fatalf("fleet json: %+v", got.Fleet)
	}
}
