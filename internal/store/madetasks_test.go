package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/testdb"
)

// #34: a made task is kept and read back by another server copy; the old
// tasks it set aside are read for the router (an undone one sets nothing
// aside); Undo goes through once, only within 7 days; own tasks closed as
// joined open again on Undo, and only those closed that way.
func TestMadeTasks(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	other := openTest(t, url)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

	for name, m := range map[string]MadeTask{
		"no ref":     {Repo: "acme/app", Title: "x", MadeAt: t0, Olds: []MadeOld{{Ref: "#1", How: MadeSetAside}}},
		"no olds":    {Repo: "acme/app", Ref: "#9", Title: "x", MadeAt: t0},
		"no how":     {Repo: "acme/app", Ref: "#9", Title: "x", MadeAt: t0, Olds: []MadeOld{{Ref: "#1"}}},
		"no time":    {Repo: "acme/app", Ref: "#9", Title: "x", Olds: []MadeOld{{Ref: "#1", How: MadeSetAside}}},
		"no old ref": {Repo: "acme/app", Ref: "#9", Title: "x", MadeAt: t0, Olds: []MadeOld{{How: MadeSetAside}}},
	} {
		if _, err := db.SaveMadeTask(ctx, m); err == nil {
			t.Errorf("%s: kept", name)
		}
	}

	issues := MadeTask{Repo: "Acme/App", Ref: "mp-aaaaaa", Title: "Do the 2 renames in web as one task", By: "octo", MadeAt: t0,
		Olds: []MadeOld{{Ref: "#1", Title: "Rename a", How: MadeSetAside}, {Ref: "#2", Title: "Rename b", How: MadeClosedIssue}}}
	id, err := db.SaveMadeTask(ctx, issues)
	if err != nil {
		t.Fatal(err)
	}
	aside, err := other.MadeTaskSetAside(ctx, "acme/app")
	if err != nil || len(aside) != 1 || aside["#1"] != "mp-aaaaaa" {
		t.Fatalf("set aside = %v, %v; want #1 into mp-aaaaaa only", aside, err)
	}
	list, err := other.MadeTasksSince(ctx, "ACME/app", t0.Add(-time.Hour))
	if err != nil || len(list) != 1 || list[0].ID != id || list[0].By != "octo" || len(list[0].Olds) != 2 || list[0].Olds[0].Title != "Rename a" || !list[0].UndoneAt.IsZero() {
		t.Fatalf("since = %+v, %v", list, err)
	}

	// Undo: not after 7 days, once within them, then the task sets nothing aside.
	if _, ok, err := db.UndoMadeTask(ctx, "acme/app", id, t0.Add(MadeTaskUndoFor+time.Minute)); err != nil || ok {
		t.Fatalf("undo after 7 days = %v, %v", ok, err)
	}
	if m, ok, err := db.UndoMadeTask(ctx, "acme/app", id, t0.Add(time.Hour)); err != nil || !ok || m.UndoneAt.IsZero() {
		t.Fatalf("undo = %+v, %v, %v", m, ok, err)
	}
	if _, ok, err := other.UndoMadeTask(ctx, "acme/app", id, t0.Add(2*time.Hour)); err != nil || ok {
		t.Fatalf("second undo = %v, %v", ok, err)
	}
	if aside, err := db.MadeTaskSetAside(ctx, "acme/app"); err != nil || len(aside) != 0 {
		t.Fatalf("set aside after undo = %v, %v", aside, err)
	}
	if _, ok, err := db.UndoMadeTask(ctx, "other/app", id, t0.Add(time.Hour)); err != nil || ok {
		t.Fatalf("another repository's undo = %v, %v", ok, err)
	}

	// Own tasks: closed as joined, reopened on Undo; one done another way stays done.
	for _, ref := range []string{"a-1", "a-2", "a-3"} {
		if _, err := db.PutOwnTask(ctx, OwnTask{Repo: "acme/app", Ref: ref, Title: "Move " + ref, By: "octo", Order: t0}, OwnTaskPut{}, t0); err != nil {
			t.Fatal(err)
		}
	}
	made := MadeTask{Ref: "mp-bbbbbb"}
	closed, err := db.CloseJoinedOwnTasks(ctx, "Acme/App", []string{"a-1", "a-2", "gone"}, made.JoinedBy(), t0)
	slices.Sort(closed)
	if err != nil || !slices.Equal(closed, []string{"a-1", "a-2"}) {
		t.Fatalf("closed = %v, %v", closed, err)
	}
	open, _ := db.OpenOwnTasks(ctx, "acme/app", 10)
	if len(open) != 1 || open[0].Ref != "a-3" {
		t.Fatalf("open after closing = %+v", open)
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "a-3", "mergepace", t0); err != nil {
		t.Fatal(err)
	}
	opened, err := other.ReopenJoinedOwnTasks(ctx, "acme/app", []string{"a-1", "a-2", "a-3"}, made.JoinedBy(), t0.Add(time.Hour))
	slices.Sort(opened)
	if err != nil || !slices.Equal(opened, []string{"a-1", "a-2"}) {
		t.Fatalf("reopened = %v, %v; want a-1 and a-2, not a-3 (done by a merge)", opened, err)
	}
}
