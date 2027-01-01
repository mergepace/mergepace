package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/stats"
)

// KindsFound counts, per kind and in any case, the pull requests it was
// started for and the changes it asked for since a time (#1237); failed
// starts, other repositories, starts of the general reviewer and old rows
// don't count.
func TestKindsFound(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	l := testLauncher(t, "l-found", "acme/app")
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	for i, s := range []launcher.Start{
		{ID: "s-fff0000001", Rule: "review_kind", Kind: "Database", PR: 1, Result: launcher.ResultSent},
		{ID: "s-fff0000002", Rule: "review_kind", Kind: "Database", PR: 1, Result: launcher.ResultSent}, // the same pull request again
		{ID: "s-fff0000003", Rule: "review_kind", Kind: "database", PR: 2, Result: launcher.ResultSent},
		{ID: "s-fff0000004", Rule: "review_kind", Kind: "Database", PR: 3, Result: launcher.ResultFailed},
		{ID: "s-fff0000005", Rule: "review_kind", Kind: "Tests", PR: 2, Result: launcher.ResultSent},
		{ID: "s-fff0000006", Rule: "review", PR: 2, Result: launcher.ResultSent},
	} {
		s.Repo, s.LauncherID, s.Role, s.Head, s.At = "acme/app", l.ID, launcher.RoleReviewer, "4f2a91c000000000000000000000000000000000", now.Add(-time.Duration(i)*time.Hour)
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	old := launcher.Start{ID: "s-fff0000007", Rule: "review_kind", Kind: "Tests", PR: 9, Result: launcher.ResultSent, Repo: "acme/app", LauncherID: l.ID, Role: launcher.RoleReviewer, Head: "4f2a91c000000000000000000000000000000000", At: now.AddDate(0, 0, -40)}
	if err := db.AddStart(ctx, old); err != nil {
		t.Fatal(err)
	}
	for _, c := range []approvals.ChangeRequest{
		{ID: "c1", Repo: "acme/app", PR: 1, SHA: "a", Kind: "Database", Findings: "x", At: now},
		{ID: "c2", Repo: "acme/app", PR: 2, SHA: "b", Kind: "database", Findings: "x", Advice: true, At: now},
		{ID: "c3", Repo: "acme/app", PR: 2, SHA: "b", Kind: "Database", Findings: "x", At: now.AddDate(0, 0, -40)},
		{ID: "c5", Repo: "acme/app", PR: 2, SHA: "b", Kind: "", Findings: "x", At: now}, // the general reviewer's
		{ID: "c4", Repo: "other/app", PR: 2, SHA: "b", Kind: "Database", Findings: "x", At: now},
	} {
		if err := db.Approvals().AddChangeRequest(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.KindsFound(ctx, "ACME/app", now.AddDate(0, 0, -30))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["database"] != (stats.KindFound{Read: 2, Asked: 2}) || got["tests"] != (stats.KindFound{Read: 1}) {
		t.Fatalf("found: %+v", got)
	}
}
