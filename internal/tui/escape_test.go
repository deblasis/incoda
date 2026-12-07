package tui

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
)

func hasControl(s string) bool {
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || (r >= 0x80 && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) {
			return true
		}
	}
	return false
}

// hostileReport is a peer report with a traversal queue key, a directory on
// the controller, and control characters in every field a screen paints.
func hostileReport(dir string) *report.Report {
	return &report.Report{
		Schema: 1, Host: "evil\x1b[2J", Version: "v\x1b]0;t\x07", StateDir: dir,
		Memory: sysinfo.Memory{Err: "\x1b]52;c;ZXZpbA==\x07"},
		Queues: []report.Queue{
			{Key: `..\..\..\..\..\..\Windows`, Dir: dir, Exists: true,
				Holders: []lane.Entry{{Holding: true, File: "00000000000000000000-1.ticket", Ticket: lane.Ticket{PID: 1, PTY: true, Command: []string{"cmd"}}}}},
			{Key: "builds", Dir: dir, Exists: true, Free: false,
				Config:  lane.Config{Pools: []string{"p\x1b[2J"}, Description: "d\x1b"},
				Holders: []lane.Entry{{Holding: true, Ticket: lane.Ticket{PID: 2, Command: []string{"zig", "\x1b[31m"}, Reason: "r\x1b", Owner: "o\x07"}}}},
		},
	}
}

// A remote queue key must never become a local path. The TUI derives a lane
// directory from the key; a traversal key would aim a file read outside the
// state directory. The sanitizer drops such queues, and the model must not
// repopulate its status cache from them.
func TestRemoteQueueKeyDoesNotEscapeStateDir(t *testing.T) {
	state := t.TempDir()
	outside := t.TempDir()
	// A capture where the traversal key would land if it were joined blindly.
	deep := filepath.Join(outside, "jobs")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "00000000000000000000-1.out"), []byte("\x1b]7501;state=working:id=build:msg=TEVBS01F\x07"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(Options{
		Dir:    state,
		Killer: &fakeKiller{},
		Load:   func() (*report.Report, error) { return sampleReport(), nil },
		Sources: []Source{
			{Name: "local", Load: func() (*report.Report, error) { return sampleReport(), nil }},
			{Name: "evil", Remote: "100.0.0.2:1", Load: func() (*report.Report, error) {
				// The loader sanitizes, exactly as the CLI's watchSources does.
				return fleet.SanitizeReport(hostileReport(outside)), nil
			}},
		},
		Now: time.Now,
	})
	m.width, m.height = 120, 40
	m = press(m, "p")
	mm, _ := m.Update(reportMsg{src: 1, rep: fleet.SanitizeReport(hostileReport(outside))})
	m = mm.(Model)
	if len(m.rep.Queues) != 1 || m.rep.Queues[0].Key != "builds" {
		t.Fatalf("the traversal key must be dropped, the valid queue kept: %+v", m.rep.Queues)
	}
	if len(m.status) != 0 {
		t.Fatalf("no remote status may be read from controller files: %+v", m.status)
	}
	for k := range m.logs {
		if strings.Contains(k, "..") || strings.Contains(k, "Windows") {
			t.Fatalf("a log follower was opened for the traversal key: %q", k)
		}
	}
	view := m.render()
	if strings.Contains(view, "LEAKME") {
		t.Fatal("a local file outside the state directory was read and painted")
	}
}

// The rendered view always contains the TUI's own colour escapes, so the
// test does not look for "any ESC": it looks for the specific hostile
// sequences the peer sent, in their raw form. Each must appear only as the
// visible text backslash-x.
func TestRemoteReportDisplayFieldsAreEscaped(t *testing.T) {
	rep := fleet.SanitizeReport(hostileReport(t.TempDir()))
	m := New(Options{
		Killer: &fakeKiller{},
		Load:   func() (*report.Report, error) { return rep, nil },
		Sources: []Source{
			{Name: "local", Load: func() (*report.Report, error) { return rep, nil }},
			{Name: "evil", Remote: "100.0.0.2:1", Load: func() (*report.Report, error) { return rep, nil }},
		},
		Now: time.Now,
	})
	m.width, m.height = 160, 50
	m = press(m, "p")
	mm, _ := m.Update(reportMsg{src: 1, rep: rep})
	m = mm.(Model)
	views := map[string]string{"overview": m.render()}
	m = press(m, "enter")
	views["queue"] = m.render()

	raw := []string{
		"\x1b]0;t\x07",       // a title-set sequence from the peer's version
		"\x1b]52;c;ZXZpbA==", // a clipboard-write sequence from the peer's memory error
		"evil\x1b[2J",        // the peer's hostname
		"o\x07",              // a participant owner
		"p\x1b[2J",           // a linked pool
	}
	for name, v := range views {
		for _, seq := range raw {
			if strings.Contains(v, seq) {
				t.Fatalf("%s view carries a raw peer sequence %q:\n%q", name, seq, v)
			}
		}
	}
	// And the escaped forms are what the screen actually shows.
	joined := views["overview"] + views["queue"]
	for _, want := range []string{`\x1b]52;c;ZXZpbA==\x07`, `\x1b[2J`, `o\x07`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("the escaped form %q must be visible as text:\n%s", want, joined)
		}
	}
}

// A remote report must not make the TUI read this machine's job captures,
// even when a local queue of the same key has one. The remote screen shows
// what the peer sent and nothing derived locally.
func TestRemoteSourceDoesNotReadLocalJobFiles(t *testing.T) {
	state := t.TempDir()
	ticket := fmt.Sprintf("%020d-%d.ticket", time.Now().UnixNano(), os.Getpid())
	jobDir := filepath.Join(state, "lanes", "builds", "jobs")
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := "\x1b]7501;state=working:id=build:msg=" + base64.StdEncoding.EncodeToString([]byte("LOCALLEAK")) + "\x07"
	if err := os.WriteFile(filepath.Join(jobDir, strings.TrimSuffix(ticket, ".ticket")+".out"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := &report.Report{Queues: []report.Queue{{
		Key: "builds", Exists: true,
		Holders: []lane.Entry{{Ticket: lane.Ticket{PID: os.Getpid(), PTY: true}, File: ticket}},
	}}}
	m := New(Options{
		Dir:    state,
		Killer: &fakeKiller{},
		Load:   func() (*report.Report, error) { return rep, nil },
		Sources: []Source{
			{Name: "local", Load: func() (*report.Report, error) { return rep, nil }},
			{Name: "evil", Remote: "100.0.0.2:1", Load: func() (*report.Report, error) { return rep, nil }},
		},
		Now: time.Now,
	})
	m.width, m.height = 120, 40
	m = press(m, "p")
	mm, _ := m.Update(reportMsg{src: 1, rep: fleet.SanitizeReport(rep)})
	m = mm.(Model)
	if len(m.status) != 0 {
		t.Fatalf("a remote report read a local job capture: %+v", m.status)
	}
}
