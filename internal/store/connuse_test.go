package store

import (
	"context"
	"crypto/rand"
	"fmt"
	neturl "net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/testdb"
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

// Read as an ordinary role (not a superuser, no pg_read_all_stats, as on
// a managed database), the use still counts another role's connection and
// the reader's own: pg_stat_activity would hide both and read 0.
func TestReadConnUseCountsOtherRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	stamp := time.Now().UnixNano()
	other, reader := fmt.Sprintf("mp_test_conn_other_%d", stamp), fmt.Sprintf("mp_test_conn_reader_%d", stamp)
	pass := rand.Text()
	if _, err := db.pool.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", other, pass)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, "CREATE ROLE "+reader); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.pool.Exec(context.Background(), "DROP ROLE IF EXISTS "+other)
		db.pool.Exec(context.Background(), "DROP ROLE IF EXISTS "+reader)
	})
	u, err := neturl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	u.User = neturl.UserPassword(other, pass)
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+reader); err != nil {
		t.Fatal(err)
	}
	got, err := readConnUse(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if got.InUse < 2 {
		t.Fatalf("in use %d as an ordinary role, want at least 2 (the other role's connection and this one)", got.InUse)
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
