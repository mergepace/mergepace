package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestOperatorAccountsListsNewestFirstOnePageAtATimeWithSearch(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	var ids []int64
	for i, login := range []string{"octo", "Octavia", "mona", "lisa"} {
		id, err := db.SaveSignIn(ctx, session(fmt.Sprint("s", i), int64(i+1), login, now.Add(time.Duration(i)*time.Minute)), 20)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	page, err := db.OperatorAccounts(ctx, "", 0, 3)
	if err != nil || len(page) != 3 || page[0].ID != ids[3] || page[2].ID != ids[1] {
		t.Fatalf("first page: %+v %v", page, err)
	}
	next, err := db.OperatorAccounts(ctx, "", page[2].ID, 3)
	if err != nil || len(next) != 1 || next[0].ID != ids[0] {
		t.Fatalf("second page: %+v %v", next, err)
	}
	found, err := db.OperatorAccounts(ctx, " OCT ", 0, 10)
	if err != nil || len(found) != 2 || found[0].ID != ids[1] {
		t.Fatalf("search oct: %+v %v", found, err)
	}
	// % and _ match themselves.
	if got, err := db.OperatorAccounts(ctx, "%", 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("search %%: %+v %v", got, err)
	}
	// A page is capped.
	if got, err := db.OperatorAccounts(ctx, "", 0, 10_000); err != nil || len(got) > MaxOperatorAccounts {
		t.Fatalf("cap: %d %v", len(got), err)
	}
}

func TestOperatorPersonShowsRolesKeysAgentsAndHowFarTheyGot(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, err := db.SaveSignIn(ctx, session("s1", 1, "octo", now.Add(-time.Hour)), 20)
	if err != nil {
		t.Fatal(err)
	}
	idle, err := db.SaveSignIn(ctx, session("s2", 2, "idle", now.Add(-2*time.Hour)), 20)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'Acme')`)
	exec(`INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
		VALUES ('org', 'github.com:100', 'account', $1::text, 'github.com', '1', 'admin', 'x', $2)`, fmt.Sprint(id), now)
	exec(`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id) VALUES ('n1', 'Acme/app', 'octo', $1, $1::timestamptz + interval '1 day', $2)`, now, id)
	exec(`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id) VALUES ('n2', 'other/app', 'octo', $1, $1::timestamptz + interval '1 day', $2)`, now, id)
	exec(`INSERT INTO agents_seen (repo, name, login, via, first_seen, last_seen, accepted_by, accepted_at) VALUES ('acme/app', 'builder-1', 'octo', 'key', $1, $1, 'Octo', $1)`, now)
	exec(`INSERT INTO agents_seen (repo, name, login, via, first_seen, last_seen, accepted_by, accepted_at) VALUES ('acme/app', 'builder-2', 'x', 'key', $1, $1, 'someone', $1)`, now)
	for step, at := range map[string]time.Time{"code": now.Add(-50 * time.Minute), "agent": now.Add(-40 * time.Minute), "task_taken": now.Add(-30 * time.Minute)} {
		exec(`INSERT INTO events (at, repo, kind, detail) VALUES ($1, 'Acme/app', 'onboarding_step', $2)`, at, step)
	}

	d, found, err := db.OperatorPersonOf(ctx, id)
	if err != nil || !found {
		t.Fatalf("person: %v %v", found, err)
	}
	if len(d.SignIns) != 1 || d.SignIns[0] != "Code host" || d.LastSeen.IsZero() || len(d.Workspaces) != 1 {
		t.Fatalf("detail: %+v", d)
	}
	w := d.Workspaces[0]
	if w.Owner != "acme" || w.Role != "admin" || w.Keys != 1 || w.Agents != 1 {
		t.Errorf("workspace: %+v", w)
	}
	if w.Code.IsZero() || w.Agent.IsZero() || w.Taken.IsZero() || !w.Merged.IsZero() {
		t.Errorf("steps: %+v", w)
	}

	// Someone who signed in and did nothing else has no workspace.
	d, found, err = db.OperatorPersonOf(ctx, idle)
	if err != nil || !found || len(d.Workspaces) != 0 {
		t.Fatalf("idle: %+v %v %v", d, found, err)
	}
	if _, found, err := db.OperatorPersonOf(ctx, 99999); err != nil || found {
		t.Fatalf("unknown: %v %v", found, err)
	}

	people, err := db.OperatorWorkspacePeople(ctx, " ACME ", 10)
	if err != nil || len(people) != 1 || people[0].Account != id || people[0].Role != "admin" {
		t.Fatalf("workspace people: %+v %v", people, err)
	}
	if none, err := db.OperatorWorkspacePeople(ctx, "other", 10); err != nil || len(none) != 0 {
		t.Fatalf("other: %+v %v", none, err)
	}
}

// A person's page knows their GitHub sign-ins, which deleting the account
// goes by, and the workspaces where nobody else was given Owner (#832).
func TestOperatorPersonKnowsSignInsAndOnlyOwners(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, err := db.SaveSignIn(ctx, session("s1", 7, "Octo", now.Add(-time.Hour)), 20)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.SaveSignIn(ctx, session("s2", 8, "mona", now.Add(-time.Hour)), 20)
	if err != nil {
		t.Fatal(err)
	}
	grant := func(levelID string, account int64, role string) {
		exec(`INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
			VALUES ('org', $1, 'account', $2::text, 'github.com', '1', $3, 'x', $4)`, levelID, fmt.Sprint(account), role, now)
	}
	for i, o := range []string{"alone", "shared", "admin"} {
		exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', $1, $2)`, fmt.Sprint(100+i), o)
	}
	grant("github.com:100", id, "owner")
	grant("github.com:101", id, "owner")
	grant("github.com:101", other, "owner")
	grant("github.com:102", id, "admin")

	d, found, err := db.OperatorPersonOf(ctx, id)
	if err != nil || !found {
		t.Fatalf("person: %v %v", found, err)
	}
	if len(d.CodeHost) != 1 || d.CodeHost[0] != (OperatorIdentity{UserID: 7, Login: "Octo"}) {
		t.Errorf("sign-ins: %+v", d.CodeHost)
	}
	only := map[string]bool{}
	for _, w := range d.Workspaces {
		only[w.Owner] = w.OnlyOwner
	}
	if want := map[string]bool{"alone": true, "shared": false, "admin": false}; fmt.Sprint(only) != fmt.Sprint(want) {
		t.Errorf("only owner: %v, want %v", only, want)
	}
}
