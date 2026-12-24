package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/notify"
)

// #46: who gets what, and each thing claimed once, across server copies.
func TestEmailSends(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.SetEmailChoice(ctx, 1, emailchoice.Needs, now))
	must(db.AskEmailAddress(ctx, 1, "me@example.com", "h", now))
	if ps, err := db.EmailPeople(ctx, emailchoice.Needs); err != nil || len(ps) != 0 {
		t.Fatalf("before confirming: %+v, %v", ps, err)
	}
	must(db.ConfirmEmailAddress(ctx, 1, "h", now.Add(time.Minute)))
	must(db.SetEmailZone(ctx, 1, -300))
	ps, err := db.EmailPeople(ctx, emailchoice.Needs)
	if err != nil || len(ps) != 1 || ps[0].ID != 1 || ps[0].Address != "me@example.com" || !ps[0].Since.Equal(now.Add(time.Minute)) || ps[0].ZoneMinutes != -300 {
		t.Fatalf("%+v, %v", ps, err)
	}
	if ps, _ := db.EmailPeople(ctx, emailchoice.Digest); len(ps) != 0 {
		t.Fatalf("the digest: %+v", ps)
	}
	p := ps[0]

	// Four copies at once: one claims, one email counts.
	var wg sync.WaitGroup
	got := make([][]int64, 4)
	for i := range got {
		wg.Go(func() { got[i], _ = db.ClaimEmail(ctx, p, emailchoice.Needs, []int64{5, 6}, now) })
	}
	wg.Wait()
	if all := slices.Sorted(slices.Values(slices.Concat(got...))); !slices.Equal(all, []int64{5, 6}) {
		t.Fatalf("claimed %v", got)
	}
	if un, err := db.UnsentEmails(ctx, 1, []int64{7, 6, 4}); err != nil || !slices.Equal(un, []int64{7, 4}) {
		t.Fatalf("unsent %v, %v", un, err)
	}
	must(db.ReleaseEmail(ctx, 1, []int64{6}))
	if mine, err := db.ClaimEmail(ctx, p, emailchoice.Needs, []int64{5, 6}, now); err != nil || !slices.Equal(mine, []int64{6}) {
		t.Fatalf("after a failed send: %v, %v", mine, err)
	}

	// Skipped: done without an email, and not one of the day's most (the
	// count below would stop short).
	must(db.SkipEmails(ctx, 1, []int64{9, -20261224}, now))
	if un, err := db.UnsentEmails(ctx, 1, []int64{9, -20261224, 10}); err != nil || !slices.Equal(un, []int64{10}) {
		t.Fatalf("after a skip: %v, %v", un, err)
	}
	if mine, err := db.ClaimEmail(ctx, p, emailchoice.Needs, []int64{9}, now); err != nil || len(mine) != 0 {
		t.Fatalf("a skipped one claimed: %v, %v", mine, err)
	}

	// Not for another choice or an old address.
	if mine, err := db.ClaimEmail(ctx, p, emailchoice.Digest, []int64{8}, now); err != nil || len(mine) != 0 {
		t.Fatalf("the other choice: %v, %v", mine, err)
	}
	old := p
	old.Address = "old@example.com"
	if mine, err := db.ClaimEmail(ctx, old, emailchoice.Needs, []int64{8}, now); err != nil || len(mine) != 0 {
		t.Fatalf("an old address: %v, %v", mine, err)
	}

	// The day's most, and the next day.
	for i := int64(2); i < emailchoice.MostADay; i++ {
		if mine, err := db.ClaimEmail(ctx, p, emailchoice.Needs, []int64{100 + i}, now); err != nil || len(mine) != 1 {
			t.Fatalf("email %d: %v, %v", i+1, mine, err)
		}
	}
	if mine, err := db.ClaimEmail(ctx, p, emailchoice.Needs, []int64{200}, now); err != nil || len(mine) != 0 {
		t.Fatalf("past the most: %v, %v", mine, err)
	}
	if mine, err := db.ClaimEmail(ctx, p, emailchoice.Needs, []int64{200}, now.Add(24*time.Hour)); err != nil || len(mine) != 1 {
		t.Fatalf("the next day: %v, %v", mine, err)
	}

	must(db.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "write", Seen: now, First: now}))
	if vs, err := db.EmailRepos(ctx, 1, now.Add(-time.Hour), 10); err != nil || len(vs) != 1 || vs[0].Repo != "acme/app" || vs[0].Login != "octo" {
		t.Fatalf("%+v, %v", vs, err)
	}

	// What was sent goes with the choice.
	if _, err := db.pool.Exec(ctx, `DELETE FROM email_choices WHERE person = 1`); err != nil {
		t.Fatal(err)
	}
	var left int
	must(db.pool.QueryRow(ctx, `SELECT count(*) FROM email_sends`).Scan(&left))
	if left != 0 {
		t.Fatalf("%d sends left", left)
	}
}
