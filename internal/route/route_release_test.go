package route

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

func TestDropTaskTakesItOutAtOnce(t *testing.T) {
	f := baseFake()
	f.open = nil
	clock := now
	r := newRouter(t, f)
	r.Now = func() time.Time { return clock }
	ctx := context.Background()
	r.Queue(ctx, "acme/app")

	// The unlabeled webhook: Invalidate, then DropTask. The git host still
	// lists #10 for a while (it lags behind its own events).
	r.Invalidate("acme/app")
	r.DropTask("ACME/app", 10)
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task == nil || res.Task.Ref != "#11" {
		t.Fatalf("got %s %+v, want #11 (#10 was dropped)", res.Status, res.Task)
	}

	// Dropping also edits a cached list without reading the host.
	reads := f.issueReads
	r.DropTask("acme/app", 12)
	q, _ := r.Queue(ctx, "acme/app")
	for _, tk := range q.Tasks {
		if tk.Ref == "#10" || tk.Ref == "#12" {
			t.Fatalf("queue still lists %s: %+v", tk.Ref, q.Tasks)
		}
	}
	if f.issueReads != reads {
		t.Fatalf("dropping read the host")
	}

	// The label comes back: #12 can be handed out again.
	r.RestoreTask("acme/app", 12)
	r.Invalidate("acme/app")
	if res, _ := r.Next(ctx, "acme/app", "builder-2"); res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("after restore got %s %+v, want #12", res.Status, res.Task)
	}

	// After a couple of minutes the host is trusted again.
	clock = clock.Add(dropFor)
	r.Invalidate("acme/app")
	if res, _ := r.Next(ctx, "acme/app", "builder-3"); res.Task == nil || res.Task.Ref != "#10" {
		t.Fatalf("after %s got %s %+v, want #10", dropFor, res.Status, res.Task)
	}
}

func TestDropTaskIsBounded(t *testing.T) {
	r := newRouter(t, baseFake())
	for i := 1; i <= maxDropped+10; i++ {
		r.DropTask("acme/app", i)
	}
	if n := len(r.dropped["acme/app"]); n != maxDropped {
		t.Fatalf("remembered %d drops, want %d", n, maxDropped)
	}
}

// A webhook that drops a task after the list was read, but before the
// grant, still keeps the task from going out.
func TestDropAfterReadSkipsGrant(t *testing.T) {
	f := baseFake()
	f.open = nil
	r := newRouter(t, f)
	ctx := context.Background()
	snap, err := r.snapshot(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	issues, read, err := r.readTasks(ctx, "acme/app", true)
	if err != nil || !read {
		t.Fatalf("read: %v %v", read, err)
	}
	r.DropTask("acme/app", 10) // lands between the read and the grant
	res, _, err := r.pick("acme/app", "builder-1", "", snap, issues, nil, nil, func(int) bool { return true }, false, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Task == nil || res.Task.Ref != "#11" {
		t.Fatalf("got %s %+v, want #11 (#10 was dropped)", res.Status, res.Task)
	}
	r.DropTask("acme/app", 11)
	r.DropTask("acme/app", 12)
	res, _, _ = r.pick("acme/app", "builder-2", "", snap, issues, nil, nil, func(int) bool { return true }, false, "", nil, nil)
	if res.Status != Empty || !strings.Contains(res.Reason, "agent-ready") {
		t.Fatalf("got %s %q, want empty naming the label", res.Status, res.Reason)
	}
}

// Old drops are forgotten on every drop and restore, not only when the
// task list is read, and an empty repository entry is removed.
func TestDropsArePruned(t *testing.T) {
	clock := now
	r := newRouter(t, baseFake())
	r.Now = func() time.Time { return clock }
	r.DropTask("acme/app", 10)
	clock = clock.Add(dropFor)
	r.DropTask("acme/app", 11)
	if n := len(r.dropped["acme/app"]); n != 1 {
		t.Fatalf("remembered %d drops, want 1 (#10 expired)", n)
	}
	r.RestoreTask("acme/app", 11)
	if _, ok := r.dropped["acme/app"]; ok {
		t.Fatal("an empty drop list was kept")
	}
	r.DropTask("acme/app", 12)
	clock = clock.Add(dropFor)
	r.RestoreTask("acme/app", 99)
	if _, ok := r.dropped["acme/app"]; ok {
		t.Fatal("expired drops were kept after a restore")
	}
}

// An agent that opens its pull request and then gives its claim back
// (what the connector tells it to do, #161) leaves the task and its files
// busy: the open pull request keeps them, so neither the task nor another
// task on the same files is handed to a new agent.
func TestReleasedTaskWithOpenPullStaysBusy(t *testing.T) {
	f := baseFake()
	// #10 clashes with PR #7; #13 will share #11's files.
	f.issues = []github.Issue{f.issues[0], f.issues[1], {Number: 13, Title: "Settings copy", Body: "Paths: web/src/settings/page.tsx"}}
	r, _ := checkingRouter(t, f)
	ctx := context.Background()
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#11" {
		t.Fatalf("got %+v, %v; want #11", res, err)
	}
	// builder-1 opens its pull request, then gives the claim back.
	f.open = append(f.open, samePull(8, "claude/11-x", "alice", 11))
	f.files[8] = []string{"web/src/settings/page.tsx", "web/src/i18n/en.ts"}
	r.Invalidate("acme/app")
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	next, err := r.Next(ctx, "acme/app", "builder-2")
	if err != nil || next.Status != Wait || next.Task != nil {
		t.Fatalf("got %s %+v, %v; want wait (#11 has PR #8, #13 shares its files)", next.Status, next.Task, err)
	}
	skipped := map[string]string{}
	for _, s := range next.Skipped {
		skipped[s.Task] = s.With
	}
	if want := map[string]string{"#10": "PR #7", "#13": "PR #8"}; !reflect.DeepEqual(skipped, want) {
		t.Fatalf("skipped %v, want %v", skipped, want)
	}
}

// A board read while the settings couldn't be read is never served once
// they can be again: not from the cache (Status with Fresh, as the
// dispatcher reads it) and not as the last snapshot (pages, Queue).
func TestRouterDropsBoardReadWithoutSettings(t *testing.T) {
	r := newRouter(t, baseFake())
	ctx := context.Background()
	unknown := errors.New("ID unknown")
	r.ConfigFor = func(string) (config.Config, error) { return config.Config{}, unknown }
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatalf("status while unknown: %v", err)
	}
	if s := r.cachedSnapshot("acme/app"); s != nil {
		t.Fatalf("cached snapshot while unknown: %+v, want none for decisions", s)
	}
	own := r.Config
	own.CI.Runners = 7
	r.ConfigFor = func(string) (config.Config, error) { return own, nil }
	for name, read := range map[string]func() (*snapshot, error){
		"snapshot (Fresh)": func() (*snapshot, error) { return r.snapshot(Fresh(ctx), "acme/app") },
		"view (Fresh)":     func() (*snapshot, error) { return r.view(Fresh(ctx), "acme/app") },
		"view":             func() (*snapshot, error) { return r.view(ctx, "acme/app") },
	} {
		snap, err := read()
		if err != nil {
			t.Errorf("%s once the settings are back: %v", name, err)
			continue
		}
		if snap.settingsErr != nil || snap.signals.Runners != 7 {
			t.Errorf("%s once the settings are back: runners %d, settingsErr %v; want the repository's 7 runners",
				name, snap.signals.Runners, snap.settingsErr)
		}
	}
	if _, err := r.Status(Fresh(ctx), "acme/app"); err != nil {
		t.Errorf("status (Fresh): %v", err)
	}
	if _, err := r.Queue(ctx, "acme/app"); err != nil {
		t.Errorf("queue once the settings are back: %v", err)
	}
	// While they still can't be read, the marked board keeps being shown
	// without a new git host read each time.
	r.ConfigFor = func(string) (config.Config, error) { return config.Config{}, unknown }
	r.Invalidate("acme/app")
	first, err := r.view(ctx, "acme/app")
	if err != nil || first.settingsErr == nil {
		t.Fatalf("view while unknown again: %+v %v", first, err)
	}
	if again, err := r.view(ctx, "acme/app"); err != nil || again != first {
		t.Errorf("view again while unknown: read again (%v), want the same board", err)
	}
}

// A task whose claim was just given back isn't handed out while the git
// host may not list the pull request its agent opened yet (#2214): not by
// next_task, not by claim_task, until a read that started releaseGrace
// after the release. If that read shows the pull request, the task stays
// busy for good.
func TestNextHoldsTaskJustReleased(t *testing.T) {
	t.Parallel()
	for _, pr := range []bool{false, true} {
		f := releaseFake()
		r := newRouter(t, f)
		clock := now
		r.Now = func() time.Time { return clock }
		r.CacheFor = 10 * time.Minute // only the read after the grace is fresh
		ctx := context.Background()
		res, err := r.Next(ctx, "acme/app", "builder-1")
		if err != nil || res.Task == nil || res.Task.Ref != "#12" {
			t.Fatalf("first: %+v, %v", res, err)
		}
		// builder-1 opens its pull request (the git host doesn't list it
		// yet) and gives its claim back.
		if err := r.Leases.Release(res.Lease.ID); err != nil {
			t.Fatal(err)
		}
		released := clock
		clock = released.Add(30 * time.Second)
		res, err = r.Next(ctx, "acme/app", "builder-2")
		if err != nil || res.Status != Wait || res.Why != NoFreeTask || res.Task != nil ||
			res.Reason != "Task #12's claim was just given back; try again in about two minutes." {
			t.Fatalf("in the grace: %+v, %v; want a wait", res, err)
		}
		if c, err := r.Claim(ctx, "acme/app", "builder-3", "#12", []string{"docs/notes.md"}); err != nil || c.Status != Wait || c.Lease != nil {
			t.Fatalf("claim in the grace: %+v, %v; want a wait", c, err)
		}
		if pr {
			f.open = []github.PullRequest{samePull(8, "claude/12-docs", "alice", 12)}
			f.files[8] = []string{"docs/notes.md"}
		}
		pulls := f.pulls
		clock = released.Add(releaseGrace)
		res, err = r.Next(ctx, "acme/app", "builder-2")
		if err != nil {
			t.Fatal(err)
		}
		if f.pulls != pulls+1 {
			t.Fatalf("pull request reads after the grace: %d; want one fresh read", f.pulls-pulls)
		}
		if !pr {
			if res.Task == nil || res.Task.Ref != "#12" {
				t.Fatalf("after the grace, no pull request: %+v; want #12", res)
			}
			continue
		}
		if res.Task != nil {
			t.Fatalf("after the grace, PR #8 open: got %+v; want no task", res)
		}
		// The mark is gone; the pull request still keeps the task.
		clock = released.Add(lease.ReleasedFor + time.Minute)
		if res, _ = r.Next(ctx, "acme/app", "builder-2"); res.Task != nil {
			t.Fatalf("after the mark ended, PR #8 open: got %+v; want no task", res)
		}
	}
}

// The hold works across server copies: the release is read from the
// claims every copy shares, not from the copy that took it.
func TestReleaseHoldAcrossCopies(t *testing.T) {
	t.Parallel()
	f := releaseFake()
	b := newSharedClaims()
	a, c := copyOn(t, f, b), copyOn(t, f, b)
	clock := now
	for _, r := range []*Router{a, c} {
		r.Now = func() time.Time { return clock }
	}
	ctx := context.Background()
	res, err := a.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("first: %+v, %v", res, err)
	}
	if err := a.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	clock = now.Add(10 * time.Second)
	if res, err = c.Next(ctx, "acme/app", "builder-2"); err != nil || res.Status != Wait || res.Task != nil {
		t.Fatalf("other copy in the grace: %+v, %v; want a wait", res, err)
	}
	clock = now.Add(releaseGrace)
	if res, err = c.Next(ctx, "acme/app", "builder-2"); err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("other copy after the grace: %+v, %v; want #12", res, err)
	}
}

// A task just given back holds only itself: other free tasks still go out.
func TestReleaseHoldOnlyThatTask(t *testing.T) {
	t.Parallel()
	f := releaseFake()
	f.issues = append(f.issues, github.Issue{Number: 13, Title: "More docs", Body: "Paths: docs/more.md"})
	r := newRouter(t, f)
	ctx := context.Background()
	res, _ := r.Next(ctx, "acme/app", "builder-1")
	if res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("first: %+v", res)
	}
	r.Leases.Release(res.Lease.ID)
	res, err := r.Next(ctx, "acme/app", "builder-2")
	if err != nil || res.Task == nil || res.Task.Ref != "#13" {
		t.Fatalf("got %+v, %v; want #13", res, err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#12" || res.Skipped[0].With != justReleasedWith {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
}

// A decision reads the release marks once (heldAfterRelease), not again
// before it to see whether a grace has ended; the read of the git host
// that ends the hold still comes once the grace is over.
func TestNextReadsReleaseMarksOnce(t *testing.T) {
	t.Parallel()
	f := releaseFake()
	f.issues = append(f.issues, github.Issue{Number: 13, Title: "More docs", Body: "Paths: docs/more.md"})
	b := &countedClaims{sharedClaims: newSharedClaims()}
	r := copyOn(t, f, b)
	clock := now
	r.Now = func() time.Time { return clock }
	r.CacheFor = 10 * time.Minute
	ctx := context.Background()
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("first: %+v, %v", res, err)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	clock = now.Add(30 * time.Second)
	before := b.reads.Load()
	res, err = r.Next(ctx, "acme/app", "builder-2")
	if err != nil || res.Task == nil || res.Task.Ref != "#13" {
		t.Fatalf("in the grace: %+v, %v; want #13", res, err)
	}
	// The agent's own claim (renewHeld), the claims and the marks under the
	// lock (pick), and the grant's two: the marks aren't read a second time.
	if n := b.reads.Load() - before; n != 5 {
		t.Fatalf("claim reads in one next_task: %d; want 5 (the release marks read once)", n)
	}
	// After the grace, one fresh read of the git host ends the hold.
	pulls := f.pulls
	clock = now.Add(releaseGrace)
	res, err = r.Next(ctx, "acme/app", "builder-3")
	if err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("after the grace: %+v, %v; want #12", res, err)
	}
	if f.pulls != pulls+1 {
		t.Fatalf("pull request reads after the grace: %d; want one", f.pulls-pulls)
	}
}

// The agent that gave a claim back, with no pull request for the task, may
// claim it again at once with other paths (#2273); another agent, the same
// name under another holder, and anyone after a mark that doesn't say who
// gave it back are still held.
func TestClaimAgainAfterOwnRelease(t *testing.T) {
	t.Parallel()
	alice := WithHolder(context.Background(), "token:A")
	for _, tc := range []struct {
		name   string
		first  context.Context // who claims and gives back
		again  context.Context
		agent  string
		assign bool
	}{
		{"same agent", alice, alice, "octo/builder-1", true},
		{"same agent, any case", alice, alice, "Octo/Builder-1", true},
		{"another agent", alice, alice, "octo/builder-2", false},
		{"another holder", alice, WithHolder(context.Background(), "token:B"), "octo/builder-1", false},
		{"no holder on the mark", context.Background(), context.Background(), "octo/builder-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRouter(t, releaseFake())
			clock := now
			r.Now = func() time.Time { return clock }
			res, err := r.Claim(tc.first, "acme/app", "octo/builder-1", "#12", []string{"docs/notes.md"})
			if err != nil || res.Status != Assigned || res.Lease == nil {
				t.Fatalf("first: %+v, %v", res, err)
			}
			if err := r.Leases.Release(res.Lease.ID); err != nil {
				t.Fatal(err)
			}
			clock = now.Add(5 * time.Second)
			paths := []string{"docs/notes.md", "docs/more.md"}
			res, err = r.Claim(tc.again, "acme/app", tc.agent, "#12", paths)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.assign {
				if res.Status != Wait || res.Lease != nil || res.Reason != "Task #12's claim was just given back; try again in about two minutes." {
					t.Fatalf("got %+v; want held", res)
				}
				return
			}
			if res.Status != Assigned || res.Lease == nil || !slices.Equal(res.Lease.Paths, paths) {
				t.Fatalf("got %+v; want assigned with the new paths", res)
			}
		})
	}
}

func TestReleaseGraceWords(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		30 * time.Second:               "about a minute",
		time.Minute:                    "about a minute",
		2 * time.Minute:                "about two minutes",
		2*time.Minute + 20*time.Second: "about two minutes",
		5 * time.Minute:                "about five minutes",
		15 * time.Minute:               "about 15 minutes",
	} {
		if got := graceWords(d); got != want {
			t.Errorf("graceWords(%v) = %q, want %q", d, got, want)
		}
	}
	if got := ReleaseGraceWords(); got != graceWords(releaseGrace) {
		t.Errorf("ReleaseGraceWords() = %q", got)
	}
}
