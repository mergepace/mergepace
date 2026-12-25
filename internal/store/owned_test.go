package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// OwnedBy lists only what the person made: launchers at a repository,
// shared by repositories (a project's before #327) and at an organization, keys and repository-owned keys, and
// connections; not cancelled or expired keys, removed launchers, a
// launcher's own secret, or anyone else's.
func TestOwnedBy(t *testing.T) {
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
	// octo is 1, hubot 2. Launchers at three levels, an old one by login
	// only, one removed.
	launchers := []struct {
		id, repo, level, key, by string
		byID                     int64
	}{
		{"l-repo", "acme/app", "repo", "", "octo", 1},
		{"l-shared", "acme", "shared", "github.com:9", "octo", 1},
		{"l-org", "acme", "org", "github.com:9", "octo", 1},
		{"l-old", "acme/app", "repo", "", "octo", 0},
		{"l-other", "acme/app", "repo", "", "hubot", 2},
		{"l-gone", "acme/app", "repo", "", "octo", 1},
	}
	for _, l := range launchers {
		exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, created_by_id, level_kind, level_key)
			VALUES ($1, $2, 'webhook', 'builder', 'https://x.example', '\x01', $3, $4, $5, $6, $7)`, l.id, l.repo, now, l.by, l.byID, l.level, l.key)
	}
	exec(`DELETE FROM launchers WHERE id = 'l-gone'`)
	exec(`INSERT INTO connections (id, level, level_id, integration, added_by, added_by_id, at, changed)
		VALUES ('c-mine', 'repo', 'k', 'linear', 'octo', 1, $1, $1), ('c-theirs', 'repo', 'k', 'jira', 'hubot', 2, $1, $1)`, now)
	exec(`INSERT INTO connections (id, level, level_id, integration, added_by, added_by_id, at, changed, launcher_id)
		VALUES ('l-repo', 'launcher', 'l-repo', 'launcher', 'octo', 1, $1, $1, 'l-repo')`, now)
	exec(`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id, owned) VALUES
		('n-key', 'acme/app', 'octo', $1, now() + interval '1 day', 1, false),
		('n-owned', 'acme/app', 'octo', $1, now() + interval '1 day', 1, true),
		('n-expired', 'acme/app', 'octo', $1, now() - interval '1 day', 1, false),
		('n-theirs', 'acme/app', 'hubot', $1, now() + interval '1 day', 2, false)`, now)
	exec(`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id, cancelled) VALUES
		('n-cancelled', 'acme/app', 'octo', $1, now() + interval '1 day', 1, now())`, now)

	octo := Account{ID: 1, Login: "octo"}
	got, err := db.OwnedBy(ctx, octo, false)
	if err != nil {
		t.Fatal(err)
	}
	if ids := launcherIDs(got.Launchers); ids != "l-org,l-repo,l-shared" || got.LaunchersTotal != 3 {
		t.Errorf("launchers without login: %s (%d), want l-org,l-repo,l-shared", ids, got.LaunchersTotal)
	}
	for _, l := range got.Launchers {
		if l.Sealed != nil || l.Secret != "" {
			t.Errorf("launcher %s kept a secret", l.ID)
		}
	}
	var org launcher.Launcher
	for _, l := range got.Launchers {
		if l.ID == "l-org" {
			org = l
		}
	}
	if org.Level != launcher.LevelOrg || org.LevelKey != "github.com:9" || org.Kind != "webhook" || org.Role != launcher.RoleBuilder {
		t.Errorf("org launcher = %+v", org)
	}
	if len(got.Keys) != 2 || got.KeysTotal != 2 || got.Keys[0].ID != "n-key" || got.Keys[0].RepoOwned || got.Keys[1].ID != "n-owned" || !got.Keys[1].RepoOwned {
		t.Errorf("keys = %+v", got.Keys)
	}
	if len(got.Connections) != 1 || got.ConnectionsTotal != 1 || got.Connections[0].ID != "c-mine" || got.Connections[0].Integration != "linear" {
		t.Errorf("connections = %+v", got.Connections)
	}

	// The old launcher counts by login only when the login is theirs.
	got, err = db.OwnedBy(ctx, octo, true)
	if err != nil {
		t.Fatal(err)
	}
	if ids := launcherIDs(got.Launchers); ids != "l-org,l-old,l-repo,l-shared" || got.LaunchersTotal != 4 {
		t.Errorf("launchers with login: %s (%d)", ids, got.LaunchersTotal)
	}

	// Someone with nothing owns nothing; no account is an error.
	got, err = db.OwnedBy(ctx, Account{ID: 3, Login: "nobody"}, true)
	if err != nil || got.LaunchersTotal+got.KeysTotal+got.ConnectionsTotal != 0 {
		t.Errorf("nobody = %+v, %v", got, err)
	}
	if _, err := db.OwnedBy(ctx, Account{Login: "octo"}, true); err == nil {
		t.Error("an account without an ID was read")
	}
}

// Each list stops at MaxOwnedList and its total counts them all.
func TestOwnedByCaps(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	n := MaxOwnedList + 5
	for _, q := range []string{
		`INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, created_by_id, level_kind, level_key)
			SELECT 'l-' || g, 'acme/r' || g, 'webhook', 'builder', 'https://x.example', '\x01', now(), 'octo', 1, 'repo', '' FROM generate_series(1, %d) g`,
		`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id)
			SELECT 'n-' || g, 'acme/app', 'octo', now(), now() + interval '1 day', 1 FROM generate_series(1, %d) g`,
		`INSERT INTO connections (id, level, level_id, integration, added_by, added_by_id, at, changed)
			SELECT 'c-' || g, 'repo', 'k' || g, 'linear', 'octo', 1, now(), now() FROM generate_series(1, %d) g`,
	} {
		if _, err := db.pool.Exec(ctx, fmt.Sprintf(q, n)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.OwnedBy(ctx, Account{ID: 1, Login: "octo"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Launchers) != MaxOwnedList || got.LaunchersTotal != n ||
		len(got.Keys) != MaxOwnedList || got.KeysTotal != n ||
		len(got.Connections) != MaxOwnedList || got.ConnectionsTotal != n {
		t.Errorf("lists %d/%d/%d totals %d/%d/%d, want %d each and %d", len(got.Launchers), len(got.Keys), len(got.Connections),
			got.LaunchersTotal, got.KeysTotal, got.ConnectionsTotal, MaxOwnedList, n)
	}
}

// Nothing secret reaches the result or an error: a sealed launcher secret
// and a connection's sealed values stay out of everything OwnedBy returns.
func TestOwnedByNoSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	const marker = "TOPSECRETVALUE"
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, created_by_id, level_kind, level_key)
		VALUES ('l1', 'acme/app', 'webhook', 'builder', 'https://x.example', '\x01', now(), 'octo', 1, 'repo', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE connections SET sealed_secret = $1 WHERE launcher_id = 'l1'`, []byte("\x01"+marker)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, added_by, added_by_id, at, changed, sealed_secret)
		VALUES ('c1', 'repo', 'k', 'linear', 'octo', 1, now(), now(), $1)`, []byte("\x01"+marker)); err != nil {
		t.Fatal(err)
	}
	got, err := db.OwnedBy(ctx, Account{ID: 1, Login: "octo"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if s := fmt.Sprintf("%+v %#v", got, got); strings.Contains(s, marker) || strings.Contains(s, "x01") {
		t.Errorf("result shows a secret: %s", s)
	}
	if len(got.Launchers) != 1 || got.Launchers[0].Sealed != nil {
		t.Errorf("launchers = %+v", got.Launchers)
	}
	_, err = db.OwnedBy(ctx, Account{ID: 1, Login: " "}, true)
	if err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("error = %v", err)
	}
}
