package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/report"
)

func TestRemoteSourceIsLabelledAndReadOnly(t *testing.T) {
	local := sampleReport()
	local.Host = "localbox"
	remote := sampleReport()
	remote.Host = "peercpu"
	k := &fakeKiller{}
	m := New(Options{
		Killer: k,
		Load:   func() (*report.Report, error) { return local, nil },
		Sources: []Source{
			{Name: "localbox", Load: func() (*report.Report, error) { return local, nil }},
			{Name: "peer-lab", Remote: "100.0.0.2:47811", Load: func() (*report.Report, error) { return remote, nil }},
		},
		Now: func() time.Time { return time.Date(2026, 9, 5, 10, 0, 0, 0, time.UTC) },
	})
	m.width, m.height = 120, 40
	mm, _ := m.Update(reportMsg{src: 0, rep: local})
	m = mm.(Model)

	header := m.renderHeader(120)
	if !strings.Contains(header, "LOCAL") || strings.Contains(header, "REMOTE") {
		t.Fatalf("local header: %q", header)
	}

	m = toPeer(t, m) // local -> "peer-lab"
	header = m.renderHeader(120)
	if !strings.Contains(header, "REMOTE") || !strings.Contains(header, "peer-lab") {
		t.Fatalf("remote header must name the instance: %q", header)
	}

	// The remote load arrives after the switch and replaces the empty screen.
	mm, _ = m.Update(reportMsg{src: 1, rep: remote})
	m = mm.(Model)
	if !strings.Contains(m.renderBanner(120), "read-only") {
		t.Fatalf("banner: %q", m.renderBanner(120))
	}

	m = press(m, "enter", "k")
	if m.screen == screenKillPrompt {
		t.Fatal("a remote view must not open the kill prompt")
	}
	if !strings.Contains(m.toast.text, "read-only") {
		t.Fatalf("the refusal must say why: %q", m.toast.text)
	}
	if len(k.requests) != 0 || len(k.forced) != 0 {
		t.Fatalf("the killer must not be called: %+v %+v", k.requests, k.forced)
	}
}

func TestStaleReportAfterSwitchIsIgnored(t *testing.T) {
	local := sampleReport()
	remote := sampleReport()
	m := New(Options{
		Killer: &fakeKiller{},
		Load:   func() (*report.Report, error) { return local, nil },
		Sources: []Source{
			{Name: "local", Load: func() (*report.Report, error) { return local, nil }},
			{Name: "peer", Remote: "100.0.0.2:1", Load: func() (*report.Report, error) { return remote, nil }},
		},
		Now: time.Now,
	})
	m.width, m.height = 120, 40
	mm, _ := m.Update(reportMsg{src: 0, rep: local})
	m = mm.(Model)
	// peer, then back to local: both switches clear the report.
	m = toPeer(t, m)
	mm, _ = m.Update(reportMsg{src: 1, rep: remote})
	m = mm.(Model)
	m = toSource(t, m, 0)
	mm, _ = m.Update(reportMsg{src: 1, rep: remote})
	m = mm.(Model)
	if m.rep != nil {
		t.Fatal("a load that finished after a switch must not be drawn under the new source")
	}
	if strings.Contains(m.renderHeader(120), "REMOTE") {
		t.Fatalf("back on local, header says remote: %q", m.renderHeader(120))
	}
}

// toSource does what a viewer does to reach source i: open the list with p,
// move the cursor to it, press enter. It fails the test when the switch did
// not happen: a test that hand-delivers a remote report would otherwise
// assert against the local screen it still has, and pass.
func toSource(t *testing.T, m Model, i int) Model {
	t.Helper()
	m = press(m, "p")
	for m.pickSel < i {
		m = press(m, "down")
	}
	for m.pickSel > i {
		m = press(m, "up")
	}
	m = press(m, "enter")
	if m.src != i {
		t.Fatalf("the selector did not switch to source %d (on %d, screen %d)", i, m.src, m.screen)
	}
	return m
}

// toPeer switches to the first peer.
func toPeer(t *testing.T, m Model) Model { return toSource(t, m, 1) }
