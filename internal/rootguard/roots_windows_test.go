//go:build windows

package rootguard

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestIsRealVolumeName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{`\Device\HarddiskVolume3`, true},
		{`\??\C:\proj`, false},
		{``, false},
	}
	for _, tt := range tests {
		if got := isRealVolumeName(tt.name); got != tt.want {
			t.Fatalf("isRealVolumeName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestDriveRootsFiltersByVolumeName(t *testing.T) {
	const mask = uint32(1) << ('R' - 'A')
	fixed := func(string) uint32 { return windows.DRIVE_FIXED }
	removable := func(string) uint32 { return windows.DRIVE_REMOVABLE }
	device := func(string) (string, error) { return `\Device\HarddiskVolume3`, nil }
	subst := func(string) (string, error) { return `\??\C:\proj`, nil }
	broken := func(string) (string, error) { return "", errors.New("no device") }
	empty := func(string) (string, error) { return "", nil }

	if roots, _ := driveRoots(mask, fixed, device, isRealVolumeName); len(roots) != 1 || roots[0] != `R:\` {
		t.Fatalf("device root = %v", roots)
	}
	if roots, _ := driveRoots(mask, fixed, subst, isRealVolumeName); len(roots) != 0 {
		t.Fatalf("subst root included: %v", roots)
	}
	if roots, _ := driveRoots(mask, removable, device, isRealVolumeName); len(roots) != 0 {
		t.Fatalf("removable root included: %v", roots)
	}
	for _, query := range []func(string) (string, error){broken, empty} {
		roots, notes := driveRoots(mask, fixed, query, isRealVolumeName)
		if len(roots) != 0 {
			t.Fatalf("unqueryable root included: %v", roots)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "cannot identify volume for R:; not watched") {
			t.Fatalf("unqueryable root note = %v", notes)
		}
	}
}

func TestDriveRootsCallsPredicateForEveryPresentDrive(t *testing.T) {
	const mask = uint32(1)<<('C'-'A') | uint32(1)<<('D'-'A')
	fixed := func(string) uint32 { return windows.DRIVE_FIXED }
	query := func(drive string) (string, error) { return `\Device\` + drive[:1], nil }
	var seen []string
	real := func(name string) bool {
		seen = append(seen, name)
		return name == `\Device\D`
	}
	roots, notes := driveRoots(mask, fixed, query, real)
	if len(seen) != 2 || seen[0] != `\Device\C` || seen[1] != `\Device\D` {
		t.Fatalf("predicate saw %v, want C: and D:", seen)
	}
	if len(notes) != 0 {
		t.Fatalf("unexpected notes: %v", notes)
	}
	if len(roots) != 1 || roots[0] != `D:\` {
		t.Fatalf("false predicate did not exclude C:; roots = %v", roots)
	}
}

func TestRootsFromMaskExcludesSubst(t *testing.T) {
	saved := queryVolumeName
	defer func() { queryVolumeName = saved }()
	queryVolumeName = func(string) (string, error) { return `\??\C:\proj`, nil }

	roots, notes := rootsFromMask(uint32(1)<<('R'-'A'), func(string) uint32 { return windows.DRIVE_FIXED })
	if len(roots) != 0 {
		t.Fatalf("subst accepted by production predicate: %v", roots)
	}
	if len(notes) != 0 {
		t.Fatalf("subst produced notes: %v", notes)
	}
}

func TestRootsFromMaskNotesUnidentifiable(t *testing.T) {
	saved := queryVolumeName
	defer func() { queryVolumeName = saved }()
	for _, query := range []func(string) (string, error){
		func(string) (string, error) { return "", errors.New("no device") },
		func(string) (string, error) { return "", nil },
	} {
		queryVolumeName = query
		roots, notes := rootsFromMask(uint32(1)<<('R'-'A'), func(string) uint32 { return windows.DRIVE_FIXED })
		if len(roots) != 0 {
			t.Fatalf("unqueryable drive included: %v", roots)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "cannot identify volume for R:; not watched") {
			t.Fatalf("notes = %v", notes)
		}
	}
}

func TestRealVolumeSeamForcesPredicate(t *testing.T) {
	savedReal, savedQuery := realVolume, queryVolumeName
	defer func() { realVolume, queryVolumeName = savedReal, savedQuery }()

	realVolume = func(string) bool { return true }
	queryVolumeName = func(string) (string, error) { return `\??\C:\proj`, nil }

	roots, notes := rootsFromMask(uint32(1)<<('R'-'A'), func(string) uint32 { return windows.DRIVE_FIXED })
	if len(roots) != 1 || roots[0] != `R:\` {
		t.Fatalf("forced predicate did not include R: %v %v", roots, notes)
	}
}
