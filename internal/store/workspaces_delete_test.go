package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// Delete organization (#5094): one transaction asks the deletion of each
// linked code account's data, and the organization goes with its
// settings, their history, its audit rows of both kinds (under its ID
// and under each code account's key) and its links; another
// organization's rows stay, its projects no longer name it, and the
// server's audit keeps who deleted it. A code account with no login known
// refuses it, and nothing changes.
func TestDeleteOrgWithData(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", by)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.MakeWorkspace(ctx, "Other", "other", by)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme'), ('gitlab.example.com', '9', 'acme-gl'), ('github.com', '200', 'else')`)
	for _, l := range []struct {
		org string
		a   workspaces.Account
	}{{o.ID, workspaces.Account{Host: "github.com", OwnerID: "100"}}, {o.ID, workspaces.Account{Host: "gitlab.example.com", OwnerID: "9"}}, {other.ID, workspaces.Account{Host: "github.com", OwnerID: "200"}}} {
		if err := db.LinkWorkspaceSource(ctx, l.org, l.a, by); err != nil {
			t.Fatal(err)
		}
	}
	p, err := db.MakeProject(ctx, "github.com", "100", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE projects SET org_id = $1 WHERE id = $2`, o.ID, p.ID)
	for _, key := range []string{o.ID, "github.com:100", "gitlab.example.com:9", other.ID, "github.com:200"} {
		exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('org', $1, 'x', '1', 1)`, key)
		exec(`INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, by_login, summary) VALUES ('org', $1, 'x', 1, '0', 'alice', 'x')`, key)
		exec(`INSERT INTO audit (level_kind, level_key, what) VALUES ('org', $1, 'x')`, key)
	}

	asked, err := db.DeleteWorkspaceWithData(ctx, o.ID, by, now)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range asked {
		names = append(names, a.Org)
	}
	if strings.Join(names, ",") != "acme,acme-gl" {
		t.Fatalf("deletions asked: %v, want acme and acme-gl", names)
	}
	if n := count(`SELECT count(*) FROM org_deletes WHERE org IN ('acme', 'acme-gl') AND reason = 'asked' AND by_login = $1`, alice.Login); n != 2 {
		t.Fatalf("%d deletions asked in the database, want 2", n)
	}
	if _, err := db.WorkspaceByID(ctx, o.ID); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("the organization after its deletion: %v, want not found", err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM workspace_sources WHERE org_id::text = $1`,
		`SELECT count(*) FROM projects WHERE org_id::text = $1`,
	} {
		if n := count(q, o.ID); n != 0 {
			t.Errorf("%s: %d left", q, n)
		}
	}
	for _, table := range []string{"level_settings", "level_settings_history", "audit"} {
		rows, err := db.pool.Query(ctx, `SELECT DISTINCT level_key FROM `+table+` WHERE level_kind = 'org' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				t.Fatal(err)
			}
			left = append(left, k)
		}
		want := []string{"github.com:200", other.ID}
		slices.Sort(want)
		if strings.Join(left, ",") != strings.Join(want, ",") {
			t.Errorf("%s left at organizations: %v, want %v (the other organization's)", table, left, want)
		}
	}
	if n := count(`SELECT count(*) FROM audit WHERE level_kind = 'server' AND what = 'organization deleted' AND by_login = $1 AND summary LIKE '%FABRIKAM%'`, alice.Login); n != 1 {
		t.Errorf("%d server audit rows for the deletion, want 1", n)
	}

	// A code account whose login isn't known: refused, nothing changes.
	exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '300', '')`)
	if err := db.LinkWorkspaceSource(ctx, other.ID, workspaces.Account{Host: "github.com", OwnerID: "300"}, by); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteWorkspaceWithData(ctx, other.ID, by, now); !errors.Is(err, ErrNoAccountLogin) {
		t.Fatalf("with a code account of no login: %v, want ErrNoAccountLogin", err)
	}
	if _, err := db.WorkspaceByID(ctx, other.ID); err != nil {
		t.Fatalf("the refused deletion deleted the organization: %v", err)
	}
	if n := count(`SELECT count(*) FROM org_deletes WHERE org = 'else'`); n != 0 {
		t.Errorf("the refused deletion asked %d deletions", n)
	}
	if _, err := db.DeleteWorkspaceWithData(ctx, "not-an-id", by, now); !errors.Is(err, workspaces.ErrNotFound) {
		t.Errorf("an ID that isn't one: %v", err)
	}
}

// "Delete this organization's data" removes the organization's own audit
// rows kept under its code account's key (host:ID), and no other
// organization's (#5094).
func TestDeleteOrgBatchOrgAudit(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, key := range []string{"github.com:7", "github.com:8"} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO audit (level_kind, level_key, what) VALUES ('org', $1, 'x')`, key); err != nil {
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
	var left string
	if err := db.pool.QueryRow(ctx, `SELECT string_agg(level_key, ',' ORDER BY level_key) FROM audit WHERE level_kind = 'org'`).Scan(&left); err != nil || left != "github.com:8" {
		t.Fatalf("organization audit rows left: %q, %v; want only github.com:8", left, err)
	}
}

// Deleting a workspace takes the roles, invite links and stops of group
// roles kept under its ID with it, in the same transaction (#1154), both
// with its data (DeleteWorkspaceWithData) and without (DeleteWorkspace):
// another workspace's stay, and a deletion that fails part way leaves
// every one of them.
func TestDeleteWorkspaceRoles(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// left counts the rows of each kind kept under the level key.
	left := func(key string) string {
		t.Helper()
		var g, i, s int
		if err := db.pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM grants WHERE level = 'org' AND level_id = $1),
			(SELECT count(*) FROM invites WHERE level = 'org' AND level_id = $1),
			(SELECT count(*) FROM grant_stops WHERE level = 'org' AND level_id = $1)`, key).Scan(&g, &i, &s); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d grants, %d invites, %d stops", g, i, s)
	}
	give := func(key string) {
		t.Helper()
		exec(`INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
			VALUES ('org', $1, 'account', '7', 'github.com', '70', 'admin', 'alice', $2),
			('org', $1, 'group', 'g-1', '', '', 'member', 'alice', $2)`, key, now)
		exec(`INSERT INTO invites (level, level_id, role, token_hash, by, created, expires)
			VALUES ('org', $1, 'member', 'hash-' || $1, 'alice', $2, $3)`, key, now, now.Add(7*24*time.Hour))
		exec(`INSERT INTO grant_stops (level, level_id, account_id, by, at) VALUES ('org', $1, 7, 'alice', $2)`, key, now)
	}
	const all = "2 grants, 1 invites, 1 stops"
	const none = "0 grants, 0 invites, 0 stops"
	newWS := func(name string) workspaces.Workspace {
		t.Helper()
		w, err := db.MakeWorkspace(ctx, name, strings.ToLower(name), by)
		if err != nil {
			t.Fatal(err)
		}
		give(w.ID)
		return w
	}
	withData, plain, failing, other := newWS("WithData"), newWS("Plain"), newWS("Failing"), newWS("Other")

	// A deletion that fails after the roles went: the transaction rolls
	// back, so they are all still there.
	exec(`CREATE FUNCTION refuse_delete() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF OLD.id::text = '` + failing.ID + `' THEN RAISE EXCEPTION 'refused'; END IF; RETURN OLD; END $$`)
	exec(`CREATE TRIGGER refuse_delete BEFORE DELETE ON workspaces FOR EACH ROW EXECUTE FUNCTION refuse_delete()`)
	if _, err := db.DeleteWorkspaceWithData(ctx, failing.ID, by, now); err == nil {
		t.Fatal("the refused deletion with its data succeeded")
	}
	if err := db.DeleteWorkspace(ctx, failing.ID, by); err == nil {
		t.Fatal("the refused deletion succeeded")
	}
	if got := left(failing.ID); got != all {
		t.Errorf("after failed deletions: %s left, want %s", got, all)
	}

	if _, err := db.DeleteWorkspaceWithData(ctx, withData.ID, by, now); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWorkspace(ctx, plain.ID, by); err != nil {
		t.Fatal(err)
	}
	for _, w := range []workspaces.Workspace{withData, plain} {
		if got := left(w.ID); got != none {
			t.Errorf("deleted workspace %s: %s left, want none", w.Name, got)
		}
	}
	if got := left(other.ID); got != all {
		t.Errorf("another workspace: %s left, want %s", got, all)
	}
}
