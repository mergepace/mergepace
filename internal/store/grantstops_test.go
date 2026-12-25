package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// testStop is account's stop at the organization org, at at.
func testStop(org string, account int64, at time.Time) GrantStop {
	return GrantStop{Level: levels.Org, LevelID: org, Account: account, By: Who{ID: "1", Login: "owner"}, At: at}
}

// A stop is saved and read for its person, under the level asked; the
// latest wins, and an older one never moves it back; each stop that
// changes something adds its audit entry (#1017).
func TestGrantStopsSaveLatestWins(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	org, other := OrgKey("github.com", "100"), OrgKey("github.com", "200")
	ref := levels.Ref{Kind: levels.Org, ID: org}

	read := func(account int64, refs ...levels.Ref) []GrantStop {
		t.Helper()
		got, err := db.AccountGrantStops(ctx, account, refs)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(7, ref); len(got) != 0 {
		t.Fatalf("before any stop: %+v", got)
	}
	if err := db.StopGrants(ctx, testStop(org, 7, t0)); err != nil {
		t.Fatal(err)
	}
	if err := db.StopGrants(ctx, testStop(org, 7, t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	// An older stop changes nothing.
	if err := db.StopGrants(ctx, testStop(org, 7, t0.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	got := read(7, ref, levels.Ref{Kind: levels.Org, ID: other})
	if len(got) != 1 || got[0].LevelID != org || got[0].Level != levels.Org || got[0].Account != 7 ||
		!got[0].At.Equal(t0.Add(time.Hour)) || got[0].By != (Who{ID: "1", Login: "owner"}) {
		t.Fatalf("stops: %+v, want one at %v", got, t0.Add(time.Hour))
	}
	// Someone else isn't stopped, nor is the person at another level.
	if got := read(8, ref); len(got) != 0 {
		t.Errorf("another person's stops: %+v", got)
	}
	var audits int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM audit WHERE what = 'grants stopped'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Errorf("audit entries: %d, want 2 (the older stop changed nothing)", audits)
	}
}

// A stop kept under a code account's key is found when its workspace is
// asked by its ID, and the other way round, so no stop is missed for
// being kept under another of a workspace's keys.
func TestGrantStopsFoundUnderEveryKey(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	w, err := db.MakeWorkspace(ctx, "acme", "acme", workspaces.Person{ID: "1", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	ws := w.ID
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', '100', $1)`, ws); err != nil {
		t.Fatal(err)
	}
	key := OrgKey("github.com", "100")
	if err := db.StopGrants(ctx, testStop(key, 7, t0)); err != nil {
		t.Fatal(err)
	}
	got, err := db.AccountGrantStops(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: ws}})
	if err != nil || len(got) != 1 || got[0].LevelID != ws || !got[0].At.Equal(t0) {
		t.Fatalf("asked by the workspace's ID: %+v %v", got, err)
	}
	if err := db.StopGrants(ctx, testStop(ws, 7, t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	got, err = db.AccountGrantStops(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: key}})
	if err != nil || len(got) != 1 || got[0].LevelID != key || !got[0].At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("asked by the code account's key: %+v %v, want the newest", got, err)
	}
}

// A stop that isn't one is never saved, and a read of levels stops
// can't be at is refused rather than answered with none.
func TestGrantStopsRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	for name, s := range map[string]GrantStop{
		"no account":  testStop(org, 0, t0),
		"no level":    testStop("", 7, t0),
		"a project":   {Level: levels.Group, LevelID: "p", Account: 7, By: Who{ID: "1"}, At: t0},
		"no time":     testStop(org, 7, time.Time{}),
		"nobody made": {Level: levels.Org, LevelID: org, Account: 7, At: t0},
	} {
		if err := db.StopGrants(ctx, s); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	if _, err := db.AccountGrantStops(ctx, 7, []levels.Ref{{Kind: levels.Repo, ID: "acme/app"}}); err == nil {
		t.Error("a repository's stops were read")
	}
	if _, err := db.AccountGrantStops(ctx, 0, []levels.Ref{{Kind: levels.Org, ID: org}}); err == nil {
		t.Error("stops were read for no account")
	}
}

// A level keeps at most MaxLevelStops: a new stop forgets the oldest
// only once it is older than every live session, and with none of those
// it is refused and nothing changes.
func TestGrantStopsAtMost(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	// MaxLevelStops stops, one a minute, from t0.
	if _, err := db.pool.Exec(ctx, `INSERT INTO grant_stops (level, level_id, account_id, by, at)
		SELECT 'org', $1, n, '1', $2::timestamptz + n * interval '1 minute' FROM generate_series(1, $3) AS n`,
		org, t0, MaxLevelStops); err != nil {
		t.Fatal(err)
	}
	// A live session made before every stop: none may go.
	if _, err := db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires)
		VALUES ('s1', 1, 'octo', '\x00', $1, $2)`, t0.Add(-time.Hour), t0.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	newer := t0.Add(24 * time.Hour)
	if err := db.StopGrants(ctx, testStop(org, MaxLevelStops+1, newer)); !errors.Is(err, ErrStopsFull) {
		t.Fatalf("full with a live session older than every stop: %v, want ErrStopsFull", err)
	}
	// Someone already stopped is stopped again in place.
	if err := db.StopGrants(ctx, testStop(org, 5, newer)); err != nil {
		t.Fatalf("stopping someone already stopped: %v", err)
	}
	// The session now made after the oldest stops: the oldest goes.
	if _, err := db.pool.Exec(ctx, `UPDATE sign_in_sessions SET created = $1`, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := db.StopGrants(ctx, testStop(org, MaxLevelStops+1, newer)); err != nil {
		t.Fatal(err)
	}
	var n int
	var first int64
	if err := db.pool.QueryRow(ctx, `SELECT count(*), min(account_id) FROM grant_stops WHERE level_id = $1`, org).Scan(&n, &first); err != nil {
		t.Fatal(err)
	}
	if n != MaxLevelStops || first != 2 {
		t.Errorf("after one more: %d stops, the first person's %d; want %d and 2 (account 1's, the oldest, gone)", n, first, MaxLevelStops)
	}
}
