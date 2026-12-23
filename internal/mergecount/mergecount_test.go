package mergecount

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

var t0 = time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)

// fakeHost answers MergedAll with what it is set to, and counts its reads.
type fakeHost struct {
	merges   []Merge
	cutShort bool
	err      error
	reads    int
	since    time.Time
	during   func()
}

func (f *fakeHost) read(_ context.Context, since time.Time) ([]Merge, bool, error) {
	f.reads++
	f.since = since
	if f.during != nil {
		f.during()
	}
	return f.merges, !f.cutShort, f.err
}

// run is one look at repo's hold at now.
func run(t *testing.T, st Store, f *fakeHost, hold, now time.Time) (bool, error) {
	t.Helper()
	return Run(context.Background(), st, f.read, "acme/app", hold, now)
}

func saved(t *testing.T, st Store) Read {
	t.Helper()
	r, err := st.HoldRead(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A good read ends its hold, on the saved record every copy reads, and is
// made once: later looks at the same hold read nothing.
func TestAGoodReadEndsTheHoldOnce(t *testing.T) {
	t.Parallel()
	st, f := &Memory{}, &fakeHost{merges: []Merge{{PR: 7, At: t0}}}
	if saved(t, st).Ends(t0) {
		t.Fatal("ended with no read")
	}
	now := t0.Add(Settle)
	if done, err := run(t, st, f, t0, now); !done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
	if !f.since.Before(now.Add(-Window)) {
		t.Fatalf("read since %v, want past an hour before %v", f.since, now)
	}
	r := saved(t, st)
	if !r.Ends(t0) || len(r.Merges) != 1 || r.Merges[0].PR != 7 {
		t.Fatalf("saved %+v", r)
	}
	for m := range 59 {
		if done, _ := run(t, st, f, t0, now.Add(time.Duration(m)*time.Minute)); done {
			t.Fatal("read again")
		}
	}
	if f.reads != 1 {
		t.Fatalf("%d reads, want 1", f.reads)
	}
}

// The read waits for Settle after the newest missed update, so the host's
// list has caught up with a merge made just before it.
func TestTheReadWaitsForTheListToSettle(t *testing.T) {
	t.Parallel()
	st, f := &Memory{}, &fakeHost{}
	if done, _ := run(t, st, f, t0, t0.Add(Settle-time.Second)); done || f.reads != 0 {
		t.Fatalf("done %v after %d reads, want neither yet", done, f.reads)
	}
}

// No hold, or one an hour old, reads nothing.
func TestNothingIsReadWithNoHold(t *testing.T) {
	t.Parallel()
	st, f := &Memory{}, &fakeHost{}
	_, _ = run(t, st, f, time.Time{}, t0)
	_, _ = run(t, st, f, t0, t0.Add(Window))
	if f.reads != 0 {
		t.Fatalf("%d reads, want none", f.reads)
	}
	if (Read{Done: true}).Ends(time.Time{}) {
		t.Fatal("a zero hold was ended")
	}
}

// A read that fails, or was cut short, leaves the hold and is tried again
// MaxTries times in all within the hour, further and further apart.
func TestABadReadKeepsTheHold(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]*fakeHost{
		"failed":    {err: errors.New("bad gateway")},
		"cut short": {merges: []Merge{{PR: 7, At: t0}}, cutShort: true},
	} {
		st := &Memory{}
		var at []time.Duration
		for d := time.Duration(0); d < 2*Window; d += 30 * time.Second {
			n := f.reads
			done, err := run(t, st, f, t0, t0.Add(d))
			if done || saved(t, st).Ends(t0) {
				t.Fatalf("%s: the hold ended", name)
			}
			if f.reads > n {
				at = append(at, d)
				if err == nil {
					t.Fatalf("%s: no error said", name)
				}
			}
		}
		if len(at) != MaxTries || at[0] != Settle || at[len(at)-1] >= Window {
			t.Fatalf("%s: read at %v, want %d within the hour", name, at, MaxTries)
		}
		for i := 2; i < len(at); i++ {
			if at[i]-at[i-1] <= at[i-1]-at[i-2] {
				t.Fatalf("%s: read at %v, want growing waits", name, at)
			}
		}
	}
}

// A read that works after one that failed ends the hold.
func TestALaterTryEndsTheHold(t *testing.T) {
	t.Parallel()
	st, f := &Memory{}, &fakeHost{err: errors.New("bad gateway")}
	_, _ = run(t, st, f, t0, t0.Add(Settle))
	f.err = nil
	if done, err := run(t, st, f, t0, t0.Add(Settle+retryAfter)); !done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
}

// An update missed during or after a read holds until a newer read: the
// older one doesn't end it.
func TestASecondMissedUpdateNeedsANewerRead(t *testing.T) {
	t.Parallel()
	st, f := &Memory{}, &fakeHost{}
	_, _ = run(t, st, f, t0, t0.Add(Settle))
	second := t0.Add(Settle + time.Second)
	if saved(t, st).Ends(second) {
		t.Fatal("the older read ended the newer hold")
	}
	if done, _ := run(t, st, f, second, second.Add(Settle)); !done || f.reads != 2 {
		t.Fatalf("done %v after %d reads, want the second read", done, f.reads)
	}
	if !saved(t, st).Ends(second) {
		t.Fatal("the newer read didn't end the hold")
	}
}

// A read overtaken by a newer hold's read, or by a later try of its own,
// saves nothing.
func TestAnOvertakenReadSavesNothing(t *testing.T) {
	t.Parallel()
	second := t0.Add(time.Minute)
	for name, next := range map[string]struct{ hold, now time.Time }{
		"newer hold": {second, second.Add(Settle)},
		"later try":  {t0, t0.Add(Settle + retryAfter)},
	} {
		st, f := &Memory{}, &fakeHost{merges: []Merge{{PR: 1, At: t0}}}
		other := &fakeHost{err: errors.New("bad gateway")}
		f.during = func() { _, _ = run(t, st, other, next.hold, next.now) }
		if done, _ := run(t, st, f, t0, t0.Add(Settle)); done || saved(t, st).Done {
			t.Fatalf("%s: the overtaken read counted", name)
		}
	}
}

// Two server copies on one store make one read between them.
func TestTwoCopiesMakeOneRead(t *testing.T) {
	t.Parallel()
	st, b := &Memory{}, &fakeHost{}
	a := &fakeHost{}
	a.during = func() { _, _ = run(t, st, b, t0, t0.Add(Settle)) }
	_, _ = run(t, st, a, t0, t0.Add(Settle))
	if a.reads+b.reads != 1 {
		t.Fatalf("%d and %d reads, want one in all", a.reads, b.reads)
	}
}

// badStore can't save (err), or loses the save after the read (late).
type badStore struct {
	Memory
	edits, failAt int
}

func (b *badStore) EditHoldRead(ctx context.Context, repo string, now time.Time, edit Edit) (Read, error) {
	b.edits++
	if b.edits >= b.failAt {
		return Read{}, errors.New("database not available")
	}
	return b.Memory.EditHoldRead(ctx, repo, now, edit)
}

// With no way to save the try nothing is read; an answer that can't be
// saved doesn't end the hold.
func TestAnUnsavedReadKeepsTheHold(t *testing.T) {
	t.Parallel()
	for failAt, reads := range map[int]int{1: 0, 2: 1} {
		st, f := &badStore{failAt: failAt}, &fakeHost{}
		done, err := run(t, st, f, t0, t0.Add(Settle))
		if done || err == nil || f.reads != reads || saved(t, st).Ends(t0) {
			t.Fatalf("save %d fails: done %v, err %v, %d reads", failAt, done, err, f.reads)
		}
	}
}

// Memory forgets reads over an hour old, so it doesn't grow.
func TestMemoryForgetsOldReads(t *testing.T) {
	t.Parallel()
	st, f := &Memory{}, &fakeHost{}
	_, _ = run(t, st, f, t0, t0.Add(Settle))
	later := t0.Add(2 * Window)
	if _, err := Run(context.Background(), st, f.read, "acme/other", later, later.Add(Settle)); err != nil {
		t.Fatal(err)
	}
	if len(st.reads) != 1 {
		t.Fatalf("kept %v", st.reads)
	}
}

// LastHour counts each merge once, whatever says it: events of agents'
// merges, Mergepace's own, and the read. A person's merge the events know
// isn't counted from the read either; one they don't know is (it can't be
// told whose it was).
func TestLastHour(t *testing.T) {
	t.Parallel()
	ev := func(pr int, ago time.Duration, detail string) events.Event {
		return events.Event{Kind: events.PRMerged, PR: pr, At: t0.Add(-ago), Detail: detail}
	}
	m := func(pr int, ago time.Duration) Merge { return Merge{PR: pr, At: t0.Add(-ago)} }
	log := []events.Event{
		ev(1, time.Minute, "agent claude/a"), ev(2, 2*time.Minute, "person fix"), ev(3, 2*time.Hour, "agent claude/b"),
		{Kind: events.PRClosed, PR: 9, At: t0},
	}
	for name, tc := range map[string]struct {
		own, read []Merge
		want      int
	}{
		"events only":               {nil, nil, 1},
		"own merge with no event":   {[]Merge{m(4, time.Minute)}, nil, 2},
		"own merge with its event":  {[]Merge{m(1, time.Minute)}, nil, 1},
		"read finds a missed merge": {nil, []Merge{m(1, time.Minute), m(5, time.Minute)}, 2},
		"read of a person's merge":  {nil, []Merge{m(2, time.Minute)}, 1},
		"old merges":                {[]Merge{m(4, time.Hour)}, []Merge{m(5, time.Hour)}, 1},
	} {
		if got := LastHour(t0, tc.own, tc.read, log, log); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}
