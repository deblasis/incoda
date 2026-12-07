package fleet

import (
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
)

func TestSanitizeReportEscapesHostilePeerText(t *testing.T) {
	rep := &report.Report{
		Schema: 1,
		Host:   "\x1b[2Jhost",
		Queues: []report.Queue{{
			Key: "builds",
			Dir: "C:/wt/\x1b]0;title\x07",
			Config: lane.Config{
				Description: "ok",
				Closed:      "retired\u202e.exe",
			},
			Holders: []lane.Entry{{Ticket: lane.Ticket{
				PID:     7,
				Command: []string{"zig", "\x1b[31mbuild"},
				Reason:  "why\u202egnp.exe",
				Owner:   "agent\x00",
			}}},
			RecentEvents: []string{"queue=builds \x1b[2J"},
		}},
	}
	got := SanitizeReport(rep)
	if got == rep {
		t.Fatal("sanitize must copy, not mutate the wire report")
	}
	all := got.Host + got.Queues[0].Dir + got.Queues[0].Config.Closed +
		strings.Join(got.Queues[0].Holders[0].Ticket.Command, " ") +
		got.Queues[0].Holders[0].Ticket.Reason + got.Queues[0].Holders[0].Ticket.Owner +
		strings.Join(got.Queues[0].RecentEvents, " ")
	for _, r := range all {
		if r < 0x20 || (r >= 0x80 && r <= 0x9f) || r == 0x202e {
			t.Fatalf("raw control or bidi rune survived: %q in %q", r, all)
		}
	}
	if !strings.Contains(got.Host, `\x1b`) {
		t.Fatalf("the escape must be visible text: %q", got.Host)
	}
	if got.Queues[0].Key != "builds" {
		t.Fatalf("the queue key is an identity, not display text: %q", got.Queues[0].Key)
	}
	if rep.Host != "\x1b[2Jhost" {
		t.Fatal("the source report must not be mutated")
	}
}
