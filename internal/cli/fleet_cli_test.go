package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

func TestFleetAddRefusesASecondNameForOneAddress(t *testing.T) {
	dir := setupFleet(t)
	var out, errb bytes.Buffer
	if code := Main([]string{"fleet", "add", "a", "127.0.0.1:47812"}, &out, &errb); code != 0 {
		t.Fatalf("first add: %d %s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	code := Main([]string{"fleet", "add", "b", "127.0.0.1", "--port", "47812"}, &out, &errb)
	if code != ExitUsage {
		t.Fatalf("a second name for one address must be refused with 120, got %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String()+out.String(), `"a"`) {
		t.Fatalf("the refusal must name the peer that already holds the address: %s%s", out.String(), errb.String())
	}
	cfg, _ := fleet.LoadConfig(dir)
	if len(cfg.Peers) != 1 || cfg.Peers[0].Name != "a" {
		t.Fatalf("the refused entry must not be stored: %+v", cfg.Peers)
	}
}

func TestFleetAddRefusesReservedPeerNames(t *testing.T) {
	setupFleet(t)
	for _, name := range []string{"local", "LOCAL", fleet.PeerName()} {
		var out, errb bytes.Buffer
		code := Main([]string{"fleet", "add", name, "127.0.0.1:47812"}, &out, &errb)
		if code != ExitUsage {
			t.Errorf("name %q must be refused with 120, got %d: %s%s", name, code, out.String(), errb.String())
		}
	}
}

func TestPeersStatusErrorIsARefusalNotUnreachable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"schema":1,"name":"half","version":"test","remote_control":false,"fleet":true}`))
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"report failed","code":"report_failed"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, ps, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(ps)
	setupFleet(t, fleet.Peer{Name: "half", Host: "127.0.0.1", Port: port})
	var out, errb bytes.Buffer
	code := Main([]string{"peers", "half", "--no-color"}, &out, &errb)
	if code != ExitFleetRefused {
		t.Fatalf("a peer that answered with an error is not unreachable: want %d, got %d: %s", ExitFleetRefused, code, errb.String())
	}
}

// A config that breaks a cross-entry rule must stay repairable: LoadConfig
// refuses it, but `fleet rm` is the command that fixes it and must still run.
func TestBrokenPeerConfigStaysRepairable(t *testing.T) {
	dir := setupFleet(t)
	cfg, _ := fleet.ReadConfig(dir)
	cfg.AddPeer(fleet.Peer{Name: "a", Host: "127.0.0.1", Port: 47812, Token: "tok"})
	cfg.AddPeer(fleet.Peer{Name: "b", Host: "127.0.0.1", Port: 47812})
	// Written past validation on purpose, as an older incoda or a hand edit
	// would have left it.
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(fleet.ConfigPath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.LoadConfig(dir); err == nil {
		t.Fatal("two names for one address must be refused on load")
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"fleet", "status"}, &out, &errb); code != 0 {
		t.Fatalf("status must still run on a broken config: %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "needs repair") {
		t.Fatalf("status must say the config needs repair:\n%s", out.String())
	}
	out.Reset()
	errb.Reset()
	if code := Main([]string{"fleet", "rm", "b"}, &out, &errb); code != 0 {
		t.Fatalf("rm must still run on a broken config: %d %s", code, errb.String())
	}
	got, err := fleet.LoadConfig(dir)
	if err != nil || len(got.Peers) != 1 || got.Peers[0].Name != "a" || got.Peers[0].Token != "tok" {
		t.Fatalf("after rm the config must load with the surviving peer and its token: %+v %v", got.Peers, err)
	}
}

func fleetAddWithStdin(t *testing.T, dir, stdin string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("INCODA_DIR", dir)
	saved := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = saved })
	go func() { _, _ = io.WriteString(w, stdin); _ = w.Close() }()
	var out, errb bytes.Buffer
	code := Main(append([]string{"fleet", "add"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestFleetAddReadsTokenFromStdin(t *testing.T) {
	dir := setupFleet(t)
	code, out, errb := fleetAddWithStdin(t, dir, "  abc123  \n", "lab", "100.86.19.61", "--token", "-")
	if code != 0 {
		t.Fatalf("add from stdin: %d %s%s", code, out, errb)
	}
	cfg, err := fleet.LoadConfig(dir)
	if err != nil || len(cfg.Peers) != 1 || cfg.Peers[0].Token != "abc123" {
		t.Fatalf("the token must come from stdin, trimmed: %+v %v", cfg.Peers, err)
	}
	if strings.Contains(errb, "argv") {
		t.Fatalf("stdin must not draw the argv warning: %s", errb)
	}
	if strings.Contains(out, "abc123") {
		t.Fatalf("the token must never be echoed: %s", out)
	}
}

func TestFleetAddWarnsWhenTokenIsOnArgv(t *testing.T) {
	dir := setupFleet(t)
	var out, errb bytes.Buffer
	t.Setenv("INCODA_DIR", dir)
	code := Main([]string{"fleet", "add", "lab", "100.86.19.61", "--token", "abc123"}, &out, &errb)
	if code != 0 {
		t.Fatalf("add: %d %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "argv") {
		t.Fatalf("a literal token must warn about argv: %s", errb.String())
	}
	if strings.Contains(errb.String()+out.String(), "abc123") {
		t.Fatalf("the token must not be echoed back: %s%s", out.String(), errb.String())
	}
}

func TestFleetAddWarnsPlaintextTokenOffTailnet(t *testing.T) {
	for _, c := range []struct {
		host   string
		warned bool
	}{
		{"192.168.1.20", true},
		{"127.0.0.1", false},
		{"100.86.19.61", false},
		{"[fd7a:115c:a1e0::1]", false},
	} {
		dir := setupFleet(t)
		code, out, errb := fleetAddWithStdin(t, dir, "abc123\n", "lab", c.host, "--port", "47811", "--token", "-")
		if code != 0 {
			t.Fatalf("%s: add: %d %s%s", c.host, code, out, errb)
		}
		if got := strings.Contains(errb, "plaintext"); got != c.warned {
			t.Errorf("%s: plaintext warning = %v, want %v: %s", c.host, got, c.warned, errb)
		}
		if strings.Contains(errb, "argv") {
			t.Errorf("%s: a stdin token must not draw the argv warning: %s", c.host, errb)
		}
	}
}

func TestPrivateTransportHost(t *testing.T) {
	yes := []string{"127.0.0.1", "::1", "100.64.0.1", "100.127.255.254", "fd7a:115c:a1e0::8d3b:f935", "[fd7a:115c:a1e0::1]"}
	no := []string{"192.168.1.20", "100.63.255.255", "100.128.0.1", "fd7a:115c:a1e1::1", "8.8.8.8", "example.com", ""}
	for _, h := range yes {
		if !fleet.PrivateTransportHost(h) {
			t.Errorf("%q is a confidential path", h)
		}
	}
	for _, h := range no {
		if fleet.PrivateTransportHost(h) {
			t.Errorf("%q must warn", h)
		}
	}
}

// A remote run the peer refused (closed key, unlinked lane, required reason)
// must not read as a job that finished. The peer records the wrapper's exit;
// the controller shows it as refused, with how to read why.
func TestRefusedRemoteRunIsNotFinished(t *testing.T) {
	fp := newFakePeer(t)
	// The job is gone from the queues and the peer says it ended with 120:
	// incoda's own usage refusal, before it ever took a lane.
	fp.report = report.Report{Schema: 1, Host: "lab", Version: "test", Queues: []report.Queue{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fleet.Health{Schema: 1, Name: "lab", Version: "test", RemoteControl: true, Fleet: true})
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fp.report)
	})
	mux.HandleFunc("GET /v1/job", func(w http.ResponseWriter, r *http.Request) {
		job := r.URL.Query().Get("job")
		end := fleet.JobEnd{Job: job, PID: 1, Ended: "now"}
		switch job {
		case "aaaaaaaaaaaaaaaaaaaaaaaa":
			// The lane refused it: 120 with no acquisition.
			end.Exit, end.Refused = 120, true
		case "bbbbbbbbbbbbbbbbbbbbbbbb":
			// It ran, acquired, and failed.
			end.Exit, end.Acquired = 3, true
		case "dddddddddddddddddddddddd":
			// It ran, acquired, and the JOB itself exited 120. Not a refusal.
			end.Exit, end.Acquired = 120, true
		}
		_ = json.NewEncoder(w).Encode(end)
	})
	fp.srv.Close()
	fp.srv = httptest.NewServer(mux)
	_, ps, _ := net.SplitHostPort(fp.srv.Listener.Addr().String())
	fp.port, _ = strconv.Atoi(ps)
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port})
	for _, j := range []struct {
		job, queue string
		pid        int
	}{
		{"aaaaaaaaaaaaaaaaaaaaaaaa", "closedq", 11},
		{"bbbbbbbbbbbbbbbbbbbbbbbb", "builds", 12},
		{"cccccccccccccccccccccccc", "builds", 13},
		{"dddddddddddddddddddddddd", "builds", 14},
	} {
		if err := fleet.RecordDispatched(dir, fleet.Dispatched{Peer: "lab", Job: j.job, Queue: j.queue, PID: j.pid, Command: []string{"sleep"}}); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"status", "--all", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("status: %d %s", code, errb.String())
	}
	var got struct {
		Fleet *struct {
			Jobs []fleet.RemoteJob `json:"jobs"`
		} `json:"fleet"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, j := range got.Fleet.Jobs {
		states[j.Job] = j.State
	}
	if states["aaaaaaaaaaaaaaaaaaaaaaaa"] != "refused" {
		t.Fatalf("a job the peer refused must be refused, not finished: %+v", states)
	}
	if states["bbbbbbbbbbbbbbbbbbbbbbbb"] != "failed" {
		t.Fatalf("a job that ran and failed must be failed: %+v", states)
	}
	if states["cccccccccccccccccccccccc"] != "finished" {
		t.Fatalf("a job that exited 0 is finished: %+v", states)
	}
	if states["dddddddddddddddddddddddd"] != "failed" {
		t.Fatalf("a job that ran and itself exited 120 is failed, not refused: %+v", states)
	}
	out.Reset()
	if code := Main([]string{"status", "--all", "--no-color"}, &out, &errb); code != 0 {
		t.Fatalf("status text: %d", code)
	}
	if !strings.Contains(out.String(), "refused") || !strings.Contains(out.String(), "closedq") {
		t.Fatalf("the human view must say refused:\n%s", out.String())
	}
}

// A local job capture is printed as the job wrote it, like the remote path.
// Escaping it mangles tabs and doubles backslashes in ordinary build output.
func TestLocalJobCaptureIsRaw(t *testing.T) {
	dir := setupFleet(t)
	raw := "plain\tline\npath C:\\wt\\x\ncolored \x1b[31mred\x1b[0m\n"
	job := "0123456789abcdef01234567"
	if err := os.MkdirAll(fleet.JobsDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fleet.JobsDir(dir), job+".log"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"peers", "local", "--job", job}, &out, &errb); code != 0 {
		t.Fatalf("peers local --job: %d %s", code, errb.String())
	}
	if out.String() != raw {
		t.Fatalf("the capture must be byte-for-byte what the job wrote:\nwant %q\ngot  %q", raw, out.String())
	}
}

// The explicit fleet commands must clear a remembered start failure before
// they ask for a server; otherwise a fixed port stays blocked for two
// minutes. The fake ensure asserts the marker is already gone at call time,
// so removing either call site makes this test fail.
func TestExplicitFleetStartClearsRememberedFailure(t *testing.T) {
	dir := setupFleet(t)
	cfg, _ := fleet.LoadConfig(dir)
	cfg.Enabled = true
	if err := fleet.SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	marker := fleet.StartFailurePath(dir)
	writeMarker := func() {
		if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]any{"fingerprint": cfg.Fingerprint(), "at": time.Now(), "reason": "old failure"})
		if err := os.WriteFile(marker, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	saved := fleetEnsure
	defer func() { fleetEnsure = saved }()
	for _, sub := range []string{"start", "enable"} {
		writeMarker()
		called := false
		fleetEnsure = func(ctx context.Context, d, v string) (fleet.ServerState, error) {
			called = true
			if _, err := os.Stat(marker); err == nil {
				t.Errorf("%s: the remembered failure was not cleared before ensure", sub)
			}
			return fleet.ServerState{}, errors.New("boom")
		}
		var out, errb bytes.Buffer
		code := Main([]string{"fleet", sub}, &out, &errb)
		if !called {
			t.Fatalf("%s: ensure was not called", sub)
		}
		if code != ExitPeerUnreachable {
			t.Fatalf("%s: want %d, got %d: %s%s", sub, ExitPeerUnreachable, code, out.String(), errb.String())
		}
	}
}

// With no local lane directory, the status readers must not join a relative
// jobs/ path under the controller's working directory.
func TestProgramStatusEmptyLaneDirDoesNotReadRelativePath(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd)
	ticket := fmt.Sprintf("%020d-%d.ticket", time.Now().UnixNano(), os.Getpid())
	if err := os.MkdirAll("jobs", 0o700); err != nil {
		t.Fatal(err)
	}
	rec := "\x1b]7501;state=working:id=build:msg=" + base64.StdEncoding.EncodeToString([]byte("LEAKME")) + "\x07"
	if err := os.WriteFile(filepath.Join("jobs", strings.TrimSuffix(ticket, ".ticket")+".out"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	e := lane.Entry{Ticket: lane.Ticket{PID: os.Getpid(), PTY: true}, File: ticket}
	if _, ok := programStatus("", e, nil); ok {
		t.Fatal("an empty lane directory must not read a relative jobs/ path")
	}
	entry := e
	fillEntryProgramStatus(&entry, "")
	if entry.ProgramStatus != nil {
		t.Fatal("fillEntryProgramStatus must skip an empty lane directory too")
	}
}

// `fleet-serve --dir DIR` is how the Task Scheduler's batch file names the
// state directory, since that start has none of the launcher's environment.
// The argument must be what selects the directory, and the start must hand
// off to a consoleless server exactly once. Under `go test` the program is
// the test binary, so the hand-off itself is recorded rather than run: a
// test binary started as a server would run the whole suite again.
func TestFleetServeTakesItsStateDirFromTheArgument(t *testing.T) {
	defaultDir := setupFleet(t)
	dir := filepath.Join(t.TempDir(), "named-by-argument")
	var gotDir string
	calls := 0
	consolelessStarter = func(d string, _ io.Writer) (int, bool) {
		calls++
		gotDir = d
		return ExitOK, true
	}
	t.Cleanup(func() { consolelessStarter = startConsoleless })
	var out, errb bytes.Buffer
	code := Main([]string{"fleet-serve", "--dir", dir}, &out, &errb)
	if code != ExitOK {
		t.Fatalf("the start hands off and returns 0, got %d: %s%s", code, out.String(), errb.String())
	}
	if calls != 1 {
		t.Fatalf("the start must hand off exactly once, got %d", calls)
	}
	if gotDir != dir {
		t.Fatalf("the server must be started on the argument's directory, got %q (default is %q)", gotDir, defaultDir)
	}
}

// When the consoleless server cannot be started, the scheduler's process
// serves in place rather than leaving no server at all.
func TestFleetServeServesInPlaceWhenTheHandOffFails(t *testing.T) {
	dir := setupFleet(t)
	consolelessStarter = func(string, io.Writer) (int, bool) { return 0, false }
	t.Cleanup(func() { consolelessStarter = startConsoleless })
	var out, errb bytes.Buffer
	// A disabled fleet makes serving in place return at once, offline.
	code := Main([]string{"fleet-serve", "--dir", dir}, &out, &errb)
	if code != ExitUsage {
		t.Fatalf("serving a disabled fleet in place is a usage error, got %d: %s%s", code, out.String(), errb.String())
	}
}

// The command the scheduler start builds: this program, the plain
// `fleet-serve` route (no --dir, so it cannot hand off again), the state
// directory in its environment, output to the server log. The start is
// recorded, not run.
func TestFleetServeBuildsAConsolelessServer(t *testing.T) {
	dir := setupFleet(t)
	if err := os.MkdirAll(filepath.Join(dir, "fleet"), 0o700); err != nil {
		t.Fatal(err)
	}
	var built *exec.Cmd
	startDetachedServer = func(cmd *exec.Cmd) error {
		built = cmd
		return nil
	}
	t.Cleanup(func() { startDetachedServer = func(cmd *exec.Cmd) error { return cmd.Start() } })
	var errb bytes.Buffer
	if _, started := startConsoleless(dir, &errb); !started {
		t.Fatalf("the consoleless server must start: %s", errb.String())
	}
	if built == nil {
		t.Fatal("nothing was started")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if built.Path != exe {
		t.Fatalf("the server is this program, got %q", built.Path)
	}
	if len(built.Args) != 2 || built.Args[1] != "fleet-serve" {
		t.Fatalf("the server takes the plain route, so it cannot hand off again, got %q", built.Args)
	}
	wantEnv := "INCODA_DIR=" + dir
	if !contains(built.Env, wantEnv) {
		t.Fatalf("the state directory must reach the server through its environment, want %q in %q", wantEnv, built.Env)
	}
	if built.Stdin != nil {
		t.Fatal("the server must not inherit a console's standard input")
	}
	// The command carries the consoleless, own-process-group start.
	if built.SysProcAttr == nil || built.SysProcAttr.CreationFlags&0x00000008 == 0 {
		t.Fatalf("the server must be started detached from any console, got %+v", built.SysProcAttr)
	}
}

// The usage branch: an argument without a value is refused by name, and
// never starts a server.
func TestFleetServeRefusesAnArgumentWithoutAValue(t *testing.T) {
	setupFleet(t)
	var out, errb bytes.Buffer
	code := Main([]string{"fleet-serve", "--dir"}, &out, &errb)
	if code != ExitUsage {
		t.Fatalf("an argument without a value is a usage error, got %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "usage: incoda fleet-serve") {
		t.Fatalf("the usage line must name the command: %q", errb.String())
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
