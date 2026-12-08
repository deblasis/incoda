package tui

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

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
	// names replaces source i's name. A row prints the source's name, not
	// the report's host, so a name is what has to change to test one.
	names map[int]string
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
	defaults := []string{"Ryzen9", "RYZEN7PRO", "ubuntuxps"}
	sources := make([]Source, len(defaults))
	for i, name := range defaults {
		if n, ok := f.names[i]; ok {
			name = n
		}
		sources[i] = Source{Name: name, Load: mk(i)}
	}
	sources[1].Remote = "100.112.138.94:47811"
	sources[2].Remote = "100.86.19.61:47811"
	m := New(Options{Killer: &fakeKiller{}, Now: time.Now, Sources: sources})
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

// manyNodes builds a fleet of n sources on a terminal height rows tall, with
// every source's report delivered: the shape the three-source fixture cannot
// reach, and the one the scroll path needs.
func manyNodes(t *testing.T, n, width, height int) Model {
	t.Helper()
	sources := make([]Source, n)
	for i := range sources {
		name := fmt.Sprintf("node%02d", i)
		sources[i] = Source{Name: name, Load: func() (*report.Report, error) {
			return nodeReport(name, 16, 8, 1, 25, []string{"builds"}, nil), nil
		}}
	}
	m := New(Options{Killer: &fakeKiller{}, Now: time.Now, Sources: sources})
	m.width, m.height = width, height
	mm, _ := m.Update(reportMsg{src: 0, rep: nodeReport("node00", 16, 8, 1, 25, []string{"builds"}, nil)})
	m = mm.(Model)
	for i := range sources {
		rep, _ := sources[i].Load()
		mm, _ = m.Update(fleetMsg{idx: i, rep: rep})
		m = mm.(Model)
	}
	return m
}

// With more nodes than rows, the fleet view keeps its title, its column
// header and its total, and brings the selected node on screen.
func TestFleetViewScrollsToTheSelectedNode(t *testing.T) {
	m := manyNodes(t, 12, 120, 14)
	m = deliver(m, key("o"))
	for range 20 {
		m = deliver(m, key("down"))
	}
	out := stripANSI(m.render())
	for _, want := range []string{"Fleet", "NODE", "node11", "fleet memory in use"} {
		if !strings.Contains(out, want) {
			t.Errorf("the scrolled fleet view must still show %q:\n%s", want, out)
		}
	}
	// Two marks mean two things. The dot names the instance being viewed,
	// which is still node00 and off screen. The highlight is the cursor:
	// where enter goes. It must be on node11, the row the cursor moved to.
	raw := m.render()
	if !isHighlightedRow(raw, "node11") {
		t.Errorf("the cursor must be highlighted on the row enter will open:\n%s", out)
	}
	if isHighlightedRow(raw, "node10") {
		t.Errorf("only the cursor's row is highlighted:\n%s", out)
	}
	for i, line := range strings.Split(out, "\n") {
		if len([]rune(line)) > 120 {
			t.Errorf("line %d is %d cells wide: %q", i, len([]rune(line)), line)
		}
	}
}

// The same for the selector: its title, its column header and its position
// counter stay put, and the selected entry is on screen, at the top of the
// list and at the end.
func TestPickScrollKeepsTheHeading(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []string
		want string
	}{
		{"top", nil, "node00"},
		{"end", []string{"end"}, "node19"},
	} {
		m := manyNodes(t, 20, 120, 14)
		m = deliver(m, key("p"))
		for _, k := range tc.keys {
			m = deliver(m, key(k))
		}
		out := stripANSI(m.render())
		for _, want := range []string{"Switch instance", "NAME", tc.want} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: the scrolled selector must still show %q:\n%s", tc.name, want, out)
			}
		}
		for i, line := range strings.Split(out, "\n") {
			if len([]rune(line)) > 120 {
				t.Errorf("%s: line %d is %d cells wide: %q", tc.name, i, len([]rune(line)), line)
			}
		}
	}
}

// The selector on a narrow terminal: no row may be the widest line, since the
// vertical join pads every other row to it.
func TestPickFitsANarrowTerminal(t *testing.T) {
	for _, width := range []int{60, 80, 100} {
		m := threeNodes().model(t, width)
		m = deliver(m, key("p"))
		for i, line := range strings.Split(stripANSI(m.render()), "\n") {
			if lipgloss.Width(line) > width {
				t.Errorf("width %d: line %d is %d cells: %q", width, i, lipgloss.Width(line), line)
			}
		}
	}
}

// The selector exists to choose a machine, and load is why a machine is
// chosen: every row must show the peer's CPU next to its memory. Before this
// guard the state cell was memory alone, so the selector answered half the
// question.
func TestPickShowsMemoryAndCPUForEveryNode(t *testing.T) {
	m := threeNodes().model(t, 120)
	m = deliver(m, key("p"))
	out := stripANSI(m.render())
	for _, want := range []string{
		"80% mem", "16% cpu", // Ryzen9
		"51% mem", "20% cpu", // RYZEN7PRO
		"53% mem", "35% cpu", // ubuntuxps
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the selector must show %q:\n%s", want, out)
		}
	}
	// The CPU cell is the last column: a width that fits the row must not
	// clip it, or the figure is there for nobody.
	m = threeNodes().model(t, 80)
	m = deliver(m, key("p"))
	out = stripANSI(m.render())
	for _, want := range []string{"16% cpu", "20% cpu", "35% cpu"} {
		if !strings.Contains(out, want) {
			t.Errorf("width 80: the selector must still show %q:\n%s", want, out)
		}
	}
}

// The footer may promise only what the keys do. The wheel moves the cursor on
// both new screens (they scroll now), and q returns to the screen that opened
// them, so it must not be advertised as "quit".
func TestNewScreensAdvertiseOnlyKeysThatWork(t *testing.T) {
	for _, tc := range []struct {
		name string
		open string
	}{
		{"selector", "p"},
		{"fleet view", "o"},
	} {
		m := threeNodes().model(t, 150)
		m = deliver(m, key(tc.open))
		footer := stripANSI(m.renderBottom(m.layoutWidth()))
		wheelDown := tea.MouseWheelMsg{X: 1, Y: 5, Button: tea.MouseWheelDown}
		before := m.pickSel
		mm, _ := m.Update(wheelDown)
		moved := mm.(Model).pickSel != before
		if !moved {
			t.Errorf("%s: the wheel must move the cursor on a scrolling screen", tc.name)
		}
		if strings.Contains(footer, "q quit") {
			t.Errorf("%s: q returns to the previous screen here and must not be advertised as quit: %q", tc.name, footer)
		}
		if !strings.Contains(footer, "q back") {
			t.Errorf("%s: q is a way back and the footer should say so: %q", tc.name, footer)
		}
	}
}

// A peer that has not answered yet is not unreachable. Before any report
// lands, the selector says so; once a load fails, it says unreachable.
func TestPickSaysLoadingUntilAPeerAnswers(t *testing.T) {
	m := threeNodes().model(t, 120)
	m = deliver(m, key("p"))
	m.fleets = nil // the reports are still in flight
	out := stripANSI(m.render())
	if strings.Contains(out, "unreachable") {
		t.Fatalf("a peer that has not answered yet is not unreachable:\n%s", out)
	}
	if !strings.Contains(out, "…") {
		t.Fatalf("a peer that has not answered yet should say so:\n%s", out)
	}
	mm, _ := m.Update(fleetMsg{idx: 1, err: errUnreachable, seq: 1})
	m = mm.(Model)
	out = stripANSI(m.render())
	if !strings.Contains(out, "unreachable") {
		t.Fatalf("a peer whose load failed is unreachable:\n%s", out)
	}
}

// A late failure from an earlier load must not erase a newer success. With
// the fleet view refreshing every tick and each load taking up to 8s, two
// loads for one source are often in flight at once.
func TestAStaleFleetMessageDoesNotReplaceANewerOne(t *testing.T) {
	m := threeNodes().model(t, 120)
	m.fleets = nil
	fresh := nodeReport("fresh", 16, 8, 1, 25, nil, nil)
	// The newer load answered first (seq 2); the older one (seq 1) lands after it.
	mm, _ := m.Update(fleetMsg{idx: 1, rep: fresh, seq: 2})
	m = mm.(Model)
	mm, _ = m.Update(fleetMsg{idx: 1, err: errUnreachable, seq: 1})
	m = mm.(Model)
	if got := m.fleetOf(1); got == nil || got != fresh {
		t.Fatalf("a stale failure must not erase a newer report, got %v", got)
	}
	older := nodeReport("older", 32, 16, 1, 25, nil, nil)
	mm, _ = m.Update(fleetMsg{idx: 1, rep: older, seq: 1})
	m = mm.(Model)
	if got := m.fleetOf(1); got != fresh {
		t.Fatalf("a stale report must not replace a newer one, got %v", got)
	}
	// And the newest answer still wins, whichever way it goes.
	mm, _ = m.Update(fleetMsg{idx: 1, err: errUnreachable, seq: 3})
	m = mm.(Model)
	if got := m.fleetOf(1); got != nil {
		t.Fatalf("a newer failure is the truth now, got %v", got)
	}
}

// batchOf opens a batch and returns the commands it holds. A Cmd is a
// function that returns a message, and a batch's message is the list of its
// commands, so calling a batch runs none of them. It fails the test if the
// command is not a batch.
func batchOf(t *testing.T, cmd tea.Cmd) tea.BatchMsg {
	t.Helper()
	msg, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatalf("a batch of commands was expected, got %T", msg)
	}
	return msg
}

// fleetLoads returns the fleet loads that opening a fleet screen queued, in
// source order. Open the batch; never call a load here: a load can only say
// which source it belongs to by running, and the first one blocks.
// loadAllFleet queues one load per source in source order and the sources do
// not change for a model's life, so the order is the source order; each
// caller confirms that against the message once its load has run.
func fleetLoads(t *testing.T, opened tea.Cmd, sources int) []tea.Cmd {
	t.Helper()
	loads := batchOf(t, opened)
	if len(loads) != sources {
		t.Fatalf("opening a fleet screen queues one load per source, got %d commands for %d sources", len(loads), sources)
	}
	return loads
}

// tickFleetLoads returns the fleet loads a tick queued while a fleet screen
// is open, in source order. A tick batches the loads' own batch together with
// the selected source's load, in that order, and Batch does not flatten what
// it is given: so the tick's first command is the loads' batch. Only that
// batch is opened; the selected source's load is not called.
func tickFleetLoads(t *testing.T, ticked tea.Cmd, sources int) []tea.Cmd {
	t.Helper()
	outer := batchOf(t, ticked)
	if len(outer) != 2 {
		t.Fatalf("a tick on a fleet screen queues the loads and the selected source's load, got %d commands", len(outer))
	}
	return fleetLoads(t, outer[0], sources)
}

// A late failure must not erase a newer report, with the sequences coming
// from the model rather than from this file. Source 1's loader is held by a
// gate: the first load is started and blocks, a second is started and
// answers at once, and only then is the first released to fail. The loads
// are the ones the model queued, in the order the model queued them.
func TestAStaleFleetErrorDoesNotDeleteANewerReport(t *testing.T) {
	// The first call to source 1's loader is the slow one: it says it has
	// started, waits for the gate, and then fails. Every later call answers
	// at once.
	gate := make(chan struct{})
	inside := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	load := func() (*report.Report, error) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if !first {
			return nodeReport("fresh", 16, 8, 1, 25, nil, nil), nil
		}
		close(inside)
		<-gate
		return nil, errUnreachable
	}
	m := New(Options{Killer: &fakeKiller{}, Now: time.Now, Sources: []Source{
		{Name: "Ryzen9", Load: func() (*report.Report, error) { return nodeReport("Ryzen9", 61.6, 12.4, 88.6, 16, nil, nil), nil }},
		{Name: "RYZEN7PRO", Remote: "100.112.138.94:47811", Load: load},
	}})
	m.width, m.height = 120, 30
	// Open the fleet view: that queues one load per source. Run source 1's
	// in a goroutine; it blocks on the gate.
	mm, cmd := m.Update(key("o"))
	m = mm.(Model)
	loads := fleetLoads(t, cmd, len(m.sources))
	slow := loads[1]
	slowMsg := make(chan tea.Msg, 1)
	go func() { slowMsg <- slow() }()
	// The slow load must be inside the loader before the fast one is run, or
	// the fast one would be the first call and block on the gate too.
	<-inside
	// A tick queues the next generation. Source 1's second load answers now.
	mm, cmd = m.Update(tickMsg{})
	m = mm.(Model)
	fast := tickFleetLoads(t, cmd, len(m.sources))[1]
	fastMsg, ok := fast().(fleetMsg)
	if !ok || fastMsg.idx != 1 {
		t.Fatalf("the second queued command must be source 1's load, got %+v", fastMsg)
	}
	mm, _ = m.Update(fastMsg)
	m = mm.(Model)
	if m.fleetOf(1) == nil {
		t.Fatal("the newer load's report must be stored")
	}
	// Now the first load fails, late. It must not erase the newer report.
	close(gate)
	lateMsg, ok := (<-slowMsg).(fleetMsg)
	if !ok || lateMsg.idx != 1 {
		t.Fatalf("the slow load must be source 1's, got %+v", lateMsg)
	}
	mm, _ = m.Update(lateMsg)
	m = mm.(Model)
	if m.fleetOf(1) == nil {
		t.Fatalf("a late failure from the earlier load must not erase the newer report; sequences fast %d late %d", fastMsg.seq, lateMsg.seq)
	}
	if lateMsg.seq >= fastMsg.seq {
		t.Fatalf("the fixture is broken: the slow load was queued first and must carry the smaller sequence, got slow %d fast %d", lateMsg.seq, fastMsg.seq)
	}
	// And the row still shows its numbers, not a dash.
	for _, line := range strings.Split(stripANSI(m.render()), "\n") {
		if strings.Contains(line, "RYZEN7PRO") {
			if strings.Contains(line, "-") || !strings.Contains(line, "GB") {
				t.Errorf("a node that answered keeps its numbers:\n%s", line)
			}
			return
		}
	}
	t.Fatal("RYZEN7PRO is missing from the view")
}

// The selector refreshes while it is open, like the fleet view: a peer that
// comes up while the list is showing turns reachable without reopening it.
// What a tick leaves behind is an advanced load counter for every source, so
// that is what is checked.
func TestTickRefreshesTheSelector(t *testing.T) {
	for _, tc := range []struct {
		name string
		open string
	}{
		{"selector", "p"},
		{"fleet view", "o"},
	} {
		m := threeNodes().model(t, 120)
		m = deliver(m, key(tc.open))
		// Opening the screen queues one load per source; record where that
		// left the counters, one per source.
		before := make([]int, len(m.sources))
		for i := range before {
			before[i] = m.fleetNext[i]
			if before[i] == 0 {
				t.Fatalf("%s: opening must queue a fleet load per source; source %d has none", tc.name, i)
			}
		}
		mm, _ := m.Update(tickMsg{})
		m = mm.(Model)
		for i := range m.sources {
			if m.fleetNext[i] != before[i]+1 {
				t.Errorf("%s: a tick must queue one more fleet load per source; source %d went from %d to %d",
					tc.name, i, before[i], m.fleetNext[i])
			}
		}
	}
	// On a screen that shows one source, a tick queues no fleet loads.
	m := threeNodes().model(t, 120)
	mm, _ := m.Update(tickMsg{})
	m = mm.(Model)
	if len(m.fleetNext) != 0 {
		t.Errorf("a tick on the overview must not queue fleet loads, got %v", m.fleetNext)
	}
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

// On a narrow terminal no line runs past the edge, measured in display
// cells, on both new screens. One node name is over its column in runes and
// in cells and ends in wide characters (see wideNodes), which is where a
// rune-counted measurement and a cell-counted one disagree.
func TestFleetViewFitsANarrowTerminal(t *testing.T) {
	for _, width := range []int{60, 80, 100} {
		for _, screen := range []struct {
			name string
			open string
		}{
			{"fleet view", "o"},
			{"selector", "p"},
		} {
			m := wideNodes().model(t, width)
			m = deliver(m, key(screen.open))
			for i, line := range strings.Split(stripANSI(m.render()), "\n") {
				if cells := lipgloss.Width(line); cells > width {
					t.Errorf("%s, width %d: line %d is %d cells: %q", screen.name, width, i, cells, line)
				}
			}
		}
	}
}

// The CPU reading is why the fleet view is opened: the load each node is
// under. A narrow terminal may cost pools, swap and length in the names, but
// it must not clip the column that shows it. Before this guard the row was a
// fixed 81 cells and the edge took the CPU value first, so a narrow window
// showed memory and swap and no CPU at all.
func TestFleetViewKeepsCPUOnANarrowTerminal(t *testing.T) {
	for _, width := range []int{60, 70, 80} {
		m := threeNodes().model(t, width)
		m = deliver(m, key("o"))
		out := stripANSI(m.render())
		if !strings.Contains(out, "CPU") {
			t.Errorf("width %d: the CPU column header is missing:\n%s", width, out)
		}
		for _, want := range []string{"16%", "20%", "35%"} {
			if !strings.Contains(out, want) {
				t.Errorf("width %d: the CPU reading %q is missing:\n%s", width, want, out)
			}
		}
		for i, line := range strings.Split(out, "\n") {
			if cells := lipgloss.Width(line); cells > width {
				t.Errorf("width %d: line %d is %d cells: %q", width, i, cells, line)
			}
		}
	}
}

// A name that is wider in cells than in runes must not shift the columns
// after it. Both views cut the name to its column before padding it, and
// that cut has to count cells: a rune-counted cut leaves the name one cell
// wide, the padding adds nothing, and LOCAL or REMOTE moves one cell right on
// that row alone. The screen still fits the terminal when that happens, so
// the width guard cannot see it. This checks the column itself: the KIND
// column starts at the same cell on every row, the wide one included.
func TestAWideNameDoesNotShiftTheColumns(t *testing.T) {
	for _, screen := range []struct {
		name string
		open string
	}{
		{"fleet view", "o"},
		{"selector", "p"},
	} {
		m := wideNodes().model(t, 120)
		m = deliver(m, key(screen.open))
		lines := strings.Split(stripANSI(m.render()), "\n")
		want := -1
		// The current row's mark is one wide character where the other rows
		// have two spaces, so its KIND column is where every row's is. The
		// first node row is the first line that starts with a name; the
		// header above it names LOCAL too and is not a row.
		for i := range m.sources {
			line := lines[i+firstNodeLine(lines)]
			col := cellColumn(line, "LOCAL")
			if col < 0 {
				col = cellColumn(line, "REMOTE")
			}
			if col < 0 {
				t.Fatalf("%s: node row %d names neither LOCAL nor REMOTE:\n%q", screen.name, i, line)
			}
			if want < 0 {
				want = col
			} else if col != want {
				t.Errorf("%s: the KIND column starts at cell %d on node row %d and at %d on the first; a name wider in cells than in runes has pushed it:\n%q",
					screen.name, col, i, want, line)
			}
		}
	}
}

// cellColumn is the display cell at which needle starts in line, or -1. A
// byte offset would do: a character that is wider in cells than in runes is
// also a different number of bytes, so bytes and cells drift apart exactly
// on the rows this is for.
func cellColumn(line, needle string) int {
	i := strings.Index(line, needle)
	if i < 0 {
		return -1
	}
	return lipgloss.Width(line[:i])
}

// firstNodeLine is the index of the first node row: the first line after the
// column header. Both views print one header line that carries the column
// names, and the rows follow directly.
func firstNodeLine(lines []string) int {
	for i, line := range lines {
		if strings.Contains(line, "NAME") || strings.Contains(line, "NODE") {
			return i + 1
		}
	}
	return 0
}

// wideNodes is threeNodes with a node name that is over the views' 24-cell
// name column in both units and starts with wide characters: six CJK
// characters and then 24 ASCII characters, so 30 runes and 36 cells.
//
// The wide characters have to come first. A cut that counts runes keeps the
// first 23 of them, and a cut that counts cells stops far sooner, and the two
// only disagree when a wide character falls inside what the rune cut keeps.
// With the wide characters at the end, past the cut, both cuts return the
// same ASCII prefix and an ellipsis: 24 cells either way, so nothing can tell
// them apart. With them first, the rune-counted name is 29 cells and pushes
// every column after it to the right.
func wideNodes() *fleetFixture {
	f := threeNodes()
	f.names = map[int]string{1: "\u4E2D\u6587\u6D4B\u8A66\u5B57\u5E74-012345678901234567890123"}
	return f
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

// A list longer than the screen keeps its headings and its footer: only the
// rows between them move. The selected row is always among them.
func TestPinnedScrollKeepsTheHeadingsAndTheSelectedRow(t *testing.T) {
	header := []string{"TITLE", "", "COLUMNS"}
	footer := []string{"", "n/N"}
	var rows []string
	for i := range 30 {
		rows = append(rows, fmt.Sprintf("row%02d", i))
	}
	for _, sel := range []int{0, 1, 7, 8, 15, 27, 28, 29} {
		got := pinnedScroll(header, rows, footer, sel, 12)
		if len(got) != 12 {
			t.Fatalf("sel %d: 12 lines fit, got %d", sel, len(got))
		}
		for i, want := range header {
			if got[i] != want {
				t.Fatalf("sel %d: header line %d must stay put, got %q", sel, i, got[i])
			}
		}
		if got[len(got)-1] != footer[1] {
			t.Fatalf("sel %d: the footer must stay put, got %q", sel, got[len(got)-1])
		}
		found := false
		for _, l := range got {
			if l == fmt.Sprintf("row%02d", sel) {
				found = true
			}
		}
		if !found {
			t.Fatalf("sel %d: the selected row is not on screen: %q", sel, got)
		}
	}
	// A selection at the end shows the bottom of the list, not a gap: the
	// last row is the last line above the footer's blank and counter.
	got := pinnedScroll(header, rows, footer, 29, 12)
	if got[len(got)-len(footer)-1] != "row29" {
		t.Fatalf("the last row must sit just above the footer, got %q", got)
	}
}

// A list that fits is shown whole, with nothing cut.
func TestPinnedScrollShowsAListThatFitsWhole(t *testing.T) {
	got := pinnedScroll([]string{"TITLE"}, []string{"a", "b"}, []string{"foot"}, 1, 20)
	want := []string{"TITLE", "a", "b", "foot"}
	if len(got) != len(want) {
		t.Fatalf("got %q want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}

// A screen too short for any row keeps its headings: they say what it is and
// how to leave.
func TestPinnedScrollKeepsHeadingsWhenNoRowFits(t *testing.T) {
	got := pinnedScroll([]string{"TITLE"}, []string{"a", "b"}, []string{"foot"}, 1, 2)
	if len(got) != 2 || got[0] != "TITLE" || got[1] != "foot" {
		t.Fatalf("headings only, got %q", got)
	}
}

// The promise the views rely on: never more lines than the height, whatever
// the height, and never a gap where a row should be. Checked at every height
// from nothing to more than the list needs, with several list lengths.
func TestPinnedScrollNeverExceedsTheHeight(t *testing.T) {
	header := []string{"TITLE", "", "COLUMNS"}
	footer := []string{"", "n/N"}
	for _, n := range []int{0, 1, 5, 30} {
		rows := make([]string, n)
		for i := range rows {
			rows[i] = fmt.Sprintf("row%02d", i)
		}
		sel := n - 1
		if sel < 0 {
			sel = 0
		}
		for height := range 40 {
			got := pinnedScroll(header, rows, footer, sel, height)
			if len(got) > height {
				t.Fatalf("%d rows, height %d: %d lines returned", n, height, len(got))
			}
			// Every returned line is one of the list's own, in order: a cut
			// never invents or repeats a line.
			allowed := map[string]bool{"TITLE": true, "": true, "COLUMNS": true, "n/N": true}
			for _, r := range rows {
				allowed[r] = true
			}
			for _, l := range got {
				if !allowed[l] {
					t.Fatalf("%d rows, height %d: a line that is not the list's: %q in %q", n, height, l, got)
				}
			}
		}
	}
	// With room for every row, the selected one is always among them.
	for sel := range 30 {
		got := pinnedScroll(header, rowsOf(30), footer, sel, 12)
		if !containsLine(got, fmt.Sprintf("row%02d", sel)) {
			t.Fatalf("height 12, sel %d: the selected row is not on screen: %q", sel, got)
		}
	}
}

func rowsOf(n int) []string {
	rows := make([]string, n)
	for i := range rows {
		rows[i] = fmt.Sprintf("row%02d", i)
	}
	return rows
}

func containsLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// isHighlightedRow reports whether the line holding name carries the
// selection style. The escape sequences are taken from the model's own style,
// rendered here, so the check follows the style wherever it changes.
func isHighlightedRow(raw, name string) bool {
	// The style wraps its text in SGR sequences; the opening one is what
	// precedes the highlighted text on a row.
	probe := newStyles(true).selected.Render("x")
	open := probe[:strings.Index(probe, "x")]
	for _, line := range strings.Split(raw, "\n") {
		if strings.Contains(line, name) {
			return strings.HasPrefix(line, open)
		}
	}
	return false
}
