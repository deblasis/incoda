package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/fleet"
	"github.com/deblasis/incoda/internal/lane"
)

// cmdFleet edits this instance's fleet settings and controls the local
// listener. It deliberately does not touch the lane layout: fleet is a
// separate file under the state directory, so a peer can run a newer incoda
// without a migration.
const fleetUsage = `usage: incoda fleet status | enable | disable | remote on|off | discovery on|off
       incoda fleet port N | bind ADDR[,ADDR] [--clear]
       incoda fleet add NAME HOST[:PORT] [--token TOKEN] | rm NAME | token
       incoda fleet start | stop

fleet is off until enable. enable starts a per-user listener on loopback and
the machine's Tailscale addresses. remote on accepts run/kill from a controller
that holds this instance's token (incoda fleet token). bind replaces the
listener list; 0.0.0.0/:: is accepted only there.
`

func cmdFleet(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usagef("fleet needs a subcommand: status, enable, disable, remote, discovery, port, bind, add, rm, token, start, stop")
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, fleetUsage)
		return nil
	}
	sub, rest := args[0], args[1:]
	dir, err := lane.StateDir()
	if err != nil {
		return exitWith(ExitState, "cannot resolve state directory: %v", err)
	}
	// Parsed without the cross-entry rules so `status` and `rm` can run on a
	// config that breaks one; every other subcommand validates before it
	// writes, and SaveConfig validates again.
	cfg, err := fleet.ReadConfig(dir)
	if err != nil {
		return exitWith(ExitState, "%v", err)
	}
	// The launcher waits up to 90s for a scheduler start (the worst measured
	// start took 66.4s on this machine); this context must outlive that wait,
	// or it cancels it and reports a timeout while the server is still coming
	// up. A direct start answers in well under a second either way.
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	switch sub {
	case "status":
		if err := cfg.ValidateWithSelf(fleet.PeerName()); err != nil {
			fmt.Fprintf(stdout, "config needs repair (incoda fleet rm NAME): %v\n", err)
		}
		return fleetStatus(ctx, dir, cfg, stdout)
	case "enable", "disable":
		cfg.SetEnabled(sub == "enable")
		if err := fleet.SaveConfig(dir, cfg); err != nil {
			return exitWith(ExitState, "%v", err)
		}
		fmt.Fprintf(stdout, "fleet: %s\n", onOff(cfg.Enabled, "enabled", "disabled"))
		if cfg.Enabled {
			// An explicit enable is a retry, not a background command: do
			// not let a remembered start failure hold it off.
			fleet.ClearStartFailure(dir)
			st, err := fleetEnsure(ctx, dir, incodaVersion())
			if err != nil {
				// The opt-in above stands: the next command retries once the
				// port is free. But this command's whole purpose was to start
				// the listener, so it must not exit 0 when none did.
				fmt.Fprintf(stderr, "fleet: server did not start: %v\n", err)
				return &exitCode{code: ExitPeerUnreachable}
			}
			fmt.Fprintf(stdout, "fleet: listening on %s\n", strings.Join(st.Addrs, ", "))
		} else {
			stopped, err := fleet.StopServer(ctx, dir)
			switch {
			case err != nil:
				fmt.Fprintf(stderr, "fleet: server did not stop: %v\n", err)
			case !stopped:
				fmt.Fprintln(stderr, "fleet: no server of this instance was listening")
			}
		}
		return nil
	case "remote":
		if len(rest) != 1 || (rest[0] != "on" && rest[0] != "off") {
			return usagef("fleet remote needs on or off")
		}
		cfg.RemoteControl = rest[0] == "on"
		if err := fleet.SaveConfig(dir, cfg); err != nil {
			return exitWith(ExitState, "%v", err)
		}
		fmt.Fprintf(stdout, "remote control: %s\n", onOff(cfg.RemoteControl, "on", "off"))
		if cfg.RemoteControl {
			fmt.Fprintln(stdout, "peers still need this instance's token (incoda fleet token) to send work here.")
		}
		return nil
	case "discovery":
		if len(rest) != 1 || (rest[0] != "on" && rest[0] != "off") {
			return usagef("fleet discovery needs on or off")
		}
		cfg.SetDiscovery(rest[0] == "on")
		if err := fleet.SaveConfig(dir, cfg); err != nil {
			return exitWith(ExitState, "%v", err)
		}
		fmt.Fprintf(stdout, "tailscale discovery: %s\n", onOff(cfg.DiscoveryEnabled(), "on", "off"))
		return nil
	case "port":
		if len(rest) != 1 {
			return usagef("fleet port needs one number")
		}
		n, err := strconv.Atoi(rest[0])
		if err != nil || n < 1 || n > 65535 {
			return usagef("fleet port needs a number in 1-65535")
		}
		cfg.Port = n
		if err := fleet.SaveConfig(dir, cfg); err != nil {
			return exitWith(ExitState, "%v", err)
		}
		fmt.Fprintf(stdout, "fleet port: %d\n", n)
		return nil
	case "bind":
		return fleetBind(dir, &cfg, rest, stdout)
	case "add":
		return fleetAdd(dir, &cfg, rest, stdout, stderr)
	case "rm":
		if len(rest) != 1 {
			return usagef("fleet rm needs one peer name")
		}
		if !cfg.RemovePeer(rest[0]) {
			return usagef("no manual peer named %q", rest[0])
		}
		if err := fleet.SaveConfig(dir, cfg); err != nil {
			return exitWith(ExitState, "%v", err)
		}
		fmt.Fprintf(stdout, "removed manual peer %q\n", rest[0])
		return nil
	case "token":
		tok, err := fleet.EnsureToken(dir)
		if err != nil {
			return exitWith(ExitState, "%v", err)
		}
		fmt.Fprintln(stdout, tok)
		fmt.Fprintln(stderr, "copy this to the peer that should control this instance: incoda fleet add <name> <host> --token <token>")
		return nil
	case "start":
		fleet.ClearStartFailure(dir)
		st, err := fleetEnsure(ctx, dir, incodaVersion())
		if errors.Is(err, fleet.ErrDisabled) {
			return usagef("fleet is disabled; run: incoda fleet enable")
		}
		if err != nil {
			return exitWith(ExitPeerUnreachable, "%v", err)
		}
		fmt.Fprintf(stdout, "fleet: listening on %s (pid %d)\n", strings.Join(st.Addrs, ", "), st.PID)
		return nil
	case "stop":
		stopped, err := fleet.StopServer(ctx, dir)
		if err != nil {
			return exitWith(ExitPeerUnreachable, "%v", err)
		}
		if !stopped {
			// Not an error: the goal state, nothing listening, is already true.
			fmt.Fprintln(stdout, "fleet: nothing to stop, no server of this instance was listening")
			return nil
		}
		fmt.Fprintln(stdout, "fleet: stopped")
		return nil
	case "serve":
		// Explicit foreground mode, useful under a supervisor. The normal
		// path is the hidden command EnsureServer spawns.
		ctx, stop := fleetContext()
		defer stop()
		return fleet.Serve(ctx, dir, incodaVersion(), stderr)
	default:
		return usagef("unknown fleet subcommand %q", sub)
	}
}

func fleetStatus(ctx context.Context, dir string, cfg fleet.Config, stdout io.Writer) error {
	fmt.Fprintf(stdout, "config: %s\n", fleet.ConfigPath(dir))
	fmt.Fprintf(stdout, "fleet: %s\n", onOff(cfg.Enabled, "enabled", "disabled"))
	fmt.Fprintf(stdout, "remote control: %s\n", onOff(cfg.RemoteControl, "on", "off"))
	fmt.Fprintf(stdout, "tailscale discovery: %s\n", onOff(cfg.DiscoveryEnabled(), "on", "off"))
	fmt.Fprintf(stdout, "port: %d\n", cfg.EffectivePort())
	if len(cfg.Bind) > 0 {
		fmt.Fprintf(stdout, "bind: %s (explicit)\n", strings.Join(cfg.Bind, ", "))
	} else {
		fmt.Fprintln(stdout, "bind: loopback + tailscale addresses")
	}
	fmt.Fprintf(stdout, "manual peers: %d\n", len(cfg.Peers))
	if st, err := fleet.ReadServerState(dir); err == nil {
		health, up := fleet.LocalHealth(ctx, dir)
		state := "not answering"
		if up {
			state = "running"
		}
		fmt.Fprintf(stdout, "server: %s, pid %d, incoda %s, %s\n", state, st.PID, st.Version, strings.Join(st.Addrs, ", "))
		fmt.Fprintln(stdout, "  it stays up until: incoda fleet stop")
		if up && health.Name != "" {
			fmt.Fprintf(stdout, "answers as: %s (remote control %s)\n", health.Name, onOff(health.RemoteControl, "on", "off"))
		}
	} else {
		fmt.Fprintln(stdout, "server: not running")
	}
	if _, ok, _ := fleet.ReadToken(dir); ok {
		fmt.Fprintln(stdout, "token: configured (incoda fleet token prints it)")
	} else {
		fmt.Fprintln(stdout, "token: not created yet (incoda fleet token)")
	}
	return nil
}

func fleetBind(dir string, cfg *fleet.Config, args []string, stdout io.Writer) error {
	fs := newFlagSet("fleet bind", stdout)
	clear := fs.Bool("clear", false, "return to the default bind (loopback + tailscale addresses)")
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: "bad flags for fleet bind"}
	}
	if *clear {
		cfg.Bind = nil
	} else {
		rest := fs.Args()
		if len(rest) == 0 {
			return usagef("fleet bind needs ADDR[,ADDR] or --clear")
		}
		var addrs []string
		for _, a := range rest {
			for _, part := range strings.Split(a, ",") {
				part = strings.TrimSpace(part)
				if part != "" {
					addrs = append(addrs, part)
				}
			}
		}
		cfg.Bind = addrs
	}
	if err := fleet.SaveConfig(dir, *cfg); err != nil {
		return exitWith(ExitState, "%v", err)
	}
	if len(cfg.Bind) == 0 {
		fmt.Fprintln(stdout, "bind: loopback + tailscale addresses")
	} else {
		fmt.Fprintf(stdout, "bind: %s\n", strings.Join(cfg.Bind, ", "))
		for _, b := range cfg.Bind {
			host, _, _ := fleet.SplitAddress(b, cfg.EffectivePort())
			if host == "0.0.0.0" || host == "::" {
				fmt.Fprintln(stdout, "warning: a wildcard bind exposes the fleet port on every interface; the token crosses plaintext outside Tailscale")
			}
		}
	}
	return nil
}

func fleetAdd(dir string, cfg *fleet.Config, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("fleet add", stdout)
	token := fs.String("token", "", "the peer's token, required for remote control; '-' reads it from stdin so it never appears in the command line")
	portFlag := fs.Int("port", 0, "the peer's fleet port (defaults to this instance's port)")
	// `incoda fleet add hermes 100.0.0.2 --token X` reads naturally; Go's
	// flag package would treat everything after the host as positional.
	rest := args
	name, rawHost := "", ""
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = strings.TrimSpace(rest[0]), rest[1:]
	}
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		rawHost, rest = strings.TrimSpace(rest[0]), rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return &usageError{msg: "bad flags for fleet add"}
	}
	rest = fs.Args()
	if name == "" && len(rest) > 0 {
		name, rest = strings.TrimSpace(rest[0]), rest[1:]
	}
	if rawHost == "" && len(rest) > 0 {
		rawHost, rest = strings.TrimSpace(rest[0]), rest[1:]
	}
	if len(rest) > 0 || name == "" || rawHost == "" {
		return usagef("fleet add needs NAME and HOST[:PORT]")
	}
	host, port, err := fleet.SplitAddress(rawHost, 0)
	if err != nil {
		return usagef("peer address: %v", err)
	}
	if host == "" {
		return usagef("peer address has no host")
	}
	if *portFlag != 0 {
		port = *portFlag
	}
	if port == 0 {
		port = cfg.EffectivePort()
	}
	var tok string
	onArgv := false
	switch {
	case *token == "-":
		line, err := io.ReadAll(io.LimitReader(os.Stdin, 1024))
		if err != nil {
			return exitWith(ExitState, "reading the token from stdin: %v", err)
		}
		tok = strings.TrimSpace(string(line))
	case *token != "":
		tok, onArgv = strings.TrimSpace(*token), true
	}
	cfg.AddPeer(fleet.Peer{Name: name, Host: host, Port: port, Token: tok})
	// Checked before anything is written, and as a usage error: the caller
	// asked for a peer this config cannot hold, and nothing else changed.
	if err := cfg.ValidateWithSelf(fleet.PeerName()); err != nil {
		return usagef("%v", err)
	}
	if err := fleet.SaveConfig(dir, *cfg); err != nil {
		return exitWith(ExitState, "%v", err)
	}
	cred := "read-only until a token is added"
	if tok != "" {
		cred = "token configured"
	}
	fmt.Fprintf(stdout, "peer %q at %s:%d (%s)\n", name, host, port, cred)
	if onArgv {
		fmt.Fprintln(stderr, "warning: the token was on this command's argv, so it is in the shell history and was visible to other processes; prefer --token - and pipe it")
	}
	if tok != "" && !fleet.PrivateTransportHost(host) {
		fmt.Fprintf(stderr, "warning: %s is not loopback or a Tailscale address; the token crosses the network in plaintext HTTP on every request\n", host)
	}
	return nil
}

// cmdFleetServe is the hidden, detached server entry.
func cmdFleetServe(args []string, stderr io.Writer) int {
	// `fleet-serve --dir DIR` names the state directory on the command line.
	// The Task Scheduler starts the server without the launcher's
	// environment, so this is the one place INCODA_DIR cannot be relied on.
	if len(args) == 2 && args[0] == "--dir" && strings.TrimSpace(args[1]) != "" {
		dir := strings.TrimSpace(args[1])
		// The scheduler starts this through a batch file, so this process is
		// attached to the batch's cmd.exe: it has a console window in the
		// user's session, and closing that window kills the server. Start the
		// real server the way a direct start does, with no console and its own
		// process group, and exit at once so the batch finishes and the window
		// goes away. The child takes the plain route below: the directory is in
		// its environment, not on its command line, so it does not come back
		// here. If the child cannot be started, this one serves as before.
		if code, started := consolelessStarter(dir, stderr); started {
			return code
		}
		return serveFleetIn(dir, stderr)
	}
	if len(args) != 0 {
		fmt.Fprintln(stderr, "incoda: usage: incoda fleet-serve [--dir DIR]")
		return ExitUsage
	}
	dir, err := lane.StateDir()
	if err != nil {
		fmt.Fprintf(stderr, "incoda: cannot resolve state directory: %v\n", err)
		return ExitState
	}
	return serveFleetIn(dir, stderr)
}

func serveFleetIn(dir string, stderr io.Writer) int {
	ctx, stop := fleetContext()
	defer stop()
	if err := fleet.Serve(ctx, dir, incodaVersion(), stderr); err != nil {
		// Record this attempt's cause where the launcher reads it. The server
		// log is shared and append-only, so its tail can hold an older run's
		// refusal; this file belongs to this attempt.
		_ = os.WriteFile(fleet.StartErrorPath(dir), []byte(err.Error()), 0o600)
		if errors.Is(err, fleet.ErrDisabled) {
			return ExitUsage
		}
		fmt.Fprintf(stderr, "incoda: fleet serve: %v\n", err)
		return ExitState
	}
	return ExitOK
}

// consolelessStarter starts the fleet server without a console. It is a
// variable so a test can see the command the scheduler start would run,
// without starting the test binary as a server.
var consolelessStarter = startConsoleless

// startConsoleless starts this program again as the fleet server with no
// console. It reports whether the child started; when it did not, the caller
// serves in this process instead, so a scheduler start never ends with no
// server at all.
func startConsoleless(dir string, stderr io.Writer) (int, bool) {
	exe, err := os.Executable()
	if err != nil {
		return 0, false
	}
	cmd := exec.Command(exe, "fleet-serve")
	cmd.Env = append(os.Environ(), "INCODA_DIR="+dir)
	// The child's output goes where the direct route puts it: the server
	// log `fleet status` already points at. Without this, a scheduler start
	// that fails leaves the log empty and the user with nothing to read.
	logf, err := os.OpenFile(fleet.LogPath(dir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(stderr, "incoda: fleet serve: could not open the server log: %v\n", err)
		return 0, false
	}
	defer logf.Close()
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Stdin = nil
	fleet.DetachServer(cmd)
	if err := startDetachedServer(cmd); err != nil {
		fmt.Fprintf(stderr, "incoda: fleet serve: could not start without a console: %v\n", err)
		return 0, false
	}
	return ExitOK, true
}

// startDetachedServer starts the consoleless server and releases it: it is
// not waited for, because it outlives this process by design. It is a variable
// so a test can inspect the command the scheduler start builds without
// starting the test binary as a server.
var startDetachedServer = func(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func incodaVersion() string {
	v, _, _ := versionInfo()
	return v
}

func fleetContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), interruptSignals()...)
}

// fleetEnsure is the seam the autostart goes through. Production calls
// fleet.EnsureServer; a test substitutes it, because the real one spawns the
// running binary as a detached server and a unit test must never do that.
var fleetEnsure = fleet.EnsureServer

// ensureFleetServer makes this instance visible while it is doing ordinary
// work, when fleet is enabled. It is best-effort: a daemon that cannot start
// must not fail a build, so the reason goes to stderr and the command runs.
func ensureFleetServer(stderr io.Writer) {
	dir, err := lane.StateDir()
	if err != nil {
		return
	}
	cfg, err := fleet.LoadConfig(dir)
	if err != nil || !cfg.Enabled {
		return
	}
	ensureFleetServerDir(dir, stderr)
}

// ensureFleetServerDir is ensureFleetServer for a state directory already
// resolved and known to have fleet enabled.
func ensureFleetServerDir(dir string, stderr io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := fleetEnsure(ctx, dir, incodaVersion())
	if err != nil {
		fmt.Fprintf(stderr, "incoda: fleet: %v\n", err)
		return
	}
	// Read-only commands start the listener as a side effect, and it then
	// serves, on the tailnet interface too, until `fleet stop`. Saying so
	// once, the first time, is the difference between a background detail and
	// an interface nobody knows is open.
	if st.StartedByThisCall {
		fmt.Fprintf(stderr, "incoda: fleet listener started on %s; incoda fleet stop closes it\n", strings.Join(st.Addrs, ", "))
	}
}

func onOff(v bool, yes, no string) string {
	if v {
		return yes
	}
	return no
}
