package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/savework"
)

// #1471: a pull request opened from a saved branch isn't work handed in: it
// isn't among the open ones (so it gets no reviewer), holds no files and
// counts as nobody's, whether it was listed or came with a webhook. The same
// name in a fork is an ordinary pull request.
func TestSavedBranchPullRequestIsLeftOut(t *testing.T) {
	saved := savework.BranchFor("#1", "l1", time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC))
	f := baseFake()
	f.open = []github.PullRequest{samePull(7, saved, "alice", 10), samePull(8, "feat/8", "alice", 10)}
	r := newRouter(t, f)
	open := func() (numbers []int) {
		t.Helper()
		pulls, err := r.OpenPulls(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pulls {
			numbers = append(numbers, p.Number)
		}
		return numbers
	}
	if got := open(); len(got) != 1 || got[0] != 8 {
		t.Fatalf("open pull requests %v, want only 8", got)
	}
	if snap, err := r.readSnapshot(context.Background(), "acme/app"); err != nil || len(snap.inFlight) != 1 || snap.inFlight[0].PR != 8 {
		t.Errorf("files held by %+v, %v, want only 8's", snap.inFlight, err)
	}
	r.Changed("acme/app", Change{Pull: &codehost.Change{Number: 9, State: codehost.ChangeOpen, Head: saved, Updated: time.Now()}})
	if got := open(); len(got) != 1 {
		t.Errorf("after its webhook: %v, want only 8", got)
	}
	if fork := (codehost.Change{Head: saved, FromFork: true}); fromSaved(fork) {
		t.Error("a fork's branch of that name counts as a saved branch")
	}
}
