package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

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
		return st, nil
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
	// A stale server with a different version or config is stopped before
	// the replacement starts listening on the same port. A server owned by
	// another state directory is never stopped: it is not ours, and the
	// caller gets a port error instead.
	if st, err := ReadServerState(stateDir); err == nil {
		if addr := probeAddr(cfg, st); addr != "" {
			if h, herr := healthWithin(ctx, addr, 500*time.Millisecond); herr == nil {
				if h.Instance != instanceID(stateDir) {
					return ServerState{}, fmt.Errorf("fleet: %s is held by another incoda instance; choose a different port with: incoda fleet port N", addr)
				}
				_ = shutdownWithin(ctx, addr, time.Second)
				waitUnhealthy(ctx, addr, 3*time.Second)
			}
		}
		RemoveServerState(stateDir)
	}
	logf, err := os.OpenFile(LogPath(stateDir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return ServerState{}, err
	}
	defer logf.Close()
	exe, err := os.Executable()
	if err != nil {
		return ServerState{}, err
	}
	cmd := exec.Command(exe, "fleet-serve")
	cmd.Env = append(os.Environ(), "INCODA_DIR="+stateDir)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Stdin = nil
	detachDaemon(cmd)
	if err := cmd.Start(); err != nil {
		return ServerState{}, fmt.Errorf("fleet: starting the server: %w", err)
	}
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()

	waitUntil := time.Now().Add(8 * time.Second)
	for time.Now().Before(waitUntil) {
		st, err := ReadServerState(stateDir)
		if err == nil && st.PID == pid {
			addr := probeAddr(cfg, st)
			if addr != "" {
				if h, err := healthWithin(ctx, addr, 400*time.Millisecond); err == nil && h.Fleet {
					return st, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ServerState{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return ServerState{}, fmt.Errorf("fleet: server did not answer within 8s; see %s%s", LogPath(stateDir), logTail(LogPath(stateDir)))
}

// StopServer asks the local server to stop, then waits for it to release the
// port. It never kills a pid: a stale pid file may name an unrelated process.
func StopServer(ctx context.Context, stateDir string) error {
	st, err := ReadServerState(stateDir)
	if err != nil {
		return nil
	}
	cfg, _ := LoadConfig(stateDir)
	addr := probeAddr(cfg, st)
	if addr == "" {
		return nil
	}
	h, herr := healthWithin(ctx, addr, 500*time.Millisecond)
	if herr != nil {
		// Nothing answers: the server is already gone.
		return nil
	}
	if h.Instance != instanceID(stateDir) {
		return fmt.Errorf("fleet: %s is held by another incoda instance; not stopping it", addr)
	}
	if err := shutdownWithin(ctx, addr, time.Second); err != nil {
		var ae *APIError
		if !errors.As(err, &ae) {
			return err
		}
	}
	waitUnhealthy(ctx, addr, 3*time.Second)
	return nil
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
