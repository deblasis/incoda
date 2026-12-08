# incoda

### One heavy job at a time. A keyed, machine-local job lane for builds, tests and AI-agent fleets.

`incoda` serialises heavy processes through named queues on one machine. Prefix
any command and it either runs immediately or waits its turn, FIFO by arrival.
When a holder dies, the kernel frees the lane: no stale locks, no takeover
logic, no `--force` in the common case. One static Go binary, no dependencies.

![incoda demo: a second job queues behind a running build, `status` shows both, and the lane hands over when the holder exits](docs/img/demo.gif)

*(Recorded with [`docs/img/demo.tape`](docs/img/demo.tape); re-record it with [vhs](https://github.com/charmbracelet/vhs).)*

```bash
incoda run --queue builds --reason "zig build (LLVM)" -- zig build -Denable-llvm
incoda run --queue builds --reason "dotnet test suite" -- dotnet test
incoda status --queue builds
```

## Why

Load a machine with enough heavy jobs and it settles the argument for you. On a
memory-constrained workstation, two concurrent memory-hungry builds can push
the kernel into swap exhaustion and a watchdog panic, and there is no warning:
macOS reports `memoryPressure` as FALSE right up until the machine dies. The
fix is not more RAM. It is making the collision impossible: heavy jobs go
through one lane, so they cannot overlap.

The same shape of problem shows up wherever two jobs fight over a resource:
GUI test runs that need the desktop to itself, builds that share one cache
directory, anything driving a device. `incoda` is for anything that needs the
machine, or some part of it, to be quiet.

## What people use it for

- **AI agent fleets.** You are orchestrating a dozen agent sessions in parallel
  and they all want to build, test and lint at once. Give each session the same
  `--queue` key and the heavy work serialises instead of colliding. Works
  across git worktrees: nothing is keyed to a working directory.
- **GUI and E2E test runs.** Two of them at once fight over focus, the
  foreground window and synthesized input, and both fail in ways that look like
  product bugs. A `gui-tests` queue gives each run the desktop to itself.
- **`--slots N` for resources that are not exclusive.** Two CPU-heavy linters
  at a time, no more. Put the number in the queue's config; a run may not
  disagree with it.
- **Shared workstations and self-hosted runners.** One Mac mini serving several
  people, agents or CI jobs: same key, orderly queue, full visibility of who is
  holding it from where.
- **Agent compliance by convention.** Ships with a rule block
  ([`AGENT-RULE.md`](AGENT-RULE.md)) for `CLAUDE.md` / `AGENTS.md`, so your
  agents route heavy commands through the lane without being told each time.

## How it works

**Keys.** A queue is a name. `--queue builds` and `--queue gui-tests` never
block each other. There is no default key: an unkeyed `run` is refused, because
two unrelated projects silently sharing one lane is exactly the failure this
tool prevents.

**Pools.** A key is either a project lane or a machine-wide pool. The four
pools are registered per machine in `machine.json` (`builds`,
`computer-use`, `tests`, `vm`); each guards one resource and is shared by every
project on the box. A project lane is linked to the pools its jobs actually
use, and a run takes its project lanes first and then the linked pools, one at
a time in sorted order. Until the link is set the lane is **unlinked** and
every run on it is refused with the command that makes the link, because
guessing which pool a job belongs to is the user's call and not the tool's:

```bash
incoda config my-app-build --pool builds   # link it; --replace / --add-pool / --remove-pool / --unlink
incoda run --queue my-app-build -- zig build   # now runs, holding my-app-build and builds
incoda run --queue my-app-build --pool builds -- dotnet test   # this run only takes that pool
```

A new pool is added with `incoda pool add NAME --slots N`, which leaves every
existing pool alone. `doctor --rebuild-registry` is for a lost registry only: it
rewrites `machine.json` naming exactly the pools you list.

`--quiet-machine` makes every run on a lane hold its pools exclusively while
it waits for the rest, which is what a measurement job needs: it wants the
pools drained, not merely its own slot.

**Slots.** Each queue has a slot count, default 1: plain mutual exclusion.
`incoda config builds --slots 2` lets two holders run at once, and the config
is the width, in both directions: every `run` on that key takes the
configured number, a run that passes a disagreeing `--slots` is refused
rather than silently clamped (one stray `--slots 1` used to drag a five-slot
queue down to one for everyone), and a ticket left by an older `incoda` can
neither narrow the queue nor widen it. `--exclusive` asks for the queue
alone: it starts only once nothing ahead of it is holding or admitted,
nothing joins it while it waits or runs, and the jobs queued behind it wait
for it to leave. The jobs that arrived before it still take every free
slot: an exclusive request is a barrier at its turn, not a queue-wide
pause, which is what a timing-sensitive test needs. `--queue a,b` holds
several queues for one command, taken in sorted order so two such runs can
never deadlock each other.

**Config, not convention.** A queue can carry a description, require a
`--reason` on every run, or be closed with a message that names its
replacements. A closed key refuses every run, which is how a retired lane
stops silently serialising work nobody meant to put there.

**FIFO, really.** Ticket filenames encode arrival order, every participant
derives the order from the same directory listing, and a later arrival cannot
overtake an earlier one. Waiters poll instead of waiting on a signal, so
nothing can go stale; the cost is up to one poll interval (500 ms default) of
handoff latency.

**The kernel holds the lock.** Every participant holds an OS-level exclusive
lock on its ticket file for its whole lifetime: `flock` on Unix,
`LockFileEx` on Windows. The kernel releases it when the process ends for any
reason, including `SIGKILL` and power loss. Stale tickets are reaped by trying
to lock them; there is no pid file to lie.

**Machine-local and per-user, never per-directory.** The real callers are
several agent sessions, each in its own git worktree. `incoda run --queue
builds` contends for the same lane from any folder, worktree or drive letter.
State lives in one place per user (`%LOCALAPPDATA%\incoda` on Windows,
`~/Library/Application Support/incoda` on macOS, `$XDG_STATE_HOME/incoda` on
Linux) and nothing is ever resolved from the working directory.

## Fleet

Fleet is off until `incoda fleet enable` on that machine. When it is on, any
`run`, `status`, `queues`, `watch` or `peers` also keeps this instance's
listener up, so a machine that is doing work is a machine you can look at.
The listener binds loopback plus the machine's Tailscale addresses by
default; it never listens on a public interface unless `fleet bind` says so
explicitly.

```bash
incoda fleet enable           # opt in and start the listener
incoda fleet remote on        # accept run/kill from a controller (token still required)
incoda fleet token            # print this instance's token
incoda peers                  # LOCAL first, then REMOTE peers
incoda peers hermes           # hermes' queues, read-only
incoda run --on hermes --dir C:/wt/project --queue builds -- zig build
incoda kill --on hermes --queue builds --pid 4711 --reason "superseded"
```

**Discovery.** With Tailscale installed, `incoda peers` runs
`tailscale status --json`, keeps online peers, and probes each one's fleet
port. Peers found that way are read-only until a manual entry supplies a
token. Without Tailscale, only manual peers work; there is no second
discovery mechanism and no broadcast.

```bash
# the token never needs to be on the command line:
incoda fleet token | ssh hermes incoda fleet add ryzen9 100.105.249.52 --token -
# a literal token works and warns that it is in the shell history
incoda fleet add hermes 100.117.227.41 --token <hermes' token>
incoda fleet rm hermes
```

A manual entry wins the address when its name or host:port matches a
discovered peer, and dedupes to one row. Two instances on one host with
different ports stay two rows. One address is one peer: `fleet add` refuses a
second name for a host:port that is already configured (exit `120`, naming the
peer that holds it), and it refuses the names `local` and this machine's own
name, because `incoda peers local` is this machine's view. To rotate a token,
re-add the peer under its existing name; the entry is replaced, not doubled.

A token for a host that is neither loopback nor a Tailscale address draws a
warning: it crosses the network in plaintext HTTP on every request.

**Control is opt-in twice.** The target must have `remote control` on, and
the controller must hold the target's token. Tailnet membership alone never
authorizes a run or a kill; it authorizes reads. Everything crosses the
WireGuard path that Tailscale already provides, and the token is sent as a
bearer header, so do not point `fleet bind` at an untrusted plaintext LAN.

On Windows the first inbound connection needs a firewall rule for the fleet
port; Windows does not ask on behalf of a detached process. Add one for the
private profile (Tailscale's interface is Private):

```powershell
New-NetFirewallRule -DisplayName "incoda fleet" -Direction Inbound `
  -Protocol TCP -LocalPort 47811 -Profile Private -Action Allow
```

Discovery probes the default port on every online tailnet peer. A peer on a
different port is still reachable, but only through a manual entry with
`--port`. A peer that runs no incoda listener is not listed: only machines
that answer as incoda are peers.

**Remote jobs are ordinary local jobs.** The peer spawns its own `incoda
run --pty=false` with a detached process, so the job survives the server.
The peer's server starts the job with a clean `INCODA_*` environment, so a
server autostarted inside a held lane cannot make the remote job look nested,
and no tripwire manifest is trusted. The peer builds the job's command line
itself, so a flag with no field in the request would be dropped on the way:
`run --on` refuses `--pty`, `--quiet`, `--poll` and `--trust-tripwires` with
exit `120` rather than run a job that is not the one you described.
The controller records `{peer, job, pid, queue}` under
`<state>/fleet/dispatched.json`; `status` and `queues` then append a REMOTE
section, and `status --json` gains a `fleet` object. Output is captured in
`<state>/fleet/jobs/<job>.log` on the peer and read with `incoda peers
PEER --job JOB`. The capture is printed as the job wrote it, the same as
`incoda attach`: read output from jobs you trust, because escape sequences in
it reach your terminal. The metadata around it is escaped.

The peer's own run rules still apply. A remote run is accepted when the peer
accepts the request; an unlinked lane, a required `--reason`, a closed key or
a `--slots` disagreement refuses inside the peer's run, after the controller
has already been told the job started. The controller's `status` shows that
job as `refused` (the peer's run exited `120` without taking a lane), a job
that ran and exited non-zero as `failed`, and exit `0` as `finished`. A job
with no end record (the peer restarted, or an older peer) also reads
`finished`: the queue can no longer say otherwise.
`incoda peers PEER --job JOB` prints the peer's reason.

**Exit codes and files.** `<state>/fleet/config.json` holds the settings,
`<state>/fleet/token` the credential (0600), `server.json` the live
listener, `server.log` the detached server's log. A refused control exits
`133`, and so does a peer that answered with an error (a broken status
endpoint, a malformed result); an unreachable peer exits `134`. `fleet enable` exits `134` when no
listener could start, for example because another program holds the port; the
opt-in still stands and the next command retries once the port is free.
`fleet start` and `fleet stop` are
for scripts; ordinary commands start the server themselves when fleet is
enabled. `fleet stop` says when nothing of this instance was listening rather
than claiming a stop. Replacing `<state>/fleet/token` revokes the old token at
once, with no restart; emptying the file refuses every token.

**A start that would leave this machine unreachable is refused.** The listener
binds loopback plus the machine's Tailscale addresses, so a server that came up
on loopback alone would be up and invisible: `fleet status` would report it
running and no peer could reach it. When Tailscale is installed but not
answering, answers with no address for this machine (logged out, stopped, not
up yet), or none of its addresses can be bound, the start fails instead, with
the reason and the way out. Two cases are not failures: Tailscale not
installed means loopback only, because fleet never requires it, and an explicit
`fleet bind` is never second-guessed. `fleet start` exits `134` on a refused
start, as on any other it could not make. The commands that start the listener
as a side effect give the start up to ten seconds and then go on: a fleet
problem can delay an ordinary command by that much, never stop it. When the
start fails in that time the command prints the reason on stderr; when it is
still pending the command prints only that the wait ran out, and the start
carries on in the background until `fleet start` reports its outcome. A failed
start is remembered for two minutes so later commands do not each wait out the
startup timeout, and it carries the remedy that fits its cause.

On Windows the server outlives the session that started it. A start from
inside a job that forbids breaking away (an OpenSSH session, a scheduled task,
an agent shell) is handed to the Task Scheduler, which starts it outside that
job. The server removes the task and the batch file it was started from. A
later start removes whatever an interrupted one left behind, unless that
residue is under two minutes old: the scheduler may still be about to run it,
and deleting a start in flight is what kept slow machines from ever starting.

The first command that starts the listener says so on stderr, naming its
addresses and `incoda fleet stop`. The listener then stays up, on the
Tailscale interface too, until `fleet stop` or `fleet disable`; a read-only
`status` is enough to have started it.

The watch screen switches instances with `p`: the local overview keeps its
`LOCAL` badge, a peer screen carries a `REMOTE` badge, the peer name and its
address, and its kill and pty doors are closed with a visible reason.
`incoda watch --peer hermes` starts on that peer. It is a screen source: with
`--once`, `--plain` or a piped output `watch` refuses `--peer` with exit
`120` and points at `incoda peers NAME`, and an unknown name is refused
rather than silently showing this machine.

## PATH tripwires

PATH shims are best effort. They are reached only by a POSIX-style `PATH`
resolver. Native `CreateProcess` search (including `PATHEXT`), `cmd.exe` and
PowerShell builtins, and library calls do not use that resolver, so they never
reach a shim. In this environment `type -t mkdir` and `type -t ls` both print
`builtin`, because the shell implements the applet itself. Use the
[root guard](#root-guard) for drive-root detection; removal is yours.

A repository can declare shims in `.incoda-tripwires.toml` at its root. They
are for external commands that must not do one specific thing, such as an
external `mkdir` invoked by name.

**The manifest is executable repository content.** A `body` becomes a script
on the child's `PATH`; a `path` copies a repository file there,
and a shim runs whenever a child resolves its name. A repository you do not
control can use the manifest to run code under the name of a command your
child calls. `incoda run` therefore ignores the manifest unless the run opts
in:

- `--trust-tripwires` trusts the manifest for that one run.
- `INCODA_TRUST_TRIPWIRES=1` in the environment does the same for every run
  started with it. `--trust-tripwires=false` overrides the environment.

Without an opt-in a manifest at the root is not opened, and `run` prints one
stderr line naming the flag. With an opt-in it reads the manifest before it
takes a lane. A malformed manifest refuses the run with exit `120`: a
tripwire that silently disappears is worse than a refusal.

```toml
[[shim]]
name = "mkdir"                 # the executable name on PATH
os = ["windows"]               # GOOS values, or "unix"; omitted means all
path = "tripwires/mkdir.sh"    # repo-relative script; or body = "..."
allow = []                     # names exempt from the tmp/single-letter rule
exec = "/usr/bin/mkdir"        # the real command the shim hands off to
```

`path` and `body` are alternatives; a `path` must resolve inside the
repository. `exec` may be empty, or must be an absolute path in POSIX form
(`/usr/bin/mkdir`, the form Git Bash uses) or Windows drive form
(`C:\...`); a relative value is refused when the manifest is parsed. `os`
entries are GOOS names or `unix`; omitting `os` applies the shim on every
platform.

A name is one path component of letters, digits, `_` and `-`. A dot anywhere
in a name is refused by that rule. On Windows, two names that differ only in
case are refused, because both would write the same file. The parser
accepts `[[shim]]` as the exact table line and double-quoted strings with the
TOML escapes `\b \t \n \f \r \" \\ \uXXXX \UXXXXXXXX`. It refuses `\xNN`,
octal, `\a`, `\v` and multiline values. String arrays are single-line, and `#`
starts a comment.

The repository root is the nearest ancestor of the working directory with a
`.git` entry. Outside a repository it is the working directory. A manifest
below the root is not read. The manifest itself must be a regular file inside
that root: a symlink is refused rather than followed, and so is a resolved
path outside the root.

When at least one entry applies to the current platform, `run` creates a
private directory under the system temporary directory, writes each shim
there with mode `0755`, and writes two companion files beside it:
`NAME.allow` (one allowlist name per line) and `NAME.exec` (the hand-off
target).

`run` prepends that directory to the child's `PATH` after the lane
environment is built. Duplicate `PATH` entries are collapsed to one entry
holding the last value before the directory is prepended, matching the value
`os/exec` gives the child. The directory is removed on every return and on a
panic in `cmdRun`'s goroutine, but not on `TerminateProcess` or a hard kill. A
child that outlives the run keeps a `PATH` whose first entry has been
deleted. When no manifest is opted in, or when no entry matches the
platform, nothing is created and the child gets exactly the environment it
got before.

The shim decides what to do with `NAME.allow` and `NAME.exec`; `incoda` only
supplies the data. A shim exits non-zero itself when it trips; `incoda` passes
that code through like any other child status. `deblasis/infra` keeps this
machinery available for names an external command actually resolves, and uses
the root guard below for drive-root pollution.

This is not process-creation interception. A shim is reached only when a
child of the run resolves the command through a POSIX-style `PATH` resolver.
The following never reach the shim:

- an absolute path or a path with a directory component, such as
  `/usr/bin/mkdir` or `C:\Program Files\Git\usr\bin\mkdir.exe`;
- a child started by native `CreateProcess` search (including `PATHEXT`), or
  any library call that does not resolve an executable through `PATH`;
- a `.exe` name is refused when the manifest is parsed: the name rule has no
  dot, so a `.exe` shim cannot be declared and no `.exe` copy is
  materialised. A script reached through an `.exe` name fails to start
  (`bad interpreter`, exit `126`) or, through `PATH`, is not found or
  resolves to the real binary later;
- `cmd.exe` and PowerShell builtins (`mkdir`, `md`, `New-Item`), which do not
  search `PATH`;
- the command on the run's own line: `incoda run --queue build -- mkdir ...`
  resolves `mkdir` from incoda's environment before the shim directory is
  added, so incoda starts the real binary. A script or another child started
  by the run resolves through the injected `PATH`;
- a child that outlives the run: the shim directory is deleted when `run`
  returns, so commands it starts later do not find the shim.

## Root guard

The root guard is the detection point for directories created directly under
a Windows drive root. It looks at the file system after a run instead of at
`PATH`, so it sees a shell builtin, a library call and a native tool alike.
It is inert on every other platform, and it never deletes anything. Removing
an entry is the operator's decision.

The table lives in the same `.incoda-tripwires.toml`, is covered by the same
trust opt-in, and is ignored with the rest of an untrusted manifest:

```toml
[root_guard]
enabled = true        # default false
allow = []            # names permitted as direct children of a drive root
```

Unknown keys are refused, as they are for `[[shim]]`, and a malformed
manifest refuses the run with exit `120`. `mode` is not a key; the guard
only reports.

When the table is enabled and the manifest is trusted, `incoda run`
snapshots the direct children of every fixed drive root, except subst
mappings and volumes whose device name cannot be identified or read, before
it takes a lane, then compares the names after the command returns. The window starts
before lane acquisition, so a `--wait` queue period is included. A name that
was not in the snapshot and is not in `allow` is reported as one stderr line.
Snapshot names are folded for case, so a case-only rename is not a stray.
Report mode changes nothing and the run keeps its own exit code.

A root attached after the snapshot is named once and not watched. A root that
cannot be read is named at the snapshot if it cannot be read then, and again
at check if it became unreadable. A fixed drive whose volume cannot be
identified is named and not watched. None of these failures stops the run.

`incoda root-strays [--json]` lists the direct children of the fixed roots
whose name is a single ASCII letter or one of `tmp`, `mnt`, `home`, `usr`,
`var`, `opt`, `etc`, `proc`, `dev`, `sys`, with size, file count and newest
file time. It is read-only: removal is yours. A tree larger than 100,000
entries is listed as truncated; an entry that cannot be measured is named as
a warning. The cap counts files and directories, so `files=` can be below
100,000 on a truncated entry. `--json` emits
`{"candidates": [...], "warnings": [...]}`. The command ignores
`[root_guard].allow`; allow applies to `run` only. If no root can be read it
exits 122.

### What it does not catch

- A new name only. Writes into a name present at the snapshot, such as an
  existing `C:\tmp`, are invisible.
- A name created and removed again inside the window.
- A pre-existing directory renamed or moved onto a root. The name is new, so
  `run` reports it.
- A case-only rename. Snapshot and allow names are folded.
- A drive attached after the snapshot. It is warned about, not watched.
- A process that escapes the job and writes after `Check`, and a hard-killed
  run, which reaches no `Check`.
- Removable and remote drives. They are excluded from the roots.
- `root-strays` does not consult `[root_guard].allow`.

The `mkdir` shim in `deblasis/infra` was removed when this guard landed: the
shell builtin and the library calls that produced `D:/tmp`, `D:/c` and
`D:/usr` never resolved `mkdir` through `PATH`, so the shim could not fire
for them.

## Commands

| Command | What it does |
|---|---|
| `incoda run --queue KEY[,KEY...] [--pool P,P] [--slots N] [--exclusive] [--max-cpu PCT] [--idle-for DUR] [--max-run DUR] [--stall DUR] [--wait DUR] [--reason TEXT] [--owner WHO] [--pty=false] [--trust-tripwires] -- <cmd...>` | Acquire a slot on every key named, run the command, release on every exit path. `--pool` takes a subset of the key's linked pools for this run only. `--wait` takes a Go duration (`30m`) or bare seconds (`1800`); `0` fails fast, negative waits forever, default `30m`, and one budget covers the whole list. `--owner` (or `INCODA_OWNER`) names the session or worktree that queued the job. `--pty`/`--pty=false` choose console or pipes per job; on Windows the default is a pseudo-console (see [PTY jobs](#pty-jobs)). `--trust-tripwires` opts this run in to the repository's [PATH tripwires](#path-tripwires); without it the manifest is not read. A gated run starts only after whole-machine CPU% stays below `PCT` for `DUR` (advisory, shares `--wait`, exit `121` on expiry; runs without the flags bypass the gate). `--max-run DUR` kills the job once it has held the lane for `DUR`, and `--stall DUR` kills it when its whole process tree has used no CPU time for `DUR` (see [Run limits](#run-limits)). |
| `incoda run --on PEER --dir DIR [run flags] -- <cmd...>` | Dispatch the same run to a discovered instance. The peer's ticket is the job; this machine records the dispatch so `status` and `queues` keep naming it. Remote jobs run with `--pty=false` and their merged output is kept on the peer. Needs the peer's token and `remote control` enabled there. |
| `incoda peers [NAME] [--json] [--job ID]` | The fleet as this instance sees it: `LOCAL` first, then every reachable peer as `REMOTE` with its address, version, control state and whether it can be controlled. `NAME` opens that peer's queues read-only; `--job ID` prints a fleet-dispatched job's captured output. |
| `incoda fleet status \| enable \| disable \| remote on\|off \| discovery on\|off \| port N \| bind ADDR[,ADDR] [--clear] \| add NAME HOST[:PORT] [--token TOKEN] \| rm NAME \| token \| start \| stop` | This instance's fleet settings and listener. `enable` writes the opt-in and starts the server; `remote on` allows inbound control (a token is still required); `token` prints the credential a controller must copy. `bind` without `--clear` replaces the default loopback+Tailscale listener list; `0.0.0.0`/`::` is accepted only there. |
| `incoda config KEY [--slots N] [--description TEXT] [--require-reason] [--close MSG \| --open] [--pool P,P [--replace] \| --add-pool P,P \| --remove-pool P,P \| --unlink] [--quiet-machine[=false]] [--max-run DUR] [--stall DUR] [--wait DUR]` | Show or set a queue's standing configuration: default slots, a description for `status` and `watch`, whether a run must carry `--reason`, a closing message that refuses every run, the link to the machine-wide pools the key's jobs take, and the default `--max-run` and `--stall` its runs take (`0` clears one). |
| `incoda status [--queue KEY] [--all] [--json]` | Holders and waiters in arrival order, with pid, elapsed time, command, working directory and reason. A `🖥️` marks every pty-mode job; a job's own OSC 7501 status badges that mark with its state as a glyph and its progress (`🖥️ 🔄 40%`), its message ending the line — except `done`, which is believed only once the run's process is gone. A holder that asked for the queue alone and whose ticket is readable shows `(exclusive)`, and `--json` carries `exclusive_holder: true` for that queue; the field is absent when false, and `effective_slots` is still the queue's width. A ticket whose payload cannot be read is listed under `holders` with `holding: false` and its `payload_error`, printed as `UNREADABLE` and counted against the lane without a started slot; the header counts started holders and names unreadable tickets next to the fraction. `--json` is a stable, versioned schema for scripts. |
| `incoda watch [--queue KEY] [--peer NAME] [--interval 2s] [--once \| --plain]` | The live screen. With no key, an overview of every queue: state, holders, waiters, oldest wait, what each guards, and the memory gauge; click or enter opens a queue, `k` kills the selected job after asking for a reason, `K` forces. Pty jobs carry a `🖥️`; `enter` on one streams its captured output live in a fixed window (scroll with the arrows, PgUp/PgDn and Home; End follows the tail), ends by itself when the job does and shows the exit code it recorded — viewing is open to everyone. Mouse: click to select, double-click to open, wheel to move. `--queue` opens one queue directly. `p` opens a list of the local instance and every discovered peer: arrows move, `enter` switches, `esc` stays. A remote screen says `REMOTE`, names the peer and its address, and is read-only. `o` opens the fleet view: one row per node with its memory, swap, CPU usage and pools; `enter` opens that node, `o` or `esc` returns. On a pipe, or with `--once` or `--plain`, it repaints the plain `status` text instead. |
| `incoda queues` | Every queue with state on this machine, and whether it is busy. A holder that asked for the queue alone and whose ticket is readable is marked `(exclusive)`; an unreadable payload cannot carry the bit. Unreadable tickets are counted against the lane and named next to the fraction; the counts are counts, and `status` is where the barrier and its waiters are visible. |
| `incoda kill --queue KEY --pid N --reason TEXT [--wait 5s] [--force]` | Ask a holder or waiter to stop. Its own `incoda` notices within a poll, prints who killed it and why on its stderr, takes its job tree down and exits `124`. `--force` terminates a participant that does not answer. |
| `incoda attach --queue KEY --pid N` | Stream a pty job's output live, from its start, read-only, until the job's run process is gone. Viewing is open to everyone; typing at the job is `answer`'s business and stays owner-gated. |
| `incoda answer --queue KEY --pid N --text TEXT [--owner WHO] [--raw] [--wait 10s]` | Type a reply at a pty job that reported itself `blocked` over OSC 7501 (kind `question`, `permission` or `auth`): the text is delivered to the job's console input, echo-free, and a carriage return completes it unless `--raw`. Only the job's own owner may answer, and only while the job's own record says blocked — the run enforces both against the live ticket and refuses with a named reason. Delivered exits `0`, a refusal `120`, an answer no run took in time `126`. The job's log never shows what was typed. |
| `incoda force-release --queue KEY [--live]` | Delete a queue's tickets. Refuses while live participants exist unless `--live`. You almost never need this. |
| `incoda pool add NAME [--slots N] [--description TEXT] [--wait DUR]` | Register one new machine-wide pool and say what changed. Takes `machine.lock`, writes `machine.json` by temp file and rename, and touches no other pool or lane (the generation counter goes up by one). Refuses a name that is invalid or already a pool (`pool-exists`, exit `120`), and a lane of that name that links pools or has a live job (`kind-busy`). `--slots` and `--description` set the pool's `config.json` first, so a crash in between leaves a plain lane and the same command can be rerun. Logs `event=pool-add` to the pool's `lane.log`. |
| `incoda root-strays [--json]` | List (read-only) direct children of the fixed drive roots whose name is a single ASCII letter or `tmp`, `mnt`, `home`, `usr`, `var`, `opt`, `etc`, `proc`, `dev` or `sys`, with size, file count and newest file time. It never removes anything. |
| `incoda doctor [--rebuild-registry POOL,POOL... [--wait DUR]]` | State directory, `INCODA_DIR` warning, writability, and a real locking probe that fails loudly on filesystems that do not enforce locks. `--rebuild-registry` rewrites the machine registry after one was lost or damaged, holding every lane still while it checks. |

`run` passes the child's own exit code through unchanged. Lane-level failures
use a separate band, documented and stable: `120` usage, `121` wait elapsed
while still queued or waiting for idle,
`122` state unusable, `123` spawn failure, `124` killed through the lane,
`125` a kill that was not acknowledged, `126` an answer no run took in
time, `130` interrupted while queueing, `131` the job was ended by
`--max-run`, `132` the job was ended by `--stall`, `133` the fleet peer
refused control (disabled, missing or wrong token), `134` the fleet peer
did not answer. The two limit codes sit
above the others so a caller can tell "stopped by the limit" from "failed"
(the child's own code) and from "killed by a person" (`124`); as with every
code above 124, a child that exits with the same number by itself cannot be
told apart, so a script that must be sure reads the `limit=` field on the
release line in `lane.log`.

### Run limits

A job that wedges keeps its slot until someone notices, and everything queued
behind it waits. Two limits release it:

```
incoda run --queue builds --max-run 90m --stall 20m -- zig build
incoda config builds --max-run 90m --stall 20m   # the lane's default for every run
```

- `--max-run DUR` kills the job once the command has been running for `DUR`.
  The clock starts when the command starts, so time spent queued, or waiting
  for an idle machine under `--max-cpu`, is not counted.
- `--stall DUR` kills the job when its process tree has used no CPU time for
  `DUR`; any CPU use inside the tree restarts the window. What counts as the
  tree: on Windows, every process that runs in the job, exited ones included
  (the Job Object's accounting); on Linux and macOS, the command, its live
  descendants and the members of its process group, read from the process
  list at each sample, so a process that has exited takes its CPU time with
  it, and one that starts and ends between two samples is not seen.

**What `--stall` cannot see.** CPU used outside the tree is invisible: a build
server or daemon that was already running and does the real work for the job,
or a descendant that detached from the tree. A job in a long wait for disk,
network or input, or one waiting for a person to `incoda answer`, uses no CPU
and reads as idle, so it can be killed. Set `--stall` above the longest such
wait, or `--stall 0` for a job that waits on people. A `--stall` under 30
seconds draws a warning, one under a second is refused, and a bare number is
seconds (`--stall 20` is twenty seconds, not twenty minutes).

`--stall` is armed only after incoda has seen the CPU counter rise: it starts a
short process that spins and requires the reading to move. A counter that never
moves would make every job look idle, so on a platform whose counter fails that
check, or has no reader, the run says so on stderr and in `lane.log`
(`event=limit-unavailable`) and goes on without the limit. The same warning is
given if the reading is lost while the job runs; it never kills on a reading it
could not take. The check costs a fraction of a second per run that uses
`--stall`.

`DUR` is a Go duration (`90m`) or bare seconds (`5400`). A flag given on `run`
beats the lane's default, and `--max-run 0` or `--stall 0` turns the default
off for that run. When a run holds several lanes without a flag, the tightest
non-zero default among them applies. A default that is not a duration (a hand
edit of `config.json`) is reported and ignored; `incoda config KEY --max-run 0`
clears it.

The defaults appear in `status --json` as `max_run` and `stall` in each queue's
`config` object, as Go duration strings (`"1h30m0s"`), and are absent when
unset. A lane that carries a default is stamped with config schema 3, so an
older incoda refuses it (exit `122`, "written by a newer incoda") rather than
running it without the limit; clearing both returns the lane to schema 2.

A limit takes the job down the way `incoda kill` does: the run ends the job
tree (on Unix, the process group and every live descendant, repeated until none
is left; a descendant already adopted by init is out of reach and survives),
prints on stderr which limit fired and why, releases the lane, and exits
`131` for `--max-run` or `132` for `--stall`. The `event=kill` line and the
`event=release` line in `lane.log` both carry `limit=max-run` or
`limit=stall`, so the cost of wedged jobs can be read without the job's output.

A nested `run` on a lane its parent already holds has no ticket of its own:
the lane's defaults belong to the parent, which enforces them against the
whole tree. Only a limit the nested run was given by flag applies, to its own
child and that child's descendants, and it exits with the limit's code, which
the parent sees as the child's ordinary exit status. On Windows a job that
exits with status 0 on its own is never reported as limited, whatever the
timer did at the same instant: the Job Object path is where that is proven. On
Unix a max-run kill landing inside the child's exit window can convert an
exiting child into a signal death and report `131`, a known residual tracked
in #35, next to the stall-counter deferral above.

Output is colored on a terminal and plain everywhere else. The standard
opt-outs work: `--no-color`, or `NO_COLOR` set to any non-empty value, and
color never reaches `--json` or a pipe. `CLICOLOR_FORCE=1` turns it back on
for `| less -R` and its cousins.

Signals are forwarded to the child. On Windows the child runs inside a Job
Object with kill-on-close, so a `SIGKILL` of `incoda` still takes the whole
build tree with it. On Unix the child gets its own process group; a hard kill
of `incoda` can orphan it (see [limits](#known-limits)).

### PTY jobs

On Windows a run starts its job inside a pseudo-console (ConPTY) by default,
and `--pty=false` is the per-job opt-out back to pipes. The job sees a real
TTY, so it may color its output, draw progress bars, or wait on a prompt
where the pipe path would have failed fast; if a job behaves differently
under a TTY, keep that job on `--pty=false`. Bytes are never interpreted on
the way through: escape and OSC sequences reach the output exactly as the
job wrote them. On other systems jobs run on pipes, and an explicit `--pty`
is refused with exit `120`.

Every byte the job writes still reaches the run's own stdout, and is also
teed to one job file per lane the run holds (`jobs/TICKET.out` under each;
`--queue a,b` holds two lanes, so the same bytes land in two files), capped
at 16 MiB with an in-band truncation marker, and the newest 10 files are
kept per lane. A nested run that passes through on a key its parent already
holds has no ticket of its own and writes no job file: its bytes reach its
stdout only, and there is nothing to attach to.

ConPTY wraps the stream itself: the capture carries conhost's own prologue
and epilogue (mode-set sequences such as `?9001h` and `?1004h`, a screen
clear, and a title sequence naming the job executable's path) around
whatever the job wrote. They pass through un-mangled like every other byte,
so an attach opens with a screen clear and a title it did not write; that
is conhost, not the job.

`incoda attach --queue KEY --pid N` streams that file live from the start:
useful when the run belongs to one terminal and a second one wants to watch.
The same stream is built into `incoda watch`: pty jobs are marked `🖥️`, and
pressing enter on one shows the capture inside the watch screen, open to
everyone who can see the queue. The capture is a window of fixed height:
each line is clipped to the width, `↑`/`↓` (or `k`/`j`), `PgUp`/`PgDn` and
`Home` read back through the newest 2,000 lines, and `End` follows the tail
again; new output does not slide a scrolled window.

The run records the code it is about to exit with beside the capture
(`jobs/TICKET.exit`, swept with its file) on its way out, before the tickets
are released: the job's own code, or the named failure that ended it (`124`
for a kill, `131`/`132` for a limit). Both `attach` and the watch capture
give the sidecar a moment and then say how the job ended (`job ended; exit
code 3`); a run from before the sidecar existed simply ends without a code.

![incoda watch: enter on the 🖥️-marked pty job opens its captured output live, read-only; esc returns to the queue](docs/img/watch-pty.gif)

Attach is read-only and open to everyone, and ends by itself when the job's
run process is gone. Typing at the job is a different door (`incoda answer`),
and only the owner's key opens it. What it prints is the raw captured stream, so attach only to jobs you
know: the bytes are whatever the job wrote, and a job you did not start can
write anything a terminal will render. Kill semantics are unchanged: the job
sits in the same Job Object, and the pseudo-console dies with the run on a
kill, a force-kill and process death.

**Nested runs on a held key pass through.** `run` exports `INCODA_HELD` to
its child, listing the keys it holds. A nested `incoda run` on one of those
keys runs at once inside the parent's lane instead of queueing behind it,
which is what lets a build recipe take its own lane while an agent wraps the
whole recipe in `run` from outside. A nested run on a *different* key queues
as usual.

**Every job leaves its cost in `lane.log`.** The release line records the
peak memory and CPU time of the job tree (`peak_mem=3.2 GB cpu=4m12s`), from
the Job Object on Windows and from `rusage` on Unix, and a dead holder's
ticket is logged as `reaped` when the next scan deletes it. The point is to
size a queue from evidence: whether `--slots 2` fits is a question this log
can answer.

**Every lifecycle line carries where and why.** Enqueue, acquire and release
each append `dir=` (the directory the run was launched from, quoted when it
contains a space), plus `reason=` and `owner=` when set (`%q`-quoted, so free
text with spaces survives); the release line adds `dur=`, the wall time from
enqueue to release, wait included. The log is the machine history of what ran
where: after the fact it can answer "what was building in this directory last
week" and "whose job pinned the lane for 33 minutes", questions the ticket
answers only while it lives. The fields are additive per line, so a log
mixing old and new entries parses alike.

## The watch screen

`incoda watch` on a terminal is an overview of the machine: one row per
queue with its state (`FREE`, `1/2 HELD`, `EXCLUSIVE`, `CLOSED`), who holds
it, how many wait and for how long, and the description from its config;
above it the memory gauge, below it the selected queue's holders. Enter
opens a queue: holders and waiters with pid, owner, reason, command and
directory, then the recent events. `k` on a row asks for a reason and kills
the job through the lane, the same request `incoda kill` leaves; `K` forces
a participant that does not answer. Every kill is logged with who and why,
and the killed job's owner reads the reason on their own stderr.

It is built on [Bubble Tea](https://github.com/charmbracelet/bubbletea),
adapts to light and dark terminals, honours `NO_COLOR`, and supports the
mouse: click to select a row, double-click a queue to open it, scroll wheel
to move selection.

On a terminal shorter than the list, the overview and queue views scroll
just enough to keep the selected row visible, and a click lands only on a row
that is actually painted. A kill prompt taller than the view drops its border
rather than push the reason field off screen.

### OSC 7501 status in watch

Programs that report what they are doing over the OSC 7501 program-status
protocol (`ESC ] 7501 ; state=working:id=build:progress=40:msg=<base64> BEL`)
show it in `watch` and plain `status` beside the job's `🖥️` mark: the state
as a glyph (🔄 working, ✅ done, ❌ error, 🛑 blocked, 💤 idle) with its
progress beside it when the job reported one (`🖥️ 🔄 40%`), and the record's
message at the end of the line, colored by state (working in the accent,
done green, error red, blocked yellow, idle dim). A `done` report is
believed only once the run's process is gone: while the pid lives, a done
record claims nothing (the mark stays alone), because a sub-task inside
the job — a step, an inner build — can finish while the job itself goes
on. Two parts make that work, and both need `--pty`:

- A job under `incoda run --pty` that asks its terminal whether OSC 7501 is
  supported (`ESC ] 7501 ; ? BEL`) gets the support reply on its console
  input, ending with the terminator its query used (Windows only, like pty
  mode). The reply is delivered with the console's echo off, so it never
  appears in the job's own output whatever mode its console is in — a job
  reading a cooked line (`readline`, `input()`, any `fgets`) gets the reply
  as input, not as echo in its log. A query flood is answered at a bounded
  rate (at most one reply per 100 ms, one reply owed per query up to a small
  bound), so a program that spews queries cannot grow the host without
  limit; what a job never reads is dropped, the silence of a terminal that
  did not answer.
- Every renderer shows the record with the fewest `id` path segments (the
  latest on a tie), so a build's own record speaks for it, not its steps,
  however much output follows it: `watch` (TUI and `--plain` alike) follows
  each held or running pty job's log, reading only the bytes appended since
  its last look, and a one-shot `status` reads the log whole, once. A log
  that stopped recording — it hit its size cap, its writer failed, or the
  run's output was cut — shows no status: the last record in it may be
  stale, and only the runner's own note saying so counts, not a line the
  job printed. The status carries text the job wrote, and like the capture
  view it is open to anyone watching. `status --json` carries the record
  too, as an additive `program_status` object on the pty participant
  (schema stays 1, fields are only ever added), for every caller alike:
  state, kind, progress, app, id, title and msg.

  A job that reports `state=blocked` with a kind (`question`,
  `permission`, `auth`) can be answered: `incoda answer --queue KEY --pid
  N --text TEXT` types the owner's reply at the job's console input —
  echo-free, never reaching the job's log — which is the loop an agent
  driving the queue closes with `status --json` and a shell, and a human
  closes from anywhere the lane is visible.

A chatty reporter cannot flood the lane with reports either: on a pty, one
id's reports pass the drain at most once per 200 ms, and a report arriving
inside that window replaces the one waiting in it (a later report for an id
always supersedes an earlier one), so the newest is what goes out when the
window closes and the run's stdout and every capture stay readable however
many processes report at once. Past 64 distinct ids reporting in one run the
extra ids share a single window between them, so the stream stays bounded
whatever the crowd. Everything else in the stream, and a report paced slower
than the window, passes through unchanged.

In the plain text renderer the accent family has only ANSI yellow, so
`working` is yellow there and amber in the TUI — the same hue, two palettes.

A job on plain pipes emits nothing, so it has no status; that is by design.
A job with no records shows the line it always did.

## Install

macOS (Homebrew):

```bash
brew install deblasis/tap/incoda
```

Windows (Scoop):

```powershell
scoop bucket add deblasis https://github.com/deblasis/scoop-bucket
scoop install deblasis/incoda
```

macOS and Linux (install script):

```bash
curl -fsSL https://raw.githubusercontent.com/deblasis/incoda/main/install.sh | sh
```

Windows (PowerShell install script):

```powershell
irm https://raw.githubusercontent.com/deblasis/incoda/main/install.ps1 | iex
```

The scripts detect OS and architecture, download the matching release asset,
verify its SHA-256 against `SHA256SUMS`, and install to `~/.local/bin` or
`%LOCALAPPDATA%\Programs\incoda`. They refuse to install anything they could
not verify.

Or with Go 1.27+:

```bash
go install github.com/deblasis/incoda@latest
```

Prebuilt binaries for `windows/amd64`, `windows/arm64`, `darwin/arm64`,
`darwin/amd64`, `linux/amd64` and `linux/arm64` are on the
[Releases page](https://github.com/deblasis/incoda/releases).

## Using it with AI agents

The tool works by convention: it binds only what is routed through it. That is
a feature, not a gap, but it means agents have to be told. `AGENT-RULE.md` is a
copy-pasteable rule block for a machine's `~/.claude/CLAUDE.md` or a
repository's `AGENTS.md` that tells every agent session: these command classes
run under the lane, use this key, never bypass it. One paragraph, and a dozen
parallel sessions stop stepping on each other.

## Scope and non-goals

**It serialises. It does not make an oversized single job fit.** If one job
alone drives the machine into swap or an OOM kill, that job is too big for that
machine, and no amount of queueing fixes it. `status` shows a memory readout so
you can see this happening; it is a gauge, not a governor.

**It is advisory. It binds only what is routed through it.** There is no
process-creation interception and there deliberately is none. This works by
convention, which is why `AGENT-RULE.md` exists.

**When the lane makes you wait, that is the tool working.** If the wait is
long, surface it. Do not bypass it.

Not planned: cross-machine coordination (use a real queue or CI for that),
memory limits or cgroups, per-project state directories, distributed locks.

## Known limits

- **Machine-local and per-user.** Two machines, or two OS users on one machine,
  never serialise each other. State must be on a local filesystem; `doctor`
  fails loudly on network mounts that do not enforce locks.
- **Unix process trees survive a hard kill of `incoda`.** The process group
  covers signalled exits; only Windows gets the kill-on-close guarantee.
- **A configured queue refuses a disagreeing `--slots`; an unconfigured one
  settles disagreements on the minimum.** A participant already running is
  never revoked, and that includes the moment an `--exclusive` run arrives: it
  waits for the queue to drain rather than evicting anyone.
- **A multi-key run holds its first keys while it waits for the rest.** That
  is what makes it deadlock-free, and it also means a job on `a,b` can keep
  `a` busy while it queues on `b`. Use lists for jobs that need everything
  they name, not as a convenience.
- **A nested run can acquire out of order.** A recipe under a held `b` that
  takes `a` inside is the one shape the sorted-order argument does not cover;
  `run` warns about it. Name both keys at the top instead.
- **The memory readout is not uniform.** macOS reports total and swap but not
  available physical memory, because that needs cgo and this binary stays pure
  Go. It says "unavailable" instead of printing a confident zero.
- **Polling costs up to one interval of handoff latency**, and `lane.log`
  grows without bound (slowly; a few lines per run).

## Design

The full rationale (locking protocol, the registry-lock window, ordering
guarantees and their caveats, platform process-tree behaviour, state directory
resolution) is in [`docs/DESIGN.md`](docs/DESIGN.md).

## License

[MIT](LICENSE)
