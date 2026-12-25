package route

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// branchPull is a pull request of acme/app on branch, merged an hour ago
// (state "closed", as the API says) or still open.
func branchPull(n int, branch string, isOpen bool) github.PullRequest {
	p := merged(1)
	p.Number = n
	p.Head.Ref = branch
	repo := &github.Repo{FullName: "acme/app"}
	p.Head.Repo, p.Base.Repo = repo, repo
	p.State = "closed"
	if isOpen {
		p.State, p.MergedAt = "open", nil
	}
	return p
}

// plainReserved is a router where the task "today-line" (no issue) has
// api/openapi.yaml reserved, which #10 needs, and pulls are as given.
func plainReserved(t *testing.T, w *memWaits, at *time.Time, open, recent []github.PullRequest) *Router {
	t.Helper()
	f := baseFake()
	f.open, f.files = open, map[int][]string{}
	f.recent = recent
	w.rows = append(w.rows, PRWait{Task: "today-line", PR: 7, File: "api/openapi.yaml", SavedAt: at.Add(-2 * time.Hour), ReservedAt: *at})
	return waitRouter(t, f, w, at)
}

// A file reserved for a task with no issue is free once that task's own
// pull request has merged (#1001); while the task goes on (a pull request
// of its is open) or nothing says its work ended, it stays reserved.
func TestReservationOfPlainTaskEndsWithItsPull(t *testing.T) {
	t.Parallel()
	at := now

	w := &memWaits{}
	r := plainReserved(t, w, &at, nil, []github.PullRequest{branchPull(20, "today-line", false)})
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" || skipOf(got, "#10") != nil {
		t.Fatalf("after the merge: next %+v, want #10", got)
	}
	if w.count() != 0 {
		t.Fatalf("rows %+v, want the reservation ended", w.rows)
	}

	for name, c := range map[string]struct{ open, recent []github.PullRequest }{
		"a new pull request is open": {[]github.PullRequest{branchPull(21, "today-line", true)}, []github.PullRequest{branchPull(20, "today-line", false)}},
		"no pull request is known":   {nil, nil},
		"another task's pull merged": {nil, []github.PullRequest{branchPull(20, "other-task", false)}},
	} {
		w := &memWaits{}
		r := plainReserved(t, w, &at, c.open, c.recent)
		got := next(t, r, "octo/b1")
		if s := skipOf(got, "#10"); s == nil || s.Kind != SkipFiles {
			t.Fatalf("%s: next %+v, want #10 held by the reservation", name, got)
		}
		if w.count() != 1 {
			t.Fatalf("%s: rows %+v, want the reservation kept", name, w.rows)
		}
	}
}
