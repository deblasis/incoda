package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
)

func gb(n float64) uint64 { return uint64(n * 1024 * 1024 * 1024) }

// nodeReport is a report with the numbers the fleet view shows.
func nodeReport(host string, total, avail, swap float64, cpu float64, pools []string, held map[string]bool) *report.Report {
	r := &report.Report{Schema: 1, Host: host, Version: "v0.15.0",
		Memory: sysinfo.Memory{TotalBytes: gb(total), AvailableBytes: gb(avail), SwapUsedBytes: gb(swap), HaveTotal: true, HaveAvailable: true, HaveSwap: true},
		CPU:    sysinfo.CPU{UsagePct: cpu, HaveUsage: true}}
	for _, p := range pools {
		q := report.Queue{Key: p, IsPool: true, Exists: true}
		if held[p] {
			q.Holders = []lane.Entry{{Ticket: lane.Ticket{PID: 1, Command: []string{"x"}}}}
		}
		r.Queues = append(r.Queues, q)
	}
	return r
}

type fleetFixture struct {
	reps map[int]*report.Report
	// fail makes source i's loader return an error, as an unreachable peer.
	fail map[int]bool
}

func (f *fleetFixture) model(t *testing.T, width int) Model {
	t.Helper()
	mk := func(i int) func() (*report.Report, error) {
		return func() (*report.Report, error) {
			if f.fail[i] {
				return nil, errUnreachable
			}
			return f.reps[i], nil
		}
	}
	m := New(Options{Killer: &fakeKiller{}, Now: time.Now, Sources: []Source{
		{Name: "Ryzen9", Load: mk(0)},
		{Name: "RYZEN7PRO", Remote: "100.112.138.94:47811", Load: mk(1)},
		{Name: "ubuntuxps", Remote: "100.86.19.61:47811", Load: mk(2)},
	}})
	m.width, m.height = width, 30
	// Deliver what the real Update would: the selected report and every
	// fleet report.
	mm, _ := m.Update(reportMsg{src: 0, rep: f.reps[0]})
	m = mm.(Model)
	for i := range m.sources {
		rep, err := mk(i)()
		mm, _ = m.Update(fleetMsg{idx: i, rep: rep, err: err})
		m = mm.(Model)
	}
	return m
}

var errUnreachable = &unreachableErr{}

type unreachableErr struct{}

func (*unreachableErr) Error() string { return "connect: timed out" }

func threeNodes() *fleetFixture {
	return &fleetFixture{reps: map[int]*report.Report{
		0: nodeReport("Ryzen9", 61.6, 12.4, 88.6, 16, []string{"builds", "computer-use", "tests", "vm"}, map[string]bool{"builds": true}),
		1: nodeReport("RYZEN7PRO", 125.9, 61.3, 0, 20, []string{"builds", "tests", "vm"}, nil),
		2: nodeReport("ubuntuxps", 31, 14.6, 8.0, 35, []string{"builds", "tests"}, map[string]bool{"tests": true}),
	}}
}

// key builds the KeyPressMsg the existing tests use for a named key.
func key(k string) tea.KeyPressMsg {
	var msg tea.KeyPressMsg
	switch k {
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		msg = tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		msg = tea.KeyPressMsg{Code: tea.KeyDown}
	case "end":
		msg = tea.KeyPressMsg{Code: tea.KeyEnd}
	default:
		r := []rune(k)
		msg = tea.KeyPressMsg{Code: r[0], Text: k}
	}
	return msg
}

func deliver(m Model, msgs ...tea.KeyPressMsg) Model {
	for _, msg := range msgs {
		mm, _ := m.Update(msg)
		m = mm.(Model)
	}
	return m
}

func TestPickOpensAListAndDoesNotSwitch(t *testing.T) {
	m := threeNodes().model(t, 120)
	m = deliver(m, key("p"))
	if m.screen != screenPeerPick {
		t.Fatalf("p must open the selector, got screen %d", m.screen)
	}
	if m.src != 0 {
		t.Fatalf("opening the selector must not switch, now on %d", m.src)
	}
	out := stripANSI(m.render())
	for _, want := range []string{"Ryzen9", "RYZEN7PRO", "ubuntuxps", "LOCAL", "REMOTE"} {
		if !strings.Contains(out, want) {
			t.Errorf("selector does not list %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "●") != 1 {
		t.Errorf("exactly the current entry is marked, got %d marks:\n%s", strings.Count(out, "●"), out)
	}
}

// enter switches to the entry under the cursor, not to "the next one".
func TestPickSwitchesToTheChosenEntry(t *testing.T) {
	m := threeNodes().model(t, 120)
	m = deliver(m, key("p"))
	m = deliver(m, key("down"), key("down")) // ubuntuxps, two down
	m = deliver(m, key("enter"))
	if m.src != 2 || !m.remote() || m.source().Name != "ubuntuxps" {
		t.Fatalf("enter must switch to the chosen entry, got src %d (%s)", m.src, m.source().Name)
	}
	if m.screen != screenOverview {
		t.Fatalf("after choosing, the overview of that instance is shown, got screen %d", m.screen)
	}
	if m.rep != nil {
		t.Fatal("the previous instance's report must not be shown under the new name")
	}
}

// esc leaves the selector without changing anything, and returns to the
// screen that opened it. The test opens it from inside a queue: from the
// overview, "returned to the overview" and "went to the overview" look the
// same, and an earlier version of this test could not tell a broken esc
// from a working one.
func TestPickEscapeStays(t *testing.T) {
	m := threeNodes().model(t, 120)
	m = deliver(m, key("enter")) // overview -> first queue
	if m.screen != screenQueue {
		t.Fatalf("setup: expected to be inside a queue, got screen %d", m.screen)
	}
	before, beforeKey := m.rep, m.key
	m = deliver(m, key("p"), key("down"), key("esc"))
	if m.screen != screenQueue {
		t.Fatalf("esc must return to the queue that opened the selector, got screen %d", m.screen)
	}
	if m.src != 0 || m.rep != before || m.key != beforeKey {
		t.Fatalf("esc must change nothing: src %d, report changed %v, queue %q (was %q)", m.src, m.rep != before, m.key, beforeKey)
	}
}

// The cursor cannot leave the list.
func TestPickCursorStaysInsideTheList(t *testing.T) {
	m := threeNodes().model(t, 120)
	m = deliver(m, key("p"), key("up"), key("up"))
	if m.pickSel != 0 {
		t.Fatalf("moving up from the first entry must stay on it, got %d", m.pickSel)
	}
	m = deliver(m, key("end"), key("down"))
	if m.pickSel != len(m.sources)-1 {
		t.Fatalf("moving down from the last entry must stay on it, got %d", m.pickSel)
	}
}

// o shows every node with its memory, swap, CPU and pools.
func TestFleetViewShowsEveryNodeWithItsNumbers(t *testing.T) {
	m := threeNodes().model(t, 150)
	m = deliver(m, key("o"))
	if m.screen != screenFleet {
		t.Fatalf("o must open the fleet view, got screen %d", m.screen)
	}
	out := stripANSI(m.render())
	for _, want := range []string{
		"Ryzen9", "RYZEN7PRO", "ubuntuxps",
		"49.2 GB/61.6 GB", // Ryzen9 memory used/total
		"88.6 GB",         // Ryzen9 swap used
		"16%", "20%", "35%",
		"1/4 held", "builds", // Ryzen9 pools
		"0/3 held",          // RYZEN7PRO: none held
		"1/2 held", "tests", // ubuntuxps pools
	} {
		if !strings.Contains(out, want) {
			t.Errorf("fleet view does not show %q:\n%s", want, out)
		}
	}
	// LOCAL and REMOTE are both present, so the rows cannot be confused.
	if !strings.Contains(out, "LOCAL") || !strings.Contains(out, "REMOTE") {
		t.Errorf("the view must say which node is this machine:\n%s", out)
	}
}

// A node that did not answer shows a dash, never another node's numbers.
func TestFleetViewUnreachableNodeShowsADash(t *testing.T) {
	f := threeNodes()
	f.fail = map[int]bool{1: true}
	m := f.model(t, 150)
	m = deliver(m, key("o"))
	out := stripANSI(m.render())
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "RYZEN7PRO") {
			continue
		}
		if !strings.Contains(line, "-") {
			t.Fatalf("an unreachable node shows a dash:\n%s", line)
		}
		if strings.Contains(line, "GB") || strings.Contains(line, "%") {
			t.Fatalf("an unreachable node must not show numbers:\n%s", line)
		}
		return
	}
	t.Fatalf("RYZEN7PRO is missing from the view:\n%s", out)
}

// On a narrow terminal no line runs past the edge.
func TestFleetViewFitsANarrowTerminal(t *testing.T) {
	for _, width := range []int{60, 80, 100} {
		m := threeNodes().model(t, width)
		m = deliver(m, key("o"))
		for i, line := range strings.Split(stripANSI(m.render()), "\n") {
			if len([]rune(line)) > width {
				t.Errorf("width %d: line %d is %d cells: %q", width, i, len([]rune(line)), line)
			}
		}
	}
}

// enter in the fleet view opens the node under the cursor.
func TestFleetViewEnterOpensTheNode(t *testing.T) {
	m := threeNodes().model(t, 150)
	m = deliver(m, key("o"), key("down"), key("enter"))
	if m.src != 1 || m.screen != screenOverview || m.source().Name != "RYZEN7PRO" {
		t.Fatalf("enter must open the node under the cursor, got src %d screen %d", m.src, m.screen)
	}
}

// o again, or esc, leaves the fleet view without changing anything, and
// returns to the screen that opened it. The test opens it from inside a
// queue: from the overview, "went back" and "switched to local" end in the
// same place, and an earlier version of this test could not tell them apart.
func TestFleetViewLeavesWithoutSwitching(t *testing.T) {
	for _, k := range []string{"o", "esc"} {
		m := threeNodes().model(t, 150)
		m = deliver(m, key("enter")) // overview -> first queue
		if m.screen != screenQueue {
			t.Fatalf("setup: expected to be inside a queue, got screen %d", m.screen)
		}
		before, beforeKey := m.rep, m.key
		m = deliver(m, key("o"), key("down"), key(k))
		if m.screen != screenQueue {
			t.Fatalf("%q must return to the queue that opened the fleet view, got screen %d", k, m.screen)
		}
		if m.src != 0 || m.rep != before || m.key != beforeKey {
			t.Fatalf("%q must change nothing: src %d, report changed %v, queue %q (was %q)", k, m.src, m.rep != before, m.key, beforeKey)
		}
	}
}
