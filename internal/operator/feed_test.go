package operator

import (
	"context"
	"errors"
	"fmt"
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
