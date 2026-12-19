package store

import (
	"context"
	"errors"
	"strings"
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
	if err := db.SaveRecoveryCase(ctx, id, "the case"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LinkRecoveryStart(ctx, "acme/app", id, "s-1"); err != nil {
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
	if _, err := db.LinkRecoveryStart(ctx, "acme/app", id, "s-3"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("link on a closed check: %v", err)
	}
	if _, found, _ := db.RecoveryCheckForStart(ctx, "acme/app", "s-1"); found {
		t.Fatal("closed check found")
	}
}

// A check takes one start: the same ID again is fine, another is refused;
// a closed check, another repository's check, and a model helper's check
// refuse any.
func TestRecoveryLinkStartOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	id, _, err := db.OpenRecoveryCheck(ctx, "Acme/App", "k", "agent", "l-1", now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveRecoveryCase(ctx, id, "the case"); err != nil {
		t.Fatal(err)
	}
	c, err := db.LinkRecoveryStart(ctx, "ACME/app", id, " s-1 ")
	if err != nil || c.ID != id || c.StartID != "s-1" || c.Case != "the case" || c.Helper != "agent" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err = db.LinkRecoveryStart(ctx, "acme/app", id, "s-1"); err != nil || c.StartID != "s-1" {
		t.Fatalf("same start again: %+v %v", c, err)
	}
	if _, err = db.LinkRecoveryStart(ctx, "acme/app", id, "s-2"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("second start: %v", err)
	}
	if _, err = db.LinkRecoveryStart(ctx, "acme/app", id, ""); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("empty start: %v", err)
	}
	if _, err = db.LinkRecoveryStart(ctx, "acme/other", id, "s-1"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("another repo's check: %v", err)
	}
	if err := db.CloseRecoveryCheck(ctx, id, RecoveryEnd{Decision: "tell"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.LinkRecoveryStart(ctx, "acme/app", id, "s-1"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("closed check: %v", err)
	}

	// A model helper's check is not an agent's.
	mid, _, err := db.OpenRecoveryCheck(ctx, "acme/app", "k2", "model", "m-1", now.Add(3*time.Hour), now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.LinkRecoveryStart(ctx, "acme/app", mid, "s-9"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("model helper's check: %v", err)
	}
	if err := db.CloseRecoveryCheck(ctx, mid, RecoveryEnd{Decision: "tell"}, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Two checks in a row: the first start never reaches the second.
	id2, opened, err := db.OpenRecoveryCheck(ctx, "acme/app", "k3", "agent", "l-1", now.Add(5*time.Hour), now.Add(4*time.Hour))
	if err != nil || !opened {
		t.Fatal(opened, err)
	}
	if _, err = db.LinkRecoveryStart(ctx, "acme/app", id2, "s-3"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.RecoveryCheckForStart(ctx, "acme/app", "s-1"); found {
		t.Fatal("first check's start found on the second")
	}
}

// The case is kept for an open check only, trimmed to its most.
func TestRecoveryCaseSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	id, _, err := db.OpenRecoveryCheck(ctx, "acme/app", "k", "agent", "l-1", now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveRecoveryCase(ctx, id, strings.Repeat("x", recoveryCaseMax+10)); err != nil {
		t.Fatal(err)
	}
	last, _, _ := db.LastRecoveryCheck(ctx, "acme/app")
	if len(last.Case) != recoveryCaseMax {
		t.Fatalf("case length %d", len(last.Case))
	}
	if err := db.SaveRecoveryCase(ctx, id, "short"); err != nil {
		t.Fatal(err)
	}
	if last, _, _ = db.LastRecoveryCheck(ctx, "acme/app"); last.Case != "short" {
		t.Fatalf("case %q", last.Case)
	}
	if err := db.CloseRecoveryCheck(ctx, id, RecoveryEnd{Decision: "tell"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveRecoveryCase(ctx, id, "late"); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("closed check: %v", err)
	}
}
