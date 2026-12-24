package route

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/github"
)

// countFake counts each git host call by kind, around a fake.
type countFake struct {
	*fake
	mu    sync.Mutex
	calls map[string]int
}

func (c *countFake) note(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[kind]++
}

// took returns the calls counted so far and starts counting again.
func (c *countFake) took() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.calls
	c.calls = nil
	if out == nil {
		out = map[string]int{}
	}
	return out
}

func (c *countFake) DefaultBranch(ctx context.Context, o, n string) (string, error) {
	c.note("repo")
	return c.fake.DefaultBranch(ctx, o, n)
}
func (c *countFake) OpenIssues(ctx context.Context, o, n, label string) ([]github.Issue, error) {
	c.note("issues")
	return c.fake.OpenIssues(ctx, o, n, label)
}
func (c *countFake) OpenPulls(ctx context.Context, o, n string) ([]github.PullRequest, error) {
	c.note("pulls")
	return c.fake.OpenPulls(ctx, o, n)
}

func (f *countFake) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}
func (c *countFake) PullFiles(ctx context.Context, o, n string, pr int) ([]string, error) {
	c.note("files")
	return c.fake.PullFiles(ctx, o, n, pr)
}
func (c *countFake) PullsActiveSince(ctx context.Context, o, n string, since time.Time) ([]github.PullRequest, error) {
	c.note("recent")
	return c.fake.PullsActiveSince(ctx, o, n, since)
}

func (f *countFake) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}
func (c *countFake) CIRuns(ctx context.Context, o, n, branch string, max int) ([]codehost.Run, error) {
	c.note("main")
	return c.fake.CIRuns(ctx, o, n, branch, max)
}
func (c *countFake) QueuedRuns(ctx context.Context, o, n string) (int, error) {
	c.note("queue")
	return c.fake.QueuedRuns(ctx, o, n)
}

// partsRouter is a router over a counting fake with a clock the test moves,
// its snapshot and task list read once, and the counts reset.
func partsRouter(t *testing.T) (*Router, *countFake, func(time.Duration)) {
	t.Helper()
	f := baseFake()
	f.open = []github.PullRequest{pull(7, "aaa", now.Add(-time.Hour))}
	cf := &countFake{fake: f}
	r := newRouter(t, f)
	r.Src = cf
	clock := now
	var mu sync.Mutex
	r.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	if _, err := r.Status(Dispatch(context.Background()), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.openTasks(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	cf.took()
	return r, cf, advance
}

// pull is an open pull request from the repository itself.
func pull(n int, head string, updated time.Time) github.PullRequest {
	p := github.PullRequest{Number: n, State: "open", CreatedAt: updated, UpdatedAt: updated}
	p.Head.SHA = head
	p.Head.Repo = &github.Repo{FullName: "acme/app"}
	p.Base.Repo = &github.Repo{FullName: "acme/app"}
	return p
}

func decide(t *testing.T, r *Router) *snapshot {
	t.Helper()
	s, err := r.decisionSnapshot(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func numbers(s *snapshot) []int {
	var out []int
	for _, p := range s.open {
		out = append(out, p.Number)
	}
	return out
}

// Ten workflow_run deliveries in five seconds, with the dispatcher reading
// after each: nothing is read during the burst, and once it settles one
// read of main's runs and the CI queue, and none of issues, pull requests
// or the repository (#3501). Only the burst's first change asks to be
// followed up, at the moment it settles.
func TestRunBurstReadsMainOnce(t *testing.T) {
	t.Parallel()
	r, cf, advance := partsRouter(t)
	ctx := Dispatch(context.Background())
	follows := 0
	for i := range 10 {
		wait, follow := r.Changed("acme/app", Change{Queue: true, Main: true, Follow: true})
		if follow {
			follows++
			if i != 0 || wait != changeSettle {
				t.Fatalf("change %d: follow up after %v; want only the first, after %v", i, wait, changeSettle)
			}
		}
		if _, err := r.Status(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
		advance(500 * time.Millisecond)
	}
	if got := cf.took(); len(got) != 0 {
		t.Fatalf("during the burst: read %v; want nothing", got)
	}
	advance(changeSettle - 5*time.Second) // the follow-up: the burst settled
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.openTasks(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	got := cf.took()
	if follows != 1 || got["main"] != 1 || got["queue"] != 1 || len(got) != 2 {
		t.Fatalf("after the burst: %d follow-ups, read %v; want 1, and main and queue once each", follows, got)
	}
	// Read and settled: the next change starts a new burst, followed up.
	if _, follow := r.Changed("acme/app", Change{Queue: true, Follow: true}); !follow {
		t.Fatal("a change after the burst was read isn't followed up")
	}
}

// A decision never waits for a burst: it reads what changed at once, and
// only that; pages keep the last read until the burst settles.
func TestDecisionReadsChangedPartsAtOnce(t *testing.T) {
	t.Parallel()
	r, cf, _ := partsRouter(t)
	r.Changed("acme/app", Change{Main: true})
	if _, err := r.Status(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if got := cf.took(); len(got) != 0 {
		t.Fatalf("a page during the burst read %v; want nothing", got)
	}
	if r.cachedSnapshot("acme/app") != nil {
		t.Fatal("a changed snapshot is served as cached")
	}
	decide(t, r)
	if got := cf.took(); got["main"] != 1 || len(got) != 1 {
		t.Fatalf("a decision read %v; want main's runs once", got)
	}
	decide(t, r)
	if got := cf.took(); len(got) != 0 {
		t.Fatalf("a second decision read %v; want nothing", got)
	}
}

// An issues delivery drops the task list and nothing of the snapshot.
func TestIssueChangeDropsOnlyTasks(t *testing.T) {
	t.Parallel()
	r, cf, _ := partsRouter(t)
	r.Changed("acme/app", Change{Tasks: true, Issue: 10})
	decide(t, r)
	if got := cf.took(); len(got) != 0 {
		t.Fatalf("after an issue changed, the snapshot read %v; want nothing", got)
	}
	if _, err := r.openTasks(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if got := cf.took(); got["issues"] == 0 {
		t.Fatalf("after an issue changed, the tasks read %v; want them read again", got)
	}
}

// A pull request a webhook carries goes into the open list without
// listing them again; its files are read only when its head moved, and a
// delivery older than the list's copy changes nothing.
func TestCarriedPullUpdatesTheList(t *testing.T) {
	t.Parallel()
	r, cf, advance := partsRouter(t)
	cf.fake.files[8] = []string{"web/a.go"}

	opened := pull(8, "bbb", now)
	r.Changed("acme/app", Change{Pull: neutralOf(opened)})
	s := decide(t, r)
	if got := cf.took(); got["files"] != 1 || len(got) != 1 || !slices.Equal(numbers(s), []int{8, 7}) {
		t.Fatalf("opened: read %v, open %v; want #8's files only, and [8 7]", got, numbers(s))
	}

	labeled := opened
	labeled.UpdatedAt = now.Add(time.Second)
	labeled.Labels = []github.Label{{Name: "x"}}
	r.Changed("acme/app", Change{Pull: neutralOf(labeled)})
	s = decide(t, r)
	if got := cf.took(); len(got) != 0 || len(s.open[0].Labels) != 1 {
		t.Fatalf("labeled: read %v, labels %v; want nothing read and the label", got, s.open[0].Labels)
	}

	late := opened // a synchronize from before the label, delivered late
	late.Head.SHA = "old"
	r.Changed("acme/app", Change{Pull: neutralOf(late)})
	s = decide(t, r)
	if got := cf.took(); len(got) != 0 || s.open[0].HeadSHA != "bbb" {
		t.Fatalf("late delivery: read %v, head %s; want nothing read and head bbb", got, s.open[0].HeadSHA)
	}

	moved := labeled
	moved.Head.SHA = "ccc"
	moved.UpdatedAt = now.Add(2 * time.Second)
	r.Changed("acme/app", Change{Pull: neutralOf(moved)})
	decide(t, r)
	if got := cf.took(); got["files"] != 1 || len(got) != 1 {
		t.Fatalf("head moved: read %v; want #8's files once", got)
	}

	closed := pull(7, "aaa", now.Add(time.Second))
	closed.State = "closed"
	r.Changed("acme/app", Change{Pull: neutralOf(closed), Merged: true})
	s = decide(t, r)
	if got := cf.took(); got["recent"] != 1 || len(got) != 1 || !slices.Equal(numbers(s), []int{8}) {
		t.Fatalf("closed: read %v, open %v; want the last day's list once, and [8]", got, numbers(s))
	}

	// The list itself is still read again once it is older than CacheFor.
	advance(time.Minute)
	decide(t, r)
	if got := cf.took(); got["pulls"] != 1 {
		t.Fatalf("a minute later: read %v; want the open list read again", got)
	}
}

// A change no pull request came with lists them again, as do more carried
// pull requests than are kept.
func TestPlainPullChangeListsAgain(t *testing.T) {
	t.Parallel()
	r, cf, _ := partsRouter(t)
	r.Changed("acme/app", Change{Pulls: true})
	decide(t, r)
	if got := cf.took(); got["pulls"] != 1 {
		t.Fatalf("read %v; want the open list read again", got)
	}
	for i := range maxCarried + 1 {
		p := pull(100+i, "h", now)
		r.Changed("acme/app", Change{Pull: neutralOf(p)})
	}
	decide(t, r)
	if got := cf.took(); got["pulls"] != 1 {
		t.Fatalf("past maxCarried: read %v; want the open list read again", got)
	}
}

// Invalidate still drops everything, and doesn't wait for a burst: the
// next page reads it all again.
func TestInvalidateReadsAllAtOnce(t *testing.T) {
	t.Parallel()
	r, cf, _ := partsRouter(t)
	r.Changed("acme/app", Change{Queue: true})
	r.Invalidate("acme/app")
	if _, err := r.Status(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	got := cf.took()
	for _, k := range []string{"repo", "pulls", "recent", "queue", "main"} {
		if got[k] != 1 {
			t.Fatalf("after Invalidate: read %v; want each part once", got)
		}
	}
}
