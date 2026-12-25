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
