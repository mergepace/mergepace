package store

import (
	"context"
	"testing"
	"time"
)

// Train marks (#6452): an edit sees the saved mark, saves, keeps or drops
// it; only marks ready since the time asked for and not left out are
// ready; merged pull requests' marks are dropped; names ignore case.
func TestTrainMarks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	save := func(m TrainMark) func(TrainMark, bool) (TrainMark, TrainMarkEdit) {
		return func(TrainMark, bool) (TrainMark, TrainMarkEdit) { return m, TrainMarkSave }
	}
	if _, ok, err := db.TrainMarkOf(ctx, "acme/app", 1); ok || err != nil {
		t.Fatalf("a mark before any: %v %v", ok, err)
	}
	if _, _, err := db.EditTrainMark(ctx, "Acme/App", 1, t0, save(TrainMark{Head: "h1", Held: "Waiting: main moved"})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EditTrainMark(ctx, "acme/app", 2, t0, save(TrainMark{Head: "h2", Ready: t0})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EditTrainMark(ctx, "acme/app", 3, t0, save(TrainMark{Head: "h3", Ready: t0, Left: true})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EditTrainMark(ctx, "acme/other", 4, t0, save(TrainMark{Head: "h4", Ready: t0})); err != nil {
		t.Fatal(err)
	}

	// The edit sees what was saved, and an unchanged mark stays as it is.
	var seen TrainMark
	got, ok, err := db.EditTrainMark(ctx, "ACME/app", 1, t0.Add(time.Hour), func(cur TrainMark, found bool) (TrainMark, TrainMarkEdit) {
		if !found {
			t.Error("the saved mark wasn't found")
		}
		seen = cur
		return TrainMark{Head: "nope"}, TrainMarkSame
	})
	if err != nil || !ok || got.Head != "h1" || seen.Held != "Waiting: main moved" || !seen.Updated.Equal(t0) || !seen.Ready.IsZero() {
		t.Fatalf("same: %+v %v %v, seen %+v", got, ok, err, seen)
	}

	// Joined: ready.
	if _, _, err := db.EditTrainMark(ctx, "acme/app", 1, t0.Add(time.Minute), func(cur TrainMark, _ bool) (TrainMark, TrainMarkEdit) {
		cur.Ready = t0.Add(time.Minute)
		return cur, TrainMarkSave
	}); err != nil {
		t.Fatal(err)
	}
	ready, err := db.ReadyTrainMarks(ctx, "acme/APP", t0)
	if err != nil || len(ready) != 2 || ready[0].PR != 2 || ready[1].PR != 1 || ready[1].Held != "Waiting: main moved" || !ready[1].Ready.Equal(t0.Add(time.Minute)) {
		t.Fatalf("ready %+v %v, want #2 then #1 (#3 was left out)", ready, err)
	}
	if ready, _ := db.ReadyTrainMarks(ctx, "acme/app", t0.Add(30*time.Second)); len(ready) != 1 || ready[0].PR != 1 {
		t.Fatalf("ready since later: %+v, want #1 only", ready)
	}

	// A drop of one, and of merged ones.
	if _, ok, err := db.EditTrainMark(ctx, "acme/app", 1, t0, func(TrainMark, bool) (TrainMark, TrainMarkEdit) { return TrainMark{}, TrainMarkDrop }); ok || err != nil {
		t.Fatalf("drop: %v %v", ok, err)
	}
	if _, ok, _ := db.TrainMarkOf(ctx, "acme/app", 1); ok {
		t.Fatal("a dropped mark is still there")
	}
	if err := db.DropTrainMarks(ctx, "ACME/app", []int{2, 3}); err != nil {
		t.Fatal(err)
	}
	if ready, _ := db.ReadyTrainMarks(ctx, "acme/app", t0); len(ready) != 0 {
		t.Fatalf("ready after the drop: %+v", ready)
	}
	if ready, _ := db.ReadyTrainMarks(ctx, "acme/other", t0); len(ready) != 1 {
		t.Fatalf("another repository's mark went too: %+v", ready)
	}

	// A mark needs a head; nothing is saved without one.
	if _, _, err := db.EditTrainMark(ctx, "acme/app", 5, t0, save(TrainMark{})); err == nil {
		t.Fatal("saved a mark with no head")
	}
}

// A repository keeps its newest MaxTrainMarks marks, and marks untouched
// for TrainMarkKeepFor go on the next save.
func TestTrainMarksBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	mark := func(pr int, at time.Time) {
		t.Helper()
		if _, _, err := db.EditTrainMark(ctx, "acme/app", pr, at, func(TrainMark, bool) (TrainMark, TrainMarkEdit) {
			return TrainMark{Head: "h", Ready: at}, TrainMarkSave
		}); err != nil {
			t.Fatal(err)
		}
	}
	mark(1, t0)
	for pr := 2; pr <= MaxTrainMarks+1; pr++ {
		mark(pr, t0.Add(time.Duration(pr)*time.Second))
	}
	if _, ok, _ := db.TrainMarkOf(ctx, "acme/app", 1); ok {
		t.Fatal("the oldest mark stayed past the cap")
	}
	if _, ok, _ := db.TrainMarkOf(ctx, "acme/app", 2); !ok {
		t.Fatal("a mark within the cap went")
	}
	mark(1, t0.Add(TrainMarkKeepFor+time.Hour))
	if _, ok, _ := db.TrainMarkOf(ctx, "acme/app", 2); ok {
		t.Fatal("a mark untouched for longer than TrainMarkKeepFor stayed")
	}
	if _, ok, _ := db.TrainMarkOf(ctx, "acme/app", 1); !ok {
		t.Fatal("the new mark went")
	}
}

// A mark's waiting time (First, #1166) is saved apart from Ready, so a
// mark no longer ready keeps it; zero is saved as none.
func TestTrainMarkFirst(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.FixedZone("x", 3600))
	if _, _, err := db.EditTrainMark(ctx, "acme/app", 1, t0, func(TrainMark, bool) (TrainMark, TrainMarkEdit) {
		return TrainMark{Head: "h1", First: t0}, TrainMarkSave
	}); err != nil {
		t.Fatal(err)
	}
	m, ok, err := db.TrainMarkOf(ctx, "acme/app", 1)
	if err != nil || !ok || !m.First.Equal(t0) || m.First.Location() != time.UTC || !m.Ready.IsZero() {
		t.Fatalf("saved %+v %v %v, want First %v in UTC and no Ready", m, ok, err, t0)
	}
	if _, _, err := db.EditTrainMark(ctx, "acme/app", 1, t0, func(cur TrainMark, _ bool) (TrainMark, TrainMarkEdit) {
		cur.First = time.Time{}
		return cur, TrainMarkSave
	}); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := db.TrainMarkOf(ctx, "acme/app", 1); !m.First.IsZero() {
		t.Fatalf("First cleared: %+v", m)
	}
}
