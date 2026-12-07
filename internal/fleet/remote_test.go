package fleet

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
)

func TestRemoteJobsResolveStates(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"schema":1,"name":"peer","version":"test","fleet":true}`))
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		rep := report.Report{Schema: 1, Host: "peer", Queues: []report.Queue{{
			Key:     "builds",
			Holders: []lane.Entry{{Ticket: lane.Ticket{PID: 7, Queue: "builds", Command: []string{"zig", "build"}}}},
			Waiting: []lane.Entry{{Ticket: lane.Ticket{PID: 8, Queue: "builds", Command: []string{"dotnet", "test"}}}},
		}}}
		writeJSON(w, rep)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)

	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: port}
	cfg.SetDiscovery(false)
	cfg.AddPeer(Peer{Name: "peer", Host: "127.0.0.1", Port: port})
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	for _, d := range []Dispatched{
		{Peer: "peer", Job: "0123456789abcdef0001", Queue: "builds", PID: 7},
		{Peer: "peer", Job: "0123456789abcdef0002", Queue: "builds", PID: 8},
		{Peer: "peer", Job: "0123456789abcdef0003", Queue: "builds", PID: 9},
	} {
		if err := RecordDispatched(dir, d); err != nil {
			t.Fatal(err)
		}
	}
	v := RemoteJobs(context.Background(), dir, cfg, "local", DiscoverDeps{Timeout: 500_000_000})
	if len(v.Jobs) != 3 {
		t.Fatalf("jobs: %+v", v.Jobs)
	}
	states := map[int]string{}
	for _, j := range v.Jobs {
		states[j.PID] = j.State
	}
	if states[7] != "running" || states[8] != "waiting" || states[9] != "finished" {
		t.Fatalf("states: %+v", states)
	}
	if v.Jobs[0].Command[0] != "zig" {
		t.Fatalf("the peer ticket's command should win: %+v", v.Jobs[0])
	}
}

func TestRemoteJobsUnreachableIsOneRow(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: 47811}
	cfg.SetDiscovery(false)
	cfg.AddPeer(Peer{Name: "down", Host: "127.0.0.1", Port: 1})
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := RecordDispatched(dir, Dispatched{Peer: "down", Job: "0123456789abcdef0004", Queue: "builds", PID: 10}); err != nil {
		t.Fatal(err)
	}
	v := RemoteJobs(context.Background(), dir, cfg, "local", DiscoverDeps{Timeout: 200_000_000})
	if len(v.Jobs) != 1 || v.Jobs[0].State != "unreachable" || v.Jobs[0].Error == "" {
		t.Fatalf("unreachable view: %+v", v.Jobs)
	}
}

func TestDispatchedHistoryRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := RecordDispatched(dir, Dispatched{Peer: "p", Job: "0123456789abcdef0005", Queue: "q", PID: 1}); err != nil {
		t.Fatal(err)
	}
	list, err := LoadDispatched(dir)
	if err != nil || len(list) != 1 || list[0].Peer != "p" {
		t.Fatalf("load: %+v %v", list, err)
	}
	list, _ = LoadDispatched(dir)
	if len(list) != 1 {
		t.Fatalf("history must keep the job: %+v", list)
	}
}
