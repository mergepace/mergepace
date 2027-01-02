package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/newdefaults"
)

// A repository is told once per setting: the first time stays (another
// server copy telling later changes nothing), an answer is saved once, and
// repositories are kept apart, any case.
func TestNewDefaultsTold(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2027, 1, 2, 9, 15, 0, 0, time.UTC)
	const bu = newdefaults.BranchUpdates
	if got, err := db.NewDefaultsTold(ctx, "acme/app"); err != nil || len(got) != 0 {
		t.Fatalf("nothing told yet: %v %v", got, err)
	}
	first, err := db.TellNewDefault(ctx, "Acme/App", bu, t0)
	if err != nil || !first.At.Equal(t0) || first.Setting != bu || first.Answer != "" {
		t.Fatalf("first tell: %+v %v", first, err)
	}
	again, err := db.TellNewDefault(ctx, "acme/app", bu, t0.Add(time.Hour))
	if err != nil || !again.At.Equal(t0) {
		t.Fatalf("a second tell moved the time: %+v %v", again, err)
	}
	if _, err := db.TellNewDefault(ctx, "acme/other", bu, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TellNewDefault(ctx, "", bu, t0); err == nil {
		t.Fatal("a tell with no repository was saved")
	}
	if _, err := db.AnswerNewDefaults(ctx, "acme/app", []string{bu}, "maybe", t0); err == nil {
		t.Fatal("an unknown answer was saved")
	}
	if n, err := db.AnswerNewDefaults(ctx, "ACME/app", []string{bu, "not_told"}, newdefaults.AnswerOff, t0.Add(2*time.Hour)); err != nil || n != 1 {
		t.Fatalf("answer: %d %v", n, err)
	}
	if n, err := db.AnswerNewDefaults(ctx, "acme/app", []string{bu}, newdefaults.AnswerKept, t0.Add(3*time.Hour)); err != nil || n != 0 {
		t.Fatalf("a second answer changed the first: %d %v", n, err)
	}
	got, err := db.NewDefaultsTold(ctx, "acme/app")
	if err != nil || len(got) != 1 || got[0].Answer != newdefaults.AnswerOff || !got[0].AnsweredAt.Equal(t0.Add(2*time.Hour)) || !got[0].At.Equal(t0) {
		t.Fatalf("saved: %+v %v", got, err)
	}
	other, err := db.NewDefaultsTold(ctx, "acme/other")
	if err != nil || len(other) != 1 || other[0].Answer != "" || !other[0].At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("other repository: %+v %v", other, err)
	}
}
