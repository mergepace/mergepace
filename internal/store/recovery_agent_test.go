package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Only the open check's own recovery start may answer, once; the case and
// the answer are kept and read back.
func TestRecoveryAgentAnswer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	id, opened, err := db.OpenRecoveryCheck(ctx, "Acme/App", "k", "agent", "l-1", now.Add(time.Hour), now)
	if err != nil || !opened {
		t.Fatal(opened, err)
	}
	if err := db.AnswerRecoveryCheck(ctx, "acme/app", "s-1", "{}", now); !errors.Is(err, ErrRecoveryAnswered) {
		t.Fatalf("answered before the start was set: %v", err)
	}
	if err := db.SetRecoveryStart(ctx, id, "s-1", "the case"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.RecoveryCheckForStart(ctx, "acme/app", "s-2"); found {
		t.Fatal("another start's check found")
	}
	if err := db.AnswerRecoveryCheck(ctx, "acme/app", "s-2", "{}", now); !errors.Is(err, ErrRecoveryAnswered) {
		t.Fatalf("another start answered: %v", err)
	}
	if err := db.AnswerRecoveryCheck(ctx, "acme/app", "s-1", `{"action":"ask_person"}`, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.AnswerRecoveryCheck(ctx, "acme/app", "s-1", "{}", now.Add(2*time.Minute)); !errors.Is(err, ErrRecoveryAnswered) {
		t.Fatalf("second answer: %v", err)
	}
	c, found, err := db.RecoveryCheckForStart(ctx, "ACME/app", "s-1")
	if err != nil || !found || c.Case != "the case" || !c.Answered.Equal(now.Add(time.Minute)) {
		t.Fatalf("%+v %v %v", c, found, err)
	}
	last, _, _ := db.LastRecoveryCheck(ctx, "acme/app")
	if last.StartID != "s-1" || last.Answer != `{"action":"ask_person"}` || last.Answered.IsZero() {
		t.Fatalf("last %+v", last)
	}
	if err := db.CloseRecoveryCheck(ctx, id, RecoveryEnd{Decision: "tell"}, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRecoveryStart(ctx, id, "s-3", "x"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("set on a closed check: %v", err)
	}
	if _, found, _ := db.RecoveryCheckForStart(ctx, "acme/app", "s-1"); found {
		t.Fatal("closed check found")
	}
}
