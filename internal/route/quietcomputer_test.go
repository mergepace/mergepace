package route

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// quietRouter is a router on claims of its own with a fake clock at t0.
func quietRouter(t *testing.T) (*Router, *time.Time) {
	t.Helper()
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	clock := &now
	leases, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	leases.Now = func() time.Time { return *clock }
	return &Router{Leases: leases, Now: func() time.Time { return *clock }}, clock
}

// A claim whose computer sent no sign for QuietAfter and QuietGrace is
// given back, once; one right before the limit, one with a recent sign,
// one with no sign saved (an older worker) and one whose agent name names
// no run keep theirs.
func TestReleaseQuietGivesBackOnlyQuietComputersOnce(t *testing.T) {
	t.Parallel()
	r, clock := quietRouter(t)
	t0 := *clock
	grant := func(agent, task string) lease.Lease {
		t.Helper()
		l, err := r.Leases.GrantBy("o/r", agent, "token:"+agent, task, []string{task + ".go"}, 2*time.Hour, t0)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	asleep := grant("b-s-aaaa1111", "#1")
	awake := grant("b-s-bbbb2222", "#2")
	older := grant("b-s-cccc3333", "#3")
	plain := grant("someone", "#4")
	limit := workerstate.QuietAfter + workerstate.QuietGrace
	signs := map[string]time.Time{"s-aaaa1111": t0, "s-bbbb2222": t0.Add(limit - time.Minute)}
	var asked [][]string
	read := func(repo string, starts []string) (map[string]time.Time, error) {
		asked = append(asked, starts)
		return signs, nil
	}
	*clock = t0.Add(limit - time.Second)
	if got, err := r.ReleaseQuiet("o/r", read, time.Time{}); err != nil || len(got) != 0 {
		t.Fatalf("a second before the limit: %+v %v", got, err)
	}
	*clock = t0.Add(limit)
	got, err := r.ReleaseQuiet("o/r", read, time.Time{})
	if err != nil || len(got) != 1 || got[0].ID != asleep.ID {
		t.Fatalf("at the limit: %+v %v, want only %s", got, err, asleep.Task)
	}
	if e, ok, _ := r.Leases.Ended(asleep.ID, *clock); !ok || e.Reason != lease.EndComputerQuiet {
		t.Fatalf("end record %+v %v", e, ok)
	}
	for _, l := range []lease.Lease{awake, older, plain} {
		if _, ok := r.Leases.Get(l.ID, *clock); !ok {
			t.Errorf("%s was given back", l.Task)
		}
	}
	if again, _ := r.ReleaseQuiet("o/r", read, time.Time{}); len(again) != 0 {
		t.Fatalf("given back twice: %+v", again)
	}
	if len(asked) == 0 || len(asked[0]) != 3 {
		t.Fatalf("signs asked for %v, want the 3 runs", asked)
	}
}

// After a restart, nobody is quiet before QuietAfter has passed since the
// server began to hear workers; a sign that can't be read gives nothing
// back.
func TestReleaseQuietCountsFromRestartAndFailsClosed(t *testing.T) {
	t.Parallel()
	r, clock := quietRouter(t)
	t0 := *clock
	l, err := r.Leases.GrantBy("o/r", "b-s-aaaa1111", "token:A", "#1", []string{"a.go"}, 2*time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	signs := func(string, []string) (map[string]time.Time, error) {
		return map[string]time.Time{"s-aaaa1111": t0.Add(-time.Hour)}, nil
	}
	*clock = t0.Add(workerstate.QuietAfter + workerstate.QuietGrace - time.Second)
	if got, _ := r.ReleaseQuiet("o/r", signs, t0); len(got) != 0 {
		t.Fatalf("given back before the limits passed since the restart: %+v", got)
	}
	if v, ok := QuietOf(l, map[string]time.Time{"s-aaaa1111": t0.Add(-time.Hour)}, t0, t0.Add(workerstate.QuietAfter-time.Second)); !ok || v.Presence != workerstate.Working {
		t.Fatalf("right after a restart: %+v %v, want working", v, ok)
	}
	*clock = t0.Add(time.Hour)
	unread := func(string, []string) (map[string]time.Time, error) { return nil, errors.New("down") }
	if got, err := r.ReleaseQuiet("o/r", unread, t0); err == nil || len(got) != 0 {
		t.Fatalf("signs unread: %+v %v, want an error and nothing given back", got, err)
	}
	if got, _ := r.ReleaseQuiet("o/r", signs, t0); len(got) != 1 {
		t.Fatalf("an hour after the restart: %+v, want it given back", got)
	}
}

// The line marks both times as UTC, so a page shows them in the viewer's
// own time.
func TestQuietLineUTCMarksBothTimes(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 9, 5, 0, 0, time.FixedZone("x", 3600))
	got := QuietLineUTC("laptop", at, at.Add(10*time.Minute))
	if want := "laptop went quiet at 08:05 UTC. Its task is given to the next agent at 08:15 UTC."; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// fakeSigns is a WorkerSigner with fixed signs.
type fakeSigns map[string]store.WorkerSign

func (fakeSigns) NoteWorkerSign(context.Context, string, string, time.Time) (bool, error) {
	return false, nil
}

func (f fakeSigns) WorkerSigns(context.Context, string, []string) (map[string]store.WorkerSign, error) {
	return f, nil
}

// A run whose worker's signs stopped reaching this server (an older server
// copy answered one) but whose agent still renews its claim is neither
// given back nor shown as quiet: the claim's own news counts as a sign.
func TestReleaseQuietKeepsAClaimItsRunStillRenews(t *testing.T) {
	t.Parallel()
	r, clock := quietRouter(t)
	t0 := *clock
	l, err := r.Leases.GrantBy("o/r", "b-s-aaaa1111", "token:A", "#1", []string{"a.go"}, 2*time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	limit := workerstate.QuietAfter + workerstate.QuietGrace
	*clock = t0.Add(limit)
	if _, err := r.Leases.RenewBy(l.ID, "token:A", 2*time.Hour, *clock); err != nil {
		t.Fatal(err)
	}
	*clock = t0.Add(limit + workerstate.QuietAfter - time.Minute)
	ws := fakeSigns{"s-aaaa1111": {At: t0, Computer: "laptop"}}
	if got, err := r.ReleaseQuiet("o/r", SignsOf(context.Background(), ws), time.Time{}); err != nil || len(got) != 0 {
		t.Fatalf("given back though its run renewed: %+v %v", got, err)
	}
	if _, ok := r.Leases.Get(l.ID, *clock); !ok {
		t.Fatal("the claim is gone")
	}
	if line := TaskQuietLine(context.Background(), r.Leases, ws, "o/r", "#1", time.Time{}, *clock); line != "" {
		t.Fatalf("shown as quiet though its run renewed: %q", line)
	}
	// With the renewal long past too, it is quiet and then given back.
	*clock = t0.Add(2*limit + time.Minute)
	if line := TaskQuietLine(context.Background(), r.Leases, ws, "o/r", "#1", time.Time{}, *clock); line == "" {
		t.Fatal("not shown as quiet once the renewal is old too")
	}
	if got, _ := r.ReleaseQuiet("o/r", SignsOf(context.Background(), ws), time.Time{}); len(got) != 1 {
		t.Fatalf("not given back once the renewal is old too: %+v", got)
	}
}
