package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	// Never the real launcher: the refusal must come before any spawn, and
	// this guarantees it even if that ordering changes.
	calls := fakeLauncher(t, true)
	_ = calls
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
	// Never the real launcher: the refusal must come before any spawn, and
	// this guarantees it even if that ordering changes.
	calls := fakeLauncher(t, true)
	_ = calls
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

// The readiness check must not mistake another instance's healthy server for
// the one it just spawned. The spawn fails to bind when the port is taken,
// but the other server answers /v1/health on the same port with fleet:true,
// and a check that only asks "did something healthy answer" reports it as a
// success, with the other instance's addresses.
func TestReadyStateRejectsAnotherInstancesAnswer(t *testing.T) {
	foreign, _ := foreignServer(t)
	defer foreign.Close()
	// A state file naming the pid this process "spawned", publishing the
	// foreign server's address: the shape the loop reads right after a spawn
	// that could not bind.
	dir := t.TempDir()
	_, port, _ := net.SplitHostPort(foreign.Listener.Addr().String())
	p, _ := strconv.Atoi(port)
	st := ServerState{PID: 4242, Version: "test", Addrs: []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(p))}}
	if ok := readyState(context.Background(), dir, Config{Schema: Schema, Enabled: true, Port: p}, st, 4242); ok {
		t.Fatal("a healthy server that belongs to another instance must not count as ready")
	}
}

// And it accepts the instance's own server, published under the spawned pid.
func TestReadyStateAcceptsOwnServer(t *testing.T) {
	dir := t.TempDir()
	own, _ := ownServer(t, dir)
	_, port, _ := net.SplitHostPort(own.Listener.Addr().String())
	p, _ := strconv.Atoi(port)
	st := ServerState{PID: 4242, Version: "test", Addrs: []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(p))}}
	if ok := readyState(context.Background(), dir, Config{Schema: Schema, Enabled: true, Port: p}, st, 4242); !ok {
		t.Fatal("this instance's own server must count as ready")
	}
}

// A failed spawn is remembered under the config it failed in, so the next
// commands do not each wait out the startup timeout on the same dead port.
func TestFailedStartIsRememberedUntilTheConfigChanges(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: 47811}
	boom := errors.New("fleet: server exited at startup (exit 1); port taken")
	if err := noteStartFailure(dir, cfg, boom); err != boom {
		t.Fatalf("note returns the error: %v", err)
	}
	got := recentStartFailure(dir, cfg)
	if got == nil || !strings.Contains(got.Error(), "port taken") || !strings.Contains(got.Error(), "fleet port N") {
		t.Fatalf("the same config must get the remembered failure with the remedy: %v", got)
	}
	changed := cfg
	changed.Port = 47999
	if err := recentStartFailure(dir, changed); err != nil {
		t.Fatalf("a different config must not be blocked by an old failure: %v", err)
	}
	if _, err := os.Stat(startFailurePath(dir)); !os.IsNotExist(err) {
		t.Fatal("a failure under another config must be cleared, not kept")
	}
	_ = noteStartFailure(dir, cfg, boom)
	clearStartFailure(dir)
	if err := recentStartFailure(dir, cfg); err != nil {
		t.Fatalf("clear must forget it: %v", err)
	}
}

// A remembered failure offers the remedy that fits its cause. A tailscale
// refusal names `fleet bind`; retelling it as "fix the port" for two minutes
// sends the user to the wrong subsystem. A bind failure is still a port
// problem and keeps the port remedy.
func TestRememberedFailureNamesTheRemedyThatFits(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: 47811}
	tailscale := errors.New("fleet: server exited at startup (exit 1); tailscale is installed but did not answer; start tailscale, or name the addresses with: incoda fleet bind")
	_ = noteStartFailure(dir, cfg, tailscale)
	got := recentStartFailure(dir, cfg)
	if got == nil {
		t.Fatal("the failure must be remembered")
	}
	if strings.Contains(got.Error(), "fix the port") || strings.Contains(got.Error(), "fleet port") {
		t.Fatalf("a tailscale refusal must not be retold as a port problem: %v", got)
	}
	if !strings.Contains(got.Error(), "fleet bind") {
		t.Fatalf("the reason's own remedy must survive: %v", got)
	}
	clearStartFailure(dir)
	port := errors.New("fleet: server exited at startup (exit 1); port taken")
	_ = noteStartFailure(dir, cfg, port)
	if got := recentStartFailure(dir, cfg); got == nil || !strings.Contains(got.Error(), "fleet port N") {
		t.Fatalf("a bind failure keeps the port remedy: %v", got)
	}
}

// An expired marker is not a blocker.
func TestExpiredStartFailureIsForgotten(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: 47811}
	// Written through the real path, then backdated, so the fixture is the
	// file the code writes and not a hand-made lookalike.
	if err := noteStartFailure(dir, cfg, errors.New("stale")); err == nil {
		t.Fatal("note returns the error")
	}
	old := startFailure{Fingerprint: cfg.Fingerprint(), At: time.Now().Add(-startFailureTTL - time.Minute), Reason: "stale"}
	b, _ := json.Marshal(old)
	if err := os.WriteFile(startFailurePath(dir), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recentStartFailure(dir, cfg); err != nil {
		t.Fatalf("an expired failure must not block: %v", err)
	}
}

// fakeLauncher replaces the detached spawn for a test. Under `go test`,
// os.Executable() is the test binary: starting it with `fleet-serve` runs the
// tests again from inside a test, and each run starts one more process, each
// the child of the last. This is a guard that the autostart can be exercised
// without that ever happening.
func fakeLauncher(t *testing.T, exitNow bool) *int {
	t.Helper()
	calls := 0
	saved := launcher
	launcher = func(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
		calls++
		if exitNow {
			// The shape of a spawn that could not bind: gone at once.
			return 4242, func() error { return &exec.ExitError{} }, nil, nil
		}
		// A server that never comes up and never exits.
		return 4242, func() error { <-time.After(time.Hour); return nil }, nil, nil
	}
	t.Cleanup(func() { launcher = saved })
	return &calls
}

func TestEnsureServerUsesTheLauncherAndNeverTheTestBinary(t *testing.T) {
	dir := t.TempDir()
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: 47931}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	calls := fakeLauncher(t, true)
	start := time.Now()
	_, err := EnsureServer(context.Background(), dir, "test")
	if err == nil {
		t.Fatal("a spawn that exits at once must be reported, not adopted")
	}
	if *calls != 1 {
		t.Fatalf("the launcher must be used exactly once, got %d", *calls)
	}
	if !strings.Contains(err.Error(), "exited at startup") {
		t.Fatalf("the error must say the server exited: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("an exited child must end the wait at once, took %v", time.Since(start))
	}
}

// An explicit start must not be held off by a remembered failure: the user
// asking for the listener is the signal that the cause may be gone.
func TestEnsureServerRetriesAfterClearStartFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: 47932}
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	// noteStartFailure returns the error it recorded by design.
	if got := noteStartFailure(dir, cfg, errors.New("old failure")); got == nil {
		t.Fatal("noteStartFailure must return the error it recorded")
	}
	if err := recentStartFailure(dir, cfg); err == nil {
		t.Fatal("the remembered failure must block a background command")
	}
	// What `fleet enable` and `fleet start` now do before EnsureServer.
	ClearStartFailure(dir)
	calls := fakeLauncher(t, true)
	_, err := EnsureServer(context.Background(), dir, "test")
	if *calls != 1 {
		t.Fatalf("an explicit start must attempt the launch, got %d calls", *calls)
	}
	if err == nil || strings.Contains(err.Error(), "not retried") {
		t.Fatalf("it must attempt and report the real cause, got %v", err)
	}
	if !strings.Contains(err.Error(), "exited at startup") {
		t.Fatalf("the error must be the new attempt's: %v", err)
	}
}

// freePort is a port nothing is listening on, for a config whose pre-spawn
// probe must find nothing.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return p
}

// A scheduler start is not the launcher's child and can take a minute: the
// wait must outlast the scheduler, not a fixed 8 seconds, and the task may
// only be removed once the server has published itself.
func TestScheduledStartWaitsForTheScheduler(t *testing.T) {
	dir := t.TempDir()
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: freePort(t)}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	srv, _ := ownServer(t, dir)
	_, sp, _ := net.SplitHostPort(srv.Listener.Addr().String())
	sport, _ := strconv.Atoi(sp)
	savedLauncher, savedBudget := launcher, scheduledStartWait
	t.Cleanup(func() { launcher, scheduledStartWait = savedLauncher, savedBudget })
	// The finding was an 8-second budget: a scheduler that answered after it
	// was read as a failure. Publish past 9 seconds, with a budget above it.
	scheduledStartWait = 15 * time.Second
	cleanupRanAfterPublish := false
	launcher = func(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
		// The scheduler route: no child of ours, no wait channel, a cleanup.
		return 0, nil, func() {
			if _, err := os.Stat(ServerPath(dir)); err == nil {
				cleanupRanAfterPublish = true
			}
		}, nil
	}
	go func() {
		time.Sleep(9500 * time.Millisecond)
		_ = WriteServerState(dir, ServerState{PID: 0, Version: "test", Addrs: []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(sport))}})
	}()
	start := time.Now()
	st, err := EnsureServer(context.Background(), dir, "test")
	if err != nil {
		t.Fatalf("a scheduler start that answers after the old 8s budget must succeed: %v", err)
	}
	if !st.StartedByThisCall {
		t.Fatal("the wait found the server but did not report this call as its start")
	}
	if time.Since(start) < 9*time.Second {
		t.Fatalf("the wait returned before the server published itself: %v", time.Since(start))
	}
	if !cleanupRanAfterPublish {
		t.Fatal("the task must be removed after the server publishes, not before")
	}
}

// When the scheduler never starts the server, the launcher must not delete
// the task and batch file it may still be about to run, and must name the
// scheduler rather than the port.
func TestScheduledStartGivesUpWithoutDeleting(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: freePort(t)}
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	savedLauncher, savedBudget := launcher, scheduledStartWait
	t.Cleanup(func() { launcher, scheduledStartWait = savedLauncher, savedBudget })
	scheduledStartWait = 300 * time.Millisecond
	cleaned := false
	launcher = func(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
		return 0, nil, func() { cleaned = true }, nil
	}
	_, err := EnsureServer(context.Background(), dir, "test")
	if err == nil {
		t.Fatal("a scheduler that never starts the server must be reported")
	}
	if !strings.Contains(err.Error(), "scheduler") {
		t.Fatalf("the error must name the scheduler: %v", err)
	}
	if strings.Contains(err.Error(), "fix the port") {
		t.Fatalf("a scheduler that did not start is not a port problem: %v", err)
	}
	if cleaned {
		t.Fatal("the task was deleted while the scheduler could still be about to run it")
	}
	remembered := recentStartFailure(dir, cfg)
	if remembered == nil {
		t.Fatal("the failure must be remembered")
	}
	if strings.Contains(remembered.Error(), "fix the port") {
		t.Fatalf("the remembered failure must not retell it as a port problem: %v", remembered)
	}
}

// A remembered failure's remedy comes from the failure, not from reading the
// reason's text: an older log line must not change the advice, and a refusal
// that names its own way out must keep it.
func TestRememberedFailureRemedyFitsTheCause(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		port   bool
	}{
		{"a bind that could not be made", "fleet: server exited at startup (exit 1): fleet: listen 127.0.0.1:47811: bind: Only one usage of each socket address is normally permitted", true},
		{"a disabled line from an older run in the same log", "fleet: server exited at startup (exit 1): fleet is disabled on this instance (enable it with: incoda fleet enable)", true},
		{"a tailscale refusal", "fleet: server exited at startup (exit 1): tailscale is installed but did not answer; start tailscale, or name the addresses with: incoda fleet bind", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := Config{Schema: Schema, Enabled: true, Port: 47999}
			noteStartFailure(dir, cfg, errors.New(tc.reason))
			got := recentStartFailure(dir, cfg)
			if got == nil {
				t.Fatal("the failure must be remembered")
			}
			if strings.Contains(got.Error(), "fix the port") != tc.port {
				t.Fatalf("port advice %v, want %v: %v", !tc.port, tc.port, got)
			}
		})
	}
}

// JUDGE-5-1: the log is shared and append-only, so its tail can hold an older
// run's failure. A scheduler that never started must be named as that, and
// may point at the log, but must not quote what it finds there as this
// attempt's cause.
func TestSchedulerTimeoutDoesNotRetellAnOlderLogLine(t *testing.T) {
	dir := t.TempDir()
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: freePort(t)}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(LogPath(dir), []byte("an older start failed: AN OLDER FAILURE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	savedLauncher, savedBudget := launcher, scheduledStartWait
	t.Cleanup(func() { launcher, scheduledStartWait = savedLauncher, savedBudget })
	scheduledStartWait = 300 * time.Millisecond
	launcher = func(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
		// The scheduler route: no child of ours, no wait channel, a cleanup.
		return 0, nil, func() {}, nil
	}
	_, err := EnsureServer(context.Background(), dir, "test")
	if err == nil {
		t.Fatal("a scheduler that never started the server must be reported")
	}
	if strings.Contains(err.Error(), "AN OLDER FAILURE") {
		t.Fatalf("an older log line must not be retold as this attempt's cause: %v", err)
	}
	if !strings.Contains(err.Error(), LogPath(dir)) {
		t.Fatalf("the error must still point at the log: %v", err)
	}
}

// The per-attempt start-error file is the cause a failed start reports, and
// an older one is removed before the launch so a new failure is not retold
// with what the last attempt left.
func TestStartCauseIsTheAttemptsOwn(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Schema: Schema, Enabled: true, Port: freePort(t)}
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(StartErrorPath(dir), []byte("AN OLDER CAUSE"), 0o600); err != nil {
		t.Fatal(err)
	}
	savedLauncher := launcher
	t.Cleanup(func() { launcher = savedLauncher })
	launcher = func(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
		_ = os.WriteFile(StartErrorPath(stateDir), []byte("THIS ATTEMPT: bind refused"), 0o600)
		return 0, func() error { return errors.New("exit 1") }, nil, nil
	}
	_, err := EnsureServer(context.Background(), dir, "test")
	if err == nil {
		t.Fatal("a server that exits at startup must be reported")
	}
	if !strings.Contains(err.Error(), "THIS ATTEMPT: bind refused") {
		t.Fatalf("the server's own cause must be reported: %v", err)
	}
	if strings.Contains(err.Error(), "AN OLDER CAUSE") {
		t.Fatalf("an older cause must not be retold: %v", err)
	}
}

// With no cause from this attempt, an older start-error file must not be
// retold: EnsureServer removes it before the launch.
func TestAnOlderStartCauseIsNotRetold(t *testing.T) {
	dir := t.TempDir()
	if err := SaveConfig(dir, Config{Schema: Schema, Enabled: true, Port: freePort(t)}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureToken(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(StartErrorPath(dir), []byte("AN OLDER CAUSE"), 0o600); err != nil {
		t.Fatal(err)
	}
	savedLauncher := launcher
	t.Cleanup(func() { launcher = savedLauncher })
	launcher = func(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
		return 0, func() error { return errors.New("exit 1") }, nil, nil
	}
	_, err := EnsureServer(context.Background(), dir, "test")
	if err == nil {
		t.Fatal("a server that exits at startup must be reported")
	}
	if strings.Contains(err.Error(), "AN OLDER CAUSE") {
		t.Fatalf("an older cause must not be retold: %v", err)
	}
}

// JUDGE-5-2: the security seat measured scheduler starts of 22.8, 66.4, 66.2,
// 4.6, 4.6, 34.5, 29.4 and 19.8 seconds on this machine. The budget must
// cover the worst of them, or a start that is working is reported failed.
func TestSchedulerBudgetCoversTheMeasuredWorstCase(t *testing.T) {
	const measuredWorst = 66400 * time.Millisecond
	if scheduledStartWait <= measuredWorst {
		t.Fatalf("scheduledStartWait %s does not cover the measured worst start %s", scheduledStartWait, measuredWorst)
	}
}
