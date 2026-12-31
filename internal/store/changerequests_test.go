package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
)

// A kind's change request is saved (#1514): read back for its pull
// request, newest first and by ID, from a store that moved to the
// database, and by any case of the repository; the same ID again changes
// nothing, and an old one is deleted with the approvals.
func TestChangeRequests(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	older := approvals.ChangeRequest{ID: "a1", Repo: "Acme/App", PR: 7, SHA: "abc", Kind: "Database", Agent: "octo/rev-s-1", Findings: "Locks the table.\nmigrations/1.sql:3", At: now}
	newer := approvals.ChangeRequest{ID: "a2", Repo: "acme/app", PR: 7, SHA: "def", Kind: "Security", Agent: "octo/rev-s-2", Findings: "A secret in a log.", Advice: true, At: now.Add(time.Minute)}
	st := &approvals.Store{}
	if err := st.AskChanges(ctx, older); err != nil {
		t.Fatal(err)
	}
	// Made in memory, then moved with the approvals.
	if err := st.UseBackend(ctx, db.Approvals()); err != nil {
		t.Fatal(err)
	}
	if err := st.AskChanges(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := db.Approvals().AddChangeRequest(ctx, approvals.ChangeRequest{ID: "a1", Repo: "acme/app", PR: 7, SHA: "zzz", Kind: "Tests", Findings: "x", At: now}); err != nil {
		t.Fatal(err)
	}
	got, err := (&approvals.Store{}).Requests(ctx, "acme/app", 7)
	if err != nil || len(got) != 0 {
		t.Fatalf("a store of its own: %+v %v", got, err)
	}
	got, err = st.Requests(ctx, "ACME/app", 7)
	if err != nil || len(got) != 2 || got[0].ID != "a2" || !got[0].Advice || got[1].SHA != "abc" || got[1].Findings != older.Findings || !got[1].At.Equal(now) {
		t.Fatalf("requests: %+v %v", got, err)
	}
	if r, ok, err := st.RequestByID(ctx, "acme/APP", "a1"); err != nil || !ok || r.Kind != "Database" || r.PR != 7 {
		t.Fatalf("by id: %+v %v %v", r, ok, err)
	}
	if _, ok, err := st.RequestByID(ctx, "acme/other", "a1"); err != nil || ok {
		t.Fatalf("another repository's id: %v %v", ok, err)
	}
	if n, err := db.DeleteOldChangeRequests(ctx, now.Add(approvals.Keep+30*time.Second)); err != nil || n != 1 {
		t.Fatalf("delete old: %d %v", n, err)
	}
	if got, err := st.Requests(ctx, "acme/app", 7); err != nil || len(got) != 1 || got[0].ID != "a2" {
		t.Fatalf("after delete: %+v %v", got, err)
	}
}
