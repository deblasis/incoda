package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/atomicfile"
	"github.com/deblasis/incoda/internal/lockfile"
)

// ErrDisabled says the instance has not opted in. Callers treat it as "no
// fleet work", not as a failure.
var ErrDisabled = errors.New("fleet is disabled on this instance (enable it with: incoda fleet enable)")

// EnsureServer returns a live server for this instance, starting one when
// needed. Concurrent callers serialize on a lock, so two commands racing at
// the same moment leave one server, not two.
func EnsureServer(ctx context.Context, stateDir, version string) (ServerState, error) {
	cfg, err := LoadConfig(stateDir)
	if err != nil {
		return ServerState{}, err
	}
	if !cfg.Enabled {
		return ServerState{}, ErrDisabled
	}
	if _, err := EnsureToken(stateDir); err != nil {
		return ServerState{}, err
	}
	if st, ok := liveState(ctx, stateDir, cfg, version); ok {
		clearStartFailure(stateDir)
		return st, nil
	}
	// A spawn that could not bind is not retried on every command. Without
	// this, a port another program holds made each status, queues, peers and
	// run wait out the startup timeout, and appended to the log every time.
	// The marker is short-lived and tied to the config it failed under, so
	// fixing the port (`fleet port N`) or waiting it out both recover.
	if err := recentStartFailure(stateDir, cfg); err != nil {
		return ServerState{}, err
	}
	if err := os.MkdirAll(Dir(stateDir), 0o700); err != nil {
		return ServerState{}, err
	}
	lk, err := lockfile.Open(filepath.Join(Dir(stateDir), "start.lock"))
	if err != nil {
		return ServerState{}, err
	}
	defer lk.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ok, err := lk.TryLock()
		if err != nil {
			return ServerState{}, err
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			return ServerState{}, errors.New("fleet: another command is starting the server")
		}
		select {
		case <-ctx.Done():
			return ServerState{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer lk.Unlock()
	// The holder may have started it while we waited.
	if st, ok := liveState(ctx, stateDir, cfg, version); ok {
		return st, nil
	}
	// A launcher killed between creating its task and the server starting
	// leaves the task and the batch file behind, and no server ever runs to
	// remove them. Sweep what an earlier start left, under the lock so two
	// commands do not delete a task one of them is about to use. On a direct
	// start there is nothing to remove.
	//
	// A residue that cannot be removed is reported in the server's log on
	// the next start rather than refusing this one: a start that can work
	// must still be tried.
	sweepStaleLaunchResidue(stateDir)
	// Before anything is spawned, find out what already answers where this
	// server would listen. server.json is only a hint: a fresh state
	// directory has none, and a stale one can name a port that another
	// instance has taken since.
	//
	//   this instance's own stale server (other version or config): stopped,
	//     so the replacement can take the port;
	//   another state directory's server: never touched, and refused now,
	//     instead of after a spawn that cannot bind.
	portAddr := ""
	if p := cfg.EffectivePort(); p > 0 {
		portAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(p))
	}
	probed := map[string]bool{}
	for _, addr := range []string{func() string {
		if st, serr := ReadServerState(stateDir); serr == nil {
			return probeAddr(cfg, st)
		}
		return ""
	}(), portAddr} {
		if addr == "" || probed[addr] {
			continue
		}
		probed[addr] = true
		h, herr := healthWithin(ctx, addr, 500*time.Millisecond)
		if herr != nil {
			continue // nothing here
		}
		if h.Instance != instanceID(stateDir) {
			RemoveServerState(stateDir)
			return ServerState{}, fmt.Errorf("fleet: %s is held by another incoda instance; choose a different port with: incoda fleet port N", addr)
		}
		_ = shutdownWithin(ctx, addr, time.Second)
		waitUnhealthy(ctx, addr, 3*time.Second)
	}
	RemoveServerState(stateDir)
	logf, err := os.OpenFile(LogPath(stateDir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return ServerState{}, err
	}
	defer logf.Close()
	exe, err := os.Executable()
	if err != nil {
		return ServerState{}, err
	}
	// One attempt's cause, written by the server process itself. The log is
	// shared and append-only: its tail can hold an older run's refusal, and a
	// refusal can scroll out of it. This file belongs to this attempt only.
	_ = os.Remove(StartErrorPath(stateDir))
	pid, wait, cleanup, err := launchServer(exe, stateDir, logf)
	if err != nil {
		return ServerState{}, fmt.Errorf("fleet: starting the server: %w", err)
	}
	// A scheduler start is the one with a task and a batch file to clean up.
	// It is also the slow one: the Task Scheduler has been measured at over a
	// minute on a busy machine, so it gets a longer wait than a direct spawn.
	scheduled := cleanup != nil
	budget := directStartWait
	if scheduled {
		budget = scheduledStartWait
	}
	// keepResidue stops the cleanup below from running when this call gives up
	// on a scheduler start. The scheduler may still be about to run the task,
	// and deleting it then is what made a slow scheduler's start fail. The
	// server removes both when it starts; a later start sweeps any that stay
	// stale, and only after launchResidueGrace.
	keepResidue := false
	defer func() {
		if cleanup != nil && !keepResidue {
			cleanup()
		}
	}()
	// startCause is what a failed attempt left for the reason, if it left any.
	startCause := func() string {
		if b, rerr := os.ReadFile(StartErrorPath(stateDir)); rerr == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return ": " + s
			}
		}
		if s := strings.TrimSpace(logTail(LogPath(stateDir))); s != "" {
			return ": " + s
		}
		return ""
	}

	waitUntil := time.Now().Add(budget)
	// A scheduler start is not our child: there is no exit to wait for and
	// no pid of ours to match. Readiness then rests on the server publishing
	// server.json and answering with this state directory's instance id
	// (readyState), which is what keeps a stale or foreign file from
	// counting as success.
	exited := make(chan error, 1)
	if wait != nil {
		go func() { exited <- wait() }()
	}
	for time.Now().Before(waitUntil) {
		// The child is gone: nothing more will answer for it. A spawn that
		// could not bind ends here in well under a second instead of after
		// the whole wait, and the log says why.
		if wait != nil {
			select {
			case werr := <-exited:
				return ServerState{}, noteStartFailure(stateDir, cfg, fmt.Errorf("fleet: server exited at startup (%v)%s; see %s", exitText(werr), startCause(), LogPath(stateDir)))
			default:
			}
		}
		if st, serr := ReadServerState(stateDir); serr == nil && (pid == 0 || st.PID == pid) {
			if readyState(ctx, stateDir, cfg, st, st.PID) {
				clearStartFailure(stateDir)
				st.StartedByThisCall = true
				return st, nil
			}
		}
		if wait != nil {
			select {
			case werr := <-exited:
				return ServerState{}, noteStartFailure(stateDir, cfg, fmt.Errorf("fleet: server exited at startup (%v)%s; see %s", exitText(werr), startCause(), LogPath(stateDir)))
			case <-ctx.Done():
				keepResidue = scheduled
				return ServerState{}, ctx.Err()
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		select {
		case <-ctx.Done():
			keepResidue = scheduled
			return ServerState{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	keepResidue = scheduled
	cause := startCause()
	if scheduled {
		if cause != "" {
			return ServerState{}, noteStartFailureWith(stateDir, cfg,
				fmt.Errorf("fleet: the scheduler's start failed%s; see %s", cause, LogPath(stateDir)), false)
		}
		return ServerState{}, noteStartFailureWith(stateDir, cfg,
			fmt.Errorf("fleet: the scheduler did not start the server within %s; see %s (the task is left for the next start)", budget, LogPath(stateDir)), false)
	}
	return ServerState{}, noteStartFailure(stateDir, cfg, fmt.Errorf("fleet: server did not answer within %s%s; see %s", budget, cause, LogPath(stateDir)))
}

// directStartWait and scheduledStartWait bound how long a start may take to
// publish itself. A direct spawn answers in well under a second. A scheduler
// start waits on the Task Scheduler, which has been measured at over a minute
// on a busy machine: the 8 seconds this route used to get made the fallback
// give up while the scheduler was still about to run the task.
var (
	directStartWait    = 8 * time.Second
	scheduledStartWait = 60 * time.Second
)

// launcher starts the detached server and returns its pid with a function
// that waits for it to exit. Production is launchDetached; a test replaces
// it, because under `go test` os.Executable() is the test binary, and
// starting that with `fleet-serve` would run the tests again from inside a
// test: every run one more process, each the child of the last.
var launcher = launchDetached

func launchServer(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
	return launcher(exe, stateDir, logf)
}

func launchDetached(exe, stateDir string, logf *os.File) (int, func() error, func(), error) {
	// A fresh command for every attempt: an exec.Cmd can be started once,
	// and a start refused with access denied still marks it as started.
	build := func() *exec.Cmd {
		cmd := exec.Command(exe, "fleet-serve")
		cmd.Env = append(os.Environ(), "INCODA_DIR="+stateDir)
		cmd.Stdout = logf
		cmd.Stderr = logf
		cmd.Stdin = nil
		return cmd
	}
	cmd, cleanup, err := startDetached(build)
	if err != nil {
		return 0, nil, nil, err
	}
	if cmd == nil {
		// Started by the Task Scheduler: not our child, so there is no pid
		// to publish and no exit to wait for. The server publishes its own
		// pid in server.json and the caller polls for that.
		return 0, nil, cleanup, nil
	}
	return cmd.Process.Pid, cmd.Wait, nil, nil
}

// exitText names how a child ended, for the startup error.
func exitText(err error) string {
	if err == nil {
		return "exit 0"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Sprintf("exit %d", ee.ExitCode())
	}
	return err.Error()
}

// readyState says whether the server this process spawned is the one
// answering. Three things must agree: server.json names the spawned pid, the
// published address answers as a fleet server, and that answer carries this
// state directory's instance id.
//
// All three are needed. The pid alone does not say who answered: a spawn that
// could not bind leaves no state, and the port is then probed at its default,
// where another instance may be serving. A healthy answer alone is not this
// server either. Checking the instance id is what keeps a second state
// directory on a taken port from reporting the first instance's listener as
// its own.
func readyState(ctx context.Context, stateDir string, cfg Config, st ServerState, spawnedPID int) bool {
	if st.PID != spawnedPID {
		return false
	}
	addr := probeAddr(cfg, st)
	if addr == "" {
		return false
	}
	h, err := healthWithin(ctx, addr, 400*time.Millisecond)
	return err == nil && h.Fleet && h.Instance == instanceID(stateDir)
}

// StopServer asks this instance's server to stop and waits for it to release
// the port. It never kills a pid: a stale pid file may name an unrelated
// process, and a server that belongs to another state directory is reported,
// not touched. stopped says whether a server of this instance was actually
// shut down, so the caller can tell "stopped" from "nothing was listening".
//
// server.json is a hint, not the truth. When it is missing or stale, the
// configured port is probed directly: a detached server whose state file was
// deleted keeps serving, and a `stop` that reported success while it did
// would leave a listener up.
func StopServer(ctx context.Context, stateDir string) (stopped bool, err error) {
	cfg, _ := ReadConfig(stateDir)
	seen := map[string]bool{}
	try := func(addr string) {
		if err != nil || addr == "" || seen[addr] {
			return
		}
		seen[addr] = true
		h, herr := healthWithin(ctx, addr, 500*time.Millisecond)
		if herr != nil {
			return // nothing answers here
		}
		if h.Instance != instanceID(stateDir) {
			err = fmt.Errorf("fleet: %s is held by another incoda instance; not stopping it", addr)
			return
		}
		if serr := shutdownWithin(ctx, addr, time.Second); serr != nil {
			var ae *APIError
			if !errors.As(serr, &ae) {
				err = serr
				return
			}
		}
		waitUnhealthy(ctx, addr, 3*time.Second)
		stopped = true
	}
	if st, serr := ReadServerState(stateDir); serr == nil {
		try(probeAddr(cfg, st))
	}
	// The port this config names, reached on loopback, catches a server whose
	// state file is gone and one that was published under a wildcard bind.
	if p := cfg.EffectivePort(); p > 0 {
		try(net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
	}
	RemoveServerState(stateDir)
	clearStartFailure(stateDir)
	return stopped, err
}

// LocalHealth reports whether this instance currently serves and what it
// says about itself.
func LocalHealth(ctx context.Context, stateDir string) (Health, bool) {
	st, err := ReadServerState(stateDir)
	if err != nil {
		return Health{}, false
	}
	cfg, _ := LoadConfig(stateDir)
	addr := probeAddr(cfg, st)
	if addr == "" {
		return Health{}, false
	}
	h, err := healthWithin(ctx, addr, 500*time.Millisecond)
	return h, err == nil && h.Instance == instanceID(stateDir)
}

func liveState(ctx context.Context, stateDir string, cfg Config, version string) (ServerState, bool) {
	st, err := ReadServerState(stateDir)
	if err != nil {
		return ServerState{}, false
	}
	if st.Version != version || st.Fingerprint != cfg.Fingerprint() {
		return ServerState{}, false
	}
	addr := probeAddr(cfg, st)
	if addr == "" {
		return ServerState{}, false
	}
	h, err := healthWithin(ctx, addr, 500*time.Millisecond)
	if err != nil || !h.Fleet || h.Instance != instanceID(stateDir) {
		return ServerState{}, false
	}
	return st, true
}

func probeAddr(cfg Config, st ServerState) string {
	if a, ok := st.LoopbackAddr(); ok {
		return a
	}
	// A wildcard bind has no loopback entry, but its port still answers on
	// 127.0.0.1. Prefer the published port over the config's: the config may
	// just have been edited, and this probe is aimed at the server that is
	// still running on the old one.
	for _, a := range st.Addrs {
		if _, port, err := net.SplitHostPort(a); err == nil {
			return net.JoinHostPort("127.0.0.1", port)
		}
	}
	if cfg.EffectivePort() > 0 {
		return fmt.Sprintf("127.0.0.1:%d", cfg.EffectivePort())
	}
	return ""
}

func waitUnhealthy(ctx context.Context, addr string, limit time.Duration) {
	end := time.Now().Add(limit)
	for time.Now().Before(end) {
		_, err := healthWithin(ctx, addr, 200*time.Millisecond)
		if err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func healthWithin(ctx context.Context, addr string, d time.Duration) (Health, error) {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return NewClientURL("http://"+addr, "").Health(c)
}

func shutdownWithin(ctx context.Context, addr string, d time.Duration) error {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return NewClientURL("http://"+addr, "").Shutdown(c)
}

func logTail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	if len(lines) == 1 && lines[0] == "" {
		return ""
	}
	return "\n" + strings.Join(lines, "\n")
}

// startFailureTTL is how long a failed spawn is remembered. Long enough that
// a run of read-only commands does not each pay for the same dead port, short
// enough that the next thing the user tries after freeing it works.
const startFailureTTL = 2 * time.Minute

type startFailure struct {
	Fingerprint string    `json:"fingerprint"`
	At          time.Time `json:"at"`
	Reason      string    `json:"reason"`
	// Port says whether "fix the port" is the right advice when this failure
	// is retold. A refusal that names its own remedy (start tailscale, or
	// `incoda fleet bind`) sets it false; a bind that could not be made sets
	// it true. It is a value rather than a substring test on the reason,
	// which was wrong in both directions on the log tail it used to read.
	Port bool `json:"port"`
}

func startFailurePath(stateDir string) string {
	return filepath.Join(Dir(stateDir), "start-failed.json")
}

// StartErrorPath is where the server process writes the error that stopped
// it, so the launcher can name this attempt's cause rather than guessing from
// the shared, append-only server log.
func StartErrorPath(stateDir string) string {
	return filepath.Join(Dir(stateDir), "start-error.txt")
}

// selfNamedRemedies are the phrases with which a refusal names its own way
// out. A reason that carries one keeps it and is retold without port advice.
var selfNamedRemedies = []string{"incoda fleet bind", "start tailscale"}

// noteStartFailure records why a spawn failed and returns the error. The port
// remedy is assumed unless the reason names one of its own.
func noteStartFailure(stateDir string, cfg Config, err error) error {
	port := true
	for _, s := range selfNamedRemedies {
		if strings.Contains(err.Error(), s) {
			port = false
			break
		}
	}
	return noteStartFailureWith(stateDir, cfg, err, port)
}

// noteStartFailureWith records why a spawn failed, and whether the port
// remedy fits it, and returns the error.
func noteStartFailureWith(stateDir string, cfg Config, err error, port bool) error {
	b, merr := json.Marshal(startFailure{Fingerprint: cfg.Fingerprint(), At: time.Now(), Reason: err.Error(), Port: port})
	if merr != nil {
		return err
	}
	_ = os.MkdirAll(Dir(stateDir), 0o700)
	_ = atomicfile.Write(startFailurePath(stateDir), b, 0o600)
	return err
}

// recentStartFailure returns the remembered error when the last spawn failed
// under this exact config and recently. A live server always wins: it is
// probed first, so a listener that came up some other way is used.
func recentStartFailure(stateDir string, cfg Config) error {
	b, err := os.ReadFile(startFailurePath(stateDir))
	if err != nil {
		return nil
	}
	var f startFailure
	if json.Unmarshal(b, &f) != nil || f.Fingerprint != cfg.Fingerprint() {
		clearStartFailure(stateDir)
		return nil
	}
	if time.Since(f.At) > startFailureTTL {
		clearStartFailure(stateDir)
		return nil
	}
	// The remedy must fit the fault: a bind that could not be made is fixed
	// with `fleet port`, and a refusal that names its own way out must not be
	// retold with that advice. Which it is comes from the failure, not from
	// reading the reason's text.
	suffix := " (not retried since a recent failure"
	if f.Port {
		suffix += "; fix the port with: incoda fleet port N"
	}
	suffix += ")"
	return fmt.Errorf("%s%s", f.Reason, suffix)
}

func clearStartFailure(stateDir string) { _ = os.Remove(startFailurePath(stateDir)) }

// StartFailurePath is where a failed spawn is remembered, for callers that
// need to see or remove the marker without starting anything.
func StartFailurePath(stateDir string) string { return startFailurePath(stateDir) }

// ClearStartFailure forgets a remembered spawn failure. `fleet start` and
// `fleet enable` call it: the user asking for the listener explicitly is the
// signal that the cause may be gone, and the two-minute memory must not hold
// them off after they have fixed it.
func ClearStartFailure(stateDir string) { clearStartFailure(stateDir) }
