package main

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// A fix an operator asked for on one server copy runs on another, once
// (#827): copy A offers it and the press is saved there, copy B's
// dispatcher run takes it and runs it, and copy A's next run finds nothing
// to run. The press repeats an action recovery already tried, under its
// own try key, and still counts in the day's actions: the next press over
// the day's limit is refused, and nothing runs.
func TestOperatorFixRunsOnAnotherCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := freshDB(t)
	open := func() *store.DB {
		db, err := store.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		return db
	}
	dbA, dbB := open(), open()
	copyA := &operator.Fixes{Store: recoveryDB{func() *store.DB { return dbA }}}
	copyB := &operator.Fixes{Store: recoveryDB{func() *store.DB { return dbB }}}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	c := recovery.Candidate{Action: recovery.HandOutAgain, Target: "#7", For: "#7"}
	offered := []recovery.Candidate{c, {Action: recovery.AskPerson}}
	// Recovery tried this action on its own already today.
	if ok, err := dbA.TryRecoveryAction(ctx, "acme/app", (recovery.Facts{Now: now}).Key(c), 2, now); err != nil || !ok {
		t.Fatalf("recovery's own try: %v, %v", ok, err)
	}
	press := func(why string) int64 {
		t.Helper()
		if err := copyA.Offer(ctx, "acme/app", offered, now); err != nil {
			t.Fatal(err)
		}
		fixes, err := dbA.OperatorFixes(ctx, "acme")
		if err != nil || len(fixes) == 0 || fixes[0].State != operator.FixOffered {
			t.Fatalf("offered: %+v, %v", fixes, err)
		}
		if asked, err := dbA.AskOperatorFix(ctx, fixes[0].ID, operator.FixAsked, "op", why, now); err != nil || !asked {
			t.Fatalf("asked: %v, %v", asked, err)
		}
		return fixes[0].ID
	}
	var ran []string
	run := func(x *operator.Fixes, db *store.DB) {
		t.Helper()
		err := x.Run(ctx, "acme/app", operator.RunIn{Offered: offered, Now: func() time.Time { return now },
			Mode: func(context.Context) (recovery.Mode, int, error) { return recovery.ModeFix, 2, nil },
			Act: func(ctx context.Context, c recovery.Candidate, key, who string, perDay int) (string, bool) {
				ok, err := db.TryRecoveryAction(ctx, "acme/app", key, perDay, now)
				if err != nil || !ok {
					return "didn't " + c.String() + ": tried already, or the day's actions are used up", false
				}
				ran = append(ran, key+" by "+who)
				return "handed #7 out again", true
			}})
		if err != nil {
			t.Fatal(err)
		}
	}
	ended := func(id int64) store.OperatorFix {
		t.Helper()
		fixes, err := dbA.OperatorFixes(ctx, "acme")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fixes {
			if f.ID == id {
				return f
			}
		}
		t.Fatalf("fix %d is gone", id)
		return store.OperatorFix{}
	}

	first := press("stuck all day")
	run(copyB, dbB)
	run(copyA, dbA) // taken and ended already: nothing to run here
	if len(ran) != 1 || ran[0] != operator.TryKey(first)+" by "+operator.Team {
		t.Fatalf("ran %q: want the fix once, on copy B", ran)
	}
	if f := ended(first); f.State != operator.FixDone || f.Result != "handed #7 out again" {
		t.Fatalf("the fix ended %s: %q", f.State, f.Result)
	}
	// Offered again once copy A saves its offers again (it didn't run the
	// fix, so that is OfferRewrite on), and pressed again: the day's 2
	// actions are used up.
	now = now.Add(operator.OfferRewrite)
	second := press("still stuck")
	run(copyB, dbB)
	if f := ended(second); f.State != operator.FixRefused || len(ran) != 1 {
		t.Fatalf("over the day's actions: %s %q, ran %q", f.State, f.Result, ran)
	}
}
