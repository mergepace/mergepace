package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// A start keeps the kind of reviewer it was made for (#1233): saved with
// it, read back with every start, and listed per head for start_info; the
// general reviewer's starts have none, and only a reviewer start may have
// one.
func TestStartKinds(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	l := testLauncher(t, "l-kinds", "acme/app")
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	head := "4f2a91c000000000000000000000000000000000"
	for i, s := range []launcher.Start{
		{ID: "s-aaa0000001", Rule: "review", Result: launcher.ResultSent},
		{ID: "s-aaa0000002", Rule: "review_kind", Kind: "Database", Result: launcher.ResultSent},
		{ID: "s-aaa0000003", Rule: "review_kind", Kind: "Security", Result: launcher.ResultPending},
		{ID: "s-aaa0000004", Rule: "review_kind", Kind: "Tests", Result: launcher.ResultFailed},
		{ID: "s-aaa0000005", Rule: "review_kind", Kind: "Database", Result: launcher.ResultSent},
	} {
		s.Repo, s.LauncherID, s.Role, s.PR, s.Head, s.At = "acme/app", l.ID, launcher.RoleReviewer, 7, head, at.Add(time.Duration(i)*time.Minute)
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []launcher.Start{
		{ID: "s-bbb0000001", Role: launcher.RoleBuilder, Kind: "Database"},
		{ID: "s-bbb0000002", Role: launcher.RoleReviewer, Kind: strings.Repeat("a", launcher.MaxKindChars+1)},
		{ID: "s-bbb0000003", Role: launcher.RoleReviewer, Kind: " Database"},
	} {
		bad.Repo, bad.LauncherID, bad.At, bad.Result = "acme/app", l.ID, at, launcher.ResultPending
		if err := db.AddStart(ctx, bad); err == nil {
			t.Errorf("start %s with kind %q was recorded", bad.ID, bad.Kind)
		}
	}
	starts, err := db.RecentStarts(ctx, "ACME/app", at)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, s := range starts {
		kinds[s.ID] = s.Kind
	}
	if len(kinds) != 5 || kinds["s-aaa0000001"] != "" || kinds["s-aaa0000002"] != "Database" || kinds["s-aaa0000003"] != "Security" {
		t.Fatalf("kinds read back: %v", kinds)
	}
	on, err := db.KindsOnHead(ctx, "acme/app", 7, strings.ToUpper(head))
	if err != nil || !slices.Equal(on, []string{"Database", "Security"}) {
		t.Fatalf("KindsOnHead: %v %v", on, err)
	}
	if on, err := db.KindsOnHead(ctx, "acme/app", 7, "other"); err != nil || len(on) != 0 {
		t.Fatalf("another head: %v %v", on, err)
	}
}
