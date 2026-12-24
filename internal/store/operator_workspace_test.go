package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
)

func TestOperatorWorkspaceOfAndSearch(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i, repo := range []string{"acme/a", "acme/b", "acme_x/c", "other/d"} {
		if _, err := db.TakeOnRepo(ctx, repo, opNow.Add(time.Duration(i)*time.Minute), false); err != nil {
			t.Fatal(err)
		}
	}
	o, found, err := db.OperatorWorkspaceOf(ctx, " Acme ")
	if err != nil || !found || o.Org != "acme" || o.Repos != 2 {
		t.Fatalf("acme: %+v %v %v", o, found, err)
	}
	if _, found, err := db.OperatorWorkspaceOf(ctx, "nobody"); err != nil || found {
		t.Fatalf("nobody: found %v err %v", found, err)
	}
	names := func(q string) []string {
		rows, err := db.OrgsSearch(ctx, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Org)
		}
		return out
	}
	if got, want := names("CM"), []string{"acme", "acme_x"}; !slices.Equal(got, want) {
		t.Errorf("search cm: %v, want %v", got, want)
	}
	// _ and % match themselves, not anything.
	if got, want := names("me_"), []string{"acme_x"}; !slices.Equal(got, want) {
		t.Errorf("search me_: %v, want %v", got, want)
	}
	if got := names("%"); len(got) != 0 {
		t.Errorf("search %%: %v, want none", got)
	}
	if got := names("  "); len(got) != 0 {
		t.Errorf("blank search: %v, want none", got)
	}
}

func TestOperatorWorkspaceCasesAndLogAreOneOwners(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	since := opNow.Add(-3 * time.Hour)
	syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow)
	syncStuck(t, db, "other/app", []operator.Found{stuckAt("ci_stuck", "#4", since)}, []string{"ci_stuck"}, opNow)
	open, err := db.OperatorWorkspaceCases(ctx, "ACME", true, 0)
	if err != nil || len(open) != 1 || open[0].Owner != "acme" || len(open[0].Places) != 1 {
		t.Fatalf("open: %+v %v", open, err)
	}
	if closed, err := db.OperatorWorkspaceCases(ctx, "acme", false, 0); err != nil || len(closed) != 0 {
		t.Fatalf("closed before: %+v %v", closed, err)
	}
	if ok, err := db.CloseOperatorCase(ctx, open[0].ID, "me", "Fixed", opNow); err != nil || !ok {
		t.Fatal(ok, err)
	}
	closed, err := db.OperatorWorkspaceCases(ctx, "acme", false, 0)
	if err != nil || len(closed) != 1 {
		t.Fatalf("closed after: %+v %v", closed, err)
	}
	for _, o := range []string{"acme", "other", ""} {
		if _, err := db.LogOperatorAct(ctx, OperatorAct{At: opNow, By: "me", Owner: o, What: "Closed a case", Why: "Fixed"}); err != nil {
			t.Fatal(err)
		}
	}
	acts, err := db.OperatorWorkspaceLog(ctx, "Acme", 0)
	if err != nil || len(acts) != 1 || acts[0].Owner != "acme" {
		t.Fatalf("log: %+v %v", acts, err)
	}
}
