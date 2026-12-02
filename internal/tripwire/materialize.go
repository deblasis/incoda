package tripwire

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Shims is a materialised shim directory. A nil or zero Shims is inert.
type Shims struct {
	// Dir is the private directory prepended to the child's PATH. It is
	// empty when nothing was materialised.
	Dir string
}

// Prepare materialises every shim in m that applies to goos into a new
// private directory under the system temporary directory. It returns
// (nil, nil) when m is nil, has no shims, or has none for goos.
func Prepare(m *Manifest, goos string) (s *Shims, err error) {
	if m == nil {
		return nil, nil
	}
	if err := m.checkNames(goos == "windows"); err != nil {
		return nil, err
	}
	var applicable []Shim
	for _, shim := range m.Shims {
		if shim.Applies(goos) {
			applicable = append(applicable, shim)
		}
	}
	if len(applicable) == 0 {
		return nil, nil
	}
	dir, err := os.MkdirTemp("", "incoda-tripwires-")
	if err != nil {
		return nil, fmt.Errorf("create shim directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	for _, shim := range applicable {
		if err := writeShim(dir, m.Root, shim); err != nil {
			return nil, err
		}
	}
	return &Shims{Dir: dir}, nil
}

// writeShim writes the shim body and its companions.
func writeShim(dir, root string, shim Shim) error {
	body := []byte(shim.Body)
	if shim.Path != "" {
		full, err := containedPath(root, shim.Path)
		if err != nil {
			return fmt.Errorf("shim %q: %w", shim.Name, err)
		}
		f, err := os.Open(full)
		if err != nil {
			return fmt.Errorf("shim %q: read %s: %w", shim.Name, shim.Path, err)
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return fmt.Errorf("shim %q: read %s: %w", shim.Name, shim.Path, err)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("shim %q: path %q is not a regular file", shim.Name, shim.Path)
		}
		body, err = io.ReadAll(f)
		if err != nil {
			return fmt.Errorf("shim %q: read %s: %w", shim.Name, shim.Path, err)
		}
	}
	exec := []string{}
	if shim.Exec != "" {
		exec = append(exec, shim.Exec)
	}
	target := filepath.Join(dir, shim.Name)
	if err := os.WriteFile(target, body, 0o755); err != nil {
		return fmt.Errorf("shim %q: write: %w", shim.Name, err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		return fmt.Errorf("shim %q: make executable: %w", shim.Name, err)
	}
	if err := writeCompanion(dir, shim.Name+".allow", shim.Allow); err != nil {
		return fmt.Errorf("shim %q: allowlist: %w", shim.Name, err)
	}
	if err := writeCompanion(dir, shim.Name+".exec", exec); err != nil {
		return fmt.Errorf("shim %q: exec: %w", shim.Name, err)
	}
	return nil
}

// writeCompanion writes one value per line. An empty list still writes the
// file: a shim can tell "allowlist present and empty" from "no allowlist".
func writeCompanion(dir, name string, values []string) error {
	var b strings.Builder
	for _, v := range values {
		b.WriteString(v)
		b.WriteByte('\n')
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o644)
}

// Cleanup removes the shim directory. It is safe on a nil Shims.
func (s *Shims) Cleanup() error {
	if s == nil || s.Dir == "" {
		return nil
	}
	err := os.RemoveAll(s.Dir)
	s.Dir = ""
	return err
}

// InjectPath returns env with dir first on PATH. An empty dir returns env
// unchanged, so a run without a manifest hands the child exactly the
// environment it handed it before.
func InjectPath(env []string, dir string) []string {
	if dir == "" {
		return env
	}
	return injectPath(env, dir, runtime.GOOS == "windows", string(os.PathListSeparator))
}

// injectPath collapses every PATH entry to one, using the last value, then
// prepends dir. os/exec passes the last value of a duplicated key to the
// child, so rewriting the first entry would put the shim directory on a PATH
// the child never sees.
func injectPath(env []string, dir string, fold bool, sep string) []string {
	if dir == "" {
		return env
	}
	last := -1
	for i, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && pathKeyEqual(k, fold) {
			last = i
		}
	}
	if last < 0 {
		out := make([]string, len(env), len(env)+1)
		copy(out, env)
		return append(out, "PATH="+dir)
	}
	k, v, _ := strings.Cut(env[last], "=")
	merged := k + "=" + dir
	if v != "" {
		merged += sep + v
	}
	out := make([]string, 0, len(env))
	for i, kv := range env {
		if key, _, ok := strings.Cut(kv, "="); ok && pathKeyEqual(key, fold) {
			if i == last {
				out = append(out, merged)
			}
			continue
		}
		out = append(out, kv)
	}
	return out
}

func pathKeyEqual(k string, fold bool) bool {
	if fold {
		return strings.EqualFold(k, "PATH")
	}
	return k == "PATH"
}
