//go:build windows

package rootguard

import (
	"os"
	"syscall"
	"time"
)

// creationTime returns the creation time the platform reports. Windows keeps
// it separately from the modification time, so a directory made moments ago
// is still young after its timestamps were copied from an older tree.
func creationTime(fi os.FileInfo) (time.Time, bool) {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(0, d.CreationTime.Nanoseconds()), true
}
