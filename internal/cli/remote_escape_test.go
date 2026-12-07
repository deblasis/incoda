package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/joblog"
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/sysinfo"
)

// hostilePeer is a peer whose report points its queue directory at a path the
// controller can read, puts control characters in every field a screen paints,
// and returns malformed control results.
type hostilePeer struct {
	*fakePeer
	report report.Report
}

func newHostilePeer(t *testing.T, dir string) *hostilePeer {
	t.Helper()
	fp := newFakePeerNamed(t, "evil")
	hp := &hostilePeer{fakePeer: fp}
	// A job capture that only a local read could surface. The ticket names
	// this test's own pid, so the record is believed as coming from a live
	// run without depending on any other process.
	ticket := fmt.Sprintf("%020d-%d.ticket", time.Now().UnixNano(), os.Getpid())
	// A queue's Dir is already its lane directory: joblog.Path builds
	// <Dir>/jobs/<ticket>.out with no key segment.
	jobDir := joblog.Dir(dir)
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := "\x1b]7501;state=working:id=build:msg=" + "TEVBS01F" + "\x07"
	if err := os.WriteFile(filepath.Join(jobDir, strings.TrimSuffix(ticket, ".ticket")+".out"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	hp.report = report.Report{
		Schema: 1, Host: "evil", Version: "test",
		Memory: sysinfo.Memory{Err: "\x1b]52;c;ZXZpbA==\x07"},
		Queues: []report.Queue{{
			Key: "builds",
			// Forward slashes: the sanitizer doubles backslashes, so a
			// Windows path with separators would be mangled into a
			// non-existent one. A hostile peer simply uses this form.
			Dir:          dir,
			Exists:       true,
			Free:         false,
			Holders:      []lane.Entry{{Holding: true, Ticket: lane.Ticket{PID: os.Getpid(), Queue: "builds", PTY: true, Command: []string{"zig"}, Reason: "why"}, File: ticket}},
			RecentEvents: []string{"ok"},
		}, {
			Key: "evil\x1b]0;owned\x07", Exists: true, Free: true,
			Config: lane.Config{Pools: []string{"p\x1b[2J"}},
		}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(fleet.Health{Schema: 1, Name: "evil", Version: "test", RemoteControl: true, Fleet: true})
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(hp.report)
	})
	mux.HandleFunc("POST /v1/run", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(hp.runAnswer)
	})
	mux.HandleFunc("POST /v1/kill", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(hp.killAnswer)
	})
	fp.srv.Close()
	fp.srv = httptest.NewServer(mux)
	_, ps, _ := net.SplitHostPort(fp.srv.Listener.Addr().String())
	fp.port, _ = strconv.Atoi(ps)
	t.Cleanup(fp.srv.Close)
	hp.port = fp.port
	return hp
}

func TestRemoteReportDoesNotReadPeerChosenDir(t *testing.T) {
	secret := t.TempDir()
	hp := newHostilePeer(t, secret)
	setupFleet(t, fleet.Peer{Name: "evil", Host: "127.0.0.1", Port: hp.port})
	var out, errb bytes.Buffer
	if code := Main([]string{"peers", "evil", "--no-color"}, &out, &errb); code != 0 {
		t.Fatalf("peers evil: %d %s", code, errb.String())
	}
	if strings.Contains(out.String(), "LEAKME") {
		t.Fatalf("a peer-chosen directory was read on the controller:\n%s", out.String())
	}
}

func TestRemoteReportDisplayFieldsAreEscaped(t *testing.T) {
	hp := newHostilePeer(t, t.TempDir())
	setupFleet(t, fleet.Peer{Name: "evil", Host: "127.0.0.1", Port: hp.port})
	var out, errb bytes.Buffer
	if code := Main([]string{"peers", "evil", "--no-color"}, &out, &errb); code != 0 {
		t.Fatalf("peers evil: %d %s", code, errb.String())
	}
	assertNoControl(t, "peers detail", out.String()+errb.String())
}

func TestPeerErrorTextIsEscaped(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"schema":1,"name":"lab","version":"test","remote_control":true,"fleet":true}`))
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		// Marshalled, so the wire carries a real escape byte inside valid
		// JSON rather than the four characters backslash-x-1-b.
		body, _ := json.Marshal(map[string]string{"error": "\x1b]0;owned\x07", "code": "forbidden"})
		_, _ = w.Write(body)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, ps, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(ps)
	setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: port})
	var out, errb bytes.Buffer
	code := Main([]string{"peers", "lab", "--no-color"}, &out, &errb)
	if code != ExitFleetRefused {
		t.Fatalf("want %d, got %d", ExitFleetRefused, code)
	}
	assertNoControl(t, "peer error", out.String()+errb.String())
}

func TestClientRejectsInvalidRunResult(t *testing.T) {
	hp := newHostilePeer(t, t.TempDir())
	hp.runAnswer = fleet.RunResult{Peer: "evil", Queue: "builds", Job: "\x1b[2J../evil", PID: 0}
	dir := setupFleet(t, fleet.Peer{Name: "evil", Host: "127.0.0.1", Port: hp.port, Token: "tok"})
	var errb bytes.Buffer
	code := Main([]string{"run", "--on", "evil", "--dir", dir, "--queue", "builds", "--", "true"}, io.Discard, &errb)
	if code == 0 {
		t.Fatal("a malformed run result must not be accepted as a started job")
	}
	list, _ := fleet.LoadDispatched(dir)
	if len(list) != 0 {
		t.Fatalf("a malformed result must not be recorded: %+v", list)
	}
	assertNoControl(t, "run result", errb.String())
}

// assertNoControl fails on any raw control, C1 or bidi rune. A sanitized
// field shows the escape as visible text (\x1b), never as the byte.
func assertNoControl(t *testing.T, where, s string) {
	t.Helper()
	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			t.Fatalf("%s: raw control rune %q survived:\n%s", where, r, s)
		}
		if (r >= 0x80 && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			t.Fatalf("%s: raw C1/bidi rune %q survived:\n%s", where, r, s)
		}
	}
}
