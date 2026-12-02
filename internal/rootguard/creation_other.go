//go:build !windows

package rootguard

import (
	"os"
	"time"
)

// creationTime is unavailable outside Windows. The guard is inert there;
// only the standalone sweep can run, and it falls back to mtime checks.
func creationTime(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
