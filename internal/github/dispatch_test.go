package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// fakeActions plays GitHub for the start event: the repository, its
// workflow files on the default branch, and the dispatches call, recording
// every request.
type fakeActions struct {
	t     *testing.T
	files map[string]bool // workflow file names on the default branch
	// answer writes the dispatches answer; 200 with a run ID when nil.
	answer func(w http.ResponseWriter)

	mu    sync.Mutex
	calls []string // "METHOD path"
	body  dispatchBody
	auth  string
}

func (f *fakeActions) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app":
		w.Write([]byte(`{"id":4242,"full_name":"acme/app","default_branch":"trunk"}`))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/app/contents/.github/workflows/"):
		if r.URL.Query().Get("ref") != "" {
			f.t.Errorf("contents read with ref %q; want the default branch (no ref)", r.URL.Query().Get("ref"))
		}
		name := strings.TrimPrefix(r.URL.Path, "/repos/acme/app/contents/.github/workflows/")
		if !f.files[name] {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"type":"file","name":"` + name + `"}`))
	case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/actions/workflows/mergepace.yml/dispatches":
		f.mu.Lock()
		f.auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&f.body); err != nil {
			f.t.Errorf("dispatch body: %v", err)
		}
		f.mu.Unlock()
		if f.answer != nil {
			f.answer(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"workflow_run_id":987654321,"run_url":"https://api.github.com/repos/acme/app/actions/runs/987654321","html_url":"https://github.com/acme/app/actions/runs/987654321"}`))
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		http.Error(w, "no", http.StatusNotFound)
	}
}

func newFakeActions(t *testing.T) (*fakeActions, *Dispatcher) {
	f := &fakeActions{t: t, files: map[string]bool{"mergepace.yml": true}}
	srv := githubtest.NewServer(t, http.HandlerFunc(f.serve))
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: func(context.Context, string, string) (string, error) { return "ghs_installation", nil }}
	return f, &Dispatcher{Client: c}
}

var startInputs = map[string]string{"role": "builder", "start_id": "s-0123456789", "reason": "A free task: #42."}

// The adapter only dispatches: one start reads the repository and makes one
// write, the dispatches call, with the role, start ID and reason, on the
// default branch, asking for the run's details; the run ID comes back.
func TestDispatchOnlyDispatches(t *testing.T) {
	f, d := newFakeActions(t)
	out, err := d.Dispatch(context.Background(), "acme/app", "mergepace.yml", startInputs)
	if err != nil || out.Result != launcher.ResultSent {
		t.Fatalf("dispatch: %+v, %v", out, err)
	}
	if out.RunID != "987654321" {
		t.Errorf("run ID %q, want 987654321", out.RunID)
	}
	var writes []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			writes = append(writes, c)
		}
	}
	if len(writes) != 1 || writes[0] != "POST /repos/acme/app/actions/workflows/mergepace.yml/dispatches" {
		t.Fatalf("writes %q, want only the one dispatches call", writes)
	}
	if f.body.Ref != "trunk" || !f.body.ReturnRunDetails {
		t.Errorf("body %+v, want ref trunk (the default branch) and return_run_details", f.body)
	}
	if len(f.body.Inputs) != 3 || f.body.Inputs["role"] != "builder" || f.body.Inputs["start_id"] != "s-0123456789" || f.body.Inputs["reason"] != "A free task: #42." {
		t.Errorf("inputs %v", f.body.Inputs)
	}
	if f.auth != "Bearer ghs_installation" {
		t.Errorf("authorization %q, want the repository's installation token", f.auth)
	}

	// Checking the workflow file only reads.
	f.calls = nil
	if ok, err := d.HasWorkflow(context.Background(), "acme/app", "mergepace.yml"); !ok || err != nil {
		t.Fatalf("HasWorkflow(mergepace.yml) = %v, %v", ok, err)
	}
	if ok, err := d.HasWorkflow(context.Background(), "acme/app", "other.yml"); ok || err != nil {
		t.Fatalf("HasWorkflow(other.yml) = %v, %v; want false, nil", ok, err)
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("HasWorkflow wrote: %s", c)
		}
	}
}

func TestDispatchAnswers(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer func(w http.ResponseWriter)
		result launcher.Result
		detail string
		err    bool
	}{
		{"204 without run details", func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }, launcher.ResultSent, "no run ID", false},
		{"429", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		}, launcher.ResultLimited, "rate limit", false},
		{"403 rate limit", func(w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		}, launcher.ResultLimited, "rate limit", false},
		{"403 secondary limit, body only", func(w http.ResponseWriter) {
			http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusForbidden)
		}, launcher.ResultLimited, "rate limit", false},
		{"403 permission", func(w http.ResponseWriter) {
			http.Error(w, `{"message":"Resource not accessible by integration SECRET-BODY"}`, http.StatusForbidden)
		}, launcher.ResultFailed, "Actions: read and write", true},
		{"422 inputs", func(w http.ResponseWriter) {
			http.Error(w, `{"message":"Unexpected inputs provided SECRET-BODY"}`, http.StatusUnprocessableEntity)
		}, launcher.ResultFailed, "declares the inputs", true},
		{"500", func(w http.ResponseWriter) { http.Error(w, "SECRET-BODY", http.StatusInternalServerError) }, launcher.ResultFailed, "answered 500", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, d := newFakeActions(t)
			d.Now = func() time.Time { return time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC) }
			f.answer = c.answer
			out, err := d.Dispatch(context.Background(), "acme/app", "mergepace.yml", startInputs)
			if out.Result != c.result || !strings.Contains(out.Detail, c.detail) || (err != nil) != c.err {
				t.Fatalf("got %+v, err %v; want %s with %q", out, err, c.result, c.detail)
			}
			if c.result == launcher.ResultLimited && out.RetryAfter <= 0 {
				t.Errorf("limited without a wait: %+v", out)
			}
			if strings.Contains(out.Detail, "SECRET-BODY") || (err != nil && strings.Contains(err.Error(), "SECRET-BODY")) {
				t.Errorf("GitHub's answer shows: %q, %v", out.Detail, err)
			}
		})
	}
}

func TestDispatchRefusesBadNames(t *testing.T) {
	f, d := newFakeActions(t)
	for _, c := range []struct{ repo, file string }{
		{"acme/app", "../../evil.yml"},
		{"acme/app", "mergepace.sh"},
		{"acme/app", ".github/workflows/mergepace.yml"},
		{"acme", "mergepace.yml"},
		{"acme/..", "mergepace.yml"},
	} {
		out, err := d.Dispatch(context.Background(), c.repo, c.file, startInputs)
		if err == nil || out.Result != launcher.ResultFailed {
			t.Errorf("Dispatch(%q, %q) = %+v, %v; want failed", c.repo, c.file, out, err)
		}
		if _, err := d.HasWorkflow(context.Background(), c.repo, c.file); err == nil {
			t.Errorf("HasWorkflow(%q, %q): no error", c.repo, c.file)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("bad names reached GitHub: %q", f.calls)
	}
}

// A request that got no answer may have started the workflow: pending.
func TestDispatchNoAnswerIsPending(t *testing.T) {
	f, d := newFakeActions(t)
	f.answer = func(w http.ResponseWriter) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("no hijacker")
		}
		conn, _, _ := hj.Hijack()
		conn.Close()
	}
	out, err := d.Dispatch(context.Background(), "acme/app", "mergepace.yml", startInputs)
	if err == nil || out.Result != launcher.ResultPending {
		t.Fatalf("got %+v, %v; want pending", out, err)
	}
}

// #1502: a start whose token can't be had is never sent, so it takes its
// count back: only the default-branch read stays counted.
func TestDispatchWithoutTokenIsNotCounted(t *testing.T) {
	f, d := newFakeActions(t)
	var tokens atomic.Int32
	d.Client.RepoToken = func(context.Context, string, string) (string, error) {
		if tokens.Add(1) > 1 {
			return "", context.Canceled
		}
		return "ghs_installation", nil
	}
	ctx := integration.WithCaller(context.Background(), "dispatch")
	out, err := d.Dispatch(ctx, "acme/app", "mergepace.yml", startInputs)
	if err == nil || out.Result != launcher.ResultFailed {
		t.Fatalf("got %+v, %v; want failed", out, err)
	}
	f.mu.Lock()
	calls := append([]string(nil), f.calls...)
	f.mu.Unlock()
	if len(calls) != 1 || calls[0] != "GET /repos/acme/app" {
		t.Fatalf("calls sent: %v, want only the repository read", calls)
	}
	found := false
	for _, u := range d.Client.Usage() {
		if u.Installation == "acme" {
			found = true
			if u.Calls["dispatch"] != 1 {
				t.Fatalf("calls counted: %v, want dispatch=1 (the start without a token isn't)", u.Calls)
			}
		}
	}
	if !found {
		t.Fatal("no usage for acme")
	}
}

// The package's only Actions writes are the dispatches call in dispatch.go,
// the rerun-failed-jobs call in rerun.go and the cancel of an ended merge
// train's runs in runcancel.go (design: "it has no other Actions write call,
// and a test enforces that"; the cancel: owner, 2026-12-24, #936). Writes go
// through send (or, for these three, their own request); no send names an
// Actions path, only dispatch.go names dispatches, only rerun.go names
// rerun-failed-jobs, only runcancel.go names cancel, and each makes exactly
// one POST of its own.
func TestNoOtherActionsWrite(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	src := map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src[name] = string(b)
	}
	for _, p := range actionsWriteProblems(src) {
		t.Error(p)
	}
}

// actionsWriteProblems lists where the package's sources (file name to
// text) break the rule of exactly three Actions writes.
func actionsWriteProblems(src map[string]string) []string {
	var out []string
	sendActions := regexp.MustCompile(`c\.send\([^\n]*actions`)
	owner := map[string]string{"dispatch.go": "/dispatches", "rerun.go": "rerun-failed-jobs", "runcancel.go": `"/cancel"`}
	for name, text := range src {
		if sendActions.MatchString(text) {
			out = append(out, name+" sends a write to an Actions path; the only Actions writes are dispatches (dispatch.go), rerun-failed-jobs (rerun.go) and cancel (runcancel.go)")
		}
		if mine, ok := owner[name]; ok {
			if n := strings.Count(text, "http.MethodPost"); n != 1 {
				out = append(out, fmt.Sprintf("%s makes %d POST requests; want only its one call", name, n))
			}
			if !strings.Contains(text, mine) {
				out = append(out, name+" doesn't name "+mine)
			}
			for _, m := range []string{"http.MethodPut", "http.MethodPatch", "http.MethodDelete", "c.send(", "Client.send("} {
				if strings.Contains(text, m) {
					out = append(out, name+" uses "+m+"; it may only make its one call")
				}
			}
		}
		for other, mine := range owner {
			if other != name && strings.Contains(text, mine) {
				out = append(out, name+" names "+mine+"; only "+other+" may")
			}
		}
	}
	slices.Sort(out)
	return out
}

// The rule fails when a fourth Actions write appears: here a send to an
// Actions path, and a second POST in rerun.go.
func TestActionsWriteRuleCatchesAThird(t *testing.T) {
	t.Parallel()
	ok := map[string]string{
		"dispatch.go":  "http.MethodPost /dispatches",
		"rerun.go":     "http.MethodPost rerun-failed-jobs",
		"runcancel.go": `http.MethodPost "/cancel"`,
		"other.go":     "c.send(ctx, http.MethodPost, path, nil, nil)",
	}
	if p := actionsWriteProblems(ok); len(p) != 0 {
		t.Fatalf("the three allowed calls were flagged: %v", p)
	}
	for name, bad := range map[string]map[string]string{
		"send to actions": {"dispatch.go": ok["dispatch.go"], "rerun.go": ok["rerun.go"], "runcancel.go": ok["runcancel.go"],
			"cancel.go": "c.send(ctx, http.MethodPost, repoPath(o, r)+\"/actions/runs/1/cancel\", nil, nil)"},
		"second POST": {"dispatch.go": ok["dispatch.go"], "rerun.go": ok["rerun.go"] + " http.MethodPost", "runcancel.go": ok["runcancel.go"]},
		"stray name":  {"dispatch.go": ok["dispatch.go"], "rerun.go": ok["rerun.go"], "runcancel.go": ok["runcancel.go"], "x.go": "rerun-failed-jobs"},
		"stray cancel": {"dispatch.go": ok["dispatch.go"], "rerun.go": ok["rerun.go"], "runcancel.go": ok["runcancel.go"],
			"y.go": `path + "/cancel"`},
	} {
		if len(actionsWriteProblems(bad)) == 0 {
			t.Errorf("%s: a third Actions write wasn't flagged", name)
		}
	}
}
