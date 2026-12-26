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

// splitRun is how a red train of 6 on the fake host with one pull request
// that breaks it went: the pull requests merged and blamed, the fix starts
// and every train branch made.
type splitRun struct {
	breaking int
	prs      []int
	merged   []int
	blamed   []mergequeue.Blamed
	fixes    []string
	branches []string
}

// runSplit builds a train of 6 pull requests on the fake host, the 4th of
// which breaks CI on any train branch holding it, and tests it as Mergepace
// does down to the last part (each part built from main's head at the
// time). guess says whether a red train looks for the likely culprit: the
// failed test's file is the breaking pull request's own test file.
func runSplit(t *testing.T, guess bool) splitRun {
	t.Helper()
	ctx := context.Background()
	clk := &clock{t: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	t.Cleanup(h.Close)
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	var out splitRun
	for i := 1; i <= 6; i++ {
		out.prs = append(out.prs, openPull(t, h, "acme/app", fmt.Sprintf("feat/%d", i), fmt.Sprintf("a/f%d.go", i), fmt.Sprintf("a/f%d_test.go", i)))
	}
	out.breaking = out.prs[3]

	host, repo := fakeHostAdapter(t, h, clk, "acme/app")
	changes, err := host.OpenChanges(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ready []mergequeue.Ready
	heads := map[int]string{}
	files := map[int][]string{}
	for _, c := range changes {
		heads[c.Number] = c.HeadSHA
		f, err := host.ChangeFiles(ctx, repo.ID, c.Number)
		if err != nil {
			t.Fatal(err)
		}
		files[c.Number] = f.Paths
		ready = append(ready, mergequeue.Ready{Number: c.Number, Head: c.HeadSHA, Since: clk.now().Add(time.Duration(c.Number) * time.Minute)})
	}
	mainHead := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.repos["acme/app"].mainSHA
	}
	// CI on a train branch: red when it holds the breaking pull request,
	// in its own test file.
	red := func(branch string) bool {
		got, ok := h.branchHeads("acme/app", branch)
		if !ok {
			t.Fatalf("%s is gone before its CI finished", branch)
		}
		return slices.Contains(got, heads[out.breaking])
	}
	failed := []mergequeue.Failure{{Job: "test", Test: "TestF4", File: "a/f4_test.go"}}

	tr := mergequeue.Train{Host: host, Fix: func(_ context.Context, pr int, why string) {
		out.fixes = append(out.fixes, fmt.Sprintf("#%d %s", pr, why))
	}}
	b, err := tr.Build(ctx, repo.ID, 1, mainHead(), 6, ready)
	if err != nil || len(b.Pulls) != 6 {
		t.Fatalf("the train: %+v %v", b, err)
	}
	run := b.Running("main", clk.now())
	for n := 2; n < 20; n++ {
		out.branches = append(out.branches, run.Branch)
		var next mergequeue.Next
		if red(run.Branch) {
			suspect := 0
			if guess {
				pulls := slices.Clone(run.Pulls)
				for i := range pulls {
					pulls[i].Files = files[pulls[i].Number]
				}
				suspect = mergequeue.Suspect(pulls, failed)
			}
			next = run.Red("test", suspect)
			tr.End(ctx, repo.ID, run.Branch)
			if next.Blamed != nil {
				tr.Blame(ctx, *next.Blamed)
				run.Blamed = append(run.Blamed, *next.Blamed)
			}
		} else {
			l := &simLander{ctx: ctx, host: host, repoID: repo.ID, cur: mainHead(), merged: &out.merged}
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
	out.blamed = run.Blamed
	for _, br := range out.branches {
		if _, ok := h.branchHeads("acme/app", br); ok {
			t.Errorf("%s is still there", br)
		}
	}
	open, err := host.OpenChanges(ctx, repo.ID)
	if err != nil || len(open) != 1 || open[0].Number != out.breaking {
		t.Errorf("open after the split: %+v %v, want only #%d", open, err, out.breaking)
	}
	return out
}

// check is what both ways of testing apart end with: the other 5 merged in
// train order, and the breaking pull request blamed once, with its fix
// start "failed in train: test".
func (r splitRun) check(t *testing.T, merged []int) {
	t.Helper()
	if !slices.Equal(r.merged, merged) {
		t.Fatalf("merged %v, want %v", r.merged, merged)
	}
	if want := []string{fmt.Sprintf("#%d failed in train: test", r.breaking)}; !slices.Equal(r.fixes, want) {
		t.Errorf("fix starts %q, want %q", r.fixes, want)
	}
	if len(r.blamed) != 1 || r.blamed[0].Number != r.breaking {
		t.Errorf("blamed %+v", r.blamed)
	}
}

// A merge train of 6 on the fake host with one pull request that breaks
// it. With no likely culprit (#5871), the red train splits in halves, each
// built from main's head at the time, down to that pull request tested
// alone, twice: [1-6], [1-3], [4-6], [4,5], [4], [4] again, [5], [6]. When
// the failed test's file is the breaking pull request's (#1169), the other
// 5 are tested together first and it alone after them, twice: [1-6],
// [1,2,3,5,6], [4], [4] again, at most 4 test runs. Either way it leaves
// the train with a fix start "failed in train: test", the other 5 merge in
// train order and every train branch is deleted.
func TestTrainSplitOnTheFakeHost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		guess bool
		most  int
	}{{false, 8}, {true, 4}} {
		r := runSplit(t, c.guess)
		r.check(t, []int{r.prs[0], r.prs[1], r.prs[2], r.prs[4], r.prs[5]})
		if len(r.branches) > c.most || !c.guess && len(r.branches) != c.most {
			t.Errorf("guess %v: %d trains, want %d at most: %v", c.guess, len(r.branches), c.most, r.branches)
		}
	}
}
