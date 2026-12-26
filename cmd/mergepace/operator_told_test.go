package main

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// toldSite is a database with an operator (account 1, "octo") and someone
// else (account 2) who both signed in, and an operatorTold for it at told.
func toldSite(t *testing.T, at time.Time) (*store.DB, operatorTold) {
	t.Helper()
	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for id, who := range map[string]struct {
		user  int
		login string
	}{"a": {1, "Octo"}, "b": {2, "other"}} {
		if _, err := conn.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ($1, $2, $3, '\x00', $4, $5)`,
			id, who.user, who.login, at.Add(-time.Hour), at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	return db, operatorTold{conn: func() *store.DB { return db }, log: slog.New(slog.DiscardHandler),
		admins: func() []string { return []string{"octo"} },
		base:   func() string { return "https://m.example.com" },
		now:    func() time.Time { return at }}
}

func notesOf(t *testing.T, db *store.DB, person int64, at time.Time) []notify.Item {
	t.Helper()
	items, err := db.Items(context.Background(), person, time.Time{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

// A new case tells each operator who signed in once (even when told twice,
// as by two server copies), and nobody else, with no repository named.
func TestOperatorToldOncePerCaseAndOnlyOperators(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	db, told := toldSite(t, at)
	e := errorCases{conn: told.conn, told: told, wake: func() {}}
	id, opened, err := e.SawServerError(context.Background(), "k1", "A page failed", "v1", at)
	if err != nil || !opened {
		t.Fatalf("case: %d %v %v", id, opened, err)
	}
	told.Told(context.Background(), []int64{id}) // a second copy tells it too
	items := notesOf(t, db, 1, at)
	if len(items) != 1 || items[0].Kind != notify.KindOperatorCase || items[0].Repo != "" ||
		items[0].Link != fmt.Sprintf("https://m.example.com/admin/case/%d", id) {
		t.Fatalf("the operator got %+v", items)
	}
	if other := notesOf(t, db, 2, at); len(other) != 0 {
		t.Errorf("someone who isn't an operator got %+v", other)
	}
}

// faults.Together cases within a minute make one notification, built from
// the same limit the error tasks use.
func TestOperatorToldBurstIsOne(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	db, told := toldSite(t, at)
	e := errorCases{conn: told.conn, told: told, wake: func() {}}
	for i := range faults.Together {
		if _, opened, err := e.SawServerError(context.Background(), fmt.Sprintf("k%d", i), "A page failed", "v1", at.Add(time.Duration(i)*time.Second)); err != nil || !opened {
			t.Fatalf("case %d: %v %v", i, opened, err)
		}
	}
	items := notesOf(t, db, 1, at)
	var burst int
	for _, it := range items {
		if it.Text == "5 new cases need you." {
			burst++
		}
	}
	if burst != 1 {
		t.Fatalf("%d summaries in %+v, want 1", burst, items)
	}
	if len(items) != faults.Together { // the first four one each, then the one for all
		t.Errorf("%d notifications, want %d", len(items), faults.Together)
	}
}

// Stuck work opens its case without a notification, and is no part of a
// burst: a server error right after it is told as one case.
func TestStuckWorkTellsNoOperator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	db, told := toldSite(t, at)
	f := stuckCases(told.conn, told.log)
	for i := range faults.Together {
		items := []recovery.Item{{Kind: "merge_failed", Ref: "PR #4", Since: at.Add(-5 * time.Hour)}}
		if _, err := f.Note(ctx, fmt.Sprintf("acme%d/app", i), items, 0, at); err != nil {
			t.Fatal(err)
		}
	}
	if open, err := db.OperatorCases(ctx, true, 0, 0); err != nil || len(open) != faults.Together {
		t.Fatalf("%d cases %v, want %d", len(open), err, faults.Together)
	}
	if items := notesOf(t, db, 1, at); len(items) != 0 {
		t.Fatalf("stuck work told the operator: %+v", items)
	}
	e := errorCases{conn: told.conn, told: told, wake: func() {}}
	if _, _, err := e.SawServerError(ctx, "k1", "A page failed", "v1", at); err != nil {
		t.Fatal(err)
	}
	if items := notesOf(t, db, 1, at); len(items) != 1 || items[0].Text != "A new case needs you." {
		t.Errorf("the server error told %+v, want one new case", items)
	}
}

// Nothing set up: nothing is told and nothing panics.
func TestOperatorToldWithoutSetup(t *testing.T) {
	t.Parallel()
	operatorTold{}.Told(context.Background(), []int64{1})
	operatorTold{conn: func() *store.DB { return nil }, admins: func() []string { return nil }, now: time.Now}.Told(context.Background(), []int64{1})
}

// The connections case tells the operators when it opens, like any case.
func TestConnCaseTellsOperators(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	db, told := toldSite(t, at)
	c := connCases{DB: db, cases: errorCases{conn: told.conn, told: told, wake: func() {}}}
	if _, opened, err := c.OpenConnCase(context.Background(), "91% in use", at); err != nil || !opened {
		t.Fatalf("open: %v %v", opened, err)
	}
	if items := notesOf(t, db, 1, at.Add(time.Minute)); len(items) != 1 {
		t.Fatalf("operator told %+v, want one", items)
	}
}
