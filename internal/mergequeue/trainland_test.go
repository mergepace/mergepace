package mergequeue

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// baseLander is a base branch on a made-up host: Merge merges the change
// at exactly the pull request's head and moves the base branch to the
// train's commit after it (a clean merge holds the same files), unless
// moveAt names the pull request after whose merge something else lands
// first.
type baseLander struct {
	f      *codehosttest.Fake
	head   string
	moveAt int
	refuse int
	merged []int
	reads  int
}

func (b *baseLander) BaseHead(context.Context) (string, error) {
	b.reads++
	return b.head, nil
}

func (b *baseLander) Merge(ctx context.Context, p TrainPull) error {
	if p.Number == b.refuse {
		return errors.New("held: changes asked")
	}
	if err := b.f.Merge(ctx, "r1", p.Number, p.Head); err != nil {
		return err
	}
	b.merged = append(b.merged, p.Number)
	b.head = p.After
	if p.Number == b.moveAt {
		b.head = sha("e15e") // another merge landed meanwhile
	}
	return nil
}

// greenTrain builds a train of three pull requests touching their own
// files on a made-up host.
func greenTrain(t *testing.T) (*codehosttest.Fake, Running) {
	t.Helper()
	rs := []Ready{
		{Number: 1, Head: sha("1"), Since: t0, Files: []string{"a"}},
		{Number: 2, Head: sha("2"), Since: t0, Files: []string{"b"}},
		{Number: 3, Head: sha("3"), Since: t0, Files: []string{"c"}},
	}
	f := trainFake(rs...)
	b, err := Train{Host: f}.Build(context.Background(), "r1", 1, sha("ba5e"), 6, rs)
	if err != nil || len(b.Pulls) != 3 || len(b.Steps) != 3 {
		t.Fatalf("built %+v, %v", b, err)
	}
	return f, b.Running("main", t0)
}

func numbers(ps []TrainPull) []int {
	var out []int
	for _, p := range ps {
		out = append(out, p.Number)
	}
	return out
}

// A green train of three merges all three in train order, the base branch
// ends with the train's files, and the train's branch is deleted.
func TestLandGreenTrainMergesAll(t *testing.T) {
	t.Parallel()
	f, r := greenTrain(t)
	l := &baseLander{f: f, head: r.Base}
	got := Train{Host: f}.Land(context.Background(), "r1", r, true, l)
	if got.Stop != StopNone || got.Err != nil || len(got.Left) != 0 {
		t.Fatalf("landed %+v", got)
	}
	if !slices.Equal(l.merged, []int{1, 2, 3}) || !slices.Equal(numbers(got.Merged), []int{1, 2, 3}) {
		t.Errorf("merged %v (%v), want 1, 2, 3 in train order", l.merged, numbers(got.Merged))
	}
	same, err := f.SameTree(context.Background(), "r1", l.head, r.Head)
	if err != nil || !same {
		t.Errorf("the base branch (%s) doesn't hold the train's files (%s): %v", l.head, r.Head, err)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the train's branch is still there")
	}
}

// Something else merging in the middle stops the train: the rest is left
// for a new train, and the branch is deleted.
func TestLandStopsWhenBaseMoved(t *testing.T) {
	t.Parallel()
	f, r := greenTrain(t)
	l := &baseLander{f: f, head: r.Base, moveAt: 1}
	got := Train{Host: f}.Land(context.Background(), "r1", r, true, l)
	if got.Stop != StopMoved {
		t.Fatalf("stop %q, want moved", got.Stop)
	}
	if !slices.Equal(l.merged, []int{1}) || !slices.Equal(numbers(got.Left), []int{2, 3}) {
		t.Errorf("merged %v, left %v: want only #1 merged and #2, #3 left", l.merged, numbers(got.Left))
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("the train's branch is still there")
	}

	// Moved before the first merge: nothing merges.
	f, r = greenTrain(t)
	l = &baseLander{f: f, head: sha("0ther")}
	got = Train{Host: f}.Land(context.Background(), "r1", r, true, l)
	if got.Stop != StopMoved || len(l.merged) != 0 || len(got.Left) != 3 {
		t.Errorf("base moved before landing: %+v, merged %v", got, l.merged)
	}
}

// A red or unfinished train, or an incomplete saved one, merges nothing;
// a pull request that doesn't merge stops the rest. The branch goes
// either way.
func TestLandMergesNothingUnlessGreen(t *testing.T) {
	t.Parallel()
	f, r := greenTrain(t)
	l := &baseLander{f: f, head: r.Base}
	got := Train{Host: f}.Land(context.Background(), "r1", r, false, l)
	if got.Stop != StopNotGreen || len(l.merged) != 0 || l.reads != 0 || len(got.Left) != 3 {
		t.Errorf("not green: %+v, merged %v, reads %d", got, l.merged, l.reads)
	}
	if _, _, ok := f.Branch("r1", r.Branch); ok {
		t.Error("a red train's branch is still there")
	}

	f, r = greenTrain(t)
	r.Pulls[1].Head = "abc" // not an exact commit
	l = &baseLander{f: f, head: r.Base}
	if got := (Train{Host: f}).Land(context.Background(), "r1", r, true, l); got.Stop != StopHeld || !errors.Is(got.Err, ErrTrainIncomplete) || len(l.merged) != 0 {
		t.Errorf("incomplete: %+v, merged %v", got, l.merged)
	}

	f, r = greenTrain(t)
	l = &baseLander{f: f, head: r.Base, refuse: 2}
	got = Train{Host: f}.Land(context.Background(), "r1", r, true, l)
	if got.Stop != StopHeld || got.Err == nil || !slices.Equal(l.merged, []int{1}) || !slices.Equal(numbers(got.Left), []int{2, 3}) {
		t.Errorf("held #2: %+v, merged %v", got, l.merged)
	}

	if got := (Train{}).Land(context.Background(), "r1", r, true, l); !errors.Is(got.Err, codehost.ErrUnsupported) {
		t.Errorf("no host: %+v", got)
	}
}

func TestRunningPulls(t *testing.T) {
	t.Parallel()
	_, r := greenTrain(t)
	if !slices.Equal(r.Numbers(), []int{1, 2, 3}) || r.BaseBranch != "main" || !r.Started.Equal(t0) {
		t.Fatalf("running %+v", r)
	}
	if r.Moved(2, sha("2")) || !r.Moved(2, sha("22")) || r.Moved(9, sha("9")) {
		t.Error("Moved: only a pull request in the train at another head moved")
	}
	if p, ok := r.Pull(3); !ok || p.After != r.Head {
		t.Errorf("the last pull request's After is %q, want the train's head %q", p.After, r.Head)
	}
}

// A running train holds a pull request that could merge by itself for an
// hour at most. The parts of a split hold too, for an hour from when the
// split's first train was built (#603); a train or split with no start holds
// none.
func TestHoldsSolo(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	r := Running{Number: 1, Started: at}
	if until, holds := r.HoldsSolo(at.Add(SoloWait - time.Second)); !holds || !until.Equal(at.Add(SoloWait)) {
		t.Errorf("a testing train: %v %v", until, holds)
	}
	// A part built 50 minutes after the split's first train.
	part := Running{Number: 3, Started: at.Add(50 * time.Minute), SplitOf: 1, SplitStarted: at, Halves: [][]TrainPull{{{Number: 2}}}}
	if until, holds := part.HoldsSolo(at.Add(SoloWait - time.Second)); !holds || !until.Equal(at.Add(SoloWait)) {
		t.Errorf("a part of a split: %v %v, want until an hour after the first train", until, holds)
	}
	lost := part
	lost.SplitStarted = time.Time{}
	for name, c := range map[string]struct {
		r   Running
		now time.Time
	}{"an hour old": {r, at.Add(SoloWait)}, "a split an hour old": {part, at.Add(SoloWait)}, "a split with no start": {lost, part.Started}, "no start": {Running{Number: 1}, at}} {
		if _, holds := c.r.HoldsSolo(c.now); holds {
			t.Errorf("%s: holds", name)
		}
	}
}

// cancelFake is the made-up host with run cancelling: it records each ask.
type cancelFake struct {
	*codehosttest.Fake
	asked []string
}

func (c *cancelFake) CancelRuns(_ context.Context, repoID, branch, sha string) (int, error) {
	c.asked = append(c.asked, repoID+" "+branch+" "+sha)
	return 1, nil
}

// An ended train's CI is stopped only on its own branch and exact head; a
// train whose branch isn't its own, or whose head isn't known, stops
// nothing, and a host without the cancel stops nothing either.
func TestTrainCancelCI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &cancelFake{Fake: codehosttest.NewFake()}
	tr := Train{Host: h}
	run := Running{Number: 7, Branch: TrainBranch(7), Head: sha("7")}
	if n, err := tr.CancelCI(ctx, "r1", run); n != 1 || err != nil {
		t.Fatalf("CancelCI = %d, %v", n, err)
	}
	if !slices.Equal(h.asked, []string{"r1 mergepace/train/7 " + sha("7")}) {
		t.Errorf("asked %q", h.asked)
	}
	for name, bad := range map[string]Running{
		"main":          {Number: 7, Branch: "main", Head: sha("7")},
		"another train": {Number: 7, Branch: TrainBranch(8), Head: sha("7")},
		"no branch":     {Number: 7, Head: sha("7")},
		"no head":       {Number: 7, Branch: TrainBranch(7)},
		"no number":     {Branch: TrainBranch(0), Head: sha("7")},
	} {
		if _, err := tr.CancelCI(ctx, "r1", bad); !errors.Is(err, codehost.ErrUnsupported) {
			t.Errorf("%s: %v, want ErrUnsupported", name, err)
		}
	}
	if len(h.asked) != 1 {
		t.Errorf("asked again: %q", h.asked)
	}
	if _, err := (Train{Host: codehosttest.NewFake()}).CancelCI(ctx, "r1", run); !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("a host without cancel: %v", err)
	}
}

// StopEndedCI starts one background stop for an ended train on a host
// that can stop runs, and none for a landed train (no branch), a train
// with no head or a host without the cancel; a refusal, an error or a
// repository it can't read ends the stop without a panic or a retry.
func TestStopEndedCI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &cancelFake{Fake: codehosttest.NewFake()}
	h.AddRepo("r1", "acme/app")
	starts := 0
	start := func(_ string, fn func()) { starts++; fn() }
	run := Running{Number: 4, Branch: TrainBranch(4), Head: sha("4")}
	StopEndedCI(ctx, h, "acme/app", run, start, log)
	if starts != 1 || !slices.Equal(h.asked, []string{"r1 mergepace/train/4 " + sha("4")}) {
		t.Fatalf("%d starts, asked %q", starts, h.asked)
	}
	for name, c := range map[string]struct {
		h codehost.Host
		r Running
	}{
		"landed":    {h, Running{Number: 4, Head: sha("4")}},
		"no head":   {h, Running{Number: 4, Branch: TrainBranch(4)}},
		"no cancel": {codehosttest.NewFake(), run},
		"no host":   {nil, run},
	} {
		StopEndedCI(ctx, c.h, "acme/app", c.r, start, log)
		if starts != 1 {
			t.Errorf("%s: a stop started", name)
		}
	}
	StopEndedCI(ctx, h, "acme/other", run, start, log) // not on the host: nothing asked
	if starts != 2 || len(h.asked) != 1 {
		t.Errorf("an unknown repository: %d starts, asked %q", starts, h.asked)
	}
}
