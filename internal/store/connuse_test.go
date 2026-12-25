package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
)

// The use comes from the database itself: this test's own connection is
// one, out of a most below max_connections.
func TestReadConnUse(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	u, err := db.ReadConnUse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !u.Known() || u.InUse < 1 || u.InUse > u.Most {
		t.Fatalf("use %+v, want at least this connection out of a known most", u)
	}
}

// A database that doesn't say its most, or says something that isn't a
// number, is "not known" (0); the reserved slots come off.
func TestConnMost(t *testing.T) {
	t.Parallel()
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		name          string
		most, su, res *string
		want          int
	}{
		{"all said", s("100"), s("3"), s("2"), 95},
		{"no reserved_connections", s("100"), s("3"), nil, 97},
		{"not said", nil, s("3"), s("0"), 0},
		{"not a number", s("lots"), nil, nil, 0},
		{"nothing left", s("3"), s("3"), nil, 0},
		{"bad reserve counts as none", s("50"), s("x"), nil, 50},
	} {
		if got := connMost(c.most, c.su, c.res); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

// The time it went over is kept until cleared, the first one wins, and the
// case about connections opens once and closes once.
func TestConnOverAndCase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := testDB(t)
	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	since, err := db.MarkConnOver(ctx, t0)
	if err != nil || !since.Equal(t0) {
		t.Fatalf("first mark: %v %v", since, err)
	}
	if since, err = db.MarkConnOver(ctx, t0.Add(time.Minute)); err != nil || !since.Equal(t0) {
		t.Fatalf("second mark: %v %v, want the first time kept", since, err)
	}
	if err := db.ClearConnOver(ctx); err != nil {
		t.Fatal(err)
	}
	if since, err = db.MarkConnOver(ctx, t0.Add(2*time.Minute)); err != nil || !since.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("mark after clear: %v %v", since, err)
	}
	if closed, err := db.CloseConnCase(ctx, "why", t0); err != nil || closed {
		t.Fatalf("closed %v %v with none open", closed, err)
	}
	id, opened, err := db.SawServerError(ctx, operator.ConnCause, "title", "v1", t0)
	if err != nil || !opened {
		t.Fatalf("open: %v %v", opened, err)
	}
	other, _, err := db.SawServerError(ctx, "another-error", "title", "v1", t0)
	if err != nil {
		t.Fatal(err)
	}
	if closed, err := db.CloseConnCase(ctx, operator.ConnClosedWhy, t0.Add(time.Hour)); err != nil || !closed {
		t.Fatalf("close: %v %v", closed, err)
	}
	c, _, err := db.OperatorCaseOf(ctx, id)
	if err != nil || c.Open() || c.ClosedWhy != operator.ConnClosedWhy || c.ClosedBy != "" {
		t.Fatalf("case after close: %+v %v", c, err)
	}
	if o, _, err := db.OperatorCaseOf(ctx, other); err != nil || !o.Open() {
		t.Fatalf("another error's case closed too: %+v %v", o, err)
	}
}
