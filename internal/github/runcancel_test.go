package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/launcher/startevent"
)

const (
	cancelSHA   = "1111111111111111111111111111111111111111"
	otherSHA    = "2222222222222222222222222222222222222222"
	cancelTrain = "mergepace/train/7"
)

// cancelFake lists runs (as GitHub would for any query: the client must
// check each itself) and answers every cancel with status; it records
// every request.
func cancelFake(t *testing.T, listStatus, status int, runs []cancelRun) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method == http.MethodGet {
			if listStatus != http.StatusOK {
				http.Error(w, `{"message":"SECRET-BODY"}`, listStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
			return
		}
		if status >= 400 {
			http.Error(w, `{"message":"SECRET-BODY"}`, status)
			return
		}
		w.WriteHeader(status)
	}))
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: func(context.Context, string, string) (string, error) { return "ghs_installation", nil }}
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

// Only the queued and running runs of exactly the train's branch and head
// are stopped: never a finished one, one on another branch (main, a pull
// request's) or of another commit, or one whose branch or commit isn't
// given.
func TestCancelBranchRunsOnlyExactMatches(t *testing.T) {
	t.Parallel()
	runs := []cancelRun{
		{ID: 1, Status: "in_progress", HeadBranch: cancelTrain, HeadSHA: cancelSHA},
		{ID: 2, Status: "queued", HeadBranch: cancelTrain, HeadSHA: cancelSHA},
		{ID: 3, Status: "completed", HeadBranch: cancelTrain, HeadSHA: cancelSHA},
		{ID: 4, Status: "in_progress", HeadBranch: "main", HeadSHA: cancelSHA},
		{ID: 5, Status: "in_progress", HeadBranch: "feature", HeadSHA: cancelSHA},
		{ID: 6, Status: "in_progress", HeadBranch: cancelTrain, HeadSHA: otherSHA},
		{ID: 7, Status: "queued", HeadBranch: "mergepace/train/8", HeadSHA: cancelSHA},
		{ID: 8, Status: "in_progress", HeadSHA: cancelSHA},
		{ID: 9, Status: "in_progress", HeadBranch: cancelTrain},
		{ID: 10, Status: "waiting", HeadBranch: cancelTrain, HeadSHA: cancelSHA},
	}
	c, calls := cancelFake(t, http.StatusOK, http.StatusAccepted, runs)
	n, err := c.CancelBranchRuns(context.Background(), "acme", "app", cancelTrain, cancelSHA)
	if err != nil || n != 3 {
		t.Fatalf("CancelBranchRuns = %d, %v; want 3", n, err)
	}
	want := []string{
		"GET /repos/acme/app/actions/runs",
		"POST /repos/acme/app/actions/runs/1/cancel",
		"POST /repos/acme/app/actions/runs/2/cancel",
		"POST /repos/acme/app/actions/runs/10/cancel",
	}
	if got := calls(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// No permission, on the read or the stop, is ErrCancelNotAllowed, and
// nothing more is asked; a run that finished meanwhile (409) is no error;
// anything else is an error that never shows GitHub's answer.
func TestCancelBranchRunsAnswers(t *testing.T) {
	t.Parallel()
	two := []cancelRun{
		{ID: 1, Status: "in_progress", HeadBranch: cancelTrain, HeadSHA: cancelSHA},
		{ID: 2, Status: "queued", HeadBranch: cancelTrain, HeadSHA: cancelSHA},
	}
	for _, c := range []struct {
		name               string
		list, cancel       int
		wantN, wantPosts   int
		notAllowed, failed bool
	}{
		{"list forbidden", http.StatusForbidden, http.StatusAccepted, 0, 0, true, false},
		{"list not found", http.StatusNotFound, http.StatusAccepted, 0, 0, true, false},
		{"cancel forbidden", http.StatusOK, http.StatusForbidden, 0, 1, true, false},
		{"finished meanwhile", http.StatusOK, http.StatusConflict, 0, 2, false, false},
		{"server error", http.StatusOK, http.StatusInternalServerError, 0, 1, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cl, calls := cancelFake(t, c.list, c.cancel, two)
			n, err := cl.CancelBranchRuns(context.Background(), "acme", "app", cancelTrain, cancelSHA)
			if n != c.wantN || errors.Is(err, ErrCancelNotAllowed) != c.notAllowed || (err != nil && !c.notAllowed) != c.failed {
				t.Fatalf("got %d, %v", n, err)
			}
			if err != nil && strings.Contains(err.Error(), "SECRET-BODY") {
				t.Errorf("GitHub's answer shows: %v", err)
			}
			posts := 0
			for _, call := range calls() {
				if strings.HasPrefix(call, "POST ") {
					posts++
				}
			}
			if posts != c.wantPosts {
				t.Errorf("%d stops asked, want %d: %q", posts, c.wantPosts, calls())
			}
		})
	}
}

// A branch or commit not named exactly asks GitHub nothing.
func TestCancelBranchRunsRefusesBadInput(t *testing.T) {
	t.Parallel()
	c, calls := cancelFake(t, http.StatusOK, http.StatusAccepted, nil)
	for _, in := range [][4]string{
		{"acme", "app", "", cancelSHA},
		{"acme", "app", cancelTrain, ""},
		{"acme", "app", cancelTrain, "1111"},
		{"acme", "..", cancelTrain, cancelSHA},
	} {
		if _, err := c.CancelBranchRuns(context.Background(), in[0], in[1], in[2], in[3]); err == nil {
			t.Errorf("CancelBranchRuns(%q) = nil error", in)
		}
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("bad input reached GitHub: %q", got)
	}
}

// stopFake answers GET .../actions/runs/{id} with runs[id] (404 when it
// has none) and every cancel with cancel; it records every request.
func stopFake(t *testing.T, getStatus, cancel int, runs map[string]stopRun) (*Dispatcher, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method == http.MethodGet {
			run, ok := runs[strings.TrimPrefix(r.URL.Path, "/repos/acme/app/actions/runs/")]
			switch {
			case getStatus != http.StatusOK:
				http.Error(w, `{"message":"SECRET-BODY"}`, getStatus)
			case !ok:
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			default:
				_ = json.NewEncoder(w).Encode(run)
			}
			return
		}
		if cancel >= 400 {
			http.Error(w, `{"message":"SECRET-BODY"}`, cancel)
			return
		}
		w.WriteHeader(cancel)
	}))
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: func(context.Context, string, string) (string, error) { return "ghs_installation", nil }}
	return &Dispatcher{Client: c}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

var _ startevent.RunStopper = (*Dispatcher)(nil)

// #1016: StopRun stops only the run it is named, and only when GitHub
// shows it was started from the launcher's own file with workflow_dispatch
// and still runs; another run of the same workflow goes on.
func TestStopRunStopsOnlyThatRun(t *testing.T) {
	t.Parallel()
	runs := map[string]stopRun{
		"11": {ID: 11, Status: "in_progress", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml"},
		"12": {ID: 12, Status: "queued", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml"},
		"13": {ID: 13, Status: "completed", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml"},
		"14": {ID: 14, Status: "in_progress", Event: "push", Path: ".github/workflows/mergepace.yml"},
		"15": {ID: 15, Status: "in_progress", Event: "workflow_dispatch", Path: ".github/workflows/deploy.yml"},
		"16": {ID: 99, Status: "in_progress", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml"},
		"17": {ID: 17, Status: "in_progress", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml@refs/heads/main"},
		"18": {ID: 18, Status: "in_progress", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml.bak"},
	}
	for _, c := range []struct {
		run  string
		want bool
	}{
		{"11", true}, {"13", false}, {"14", false}, {"15", false}, {"16", false}, {"17", true}, {"18", false},
	} {
		d, calls := stopFake(t, http.StatusOK, http.StatusAccepted, runs)
		stopped, err := d.StopRun(context.Background(), "acme/app", "mergepace.yml", c.run)
		if err != nil || stopped != c.want {
			t.Errorf("run %s: StopRun = %v, %v; want %v", c.run, stopped, err, c.want)
		}
		want := []string{"GET /repos/acme/app/actions/runs/" + c.run}
		if c.want {
			want = append(want, "POST /repos/acme/app/actions/runs/"+c.run+"/cancel")
		}
		if got := calls(); !slices.Equal(got, want) {
			t.Errorf("run %s: calls %v, want %v (run 12 must never be stopped)", c.run, got, want)
		}
	}
}

// Refusals and failures say what happened in plain words, never with
// GitHub's answer; a run that finished meanwhile is no error; a run ID or
// file that isn't exact asks GitHub nothing.
func TestStopRunAnswers(t *testing.T) {
	t.Parallel()
	runs := map[string]stopRun{"11": {ID: 11, Status: "in_progress", Event: "workflow_dispatch", Path: ".github/workflows/mergepace.yml"}}
	for _, c := range []struct {
		name           string
		get, cancel    int
		repo, file, id string
		notAllowed     bool
		wantErr        bool
		calls          int
	}{
		{name: "finished meanwhile", get: 200, cancel: http.StatusConflict, repo: "acme/app", file: "mergepace.yml", id: "11", calls: 2},
		{name: "cancel refused", get: 200, cancel: http.StatusForbidden, repo: "acme/app", file: "mergepace.yml", id: "11", notAllowed: true, wantErr: true, calls: 2},
		{name: "read refused", get: http.StatusForbidden, cancel: 202, repo: "acme/app", file: "mergepace.yml", id: "11", notAllowed: true, wantErr: true, calls: 1},
		{name: "read failed", get: http.StatusBadGateway, cancel: 202, repo: "acme/app", file: "mergepace.yml", id: "11", wantErr: true},
		{name: "no run ID", get: 200, cancel: 202, repo: "acme/app", file: "mergepace.yml", id: "", wantErr: true},
		{name: "run ID not a number", get: 200, cancel: 202, repo: "acme/app", file: "mergepace.yml", id: "11/../12", wantErr: true},
		{name: "run ID with zeros", get: 200, cancel: 202, repo: "acme/app", file: "mergepace.yml", id: "011", wantErr: true},
		{name: "bad file", get: 200, cancel: 202, repo: "acme/app", file: "../x.yml", id: "11", wantErr: true},
		{name: "bad repo", get: 200, cancel: 202, repo: "acme", file: "mergepace.yml", id: "11", wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, calls := stopFake(t, c.get, c.cancel, runs)
			stopped, err := d.StopRun(context.Background(), c.repo, c.file, c.id)
			if stopped || (err != nil) != c.wantErr || errors.Is(err, ErrCancelNotAllowed) != c.notAllowed {
				t.Fatalf("StopRun = %v, %v", stopped, err)
			}
			if err != nil && (strings.Contains(err.Error(), "SECRET-BODY") || strings.Contains(err.Error(), "ghs_")) {
				t.Fatalf("error shows GitHub's answer or a token: %v", err)
			}
			if c.calls > 0 {
				if got := calls(); len(got) != c.calls {
					t.Fatalf("calls %v, want %d", got, c.calls)
				}
			} else if c.name != "read failed" && len(calls()) != 0 {
				t.Fatalf("asked GitHub: %v", calls())
			}
		})
	}
}
