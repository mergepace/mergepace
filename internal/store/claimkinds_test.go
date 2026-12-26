package store

import (
	"context"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/builderkinds"
)

// A claim keeps the kinds it was given (#1248): read back as saved, a
// claim given none read as kept with none, another claim or repository as
// nothing kept, and a second save replaces the first.
func TestClaimKinds(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, ok, err := db.ClaimKinds(ctx, "acme/app", "l1"); ok || err != nil {
		t.Fatalf("nothing saved yet: ok %v, %v", ok, err)
	}
	db1 := []builderkinds.Given{{Name: "Database", Text: "Add first."}, {Name: "Tests", Text: "A test that fails."}}
	if err := db.SaveClaimKinds(ctx, "Acme/App", "l1", db1); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveClaimKinds(ctx, "acme/app", "l2", nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.ClaimKinds(ctx, "acme/app", "l1")
	if err != nil || !ok || !slices.Equal(got, db1) {
		t.Fatalf("l1: %v %v %v", got, ok, err)
	}
	if got, ok, err := db.ClaimKinds(ctx, "acme/app", "l2"); err != nil || !ok || len(got) != 0 {
		t.Fatalf("a claim given none: %v %v %v", got, ok, err)
	}
	if _, ok, _ := db.ClaimKinds(ctx, "acme/other", "l1"); ok {
		t.Fatal("another repository's claim reads as kept")
	}
	if err := db.SaveClaimKinds(ctx, "acme/app", "l1", db1[:1]); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.ClaimKinds(ctx, "acme/app", "l1"); !slices.Equal(got, db1[:1]) {
		t.Fatalf("a second save doesn't replace the first: %v", got)
	}
	if db.SaveClaimKinds(ctx, "", "l1", nil) == nil || db.SaveClaimKinds(ctx, "acme/app", "", nil) == nil {
		t.Fatal("a save with no repository or claim is kept")
	}
}
