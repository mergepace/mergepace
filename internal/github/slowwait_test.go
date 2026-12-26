package github

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/slowpage"
)

// #1405: a call to the code host is counted in the slow page line's waits.
func TestCallsCountInTheAnswersWaits(t *testing.T) {
	t.Parallel()
	clk := &safeClock{t: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	srv := countServer(t, time.Date(2026, 12, 26, 12, 50, 0, 0, time.UTC), func() int { return 4000 })
	c := countClient(srv, clk, quiet)
	w := slowpage.NewWaits(clk.now)
	ctx := slowpage.With(context.Background(), w)
	if _, err := c.GetRepo(ctx, "acme", "app"); err != nil {
		t.Fatal(err)
	}
	tot := w.Totals(time.Hour)
	if tot.CodeHostCalls != 1 || tot.Slowest != "GET (repository)" {
		t.Fatalf("totals = %+v, want one call named by its endpoint pattern", tot)
	}
}
