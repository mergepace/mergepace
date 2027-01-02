package githubhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// refHost is a GitHub serving one repository's check runs: run 7 is the
// App's run on commit abc, unless gone.
type refHost struct {
	mu    sync.Mutex
	gone  bool
	calls []string
}

func (h *refHost) adapter(t *testing.T) *Adapter {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.calls = append(h.calls, r.Method+" "+r.URL.Path)
		gone := h.gone
		h.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/a/b":
			io.WriteString(w, `{"id":1,"full_name":"a/b","default_branch":"main"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/a/b/commits/abc/check-runs":
			if gone {
				io.WriteString(w, `{"check_runs":[]}`)
				return
			}
			io.WriteString(w, `{"check_runs":[{"id":7,"status":"completed","conclusion":"failure","app":{"id":9}}]}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/a/b/check-runs/7" && !gone:
			io.WriteString(w, `{"id":7}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/a/b/check-runs":
			io.WriteString(w, `{"id":8}`)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := NewAdapter(&github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, "gh", "", "").WithApp(9)
	if _, err := a.Repo(context.Background(), "a/b"); err != nil {
		t.Fatal(err)
	}
	h.calls = nil
	return a
}

// With the run it made known, a post is one write and says what was saved
// before; a run gone or made by another App is looked up once (#2011).
func TestReportCheckRef(t *testing.T) {
	t.Parallel()
	pass := codehost.Check{State: codehost.CheckPass, Title: "ok"}
	for name, c := range map[string]struct {
		gone      bool
		check     codehost.Check
		known     codehost.CheckRef
		prev      codehost.CheckState
		posted    string
		wantCalls []string
	}{
		"known: one write": {check: pass, known: codehost.CheckRef{ID: "9:7", State: codehost.CheckPending}, prev: codehost.CheckPending, posted: "9:7",
			wantCalls: []string{"PATCH /repos/a/b/check-runs/7"}},
		"none known: looked up": {check: pass, prev: codehost.CheckFail, posted: "9:7",
			wantCalls: []string{"GET /repos/a/b/commits/abc/check-runs", "PATCH /repos/a/b/check-runs/7"}},
		"another App's run: looked up": {check: pass, known: codehost.CheckRef{ID: "3:7", State: codehost.CheckPass}, prev: codehost.CheckFail, posted: "9:7",
			wantCalls: []string{"GET /repos/a/b/commits/abc/check-runs", "PATCH /repos/a/b/check-runs/7"}},
		"gone: looked up once and made": {gone: true, check: pass, known: codehost.CheckRef{ID: "9:7", State: codehost.CheckPass}, prev: "", posted: "9:8",
			wantCalls: []string{"PATCH /repos/a/b/check-runs/7", "GET /repos/a/b/commits/abc/check-runs", "POST /repos/a/b/check-runs"}},
		"fresh: one new run": {check: codehost.Check{State: codehost.CheckFail, Fresh: true}, known: codehost.CheckRef{ID: "9:7", State: codehost.CheckPass}, prev: "", posted: "9:8",
			wantCalls: []string{"POST /repos/a/b/check-runs"}},
	} {
		h := &refHost{gone: c.gone}
		a := h.adapter(t)
		prev, posted, err := a.ReportCheckRef(context.Background(), "1", "abc", c.check, c.known)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if prev != c.prev || posted != c.posted || len(h.calls) != len(c.wantCalls) {
			t.Errorf("%s: prev %q, posted %q, calls %v; want %q, %q, %v", name, prev, posted, h.calls, c.prev, c.posted, c.wantCalls)
			continue
		}
		for i := range c.wantCalls {
			if h.calls[i] != c.wantCalls[i] {
				t.Errorf("%s: calls %v, want %v", name, h.calls, c.wantCalls)
				break
			}
		}
	}
}

// An update GitHub refuses for another reason than "gone" is that refusal,
// never a second post.
func TestReportCheckRefRefused(t *testing.T) {
	t.Parallel()
	var calls int
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/a/b" {
			io.WriteString(w, `{"id":1,"full_name":"a/b","default_branch":"main"}`)
			return
		}
		calls++
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	a := NewAdapter(&github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, "gh", "", "").WithApp(9)
	if _, err := a.Repo(context.Background(), "a/b"); err != nil {
		t.Fatal(err)
	}
	_, posted, err := a.ReportCheckRef(context.Background(), "1", "abc", codehost.Check{State: codehost.CheckPass}, codehost.CheckRef{ID: "9:7"})
	var refused *codehost.RefusedError
	if !errors.As(err, &refused) || posted != "" || calls != 1 {
		t.Fatalf("err %v, posted %q, %d calls; want one refused write", err, posted, calls)
	}
}
