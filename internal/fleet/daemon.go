package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
