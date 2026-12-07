package fleet

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/deblasis/incoda/internal/lane"
	"github.com/deblasis/incoda/internal/report"
	"github.com/deblasis/incoda/internal/textsafe"
)

// maxBody bounds every response the client will read. A peer is trusted for
// correctness, never for restraint.
const maxBody = 8 << 20

// ControlTimeout bounds a run or kill request. A dispatch only waits for the
// peer to accept the job, not for the job to finish.
const ControlTimeout = 15 * time.Second

// RunRequest is the structured body of POST /v1/run. It carries run flags as
// fields rather than raw argv so the peer builds its own command line.
type RunRequest struct {
	Queues    []string `json:"queues"`
	Pools     []string `json:"pools,omitempty"`
	Slots     int      `json:"slots,omitempty"`
	Exclusive bool     `json:"exclusive,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Owner     string   `json:"owner,omitempty"`
	Dir       string   `json:"dir"`
	Command   []string `json:"command"`
	MaxCPUPct float64  `json:"max_cpu_pct,omitempty"`
	IdleFor   string   `json:"idle_for,omitempty"`
	Wait      string   `json:"wait,omitempty"`
	MaxRun    string   `json:"max_run,omitempty"`
	Stall     string   `json:"stall,omitempty"`
}

// RunResult names the job the peer accepted.
type RunResult struct {
	Peer    string `json:"peer"`
	Queue   string `json:"queue"`
	Job     string `json:"job"`
	PID     int    `json:"pid"`
	Started string `json:"started"`
}

// KillRequest is the body of POST /v1/kill.
type KillRequest struct {
	Queue  string `json:"queue"`
	PID    int    `json:"pid"`
	Reason string `json:"reason"`
	Wait   string `json:"wait,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

// KillResult is the peer's answer. ExitCode is the local `incoda kill` exit
// code, passed through so a caller sees the same 124/125/120 it would locally.
type KillResult struct {
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
}

// APIError is a non-2xx answer from a peer.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("peer returned HTTP %d", e.Status)
	}
	return e.Message
}

// IsUnauthorized reports a missing or wrong token.
func (e *APIError) IsUnauthorized() bool { return e.Status == http.StatusUnauthorized }

// IsRemoteDisabled reports the peer's explicit refusal to accept control.
func (e *APIError) IsRemoteDisabled() bool {
	return e.Status == http.StatusForbidden && e.Code == "remote_disabled"
}

// IsForbidden is any other 403.
func (e *APIError) IsForbidden() bool { return e.Status == http.StatusForbidden }

// Client speaks to one peer.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient returns a client for a candidate. The token may be empty: read
// endpoints accept a tailnet source, and control will then be refused with a
// message that says how to add one.
func NewClient(c Candidate) *Client {
	return &Client{
		base:  strings.TrimRight(c.URL(), "/"),
		token: c.Token,
		http:  defaultHTTPClient(),
	}
}

// NewClientURL is NewClient for an explicit origin, used by the server's own
// loopback calls and by tests.
func NewClientURL(base, token string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: defaultHTTPClient()}
}

// SetHTTP swaps the transport, for tests.
func (c *Client) SetHTTP(h *http.Client) { c.http = h }

// Close releases idle connections. A command that probed twenty peers should
// not leave twenty keep-alives open behind it.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// WithToken returns a copy carrying a different token.
func (c *Client) WithToken(tok string) *Client {
	cp := *c
	cp.token = tok
	return &cp
}

func defaultHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 2
	tr.MaxConnsPerHost = 4
	tr.IdleConnTimeout = 30 * time.Second
	return &http.Client{
		Transport: tr,
		// A peer that redirects is either misconfigured or trying to move a
		// token to another origin; neither is followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", c.base, err)
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, maxBody+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return fmt.Errorf("%s: reading response: %w", c.base, err)
	}
	if len(b) > maxBody {
		return fmt.Errorf("%s: response exceeds %d bytes", c.base, maxBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := &APIError{Status: resp.StatusCode}
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(b, &e) == nil {
			ae.Message, ae.Code = e.Error, e.Code
		}
		if ae.Message == "" {
			ae.Message = strings.TrimSpace(string(b))
		}
		ae.Message = textsafe.Escape(ae.Message)
		return ae
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s: decoding response: %w", c.base, err)
	}
	return nil
}

// Health asks the public identity endpoint. It is safe before any token is
// configured and is what discovery probes.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	err := c.do(ctx, http.MethodGet, "/v1/health", nil, &h)
	return h, err
}

// Status fetches the peer's queue report.
func (c *Client) Status(ctx context.Context) (*report.Report, error) {
	var r report.Report
	if err := c.do(ctx, http.MethodGet, "/v1/status", nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Run asks the peer to start a job. The request returns once the peer has
// accepted it; the job keeps running on the peer.
func (c *Client) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	var res RunResult
	if err := c.do(ctx, http.MethodPost, "/v1/run", req, &res); err != nil {
		return RunResult{}, err
	}
	// A peer decides what a job is called; the controller decides what it is
	// willing to print and store. A job id that is not a safe path component,
	// a non-positive pid or a queue that is not a key is refused as a result,
	// never recorded as started work.
	if !ValidJobID(res.Job) {
		return RunResult{}, &APIError{Status: http.StatusBadGateway, Code: "bad_result", Message: "peer returned a job id that is not valid"}
	}
	if res.PID <= 0 {
		return RunResult{}, &APIError{Status: http.StatusBadGateway, Code: "bad_result", Message: "peer returned a non-positive pid"}
	}
	for _, k := range strings.Split(res.Queue, ",") {
		if err := lane.ValidateKey(strings.TrimSpace(k)); err != nil {
			return RunResult{}, &APIError{Status: http.StatusBadGateway, Code: "bad_result", Message: "peer returned a queue that is not a key"}
		}
	}
	return res, nil
}

// Kill asks the peer to stop a participant.
func (c *Client) Kill(ctx context.Context, req KillRequest) (KillResult, error) {
	var res KillResult
	err := c.do(ctx, http.MethodPost, "/v1/kill", req, &res)
	return res, err
}

// Output fetches a fleet-dispatched job's captured output, bounded to the
// same size as every other response. The endpoint returns text, not JSON.
func (c *Client) Output(ctx context.Context, job string) ([]byte, error) {
	if !ValidJobID(job) {
		return nil, fmt.Errorf("invalid job id %q", job)
	}
	var buf bytes.Buffer
	err := c.outputText(ctx, job, &buf)
	return buf.Bytes(), err
}

func (c *Client) outputText(ctx context.Context, job string, dst *bytes.Buffer) error {
	q := url.Values{"job": {job}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/output?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", c.base, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return err
	}
	if len(b) > maxBody {
		return errors.New("output exceeds the fleet response limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(b))}
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			ae.Message, ae.Code = e.Error, e.Code
		}
		ae.Message = textsafe.Escape(ae.Message)
		return ae
	}
	dst.Write(b)
	return nil
}

// Job fetches how a dispatched job ended. A 404 means it has not ended (or
// was not dispatched by that peer); the caller keeps the queue's word for it.
func (c *Client) Job(ctx context.Context, job string) (JobEnd, bool, error) {
	if !ValidJobID(job) {
		return JobEnd{}, false, fmt.Errorf("invalid job id %q", job)
	}
	var end JobEnd
	err := c.do(ctx, http.MethodGet, "/v1/job?job="+url.QueryEscape(job), nil, &end)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return JobEnd{}, false, nil
	}
	return end, err == nil, err
}

// Shutdown asks a peer's server to stop. It is accepted from loopback only.
func (c *Client) Shutdown(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/shutdown", struct{}{}, nil)
}

// ValidJobID keeps a job id a single safe path component: lowercase hex, 16
// to 64 characters.
func ValidJobID(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// NewJobID mints a job identifier for a dispatched run.
func NewJobID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
