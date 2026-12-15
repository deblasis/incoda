package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/atomicfile"
)

// ExecRunner starts a job by spawning this same incoda binary with ordinary
// run flags. The job is detached: it writes its own ticket, so it survives a
// server restart and is stopped through the lane like any local run.
type ExecRunner struct {
	Exe      string
	StateDir string
	Env      []string // optional; defaults to the server's environment
}

// Run implements Runner.
func (r *ExecRunner) Run(req RunRequest) (RunResult, error) {
	job, err := NewJobID()
	if err != nil {
		return RunResult{}, err
	}
	if err := os.MkdirAll(JobsDir(r.StateDir), 0o700); err != nil {
		return RunResult{}, err
	}
	dir, err := os.OpenFile(filepath.Join(JobsDir(r.StateDir), job+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return RunResult{}, err
	}
	defer dir.Close()

	argv, err := runArgv(req)
	if err != nil {
		return RunResult{}, err
	}
	jobDir := JobsDir(r.StateDir)
	acquiredPath := filepath.Join(jobDir, job+".acquired")
	cmd := exec.Command(r.Exe, argv...)
	cmd.Dir = req.Dir
	cmd.Env = append(scrubEnv(r.env()), "INCODA_DIR="+r.StateDir, "INCODA_FLEET_ACQUIRED="+acquiredPath)
	cmd.Stdout = dir
	cmd.Stderr = dir
	// A remote job gets no stdin: the caller is not at the peer's terminal.
	cmd.Stdin = nil
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return RunResult{}, fmt.Errorf("starting the peer's run: %w", err)
	}
	// The wrapper's exit is recorded when it ends, so a remote job that the
	// peer refused (closed key, unlinked lane, required reason) is told apart
	// later from one that ran. The exit code alone cannot say it: `incoda
	// run` passes the job's own code through, and a job may exit 120 too.
	// The marker the run writes once it holds its lanes is what separates
	// "the lane refused this" from "the job ran and returned 120".
	go func() {
		werr := cmd.Wait()
		code := 0
		var ee *exec.ExitError
		if errors.As(werr, &ee) {
			code = ee.ExitCode()
		} else if werr != nil {
			code = -1
		}
		_, aerr := os.Stat(acquiredPath)
		acquired := aerr == nil
		_ = os.Remove(acquiredPath)
		end, _ := json.Marshal(JobEnd{
			Job: job, PID: cmd.Process.Pid, Exit: code, Acquired: acquired,
			Refused: code == 120 && !acquired,
			Ended:   time.Now().UTC().Format(time.RFC3339),
		})
		_ = atomicfile.Write(filepath.Join(jobDir, job+".exit.json"), append(end, '\n'), 0o600)
	}()

	res := RunResult{
		Peer:    PeerName(),
		Queue:   strings.Join(req.Queues, ","),
		Job:     job,
		PID:     cmd.Process.Pid,
		Started: time.Now().UTC().Format(time.RFC3339),
	}
	idx, _ := json.MarshalIndent(map[string]any{
		"job":     job,
		"pid":     res.PID,
		"queue":   res.Queue,
		"command": req.Command,
		"dir":     req.Dir,
		"owner":   req.Owner,
		"started": res.Started,
	}, "", "  ")
	_ = atomicfile.Write(filepath.Join(jobDir, job+".json"), append(idx, '\n'), 0o600)
	return res, nil
}

// scrubEnv removes every inherited INCODA_* variable. A server started from
// inside a run inherits that run's INCODA_HELD, and a job spawned by the
// server would then look like a nested run of the original lane. The remote
// job is a fresh top-level run; only its state directory is inherited, and
// the caller sets that explicitly.
func scrubEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if strings.HasPrefix(e, "INCODA_") {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (r *ExecRunner) env() []string {
	if r.Env != nil {
		return r.Env
	}
	return os.Environ()
}

// runArgv builds the peer's command line from fields, never from a caller's
// argv. That keeps a token-holder from smuggling flags the client did not
// validate, and it keeps `--` meaning what it means.
func runArgv(req RunRequest) ([]string, error) {
	argv := []string{"run", "--queue", strings.Join(req.Queues, ","), "--pty=false"}
	if len(req.Pools) > 0 {
		argv = append(argv, "--pool", strings.Join(req.Pools, ","))
	}
	if req.Slots > 0 {
		argv = append(argv, "--slots", strconv.Itoa(req.Slots))
	}
	if req.Exclusive {
		argv = append(argv, "--exclusive")
	}
	if req.MaxCPUPct > 0 {
		argv = append(argv, "--max-cpu", strconv.FormatFloat(req.MaxCPUPct, 'f', -1, 64))
		if req.IdleFor != "" {
			argv = append(argv, "--idle-for", req.IdleFor)
		}
	}
	if req.Reason != "" {
		argv = append(argv, "--reason", req.Reason)
	}
	if req.Owner != "" {
		argv = append(argv, "--owner", req.Owner)
	}
	if req.Wait != "" {
		argv = append(argv, "--wait", req.Wait)
	}
	if req.MaxRun != "" {
		argv = append(argv, "--max-run", req.MaxRun)
	}
	if req.Stall != "" {
		argv = append(argv, "--stall", req.Stall)
	}
	if len(req.Command) == 0 {
		return nil, errors.New("run needs a command")
	}
	argv = append(argv, "--")
	argv = append(argv, req.Command...)
	return argv, nil
}

// killCommand builds the `incoda kill` call the server makes for a remote
// kill. The server has no console, so the child must not get one (see
// hideConsole).
func killCommand(ctx context.Context, exe string, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, argv...)
	hideConsole(cmd)
	return cmd
}

// Kill implements Runner by spawning `incoda kill` and passing its exit code
// through. A refusal (no such participant, remote kill timing out) is a
// result, not a transport error.
func (r *ExecRunner) Kill(req KillRequest) (KillResult, error) {
	argv := []string{"kill", "--queue", req.Queue, "--pid", strconv.Itoa(req.PID), "--reason", req.Reason}
	if strings.TrimSpace(req.Wait) != "" {
		argv = append(argv, "--wait", req.Wait)
	}
	if req.Force {
		argv = append(argv, "--force")
	}
	// The peer gives the kill a little more than the longest --wait it will
	// accept, so a wait that is allowed to run out still gets its own named
	// answer (125) back to the controller instead of being cut off here.
	ctx, cancel := context.WithTimeout(context.Background(), MaxRemoteKillWait+5*time.Second)
	defer cancel()
	cmd := killCommand(ctx, r.Exe, argv)
	cmd.Dir = r.StateDir
	cmd.Env = append(scrubEnv(r.env()), "INCODA_DIR="+r.StateDir)
	out, err := cmd.CombinedOutput()
	res := KillResult{Output: string(out)}
	if err == nil {
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	if ctx.Err() != nil {
		return res, fmt.Errorf("kill did not finish before the fleet timeout")
	}
	return res, err
}

// MaxRemoteKillWait is the longest --wait a remote kill accepts. The peer
// runs the kill under MaxRemoteKillWait+5s; a longer wait could never finish
// inside that and would come back as a timeout that reads as "the peer did
// not answer". The controller refuses it up front with the reason.
const MaxRemoteKillWait = 60 * time.Second
