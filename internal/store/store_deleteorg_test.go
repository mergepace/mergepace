package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// Deleting an organization's data: launchers (sealed secrets) go in the
// first batch, keys are cancelled before their rows go, each batch deletes
// at most its limit, settings below the organization and its projects go
// while the organization's own settings stay, another organization (even
// one whose name starts the same) is untouched, and two copies never work
// on the same organization at once.
func TestDeleteOrgBatch(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app", "other/acme"} {
		exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created) VALUES ($1, $2, 'webhook', 'builder', 'https://x.example', '\x01', now())`, "l-"+repo, repo)
		exec(`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires) VALUES ($1, $2, 'octo', now(), now() + interval '1 day')`, "k-"+repo, repo)
		exec(`INSERT INTO repo_settings (repo, settings, host, repo_id, updated_at) VALUES ($1, '{}', 'github.com', $2, now())`, repo, "id-"+repo)
		exec(`INSERT INTO org_repos (repo, org, taken) VALUES ($1, $2, now())`, strings.ToLower(repo), strings.ToLower(strings.Split(repo, "/")[0]))
		for i := range 7 {
			exec(`INSERT INTO events (at, repo, kind) VALUES (now(), $1, $2)`, repo, "e"+strconv.Itoa(i))
		}
		exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('repo', $1, 'x', '1', 1)`, "github.com:id-"+repo)
		exec(`INSERT INTO new_keys (id, token, key_expires, repo, login, user_id, made) VALUES ($1, '\x01', now() + interval '1 hour', $2, 'octo', 1, now())`, "n-"+repo, repo)
	}
	// A repository with only a launcher and repository-level settings: its
	// level key is found only through the launcher, which goes first.
	exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created, host, repo_id) VALUES ('l-solo', 'acme/solo', 'webhook', 'builder', 'https://x.example', '\x01', now(), 'github.com', 'id-solo')`)
	exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('repo', 'github.com:id-solo', 'x', '1', 1)`)
	repoChanges, err := db.SettingsChanges(ctx)
	if err != nil {
		t.Fatal(err)
	}
	levelChanges, err := db.SettingsVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The organization's own level, and one of another organization's
	// whose ID equals a repository's ID: both stay.
	exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('org', 'github.com:7', 'x', '1', 1)`)
	exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('org', 'github.com:id-acme/web', 'x', '1', 1)`)
	exec(`INSERT INTO projects (id, host, owner_id, name) VALUES ('0190b2a0-0000-7000-8000-000000000001', 'github.com', '7', 'P')`)
	exec(`INSERT INTO projects (id, host, owner_id, name) VALUES ('0190b2a0-0000-7000-8000-000000000002', 'github.com', '8', 'P')`)
	// Usage budget buckets: the organization's own (by login and by level
	// key), its project's and a repository's (by name, and by level key
	// whatever its case, #2958) go; another organization's, another
	// project's and another organization's repository's stay.
	for _, b := range [][2]string{
		{"organization", "ACME"}, {"org", "github.com:7"}, {"project", "0190b2a0-0000-7000-8000-000000000001"}, {"repository", "Acme/app"},
		{"repo", "GitHub.com:id-Acme/app"}, {"repo", "github.com:id-solo"},
		{"organization", "zeta"}, {"org", "github.com:8"}, {"project", "0190b2a0-0000-7000-8000-000000000002"}, {"repository", "acme-two/app"},
		{"repo", "github.com:id-acme-two/app"},
	} {
		exec(`INSERT INTO usage_buckets (level_kind, level_key, bucket, reported) VALUES ($1, $2, now(), 1)`, b[0], b[1])
	}

	if _, ok, err := db.DeleteOrgBatch(ctx, now, 5); err != nil || ok {
		t.Fatalf("nothing due: ok %v, err %v", ok, err)
	}
	d, err := db.AskOrgDelete(ctx, OrgDelete{Org: "ACME", Host: "github.com", OwnerID: "7", By: "octo"}, now)
	if err != nil || d.Org != "acme" || d.Reason != OrgDeleteAsked || !d.Due.Equal(now) {
		t.Fatalf("asked: %+v, %v", d, err)
	}

	// Two copies at once: the one that waits for the row's lock gets
	// nothing while the first holds it.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM org_deletes WHERE org = 'acme' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.DeleteOrgBatch(ctx, now, 5); err != nil || ok {
		t.Fatalf("another copy works on it: ok %v, err %v", ok, err)
	}
	_ = tx.Rollback(ctx)

	d, ok, err := db.DeleteOrgBatch(ctx, now, 5)
	if err != nil || !ok || !d.Deleting() {
		t.Fatalf("first batch: %+v, %v, %v", d, ok, err)
	}
	if n := count(`SELECT count(*) FROM launchers WHERE lower(repo) LIKE 'acme/%'`); n != 0 || d.Done != 3 {
		t.Errorf("first batch: %d launchers left, %d done; want 0 and 3", n, d.Done)
	}
	// Sealed secrets go first: the access keys waiting to be shown once
	// right after the launchers, before anything else.
	if d, _, err = db.DeleteOrgBatch(ctx, now, 5); err != nil || d.Done != 5 {
		t.Fatalf("second batch: %+v, %v", d, err)
	}
	if n := count(`SELECT count(*) FROM new_keys WHERE lower(repo) LIKE 'acme/%'`); n != 0 {
		t.Errorf("second batch: %d new keys left, want 0", n)
	}
	// Then the total is counted, one stage per batch, and nothing else
	// goes meanwhile.
	for i := 0; d.Counting; i++ {
		if i > 2*len(orgDeleteStages) {
			t.Fatalf("still counting: %+v", d)
		}
		if d, _, err = db.DeleteOrgBatch(ctx, now, 5); err != nil {
			t.Fatal(err)
		}
		if d.Done != 5 {
			t.Fatalf("deleted while counting: %+v", d)
		}
	}
	if n := count(`SELECT count(*) FROM level_settings WHERE level_kind = 'repo' AND level_key LIKE 'github.com:id-acme%'`); n != 2 {
		t.Errorf("counted: %d repository levels left, want 2 (nothing but secrets yet)", n)
	}
	// 3 launchers, 2 new keys, 2 keys, 2 repo settings, 1 project, 3 repo
	// levels, 6 usage buckets, 14 events, 2 places.
	if d.Total != 35 {
		t.Errorf("total = %d, want 35", d.Total)
	}
	// A launcher saved after its stage passed goes in the last pass.
	late := false
	for range 200 {
		d, _, err = db.DeleteOrgBatch(ctx, now, 5)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
		if !late && count(`SELECT count(*) FROM org_deletes WHERE stage > 10 AND NOT last_pass`) == 1 {
			exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created) VALUES ('l-late', 'acme/late', 'webhook', 'builder', 'https://x.example', '\x01', now())`)
			late = true
		}
		if d.Done > d.Total {
			t.Fatalf("done %d of %d", d.Done, d.Total)
		}
	}
	if d.Finished.IsZero() || d.Done != 36 || !late {
		t.Fatalf("not finished: %+v (late launcher saved: %v)", d, late)
	}
	// Every server copy reads settings again.
	if n, err := db.SettingsChanges(ctx); err != nil || n <= repoChanges {
		t.Errorf("repository settings changes = %d, was %d (%v): copies keep the deleted settings", n, repoChanges, err)
	}
	if n, err := db.SettingsVersion(ctx); err != nil || n <= levelChanges {
		t.Errorf("settings version = %d, was %d (%v): copies keep the deleted settings", n, levelChanges, err)
	}
	if _, ok, _ := db.DeleteOrgBatch(ctx, now, 5); ok {
		t.Error("a finished deletion was taken again")
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM launchers`:                                             2,
		`SELECT count(*) FROM agent_tokens`:                                          2,
		`SELECT count(*) FROM agent_tokens WHERE cancelled IS NOT NULL`:              0,
		`SELECT count(*) FROM repo_settings`:                                         2,
		`SELECT count(*) FROM org_repos`:                                             2,
		`SELECT count(*) FROM events`:                                                14,
		`SELECT count(*) FROM events WHERE lower(repo) LIKE 'acme/%'`:                0,
		`SELECT count(*) FROM level_settings WHERE level_kind = 'org'`:               2,
		`SELECT count(*) FROM level_settings WHERE level_kind = 'repo'`:              2,
		`SELECT count(*) FROM level_settings WHERE level_key = 'github.com:id-solo'`: 0,
		`SELECT count(*) FROM new_keys`:                                              2,
		`SELECT count(*) FROM projects WHERE owner_id = '8'`:                         1,
		`SELECT count(*) FROM projects WHERE owner_id = '7'`:                         0,
		`SELECT count(*) FROM launchers WHERE repo = 'acme-two/app'`:                 1,
		`SELECT count(*) FROM repo_settings WHERE repo = 'other/acme'`:               1,
		`SELECT count(*) FROM usage_buckets`:                                         5,
		`SELECT count(*) FROM usage_buckets WHERE level_key IN ('zeta', 'github.com:8', '0190b2a0-0000-7000-8000-000000000002', 'acme-two/app', 'github.com:id-acme-two/app')`: 5,
	} {
		if n := count(q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
	// Asking again starts again, for what was saved since.
	exec(`INSERT INTO events (at, repo, kind) VALUES (now(), 'acme/app', 'late')`)
	if d, err = db.AskOrgDelete(ctx, OrgDelete{Org: "acme", By: "octo"}, now); err != nil || !d.Started.IsZero() {
		t.Fatalf("asked again: %+v, %v", d, err)
	}
	for range 200 {
		if d, ok, err = db.DeleteOrgBatch(ctx, now, 5); err != nil || !ok {
			t.Fatalf("again: %+v, %v, %v", d, ok, err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	if d.Finished.IsZero() || d.Done != 1 || d.Total != 1 {
		t.Fatalf("again: %+v", d)
	}
}

// Deleting an organization's data deletes its repositories' usage buckets
// kept under their level key (#2958), but not those of a repository that
// moved out of the organization during the deletion: the move finds them.
func TestDeleteOrgBatchRepoBucketsByKey(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, r := range [][2]string{{"acme/app", "77"}, {"acme/web", "78"}, {"other/app", "90"}} {
		exec(`INSERT INTO repo_settings (repo, settings, host, repo_id, updated_at) VALUES ($1, '{}', 'github.com', $2, now())`, r[0], r[1])
		exec(`INSERT INTO usage_buckets (level_kind, level_key, bucket, reported) VALUES ('repo', $1, now(), 1)`, RepoKey("github.com", r[1]))
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	// acme/app (77) moved out while the deletion runs.
	exec(`INSERT INTO org_delete_moves (org, host, repo_id) VALUES ('acme', 'github.com', '77')`)
	finishOrgDelete(t, db, now)
	for key, want := range map[string]int{"github.com:77": 1, "github.com:78": 0, "github.com:90": 1} {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM usage_buckets WHERE level_kind = 'repo' AND level_key = $1`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("buckets under %s: %d, want %d", key, n, want)
		}
	}
}

// A repository that moved out during the deletion keeps its buckets
// under its key whatever their kind (repository or repo) and the key's
// case, as the stage that deletes them matches both (#3011).
func TestDeleteOrgBatchMovedBucketsAnyKindOrCase(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO repo_settings (repo, settings, host, repo_id, updated_at) VALUES ('acme/app', '{}', 'github.com', '77', now()), ('acme/web', '{}', 'github.com', '78', now())`)
	exec(`INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES
		('repository', 'github.com:77', 'a', now(), 1), ('repo', 'GitHub.com:77', 'b', now(), 1), ('repo', 'github.com:77', 'c', now(), 1),
		('repository', 'github.com:78', 'a', now(), 1), ('repo', 'GitHub.com:78', 'b', now(), 1)`)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	// acme/app (77) moved out while the deletion runs.
	exec(`INSERT INTO org_delete_moves (org, host, repo_id) VALUES ('acme', 'github.com', '77')`)
	finishOrgDelete(t, db, now)
	for key, want := range map[string]int{"github.com:77": 3, "github.com:78": 0} {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM usage_buckets WHERE lower(level_key) = $1`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("buckets under %s: %d, want %d", key, n, want)
		}
	}
}

// Deleting an organization's data also deletes the buckets of a
// repository known only by its reservations' key (no settings, launcher
// or project row), rather than leaving them for the prune (#3011). A key
// that anything places outside the organization now (a reservation under
// another owner's name, or settings there: a repository that moved out
// before the deletion), or with settings at its level the deletion keeps,
// keeps its buckets, so its budget doesn't count less.
func TestDeleteOrgBatchBucketsByReservationKey(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO repo_settings (repo, settings, host, repo_id, updated_at) VALUES ('other/x', '{}', 'github.com', '57', now())`)
	// 59's settings at its level are no row the deletion finds as acme's,
	// so they stay, and its buckets with them.
	exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('repo', 'github.com:59', 'label', '"x"', 1)`)
	exec(`INSERT INTO usage_reservations (repo, start_id, kind, high_end, created, released_at, repo_key) VALUES
		('Acme/Lone', 's-1', 'task', 1, $1, $1, 'github.com:55'),
		('acme/moved', 's-2', 'task', 1, $1, $1, 'github.com:56'), ('other/moved', 's-3', 'task', 1, $1, $1, 'github.com:56'),
		('acme/x', 's-4', 'task', 1, $1, $1, 'github.com:57'),
		('acme/elsewhere', 's-5', 'task', 1, $1, $1, 'gitlab.com:58'), ('acme/set', 's-6', 'task', 1, $1, $1, 'github.com:59')`, now)
	for _, k := range []string{"github.com:55", "github.com:56", "github.com:57", "gitlab.com:58", "github.com:59"} {
		exec(`INSERT INTO usage_buckets (level_kind, level_key, bucket, reported) VALUES ('repo', $1, now(), 1)`, k)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	for key, want := range map[string]int{"github.com:55": 0, "github.com:56": 1, "github.com:57": 1, "gitlab.com:58": 1, "github.com:59": 1} {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM usage_buckets WHERE level_key = $1`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("buckets under %s: %d, want %d", key, n, want)
		}
	}
}

// A repository that moved out of the organization before the deletion
// keeps its buckets even with nothing of it saved since but its old
// reservations: RenameRepo saved where it went (#3082). One renamed
// within the organization, or moved out and back, is still the
// organization's. A reservation under another owner's name places a key
// outside whatever the case of either key, and a launcher or connection
// under another owner's name does too, matched by code host and ID.
func TestDeleteOrgBatchKeepsMovedOutRepoBuckets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO usage_reservations (repo, start_id, kind, high_end, created, released_at, repo_key) VALUES
		('acme/moving', 's-1', 'task', 1, $1, $1, 'github.com:60'),
		('acme/m', 's-2', 'task', 1, $1, $1, 'GitHub.com:61'), ('other/m', 's-3', 'task', 1, $1, $1, 'GITHUB.com:61'),
		('acme/old', 's-4', 'task', 1, $1, $1, 'github.com:62'),
		('acme/back', 's-5', 'task', 1, $1, $1, 'github.com:63'),
		('acme/l', 's-6', 'task', 1, $1, $1, 'github.com:64'),
		('acme/c', 's-7', 'task', 1, $1, $1, 'github.com:65')`, now)
	for _, k := range []string{"github.com:60", "github.com:61", "github.com:62", "github.com:63", "github.com:64", "github.com:65"} {
		exec(`INSERT INTO usage_buckets (level_kind, level_key, bucket, reported) VALUES ('repo', $1, now(), 1)`, k)
	}
	exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created, host, repo_id) VALUES ('l-64', 'other/l', 'webhook', 'builder', 'https://x.example', '\x01', now(), 'github.com', '64')`)
	exec(`INSERT INTO connections (id, level, level_id, integration, repo, added_by, at, changed) VALUES ('c-65', 'repo', 'github.com:65', 'webhook', 'other/c', 'octo', now(), now())`)
	for _, mv := range []struct{ id, to string }{{"60", "Other/Moving"}, {"62", "acme/renamed"}, {"63", "other/back"}, {"63", "Acme/back"}} {
		if _, err := db.RenameRepo(ctx, "github.com", mv.id, mv.to); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	for key, want := range map[string]int{"github.com:60": 1, "github.com:61": 1, "github.com:62": 0, "github.com:63": 0, "github.com:64": 1, "github.com:65": 1} {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM usage_buckets WHERE level_key = $1`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("buckets under %s: %d, want %d", key, n, want)
		}
	}
	// Where acme's repositories are goes with its data; where the one
	// that moved out is stays.
	rows, err := db.pool.Query(ctx, `SELECT repo_id || ' ' || owner FROM moved_repos ORDER BY repo_id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"60 other"}) {
		t.Errorf("moved_repos after the deletion: %v, want [60 other]", got)
	}
}

// A project deleted within the last 30 days keeps its settings history
// under its ID until its deleted_projects row is purged; deleting the
// organization's data takes that history and its audit rows too, rather
// than dropping the row that would have found them.
func TestDeleteOrgDeletedProjectHistory(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	p, err := db.MakeProject(ctx, "github.com", "7", "acme", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, p.Ref(), alice, levels.Label, "mobile", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	const history = `SELECT count(*) FROM level_settings_history WHERE level_key = $1`
	const audit = `SELECT count(*) FROM audit WHERE level_key = $1`
	if count(history, p.ID) == 0 || count(audit, p.ID) == 0 {
		t.Fatalf("no history (%d) or audit (%d) rows to delete", count(history, p.ID), count(audit, p.ID))
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	if n := count(`SELECT count(*) FROM deleted_projects WHERE id = $1`, p.ID); n != 0 {
		t.Errorf("%d deleted_projects rows left", n)
	}
	if n := count(history, p.ID); n != 0 {
		t.Errorf("%d settings history rows of the deleted project left", n)
	}
	if n := count(audit, p.ID); n != 0 {
		t.Errorf("%d audit rows of the deleted project left", n)
	}
}

// "Delete this organization's data" takes its follow-ups and their dropped
// counts too (#2403), and leaves other organizations' alone.
func TestDeleteOrgFollowUps(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if _, err := db.AddFollowUps(ctx, repo, 3, []FollowUp{{Text: "a.go:1 one", Path: "a.go", Line: 1}, {Text: "two"}}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO follow_up_drops (repo, dropped) VALUES ($1, 4)`, strings.ToLower(repo)); err != nil {
			t.Fatal(err)
		}
	}
	// A handled one goes too.
	open, err := db.OpenFollowUps(ctx, "acme/app", 10)
	if err != nil || len(open) == 0 {
		t.Fatalf("open: %v, %v", open, err)
	}
	if ok, err := db.HandleFollowUp(ctx, "acme/app", open[0].ID, FollowUpFiled, now); err != nil || !ok {
		t.Fatalf("handle: %v, %v", ok, err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM follow_ups WHERE repo LIKE 'acme/%'`:         0,
		`SELECT count(*) FROM follow_up_drops WHERE repo LIKE 'acme/%'`:    0,
		`SELECT count(*) FROM follow_ups WHERE repo = 'acme-two/app'`:      2,
		`SELECT count(*) FROM follow_up_drops WHERE repo = 'acme-two/app'`: 1,
	} {
		if n := count(q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// "Delete this organization's data" takes every stats table's rows, the
// code host reviews' accounts included (#2581), and leaves other
// organizations' alone. A stats table missing from orgDeleteStages fails
// here, so the next one isn't left behind.
func TestDeleteOrgStatsTables(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	listed := map[string]bool{}
	for _, st := range orgDeleteStages {
		listed[st.table] = true
	}
	rows, err := db.pool.Query(ctx, `SELECT table_name::text FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name LIKE 'stats\_%'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tables, "stats_host_reviews") {
		t.Fatalf("stats tables %v: stats_host_reviews missing", tables)
	}
	for _, table := range tables {
		if !listed[table] {
			t.Errorf("%s isn't in orgDeleteStages: deleting an organization would leave its rows", table)
		}
	}

	day := now.Truncate(24 * time.Hour)
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO stats_host_reviews (repo, day, account, approved, changes_asked, computed_at)
			VALUES ($1, $2, 'octo', 1, 2, $3)`, repo, day, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	var left []string
	rows, err = db.pool.Query(ctx, `SELECT repo FROM stats_host_reviews ORDER BY repo`)
	if err != nil {
		t.Fatal(err)
	}
	if left, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []string{"acme-two/app"}) {
		t.Errorf("stats_host_reviews left %v, want only acme-two/app's", left)
	}
}

// Every orgDeleteStage keyed by repository has an index that starts with
// its key: the repositories are read from that index a few probes per
// repository on the server, so without one each probe scans the whole
// table (#3509's review: commit_facts).
func TestDeleteOrgStageKeysHaveIndex(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, st := range orgDeleteStages {
		if st.key != "repo" && st.key != "lower(repo)" {
			continue
		}
		rows, err := db.pool.Query(ctx, `SELECT pg_get_indexdef(indexrelid, 1, true) FROM pg_index
			WHERE indrelid = $1::regclass`, st.table)
		if err != nil {
			t.Fatalf("%s: %v", st.table, err)
		}
		firsts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", st.table, err)
		}
		if !slices.Contains(firsts, st.key) {
			t.Errorf("%s: no index starts with %s (indexes start with %v)", st.table, st.key, firsts)
		}
	}
}

// "Delete this organization's data" takes its repositories' task allows
// (and the logins in them), and leaves other organizations' alone (#2669).
func TestDeleteOrgTaskAllows(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"acme/app", "acme/web", "acme-two/app"} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO task_allows (repo, task, paths_key, allowed_by, allowed_at) VALUES ($1, '#1', 'k', 'octo', $2)`, repo, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT repo FROM task_allows ORDER BY repo`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"acme-two/app"}) {
		t.Errorf("task_allows left = %v, %v; want only acme-two/app's", left, err)
	}
}

// "Delete this organization's data" takes the answers saved about its
// repositories' commits (accounts and changed files, #3509), however the
// repository was written, and leaves other organizations' alone.
func TestDeleteOrgCommitFacts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if err := db.SaveCommitFact(ctx, CommitFact{API: "https://api.github.com", Repo: repo, Kind: "accounts", Key: "abc", Body: []byte(`{}`), Saved: now}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT repo FROM commit_facts ORDER BY repo`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"acme-two/app"}) {
		t.Errorf("commit_facts left = %v, %v; want only acme-two/app's", left, err)
	}
}

// "Delete this organization's data" takes its repositories' saved merges
// and their changed files (#6195), however the repository was written, and
// leaves other organizations' alone.
func TestDeleteOrgMergedFiles(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if err := db.SaveMergedFiles(ctx, repo, 1, now, []string{"a.go"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT repo_key FROM merged_pull_files ORDER BY repo_key`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"acme-two/app"}) {
		t.Errorf("merged_pull_files left = %v, %v; want only acme-two/app's", left, err)
	}
}

// "Delete this organization's data" takes its repositories' connections
// and their sealed secrets (#346): found by the repository's level key
// (renamed since) or its name, and leaves other organizations' alone.
func TestDeleteOrgConnections(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	st := repoSettings("acme/app", 4, now)
	st.Host, st.RepoID = "github.com", "41"
	if err := db.SaveSettings(ctx, []settings.Settings{st}); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct{ levelID, repo string }{
		{"github.com:41", "old-name/app"}, // renamed: found by its key
		{"github.com:42", "Acme/web"},     // no settings: found by name
		{"github.com:43", "acme-two/app"},
	} {
		if err := db.AddConnection(ctx, Connection{ID: fmt.Sprintf("c-%d", i), Level: "repo", LevelID: c.levelID, Integration: "fake",
			Repo: c.repo, Audience: ConnectionAudienceAdmins, AddedBy: "octo", At: now, Changed: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT level_id FROM connections ORDER BY level_id`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(left) != 1 || left[0] != "github.com:43" {
		t.Errorf("connections left = %v, %v; want only acme-two's", left, err)
	}
}

// Keys are cancelled in the batch after launchers, before any row of
// theirs goes, so every server copy refuses them at its next check.
func TestDeleteOrgCancelsKeysFirst(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires) VALUES ('k1', 'acme/app', 'octo', now(), now() + interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	// Worker keys keep their repositories in repos (repo is ''): one of
	// acme's only, one shared with zeta, one of zeta's only.
	for _, k := range []struct {
		nonce string
		repos []string
		ids   []string
	}{
		{"w-acme", []string{"Acme/app", "acme/web"}, []string{"1", "2"}},
		{"w-mixed", []string{"zeta/app", "ACME/app", "zeta/web"}, []string{"9", "1", "8"}},
		{"w-zeta", []string{"zeta/app"}, []string{"9"}},
	} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, kind, role, repos, repo_ids, host)
			VALUES ($1, '', 'octo', now(), now() + interval '1 day', 'worker', 'builder', $2, $3, 'github.com')`, k.nonce, k.repos, k.ids); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind) VALUES (now(), 'acme/app', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com"}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	cancelled := func(nonce string) bool {
		t.Helper()
		var by *string
		if err := db.pool.QueryRow(ctx, `SELECT cancelled_by FROM agent_tokens WHERE nonce = $1 AND cancelled IS NOT NULL`, nonce).Scan(&by); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			t.Fatal(err)
		}
		if by == nil || *by != OrgDeleteBy {
			t.Errorf("%s cancelled by %v", nonce, by)
		}
		return true
	}
	for _, n := range []string{"k1", "w-acme", "w-mixed"} {
		if !cancelled(n) {
			t.Errorf("key %s not cancelled before its row goes", n)
		}
	}
	if cancelled("w-zeta") {
		t.Error("zeta's worker key was cancelled")
	}
	for {
		_, ok, err := db.DeleteOrgBatch(ctx, now, 100)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
	}
	var left []string
	rows, err := db.pool.Query(ctx, `SELECT nonce FROM agent_tokens ORDER BY nonce`)
	if err != nil {
		t.Fatal(err)
	}
	if left, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(left) != "[w-mixed w-zeta]" {
		t.Errorf("keys left: %v, want the shared and zeta's worker keys", left)
	}
	var repos, ids []string
	if err := db.pool.QueryRow(ctx, `SELECT repos, repo_ids FROM agent_tokens WHERE nonce = 'w-mixed'`).Scan(&repos, &ids); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(repos, ids) != "[zeta/app zeta/web] [9 8]" {
		t.Errorf("shared worker key still names acme's: %v %v", repos, ids)
	}
	if err := db.pool.QueryRow(ctx, `SELECT repos FROM agent_tokens WHERE nonce = 'w-zeta' AND cancelled IS NULL`).Scan(&repos); err != nil || fmt.Sprint(repos) != "[zeta/app]" {
		t.Errorf("zeta's worker key changed: %v, %v", repos, err)
	}
}

// Uninstalling everywhere waits 30 days; installing again before then
// calls it off; an uninstall again never puts off one already waiting;
// and once due it runs like one asked for.
func TestOrgUninstalled(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Second)
	if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind) VALUES (now(), 'acme/app', 'x'), (now(), 'zeta/app', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := db.OrgUninstalled(ctx, "Acme", "github.com", "7", []string{"Acme/app"}, at); err != nil {
		t.Fatal(err)
	}
	d, found, err := db.OrgDeleteOf(ctx, "acme")
	if err != nil || !found || d.Reason != OrgDeleteUninstalled || !d.Due.Equal(at.Add(OrgDeleteWait)) {
		t.Fatalf("after uninstall: %+v, %v, %v", d, found, err)
	}
	// The admin page reads several in one go (#2132): those with none are
	// left out.
	if ds, err := db.OrgDeletesOf(ctx, []string{"ACME", "zeta", "a/b"}); err != nil || len(ds) != 1 || ds["acme"].Reason != OrgDeleteUninstalled {
		t.Errorf("OrgDeletesOf: %+v, %v", ds, err)
	}
	if _, err := db.OrgDeletesOf(ctx, make([]string, MaxOrgsPage+1)); err == nil {
		t.Error("OrgDeletesOf took more than a page")
	}
	if err := db.OrgUninstalled(ctx, "acme", "github.com", "7", []string{"acme/app"}, at.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := db.OrgDeleteOf(ctx, "acme"); !d.Due.Equal(at.Add(OrgDeleteWait)) {
		t.Errorf("a second uninstall moved the day: %v", d.Due)
	}
	if _, ok, _ := db.DeleteOrgBatch(ctx, at.Add(OrgDeleteWait-time.Minute), 10); ok {
		t.Error("deleting started before the 30 days")
	}
	// Installed again within the 30 days: everything stays.
	if gone, err := db.OrgInstalled(ctx, "ACME"); err != nil || !gone {
		t.Fatalf("installed again: %v, %v", gone, err)
	}
	if _, found, _ := db.OrgDeleteOf(ctx, "acme"); found {
		t.Error("the deletion is still waiting after installing again")
	}
	if _, ok, _ := db.DeleteOrgBatch(ctx, at.Add(OrgDeleteWait+time.Hour), 10); ok {
		t.Error("deleted after installing again")
	}
	if err := db.OrgUninstalled(ctx, "acme", "github.com", "7", nil, at); err == nil {
		t.Error("an uninstall naming no repository was scheduled")
	}
	// Uninstalled again, and 30 days pass: it waits for the code host to
	// confirm again that the App reaches none of its repositories.
	if err := db.OrgUninstalled(ctx, "acme", "github.com", "7", []string{"acme/app"}, at); err != nil {
		t.Fatal(err)
	}
	due := at.Add(OrgDeleteWait)
	if _, ok, _ := db.DeleteOrgBatch(ctx, due, 10); ok {
		t.Error("deleting started without checking with the code host")
	}
	check, err := db.OrgUninstallsToCheck(ctx, due, 10)
	if err != nil || len(check) != 1 || check[0].Org != "acme" || !slices.Equal(check[0].Repos, []string{"acme/app"}) {
		t.Fatalf("to check: %+v, %v", check, err)
	}
	if early, _ := db.OrgUninstallsToCheck(ctx, due.Add(-time.Minute), 10); len(early) != 0 {
		t.Errorf("checked before it is due: %+v", early)
	}
	if err := db.OrgUninstallChecked(ctx, "acme", due); err != nil {
		t.Fatal(err)
	}
	if again, _ := db.OrgUninstallsToCheck(ctx, due, 10); len(again) != 0 {
		t.Errorf("checked again right away: %+v", again)
	}
	// #2247: the check is read with the deletion, so every server copy's
	// page says the same as DeleteOrgBatch picks: confirmed within the
	// hour, not after it.
	if d, _, err := db.OrgDeleteOf(ctx, "acme"); err != nil || !d.Checked.Equal(due) || !d.UninstallConfirmed(due.Add(time.Minute)) || d.UninstallConfirmed(due.Add(2*time.Hour)) {
		t.Errorf("checked %v, confirmed %v then %v; want %v, true then false (%v)", d.Checked, d.UninstallConfirmed(due.Add(time.Minute)), d.UninstallConfirmed(due.Add(2*time.Hour)), due, err)
	}
	// A check older than an hour doesn't let it start.
	if _, ok, _ := db.DeleteOrgBatch(ctx, due.Add(2*time.Hour), 10); ok {
		t.Error("deleting started on a check over an hour old")
	}
	if again, _ := db.OrgUninstallsToCheck(ctx, due.Add(2*time.Hour), 10); len(again) != 1 {
		t.Errorf("an old check isn't asked again: %+v", again)
	}
	var d2 OrgDelete
	for range 200 {
		var ok bool
		d2, ok, err = db.DeleteOrgBatch(ctx, due.Add(time.Minute), 10)
		if err != nil || !ok {
			t.Fatalf("due: %v, %v", ok, err)
		}
		if !d2.Finished.IsZero() {
			break
		}
	}
	if d2.Done != 1 {
		t.Errorf("done = %d, want 1", d2.Done)
	}
	// Installing again once it started doesn't bring anything back, nor
	// call it off.
	if gone, _ := db.OrgInstalled(ctx, "acme"); gone {
		t.Error("a started deletion was called off")
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE repo = 'zeta/app'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("another organization's events: %d, %v", n, err)
	}
}

// "Delete this organization's data" removes the roles given at the
// organization and at its projects, a deleted one waiting for its 30 days
// included, and leaves another organization's alone (#4372).
func TestDeleteOrgGrants(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	live, err := db.MakeProject(ctx, "github.com", "7", "acme", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := db.MakeProject(ctx, "github.com", "7", "acme", "Old", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, gone.ID, bob); err != nil {
		t.Fatal(err)
	}
	others, err := db.MakeProject(ctx, "github.com", "8", "other", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	acme, other := OrgKey("github.com", "7"), OrgKey("github.com", "8")
	at := func(level levels.Kind, id string) Grant {
		g := testGrant(id, 501, "1", GrantMember, now)
		g.Level = level
		return g
	}
	for _, g := range []Grant{at(levels.Org, acme), at(levels.Project, live.ID), at(levels.Project, gone.ID),
		at(levels.Org, other), at(levels.Project, others.ID)} {
		if _, err := db.AddGrant(ctx, g, GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finished := false
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if finished = !d.Finished.IsZero(); finished {
			break
		}
	}
	if !finished {
		t.Fatal("the deletion didn't finish")
	}
	rows, err := db.pool.Query(ctx, `SELECT level || ' ' || level_id FROM grants ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"org " + other, "project " + others.ID}; !slices.Equal(left, want) {
		t.Errorf("grants left: %v, want %v", left, want)
	}
}
