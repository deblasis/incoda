//go:build windows

package rootguard

import (
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

// realVolume is the predicate that separates a real volume from a subst or
// other device mapping. Tests replace it to force a result.
var realVolume = isRealVolumeName

// queryVolumeName is the device-name probe. Tests replace it.
var queryVolumeName = func(drive string) (string, error) {
	p, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 1024)
	n, err := windows.QueryDosDevice(p, &buf[0], uint32(len(buf)))
	if err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// fixedRootsOS returns the root of every fixed, real drive, such as `C:\`,
// and a note for each fixed drive whose volume name could not be read. A
// subst reports DRIVE_FIXED, so the device name must also start `\Device\`;
// a removable, remote or CD-ROM drive is excluded as well.
func fixedRootsOS() ([]string, []string, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, nil, fmt.Errorf("enumerate drive roots: %w", err)
	}
	roots, notes := rootsFromMask(mask, windowsDriveType)
	return roots, notes, nil
}

// rootsFromMask is the testable form of fixedRootsOS. driveType is injected
// so a test can call it without a real drive.
func rootsFromMask(mask uint32, driveType func(root string) uint32) ([]string, []string) {
	return driveRoots(mask, driveType, queryVolumeName, realVolume)
}

func driveRoots(mask uint32, driveType func(root string) uint32, query func(drive string) (string, error), real func(string) bool) (roots, notes []string) {
	for i := range 26 {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		drive := string(rune('A'+i)) + ":"
		root := drive + `\`
		if driveType(root) != windows.DRIVE_FIXED {
			continue
		}
		name, err := query(drive)
		if err != nil || name == "" {
			notes = append(notes, fmt.Sprintf("root guard: cannot identify volume for %s; not watched", drive))
			continue
		}
		if !real(name) {
			continue
		}
		roots = append(roots, root)
	}
	return roots, notes
}

func windowsDriveType(root string) uint32 {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0
	}
	return windows.GetDriveType(p)
}

// isRealVolumeName reports whether QueryDosDevice named a real volume. A
// subst answers with a path such as `\??\C:\proj`, not a device name.
func isRealVolumeName(name string) bool {
	return strings.HasPrefix(name, `\Device\`)
}
