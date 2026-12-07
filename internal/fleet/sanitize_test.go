package fleet

import (
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
)

func TestSanitizeReportEscapesHostilePeerText(t *testing.T) {
	rep := &report.Report{
		Schema: 1,
		Host:   "\x1b[2Jhost",
		Memory: sysinfo.Memory{Source: "s\x1b[2J", Err: "e\u202e"},
		CPU:    sysinfo.CPU{Source: "s\x1b", Err: "e\x1b"},
		Queues: []report.Queue{{
			Key: "builds",
			Dir: "C:/wt/\x1b]0;title\x07",
			Config: lane.Config{
				Description: "ok",
				Closed:      "retired\u202e.exe",
				Pools:       []string{"builds\x1b[2J"},
			},
			Holders: []lane.Entry{{Ticket: lane.Ticket{
				PID:     7,
				Queue:   "q\x1b",
				Command: []string{"zig", "\x1b[31mbuild"},
				Reason:  "why\u202egnp.exe",
				Owner:   "agent\x00",
				Via:     []string{"v\x1b"},
			}}},
			RecentEvents: []string{"queue=builds \x1b[2J"},
		}},
	}
	got := SanitizeReport(rep)
	if got == rep {
		t.Fatal("sanitize must copy, not mutate the wire report")
	}
	q := got.Queues[0]
	all := got.Host + got.Memory.Source + got.Memory.Err + got.CPU.Source + got.CPU.Err +
		q.Dir + q.Config.Closed + strings.Join(q.Config.Pools, " ") +
		q.Holders[0].Ticket.Queue + strings.Join(q.Holders[0].Ticket.Command, " ") +
		q.Holders[0].Ticket.Reason + q.Holders[0].Ticket.Owner + strings.Join(q.Holders[0].Ticket.Via, " ") +
		strings.Join(q.RecentEvents, " ")
	for _, r := range all {
		if r < 0x20 || (r >= 0x80 && r <= 0x9f) || r == 0x202e {
			t.Fatalf("raw control or bidi rune survived: %q in %q", r, all)
		}
	}
	if !strings.Contains(got.Host, `\x1b`) {
		t.Fatalf("the escape must be visible text: %q", got.Host)
	}
	if q.Key != "builds" {
		t.Fatalf("a valid queue key is an identity and stays verbatim: %q", q.Key)
	}
	if rep.Host != "\x1b[2Jhost" {
		t.Fatal("the source report must not be mutated")
	}
}

func TestSanitizeReportDropsPathsAndBadKeys(t *testing.T) {
	rep := &report.Report{Queues: []report.Queue{
		{Key: "builds", Dir: "//attacker/share", Exists: true},
		{Key: `..\..\..\Users\someone`, Dir: "x"},
		{Key: "evil\x1b]0;owned\x07", Dir: "x"},
		{Key: "ok", Dir: "/peer/state/lanes/ok"},
	}}
	got := SanitizeReport(rep)
	if len(got.Queues) != 2 {
		t.Fatalf("only valid keys survive: %+v", got.Queues)
	}
	for _, q := range got.Queues {
		if q.Dir != "" {
			t.Fatalf("a peer's queue directory must not reach the controller: %+v", q)
		}
	}
	if got.Queues[0].Key != "builds" || got.Queues[1].Key != "ok" {
		t.Fatalf("queue order/identity changed: %+v", got.Queues)
	}
}
