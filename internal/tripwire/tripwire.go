// Package tripwire reads the repository's declarative shim manifest and
// materialises the shims a run puts in front of its child's PATH.
//
// The manifest is one TOML file at the repository root. It is inert when
// absent: no directory, no environment change.
package tripwire

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"
)

// FileName is the manifest a repository puts at its root.
const FileName = ".incoda-tripwires.toml"

// Manifest is the parsed form of FileName. Root is the absolute directory
// holding the manifest; Path fields are relative to it.
type Manifest struct {
	Root      string
	Shims     []Shim
	RootGuard RootGuard
}

// RootGuard is the [root_guard] table. Enabled is false unless the manifest
// says otherwise. Allow lists names that may be created directly under a
// drive root. The guard only reports; deletion is `incoda root-strays
// --sweep --yes`.
type RootGuard struct {
	Enabled bool
	Allow   []string
}

// Shim is one declared shim. Exactly one of Path and Body is set.
type Shim struct {
	// Name is the executable name placed on PATH. It is one path
	// component: letters, digits, '_' and '-'.
	Name string
	// OS lists GOOS values this shim applies to, or the pseudo-OS
	// "unix" for every non-Windows GOOS. Empty means every platform.
	OS []string
	// Path is a repository-relative file copied to the shim directory.
	Path string
	// Body is the shim script written verbatim when Path is empty.
	Body string
	// Allow is the list of names the shim may create directly under a
	// drive root. It is materialised beside the shim as NAME.allow, one
	// name per line, for the script to read.
	Allow []string
	// Exec is the absolute path of the real command a shim hands off to.
	// It is materialised as NAME.exec. The shim's shell resolves it, so a
	// Windows shim under Git Bash names its POSIX path (for example
	// /usr/bin/mkdir). Empty leaves the shim without a hand-off target.
	Exec string
}

// Applies reports whether the shim is for goos. An empty OS list means all.
func (s Shim) Applies(goos string) bool {
	if len(s.OS) == 0 {
		return true
	}
	for _, o := range s.OS {
		if o == goos || (o == "unix" && goos != "windows") {
			return true
		}
	}
	return false
}

// RepoRoot returns the root a manifest is read from: the first ancestor of
// start (start included) holding a .git entry. Outside a repository it
// returns start itself, so a manifest there still applies and an unrelated
// parent directory's manifest does not.
func RepoRoot(start string) (string, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	first := dir
	for {
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		switch {
		case err == nil:
			return dir, nil
		case !errors.Is(err, os.ErrNotExist):
			return "", fmt.Errorf("look for %s: %w", filepath.Join(dir, ".git"), err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return first, nil
		}
		dir = parent
	}
}

// Load reads the manifest at the repository root of start. It returns
// (nil, nil) when the root has no manifest. A manifest that is a symlink, or
// whose resolved path is outside the repository root, is refused: the file
// must be repository content, not a pointer to somewhere else.
func Load(start string) (*Manifest, error) {
	root, err := RepoRoot(start)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, FileName)
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %w", path, err)
	case fi.Mode()&os.ModeSymlink != 0:
		return nil, fmt.Errorf("%s is a symlink; a manifest must be a regular file inside the repository", path)
	case fi.IsDir():
		return nil, fmt.Errorf("%s is a directory, not a file", path)
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootReal = root
	}
	pathReal, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	sep := string(filepath.Separator)
	rel, err := filepath.Rel(rootReal, pathReal)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
		return nil, fmt.Errorf("%s resolves outside the repository root", path)
	}
	f, err := os.Open(pathReal)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	m, err := Parse(f, root)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// Parse reads the TOML subset the manifest uses: [[shim]] tables, one
// [root_guard] table, string, boolean, string-array and # comment syntax.
// Unknown keys, unknown tables and values outside a table are errors, so a
// typo cannot silently disable a tripwire.
func Parse(r io.Reader, root string) (*Manifest, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	m := &Manifest{Root: abs}
	text := strings.TrimPrefix(string(data), "\ufeff")
	var cur *Shim
	inRootGuard := false
	rootGuardSeen := false
	table := "shim"
	seen := map[string]bool{}
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(stripComment(raw))
		if line == "" {
			continue
		}
		if line == "[[shim]]" {
			m.Shims = append(m.Shims, Shim{})
			cur = &m.Shims[len(m.Shims)-1]
			inRootGuard = false
			table = "shim"
			seen = map[string]bool{}
			continue
		}
		if line == "[root_guard]" {
			if rootGuardSeen {
				return nil, fmt.Errorf("line %d: duplicate [root_guard] table", i+1)
			}
			rootGuardSeen = true
			cur = nil
			inRootGuard = true
			table = "root_guard"
			seen = map[string]bool{}
			continue
		}
		if strings.HasPrefix(line, "[") {
			return nil, fmt.Errorf("line %d: unknown table %q; the manifest has [[shim]] and [root_guard]", i+1, line)
		}
		if cur == nil && !inRootGuard {
			return nil, fmt.Errorf("line %d: key outside a [[shim]] or [root_guard] table", i+1)
		}
		key, val, ok := cutKey(line)
		if !ok {
			return nil, fmt.Errorf("line %d: want key = value, got %q", i+1, line)
		}
		if !bareKey(key) {
			return nil, fmt.Errorf("line %d: bad key %q", i+1, key)
		}
		if seen[key] {
			return nil, fmt.Errorf("line %d: duplicate key %q in one %s table", i+1, key, table)
		}
		seen[key] = true
		if inRootGuard {
			switch key {
			case "enabled":
				m.RootGuard.Enabled, err = parseBool(val)
			case "allow":
				m.RootGuard.Allow, err = parseArray(val)
			default:
				return nil, fmt.Errorf("line %d: unknown key %q in [root_guard]", i+1, key)
			}
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %v", i+1, key, err)
			}
			continue
		}
		switch key {
		case "name":
			cur.Name, err = parseString(val)
		case "body":
			cur.Body, err = parseString(val)
		case "path":
			cur.Path, err = parseString(val)
		case "os":
			cur.OS, err = parseArray(val)
		case "allow":
			cur.Allow, err = parseArray(val)
		case "exec":
			cur.Exec, err = parseString(val)
		default:
			return nil, fmt.Errorf("line %d: unknown key %q", i+1, key)
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %s: %v", i+1, key, err)
		}
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manifest) validate() error {
	if err := m.checkNames(runtime.GOOS == "windows"); err != nil {
		return err
	}
	if err := m.validateRootGuard(); err != nil {
		return err
	}
	for i := range m.Shims {
		s := &m.Shims[i]
		where := fmt.Sprintf("shim %d", i+1)
		if (s.Path == "") == (s.Body == "") {
			return fmt.Errorf("%s (%s): exactly one of path or body is required", where, s.Name)
		}
		if s.Body != "" && strings.TrimSpace(s.Body) == "" {
			return fmt.Errorf("%s (%s): body is empty", where, s.Name)
		}
		for _, o := range s.OS {
			if !validOS(o) {
				return fmt.Errorf("%s (%s): unknown os %q", where, s.Name, o)
			}
		}
		for _, a := range s.Allow {
			if !validAllow(a) {
				return fmt.Errorf("%s (%s): allow entry %q must be one path component", where, s.Name, a)
			}
		}
		if err := validExec(s.Exec); err != nil {
			return fmt.Errorf("%s (%s): %w", where, s.Name, err)
		}
		if s.Path != "" {
			if err := m.checkPath(s); err != nil {
				return fmt.Errorf("%s (%s): %w", where, s.Name, err)
			}
		}
	}
	return nil
}

func (m *Manifest) validateRootGuard() error {
	for _, a := range m.RootGuard.Allow {
		if !validAllow(a) {
			return fmt.Errorf("root_guard: allow entry %q must be one path component", a)
		}
	}
	return nil
}

// checkNames rejects an empty or invalid name, a repeated name, and, when
// fold is set, names that differ only in case. Windows keeps one file per
// case-folded name, so "mkdir" and "MKDIR" would overwrite each other.
func (m *Manifest) checkNames(fold bool) error {
	seen := make(map[string]int, len(m.Shims))
	folded := make(map[string]int, len(m.Shims))
	for i := range m.Shims {
		s := &m.Shims[i]
		where := fmt.Sprintf("shim %d", i+1)
		if s.Name == "" {
			return fmt.Errorf("%s: missing name", where)
		}
		if !nameRE.MatchString(s.Name) {
			return fmt.Errorf("%s: name %q must be one path component of letters, digits, '_' or '-'", where, s.Name)
		}
		if prev, ok := seen[s.Name]; ok {
			return fmt.Errorf("%s: name %q already used by shim %d", where, s.Name, prev)
		}
		seen[s.Name] = i + 1
		if fold {
			key := strings.ToLower(s.Name)
			if prev, ok := folded[key]; ok {
				return fmt.Errorf("%s: name %q collides with shim %d: names differing only in case share one file on Windows", where, s.Name, prev)
			}
			folded[key] = i + 1
		}
	}
	return nil
}

// validExec accepts an empty hand-off target or an absolute path in either
// POSIX form (/usr/bin/mkdir) or Windows drive/UNC form, since a manifest may
// target the other platform. It refuses a relative path and any control
// character, so the shim's exec file stays one line.
func validExec(exec string) error {
	if exec == "" {
		return nil
	}
	if strings.ContainsAny(exec, "\r\n\x00") {
		return fmt.Errorf("exec must be one line")
	}
	if !absoluteExec(exec) {
		return fmt.Errorf("exec %q must be an absolute path", exec)
	}
	return nil
}

func absoluteExec(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return true
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return true
	}
	return len(p) >= 3 &&
		(p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func (m *Manifest) checkPath(s *Shim) error {
	full, err := containedPath(m.Root, s.Path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(full)
	if err != nil {
		return fmt.Errorf("path %q: %w", s.Path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("path %q is not a regular file", s.Path)
	}
	s.Path = filepath.Clean(filepath.FromSlash(s.Path))
	return nil
}

// containedPath resolves rel below root, refusing an absolute path, a path
// that climbs out lexically, and a path whose resolved target leaves root
// after symlinks. Its result is the real path to read.
func containedPath(root, rel string) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", fmt.Errorf("repository root %q must be an absolute path", root)
	}
	raw := filepath.FromSlash(rel)
	if filepath.IsAbs(raw) || filepath.VolumeName(raw) != "" || strings.HasPrefix(raw, string(filepath.Separator)) {
		return "", fmt.Errorf("path %q must be relative to the repository root", rel)
	}
	clean := filepath.Clean(raw)
	sep := string(filepath.Separator)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+sep) {
		return "", fmt.Errorf("path %q leaves the repository root", rel)
	}
	full := filepath.Join(root, clean)
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootReal = root
	}
	fullReal, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("path %q: %w", rel, err)
	}
	out, err := filepath.Rel(rootReal, fullReal)
	if err != nil || out == ".." || strings.HasPrefix(out, ".."+sep) {
		return "", fmt.Errorf("path %q resolves outside the repository root", rel)
	}
	return fullReal, nil
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func validOS(o string) bool {
	switch o {
	case "aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios",
		"js", "linux", "netbsd", "openbsd", "plan9", "solaris", "unix",
		"wasip1", "windows":
		return true
	}
	return false
}

func validAllow(a string) bool {
	if a == "" || a == "." || a == ".." {
		return false
	}
	if strings.ContainsAny(a, `/\:`) || strings.ContainsAny(a, "\r\n\x00") {
		return false
	}
	return true
}

func bareKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

// stripComment removes a # comment while leaving # inside double-quoted
// strings alone.
func stripComment(s string) string {
	in, esc := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if in {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				in = false
			}
			continue
		}
		switch c {
		case '"':
			in = true
		case '#':
			return s[:i]
		}
	}
	return s
}

// cutKey splits key = value at the first = outside a quoted string.
func cutKey(s string) (key, val string, ok bool) {
	in, esc := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if in {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				in = false
			}
			continue
		}
		switch c {
		case '"':
			in = true
		case '=':
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

// parseString reads one double-quoted basic string using the TOML escapes
// this format admits: \b \t \n \f \r \" \\ \uXXXX \UXXXXXXXX. Anything else,
// including the Go escapes \a \v \xNN and octal, is refused.
func parseString(v string) (string, error) {
	if !strings.HasPrefix(v, `"`) {
		return "", fmt.Errorf("want a double-quoted string, got %q", v)
	}
	var b strings.Builder
	for i := 1; i < len(v); {
		c := v[i]
		switch {
		case c == '"':
			if i != len(v)-1 {
				return "", fmt.Errorf("unexpected text after string in %q", v)
			}
			return b.String(), nil
		case c == '\\':
			i++
			if i == len(v) {
				return "", fmt.Errorf("unfinished escape in %q", v)
			}
			switch v[i] {
			case 'b':
				b.WriteByte('\b')
			case 't':
				b.WriteByte('\t')
			case 'n':
				b.WriteByte('\n')
			case 'f':
				b.WriteByte('\f')
			case 'r':
				b.WriteByte('\r')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case 'u', 'U':
				n := 4
				if v[i] == 'U' {
					n = 8
				}
				if i+1+n >= len(v) {
					return "", fmt.Errorf("short unicode escape in %q", v)
				}
				hex := v[i+1 : i+1+n]
				r, err := strconv.ParseUint(hex, 16, 32)
				if err != nil {
					return "", fmt.Errorf("bad unicode escape \\%c%s in %q", v[i], hex, v)
				}
				if r > utf8.MaxRune || (r >= 0xD800 && r <= 0xDFFF) {
					return "", fmt.Errorf("unicode escape \\%c%s is not a scalar value", v[i], hex)
				}
				b.WriteRune(rune(r))
				i += n
			default:
				return "", fmt.Errorf("unsupported escape \\%c in %q", v[i], v)
			}
			i++
		case c < 0x20 && c != '\t' || c == 0x7f:
			return "", fmt.Errorf("control character in string %q", v)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", fmt.Errorf("unterminated string %q", v)
}

func parseBool(v string) (bool, error) {
	switch v {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("want true or false, got %q", v)
}

func parseArray(v string) ([]string, error) {
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return nil, fmt.Errorf("want an array of strings, got %q", v)
	}
	inner := strings.TrimSpace(v[1 : len(v)-1])
	if inner == "" {
		return []string{}, nil
	}
	var out []string
	start := 0
	in, esc := false, false
	for i := 0; i <= len(inner); i++ {
		if i < len(inner) {
			c := inner[i]
			if in {
				switch {
				case esc:
					esc = false
				case c == '\\':
					esc = true
				case c == '"':
					in = false
				}
				continue
			}
			switch c {
			case '"':
				in = true
				continue
			case ',':
			default:
				continue
			}
		}
		elem := strings.TrimSpace(inner[start:i])
		if elem == "" {
			if i == len(inner) && (start == i || strings.HasSuffix(inner, ",")) {
				break
			}
			return nil, fmt.Errorf("empty element in array %q", v)
		}
		s, err := parseString(elem)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
		start = i + 1
	}
	if in {
		return nil, fmt.Errorf("unterminated string in array %q", v)
	}
	return out, nil
}
