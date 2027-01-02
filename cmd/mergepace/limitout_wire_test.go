package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/operator"
)

// #2007: each time the limit runs out makes one case and one telling of the
// admins, however often it is seen (two server copies, a repeat); the case
// closes when the limit is over, and the next outage is new again.
func TestLimitOutOpensOneCaseTellsOnceAndCloses(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	db, told := toldSite(t, at)
	cases := errorCases{conn: told.conn, told: told, wake: func() {}}
	var tellings []int64
	tell := func(_ context.Context, o github.LimitOut, id int64) {
		if o.Installation != "acme" {
			t.Errorf("told about %q, want acme", o.Installation)
		}
		tellings = append(tellings, id)
	}
	log := slog.New(slog.DiscardHandler)
	out := github.LimitOut{Installation: "acme", Until: at.Add(27 * time.Minute), Top: "dispatcher", TopCalls: 3, Calls: 9}
	ctx := context.Background()
	now := func() time.Time { return at }
	limitOutOpened(ctx, cases, now, tell, out, log)
	limitOutOpened(ctx, cases, now, tell, out, log) // a second copy sees the same limit
	if len(tellings) != 1 {
		t.Fatalf("admins told %d times, want once", len(tellings))
	}
	if items := notesOf(t, db, 1, at); len(items) != 1 {
		t.Fatalf("the operator got %d notifications, want one for the new case", len(items))
	}
	d := limitOutDB{db}
	open, err := d.OpenLimitOutCases(ctx)
	if err != nil || len(open) != 1 || open[0].Installation != "acme" || open[0].ID != tellings[0] {
		t.Fatalf("open cases %+v (%v), want one for acme", open, err)
	}

	// Still out: the case stays, and the job looks again at the reset.
	still := func(string) (time.Time, bool) { return out.Until, true }
	next, err := operator.CloseLimitOut(ctx, d, still, at.Add(time.Minute))
	if err != nil || !next.Equal(out.Until) {
		t.Fatalf("next %v err %v, want the reset time", next, err)
	}
	if open, _ := d.OpenLimitOutCases(ctx); len(open) != 1 {
		t.Fatal("the case closed while the limit was out")
	}
	// Back: it closes.
	back := func(string) (time.Time, bool) { return out.Until, true }
	if _, err := operator.CloseLimitOut(ctx, d, back, out.Until.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if open, _ := d.OpenLimitOutCases(ctx); len(open) != 0 {
		t.Fatalf("still open: %+v", open)
	}
	// The next time it runs out is a new case and a new telling.
	limitOutOpened(ctx, cases, func() time.Time { return out.Until.Add(time.Hour) }, tell, out, log)
	if len(tellings) != 2 || tellings[1] == tellings[0] {
		t.Fatalf("tellings %v, want a second one for a new case", tellings)
	}
}

func TestLimitEndsReadsTheClientsLimits(t *testing.T) {
	t.Parallel()
	end := limitEnds(nil)
	if _, known := end("acme"); known {
		t.Fatal("no client: an installation was known")
	}
	if _, known := limitEnds(&github.Client{})("acme"); known {
		t.Fatal("a client that made no calls knew an installation")
	}
}
