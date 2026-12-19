package store

import (
	"context"
	"testing"
	"time"
)

// Hosted model spend adds up per organization (any case) and month.
func TestModelSpend(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	jan := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	for _, c := range []int64{3, 4} {
		if err := db.AddModelSpend(ctx, "Acme", jan, c); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.ModelSpend(ctx, "acme", jan.AddDate(0, 0, 5)); err != nil || n != 7 {
		t.Fatalf("January: %d, %v; want 7", n, err)
	}
	if n, err := db.ModelSpend(ctx, "acme", time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)); err != nil || n != 0 {
		t.Fatalf("February: %d, %v; want 0", n, err)
	}
}
