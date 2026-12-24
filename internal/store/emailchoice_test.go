package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
)

// #45: a choice and its confirmed address are saved per person; a link
// confirms once, for a day, for its own person; the limits hold.
func TestEmailChoice(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	want := func(person int64, choice emailchoice.Choice, address, pending string) {
		t.Helper()
		got, err := db.EmailChoice(ctx, person)
		if err != nil || got.Choice != choice || got.Address != address || got.Pending != pending {
			t.Fatalf("person %d: %+v, %v; want %s, %q, %q", person, got, err, choice, address, pending)
		}
	}
	want(1, emailchoice.Nothing, "", "")
	if err := db.SetEmailChoice(ctx, 1, emailchoice.Digest, now); err != nil {
		t.Fatal(err)
	}
	if err := db.SetEmailChoice(ctx, 1, "all", now); !errors.Is(err, emailchoice.ErrChoice) {
		t.Fatalf("an unknown choice: %v", err)
	}
	if err := db.AskEmailAddress(ctx, 1, "me@example.com", "h1", now); err != nil {
		t.Fatal(err)
	}
	want(1, emailchoice.Digest, "", "me@example.com")
	want(2, emailchoice.Nothing, "", "")
	for name, c := range map[string]struct {
		person int64
		hash   string
		at     time.Time
	}{
		"another person": {2, "h1", now},
		"another link":   {1, "h2", now},
		"no link":        {1, "", now},
		"a day later":    {1, "h1", now.Add(emailchoice.LinkLifetime)},
	} {
		if err := db.ConfirmEmailAddress(ctx, c.person, c.hash, c.at); !errors.Is(err, emailchoice.ErrLink) {
			t.Errorf("%s: confirm: %v", name, err)
		}
		if _, err := db.WaitingEmail(ctx, c.person, c.hash, c.at); !errors.Is(err, emailchoice.ErrLink) {
			t.Errorf("%s: look: %v", name, err)
		}
	}
	if addr, err := db.WaitingEmail(ctx, 1, "h1", now); err != nil || addr != "me@example.com" {
		t.Fatalf("look: %q, %v", addr, err)
	}
	if err := db.ConfirmEmailAddress(ctx, 1, "h1", now); err != nil {
		t.Fatal(err)
	}
	want(1, emailchoice.Digest, "me@example.com", "")
	if err := db.ConfirmEmailAddress(ctx, 1, "h1", now); !errors.Is(err, emailchoice.ErrLink) {
		t.Fatalf("a second time: %v", err)
	}
	// An empty hash never confirms a row where nothing waits.
	if err := db.ConfirmEmailAddress(ctx, 1, "", now); !errors.Is(err, emailchoice.ErrLink) {
		t.Fatalf("an empty hash: %v", err)
	}

	// The limits: a minute apart, and past the day's most nothing is kept.
	if err := db.AskEmailAddress(ctx, 1, "b@example.com", "h3", now.Add(time.Second)); !errors.Is(err, emailchoice.ErrTooSoon) {
		t.Fatalf("too soon: %v", err)
	}
	for i := 1; i < emailchoice.AsksADay; i++ {
		if err := db.AskEmailAddress(ctx, 1, "b@example.com", "h4", now.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("link %d: %v", i+1, err)
		}
	}
	if err := db.AskEmailAddress(ctx, 1, "c@example.com", "h5", now.Add(9*time.Hour)); !errors.Is(err, emailchoice.ErrTooMany) {
		t.Fatalf("too many: %v", err)
	}
	want(1, emailchoice.Digest, "me@example.com", "b@example.com")
	if err := db.DropEmailPending(ctx, 1); err != nil {
		t.Fatal(err)
	}
	want(1, emailchoice.Digest, "me@example.com", "")

	// One address is asked for by a few people a day at most.
	for p := int64(10); p < 10+emailchoice.PeopleADay; p++ {
		if err := db.AskEmailAddress(ctx, p, "Shared@example.com", "s", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AskEmailAddress(ctx, 20, "shared@example.com", "s", now); !errors.Is(err, emailchoice.ErrBusy) {
		t.Fatalf("a crowded address: %v", err)
	}
	// Person 10 moves on to another address: they still count for shared@.
	if err := db.AskEmailAddress(ctx, 10, "other@example.com", "o", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.AskEmailAddress(ctx, 13, "shared@example.com", "s", now.Add(2*time.Minute)); !errors.Is(err, emailchoice.ErrBusy) {
		t.Fatalf("a crowded address after one person moved on: %v", err)
	}
	// One of the people who counts asks again: still allowed.
	if err := db.AskEmailAddress(ctx, 11, "shared@example.com", "s", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("a person who counts already: %v", err)
	}
	if err := db.AskEmailAddress(ctx, 20, "shared@example.com", "s", now.Add(25*time.Hour)); err != nil {
		t.Fatalf("the next day: %v", err)
	}
	// Links older than a day are deleted as new ones are sent.
	var old int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM email_asks WHERE at <= $1`, now.Add(time.Hour)).Scan(&old); err != nil || old != 0 {
		t.Fatalf("links older than a day kept: %d, %v", old, err)
	}
}
