package store

import (
	"context"
	"testing"
)

// A case's log line of one kind reads back, the newest first; another
// case's or another kind's doesn't count.
func TestOperatorCaseAct(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, found, err := db.OperatorCaseAct(ctx, 7, "Made it a Mergepace task"); err != nil || found {
		t.Fatalf("none yet: found %v, err %v", found, err)
	}
	for _, a := range []OperatorAct{
		{At: opNow, By: "op", What: "Made it a Mergepace task", Why: "Mergepace task #3", Case: 7},
		{At: opNow, By: "op", What: "Made it a Mergepace task", Why: "Mergepace task #4", Case: 7},
		{At: opNow, By: "op", What: "Answered a report", Case: 7},
		{At: opNow, By: "op", What: "Made it a Mergepace task", Why: "Mergepace task #9", Case: 8},
	} {
		if _, err := db.LogOperatorAct(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	act, found, err := db.OperatorCaseAct(ctx, 7, "Made it a Mergepace task")
	if err != nil || !found || act.Why != "Mergepace task #4" || act.Case != 7 || act.By != "op" {
		t.Fatalf("got %+v, %v, %v; want case 7's newest", act, found, err)
	}
}

// A case's task is kept in a row of its own: the first one kept stays, a
// case with none reads 0, and it goes with its case (#1099).
func TestOperatorCaseTask(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	id := saveReport(t, db, reportBy(1, "octo", "acme"), opNow)
	if n, err := db.OperatorCaseTask(ctx, id); err != nil || n != 0 {
		t.Fatalf("none yet: %d %v", n, err)
	}
	if err := db.SaveOperatorCaseTask(ctx, id, 0, opNow); err == nil {
		t.Error("issue 0 was kept")
	}
	for _, n := range []int{41, 42} {
		if err := db.SaveOperatorCaseTask(ctx, id, n, opNow); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.OperatorCaseTask(ctx, id); err != nil || n != 41 {
		t.Errorf("kept %d %v, want the first, 41", n, err)
	}
	if err := db.SaveOperatorCaseTask(ctx, 999999, 7, opNow); err == nil {
		t.Error("a task kept for a case that doesn't exist")
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM operator_cases WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := db.OperatorCaseTask(ctx, id); err != nil || n != 0 {
		t.Errorf("after its case went: %d %v", n, err)
	}
}
