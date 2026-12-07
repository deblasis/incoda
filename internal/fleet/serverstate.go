package fleet

import (
	"encoding/json"
	"os"

	"github.com/deblasis/incoda/internal/atomicfile"
)

// ServerState is <state>/fleet/server.json: who is listening, on what, from
// which build and config. A stale file is harmless; Ensure probes the address
// before trusting it.
type ServerState struct {
	PID         int      `json:"pid"`
	Version     string   `json:"version"`
	Fingerprint string   `json:"fingerprint"`
	Addrs       []string `json:"addrs"`
	Started     string   `json:"started"`
	// StartedByThisCall says EnsureServer spawned this server rather than
	// reusing one that was already up, so a caller can say so once. It is a
	// return value, not part of the published file.
	StartedByThisCall bool `json:"-"`
}

// ReadServerState reads the published state. Missing is an error satisfying
// errors.Is(err, os.ErrNotExist).
func ReadServerState(stateDir string) (ServerState, error) {
	b, err := os.ReadFile(ServerPath(stateDir))
	if err != nil {
		return ServerState{}, err
	}
	var st ServerState
	if err := json.Unmarshal(b, &st); err != nil {
		return ServerState{}, err
	}
	return st, nil
}

// WriteServerState publishes the listener atomically.
func WriteServerState(stateDir string, st ServerState) error {
	if err := os.MkdirAll(Dir(stateDir), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(ServerPath(stateDir), append(b, '\n'), 0o600)
}

// RemoveServerState deletes the file only when this process published it, so
// an old server shutting down cannot erase a newer one's state.
func RemoveServerState(stateDir string) {
	st, err := ReadServerState(stateDir)
	if err != nil || st.PID != os.Getpid() {
		return
	}
	_ = os.Remove(ServerPath(stateDir))
}

// LoopbackAddr returns the first published loopback listener, which is what
// local clients dial. It never returns a tailnet address for local control.
func (st ServerState) LoopbackAddr() (string, bool) {
	for _, a := range st.Addrs {
		if isLoopback(a) {
			return a, true
		}
	}
	return "", false
}
