package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/report"
)

type fakeRunner struct {
	runs   []RunRequest
	kills  []KillRequest
	runRes RunResult
	kill   KillResult
	runErr error
}

func (f *fakeRunner) Run(r RunRequest) (RunResult, error) {
	f.runs = append(f.runs, r)
	return f.runRes, f.runErr
}
func (f *fakeRunner) Kill(r KillRequest) (KillResult, error) {
	f.kills = append(f.kills, r)
	return f.kill, nil
}

type harness struct {
	srv    *Server
	runner *fakeRunner
	dir    string
	cfg    Config
	asTail bool
}

func newHarness(t *testing.T, control bool, token string) *harness {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, RemoteControl: control, Port: 47811}
	cfg.SetDiscovery(false)
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// The server reads its token from the file on every check, so the
	// harness writes one: the shape a real server always has.
	if token != "" {
		if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(TokenPath(dir), []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := &harness{dir: dir, cfg: cfg, runner: &fakeRunner{
		runRes: RunResult{Peer: "peer", Queue: "builds", Job: "0123456789abcdef", PID: 42, Started: "now"},
		kill:   KillResult{ExitCode: 0, Output: "kill accepted\n"},
	}, asTail: true}
	h.srv = NewServer(ServerOptions{
		StateDir: dir, Version: "test", Config: cfg, Token: token,
		Report: func() (*report.Report, error) {
			return &report.Report{Schema: 1, Host: "peer", Version: "test", Queues: []report.Queue{}}, nil
		},
		Runner: h.runner,
		TailnetOK: func(context.Context, string) bool {
			return h.asTail
		},
		Now: func() time.Time { return time.Unix(1, 0) },
	})
	return h
}

func (h *harness) request(method, path, remote, token string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.RemoteAddr = remote
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestHealthIsPublic(t *testing.T) {
	h := newHarness(t, true, "secret")
	rec := h.request(http.MethodGet, "/v1/health", "100.64.0.9:5", "", nil)
	if rec.Code != 200 {
		t.Fatalf("health: %d %s", rec.Code, rec.Body)
	}
	var got Health
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Fleet || !got.RemoteControl || got.Version != "test" {
		t.Fatalf("health payload: %+v", got)
	}
	if got.Instance != instanceID(h.dir) {
		t.Fatalf("health must name the state directory it serves: %+v", got)
	}
}

func TestAuthMatrix(t *testing.T) {
	h := newHarness(t, true, "secret")
	cases := []struct {
		name   string
		method string
		path   string
		remote string
		token  string
		tail   bool
		want   int
	}{
		{"loopback read", http.MethodGet, "/v1/status", "127.0.0.1:9", "", false, 200},
		{"loopback control", http.MethodPost, "/v1/run", "127.0.0.1:9", "", true, 200},
		{"tailnet read", http.MethodGet, "/v1/status", "100.64.0.10:9", "", true, 200},
		{"tailnet read unverified", http.MethodGet, "/v1/status", "100.64.0.11:9", "", false, 401},
		{"tailnet control needs token", http.MethodPost, "/v1/run", "100.64.0.9:9", "", true, 401},
		{"token read", http.MethodGet, "/v1/status", "100.64.0.12:9", "secret", false, 200},
		{"token control", http.MethodPost, "/v1/run", "100.64.0.9:9", "secret", false, 200},
		{"wrong token", http.MethodGet, "/v1/status", "100.64.0.13:9", "nope", false, 401},
		// The job-end route carries the same read gate as status. A valid id
		// with no record is a 404, not an auth answer.
		{"tailnet job read", http.MethodGet, "/v1/job?job=0123456789abcdef", "100.64.0.14:9", "", true, 404},
		{"job read needs auth", http.MethodGet, "/v1/job?job=0123456789abcdef", "100.64.0.15:9", "", false, 401},
	}
	runBody := RunRequest{Queues: []string{"builds"}, Dir: t.TempDir(), Command: []string{"true"}}
	for _, c := range cases {
		h.asTail = c.tail
		rec := h.request(c.method, c.path, c.remote, c.token, runBody)
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d: %s", c.name, rec.Code, c.want, rec.Body)
		}
	}
	if len(h.runner.runs) != 2 {
		t.Fatalf("control runs: %d", len(h.runner.runs))
	}
}

func TestRemoteControlDisabledStillReadable(t *testing.T) {
	h := newHarness(t, false, "secret")
	h.asTail = true
	rec := h.request(http.MethodPost, "/v1/run", "100.64.0.9:9", "secret", RunRequest{Queues: []string{"builds"}, Dir: t.TempDir(), Command: []string{"true"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("control must be refused: %d %s", rec.Code, rec.Body)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("remote_disabled")) {
		t.Fatalf("refusal must be named: %s", rec.Body)
	}
	if len(h.runner.runs) != 0 {
		t.Fatal("the runner must not be reached")
	}
	if rec := h.request(http.MethodGet, "/v1/status", "100.64.0.9:9", "", nil); rec.Code != 200 {
		t.Fatalf("read must still work: %d %s", rec.Code, rec.Body)
	}
}

func TestRunValidation(t *testing.T) {
	h := newHarness(t, true, "secret")
	base := RunRequest{Queues: []string{"builds"}, Dir: t.TempDir(), Command: []string{"true"}}
	bad := []RunRequest{
		{Queues: nil, Dir: base.Dir, Command: base.Command},
		{Queues: []string{"bad key"}, Dir: base.Dir, Command: base.Command},
		{Queues: base.Queues, Dir: "", Command: base.Command},
		{Queues: base.Queues, Dir: "relative/dir", Command: base.Command},
		{Queues: base.Queues, Dir: base.Dir, Command: nil},
	}
	for i, req := range bad {
		rec := h.request(http.MethodPost, "/v1/run", "127.0.0.1:9", "", req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("case %d: got %d: %s", i, rec.Code, rec.Body)
		}
	}
	if len(h.runner.runs) != 0 {
		t.Fatal("invalid requests must not reach the runner")
	}
	rec := h.request(http.MethodPost, "/v1/run", "127.0.0.1:9", "", base)
	if rec.Code != 200 {
		t.Fatalf("valid run: %d %s", rec.Code, rec.Body)
	}
	var got RunResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.PID != 42 || got.Job == "" {
		t.Fatalf("result: %+v %v", got, err)
	}
}

func TestOutputBoundsAndMissing(t *testing.T) {
	h := newHarness(t, true, "secret")
	job := "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(JobsDir(h.dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(JobsDir(h.dir), job+".log"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := h.request(http.MethodGet, "/v1/output?job="+job, "127.0.0.1:9", "", nil)
	if rec.Code != 200 || rec.Body.String() != "hello\n" {
		t.Fatalf("output: %d %q", rec.Code, rec.Body)
	}
	if rec := h.request(http.MethodGet, "/v1/output?job=../x", "127.0.0.1:9", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("path escape must be refused: %d", rec.Code)
	}
	if rec := h.request(http.MethodGet, "/v1/output?job=abcdefabcdefabcdef", "127.0.0.1:9", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing job: %d", rec.Code)
	}
}

func TestShutdownIsLoopbackOnly(t *testing.T) {
	h := newHarness(t, true, "secret")
	if rec := h.request(http.MethodPost, "/v1/shutdown", "100.64.0.9:9", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("remote shutdown: %d", rec.Code)
	}
	if rec := h.request(http.MethodPost, "/v1/shutdown", "127.0.0.1:9", "", nil); rec.Code != 200 {
		t.Fatalf("loopback shutdown: %d", rec.Code)
	}
	select {
	case <-h.srv.stop:
	default:
		t.Fatal("shutdown must close the stop channel")
	}
}

func TestListenAddrsPolicy(t *testing.T) {
	cfg := Config{Port: 5000}
	got := ListenAddrs(cfg, []string{"100.1.1.1", "fd7a::1"})
	want := []string{"127.0.0.1:5000", "100.1.1.1:5000", "[fd7a::1]:5000"}
	if len(got) != len(want) {
		t.Fatalf("default bind: %v", got)
	}
	if got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("default bind: %v", got)
	}
	cfg.Bind = []string{"0.0.0.0:5000"}
	got = ListenAddrs(cfg, []string{"100.1.1.1"})
	if len(got) != 1 || got[0] != "0.0.0.0:5000" {
		t.Fatalf("wildcard bind must be explicit and single: %v", got)
	}
	cfg.Bind = nil
	got = ListenAddrs(cfg, nil)
	if len(got) != 1 || got[0] != "127.0.0.1:5000" {
		t.Fatalf("no tailnet: loopback only, got %v", got)
	}
}

// Replacing the token file must revoke the old token without a restart: a
// leaked token is rotated, not waited out.
func TestReplacingTokenFileRevokesOldToken(t *testing.T) {
	h := newHarness(t, true, "old-token")
	if err := os.MkdirAll(Dir(h.dir), 0o700); err != nil {
		t.Fatal(err)
	}
	body := RunRequest{Queues: []string{"builds"}, Dir: t.TempDir(), Command: []string{"true"}}
	remote := "100.64.0.50:9"
	if rec := h.request(http.MethodPost, "/v1/run", remote, "old-token", body); rec.Code != 200 {
		t.Fatalf("the configured token must work before rotation: %d %s", rec.Code, rec.Body)
	}
	if err := os.WriteFile(TokenPath(h.dir), []byte("new-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := h.request(http.MethodPost, "/v1/run", remote, "old-token", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the old token must be revoked at once: %d %s", rec.Code, rec.Body)
	}
	if rec := h.request(http.MethodPost, "/v1/run", remote, "new-token", body); rec.Code != 200 {
		t.Fatalf("the new token must work at once: %d %s", rec.Code, rec.Body)
	}
}

// An emptied token file must refuse every token, including the one the
// server started with: clearing the file is how an operator revokes all
// remote control in a hurry.
func TestEmptyTokenFileRefusesEveryToken(t *testing.T) {
	h := newHarness(t, true, "startup-token")
	if err := os.WriteFile(TokenPath(h.dir), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := RunRequest{Queues: []string{"builds"}, Dir: t.TempDir(), Command: []string{"true"}}
	for _, tok := range []string{"startup-token", "", "anything"} {
		if rec := h.request(http.MethodPost, "/v1/run", "100.64.0.51:9", tok, body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q must be refused with an empty token file: %d %s", tok, rec.Code, rec.Body)
		}
	}
}
