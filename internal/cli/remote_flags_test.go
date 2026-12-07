package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/fleet"
)

// A run flag that cannot reach the peer must be refused, not dropped. The
// request has no field for these, so a dispatch that accepted them would run
// a job that is not the one the caller described.
func TestRunOnRefusesFlagsItCannotCarry(t *testing.T) {
	fp := newFakePeer(t)
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	for _, flag := range []string{"--trust-tripwires", "--quiet", "--poll=250ms"} {
		var errb bytes.Buffer
		args := []string{"run", "--on", "lab", "--dir", dir, "--queue", "builds", flag, "--", "true"}
		code := Main(args, io.Discard, &errb)
		if code != ExitUsage {
			t.Errorf("%s: want 120, got %d: %s", flag, code, errb.String())
		}
		if !strings.Contains(errb.String(), strings.TrimSuffix(strings.Split(flag, "=")[0], "")) {
			t.Errorf("%s: the refusal must name the flag: %s", flag, errb.String())
		}
	}
	if len(fp.runs) != 0 {
		t.Fatalf("a refused dispatch must not reach the peer: %+v", fp.runs)
	}
}

// The hint that tells the user to add a token must keep the peer's real
// address. A custom-port peer hinted without its port is re-added on the
// default port, which breaks a working entry.
func TestTokenHintKeepsThePeerPort(t *testing.T) {
	fp := newFakePeer(t)
	dir := setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port})
	want := "127.0.0.1:" + strconv.Itoa(fp.port)
	var errb bytes.Buffer
	code := Main([]string{"run", "--on", "lab", "--dir", dir, "--queue", "builds", "--", "true"}, io.Discard, &errb)
	if code != ExitFleetRefused {
		t.Fatalf("want %d, got %d: %s", ExitFleetRefused, code, errb.String())
	}
	if !strings.Contains(errb.String(), want) {
		t.Fatalf("the hint must carry the address %s:\n%s", want, errb.String())
	}
	errb.Reset()
	code = Main([]string{"kill", "--on", "lab", "--queue", "builds", "--pid", "1", "--reason", "r"}, io.Discard, &errb)
	if code != ExitFleetRefused || !strings.Contains(errb.String(), want) {
		t.Fatalf("kill hint must carry %s (code %d):\n%s", want, code, errb.String())
	}
}

// `watch --peer NAME` in plain or --once mode was accepted and ignored.
func TestWatchPeerIsNotIgnoredInPlainMode(t *testing.T) {
	setupFleet(t)
	var out, errb bytes.Buffer
	code := Main([]string{"watch", "--peer", "nosuch", "--once", "--no-color"}, &out, &errb)
	if code != ExitUsage {
		t.Fatalf("an unknown --peer must be refused with 120, got %d:\n%s%s", code, out.String(), errb.String())
	}
	if strings.Contains(out.String(), "state dir:") {
		t.Fatalf("it must not print the local report for a peer that was named:\n%s", out.String())
	}
}

// A command that reuses a running server must not announce a listener; only
// the command that actually started one says so.
func TestListenerNoticeOnlyOnTheCommandThatStartedIt(t *testing.T) {
	called := 0
	saved := fleetEnsure
	fleetEnsure = func(ctx context.Context, dir, version string) (fleet.ServerState, error) {
		called++
		return fleet.ServerState{PID: 1, Addrs: []string{"127.0.0.1:47811", "100.0.0.1:47811"}, StartedByThisCall: false}, nil
	}
	defer func() { fleetEnsure = saved }()
	var errb bytes.Buffer
	ensureFleetServerDir(t.TempDir(), &errb)
	if called != 1 {
		t.Fatalf("the server must be ensured: %d", called)
	}
	if strings.Contains(errb.String(), "listener started") {
		t.Fatalf("a reused server must not be announced:\n%s", errb.String())
	}
	fleetEnsure = func(ctx context.Context, dir, version string) (fleet.ServerState, error) {
		return fleet.ServerState{PID: 1, Addrs: []string{"127.0.0.1:47811", "100.0.0.1:47811"}, StartedByThisCall: true}, nil
	}
	errb.Reset()
	ensureFleetServerDir(t.TempDir(), &errb)
	if !strings.Contains(errb.String(), "listener started on 127.0.0.1:47811, 100.0.0.1:47811") || !strings.Contains(errb.String(), "incoda fleet stop") {
		t.Fatalf("a started server must be announced with its addresses and how to stop it:\n%s", errb.String())
	}
}

// A --wait longer than the peer can honour is refused up front, with the
// reason, instead of being sent and coming back as "the peer did not answer".
func TestRemoteKillRefusesAWaitItCannotHonour(t *testing.T) {
	fp := newFakePeer(t)
	setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	var out, errb bytes.Buffer
	code := Main([]string{"kill", "--on", "lab", "--queue", "builds", "--pid", "1", "--reason", "r", "--wait", "90s"}, &out, &errb)
	if code != ExitUsage {
		t.Fatalf("want 120, got %d: %s%s", code, out.String(), errb.String())
	}
	// Go renders 90s as 1m30s; the reader sees the same duration either way.
	if !strings.Contains(errb.String(), "1m30s") || !strings.Contains(errb.String(), "1m0s") || !strings.Contains(errb.String(), "remote kill") {
		t.Fatalf("the refusal must name the wait and the limit: %s", errb.String())
	}
	if len(fp.kills) != 0 {
		t.Fatalf("a refused kill must not reach the peer: %+v", fp.kills)
	}
}

// Peer kill output keeps its line breaks and loses everything else that
// could act on the terminal.
func TestRemoteKillOutputKeepsLinesAndEscapesTheRest(t *testing.T) {
	fp := newFakePeer(t)
	fp.killAnswer = fleet.KillResult{ExitCode: 0, Output: "kill requested: pid 7\n\x1b]0;owned\x07pid 7 released the lane\n"}
	setupFleet(t, fleet.Peer{Name: "lab", Host: "127.0.0.1", Port: fp.port, Token: "tok"})
	var out, errb bytes.Buffer
	if code := Main([]string{"kill", "--on", "lab", "--queue", "builds", "--pid", "7", "--reason", "r"}, &out, &errb); code != 0 {
		t.Fatalf("kill: %d %s", code, errb.String())
	}
	got := out.String()
	if strings.Contains(got, "\\x0a") {
		t.Fatalf("a newline is not an escape and must not be printed as one:\n%s", got)
	}
	if strings.Count(got, "\n") < 3 {
		t.Fatalf("the result must keep its line structure:\n%q", got)
	}
	if strings.Contains(got, "\x1b]0;owned\x07") {
		t.Fatalf("a raw title-set sequence survived:\n%q", got)
	}
	if !strings.Contains(got, `pid 7 released the lane`) {
		t.Fatalf("the readable part must survive:\n%s", got)
	}
}

// A fleet-dispatched run leaves the marker once the job is about to start,
// and never when a lane refuses it first.
func TestRunWritesAcquisitionMarkerOnlyWhenItStarts(t *testing.T) {
	setupFleet(t)
	if code := Main([]string{"config", "marker", "--pool", "builds"}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("link marker: %d", code)
	}
	marker := filepath.Join(t.TempDir(), "acquired")
	t.Setenv("INCODA_FLEET_ACQUIRED", marker)
	args := []string{"run", "--queue", "marker", "--"}
	if runtime.GOOS == "windows" {
		args = append(args, "cmd", "/c", "exit", "0")
	} else {
		args = append(args, "true")
	}
	if code := Main(args, io.Discard, io.Discard); code != 0 {
		t.Fatalf("a successful run: %d", code)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a run that starts must write its acquired marker: %v", err)
	}
	// A refused run never starts: no marker, so the peer reads it as refused.
	if code := Main([]string{"config", "closedmarker", "--close", "no"}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("close: %d", code)
	}
	marker2 := filepath.Join(t.TempDir(), "not-acquired")
	t.Setenv("INCODA_FLEET_ACQUIRED", marker2)
	code := Main([]string{"run", "--queue", "closedmarker", "--", "cmd", "/c", "exit", "0"}, io.Discard, io.Discard)
	if runtime.GOOS != "windows" {
		code = Main([]string{"run", "--queue", "closedmarker", "--", "true"}, io.Discard, io.Discard)
	}
	if code != ExitUsage {
		t.Fatalf("a closed queue exits 120, got %d", code)
	}
	if _, err := os.Stat(marker2); !os.IsNotExist(err) {
		t.Fatal("a refused run must not write the acquired marker")
	}
}
