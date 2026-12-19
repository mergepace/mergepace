package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/testdb"
)

// #95: with more than 200 rows that set tasks aside, every joined task
// stays set aside (the oldest rows aren't dropped by a cap, nor pruned
// after 90 days); a task set aside twice maps to the newest made task; an
// undone row and another repository's rows set nothing aside.
func TestMadeTaskSetAsideKeepsOldRows(t *testing.T) {
	t.Parallel()
	db := openTest(t, testdb.Fresh(t, SchemaKey(), buildTemplate))
	ctx := context.Background()
	t0 := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	const rows = madeTasksReadMax + 50

	save := func(m MadeTask) int64 {
		t.Helper()
		id, err := db.SaveMadeTask(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for i := range rows {
		save(MadeTask{Repo: "acme/app", Ref: fmt.Sprintf("mp-%d", i), Title: "Joined", MadeAt: t0.Add(time.Duration(i) * time.Hour),
			Olds: []MadeOld{{Ref: fmt.Sprintf("#%d", 1000+i), How: MadeSetAside}, {Ref: fmt.Sprintf("#%d", 5000+i), How: MadeClosedIssue}}})
	}
	// Newer rows, months later: the oldest are past 90 days and still count.
	late := t0.Add(200 * 24 * time.Hour)
	save(MadeTask{Repo: "acme/app", Ref: "mp-new", Title: "Joined again", MadeAt: late,
		Olds: []MadeOld{{Ref: "#1000", How: MadeSetAside}}})
	undone := save(MadeTask{Repo: "acme/app", Ref: "mp-undone", Title: "Undone", MadeAt: late.Add(time.Hour),
		Olds: []MadeOld{{Ref: "#9999", How: MadeSetAside}}})
	if _, ok, err := db.UndoMadeTask(ctx, "acme/app", undone, late.Add(2*time.Hour)); err != nil || !ok {
		t.Fatalf("undo = %v, %v", ok, err)
	}
	save(MadeTask{Repo: "other/app", Ref: "mp-other", Title: "Elsewhere", MadeAt: late,
		Olds: []MadeOld{{Ref: "#8888", How: MadeSetAside}}})

	aside, err := db.MadeTaskSetAside(ctx, "Acme/App")
	if err != nil {
		t.Fatal(err)
	}
	if len(aside) != rows {
		t.Errorf("set aside %d tasks, want %d", len(aside), rows)
	}
	for i := range rows {
		ref, want := fmt.Sprintf("#%d", 1000+i), fmt.Sprintf("mp-%d", i)
		if i == 0 {
			want = "mp-new"
		}
		if aside[ref] != want {
			t.Errorf("%s joined into %q, want %q", ref, aside[ref], want)
		}
	}
	for _, ref := range []string{"#5000", "#9999", "#8888"} {
		if into, ok := aside[ref]; ok {
			t.Errorf("%s set aside into %s", ref, into)
		}
	}
}
