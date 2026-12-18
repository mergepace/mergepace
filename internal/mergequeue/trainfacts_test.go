package mergequeue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Both facts must say yes, and one that wasn't read counts as no.
func TestTrainFactsOff(t *testing.T) {
	t.Parallel()
	const (
		yes, no, unread = setupcheck.Yes, setupcheck.No, setupcheck.NotRead
	)
	for _, c := range []struct {
		name string
		f    TrainFacts
		want TrainOff
	}{
		{"both fine", TrainFacts{CI: yes, UpToDate: no}, ""},
		{"CI doesn't run", TrainFacts{CI: no, UpToDate: no}, TrainOffCI},
		{"CI unread", TrainFacts{CI: unread, UpToDate: no}, TrainOffCI},
		{"up to date required", TrainFacts{CI: yes, UpToDate: yes}, TrainOffUpToDate},
		{"up to date unread", TrainFacts{CI: yes, UpToDate: unread}, TrainOffUpToDate},
		{"nothing read", TrainFacts{}, TrainOffUpToDate},
		{"both wrong names the rule first", TrainFacts{CI: no, UpToDate: yes}, TrainOffUpToDate},
	} {
		if got := c.f.Off(); got != c.want || c.f.Allowed() != (c.want == "") {
			t.Errorf("%s: Off %q, Allowed %v; want %q", c.name, got, c.f.Allowed(), c.want)
		}
	}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The up-to-date answer is read in the background, once in 10 minutes, and a
// failed or unknown read never counts as "not required".
func TestUpToDateReadsOnceInTenMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testUpToDateReadsOnceInTenMinutes)
}

func testUpToDateReadsOnceInTenMinutes(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	u := &UpToDate{Now: clock.now}
	var mu sync.Mutex
	calls := 0
	answer := func(required, known bool, err error) UpToDateRead {
		return func(context.Context, string) (bool, bool, error) {
			mu.Lock()
			calls++
			mu.Unlock()
			return required, known, err
		}
	}
	if got := u.Known("a/b"); got != setupcheck.NotRead {
		t.Fatalf("before any read: %v, want NotRead", got)
	}
	u.Ensure("a/b", answer(false, true, nil))
	synctest.Wait()
	if u.Known("a/b") != setupcheck.No {
		t.Fatal("the background read never finished")
	}
	u.Ensure("a/b", answer(true, true, nil)) // too soon: no read
	clock.add(9 * time.Minute)
	u.Ensure("A/B", answer(true, true, nil)) // same repository, still too soon
	mu.Lock()
	if calls != 1 {
		t.Fatalf("%d reads in 9 minutes, want 1", calls)
	}
	mu.Unlock()
	clock.add(2 * time.Minute)
	u.Ensure("a/b", answer(true, true, nil))
	synctest.Wait()
	if u.Known("a/b") != setupcheck.Yes {
		t.Fatal("the background read never finished")
	}

	// A failing read keeps the last answer for an hour, then it is unread.
	clock.add(11 * time.Minute)
	u.Ensure("a/b", answer(false, false, errors.New("refused")))
	synctest.Wait()
	if got := u.Known("a/b"); got != setupcheck.Yes {
		t.Errorf("after a failed read: %v, want the last answer (Yes)", got)
	}
	clock.add(time.Hour)
	if got := u.Known("a/b"); got != setupcheck.NotRead {
		t.Errorf("an hour on: %v, want NotRead", got)
	}
	// A repository never answered stays NotRead, not No.
	u.Ensure("c/d", answer(false, false, nil))
	synctest.Wait()
	if got := u.Known("c/d"); got != setupcheck.NotRead {
		t.Errorf("a read that couldn't tell: %v, want NotRead", got)
	}
}
