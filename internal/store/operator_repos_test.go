package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
)

func TestOperatorRepoOrderIsByWhenAdded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i, repo := range []string{"acme/zeta", "acme/alpha", "other/x", "acme/mid"} {
		if _, err := db.TakeOnRepo(ctx, repo, opNow.Add(time.Duration(i)*time.Minute), false); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.OperatorRepoOrder(ctx, "Acme")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/zeta", "acme/alpha", "acme/mid"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

func TestOperatorOpenCount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if n, err := db.OperatorOpenCount(ctx, 0); err != nil || n != 0 {
		t.Fatalf("empty: %d %v", n, err)
	}
	id, _, err := db.SawServerError(ctx, "k", "A page failed", "v1", opNow)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := db.OperatorOpenCount(ctx, 0); n != 1 {
		t.Fatalf("open %d, want 1", n)
	}
	if ok, err := db.CloseOperatorCase(ctx, id, "me", "Fixed", opNow); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if n, _ := db.OperatorOpenCount(ctx, 0); n != 0 {
		t.Fatalf("open %d after close, want 0", n)
	}
}

// Stuck work in a workspace a person runs is left out of their count and
// nobody else's; a server error counts for everyone.
func TestOperatorCountLeavesOutWorkspacesYouRun(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, repo := range []string{"acme/app", "other/x"} {
		if _, err := db.SyncStuckCases(ctx, repo, []operator.Found{{Kind: "merge_failed", Ref: "#1", Since: opNow}}, map[string]bool{"merge_failed": true}, opNow); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.SawServerError(ctx, "k", "A page failed", "v1", opNow); err != nil {
		t.Fatal(err)
	}
	for _, v := range []notify.Viewer{
		{Person: 7, Login: "octo", Repo: "Acme/App", Access: "admin", Seen: opNow},
		{Person: 7, Login: "octo", Repo: "Acme/Web", Access: "admin", Seen: opNow},
		{Person: 7, Login: "octo", Repo: "other/x", Access: "write", Seen: opNow}, // writes there, doesn't run it
	} {
		if err := db.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if runs, err := db.OperatorRuns(ctx, 7); err != nil || !slices.Equal(runs, []string{"acme"}) {
		t.Errorf("runs %v %v, want acme", runs, err)
	}
	for person, want := range map[int64]int{7: 2, 8: 3, 0: 3} {
		if n, err := db.OperatorOpenCount(ctx, person); err != nil || n != want {
			t.Errorf("person %d: %d %v, want %d", person, n, err, want)
		}
	}
}
