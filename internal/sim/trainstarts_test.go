package sim

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
)

// A merge train built through the GitHub adapter starts CI once (#1168), on
// a fake host whose CI runs on every branch: each push to the train branch
// would start a run, so the branch and its merges carry "[skip ci]" and
// only the last commit, made once every pull request was tried, doesn't.
// That holds for 2 and 6 pull requests, when the last one in line
// conflicts, and for a half of a red train. A green train still lands
// through the tree check after each merge.
func TestOneCIStartPerTrain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		n     int
		clash bool // the last pull request changes the first one's file
		half  int  // > 0: build a half of the first half pull requests
		want  int  // pull requests in the train
	}{
		{name: "2 pull requests", n: 2, want: 2},
		{name: "6 pull requests", n: 6, want: 6},
		{name: "the last one conflicts", n: 6, clash: true, want: 5},
		{name: "a half", n: 6, half: 3, want: 3},
		{name: "one tested alone", n: 2, half: 1, want: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			clk := &clock{t: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
			h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
			defer h.Close()
			h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
			for i := 1; i <= c.n; i++ {
				file := fmt.Sprintf("a/f%d.go", i)
				if c.clash && i == c.n {
					file = "a/f1.go"
				}
				openPull(t, h, "acme/app", fmt.Sprintf("feat/%d", i), file)
			}
			host, repo := fakeHostAdapter(t, h, clk, "acme/app")
			changes, err := host.OpenChanges(ctx, repo.ID)
			if err != nil {
				t.Fatal(err)
			}
			var ready []mergequeue.Ready
			for _, ch := range changes {
				files, err := host.ChangeFiles(ctx, repo.ID, ch.Number)
				if err != nil {
					t.Fatal(err)
				}
				ready = append(ready, mergequeue.Ready{Number: ch.Number, Head: ch.HeadSHA, Since: clk.now().Add(time.Duration(ch.Number) * time.Minute), Files: files.Paths})
			}
			h.mu.Lock()
			main := h.repos["acme/app"].mainSHA
			h.mu.Unlock()

			tr := mergequeue.Train{Host: host}
			var b mergequeue.Built
			if c.half > 0 {
				var pulls []mergequeue.TrainPull
				for _, r := range mergequeue.OldestReady(ready)[:c.half] {
					pulls = append(pulls, mergequeue.TrainPull{Number: r.Number, Head: r.Head})
				}
				b, err = tr.BuildHalf(ctx, repo.ID, 2, main, pulls)
			} else {
				b, err = tr.Build(ctx, repo.ID, 1, main, 6, ready)
			}
			if err != nil || len(b.Pulls) != c.want {
				t.Fatalf("built %+v, %v; want %d pull requests", b, err, c.want)
			}
			if n := h.branchCIStarts("acme/app", b.Branch); n != 1 {
				t.Errorf("%s started CI %d times, want once", b.Branch, n)
			}
			h.mu.Lock()
			head := h.repos["acme/app"].branches[b.Branch].head
			h.mu.Unlock()
			if head != b.Head {
				t.Errorf("the branch's head %s, want the commit CI tests %s", head, b.Head)
			}
			if same, err := host.SameTree(ctx, repo.ID, b.Head, b.Steps[len(b.Steps)-1]); err != nil || !same {
				t.Errorf("the commit CI tests holds other files than the last merge: %v, %v", same, err)
			}

			var merged []int
			run := b.Running("main", clk.now())
			l := &simLander{ctx: ctx, host: host, repoID: repo.ID, cur: main, merged: &merged}
			if landed := tr.Land(ctx, repo.ID, run, true, l); landed.Stop != mergequeue.StopNone || len(merged) != c.want {
				t.Errorf("landing: %s %v, merged %v", landed.Stop, landed.Err, merged)
			}
		})
	}
}
