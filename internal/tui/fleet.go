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

// takeFleet stores one source's report for the fleet view and the selector.
// It never touches the main report: that belongs to the selected source.
func (m *Model) takeFleet(msg fleetMsg) {
	if m.fleets == nil {
		m.fleets = map[string]*report.Report{}
	}
	if msg.err != nil {
		delete(m.fleets, m.sourceKey(msg.idx))
		return
	}
	m.fleets[m.sourceKey(msg.idx)] = msg.rep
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
	rows := []string{
		st.title.Render("Switch instance") + st.dim.Render("  ·  enter to open, esc to stay"),
		"",
	}
	const nameW, kindW, addrW = 24, 8, 26
	// The header carries the same two-cell marker column as every row, or
	// every column below it is shifted by two.
	rows = append(rows, "  "+
		st.colHead.Render(padRight("NAME", nameW))+" "+
		st.colHead.Render(padRight("KIND", kindW))+" "+
		st.colHead.Render(padRight("ADDRESS", addrW))+" "+
		st.colHead.Render("STATE"))
	for i, s := range m.sources {
		kind := "REMOTE"
		if i == 0 {
			kind = "LOCAL"
		}
		state := "unreachable"
		if r := m.fleetOf(i); r != nil {
			state = "ok"
			if r.Memory.HaveTotal {
				state = fmt.Sprintf("%.0f%% mem", pctUsed(r.Memory))
			}
		}
		mark := "  "
		if i == m.src {
			mark = st.accent.Render("●") + " " // exactly two cells
		}
		addr := trunc(s.Remote, addrW)
		if i == 0 {
			addr = "this machine"
		}
		// Cut, then pad: a cell may never grow past its column. The selected
		// row is repainted to the full width, so its highlight reaches the
		// edge like every other row.
		line := mark +
			padRight(trunc(s.Name, nameW), nameW) + " " +
			padRight(kind, kindW) + " " +
			st.dim.Render(padRight(addr, addrW)) + " " +
			trunc(state, 14)
		if i == m.pickSel {
			line = st.selected.Render(padRight(trunc(stripANSI(line), w), w))
		}
		rows = append(rows, line)
	}
	if n := len(m.sources); n > 0 {
		rows = append(rows, "", st.dim.Render(fmt.Sprintf("%d/%d", m.pickSel+1, n)))
	}
	return strings.Join(scrollWindow(rows, m.pickSel, m.bodyRows()), "\n")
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

// scrollWindow keeps the selected row on screen and returns at most rows
// lines. sel is an index into the entry rows, which start after a fixed
// header of head lines.
func scrollWindow(all []string, sel, rows int) []string {
	const head = 2 // title + blank
	if rows < 1 || len(all) <= rows {
		return all
	}
	top := head
	for top+rows-head-1 < sel+head {
		top++
	}
	if top > head {
		top--
	}
	end := top + rows - head + head
	if end > len(all) {
		end = len(all)
		top = end - rows
	}
	if top < 0 {
		top = 0
	}
	return all[top:end]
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
	// Column widths. Memory and swap are "used/total"; CPU is a bar plus a
	// percentage. Pools summarise how many are held.
	const nameW, kindW, memW, swapW, cpuW = 22, 8, 17, 11, 16
	const marker, gut = 2, 1
	fixed := marker + nameW + gut + kindW + gut + memW + gut + swapW + gut + cpuW + gut
	poolW := w - fixed - 1 // one cell clear of the edge
	showPools := poolW >= 10
	if showPools {
		poolW = min(poolW, 34)
	}

	head := st.title.Render("Fleet") + st.dim.Render("  ·  every connected node  ·  enter opens a node, r refreshes, o or esc leaves")
	rows := []string{trunc(head, w), ""}

	hdr := "  " + padRight("NODE", nameW) + " " +
		padRight("KIND", kindW) + " " + padRight("MEMORY", memW) + " " +
		padRight("SWAP", swapW) + " " + padRight("CPU", cpuW)
	if showPools {
		hdr += " " + "POOLS"
	}
	rows = append(rows, st.colHead.Render(trunc(hdr, w)))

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
			padRight(trunc(mem, memW), memW) + " " +
			padRight(trunc(swap, swapW), swapW) + " " +
			padRight(trunc(cpu, cpuW), cpuW)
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

	if !showPools {
		rows = append(rows, "", st.dim.Render(trunc("pools are hidden on a terminal this narrow; widen the window to see them", w)))
	}
	// A total line, so the fleet reads as one machine made of parts.
	tot, haveTot := m.fleetTotal()
	if haveTot {
		rows = append(rows, "", st.dim.Render(trunc(fmt.Sprintf("fleet memory in use: %s of %s", sysinfo.Human(tot.used), sysinfo.Human(tot.total)), w)))
	}
	if len(m.sources) == 1 {
		rows = append(rows, "", st.dim.Render(trunc("no other node is reachable; enable fleet on another machine and it appears here", w)))
	}
	return clipLines(strings.Join(rows, "\n"), m.bodyRows())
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
