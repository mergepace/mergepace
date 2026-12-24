package store

import (
	"context"
	"slices"
	"testing"
	"time"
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
	if n, err := db.OperatorOpenCount(ctx); err != nil || n != 0 {
		t.Fatalf("empty: %d %v", n, err)
	}
	id, _, err := db.SawServerError(ctx, "k", "A page failed", "v1", opNow)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := db.OperatorOpenCount(ctx); n != 1 {
		t.Fatalf("open %d, want 1", n)
	}
	if ok, err := db.CloseOperatorCase(ctx, id, "me", "Fixed", opNow); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if n, _ := db.OperatorOpenCount(ctx); n != 0 {
		t.Fatalf("open %d after close, want 0", n)
	}
}
