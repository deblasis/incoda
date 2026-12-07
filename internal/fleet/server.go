package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
)

// Runner is the server's control surface: it starts and stops local incoda
// jobs. The default implementation spawns the incoda binary; tests supply a
// fake so handlers are exercised without a process tree.
type Runner interface {
	Run(RunRequest) (RunResult, error)
	Kill(KillRequest) (KillResult, error)
}

// ServerOptions wires the HTTP server to the rest of the instance.
type ServerOptions struct {
	StateDir   string
	Version    string
	Config     Config
	Token      string
	Report     func() (*report.Report, error)
	Runner     Runner
	TailnetOK  func(ctx context.Context, ip string) bool
	TailnetIPs []string
	Now        func() time.Time
	Logf       func(format string, args ...any)
}

// Server is one instance's fleet endpoint.
type Server struct {
	opt   ServerOptions
	mux   *http.ServeMux
	stop  chan struct{}
	once  sync.Once
	cache *tailnetCache
}

// NewServer prepares the handlers. It does not listen.
func NewServer(opt ServerOptions) *Server {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.Report == nil {
		opt.Report = func() (*report.Report, error) {
			return report.Build(opt.StateDir, opt.Version, nil, true, 8)
		}
	}
	if opt.TailnetOK == nil {
		opt.TailnetOK = TailnetWhois
	}
	if opt.Runner == nil {
		opt.Runner = &ExecRunner{Exe: execPath(), StateDir: opt.StateDir}
	}
	s := &Server{
		opt:   opt,
		mux:   http.NewServeMux(),
		stop:  make(chan struct{}),
		cache: newTailnetCache(),
	}
	s.routes()
	return s
}

func execPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "incoda"
	}
	return exe
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /v1/status", s.read(s.handleStatus))
	s.mux.HandleFunc("GET /v1/output", s.read(s.handleOutput))
	s.mux.HandleFunc("GET /v1/job", s.read(s.handleJob))
	s.mux.HandleFunc("POST /v1/run", s.control(s.handleRun))
	s.mux.HandleFunc("POST /v1/kill", s.control(s.handleKill))
	s.mux.HandleFunc("POST /v1/shutdown", s.handleShutdown)
}

// Handler is the HTTP surface, exported for tests.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) liveConfig() (Config, error) { return LoadConfig(s.opt.StateDir) }

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.liveConfig()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "config_unreadable", err.Error())
		return
	}
	writeJSON(w, Health{
		Schema:        Schema,
		Name:          PeerName(),
		Version:       s.opt.Version,
		RemoteControl: cfg.RemoteControl,
		Fleet:         cfg.Enabled,
		Instance:      instanceID(s.opt.StateDir),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	rep, err := s.opt.Report()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "report_failed", err.Error())
		return
	}
	writeJSON(w, rep)
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	var req RunRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := validateRun(req, s.opt.StateDir); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.opt.Runner.Run(req)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "run_failed", err.Error())
		return
	}
	writeJSON(w, res)
}

func (s *Server) handleKill(w http.ResponseWriter, r *http.Request) {
	var req KillRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.PID <= 0 || strings.TrimSpace(req.Queue) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "kill needs a queue and a positive pid")
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "kill needs a reason")
		return
	}
	if len(req.Reason) > 4096 {
		writeErr(w, http.StatusBadRequest, "bad_request", "kill reason is too long")
		return
	}
	req.Queue = strings.TrimSpace(req.Queue)
	req.Reason = strings.TrimSpace(req.Reason)
	res, err := s.opt.Runner.Kill(req)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "kill_failed", err.Error())
		return
	}
	writeJSON(w, res)
}

// handleOutput returns the tail of a fleet-dispatched job's capture. The
// capture is text, so the response is text/plain with a bounded tail: a job
// that logs for hours still answers in one request.
func (s *Server) handleOutput(w http.ResponseWriter, r *http.Request) {
	job := r.URL.Query().Get("job")
	if !ValidJobID(job) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid job id")
		return
	}
	path := filepath.Join(JobsDir(s.opt.StateDir), job+".log")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		writeErr(w, http.StatusNotFound, "no_output", "no capture for that job")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "output_failed", err.Error())
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "output_failed", err.Error())
		return
	}
	start := int64(0)
	if st.Size() > maxBody {
		start = st.Size() - maxBody
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		writeErr(w, http.StatusInternalServerError, "output_failed", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Incoda-Job", job)
	if start > 0 {
		w.Header().Set("X-Incoda-Truncated", "head")
	}
	_, _ = io.Copy(w, io.LimitReader(f, maxBody))
}

// JobEnd is how a fleet-dispatched job ended, as the peer recorded it.
type JobEnd struct {
	Job  string `json:"job"`
	PID  int    `json:"pid"`
	Exit int    `json:"exit"`
	// Acquired says the run took its lanes; Refused says it exited 120
	// without ever acquiring, which is the lane refusing the job rather
	// than the job failing. A job's own exit 120 is not a refusal.
	Acquired bool   `json:"acquired,omitempty"`
	Refused  bool   `json:"refused,omitempty"`
	Ended    string `json:"ended"`
}

// handleJob reports how a dispatched job ended. A job that has not ended yet,
// or that this peer never dispatched, is a 404: the caller then reads the
// queue, where a running job still is.
func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	job := r.URL.Query().Get("job")
	if !ValidJobID(job) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid job id")
		return
	}
	b, err := os.ReadFile(filepath.Join(JobsDir(s.opt.StateDir), job+".exit.json"))
	if errors.Is(err, os.ErrNotExist) {
		writeErr(w, http.StatusNotFound, "no_such_job", "that job has not ended, or was not dispatched here")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "job_failed", err.Error())
		return
	}
	var end JobEnd
	if json.Unmarshal(b, &end) != nil || end.Job != job {
		writeErr(w, http.StatusNotFound, "no_such_job", "that job has no usable end record")
		return
	}
	writeJSON(w, end)
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r.RemoteAddr) {
		writeErr(w, http.StatusForbidden, "loopback_only", "shutdown is accepted from loopback only")
		return
	}
	writeJSON(w, map[string]string{"status": "stopping"})
	s.once.Do(func() { close(s.stop) })
}

func (s *Server) read(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.authorize(w, r, false) {
			next(w, r)
		}
	}
}

func (s *Server) control(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.authorize(w, r, true) {
			next(w, r)
		}
	}
}

// authorize enforces the matrix: loopback or token for both actions, tailnet
// identity for reads only, and remote control must be enabled on this
// instance before any token is even considered.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, control bool) bool {
	// The config is read per request: disabling the fleet or remote control
	// takes effect on the next request, without waiting for a restart.
	cfg, err := s.liveConfig()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "config_unreadable", err.Error())
		return false
	}
	if !cfg.Enabled {
		writeErr(w, http.StatusForbidden, "fleet_disabled", "fleet is disabled on this instance")
		return false
	}
	if control && !cfg.RemoteControl {
		writeErr(w, http.StatusForbidden, "remote_disabled",
			"remote control is disabled on this instance (enable it on the peer with: incoda fleet remote on)")
		return false
	}
	if isLoopback(r.RemoteAddr) {
		return true
	}
	if s.tokenOK(r) {
		return true
	}
	if !control {
		ip := remoteIP(r.RemoteAddr)
		if ip != "" && s.cache.ok(r.Context(), ip, s.opt.TailnetOK) {
			return true
		}
		writeErr(w, http.StatusUnauthorized, "unauthorized",
			"this read needs a tailnet source or a peer token")
		return false
	}
	writeErr(w, http.StatusUnauthorized, "token_required",
		"remote control needs the peer's token: incoda fleet add <name> <host> --token <token>")
	return false
}

// tokenOK checks the bearer token against this instance's current token.
//
// The token file is read on every check, for the same reason the config is:
// replacing <state>/fleet/token must revoke the old token at once. A server
// that had read it once at startup kept accepting a leaked token until it
// was restarted. The token given in the options is the fallback for a server
// built directly against no state directory.
func (s *Server) tokenOK(r *http.Request) bool {
	want := strings.TrimSpace(s.opt.Token)
	if s.opt.StateDir != "" {
		// The file is the authority once a state directory is in play. An
		// emptied or unreadable one refuses every bearer rather than quietly
		// reinstating the token the server happened to start with.
		want = ""
		if cur, ok, err := ReadToken(s.opt.StateDir); err == nil && ok {
			want = cur
		}
	}
	if want == "" {
		return false
	}
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		return false
	}
	tok := strings.TrimSpace(strings.TrimPrefix(h, prefix))
	return constantTimeEqual(tok, want)
}

// Serve binds the configured addresses, publishes server.json, and runs until
// the context ends or a loopback shutdown arrives.
func (s *Server) Serve(ctx context.Context) error {
	addrs := ListenAddrs(s.opt.Config, s.opt.TailnetIPs)
	var listeners []net.Listener
	var bound []string
	for _, addr := range addrs {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			if isLoopback(addr) {
				return fmt.Errorf("fleet: listen %s: %w", addr, err)
			}
			s.opt.Logf("fleet: skipping %s: %v", addr, err)
			continue
		}
		listeners = append(listeners, ln)
		bound = append(bound, ln.Addr().String())
	}
	if len(listeners) == 0 {
		return errors.New("fleet: no listener could be bound")
	}
	// A server that came up on loopback alone, when it was meant to be
	// reachable on the tailnet, would report itself running while no peer
	// could reach it. With no explicit bind and tailnet addresses named,
	// binding none of them is a startup failure. A partial bind is only a
	// warning: the node is reachable on the addresses that bound. An explicit
	// bind keeps its meaning: the user named the addresses, and a loopback
	// listener still serves local commands.
	if len(s.opt.Config.Bind) == 0 && len(s.opt.TailnetIPs) > 0 {
		tailnet := 0
		for _, addr := range addrs {
			if !isLoopback(addr) {
				tailnet++
			}
		}
		if tailnet > 0 && len(listeners) == 1 {
			_ = listeners[0].Close()
			return fmt.Errorf("fleet: none of the tailnet addresses could be bound (%s); the node would be unreachable from the fleet; "+
				"start tailscale, or name the addresses with: incoda fleet bind", strings.Join(s.opt.TailnetIPs, ", "))
		}
	}
	if err := WriteServerState(s.opt.StateDir, ServerState{
		PID:         os.Getpid(),
		Version:     s.opt.Version,
		Fingerprint: s.opt.Config.Fingerprint(),
		Addrs:       bound,
		Started:     s.opt.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		for _, ln := range listeners {
			_ = ln.Close()
		}
		return err
	}
	defer RemoveServerState(s.opt.StateDir)

	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	errCh := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(ln net.Listener) {
			err := srv.Serve(ln)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}(ln)
	}
	select {
	case <-ctx.Done():
	case <-s.stop:
	case err := <-errCh:
		s.shutdown(srv)
		return err
	}
	s.shutdown(srv)
	return nil
}

func (s *Server) shutdown(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

// ListenAddrs is the bind policy as a pure function: loopback always, then
// either the explicit bind list or the machine's Tailscale addresses. A
// wildcard in the explicit list already covers loopback, so the redundant
// loopback listener is dropped.
func ListenAddrs(cfg Config, tailnetIPs []string) []string {
	port := cfg.EffectivePort()
	var addrs []string
	wildcard := false
	if len(cfg.Bind) > 0 {
		for _, b := range cfg.Bind {
			host, p, err := SplitAddress(b, port)
			if err != nil || host == "" {
				continue
			}
			if host == "0.0.0.0" || host == "::" {
				wildcard = true
			}
			addrs = append(addrs, net.JoinHostPort(host, strconv.Itoa(p)))
		}
	} else {
		for _, ip := range tailnetIPs {
			if net.ParseIP(ip) == nil {
				continue
			}
			addrs = append(addrs, net.JoinHostPort(ip, strconv.Itoa(port)))
		}
	}
	if !wildcard {
		addrs = append([]string{net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}, addrs...)
	}
	seen := map[string]bool{}
	out := addrs[:0]
	for _, a := range addrs {
		if seen[strings.ToLower(a)] {
			continue
		}
		seen[strings.ToLower(a)] = true
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool {
		// Loopback first: it is the address local commands dial, and
		// server.json's first entry is the one `fleet status` shows.
		li, lj := strings.HasPrefix(out[i], "127.0.0.1:") || strings.HasPrefix(out[i], "[::1]:"), strings.HasPrefix(out[j], "127.0.0.1:") || strings.HasPrefix(out[j], "[::1]:")
		if li != lj {
			return li
		}
		return out[i] < out[j]
	})
	return out
}

func validateRun(req RunRequest, stateDir string) error {
	if len(req.Queues) == 0 || len(req.Queues) > 8 {
		return errors.New("run needs 1-8 queue keys")
	}
	for _, k := range req.Queues {
		if err := lane.ValidateKey(strings.TrimSpace(k)); err != nil {
			return err
		}
	}
	for _, k := range req.Pools {
		if err := lane.ValidateKey(strings.TrimSpace(k)); err != nil {
			return err
		}
	}
	if len(req.Command) == 0 {
		return errors.New("run needs a command")
	}
	if len(req.Command) > 256 {
		return errors.New("command has too many arguments")
	}
	if strings.TrimSpace(req.Dir) == "" {
		return errors.New("remote run needs --dir: the working directory must exist on the peer")
	}
	if !filepath.IsAbs(req.Dir) {
		return fmt.Errorf("remote --dir must be absolute, got %q", req.Dir)
	}
	if st, err := os.Stat(req.Dir); err != nil || !st.IsDir() {
		return fmt.Errorf("remote --dir %q is not a directory on the peer", req.Dir)
	}
	if len(req.Reason) > 4096 || len(req.Owner) > 512 {
		return errors.New("reason or owner is too long")
	}
	if len(req.Wait) > 64 || len(req.MaxRun) > 64 || len(req.Stall) > 64 || len(req.IdleFor) > 64 {
		return errors.New("a duration field is too long")
	}
	if req.MaxCPUPct < 0 || req.MaxCPUPct > 100 {
		return errors.New("max_cpu_pct must be in 0-100")
	}
	if req.IdleFor != "" && req.MaxCPUPct == 0 {
		return errors.New("idle_for needs max_cpu_pct")
	}
	return nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": code})
}
