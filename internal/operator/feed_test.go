package operator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
)

// fakeStuck is a StuckStore that keeps what it was given.
type fakeStuck struct {
	mu     sync.Mutex
	calls  int
	due    []Found
	still  map[string]bool
	fail   error
	opened []int64
}

func (f *fakeStuck) SyncStuckCases(_ context.Context, _ string, due []Found, still map[string]bool, _ time.Time) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail != nil {
		return nil, f.fail
	}
	f.due, f.still = due, still
	return f.opened, nil
}

func TestFeedOpensAfterStuckAfter(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	st := &fakeStuck{}
	var told []int64
	f := &Feed{Store: st, Opened: func(_ context.Context, ids []int64) { told = append(told, ids...) }}
	items := []recovery.Item{{Kind: "no_reviewer", Ref: "PR #4", Since: t0}}

	next, err := f.Note(context.Background(), "Acme/App", items, RecoverAfterOff, t0.Add(2*time.Hour+29*time.Minute))
	if err != nil || len(st.due) != 0 || !st.still["no_reviewer"] {
		t.Fatalf("before 2h30: err %v, due %v, still %v", err, st.due, st.still)
	}
	if want := t0.Add(2*time.Hour + 30*time.Minute); !next.Equal(want) {
		t.Fatalf("next = %v, want %v", next, want)
	}
	st.opened = []int64{7}
	next, err = f.Note(context.Background(), "Acme/App", items, RecoverAfterOff, t0.Add(2*time.Hour+30*time.Minute))
	if err != nil || len(st.due) != 1 || st.due[0].Ref != "PR #4" || !next.IsZero() {
		t.Fatalf("at 2h30: err %v, due %v, next %v", err, st.due, next)
	}
	if len(told) != 1 || told[0] != 7 {
		t.Fatalf("opened told %v, want [7]", told)
	}
}

func TestFeedWritesOnlyOnChange(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	now := t0.Add(5 * time.Hour)
	st := &fakeStuck{}
	f := &Feed{Store: st}
	items := []recovery.Item{{Kind: "no_reviewer", Ref: "PR #4", Since: t0}}
	for range 3 {
		if _, err := f.Note(context.Background(), "acme/app", items, time.Hour, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if st.calls != 1 {
		t.Fatalf("writes = %d for the same stuck work, want 1", st.calls)
	}
	// A new kind stuck, not due yet: written, so the case knows it's there.
	items = append(items, recovery.Item{Kind: "main_red", Ref: "main", Since: now})
	if _, err := f.Note(context.Background(), "ACME/app", items, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if st.calls != 2 || !st.still["main_red"] {
		t.Fatalf("writes = %d, still %v after a change", st.calls, st.still)
	}
	// Nothing stuck any more: written, so the cases close.
	if _, err := f.Note(context.Background(), "acme/app", nil, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if st.calls != 3 || len(st.still) != 0 || len(st.due) != 0 {
		t.Fatalf("writes = %d, still %v, due %v once nothing is stuck", st.calls, st.still, st.due)
	}
	// After a restart (a new Feed) it writes once, then not again.
	f = &Feed{Store: st}
	for range 2 {
		if _, err := f.Note(context.Background(), "acme/app", nil, time.Hour, now); err != nil {
			t.Fatal(err)
		}
	}
	if st.calls != 4 {
		t.Fatalf("writes = %d after a restart, want one more", st.calls)
	}
}

func TestFeedRetriesFailedWrite(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	st := &fakeStuck{fail: errors.New("database down"), opened: []int64{3}}
	told := 0
	f := &Feed{Store: st, Opened: func(context.Context, []int64) { told++ }}
	items := []recovery.Item{{Kind: "no_reviewer", Ref: "PR #4", Since: t0}}
	now := t0.Add(4 * time.Hour)
	if _, err := f.Note(context.Background(), "acme/app", items, time.Hour, now); err == nil {
		t.Fatal("a failed write gave no error")
	}
	if told != 0 {
		t.Fatal("a failed write told cases opened")
	}
	st.fail = nil
	if _, err := f.Note(context.Background(), "acme/app", items, time.Hour, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if st.calls != 2 || len(st.due) != 1 || told != 1 {
		t.Fatalf("writes = %d, due %v, told %d: the failed write wasn't tried again", st.calls, st.due, told)
	}
}

func TestFeedBounded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	f := &Feed{Store: &fakeStuck{}}
	for i := range FeedRepos + 10 {
		if _, err := f.Note(context.Background(), fmt.Sprintf("acme/r%d", i), nil, time.Hour, now); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.written.Len(); n > FeedRepos {
		t.Fatalf("remembers %d repositories, want at most %d", n, FeedRepos)
	}
}

func TestFeedNilSavesNothing(t *testing.T) {
	t.Parallel()
	var f *Feed
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	if next, err := f.Note(context.Background(), "acme/app", []recovery.Item{{Kind: "x", Since: now}}, time.Hour, now); err != nil || !next.IsZero() {
		t.Fatalf("nil feed: next %v, err %v", next, err)
	}
}

// A case opened for a kind that no longer opens one closes at the next
// write: the kind isn't among the ones still stuck.
func TestFeedLeavesOutWhatNeedsNoOperator(t *testing.T) {
	t.Parallel()
	st := &fakeStuck{}
	f := &Feed{Store: st}
	since := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	items := []recovery.Item{
		{Kind: "held", Ref: "acme/app", Since: since},
		{Kind: "flaky_test", Ref: "ci", Since: since},
		{Kind: "merge_failed", Ref: "PR #4", Since: since},
	}
	next, err := f.Note(context.Background(), "acme/app", items, 0, since.Add(5*time.Hour))
	if err != nil || !next.IsZero() || st.calls != 1 {
		t.Fatalf("err %v, next %v, calls %d", err, next, st.calls)
	}
	if len(st.due) != 1 || st.due[0].Kind != "merge_failed" || len(st.still) != 1 || !st.still["merge_failed"] {
		t.Fatalf("due %v, still %v, want merge_failed alone", st.due, st.still)
	}
}

// fakeFixes is FixStore in memory: the offers each sync saved, the asked
// fixes the next take hands out, and how each ended.
type fakeFixes struct {
	mu      sync.Mutex
	syncs   int
	offered []recovery.Candidate
	syncErr error
	asked   []Asked
	takeErr error
	ended   map[int64]string // id → state: result
}

func (f *fakeFixes) SyncOperatorFixes(_ context.Context, _ string, now []recovery.Candidate, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	if f.syncErr != nil {
		return f.syncErr
	}
	f.offered = now
	return nil
}

func (f *fakeFixes) TakeAsked(context.Context, string) ([]Asked, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.asked
	f.asked = nil
	return a, f.takeErr
}

func (f *fakeFixes) EndOperatorFix(_ context.Context, id int64, state FixState, result string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended == nil {
		f.ended = map[int64]string{}
	}
	f.ended[id] = string(state) + ": " + result
	return nil
}

func (f *fakeFixes) syncCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncs
}

var handOut7 = recovery.Candidate{Action: recovery.HandOutAgain, Target: "#7", For: "#7"}

// The fixes on offer are saved when they change, OfferRewrite after the
// last write, after a write that failed, and after a fix ended; the same
// offers again write nothing.
func TestFixesOfferWritesWhenChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &fakeFixes{}
	x := &Fixes{Store: st}
	offer := func(c ...recovery.Candidate) {
		t.Helper()
		if err := x.Offer(ctx, "acme/app", c, now); err != nil && st.syncErr == nil {
			t.Fatal(err)
		}
	}
	offer(handOut7, recovery.Candidate{Action: recovery.AskPerson})
	offer(handOut7)
	if n := st.syncCount(); n != 1 {
		t.Fatalf("%d writes for the same offers, want 1", n)
	}
	now = now.Add(OfferRewrite)
	offer(handOut7)
	if n := st.syncCount(); n != 2 {
		t.Fatalf("%d writes after OfferRewrite, want 2", n)
	}
	offer()
	if n := st.syncCount(); n != 3 || len(st.offered) != 0 {
		t.Fatalf("%d writes, offered %v: want the empty offer saved", n, st.offered)
	}
	st.syncErr = errors.New("database down")
	offer(handOut7)
	st.syncErr = nil
	offer(handOut7)
	if n := st.syncCount(); n != 5 {
		t.Fatalf("%d writes, want the failed write tried again", n)
	}
	// A fix ended: written again at the next run.
	st.asked = []Asked{{ID: 1, Fix: handOut7, AskedBy: "op", AskedWhy: "stuck all day"}}
	err := x.Run(ctx, "acme/app", RunIn{Offered: []recovery.Candidate{handOut7}, Now: func() time.Time { return now },
		Mode: func(context.Context) (recovery.Mode, int, error) { return recovery.ModeFix, 5, nil },
		Act: func(context.Context, recovery.Candidate, string, string, int) (string, bool) {
			return "handed #7 out again", true
		}})
	if err != nil {
		t.Fatal(err)
	}
	offer(handOut7)
	if n := st.syncCount(); n != 6 {
		t.Fatalf("%d writes, want one after the fix ended", n)
	}
}

// runFix runs a as the one asked fix, in a workspace on mode, with offered
// applying now: how it ended, the acts run (each "key who perDay") and the
// activity's lines.
func runFix(t *testing.T, a Asked, mode recovery.Mode, modeErr error, offered ...recovery.Candidate) (ended string, acts, done []string) {
	t.Helper()
	st := &fakeFixes{asked: []Asked{a}}
	x := &Fixes{Store: st}
	err := x.Run(context.Background(), "acme/app", RunIn{Offered: offered, Now: time.Now,
		Mode: func(context.Context) (recovery.Mode, int, error) { return mode, 3, modeErr },
		Act: func(_ context.Context, c recovery.Candidate, key, who string, perDay int) (string, bool) {
			acts = append(acts, key+" "+who+" "+strconv.Itoa(perDay))
			if c.Target == "#9" {
				return "didn't hand_out_again #9: tried already, or the day's actions are used up", false
			}
			return "handed " + c.Target + " out again", true
		},
		Done: func(a Asked, did string) { done = append(done, DoneText(a, did)) }})
	if (err != nil) != (modeErr != nil) {
		t.Fatalf("Run: %v", err)
	}
	return st.ended[a.ID], acts, done
}

// An operator's press runs once, under its own try key, done by
// Mergepace's team and counted in the workspace's actions a day; its
// reason is in the activity. Where the workspace left "Fix what's safe"
// since the press, or the target moved on, it is refused and says why, and
// nothing runs. A suggestion an admin applied is that admin's own press.
// A mode that can't be read runs and ends nothing.
func TestFixesRunChecksAgain(t *testing.T) {
	t.Parallel()
	press := Asked{ID: 4, Fix: handOut7, AskedBy: "op", AskedWhy: "stuck all day"}
	applied := Asked{ID: 5, Fix: handOut7, AskedBy: "octo", Suggested: true, SuggestedWhy: "stuck all day"}
	for name, tc := range map[string]struct {
		a       Asked
		mode    recovery.Mode
		modeErr error
		offered []recovery.Candidate
		ended   string
		acts    []string
		done    []string
	}{
		"runs": {a: press, mode: recovery.ModeFix, offered: []recovery.Candidate{handOut7},
			ended: "done: handed #7 out again", acts: []string{"operator_fix|4 Mergepace's team 3"},
			done: []string{"handed #7 out again. Reason: stuck all day"}},
		"mode changed": {a: press, mode: recovery.ModeTell, offered: []recovery.Candidate{handOut7},
			ended: `refused: didn't hand_out_again #7: this workspace isn't on "Fix what's safe" any more, so nothing ran`},
		"moved on": {a: press, mode: recovery.ModeFix, offered: []recovery.Candidate{{Action: recovery.HandOutAgain, Target: "#8"}},
			ended: "refused: didn't hand_out_again #7: it no longer applies"},
		"refused by its try": {a: Asked{ID: 6, Fix: recovery.Candidate{Action: recovery.HandOutAgain, Target: "#9"}, AskedBy: "op", AskedWhy: "x"},
			mode: recovery.ModeFix, offered: []recovery.Candidate{{Action: recovery.HandOutAgain, Target: "#9"}},
			ended: "refused: didn't hand_out_again #9: tried already, or the day's actions are used up", acts: []string{"operator_fix|6 Mergepace's team 3"}},
		"suggestion applied": {a: applied, mode: recovery.ModeOff, offered: []recovery.Candidate{handOut7},
			ended: "done: handed #7 out again", acts: []string{"operator_fix|5 octo 3"},
			done: []string{"handed #7 out again, as Mergepace's team suggested. Reason: stuck all day"}},
		"mode unreadable": {a: press, modeErr: errors.New("settings unreadable"), offered: []recovery.Candidate{handOut7}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ended, acts, done := runFix(t, tc.a, tc.mode, tc.modeErr, tc.offered...)
			if ended != tc.ended || !slices.Equal(acts, tc.acts) || !slices.Equal(done, tc.done) {
				t.Fatalf("ended %q, acts %q, done %q\nwant %q, %q, %q", ended, acts, done, tc.ended, tc.acts, tc.done)
			}
		})
	}
}

// Nothing taken runs nothing and reads no mode; a take that fails says so.
func TestFixesRunNothingAsked(t *testing.T) {
	t.Parallel()
	st := &fakeFixes{}
	x := &Fixes{Store: st}
	in := RunIn{Now: time.Now, Mode: func(context.Context) (recovery.Mode, int, error) {
		t.Fatal("the mode was read with nothing asked")
		return "", 0, nil
	}}
	if err := x.Run(context.Background(), "acme/app", in); err != nil {
		t.Fatal(err)
	}
	st.takeErr = errors.New("database down")
	if err := x.Run(context.Background(), "acme/app", in); err == nil {
		t.Fatal("a failed take wasn't told")
	}
	var none *Fixes
	if err := none.Run(context.Background(), "acme/app", in); err != nil {
		t.Fatal(err)
	}
}
