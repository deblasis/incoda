package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/child"
	"github.com/deblasis/incoda/internal/colorize"
	"github.com/deblasis/incoda/internal/fixline"
	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/held"
	"github.com/deblasis/incoda/internal/joblog"
	"github.com/deblasis/incoda/internal/jobstatus"
	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/machine"
	"github.com/deblasis/incoda/internal/procinfo"
	"github.com/deblasis/incoda/internal/runplan"
	"github.com/deblasis/incoda/internal/sysinfo"
	"github.com/deblasis/incoda/internal/textsafe"
)

// lanePart is one lane of a run: its place in the plan, its queue handle
// and, once enrolled, the ticket. A single-key run without links is the
// list with one element.
type lanePart struct {
	l   runplan.Lane
	key string
	q   *lane.Queue
	en  *lane.Enrollment
}

func cmdRun(args []string, _, stderr io.Writer) error {
	// One --wait budget, measured from the start of the command, covers
	// the machine.lock and migration waits and every lane (spec 2.4).
	start := time.Now()
	// A fleet-dispatched run is told where to leave proof that it acquired
	// its lanes. The peer uses that to tell a run the lane refused (exit 120
	// before any acquisition) from a job that ran and itself exited 120;
	// the exit code alone cannot.
	fleetAcquiredFile := strings.TrimSpace(os.Getenv("INCODA_FLEET_ACQUIRED"))
	fs := newFlagSet("run", stderr)
	queue := fs.String("queue", "", "queue key, or a comma-separated list to hold several at once (defaults to $INCODA_QUEUE)")
	slots := fs.Int("slots", 0, "concurrent holders permitted on this queue; 0 takes the queue's configured slots, else 1; on a queue whose config sets a count, a disagreeing value is refused")
	exclusive := fs.Bool("exclusive", false, "hold the queue alone: start only when nothing ahead is holding or admitted, and let nothing join while it waits or runs; it never votes on --slots")
	maxCPU := fs.Float64("max-cpu", 0, "start only after whole-machine CPU% stays below this percent for --idle-for (--idle-for is optional and defaults to 0)")
	idleFor := &waitValue{}
	fs.Var(idleFor, "idle-for", "how long CPU must stay below --max-cpu before starting (requires --max-cpu): a Go duration (2m) or bare seconds; 0 means one below-threshold sample passes")
	reason := fs.String("reason", "", "free-text note shown in status")
	owner := fs.String("owner", os.Getenv("INCODA_OWNER"), "who queued this (a session id, a worktree name); defaults to $INCODA_OWNER")
	poll := fs.Duration("poll", 500*time.Millisecond, "how often to re-check position while queued")
	quiet := fs.Bool("quiet", false, "suppress lane chatter on stderr")
	noColor := fs.Bool("no-color", false, "never emit ANSI color, even on a terminal (the NO_COLOR environment variable does the same)")
	trustTripwires := fs.Bool("trust-tripwires", trustTripwiresFromEnv(), "read and apply .incoda-tripwires.toml from the repository root; the manifest is executable repository content, so enable it only for repositories you trust (INCODA_TRUST_TRIPWIRES=1 is the environment fallback)")
	wait := &waitValue{d: 30 * time.Minute}
	fs.Var(wait, "wait", "max time to queue: a Go duration (30m) or bare seconds (1800); 0 fails immediately, negative waits forever")
	maxRun := &limitValue{}
	fs.Var(maxRun, "max-run", "kill the job once the command has been running this long, counted from its start (after any queueing and load gate): a Go duration (90m) or bare seconds; exits 131. Takes the lane's `config --max-run` default when absent; 0 turns that default off")
	stall := &limitValue{floor: stallFloorError}
	fs.Var(stall, "stall", "kill the job when its process tree (the command and its live descendants; work outside the tree is not seen) has used no CPU time for this long: a Go duration (20m) or bare seconds, at least 1s; exits 132. A wait for disk, network or input uses no CPU and reads as a stall. Takes the lane's `config --stall` default when absent; 0 turns that default off")
	pool := &poolsValue{}
	fs.Var(pool, "pool", "take only these of each named project key's linked pools (comma-separated); on an unlinked key, a set equal to its suggestion becomes its first link")
	fs.Var(pool, "pools", "alias of --pool")
	on := fs.String("on", "", "dispatch to a discovered peer instead of running here")
	remoteDir := fs.String("dir", "", "with --on: the working directory on the peer (absolute; required)")
	pty := fs.Bool("pty", runtime.GOOS == "windows",
		"run the job inside a Windows pseudo-console (ConPTY): the job sees a TTY, so it may colour its output, draw progress bars, or wait on a prompt where the pipe path would have failed fast; its merged output is teed to a per-job file readable live with `incoda attach --queue KEY --pid N`. Default ON on Windows; --pty=false runs the job on pipes")

	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: incoda run --queue KEY[,KEY...] [--pool P,P] [--slots N] [--exclusive] [--max-cpu PCT] [--idle-for DUR] [--max-run DUR] [--stall DUR] [--wait DUR] [--reason TEXT] [--owner WHO] [--pty=false] [--trust-tripwires] [--] <cmd...>\n")
		fmt.Fprintf(stderr, "       incoda run --on PEER --dir DIR <same flags> [--] <cmd...>\n\n")
		fmt.Fprintf(stderr, "Runs without --max-cpu bypass the load gate entirely; a gated run shares its --wait budget between queueing and waiting for idle (expiry exits 121).\n")
		fmt.Fprintf(stderr, "A job ended by --max-run exits 131 and one ended by --stall exits 132; the release line in lane.log records which limit fired.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: "bad flags for run"}
	}
	argv := fs.Args()
	if len(argv) == 0 {
		return usagef("run needs a command; try: incoda run --queue KEY -- zig build")
	}
	if *slots < 0 {
		return usagef("--slots must be at least 1, or 0 for the queue's default, got %d", *slots)
	}
	gate := GateConfig{Poll: *poll, Notify: 60 * time.Second}
	// Explicit --max-cpu 0 must be rejected, so givenness comes from Visit:
	// *maxCPU == 0 alone cannot distinguish "not given" from "--max-cpu 0".
	maxCPUGiven := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "max-cpu" {
			maxCPUGiven = true
		}
	})
	if idleFor.set && !maxCPUGiven {
		return usagef("--idle-for needs --max-cpu: pass both, e.g. --max-cpu 30 --idle-for 2m")
	}
	if maxCPUGiven {
		if math.IsNaN(*maxCPU) || math.IsInf(*maxCPU, 0) || *maxCPU <= 0 || *maxCPU > 100 {
			return usagef("--max-cpu must be > 0 and <= 100, got %v", *maxCPU)
		}
		gate.MaxCPU = *maxCPU
		if idleFor.set {
			// A bare-seconds value that fits int64 can still overflow
			// int64 nanos when multiplied by a second; refuse it here
			// rather than letting the window wrap. (waitValue keeps its
			// --wait semantics; this guard is gate-local.)
			if n, aerr := strconv.Atoi(strings.TrimSpace(idleFor.raw)); aerr == nil && int64(n) > math.MaxInt64/int64(time.Second) {
				return usagef("--idle-for is too large to represent: %s", idleFor.raw)
			}
			// waitValue keeps --wait semantics (negative bare seconds =
			// forever), so negativity is refused here, after parsing. This
			// also catches a gigantic bare-seconds value whose nanos
			// product wrapped int64 into the negative range.
			if idleFor.d < 0 {
				return usagef("--idle-for must be >= 0, got %s", idleFor.raw)
			}
			gate.IdleFor = idleFor.d
		}
		// A zero --wait leaves no budget for any gate wait, so DUR > 0 is
		// not refused here: it fails at once with 121 past the lanes.
		if wait.d > 0 && gate.IdleFor > wait.d {
			return usagef("--idle-for %s cannot exceed the --wait budget of %s", gate.IdleFor, wait.d)
		}
	}
	// gate is wired to the single call site after all lanes are acquired.
	p := paletteFor(stderr, *noColor)
	keys, err := resolveKeys(*queue)
	if err != nil {
		return err
	}
	if *on != "" {
		if strings.TrimSpace(*remoteDir) == "" {
			return usagef("run --on needs --dir: the working directory on the peer, absolute, e.g. --dir C:/builds/project")
		}
		ownerName := strings.TrimSpace(*owner)
		if ownerName == "" {
			ownerName = "fleet@" + fleet.HostName()
		}
		// A flag with no field in the request would be dropped on the way to the
		// peer, and the job that ran would not be the one the caller described.
		// Each is refused by name, as --pty was.
		var uncarriable []string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "pty", "quiet", "poll", "trust-tripwires":
				uncarriable = append(uncarriable, "--"+f.Name)
			}
		})
		if len(uncarriable) > 0 {
			return usagef("run --on cannot carry %s: the peer builds its own command line; drop the flag or run the job locally", strings.Join(uncarriable, ", "))
		}
		params := remoteRunParams{
			Peer: *on, Dir: *remoteDir, Keys: keys,
			Slots: *slots, Exclusive: *exclusive,
			Reason: *reason, Owner: ownerName, Command: argv,
		}
		if maxCPUGiven {
			params.MaxCPUPct = *maxCPU
			if idleFor.set {
				params.IdleFor = idleFor.raw
			}
		}
		if pool.set {
			params.Pools = pool.keys
		}
		if wait.set {
			params.Wait = wait.raw
		}
		if maxRun.set {
			params.MaxRun = maxRun.String()
		}
		if stall.set {
			params.Stall = stall.String()
		}
		return dispatchRemote(context.Background(), params, stderr, p)
	}
	if *remoteDir != "" {
		return usagef("--dir is only meaningful with --on PEER")
	}
	ensureFleetServer(stderr)
	chain := procinfo.ParentChain()
	dir, reg, err := mutatingState(start, wait.d, *poll, chain, stderr)
	if err != nil {
		return err
	}

	// PTY mode: the default is a console (ConPTY) on Windows and pipes
	// elsewhere, and --pty/--pty=false is the per-job override. One mode
	// for the whole run: there is one spawn path, so every held lane gets
	// the same ticket flag and the same per-job file.
	ptyOn := *pty
	if ptyOn && runtime.GOOS != "windows" {
		return usagef("pty mode is not implemented on %s (Windows ConPTY only); pass --pty=false", runtime.GOOS)
	}

	// The plan (runplan) is the lane set in its total order, with every
	// rule checked before any ticket exists and before any lane is opened,
	// so a closed or reason-requiring lane refuses with nothing to undo and
	// a typo leaves nothing behind. Lanes already held by a parent incoda
	// are skipped (re-entrancy): a recipe that takes its own lane must not
	// deadlock when an agent wraps the whole recipe in run from outside.
	// The parent says which lanes it holds through INCODA_HELD, and a
	// nested run on one of them rides the parent's ticket instead of
	// queueing behind it.
	//
	// Inherited lanes come from the environment incoda was started with.
	// Each entry is probed: dead and malformed ones are dropped, live ones
	// count for ordering and the process group (L), and only those held by
	// a verified ancestor are passed through (P).
	inherited := held.Verify(dir, startGetenv("INCODA_HELD"), chain)
	reportDropped(dir, inherited, *quiet, stderr, p)
	pass := inherited.PassKeys()
	live := inherited.LiveKeys()
	here, _ := os.Getwd()
	shimDir := ""
	if here != "" {
		m, shims, skipped, perr := prepareTripwires(here, *trustTripwires)
		if perr != nil {
			return exitWith(ExitUsage, "tripwire manifest: %s", textsafe.Escape(perr.Error()))
		}
		if skipped != "" {
			fmt.Fprintln(stderr, manifestSkipNotice(skipped))
		}
		if shims != nil {
			defer shims.Cleanup()
			shimDir = shims.Dir
		}
		if m != nil {
			// The snapshot is taken here, before the plan is made and
			// before any lane is enrolled, so the guard covers every
			// lane of the run rather than only its last one. The window
			// therefore includes any --wait queue period. Check runs on
			// every return path below and only reports.
			guard := rootGuardNew(m.RootGuard)
			if guard != nil {
				defer guard.Check(stderr)
			}
		}
	}
	// Both the pipe and the PTY spawn use one builder, so the shim
	// directory cannot be wired into one path and not the other.
	childEnv := func(env string) []string { return runChildEnv(env, shimDir) }
	req := runplan.Request{
		Named: keys, Slots: *slots, Exclusive: *exclusive, Reason: *reason, Held: pass,
		Fix:       fixline.Run{Flags: carriedFlags(fs, wait), Argv: argv, Dir: here, Here: here},
		WaitGiven: wait.set,
	}
	if pool.set {
		req.Pool = pool.keys
	}
	host, _ := os.Hostname()
	cwd := here

	// From here on every ticket must be released on every exit path, in
	// reverse acquisition order. The OS lock covers the paths we cannot
	// reach (SIGKILL, power loss); this covers the ones we can, so the next
	// caller does not wait a poll interval for nothing.
	rc := ExitOK
	var stats lane.Stats
	var toTake []*lanePart
	// Deferred first, so it runs last: the queues close after release.
	defer func() {
		for _, pt := range toTake {
			pt.q.Close()
		}
	}()
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		for i := len(toTake) - 1; i >= 0; i-- {
			if en := toTake[i].en; en != nil {
				en.Stats = stats
				en.Release(rc)
			}
		}
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), interruptSignals()...)
	defer stop()

	// Lanes are taken one at a time in the plan's total order: project
	// lanes sorted by key, then pools sorted by key (spec 2.4). Every run
	// orders the same way, so two of them can never each hold what the
	// other waits for: the classic lock-ordering argument. A lane is
	// enrolled only once the one before it is held; enrolling them all and
	// then waiting would let a waiting ticket block later arrivals. The
	// budget started with the command, so machine.lock and migration waits
	// above have already spent part of it.
	//
	// takeLane enrolls on one lane, verifies the plan (spec 2.5), and waits
	// for the lane. It returns what changed when the plan must be made
	// again.
	takeLane := func(plan *runplan.Plan, pt *lanePart) (string, error) {
		// Enroll's wait for the registry lock ends on an interrupt too, and
		// says once why it waits when another process keeps that lock (a
		// stopped incoda), so the wait is never silent.
		busy := func() {
			if *quiet {
				return
			}
			limit := "no time limit"
			if wait.d >= 0 {
				limit = "limit " + wait.d.String()
			}
			fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
				p.Yellow(fmt.Sprintf("queue %q: registry lock held by another process; waiting (%s)", pt.key, textsafe.Escape(limit))))
		}
		t := lane.Ticket{
			// --exclusive holds a lane the run names; it does not
			// propagate to the pools a link brings (spec 2.4).
			Exclusive: *exclusive && (pt.l.Named || !pt.l.Pool),
			Command:   argv,
			Reason:    *reason,
			Owner:     strings.TrimSpace(*owner),
			Hostname:  host,
			Dir:       cwd,
			Via:       pt.l.Via,
			Wait:      wait.raw,
			// The load gate is advisory and numeric only: the pct and
			// the window in nanos ride the ticket so status can show
			// them. Zero means no gate.
			MaxCPUPct:    gate.MaxCPU,
			IdleForNanos: int64(gate.IdleFor),
			PTY:          ptyOn,
		}
		if !pt.l.Pool {
			// --slots applies to named project lanes only. A pool ticket
			// carries the pool's configured count; the plan has already
			// refused a --slots that disagrees with a named pool.
			t.Slots = *slots
		}
		en, err := pt.q.EnrollContext(ctx, t, busy)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				rc = ExitInterrupt
				return "", exitWith(ExitInterrupt, "interrupted while queueing on %q", pt.key)
			}
			// The queue's config can change between the pre-check above and
			// this enrollment; the refusal is the same caller mistake either
			// way, so it gets the same message and the same usage exit
			// rather than masquerading as unusable state.
			var sd *lane.SlotsDisagreement
			var ce *lane.ClosedError
			var re *lane.ReasonRequiredError
			var ns *lane.NewerSchemaError
			switch {
			case errors.As(err, &sd), errors.As(err, &ce), errors.As(err, &re):
				rc = ExitUsage
				return "", usagef("%v", err)
			case errors.As(err, &ns):
				rc = ExitState
				return "", exitWith(ExitState, "machine-state: %v", err)
			}
			if errors.Is(err, lane.ErrRegistryBusy) {
				rc = ExitTimeout
				return "", exitWith(ExitTimeout, "cannot enter queue %q within --wait: %v. Check `incoda status --queue %s`. Do NOT bypass the lane; surface the wait and coordinate instead", pt.key, err, pt.key)
			}
			rc = ExitState
			return "", exitWith(ExitState, "cannot enter queue %q: %v", pt.key, err)
		}
		pt.en = en

		// A verify point: after each enroll, before waiting on the lane.
		atVerify(dir, pt.key)
		if why, err := plan.Changed(dir); err != nil {
			rc = ExitState
			return "", machineExit(err)
		} else if why != "" {
			return why, nil
		}

		// One --wait budget covers the whole list: a caller asked to wait
		// thirty minutes for the job, not thirty per key.
		budget := wait.d
		if budget > 0 {
			if budget -= time.Since(start); budget < 0 {
				budget = 0
			}
		}
		key := pt.key
		role := pt.l.Role()
		// Unpooled runs of an older incoda (strays and orphan records,
		// spec 2.3) hold slots too: on a pool as ChargedPools says, on a
		// project lane when they ran on that very key. Each poll rescans
		// them, deletes stray lanes that have fully died, and refuses at
		// once when one of them is this run's own ancestor: waiting for it
		// would never end.
		var unpooled []machine.Unpooled
		countUnpooled := func() (int, error) {
			// The probes of one poll wait for a stray's registry
			// lock at most PollProbeWait and never past the budget:
			// a lock held for ever reads as one held slot.
			var end time.Time
			if wait.d >= 0 {
				end = start.Add(wait.d)
			}
			all, err := machine.ScanUnpooled(dir, true, lane.ProbeDeadline(end, lane.PollProbeWait))
			if err != nil {
				return 0, &machine.StateError{Msg: "machine-state: cannot scan for unpooled runs: " + textsafe.Escape(err.Error())}
			}
			mine := machine.ChargedTo(dir, reg, key, all)
			if !chain.Skip {
				for _, u := range mine {
					if !u.Unknown && chain.Contains(u.PID) {
						return 0, machine.UpgradeBlocked(u.PID, u.Key)
					}
				}
			}
			unpooled = mine
			return len(mine), nil
		}
		acqErr := en.Acquire(ctx, lane.AcquireOptions{
			Wait:   budget,
			Poll:   *poll,
			Notify: 60 * time.Second,
			// The keys already held are the ones status shows as held, so
			// they are the ones a kill gets addressed to while this run
			// still queues on the next key.
			Killed: func() (lane.KillRequest, bool) {
				for _, h := range toTake {
					if h.en == nil {
						continue
					}
					if req, ok := h.en.KillRequested(); ok {
						return req, true
					}
				}
				return lane.KillRequest{}, false
			},
			Unpooled: countUnpooled,
			// A lane closed while this run waits on it ends the wait
			// (spec 2.5); the config is re-read without a lock (every
			// write is a rename). A config written by a newer incoda
			// fails closed.
			Check: func() error { return waitingCheck(pt.q.Dir, key) },
			OnWait: func(pos, effSlots int, live []lane.Entry, waited time.Duration) {
				if *quiet {
					return
				}
				if live == nil && effSlots == 0 {
					// The poll could not read the lane: another process
					// kept its registry lock (a stopped incoda).
					fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
						p.Yellow(fmt.Sprintf("queue %q busy (%s), waited %s%s",
							key, lane.ErrRegistryBusy, waited.Round(time.Second), waitBudget(wait.d))))
					return
				}
				ahead := pos
				if ahead < 0 {
					ahead = len(live)
				}
				// A pool's busy line names its role (spec 5.1); a project
				// lane's line is unchanged.
				rolePart := ""
				if role != "" {
					rolePart = role + "; "
				}
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
					p.Yellow(fmt.Sprintf("queue %q busy (%s%d slot(s), %d ahead of you), waited %s%s",
						key, rolePart, effSlots, ahead, waited.Round(time.Second), waitBudget(wait.d))))
				for _, e := range live {
					if !e.CountsAsHolder() {
						continue
					}
					if e.File == en.Name() {
						// Held off only by unpooled runs: this run's own
						// ticket is inside the slot count.
						continue
					}
					fmt.Fprintf(stderr, "%s   %s\n", p.Dim("incoda:"),
						p.Dim(holderLine(e)))
				}
				// The first exclusive request ahead is the barrier, and it
				// is the only reason a free slot can still mean a wait.
				end := pos
				if end < 0 {
					end = len(live)
				}
				for _, e := range live[:end] {
					if e.Ticket.Exclusive && !e.Holding && e.File != en.Name() {
						fmt.Fprintf(stderr, "%s   %s\n", p.Dim("incoda:"),
							p.Dim(fmt.Sprintf("exclusive pid %d ahead: runs alone when the queue drains", e.Ticket.PID)))
						break
					}
				}
				for _, u := range unpooled {
					fmt.Fprintf(stderr, "%s   %s\n", p.Dim("incoda:"), p.Dim(u.Line()))
				}
			},
		})
		if acqErr != nil {
			if errors.Is(acqErr, context.Canceled) {
				rc = ExitInterrupt
				return "", exitWith(ExitInterrupt, "interrupted while queueing on %q", key)
			}
			var killed *lane.KilledError
			if errors.As(acqErr, &killed) {
				rc = ExitKilled
				logKill(toTake, killed.Request, "")
				return "", exitWith(ExitKilled, "%s", p.Red(fmt.Sprintf("cancelled while queued on %q by %s: %s",
					key, textsafe.Escape(killed.Request.By), textsafe.Escape(killed.Request.Reason))))
			}
			var rf *machine.Refusal
			var se *machine.StateError
			if errors.As(acqErr, &rf) || errors.As(acqErr, &se) {
				rc = ExitUsage
				if se != nil {
					rc = ExitState
				}
				return "", machineExit(acqErr)
			}
			if errors.Is(acqErr, lane.ErrTimeout) {
				rc = ExitTimeout
				pt.q.Logf("queue=%s event=giveup pid=%d waited=%s", key, os.Getpid(), wait.d)
				named := fmt.Sprintf("queue %q", key)
				if role != "" {
					named += " (" + role + ")"
				}
				return "", exitWith(ExitTimeout,
					"%s still busy after %s. Check `incoda status --queue %s`. Do NOT bypass the lane; surface the wait and coordinate instead",
					named, wait.d, pt.l.StatusKey())
			}
			rc = ExitState
			return "", exitWith(ExitState, "%v", acqErr)
		}

		if _, _, live, err := en.Position(); err == nil && lane.SlotsDisagree(live) {
			// On a configured queue every new ticket carries the configured
			// count, so a disagreement means a stale or foreign ticket; the
			// config floors the effective width regardless. On a queue with
			// no configured count the minimum still rules. The common shape
			// is a lane that ran before its `config KEY --slots N` (the
			// first link precedes the count): those tickets say 1, age out
			// as they finish, and change nothing — so the warning says who
			// carries the other numbers and that waiting them out is the
			// whole remedy.
			counts := map[int]int{}
			for _, e := range live {
				if e.Ticket.Exclusive {
					continue
				}
				s := e.Ticket.Slots
				if s < 1 {
					s = 1
				}
				counts[s]++
			}
			values := make([]int, 0, len(counts))
			for v := range counts {
				values = append(values, v)
			}
			sort.Ints(values)
			parts := make([]string, len(values))
			for i, v := range values {
				parts[i] = fmt.Sprintf("%d ticket(s) say %d", counts[v], v)
			}
			inForce := "the smallest value is in force"
			if pt.l.Cfg.Slots > 0 {
				inForce = fmt.Sprintf("the configured %d is in force", pt.l.Cfg.Slots)
			}
			fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
				p.Yellow(fmt.Sprintf("warning: participants on queue %q disagree about --slots; %s; %s; the odd ones out age out as they finish",
					key, inForce, strings.Join(parts, ", "))))
		}
		if !*quiet {
			what := fmt.Sprintf("acquired queue %q (pid %d)", key, os.Getpid())
			if role != "" {
				what = fmt.Sprintf("acquired queue %q (%s; pid %d)", key, role, os.Getpid())
			}
			fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Green(what))
		}
		return "", nil
	}

	for {
		plan, err := planWithFirstLinks(dir, reg, req, machine.Options{
			Start: start, Wait: wait.d, Poll: *poll, Chain: chain, Stderr: stderr,
			// A first link's wait for machine.lock ends on an interrupt,
			// as every queueing wait of a run does.
			Ctx: ctx,
		}, *quiet, stderr, p)
		if errors.Is(err, machine.ErrInterrupted) {
			rc = ExitInterrupt
			return exitWith(ExitInterrupt, "interrupted while queueing for machine.lock")
		}
		if err != nil {
			return machineExit(err)
		}
		for _, l := range plan.Lanes {
			if pass[l.Key] {
				if !*quiet {
					fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
						p.Dim(fmt.Sprintf("queue %q is already held by a parent incoda; running inside its lane", l.Key)))
				}
				lane.AppendLog(lane.LaneDir(dir, l.Key), "queue=%s event=reenter pid=%d cmd=%s", l.Key, os.Getpid(), textsafe.LogValue(lane.Ticket{Command: argv}.CommandString()))
				continue
			}
			q, err := lane.Open(dir, l.Key)
			if err != nil {
				return exitWith(ExitState, "%v", err)
			}
			// Every registry lock wait of this run stays inside its --wait
			// budget: a stopped incoda keeping a registry lock costs this
			// run its budget, never more.
			q.SetBudget(start, wait.d)
			toTake = append(toTake, &lanePart{l: l, key: l.Key, q: q})
		}
		// The total order that makes multi-lane runs deadlock-free stops
		// at a nested run: a parent holding "b" whose recipe now takes "a"
		// is acquiring out of order, and two such parents can each wait on
		// the other's lane until --wait expires. It cannot be prevented
		// from here (the parent's lane is already held), so it is said out
		// loud.
		for _, pt := range toTake {
			for h := range live {
				if runplan.Less(pt.l, runplan.Lane{Key: h, Pool: reg.IsPool(h)}) && !*quiet {
					fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
						p.Yellow(fmt.Sprintf("warning: taking %q while a parent incoda holds %q acquires out of sorted order; two nested runs shaped like this can wait on each other until --wait expires", pt.key, h)))
				}
			}
		}
		if len(toTake) == 0 {
			// Every lane is the parent's. Nothing to enroll, nothing to
			// watch: a kill addressed to the parent takes this process with
			// it. The gate is skipped: the parent's lane already admitted
			// this tree (documented bypass; each lane already logged
			// event=reenter above).
			if gate.MaxCPU > 0 && !*quiet {
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
					p.Dim("load gate skipped: running inside a parent lane (re-entrant)"))
			}
			// The parent's ticket is what holds the lane, so the lane's
			// defaults belong to the parent; only limits this run was given
			// itself apply, to its own child.
			ownRun, ownStall := resolveLimits(maxRun.given(), stall.given(), nil)
			if w := stallWarning(ownStall); w != "" {
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Yellow(w))
			}
			ownStall, ownWarn := armStall(ownStall, runtime.GOOS, calibrateCPU)
			if ownWarn != "" {
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Yellow(ownWarn))
			}
			ownGate, ownProbe, ownStop := newAbortGate(), &child.Probe{}, make(chan struct{})
			ownDone := watchLimits(ownRun, ownStall, ownProbe.CPU, *poll, time.Now(), ownGate, ownStop, func(msg string) {
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Yellow(msg))
			})
			res, runErr := child.Run(argv, os.Stdin, os.Stdout, os.Stderr, ownGate.Done(), child.Options{
				Env:      childEnv(held.Format(inherited.L)),
				OwnGroup: len(inherited.L) == 0,
				PTY:      ptyOptions(ptyOn, os.Stdout, nil, nil),
				Probe:    ownProbe,
			})
			close(ownStop)
			<-ownDone
			if runErr != nil {
				return exitWith(ExitSpawn, "cannot run %q: %v", argv[0], runErr)
			}
			if req, limit, ok := ownGate.Fired(); ok && res.Aborted {
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
					p.Red(fmt.Sprintf("killed by %s: %s", textsafe.Escape(req.By), textsafe.Escape(req.Reason))))
				return &exitCode{code: limitExit(limit)}
			}
			if res.Code != 0 {
				return &exitCode{code: res.Code}
			}
			return nil
		}

		why := ""
		for _, pt := range toTake {
			if why, err = takeLane(plan, pt); err != nil {
				return err
			}
			if why != "" {
				break
			}
		}
		if why == "" {
			// The final verify, after the last lane is acquired and before
			// the child starts. Later link or registry changes do not
			// affect the running job (spec 2.5).
			atVerify(dir, "")
			if why, err = plan.Changed(dir); err != nil {
				rc = ExitState
				return machineExit(err)
			}
		}
		if why == "" && gate.MaxCPU > 0 {
			// The load gate: one wait after every lane is held, before the
			// child starts. The run holds its acquired slots throughout;
			// the head of the lane waiting for idle blocks the lane (no
			// overtake). The gate shares the single --wait budget encoded
			// in deadline below; expiry exits 121 through gateGiveup.
			var deadline time.Time
			if wait.d >= 0 {
				deadline = start.Add(wait.d)
			}
			gate.Poll = *poll
			for _, pt := range toTake {
				pt.en.MarkGateStart()
			}
			gateGiveup := func() error {
				rc = ExitTimeout
				for _, pt := range toTake {
					pt.q.Logf("queue=%s event=giveup pid=%d waited=%s reason=idle-gate", pt.key, os.Getpid(), wait.d)
				}
				return exitWith(ExitTimeout,
					"still waiting for idle (cpu>=%.0f%% for %s) after %s. Do NOT bypass the lane; surface the wait and coordinate instead",
					gate.MaxCPU, gate.IdleFor, wait.d)
			}
			if gateUnsupportedOS(runtime.GOOS) {
				// No CPU readout on this OS: say so loudly (past --quiet),
				// log the pass, and sample nothing.
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
					p.Yellow(fmt.Sprintf("warning: CPU readout unavailable on %s; load gate disabled for this run", runtime.GOOS)))
				for _, pt := range toTake {
					pt.en.MarkGateDone()
					pt.q.Logf("queue=%s event=gate-pass pid=%d maxcpu=%.1f idlefor=%s cpu=unavailable unavailable=true reason=cpu-unavailable", pt.key, os.Getpid(), gate.MaxCPU, gate.IdleFor.String())
				}
			} else {
				if wait.d == 0 && gate.IdleFor > 0 {
					// No budget for any gate wait: sample nothing, give up
					// at once. (DUR == 0 needs exactly one sample, which
					// waitForIdle still takes at the deadline.)
					return gateGiveup()
				}
				passed, gerr := waitForIdle(ctx, gate, sysinfo.ReadCPU, time.Now,
					func() (lane.KillRequest, bool) {
						for _, h := range toTake {
							if h.en == nil {
								continue
							}
							if req, ok := h.en.KillRequested(); ok {
								return req, true
							}
						}
						return lane.KillRequest{}, false
					},
					func() error {
						var cerr error
						for _, pt := range toTake {
							// First error wins: every lane's verdict is
							// reported, but the wait ends on the first.
							if e := waitingCheck(pt.q.Dir, pt.key); e != nil && cerr == nil {
								cerr = e
							}
						}
						return cerr
					},
					func(cpu float64, waited time.Duration) {
						cpuStr := "unavailable"
						if cpu >= 0 {
							cpuStr = fmt.Sprintf("%.1f", cpu)
						}
						for _, pt := range toTake {
							pt.q.Logf("queue=%s event=gate-wait pid=%d cpu=%s waited=%s", pt.key, os.Getpid(), cpuStr, waited.Round(time.Second))
						}
						if *quiet {
							return
						}
						var msg string
						if cpu < 0 {
							msg = fmt.Sprintf("waiting for idle: cpu unavailable (read failed), need <%.0f%% for %s, waited %s%s",
								gate.MaxCPU, gate.IdleFor, waited.Round(time.Second), waitBudget(wait.d))
						} else {
							msg = fmt.Sprintf("waiting for idle: cpu %.0f%% >= %.0f%% (need <%.0f%% for %s), waited %s%s",
								cpu, gate.MaxCPU, gate.MaxCPU, gate.IdleFor, waited.Round(time.Second), waitBudget(wait.d))
						}
						fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
							p.Yellow(msg))
					}, deadline)
				if gerr != nil {
					if errors.Is(gerr, context.Canceled) {
						rc = ExitInterrupt
						return exitWith(ExitInterrupt, "interrupted while waiting for idle")
					}
					var killed *lane.KilledError
					if errors.As(gerr, &killed) {
						rc = ExitKilled
						logKill(toTake, killed.Request, "")
						return exitWith(ExitKilled, "%s", p.Red(fmt.Sprintf("cancelled while waiting for idle by %s: %s",
							textsafe.Escape(killed.Request.By), textsafe.Escape(killed.Request.Reason))))
					}
					var rf *machine.Refusal
					var se *machine.StateError
					if errors.As(gerr, &rf) || errors.As(gerr, &se) {
						rc = ExitUsage
						if se != nil {
							rc = ExitState
						}
						return machineExit(gerr)
					}
					if errors.Is(gerr, lane.ErrTimeout) {
						return gateGiveup()
					}
					rc = ExitState
					return exitWith(ExitState, "%v", gerr)
				}
				for _, pt := range toTake {
					pt.en.MarkGateDone()
				}
				if passed.Unavailable {
					// Fail-open: the readout never answered. Say so loudly
					// (past --quiet), log the pass without a measured cpu
					// value, and print no success line.
					fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
						p.Yellow(fmt.Sprintf("warning: CPU readout unavailable (%d consecutive errors); load gate disabled for this run", consecutiveGateErrors)))
					for _, pt := range toTake {
						pt.q.Logf("queue=%s event=gate-pass pid=%d maxcpu=%.1f idlefor=%s cpu=unavailable unavailable=true reason=cpu-unavailable", pt.key, os.Getpid(), gate.MaxCPU, gate.IdleFor.String())
					}
				} else {
					for _, pt := range toTake {
						pt.q.Logf("queue=%s event=gate-pass pid=%d maxcpu=%.1f idlefor=%s cpu=%.1f unavailable=false", pt.key, os.Getpid(), gate.MaxCPU, gate.IdleFor.String(), passed.LastCPU)
					}
					if !*quiet {
						fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
							p.Green(fmt.Sprintf("load gate passed (cpu %.0f%% < %.0f%% for %s)", passed.LastCPU, gate.MaxCPU, gate.IdleFor)))
					}
				}
			}
			// The gate took time; verify again before the child starts. A
			// change replans within the same budget through the path below.
			atVerify(dir, "")
			if why, err = plan.Changed(dir); err != nil {
				rc = ExitState
				return machineExit(err)
			}
		}
		if why == "" {
			break
		}
		// A replan releases every ticket this run holds, says what
		// changed, and plans again from scratch inside the same --wait
		// budget. The run loses its FIFO places (spec 2.5).
		for i := len(toTake) - 1; i >= 0; i-- {
			pt := toTake[i]
			if pt.en != nil {
				// why is already escaped (Changed escapes what came from
				// state); quoting it is what LogValue would make of the
				// raw text, without escaping it a second time.
				pt.q.Logf("queue=%s event=replan pid=%d why=%s", pt.key, os.Getpid(), strconv.Quote(why))
				pt.en.Release(ExitOK)
			}
			pt.q.Close()
		}
		toTake = nil
		fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Yellow("replan: "+why))
		// Replans share the one budget: a link or registry that changes at
		// every verify point cannot keep this run replanning for ever.
		if wait.d >= 0 && time.Since(start) >= wait.d {
			rc = ExitTimeout
			return exitWith(ExitTimeout,
				"the plan changed and the --wait budget of %s is spent. Check `incoda status`. Do NOT bypass the lane; surface the wait and coordinate instead",
				wait.d)
		}
		if reg, err = runplan.ReadRegistry(dir); err != nil {
			return machineExit(err)
		}
	}

	stop() // hand interrupt handling to the child supervisor

	// PTY capture: every byte the job writes reaches the run's stdout (as
	// on the pipe path) and one bounded job file per held lane, so an
	// attach through any of this run's --queue keys finds its own file.
	// The re-entrant path above has no ticket of its own and tees to
	// stdout only.
	var jobClosers []*joblog.Writer
	tee := io.Writer(os.Stdout)
	if ptyOn {
		writers := []io.Writer{os.Stdout}
		for _, pt := range toTake {
			jl, jlErr := joblog.Create(lane.LaneDir(dir, pt.key), pt.en.Name())
			if jlErr != nil {
				return exitWith(ExitState, "%v", jlErr)
			}
			writers = append(writers, jl)
			jobClosers = append(jobClosers, jl)
		}
		tee = io.MultiWriter(writers...)
		// rc, not the child's code, is the run's own verdict: a killed or
		// limited job never produced one, and a job that could not start
		// has none. Record it beside every job file on the way out, after
		// the child's tail drain and before the tickets are released: the
		// viewer watches this pid, and the sidecar outlives the ticket that
		// carried it.
		defer func() {
			for _, jl := range jobClosers {
				_ = jl.Exit(rc)
				_ = jl.Close()
			}
		}()
	}

	// While the command runs, watch every held ticket for a kill request at
	// the poll interval. A request closes abort, which takes the job tree
	// down; the message is printed here, after the child is gone, so it is
	// the last thing on stderr rather than buried under the build's tail.
	//
	// A limit (--max-run, --stall) takes the job down through the same door
	// as a kill request: the gate. Whichever arrives first is the one
	// reported.
	stopGate := newAbortGate()
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		t := time.NewTicker(*poll)
		defer t.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-t.C:
				for _, pt := range toTake {
					if req, ok := pt.en.KillRequested(); ok {
						stopGate.Trigger(req, "")
						return
					}
				}
			}
		}
	}()

	// The limits in force: a flag the caller gave wins over the lanes'
	// defaults, read fresh because a plan can be old after a long wait. The
	// clock starts here, with every lane held.
	cfgs := make([]lane.Config, 0, len(toTake))
	for _, pt := range toTake {
		cfg, cerr := lane.ReadConfig(pt.q.Dir)
		if cerr != nil {
			cfg = pt.l.Cfg
			limitNote(toTake, stderr, p, fmt.Sprintf("warning: the config of %q could not be re-read (%s); its run-limit defaults are as they were at plan time", pt.key, textsafe.Escape(cerr.Error())))
		}
		for _, w := range cfg.Warnings() {
			limitNote(toTake, stderr, p, "warning: queue "+pt.key+": "+w)
		}
		cfgs = append(cfgs, cfg)
	}
	maxRunFor, stallFor := resolveLimits(maxRun.given(), stall.given(), cfgs)
	if w := stallWarning(stallFor); w != "" {
		fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Yellow(w))
	}
	stallFor, armWarn := armStall(stallFor, runtime.GOOS, calibrateCPU)
	if armWarn != "" {
		limitNote(toTake, stderr, p, armWarn)
	}
	probe := &child.Probe{}
	limitsDone := watchLimits(maxRunFor, stallFor, probe.CPU, *poll, time.Now(), stopGate, stopWatch, func(msg string) {
		limitNote(toTake, stderr, p, msg)
	})

	// Answers ride their own goroutine, never the kill poll's: a console
	// that is slow to read what was typed must not delay a kill. The loop
	// runs on pipe runs too: a request addressed to a run with no console
	// is refused by name there, so no answer can vanish into a job that
	// structurally cannot receive it. The gates run here, where the ticket
	// and the job's live record are the truth: the owner check is the
	// attach gate, and the blocked check reads the job's own log, because
	// the answer door types at a job only while that job says it is
	// waiting on its user. Every verdict is scoped to the request's own
	// id, logged to the lane (the durable ack the answerer falls back to
	// when the file's fate can no longer be read), and a request still
	// pending when the run ends is answered, never left to be swept into
	// silence.
	answerDoor := &child.AnswerDoor{}
	answersDone := make(chan struct{})
	go func() {
		defer close(answersDone)
		t := time.NewTicker(*poll)
		defer t.Stop()
		for {
			select {
			case <-stopWatch:
				for _, pt := range toTake {
					if req, ok := pt.en.AnswerRequested(); ok && req.Verdict == "" {
						_ = pt.en.AnswerRefused(req.ID, "the run ended before the answer was delivered")
						pt.q.Logf("queue=%s event=answer-refused pid=%d id=%s reason=run-ended", pt.key, os.Getpid(), textsafe.LogValue(req.ID))
					}
				}
				return
			case <-t.C:
				for _, pt := range toTake {
					req, ok := pt.en.AnswerRequested()
					if !ok || req.Verdict != "" {
						continue
					}
					if err := deliverAnswer(pt, req, answerDoor); err != nil {
						_ = pt.en.AnswerRefused(req.ID, err.Error())
						pt.q.Logf("queue=%s event=answer-refused pid=%d id=%s reason=%s", pt.key, os.Getpid(), textsafe.LogValue(req.ID), textsafe.LogValue(err.Error()))
					} else {
						_ = pt.en.AnswerDelivered(req.ID)
						pt.q.Logf("queue=%s event=answer-delivered pid=%d id=%s", pt.key, os.Getpid(), textsafe.LogValue(req.ID))
					}
				}
			}
		}
	}()
	// The held keys reach a nested incoda through the child's environment
	// only. Setting them on this process would make every later decision
	// that reads the environment see the child's value.
	//
	// The child's INCODA_HELD is every live inherited entry plus this run's
	// own tickets, set only in the child's environment.
	own := make([]held.Entry, 0, len(toTake))
	for _, pt := range toTake {
		own = append(own, held.Entry{Key: pt.key, Ticket: pt.en.Name()})
	}
	// Every gate and every replan is behind us: the job is about to start.
	// Writing the marker here, not on first acquisition, means a run that
	// acquires and is later refused on a replan still reads as refused,
	// because no job ever started.
	if fleetAcquiredFile != "" {
		_ = os.WriteFile(fleetAcquiredFile, nil, 0o600)
	}
	res, runErr := child.Run(argv, os.Stdin, os.Stdout, os.Stderr, stopGate.Done(), child.Options{
		Env:      childEnv(held.Format(held.Merge(inherited.L, own))),
		OwnGroup: len(inherited.L) == 0,
		PTY:      ptyOptions(ptyOn, tee, jobClosers, answerDoor),
		Probe:    probe,
	})
	close(stopWatch)
	<-watchDone
	<-limitsDone
	<-answersDone
	if runErr != nil {
		rc = ExitSpawn
		return exitWith(ExitSpawn, "cannot run %q: %v", argv[0], runErr)
	}
	stats = lane.Stats{PeakBytes: res.PeakBytes, HavePeak: res.HavePeak, CPU: res.CPU, HaveCPU: res.HaveCPU}
	// A request the watcher only found after the command had already
	// finished on its own did not kill anything; the job's real exit code
	// is the truth then, and the request goes away with the ticket.
	if res.Aborted {
		req, limit, _ := stopGate.Fired()
		rc = limitExit(limit)
		stats.Limit = limit
		logKill(toTake, req, limit)
		release()
		fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
			p.Red(fmt.Sprintf("killed by %s: %s", textsafe.Escape(req.By), textsafe.Escape(req.Reason))))
		return &exitCode{code: rc}
	}
	rc = res.Code
	release()
	if res.Code != 0 {
		return &exitCode{code: res.Code}
	}
	return nil
}

// ptyOptions builds the PTY spawn option: nil keeps the pipe path, which is
// what everything that never asked for a pseudo-console must get. Tee
// receives the job's merged output verbatim; sizes fall back to the pty
// package defaults.
func ptyOptions(on bool, tee io.Writer, jobClosers []*joblog.Writer, answer *child.AnswerDoor) *child.PTYOptions {
	if !on {
		return nil
	}
	return &child.PTYOptions{
		Tee: tee,
		// The drain cut ends every job log mid-stream; the runner notes it
		// out-of-band so a job cannot forge the in-band line (see
		// joblog.MarkCapped).
		OnOutputCut: func() {
			for _, jl := range jobClosers {
				jl.MarkCapped()
			}
		},
		Answer: answer,
	}
}

// deliverAnswer runs the gates that decide whether an owner's typed reply
// reaches the job: the attach gate against the ticket, then the blocked
// gate against the job's own record - the door types at a job only while
// that job reports itself waiting on its user - and finally the delivery
// itself, whose failure is the verdict the answerer reads back.
func deliverAnswer(pt *lanePart, req lane.AnswerRequest, door answerDoor) error {
	tick := pt.en.Ticket()
	if !tick.PTY {
		return fmt.Errorf("job pid %d on queue %q is not a pty job: it reports no status, and the answer door needs a console to type into", tick.PID, pt.key)
	}
	if err := lane.MayInteract(tick, req.By); err != nil {
		return err
	}
	path, err := joblog.Path(pt.q.Dir, pt.en.Name())
	if err != nil {
		return fmt.Errorf("the job's log cannot be read to check its state: %v", err)
	}
	var ls jobstatus.LogStatus
	r, ok := ls.ReadWhole(path)
	if !ok || r.State != "blocked" || r.Kind == "" {
		return fmt.Errorf("job pid %d on queue %q is not reporting blocked over OSC 7501; the answer door only types at a job that asked", tick.PID, pt.key)
	}
	return door.Deliver(req.Text)
}

// answerDoor is the deliverer deliverAnswer needs: the real door from the
// pty runner, or a stub in tests. An interface so the ack paths - refused
// on a closed console, delivered after a read - are pinnable without a
// real console.
type answerDoor interface {
	Deliver(text string) error
}

// planWithFirstLinks plans the run and, when its --pool set equals an
// unlinked key's suggestion, writes that first link (spec 4.2) and plans
// again. All first links of one run are written under one machine.lock
// hold, each a compare-and-set under its key's registry lock, before any
// ticket (machine.WriteFirstLinks): still unlinked, a key is written and
// logged event=link by=run and the run says linked:; already linked to the
// same set (another run won the race), the run goes on; any key linked to
// a different set refuses the run with link-conflict and nothing is
// written.
func planWithFirstLinks(dir string, reg *machine.Registry, req runplan.Request, o machine.Options, quiet bool, stderr io.Writer, p colorize.Palette) (*runplan.Plan, error) {
	for {
		plan, err := runplan.Make(dir, reg, req)
		if err != nil {
			return nil, err
		}
		if len(plan.FirstLinks) == 0 {
			if !quiet {
				for _, n := range plan.Notes {
					fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Dim(n))
				}
			}
			return plan, nil
		}
		for _, fl := range plan.FirstLinks {
			beforeFirstLink(dir, fl.Key)
		}
		// A rival link with the same pools but a different quiet_machine is
		// accepted: only a user write (link, config) can produce it, the
		// user's choice wins, and the replan reads the stored value.
		results, err := machine.WriteFirstLinks(dir, "run", o, plan.FirstLinks)
		if err != nil {
			return nil, err
		}
		for i, res := range results {
			if res.Changed {
				key := plan.FirstLinks[i].Key
				// Printed even with --quiet: it records a stored change.
				fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Green(fmt.Sprintf("linked: %s (stored; every later run on %s takes these pools)",
					machine.LinkedLine(key, res.New.Pools, res.New.QuietMachine), key)))
			}
		}
	}
}

// Seams for tests; production never changes them. atVerify runs before
// each verify point with the lane just enrolled, or "" before the final
// verify.
var (
	beforeFirstLink = func(dir, key string) {}
	atVerify        = func(dir, key string) {}
)

// carriedFlags is every flag the caller gave except --queue and --pool, in
// flag-name order, as a printed fix line repeats them (spec 2.6); --wait
// keeps the text it was given.
func carriedFlags(fs *flag.FlagSet, wait *waitValue) []fixline.Flag {
	var out []fixline.Flag
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "queue", "pool", "pools":
			return
		case "wait":
			out = append(out, fixline.Flag{Name: "wait", Value: wait.raw})
			return
		}
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		out = append(out, fixline.Flag{Name: f.Name, Value: f.Value.String(), Bool: ok && b.IsBoolFlag()})
	})
	return out
}

// viaText is the " via <keys>" a holder line of a pool ticket ends with
// (spec 5.1); empty for a ticket taken directly.
func viaText(via []string) string {
	if len(via) == 0 {
		return ""
	}
	return " via " + strings.Join(via, ",")
}

// holderLine renders one holder of the wait line. The marker says the holder
// asked for the queue alone, so a free slot beside it is not capacity.
func holderLine(e lane.Entry) string {
	if e.Unreadable() {
		return fmt.Sprintf("holder pid %d: ticket unreadable (%s)", e.Ticket.PID, textsafe.Escape(e.PayloadError))
	}
	line := fmt.Sprintf("holder pid %d in %s: %s%s", e.Ticket.PID, textsafe.Escape(e.Ticket.Dir), textsafe.Escape(e.Ticket.CommandString()), viaText(e.Ticket.Via))
	if e.Ticket.Exclusive {
		line += " (exclusive)"
	}
	return line
}

// waitingCheck is the per-poll config check of a waiting run: closed while
// waiting refuses (exit 120), a config written by a newer incoda fails
// closed (122). A config that cannot be read is left to the admission
// rule, which falls back to the safe width.
func waitingCheck(laneDir, key string) error {
	cfg, err := lane.ReadConfig(laneDir)
	var ns *lane.NewerSchemaError
	switch {
	case errors.As(err, &ns):
		return &machine.StateError{Msg: "machine-state: " + textsafe.Escape(err.Error())}
	case err == nil && cfg.Closed != "":
		return &machine.Refusal{Msg: fmt.Sprintf("closed-while-waiting: %q: %s", key, textsafe.Escape(cfg.Closed))}
	}
	return nil
}

// limitNote says that a run limit is not doing what was asked: once on
// stderr, past --quiet, and as an event on every lane the run holds, so the
// lane log shows a bound that was not in force.
func limitNote(parts []*lanePart, stderr io.Writer, p colorize.Palette, msg string) {
	fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"), p.Yellow(msg))
	for _, pt := range parts {
		pt.q.Logf("queue=%s event=limit-unavailable pid=%d msg=%s", pt.key, os.Getpid(), textsafe.LogValue(msg))
	}
}

// logKill records the kill on every queue the run held, next to the
// request the killer left, so the history reads request then outcome.
func logKill(parts []*lanePart, req lane.KillRequest, limit string) {
	which := ""
	if limit != "" {
		which = " limit=" + limit
	}
	for _, pt := range parts {
		pt.q.Logf("queue=%s event=kill pid=%d by=%s reason=%s%s", pt.key, os.Getpid(), textsafe.LogValue(req.By), textsafe.LogValue(req.Reason), which)
	}
}

func waitBudget(d time.Duration) string {
	switch {
	case d < 0:
		return ", no time limit"
	case d == 0:
		return ""
	default:
		return fmt.Sprintf(", limit %s", d)
	}
}

// gateUnsupportedOS reports whether the load gate has no CPU readout on
// the named GOOS. Extracted for tests; the call site passes runtime.GOOS.
func gateUnsupportedOS(goos string) bool {
	switch goos {
	case "linux", "darwin", "windows":
		return false
	default:
		return true
	}
}

// resolveKeys applies --queue, then INCODA_QUEUE, and accepts a
// comma-separated list. It never falls back to a shared default: two
// unrelated projects silently sharing one lane would be a worse failure than
// an error message. The result is sorted, which is what makes holding several
// keys deadlock-free (see cmdRun).
func resolveKeys(explicit string) ([]string, error) {
	raw := strings.TrimSpace(explicit)
	src := "--queue"
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("INCODA_QUEUE"))
		src = "INCODA_QUEUE"
	}
	if raw == "" {
		return nil, usagef("no queue key: pass --queue KEY or set INCODA_QUEUE. There is no default queue, because sharing one by accident is exactly the collision this tool prevents")
	}
	seen := map[string]bool{}
	var keys []string
	for _, k := range strings.Split(raw, ",") {
		k = strings.TrimSpace(k)
		if k == "" {
			return nil, usagef("empty key in the %s list %q", src, raw)
		}
		if err := lane.ValidateKey(k); err != nil {
			return nil, usagef("invalid queue key from %s: %v", src, err)
		}
		if seen[k] {
			return nil, usagef("queue key %q is listed twice in %s", k, src)
		}
		seen[k] = true
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// reportDropped prints and logs every inherited entry that is not passed
// through. A log line is written only to a lane that already exists, so a
// bogus key in the environment never creates a directory.
func reportDropped(dir string, r held.Result, quiet bool, stderr io.Writer, p colorize.Palette) {
	for _, d := range r.Dropped {
		name := d.Key
		if name == "" {
			name = d.Raw
		}
		why := string(d.Why)
		if d.Live {
			why += "; still counts for ordering"
		}
		if !quiet {
			fmt.Fprintf(stderr, "%s %s\n", p.Dim("incoda:"),
				p.Yellow(fmt.Sprintf("held-dropped: %s (%s)", textsafe.Escape(name), why)))
		}
		if d.Key == "" || !lane.Exists(dir, d.Key) {
			continue
		}
		q, err := lane.Open(dir, d.Key)
		if err != nil {
			continue
		}
		q.Logf("queue=%s event=held-dropped pid=%d ticket=%s why=%s", d.Key, os.Getpid(), textsafe.LogValue(d.Ticket), d.Why)
		q.Close()
	}
}
