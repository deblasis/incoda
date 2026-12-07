package fleet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/report"
)

func TestClientStatusAndErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no token", "code": "unauthorized"})
			return
		}
		_ = json.NewEncoder(w).Encode(report.Report{Schema: 1, Host: "peer", Queues: []report.Queue{}})
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	cl := NewClientURL(s.URL, "")
	defer cl.Close()
	_, err := cl.Status(context.Background())
	var ae *APIError
	if err == nil || !asAPI(err, &ae) || !ae.IsUnauthorized() {
		t.Fatalf("missing token must be a 401 APIError: %v", err)
	}
	cl = cl.WithToken("tok")
	rep, err := cl.Status(context.Background())
	if err != nil || rep.Host != "peer" {
		t.Fatalf("status: %+v %v", rep, err)
	}
}

func asAPI(err error, dst **APIError) bool {
	e, ok := err.(*APIError)
	if ok {
		*dst = e
	}
	return ok
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the redirect target must never be reached")
	}))
	defer target.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer s.Close()
	cl := NewClientURL(s.URL, "secret")
	defer cl.Close()
	if _, err := cl.Status(context.Background()); err == nil {
		t.Fatal("a redirect must be an error, not a silent follow")
	}
}

func TestClientOutput(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/output", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("job") != "0123456789abcdef" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("line one\nline two\n"))
	})
	s := httptest.NewServer(mux)
	defer s.Close()
	cl := NewClientURL(s.URL, "")
	defer cl.Close()
	b, err := cl.Output(context.Background(), "0123456789abcdef")
	if err != nil || string(b) != "line one\nline two\n" {
		t.Fatalf("output: %q %v", b, err)
	}
	if _, err := cl.Output(context.Background(), "../escape"); err == nil {
		t.Fatal("an unsafe job id must be refused")
	}
}

func TestValidJobID(t *testing.T) {
	if ValidJobID("0123456789abcdef") != true {
		t.Fatal("a 16-char hex id is valid")
	}
	for _, bad := range []string{"", "xyz", "../0123456789abcd", "0123456789ABCDEF"} {
		if ValidJobID(bad) {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

// Each field the client validates fails on its own, so a regression in one
// validator cannot hide behind another.
func TestClientRejectsEachInvalidRunField(t *testing.T) {
	cases := []struct {
		name string
		res  RunResult
	}{
		{"job id not hex", RunResult{Job: "not-a-job", PID: 1, Queue: "builds"}},
		{"job id traversal", RunResult{Job: "../" + strings.Repeat("a", 20), PID: 1, Queue: "builds"}},
		{"pid zero", RunResult{Job: "0123456789abcdef", PID: 0, Queue: "builds"}},
		{"pid negative", RunResult{Job: "0123456789abcdef", PID: -3, Queue: "builds"}},
		{"queue not a key", RunResult{Job: "0123456789abcdef", PID: 1, Queue: "bad key"}},
		{"queue traversal", RunResult{Job: "0123456789abcdef", PID: 1, Queue: "../x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(c.res)
			}))
			defer srv.Close()
			cl := NewClientURL(srv.URL, "")
			defer cl.Close()
			if _, err := cl.Run(context.Background(), RunRequest{Queues: []string{"builds"}, Dir: t.TempDir(), Command: []string{"true"}}); err == nil {
				t.Fatalf("a result with %s must be refused", c.name)
			}
		})
	}
}
