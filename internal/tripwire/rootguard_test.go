package tripwire

import (
	"strings"
	"testing"
)

func TestParseRootGuardDefaults(t *testing.T) {
	m, err := parseText(t, t.TempDir(), "# no tables\n")
	if err != nil {
		t.Fatal(err)
	}
	if m.RootGuard.Enabled {
		t.Fatal("guard enabled without a [root_guard] table")
	}
	if len(m.RootGuard.Allow) != 0 {
		t.Fatalf("allow = %v, want empty", m.RootGuard.Allow)
	}
}

func TestParseRootGuardTable(t *testing.T) {
	m, err := parseText(t, t.TempDir(), `
[root_guard]
enabled = true
allow = ["tmp", "Users"]

[[shim]]
name = "tee"
body = "#!/bin/sh\nexit 0\n"
`)
	if err != nil {
		t.Fatal(err)
	}
	g := m.RootGuard
	if !g.Enabled {
		t.Fatalf("guard = %+v", g)
	}
	if got := strings.Join(g.Allow, ","); got != "tmp,Users" {
		t.Fatalf("allow = %q", got)
	}
	if len(m.Shims) != 1 || m.Shims[0].Name != "tee" {
		t.Fatalf("shims = %+v", m.Shims)
	}
}

func TestParseRootGuardRefusals(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{"unknown key", "[root_guard]\nenabled = true\nbogus = true\n", "unknown key"},
		{"mode removed", "[root_guard]\nmode = \"report\"\n", "unknown key"},
		{"bad bool", "[root_guard]\nenabled = \"yes\"\n", "true or false"},
		{"duplicate table", "[root_guard]\nenabled = true\n[root_guard]\nenabled = false\n", "duplicate"},
		{"duplicate key", "[root_guard]\nenabled = true\nenabled = false\n", "duplicate key"},
		{"allow is a component", "[root_guard]\nallow = [\"a/b\"]\n", "one path component"},
		{"key outside a table", "enabled = true\n", "outside"},
		{"unknown table", "[guard]\nenabled = true\n", "unknown table"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseText(t, t.TempDir(), tt.text)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q does not mention %q", err, tt.want)
			}
		})
	}
}

func TestParseRootGuardAfterShims(t *testing.T) {
	m, err := parseText(t, t.TempDir(), `
[[shim]]
name = "tee"
body = "#!/bin/sh\nexit 0\n"

[root_guard]
enabled = true
`)
	if err != nil {
		t.Fatal(err)
	}
	if !m.RootGuard.Enabled {
		t.Fatalf("guard = %+v", m.RootGuard)
	}
	if len(m.Shims) != 1 {
		t.Fatalf("shims = %+v", m.Shims)
	}
}
