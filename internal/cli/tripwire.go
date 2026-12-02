package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/deblasis/incoda/internal/rootguard"
	"github.com/deblasis/incoda/internal/textsafe"
	"github.com/deblasis/incoda/internal/tripwire"
)

// rootChecker is the part of the guard a run uses.
type rootChecker interface {
	Check(io.Writer)
}

// rootGuardNew is a test seam: production builds the real guard from the
// manifest's [root_guard] table.
var rootGuardNew = func(cfg tripwire.RootGuard) rootChecker {
	return rootguard.New(cfg)
}

// trustTripwiresFromEnv reports whether INCODA_TRUST_TRIPWIRES is "1". Any
// other value, including an empty one, leaves the manifest untrusted.
func trustTripwiresFromEnv() bool {
	return strings.TrimSpace(os.Getenv("INCODA_TRUST_TRIPWIRES")) == "1"
}

// prepareTripwires reads the manifest at the repository root of start and
// materialises its shims for this platform, but only when trusted is set.
// An untrusted run does not open the manifest: the returned skipped path
// names one that is present, so the caller can report it once. A nil
// manifest with an empty skipped path is inert: no directory was created,
// no guard is configured, and the child's environment stays as it was.
func prepareTripwires(start string, trusted bool) (*tripwire.Manifest, *tripwire.Shims, string, error) {
	if !trusted {
		root, err := tripwire.RepoRoot(start)
		if err != nil {
			return nil, nil, "", err
		}
		path := filepath.Join(root, tripwire.FileName)
		if _, err := os.Lstat(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil, "", nil
			}
			return nil, nil, "", fmt.Errorf("%s: %w", path, err)
		}
		return nil, nil, path, nil
	}
	m, err := tripwire.Load(start)
	if err != nil {
		return nil, nil, "", err
	}
	if m == nil {
		return nil, nil, "", nil
	}
	s, err := tripwire.Prepare(m, runtime.GOOS)
	if err != nil {
		return nil, nil, "", err
	}
	return m, s, "", nil
}

// manifestSkipNotice is the one stderr line an untrusted run prints when the
// repository root holds a manifest it did not open.
func manifestSkipNotice(path string) string {
	return fmt.Sprintf("incoda: ignoring %s: the manifest is executable content; pass --trust-tripwires (or set INCODA_TRUST_TRIPWIRES=1) to apply it", textsafe.Escape(path))
}

// runChildEnv is childEnv with the shim directory first on PATH when one was
// materialised. With an empty shimDir the result is exactly childEnv's.
func runChildEnv(held, shimDir string) []string {
	return tripwire.InjectPath(childEnv(startEnv, held), shimDir)
}
