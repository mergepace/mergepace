package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// computersAt is a fixed time for the worker computer tests: every call
// gets it (or a time from it), never the real clock.
var computersAt = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

// workerKey saves a working worker key with nonce for the tests.
func workerKey(t *testing.T, db *DB, nonce string, cancelled bool) {
	t.Helper()
	var c any
	if cancelled {
		c = computersAt.Add(-time.Minute)
	}
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, cancelled, kind, role, repos)
		VALUES ($1, '', 'octo', $2, $3, $4, 'worker', 'builder', ARRAY['acme/app'])`, nonce, computersAt.Add(-time.Hour), computersAt.Add(90*24*time.Hour), c); err != nil {
		t.Fatal(err)
	}
}

func leftNames(t *testing.T, db *DB, repo string, now time.Time) string {
	t.Helper()
	got, err := db.ComputersLeft(context.Background(), repo, now)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range got {
		out = append(out, c.KeyID+":"+c.Machine)
	}
	return strings.Join(out, ",")
}

// A computer saved is listed for a day, newest first, once for each key:
// two computers with the same name stay two; a later save wins and an
// earlier one doesn't go back; one whose key waits on any copy, or whose
// key ended, isn't listed; and SaveComputer deletes rows a day old and
// those of ended keys.
func TestWorkerComputersLeft(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, k := range []string{"k1", "k2", "k3", "k4"} {
		workerKey(t, db, k, false)
	}
	workerKey(t, db, "ended", true)
	save := func(c WorkerComputer) {
		t.Helper()
		if err := db.SaveComputer(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	save(WorkerComputer{KeyID: "k1", Repos: []string{"Acme/App"}, Role: "builder", Machine: "build-1", Agent: "codex", Start: "~/.local/bin/mergepace work", At: computersAt.Add(-2 * time.Hour)})
	save(WorkerComputer{KeyID: "k2", Repos: []string{"acme/app", "acme/web"}, Role: "builder", Machine: "build-1", At: computersAt.Add(-time.Hour)})
	save(WorkerComputer{KeyID: "k3", Repos: []string{"acme/app"}, Machine: "old", At: computersAt.Add(-25 * time.Hour)})
	save(WorkerComputer{KeyID: "ended", Repos: []string{"acme/app"}, Machine: "gone", At: computersAt.Add(-time.Hour)})
	save(WorkerComputer{KeyID: "k4", Repos: []string{"acme/app"}, Machine: "waits", At: computersAt.Add(-time.Hour)})
	if _, err := db.pool.Exec(ctx, `INSERT INTO worker_waits (nonce, repo, copy, role, tiers, slots, ready, open, until)
		VALUES ('k4', 'acme/app', 'B', 'builder', '{}', 1, true, true, $1)`, computersAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, want := leftNames(t, db, "ACME/app", computersAt), "k2:build-1,k1:build-1"; got != want {
		t.Fatalf("left = %q, want %q", got, want)
	}
	if got, want := leftNames(t, db, "acme/web", computersAt), "k2:build-1"; got != want {
		t.Fatalf("left in acme/web = %q, want %q", got, want)
	}
	// An older save of k1 (another copy's, late) doesn't move it back; a
	// newer one moves it first.
	save(WorkerComputer{KeyID: "k1", Repos: []string{"acme/app"}, Machine: "was", At: computersAt.Add(-3 * time.Hour)})
	save(WorkerComputer{KeyID: "k1", Repos: []string{"acme/app"}, Machine: "build-1", At: computersAt.Add(-time.Minute)})
	if got, want := leftNames(t, db, "acme/app", computersAt), "k1:build-1,k2:build-1"; got != want {
		t.Fatalf("after saving again: %q, want %q", got, want)
	}
	// A day after k2's last time it isn't listed.
	if got, want := leftNames(t, db, "acme/web", computersAt.Add(23*time.Hour)), ""; got != want {
		t.Fatalf("a day later: %q, want none", got)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_computers WHERE key_id IN ('k3', 'ended')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a day old and ended keys' rows: %d left (%v), want 0", n, err)
	}
	if err := db.SaveComputer(ctx, WorkerComputer{Repos: []string{"acme/app"}, At: computersAt}); err == nil {
		t.Fatal("saved a computer with no key ID")
	}
}

// The computers go with their repository (DropComputers) and follow a
// rename.
func TestWorkerComputersDropAndRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	workerKey(t, db, "k1", false)
	workerKey(t, db, "k2", false)
	if err := db.SaveComputer(ctx, WorkerComputer{KeyID: "k1", Repos: []string{"acme/old", "acme/gone"}, Machine: "a", At: computersAt}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveComputer(ctx, WorkerComputer{KeyID: "k2", Repos: []string{"acme/gone"}, Machine: "b", At: computersAt}); err != nil {
		t.Fatal(err)
	}
	if err := db.DropComputers(ctx, []string{"Acme/Gone"}); err != nil {
		t.Fatal(err)
	}
	if got := leftNames(t, db, "acme/gone", computersAt); got != "" {
		t.Fatalf("a removed repository's computers: %q, want none", got)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('acme/old', '{"repo":"acme/old","label":"app","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '500')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameRepoFrom(ctx, "github.com", "500", "Acme/New", "Acme/Old"); err != nil {
		t.Fatal(err)
	}
	if got, want := leftNames(t, db, "acme/new", computersAt), "k1:a"; got != want {
		t.Fatalf("after the rename: %q, want %q", got, want)
	}
}

// Deleting an organization's data deletes its repositories' computers,
// and keeps another organization's.
func TestOrgDeleteWorkerComputers(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	for _, c := range []WorkerComputer{
		{KeyID: "k1", Repos: []string{"acme/app"}, Machine: "a", At: now},
		{KeyID: "k2", Repos: []string{"zeta/app"}, Machine: "b", At: now},
	} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO worker_computers (key_id, repo, role, machine, agent, start, at)
			VALUES ($1, $2, 'builder', $3, '', '', $4)`, c.KeyID, c.Repos[0], c.Machine, c.At); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "1001", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	if n := countRows(t, db, `SELECT count(*) FROM worker_computers WHERE repo = 'acme/app'`); n != 0 {
		t.Errorf("the organization's computers: %d left, want 0", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM worker_computers WHERE repo = 'zeta/app'`); n != 1 {
		t.Errorf("another organization's computers: %d left, want 1", n)
	}
}

// DeleteOldComputers deletes rows nobody saves again once they are a day
// old, and those whose key ended, and keeps the rest (#1860).
func TestWorkerComputersDeleteOld(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	workerKey(t, db, "k1", false)
	workerKey(t, db, "k2", false)
	workerKey(t, db, "ended", false)
	for _, c := range []WorkerComputer{
		{KeyID: "k1", Repos: []string{"acme/app"}, Machine: "fresh", At: computersAt.Add(-time.Hour)},
		{KeyID: "k2", Repos: []string{"acme/app", "acme/web"}, Machine: "old", At: computersAt.Add(-2 * time.Hour)},
		{KeyID: "ended", Repos: []string{"acme/app"}, Machine: "gone", At: computersAt.Add(-time.Hour)},
	} {
		if err := db.SaveComputer(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE agent_tokens SET cancelled = $1 WHERE nonce = 'ended'`, computersAt.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	// 23 hours on, k2's rows are over a day old; nobody saved again.
	n, err := db.DeleteOldComputers(ctx, computersAt.Add(23*time.Hour))
	if err != nil || n != 3 {
		t.Fatalf("deleted %d (%v), want 3", n, err)
	}
	var left []string
	rows, err := db.pool.Query(ctx, `SELECT key_id || ':' || repo FROM worker_computers ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		left = append(left, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(left, ","); got != "k1:acme/app" {
		t.Fatalf("left = %q, want k1:acme/app", got)
	}
}
