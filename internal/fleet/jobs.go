package fleet

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/deblasis/incoda/internal/atomicfile"
	"github.com/deblasis/incoda/internal/lockfile"
)

// Dispatched is one job this machine sent to a peer. It is how a local
// `status` can name the remote work after the peer's view scrolls away.
type Dispatched struct {
	Peer    string   `json:"peer"`
	Job     string   `json:"job"`
	Queue   string   `json:"queue"`
	PID     int      `json:"pid"`
	Command []string `json:"command,omitempty"`
	Owner   string   `json:"owner,omitempty"`
	Started string   `json:"started,omitempty"`
	At      int64    `json:"at"`
}

func dispatchedPath(stateDir string) string { return filepath.Join(Dir(stateDir), "dispatched.json") }
func dispatchedLock(stateDir string) string { return filepath.Join(Dir(stateDir), "dispatched.lock") }

// RecordDispatched appends one entry under a file lock and keeps the list
// bounded: the local view is a recent-work log, not an archive.
func RecordDispatched(stateDir string, d Dispatched) error {
	if d.At == 0 {
		d.At = time.Now().UnixNano()
	}
	if err := os.MkdirAll(Dir(stateDir), 0o700); err != nil {
		return err
	}
	lk, err := lockfile.Open(dispatchedLock(stateDir))
	if err != nil {
		return err
	}
	defer lk.Close()
	if err := lk.Lock(); err != nil {
		return err
	}
	defer lk.Unlock()

	list, _ := LoadDispatched(stateDir)
	list = append(list, d)
	cutoff := time.Now().Add(-7 * 24 * time.Hour).UnixNano()
	kept := list[:0]
	for _, e := range list {
		if e.At >= cutoff {
			kept = append(kept, e)
		}
	}
	if len(kept) > 200 {
		kept = kept[len(kept)-200:]
	}
	b, err := json.MarshalIndent(kept, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(dispatchedPath(stateDir), append(b, '\n'), 0o600)
}

// LoadDispatched reads the recent dispatch list. A missing file is empty.
func LoadDispatched(stateDir string) ([]Dispatched, error) {
	b, err := os.ReadFile(dispatchedPath(stateDir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Dispatched
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	return list, nil
}
