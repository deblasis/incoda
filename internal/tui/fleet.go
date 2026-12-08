package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
)

// pickKey_ handles the instance selector. It is a list: the cursor moves,
// enter switches, esc returns to whatever screen opened it.
func (m Model) pickKey_(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit
	}
	n := len(m.sources)
	switch k {
	case "up", "shift+tab":
		m.pickSel--
	case "down", "tab":
		m.pickSel++
	case "home", "g":
		m.pickSel = 0
	case "end", "G":
		m.pickSel = n - 1
	case "enter", "right", "l", " ":
		return m.selectSource(m.pickSel)
	case "esc", "escape", "left", "h", "backspace", "q", "p":
		// Cancel: back to the screen that opened the selector, unchanged.
		m.screen = m.from
		if m.screen == screenPeerPick {
			m.screen = screenOverview
		}
	}
	if m.pickSel < 0 {
		m.pickSel = 0
	}
	if m.pickSel >= n {
		m.pickSel = n - 1
	}
	return m, nil
}

// fleetKey_ handles orchestrator mode. Enter on a node opens that node's
// queues; o or esc leaves.
func (m Model) fleetKey_(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit
	}
	n := len(m.sources)
	switch k {
	case "up", "shift+tab":
		m.pickSel--
	case "down", "tab":
		m.pickSel++
	case "home", "g":
		m.pickSel = 0
	case "end", "G":
		m.pickSel = n - 1
	case "enter", "right", "l", " ":
		return m.selectSource(m.pickSel)
	case "o", "esc", "escape", "left", "h", "backspace", "q":
		m.screen = m.from
		if m.screen == screenFleet || m.screen == screenPeerPick {
			m.screen = screenOverview
		}
	case "r":
		return m, m.loadAllFleet()
	}
	if n > 0 {
		if m.pickSel < 0 {
			m.pickSel = 0
		}
		if m.pickSel >= n {
			m.pickSel = n - 1
		}
	}
	return m, nil
}

// takeFleet stores the newest answer for one source, for the fleet view and
// the selector. It never touches the main report: that belongs to the
// selected source.
//
// Each load carries a sequence number from a per-source counter, so a message
// older than one already stored is dropped: with a refresh every tick and a
// load that can take seconds, two are often in flight, and a late failure
// from the earlier one must not erase a newer success or show stale numbers.
//
// A failure is recorded, not deleted. That is what lets the view tell a peer
// that has not answered yet from one whose latest answer was a failure.
func (m *Model) takeFleet(msg fleetMsg) {
	if m.fleets == nil {
		m.fleets = map[string]*report.Report{}
	}
	if m.fleetSeq == nil {
		m.fleetSeq = map[string]int{}
	}
	if m.fleetFailed == nil {
		m.fleetFailed = map[string]bool{}
	}
	key := m.sourceKey(msg.idx)
	if key == "" || msg.seq < m.fleetSeq[key] {
		return
	}
	m.fleetSeq[key] = msg.seq
	if msg.err != nil {
		delete(m.fleets, key)
		m.fleetFailed[key] = true
		return
	}
	m.fleetFailed[key] = false
	m.fleets[key] = msg.rep
}

// sourceKey names a source in the fleet map. The index alone is not enough
// once a report arrives after the list changed.
func (m Model) sourceKey(i int) string {
	if i >= 0 && i < len(m.sources) {
		return m.sources[i].Name + "\x00" + m.sources[i].Remote
	}
	return ""
}

// fleetOf returns the last report for source i, or nil.
func (m Model) fleetOf(i int) *report.Report {
	if m.fleets == nil || i < 0 || i >= len(m.sources) {
		return nil
	}
	return m.fleets[m.sourceKey(i)]
}

// renderPick is the instance selector. One row per source, the current one
// marked, each saying whether it is this machine or a peer and whether it
// answered. A peer that did not answer stays selectable but says so.
func (m Model) renderPick(w int) string {
	st := m.st
	header := []string{
		trunc(st.title.Render("Switch instance")+st.dim.Render("  ·  enter to open, esc to stay"), w),
		"",
	}
	const kindW = 8
	// STATE is the load: memory and CPU, the two numbers a machine is chosen
	// by. It is the last column, so a narrow terminal shortens the name and
	// then the address rather than clip it; before this the cell was memory
	// alone.
	const stateW = 19 // "100% mem · 100% cpu"
	nameW, addrW := 24, 26
	fixed := func() int { return 2 + nameW + 1 + kindW + 1 + addrW + 1 + stateW }
	for nameW > 12 && fixed() > w {
		nameW--
	}
	for addrW > 14 && fixed() > w {
		addrW--
	}
	// The header carries the same two-cell marker column as every row, or
	// every column below it is shifted by two.
	header = append(header, trunc("  "+
		st.colHead.Render(padRight("NAME", nameW))+" "+
		st.colHead.Render(padRight("KIND", kindW))+" "+
		st.colHead.Render(padRight("ADDRESS", addrW))+" "+
		st.colHead.Render("STATE"), w))
	var rows []string
	for i, s := range m.sources {
		kind := "REMOTE"
		if i == 0 {
			kind = "LOCAL"
		}
		// Three states, and the first two must not be confused. Until a load
		// has been answered the peer is still being asked: on open every report
		// is in flight, and a slow peer can take seconds. Only a load that
		// came back with an error makes it unreachable.
		state := "…"
		if r := m.fleetOf(i); r != nil {
			state = "ok"
			var load []string
			if r.Memory.HaveTotal {
				load = append(load, fmt.Sprintf("%.0f%% mem", pctUsed(r.Memory)))
			}
			if r.CPU.HaveUsage {
				load = append(load, fmt.Sprintf("%.0f%% cpu", r.CPU.UsagePct))
			}
			if len(load) > 0 {
				state = strings.Join(load, " · ")
			}
		} else if m.fleetFailed[m.sourceKey(i)] {
			state = "unreachable"
		}
		mark := "  "
		if i == m.src {
			mark = st.accent.Render("●") + " " // exactly two cells
		}
		addr := trunc(s.Remote, addrW)
		if i == 0 {
			addr = "this machine"
		}
		// Cut, then pad: a cell may never grow past its column. The whole row
		// is cut to the width too, since the vertical join pads every other
		// row to the widest one. The selected row is repainted to the full
		// width, so its highlight reaches the edge like every other row.
		line := trunc(mark+
			padRight(trunc(s.Name, nameW), nameW)+" "+
			padRight(kind, kindW)+" "+
			st.dim.Render(padRight(addr, addrW))+" "+
			trunc(state, stateW), w)
		if i == m.pickSel {
			line = st.selected.Render(padRight(trunc(stripANSI(line), w), w))
		}
		rows = append(rows, line)
	}
	var footer []string
	if n := len(m.sources); n > 0 {
		footer = []string{"", st.dim.Render(fmt.Sprintf("%d/%d", m.pickSel+1, n))}
	}
	return strings.Join(pinnedScroll(header, rows, footer, m.pickSel, m.bodyRows()), "\n")
}

// stripANSI removes SGR sequences so a row can be measured and re-painted
// as a single highlighted line.
func stripANSI(s string) string {
	return ansi.Strip(s)
}

// pctUsed is the share of memory in use, from a report that has a total.
func pctUsed(mem sysinfo.Memory) float64 {
	if !mem.HaveTotal || mem.TotalBytes == 0 {
		return 0
	}
	used := mem.TotalBytes - mem.AvailableBytes
	if mem.AvailableBytes > mem.TotalBytes {
		used = 0
	}
	return float64(used) / float64(mem.TotalBytes) * 100
}

// pinnedScroll lays out a list whose top and bottom lines stay put: the
// header and the footer are drawn in full, and only the rows between them
// scroll. sel, an index into rows, is kept on screen. It never returns more
// than height lines; when everything fits, it returns the whole list.
//
// A terminal too short for header, rows and footer gives up lines from the
// bottom: the footer first, then the rows, and the header last, since the
// header says what the screen is.
func pinnedScroll(header, rows, footer []string, sel, height int) []string {
	if height < 1 {
		return nil
	}
	room := height - len(header) - len(footer)
	if room < 0 {
		// Not enough height for both: drop footer lines from the end until
		// the remainder fits, then the header if it still does not.
		keep := height - len(header)
		if keep < 0 {
			if height < len(header) {
				return header[:height]
			}
			return header
		}
		return append(append([]string{}, header...), footer[:keep]...)
	}
	if len(rows) <= room {
		return append(append(append([]string{}, header...), rows...), footer...)
	}
	if room == 0 {
		return append(append([]string{}, header...), footer...)
	}
	// The last row's window starts here, so a selection at the end shows
	// the bottom of the list rather than a gap below it.
	top := sel - room + 1
	if top > len(rows)-room {
		top = len(rows) - room
	}
	if top < 0 {
		top = 0
	}
	if sel < top {
		top = sel
	}
	return append(append(append([]string{}, header...), rows[top:top+room]...), footer...)
}

// renderFleet is orchestrator mode: one row per connected node with its
// memory, swap, CPU and what its pools are doing. Every number comes from
// that node's own report, so a node that did not answer shows a dash rather
// than a stale figure.
//
// The layout follows the terminal. Columns have fixed widths and the pool
// column takes what is left; when that is too little to be useful the pool
// column is dropped and a note says so. No line may run past the edge.
func (m Model) renderFleet(w int) string {
	st := m.st
	// Column widths. Memory and CPU are what a load view is for, so they are
	// the last to give way: a narrow terminal first loses the pools, then
	// length in the node name, then the swap figure. Before this order the row
	// was a fixed 81 cells and the edge clipped the CPU reading first.
	const kindW, swapW = 8, 11
	const marker, gut = 2, 1
	nameW, memW, cpuW := 22, 17, 16
	showSwap := true
	fixed := func() int {
		n := marker + nameW + gut + kindW + gut + memW + gut + cpuW + gut
		if showSwap {
			n += swapW + gut
		}
		return n
	}
	for nameW > 8 && fixed() > w {
		nameW--
	}
	if fixed() > w {
		showSwap = false
	}
	// Grow the name back into whatever dropping swap freed, then let the
	// remaining columns pay at widths below the row's floor.
	for nameW < 22 && fixed() <= w {
		nameW++
	}
	for nameW > 6 && fixed() > w {
		nameW--
	}
	for cpuW > 12 && fixed() > w {
		cpuW--
	}
	for memW > 13 && fixed() > w {
		memW--
	}
	poolW := w - fixed() - 1 // one cell clear of the edge
	showPools := poolW >= 10
	if showPools {
		poolW = min(poolW, 34)
	}

	header := []string{
		trunc(st.title.Render("Fleet")+st.dim.Render("  ·  every connected node  ·  enter opens a node, r refreshes, o or esc leaves"), w),
		"",
	}
	hdr := "  " + padRight("NODE", nameW) + " " +
		padRight("KIND", kindW) + " " + padRight("MEMORY", memW) + " "
	if showSwap {
		hdr += padRight("SWAP", swapW) + " "
	}
	hdr += padRight("CPU", cpuW)
	if showPools {
		hdr += " " + "POOLS"
	}
	header = append(header, st.colHead.Render(trunc(hdr, w)))

	var rows []string
	for i, s := range m.sources {
		kind := "REMOTE"
		if i == 0 {
			kind = "LOCAL"
		}
		r := m.fleetOf(i)
		mem, swap, cpu := "-", "-", "-"
		if r != nil {
			mem, swap, cpu = memCell(r.Memory), swapCell(r.Memory), cpuCell(r.CPU, cpuW)
		}
		mark := "  "
		if i == m.src {
			mark = st.accent.Render("●") + " " // exactly two cells
		}
		// Cut, then pad, so no cell spills into the next column.
		line := mark +
			padRight(trunc(s.Name, nameW), nameW) + " " +
			padRight(trunc(kind, kindW), kindW) + " " +
			padRight(trunc(mem, memW), memW) + " "
		if showSwap {
			line += padRight(trunc(swap, swapW), swapW) + " "
		}
		line += padRight(trunc(cpu, cpuW), cpuW)
		if showPools {
			pools := "-"
			if r != nil {
				pools = poolsCell(r, poolW)
			}
			line += " " + padRight(trunc(pools, poolW), poolW)
		}
		// The terminal edge is the hard limit, whatever the columns wanted.
		line = trunc(line, w)
		if i == m.pickSel {
			line = st.selected.Render(padRight(trunc(stripANSI(line), w), w))
		}
		rows = append(rows, line)
	}

	// The notes and the total stay put below the rows.
	var footer []string
	if !showPools || !showSwap {
		footer = append(footer, "", st.dim.Render(trunc("some columns are hidden on a terminal this narrow; widen the window to see them", w)))
	}
	// A total line, so the fleet reads as one machine made of parts.
	tot, haveTot := m.fleetTotal()
	if haveTot {
		footer = append(footer, "", st.dim.Render(trunc(fmt.Sprintf("fleet memory in use: %s of %s", sysinfo.Human(tot.used), sysinfo.Human(tot.total)), w)))
	}
	if len(m.sources) == 1 {
		footer = append(footer, "", st.dim.Render(trunc("no other node is reachable; enable fleet on another machine and it appears here", w)))
	}
	return strings.Join(pinnedScroll(header, rows, footer, m.pickSel, m.bodyRows()), "\n")
}

// memCell is "used/total" at a fixed width, from the node's own report.
func memCell(mem sysinfo.Memory) string {
	if !mem.HaveTotal || !mem.HaveAvailable {
		return "unknown"
	}
	return fmt.Sprintf("%s/%s", sysinfo.Human(mem.TotalBytes-mem.AvailableBytes), sysinfo.Human(mem.TotalBytes))
}

// swapCell is swap used. Only the used amount is reported, so no percentage
// is shown: an invented one would be a lie.
func swapCell(mem sysinfo.Memory) string {
	if !mem.HaveSwap {
		return "n/a"
	}
	return sysinfo.Human(mem.SwapUsedBytes)
}

// cpuCell is a small bar and the percentage, or a dash when the node could
// not read it.
func cpuCell(c sysinfo.CPU, w int) string {
	if !c.HaveUsage {
		return "-"
	}
	bar := 8
	if w < 12 {
		bar = 4
	}
	return fmt.Sprintf("%s %.0f%%", barOf(c.UsagePct/100, bar), c.UsagePct)
}

// poolsCell summarises the node's pools: how many exist and how many are
// held, naming the held ones when there is room.
func poolsCell(r *report.Report, w int) string {
	var held []string
	n := 0
	for _, q := range r.Queues {
		if !q.IsPool {
			continue
		}
		n++
		if len(q.Holders) > 0 {
			held = append(held, q.Key)
		}
	}
	if n == 0 {
		return "none"
	}
	s := fmt.Sprintf("%d/%d held", len(held), n)
	if len(held) > 0 && len(s)+2+len(strings.Join(held, ",")) <= w {
		s += "  " + strings.Join(held, ",")
	}
	return s
}

// barOf is a filled fraction of a bar, drawn with block characters.
func barOf(frac float64, w int) string {
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	f := int(frac*float64(w) + 0.5)
	return strings.Repeat("█", f) + strings.Repeat("░", w-f)
}

// fleetTotal adds up memory across every node that reported one.
func (m Model) fleetTotal() (struct{ used, total uint64 }, bool) {
	var t struct{ used, total uint64 }
	any := false
	for i := range m.sources {
		r := m.fleetOf(i)
		if r == nil || !r.Memory.HaveTotal || !r.Memory.HaveAvailable {
			continue
		}
		t.total += r.Memory.TotalBytes
		t.used += r.Memory.TotalBytes - min(r.Memory.AvailableBytes, r.Memory.TotalBytes)
		any = true
	}
	return t, any
}
