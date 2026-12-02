//go:build !windows

package rootguard

// fixedRootsOS is a no-op outside Windows: the guard only exists to catch
// children of Windows drive roots.
func fixedRootsOS() ([]string, []string, error) { return nil, nil, nil }
