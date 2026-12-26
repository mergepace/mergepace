package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/slowpage"
)

// #1405: the tracer counts a query and a bulk copy in the answer's waits.
func TestWaitTracerCountsQueries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	w := slowpage.NewWaits(func() time.Time { return now })
	ctx := slowpage.With(context.Background(), w)
	var tr waitTracer
	q := tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{})
	now = now.Add(200 * time.Millisecond)
	tr.TraceQueryEnd(q, nil, pgx.TraceQueryEndData{})
	c := tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{})
	now = now.Add(100 * time.Millisecond)
	tr.TraceCopyFromEnd(c, nil, pgx.TraceCopyFromEndData{})
	if tot := w.Totals(time.Second); tot.DBQueries != 2 || tot.DB != 300*time.Millisecond {
		t.Fatalf("totals = %+v, want 2 queries, 300 ms", tot)
	}
	// With no Waits in the context nothing is noted and nothing fails.
	tr.TraceQueryEnd(tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{}), nil, pgx.TraceQueryEndData{})
}
