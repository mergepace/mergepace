package store

import (
	"context"
	"testing"
	"time"
)

// A wait is saved with its person, gets its account once it is read,
// lasts 30 days, and ends when dropped (#1795).
func TestInstallWaits(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	since := at.AddDate(0, 0, -InstallWaitDays)
	if err := db.SaveInstallWait(ctx, InstallWait{AskedAt: at}); err == nil {
		t.Fatal("a wait with no person was saved")
	}
	if _, ok, err := db.InstallWaitOf(ctx, 5, since); err != nil || ok {
		t.Fatalf("a wait before any was saved: %v, %v", ok, err)
	}
	if err := db.SaveInstallWait(ctx, InstallWait{UserID: 5, AskedAt: at, Had: "0a0b0c0d", Have: 1}); err != nil {
		t.Fatal(err)
	}
	w, ok, err := db.InstallWaitOf(ctx, 5, since)
	if err != nil || !ok || w.Had != "0a0b0c0d" || w.Have != 1 || w.Many || w.Account != "" || !w.AskedAt.Equal(at) {
		t.Fatalf("saved wait = %+v, %v, %v", w, ok, err)
	}
	if _, ok, _ := db.InstallWaitOf(ctx, 6, since); ok {
		t.Fatal("another person sees the wait")
	}
	// The account of an older ask doesn't land on a newer one.
	if err := db.SetInstallWaitAccount(ctx, 5, at.Add(-time.Hour), "old"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetInstallWaitAccount(ctx, 5, at, "acme"); err != nil {
		t.Fatal(err)
	}
	if w, _, _ := db.InstallWaitOf(ctx, 5, since); w.Account != "acme" {
		t.Fatalf("account = %q, want acme", w.Account)
	}
	// Past 30 days it counts as none, and a later save drops it.
	if _, ok, _ := db.InstallWaitOf(ctx, 5, at.Add(time.Second)); ok {
		t.Fatal("a wait older than since still counts")
	}
	later := at.AddDate(0, 0, InstallWaitDays+1)
	if err := db.SaveInstallWait(ctx, InstallWait{UserID: 6, AskedAt: later, Many: true, Have: 300}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.InstallWaitOf(ctx, 5, time.Time{}); ok {
		t.Fatal("an expired wait was kept")
	}
	if w, ok, _ := db.InstallWaitOf(ctx, 6, later.AddDate(0, 0, -InstallWaitDays)); !ok || !w.Many || w.Have != 300 {
		t.Fatalf("many wait = %+v, %v", w, ok)
	}
	if err := db.DropInstallWait(ctx, 6); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.InstallWaitOf(ctx, 6, time.Time{}); ok {
		t.Fatal("a dropped wait is still there")
	}
}
