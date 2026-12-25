package sim

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// simLander lands a train's pull requests on the fake host's main: each
// merged at exactly its head through the GitHub adapter. The fake host
// doesn't keep main's files, so main's head after each merge stands for
// the train commit it now holds (After), as Land checks.
type simLander struct {
	ctx    context.Context
	host   *githubhost.Adapter
	repoID string
	cur    string
	merged *[]int
}

func (l *simLander) BaseHead(context.Context) (string, error) { return l.cur, nil }

func (l *simLander) Merge(ctx context.Context, p mergequeue.TrainPull) error {
	if err := l.host.Merge(ctx, l.repoID, p.Number, p.Head); err != nil {
		return err
	}
	*l.merged = append(*l.merged, p.Number)
	l.cur = p.After
	return nil
}

// A merge train of 6 on the fake host with one pull request that breaks
// it (#5871): the red train splits in halves, each built from main's head
// at the time, down to that pull request tested alone, twice. It leaves
// the train with a fix start "failed in train: test"; the other 5 merge,
// in train order; every train branch is deleted.
func TestTrainSplitOnTheFakeHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := &clock{t: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	var prs []int
	for i := 1; i <= 6; i++ {
		prs = append(prs, openPull(t, h, "acme/app", fmt.Sprintf("feat/%d", i), fmt.Sprintf("a/f%d.go", i)))
	}
	breaking := prs[3]

	host, repo := fakeHostAdapter(t, h, clk, "acme/app")
	changes, err := host.OpenChanges(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ready []mergequeue.Ready
	heads := map[int]string{}
	for _, c := range changes {
		heads[c.Number] = c.HeadSHA
		ready = append(ready, mergequeue.Ready{Number: c.Number, Head: c.HeadSHA, Since: clk.now().Add(time.Duration(c.Number) * time.Minute)})
	}
	mainHead := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.repos["acme/app"].mainSHA
	}
	// CI on a train branch: red when it holds the breaking pull request.
	red := func(branch string) bool {
		got, ok := h.branchHeads("acme/app", branch)
		if !ok {
			t.Fatalf("%s is gone before its CI finished", branch)
		}
		return slices.Contains(got, heads[breaking])
	}

	var fixes []string
	tr := mergequeue.Train{Host: host, Fix: func(_ context.Context, pr int, why string) {
		fixes = append(fixes, fmt.Sprintf("#%d %s", pr, why))
	}}
	b, err := tr.Build(ctx, repo.ID, 1, mainHead(), 6, ready)
	if err != nil || len(b.Pulls) != 6 {
		t.Fatalf("the train: %+v %v", b, err)
	}
	run := b.Running("main", clk.now())
	var merged []int
	var branches []string
	for n := 2; n < 20; n++ {
		branches = append(branches, run.Branch)
		var next mergequeue.Next
		if red(run.Branch) {
			next = run.Red("test")
			tr.End(ctx, repo.ID, run.Branch)
			if next.Blamed != nil {
				tr.Blame(ctx, *next.Blamed)
				run.Blamed = append(run.Blamed, *next.Blamed)
			}
		} else {
			l := &simLander{ctx: ctx, host: host, repoID: repo.ID, cur: mainHead(), merged: &merged}
			landed := tr.Land(ctx, repo.ID, run, true, l)
			if landed.Stop != mergequeue.StopNone {
				t.Fatalf("train %d stopped: %s %v", run.Number, landed.Stop, landed.Err)
			}
			next = run.Green()
		}
		if len(next.Halves) == 0 {
			break
		}
		half, err := tr.BuildHalf(ctx, repo.ID, n, mainHead(), next.Halves[0])
		if err != nil || half.Branch == "" {
			t.Fatalf("half %d: %+v %v", n, half, err)
		}
		run = half.Half("main", clk.now(), next.Halves[1:], next.RetryCheck, run)
	}
	if want := []int{prs[0], prs[1], prs[2], prs[4], prs[5]}; !slices.Equal(merged, want) {
		t.Fatalf("merged %v, want %v", merged, want)
	}
	if want := []string{fmt.Sprintf("#%d failed in train: test", breaking)}; !slices.Equal(fixes, want) {
		t.Errorf("fix starts %q, want %q", fixes, want)
	}
	if len(run.Blamed) != 1 || run.Blamed[0].Number != breaking {
		t.Errorf("blamed %+v", run.Blamed)
	}
	// [1-6], [1-3], [4-6], [4,5], [4], [4] again, [5], [6].
	if len(branches) != 8 {
		t.Errorf("%d trains, want 8: %v", len(branches), branches)
	}
	for _, br := range branches {
		if _, ok := h.branchHeads("acme/app", br); ok {
			t.Errorf("%s is still there", br)
		}
	}
	open, err := host.OpenChanges(ctx, repo.ID)
	if err != nil || len(open) != 1 || open[0].Number != breaking {
		t.Errorf("open after the split: %+v %v, want only #%d", open, err, breaking)
	}
}
