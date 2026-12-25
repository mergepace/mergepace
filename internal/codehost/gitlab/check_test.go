package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.CheckReporter = (*Adapter)(nil)

// statusFake answers POST /projects/:id/statuses/:sha and records what it
// was sent and every path asked.
type statusFake struct {
	mu     sync.Mutex
	bodies []map[string]any
	paths  []string
}

func (f *statusFake) handle(t *testing.T) func(http.ResponseWriter, *http.Request, string) bool {
	return func(w http.ResponseWriter, r *http.Request, p string) bool {
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+p)
		f.mu.Unlock()
		switch {
		case p == "/projects/101/pipelines":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":5,"status":"success","sha":"` + headSHA + `","ref":"main"}]`))
			return true
		case strings.Contains(p, "/statuses/"):
		default:
			return false
		}
		if r.Method != http.MethodPost {
			t.Errorf("status sent as %s; want POST", r.Method)
		}
		if strings.HasPrefix(p, "/projects/404/") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"404 Commit Not Found ` + token + `"}`))
			return true
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("status body: %v", err)
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
		return true
	}
}

func TestReportCheckMapsEachState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   codehost.CheckState
		want string
	}{
		{codehost.CheckPending, "pending"},
		{codehost.CheckPass, "success"},
		{codehost.CheckFail, "failed"},
		{"", "failed"},
		{"passed", "failed"}, // unknown: fail closed, never a pass
	} {
		f := &statusFake{}
		srv, _ := fakeGitLabWith(t, f.handle(t))
		a := newAdapter(t, srv)
		err := a.ReportCheck(context.Background(), "101", headSHA,
			codehost.Check{State: tc.in, Title: "Ready to merge", URL: "https://mergepace.example/x"})
		if err != nil {
			t.Fatalf("ReportCheck(%q) = %v", tc.in, err)
		}
		if len(f.bodies) != 1 {
			t.Fatalf("ReportCheck(%q) sent %d statuses; want 1", tc.in, len(f.bodies))
		}
		b := f.bodies[0]
		if b["name"] != "mergepace" || b["state"] != tc.want || b["description"] != "Ready to merge" || b["target_url"] != "https://mergepace.example/x" {
			t.Errorf("ReportCheck(%q) sent %v; want name mergepace, state %s", tc.in, b, tc.want)
		}
		if want := "POST /projects/101/statuses/" + headSHA; f.paths[0] != want {
			t.Errorf("sent to %q; want %q", f.paths[0], want)
		}
	}
}

func TestReportCheckLeavesOutAnEmptyLink(t *testing.T) {
	t.Parallel()
	f := &statusFake{}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	if err := a.ReportCheck(context.Background(), "101", headSHA, codehost.Check{State: codehost.CheckPass, Title: "ok", URL: "javascript:x"}); err != nil {
		t.Fatal(err)
	}
	if _, has := f.bodies[0]["target_url"]; has {
		t.Errorf("sent %v; a link that isn't a web address must be left out", f.bodies[0])
	}
}

func TestReportCheckShortensALongSummary(t *testing.T) {
	t.Parallel()
	f := &statusFake{}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	long := strings.Repeat("é line\n", 200)
	if err := a.ReportCheck(context.Background(), "101", headSHA, codehost.Check{State: codehost.CheckFail, Title: "Waiting", Summary: long}); err != nil {
		t.Fatal(err)
	}
	d, _ := f.bodies[0]["description"].(string)
	if n := len([]rune(d)); n == 0 || n > 255 || !strings.HasPrefix(d, "Waiting é line é line") || !strings.HasSuffix(d, "…") || strings.Contains(d, "\n") {
		t.Errorf("description = %q (%d characters); want one line of at most 255 ending in …", d, n)
	}
}

func TestReportCheckRefusalsSayWhatToDo(t *testing.T) {
	t.Parallel()
	f := &statusFake{}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	for repo, words := range map[string]string{
		"403": "api scope",
		"404": "doesn't know this repository or commit",
	} {
		err := a.ReportCheck(context.Background(), repo, headSHA, codehost.Check{State: codehost.CheckPass, Title: "ok"})
		if err == nil || !strings.Contains(err.Error(), words) || strings.Contains(err.Error(), token) {
			t.Errorf("project %s: error = %v; want one saying %q and holding no token", repo, err, words)
		}
	}
}

func TestReportCheckSendsNothingForABadTarget(t *testing.T) {
	t.Parallel()
	f := &statusFake{}
	srv, hits := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	for _, c := range [][2]string{{"top/app", headSHA}, {"101", "not-a-sha"}, {"101", "../x"}} {
		if err := a.ReportCheck(context.Background(), c[0], c[1], codehost.Check{State: codehost.CheckPass}); err == nil {
			t.Errorf("ReportCheck(%q, %q) = nil; want an error", c[0], c[1])
		}
	}
	if hits.Load() != 0 {
		t.Errorf("made %d calls; want none", hits.Load())
	}
}

// Mergepace's own status must never count as CI: runs come from pipelines
// only, so posting the status changes nothing BranchRuns reads.
func TestMergepaceStatusDoesNotChangeBranchRuns(t *testing.T) {
	t.Parallel()
	f := &statusFake{}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	before, err := a.BranchRuns(context.Background(), "101", "main", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ReportCheck(context.Background(), "101", headSHA, codehost.Check{State: codehost.CheckFail, Title: "no"}); err != nil {
		t.Fatal(err)
	}
	after, err := a.BranchRuns(context.Background(), "101", "main", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || len(after) != 1 || before[0] != after[0] {
		t.Errorf("runs before %v, after %v; want the same", before, after)
	}
	for _, p := range f.paths {
		if strings.Contains(p, "/statuses") && strings.HasPrefix(p, "GET") {
			t.Errorf("the adapter read commit statuses (%s); it must leave out mergepace", p)
		}
	}
}

// transitionFake keeps the state of the "mergepace" status like GitLab
// does: a new status starts when none is pending or running; a pending one
// may go to running, canceled, success or failed; a running one only to
// canceled, success or failed. Everything else is refused with 400.
type transitionFake struct {
	mu     sync.Mutex
	state  string
	sent   []string
	refuse string // a state always refused with 400, as another rule would
}

func (f *transitionFake) allowed(got string) bool {
	if got == f.refuse {
		return false
	}
	switch f.state {
	case "pending":
		return got != "pending"
	case "running":
		return got != "pending" && got != "running"
	}
	return true // no waiting status: a new one starts
}

func (f *transitionFake) handle(t *testing.T) func(http.ResponseWriter, *http.Request, string) bool {
	return func(w http.ResponseWriter, r *http.Request, p string) bool {
		if !strings.Contains(p, "/statuses/") {
			return false
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got, _ := body["state"].(string)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.sent = append(f.sent, got)
		w.Header().Set("Content-Type", "application/json")
		if !f.allowed(got) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"Cannot transition status via :enqueue from :` + f.state + `"}`))
			return true
		}
		f.state = got
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
		return true
	}
}

func TestReportCheckPostsAgainWhileItWaits(t *testing.T) {
	t.Parallel()
	f := &transitionFake{}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	titles := []string{"Needs a person", "Needs a reviewer agent", "Needs a person", "Needs a person again", "Needs a reviewer agent", "Needs a person"}
	for _, title := range titles {
		err := a.ReportCheck(context.Background(), "101", headSHA,
			codehost.Check{State: codehost.CheckPending, Title: title})
		if err != nil {
			t.Fatalf("ReportCheck(%q) = %v (sent %v)", title, err, f.sent)
		}
		if f.state != "pending" {
			t.Fatalf("after %q the status is %q; want pending", title, f.state)
		}
	}
	for _, s := range f.sent {
		if s == "success" {
			t.Errorf("a pass was sent while the check waited: %v", f.sent)
		}
	}
}

func TestReportCheckRunningStatusCanChangeItsWords(t *testing.T) {
	t.Parallel()
	f := &transitionFake{state: "running"}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	if err := a.ReportCheck(context.Background(), "101", headSHA,
		codehost.Check{State: codehost.CheckPending, Title: "New words"}); err != nil {
		t.Fatalf("ReportCheck = %v (sent %v)", err, f.sent)
	}
	if f.state != "pending" {
		t.Errorf("status = %q; want pending", f.state)
	}
	for _, s := range f.sent {
		if s == "success" {
			t.Errorf("a pass was sent: %v", f.sent)
		}
	}
}

func TestReportCheckRefusalOfAWaitingCheckIsStillAnError(t *testing.T) {
	t.Parallel()
	f := &transitionFake{state: "pending", refuse: "canceled"}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	err := a.ReportCheck(context.Background(), "101", headSHA,
		codehost.Check{State: codehost.CheckPending, Title: "Needs a person"})
	if err == nil {
		t.Fatal("the old status could not be ended, yet no error")
	}
	for _, s := range f.sent {
		if s == "success" {
			t.Errorf("a pass was sent: %v", f.sent)
		}
	}
}

func TestReportCheckOtherRefusalsAreNotRetried(t *testing.T) {
	t.Parallel()
	f := &transitionFake{state: "success"}
	srv, _ := fakeGitLabWith(t, f.handle(t))
	a := newAdapter(t, srv)
	// A failed check refused with 400 is an error and sent once, as failed.
	f.refuse = "failed"
	if err := a.ReportCheck(context.Background(), "101", headSHA,
		codehost.Check{State: codehost.CheckFail, Title: "No"}); err == nil {
		t.Fatal("a refused failed check gave no error")
	}
	if len(f.sent) != 1 || f.sent[0] != "failed" {
		t.Errorf("sent %v; want one failed", f.sent)
	}
}
