package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// Deleting an account: its launchers and secrets go first, then its
// sign-ins, connections and notifications; history stays with "a deleted
// account" in place of the login; another person's rows stay as they
// were; and a second run finds nothing more.
func TestDeleteAccount(t *testing.T) {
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
	// octo (ID 1) is deleted; hubot (ID 2) stays.
	for _, p := range []struct {
		id    int64
		login string
	}{{1, "octo"}, {2, "hubot"}} {
		exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by) VALUES ($1, 'acme/app', 'webhook', 'builder', 'https://x.example', '\x01', $2, $3)`, "l-"+p.login, now, p.login)
		exec(`INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ($1, $2, $3, '\x01', $4, $4::timestamptz + interval '1 hour')`, "s-"+p.login, p.id, p.login, now)
		exec(`INSERT INTO oauth_grants (id, user_id, gen, created, expires) VALUES ($1, $2, 1, $3, $3::timestamptz + interval '1 day')`, "g-"+p.login, p.id, now)
		exec(`INSERT INTO oauth_codes (id, user_id, expires) VALUES ($1, $2, $3)`, "c-"+p.login, p.id, now.Add(time.Minute))
		exec(`INSERT INTO new_keys (id, token, key_expires, repo, login, user_id, made) VALUES ($1, '\x01', $2, 'acme/app', $3, $4, $2)`, "k-"+p.login, now, p.login, p.id)
		exec(`INSERT INTO notifications (person, repo, kind, text, key, at) VALUES ($1, 'acme/app', 'merged', 'x', 'k', $2)`, p.id, now)
		exec(`INSERT INTO notification_reads (person, read_until) VALUES ($1, $2)`, p.id, now)
		exec(`INSERT INTO pr_follows (person, login, repo, pr, since, ends) VALUES ($1, $2, 'acme/app', 7, $3, $3::timestamptz + interval '1 day')`, p.id, p.login, now)
		exec(`INSERT INTO email_choices (person, choice, address, confirmed_at, updated) VALUES ($1, 'needs', $2, $3, $3)`, p.id, p.login+"@example.com", now)
		exec(`INSERT INTO email_asks (address_lower, person, at) VALUES ($1, $2, $3)`, p.login+"@example.com", p.id, now)
		exec(`INSERT INTO repo_viewers (person, login, repo, access, seen, first_seen) VALUES ($1, $2, 'acme/app', 'write', $3, $3)`, p.id, p.login, now)
		exec(`INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id) VALUES ($1, 'acme/app', $2, $3, $3::timestamptz + interval '1 day', $4)`, "n-"+p.login, p.login, now, p.id)
		exec(`INSERT INTO events (at, repo, kind, agent, maker_id, maker) VALUES ($1, 'acme/app', 'claim_granted', $2, $3, $4)`, now, p.login+"/builder-1", p.id, p.login)
		exec(`INSERT INTO events (at, repo, kind, agent) VALUES ($1, 'acme/app', 'launcher_removed', $2)`, now, p.login)
		exec(`INSERT INTO audit (by_id, by_login, what) VALUES ($1, $2, 'mode')`, strconv.FormatInt(p.id, 10), p.login)
		exec(`INSERT INTO usage_reports (received_at, repo, report_id, login) VALUES ($1, 'acme/app', $2, $3)`, now, "r-"+p.login, p.login)
		exec(`INSERT INTO usage_runs (repo, run, login, started, status, computed_at) VALUES ('acme/app', $1, $2, $3, 'not_known', $3)`, "u-"+p.login, p.login, now)
	}
	// octo claimed #77 through their key under a bare agent name.
	exec(`INSERT INTO events (at, repo, kind, agent, task, maker_id, maker) VALUES ($1, 'acme/app', 'claim_granted', 'builder-1', '#77', 1, 'octo')`, now)
	// Starts octo's connector called in on (one saved before IDs were
	// kept), and one of account 3, which had the login "octo" before.
	exec(`INSERT INTO launcher_starts (repo, id, launcher_id, role, reason, at, result, mcp_login, mcp_id) VALUES
		('acme/app', 's-mine', 'l-runs', 'builder', 'x', $1, 'ok', 'octo', 1), ('acme/app', 's-old', 'l', 'builder', 'x', $1, 'ok', 'Octo', 0),
		('acme/app', 's-other', 'l', 'builder', 'x', $1, 'ok', 'octo', 3)`, now)
	// hubot's launcher runs as the login "octo" with no account ID saved
	// yet: octo's start on it (s-mine) makes it disputed for any other
	// account that gets the login later.
	exec(`INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, runs_as) VALUES ('l-runs', 'acme/app', 'webhook', 'builder', 'https://x.example', '\x01', $1, 'hubot', 'octo')`, now)
	if other, err := db.StartsKeepOtherAccount(ctx, "acme/app", "l-runs", 2); err != nil || !other {
		t.Fatalf("disputed before: %v %v, want true", other, err)
	}
	// hubot runs an agent named plain "octo": its events aren't octo's.
	exec(`INSERT INTO events (at, repo, kind, agent) VALUES ($1, 'acme/app', 'claim_released', 'octo'), ($1, 'acme/app', 'pr_opened', 'octo')`, now)
	// octo's other page events: another case of the login, and a pause
	// made with octo's access key.
	exec(`INSERT INTO events (at, repo, kind, agent) VALUES ($1, 'acme/app', 'mode_changed', 'Octo'), ($1, 'acme/app', 'paused_everything', 'octo (access key)')`, now)
	// CI launchers asked for and not added yet: octo's (by ID, and an
	// older one saved by login only) go; hubot's stays.
	for _, o := range []struct {
		repo, login string
		id          int64
	}{{"acme/one", "octo", 1}, {"acme/two", "Octo", 0}, {"acme/three", "hubot", 2}} {
		if err := db.SaveCIOffer(ctx, CIOffer{Repo: o.repo, Login: o.login, AccountID: o.id, Workflow: "w", FileSHA: "f", Roles: []string{"builder"}, Created: now}); err != nil {
			t.Fatal(err)
		}
	}
	// octo pressed "CI is fixed", accepted an agent and is behind
	// another's latest call; hubot accepted its own.
	exec(`INSERT INTO events (at, repo, kind, agent) VALUES ($1, 'acme/app', 'ci_fixed', 'octo'), ($1, 'acme/app', 'ci_fixed', 'hubot')`, now)
	exec(`INSERT INTO agents_seen (repo, name, login, via, first_seen, last_seen, accepted_by, accepted_at) VALUES
		('acme/app', 'octo/builder', 'octo', 'key', $1, $1, 'Octo', $1), ('acme/app', 'hubot/builder', 'hubot', 'key', $1, $1, 'hubot', $1)`, now)
	// Settings octo saved, paused (everything, with their access key, and
	// an agent) and resumed after a bad merge; hubot's repository stays.
	octoSt := settings.Settings{Repo: "acme/app", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 45,
		UpdatedAt: now, UpdatedBy: "Octo", Paused: &settings.Pause{By: "octo (access key)", Since: now},
		MergeStop: &settings.MergeStop{PR: 3, Since: now, Ended: now, EndedBy: "octo"}}
	if _, err := octoSt.PauseAgent("hubot/builder", "octo", now); err != nil {
		t.Fatal(err)
	}
	hubotSt := settings.Settings{Repo: "acme/other", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 45,
		UpdatedAt: now, UpdatedBy: "hubot", Paused: &settings.Pause{By: "hubot", Since: now}}
	for _, st := range []settings.Settings{octoSt, hubotSt} {
		if _, err := db.PutSettings(ctx, st, 0); err != nil {
			t.Fatal(err)
		}
	}
	changes, err := db.SettingsChanges(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// octo stopped one run, hubot another (#1020).
	for _, stop := range []struct {
		id, by string
		byID   int64
	}{{"s-mine", "octo", 1}, {"s-other", "hubot", 2}} {
		if _, ok, err := db.StopStart(ctx, "acme/app", stop.id, now, stop.by, stop.byID); err != nil || !ok {
			t.Fatalf("stop %s: %v %v", stop.id, ok, err)
		}
	}
	a := Account{ID: 1, Login: "octo"}

	gone, err := db.DeleteAccountLaunchers(ctx, a, true)
	if err != nil || len(gone) != 1 || gone[0].ID != "l-octo" || gone[0].Sealed != nil {
		t.Fatalf("launchers: %+v %v", gone, err)
	}
	got, err := db.DeleteAccount(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if got.SignIns != 1 || got.Connections != 3 || got.Personal != 6 {
		t.Errorf("deleted: %+v", got)
	}

	// Nothing of octo's is left; hubot's rows are all there.
	for _, table := range []string{"sign_in_sessions WHERE user_id", "oauth_grants WHERE user_id", "oauth_codes WHERE user_id",
		"new_keys WHERE user_id", "notifications WHERE person", "notification_reads WHERE person", "pr_follows WHERE person", "email_choices WHERE person", "email_asks WHERE person", "repo_viewers WHERE person"} {
		if n := count(`SELECT count(*) FROM ` + table + ` = 1`); n != 0 {
			t.Errorf("%s: %d of octo's left", table, n)
		}
		if n := count(`SELECT count(*) FROM ` + table + ` = 2`); n != 1 {
			t.Errorf("%s: %d of hubot's, want 1", table, n)
		}
	}
	if n := count(`SELECT count(*) FROM launchers`); n != 2 {
		t.Errorf("launchers left: %d, want hubot's two", n)
	}
	if n := count(`SELECT count(*) FROM ci_launcher_offers WHERE login = 'hubot'`); n != 1 {
		t.Errorf("CI offers: %d of hubot's, want 1", n)
	}
	if n := count(`SELECT count(*) FROM ci_launcher_offers`); n != 1 {
		t.Errorf("CI offers left: %d, want hubot's only", n)
	}

	// History stays, with "a deleted account" for the login; IDs and the
	// claim's agent name stay for the merge rules.
	// The claim keeps its key's login too: the merge rules read it to tell
	// the builder (web's prBuilders), even under a bare agent name.
	if claims, err := db.TaskClaims(ctx, "acme/app", []string{"#77"}, 10); err != nil || len(claims) != 1 || claims[0].Maker != "octo" || claims[0].MakerID != 1 {
		t.Errorf("claim of #77: %+v %v, want octo's key login kept", claims, err)
	}
	if n := count(`SELECT count(*) FROM events WHERE kind = 'claim_granted' AND maker = 'octo' AND maker_id = 1 AND agent = 'octo/builder-1'`); n != 1 {
		t.Errorf("claim event: %d kept, want 1", n)
	}
	// Starts octo's connector called in on keep the login: the check for
	// a login that changed hands (#1159) compares it.
	for _, q := range []struct {
		where string
		want  int
	}{{`id = 's-mine' AND mcp_login = 'octo' AND mcp_id = 1`, 1},
		{`id = 's-old' AND mcp_login = 'Octo'`, 1},
		{`id = 's-other' AND mcp_login = 'octo' AND mcp_id = 3`, 1}} {
		if n := count(`SELECT count(*) FROM launcher_starts WHERE ` + q.where); n != q.want {
			t.Errorf("launcher_starts %s: %d, want %d", q.where, n, q.want)
		}
	}
	// Who stopped a run is renamed; the stop itself stays.
	if n := count(`SELECT count(*) FROM launcher_starts WHERE id = 's-mine' AND stopped_by = $1 AND stopped_by_id = 1 AND stopped IS NOT NULL`, DeletedAccount); n != 1 {
		t.Error("launcher_starts: octo's stop not renamed, or gone")
	}
	if n := count(`SELECT count(*) FROM launcher_starts WHERE id = 's-other' AND stopped_by = 'hubot'`); n != 1 {
		t.Error("launcher_starts: hubot's stop changed")
	}
	if other, err := db.StartsKeepOtherAccount(ctx, "acme/app", "l-runs", 2); err != nil || !other {
		t.Errorf("disputed after: %v %v, want still true", other, err)
	}
	for kind, want := range map[string]string{"launcher_removed": DeletedAccount, "mode_changed": DeletedAccount,
		"paused_everything": DeletedAccount + " (access key)", "claim_released": "octo", "pr_opened": "octo"} {
		if n := count(`SELECT count(*) FROM events WHERE kind = $1 AND agent = $2`, kind, want); n != 1 {
			t.Errorf("%s event: agent isn't %q", kind, want)
		}
	}
	for _, q := range []string{
		`SELECT count(*) FROM agent_tokens WHERE nonce = 'n-octo' AND made_by = $1 AND maker_id = 1`,
		`SELECT count(*) FROM audit WHERE by_id = '1' AND by_login = $1`,
		`SELECT count(*) FROM usage_reports WHERE report_id = 'r-octo' AND login = $1`,
		`SELECT count(*) FROM usage_runs WHERE run = 'u-octo' AND login = $1`,
	} {
		if n := count(q, DeletedAccount); n != 1 {
			t.Errorf("%s: %d", q, n)
		}
	}
	if n := count(`SELECT count(*) FROM events WHERE agent LIKE 'hubot%' OR maker = 'hubot'`); n != 3 {
		t.Errorf("hubot's events: %d, want 3 untouched", n)
	}
	for _, q := range []string{
		`SELECT count(*) FROM agent_tokens WHERE made_by = 'hubot'`,
		`SELECT count(*) FROM audit WHERE by_login = 'hubot'`,
		`SELECT count(*) FROM usage_reports WHERE login = 'hubot'`,
		`SELECT count(*) FROM usage_runs WHERE login = 'hubot'`,
	} {
		if n := count(q); n != 1 {
			t.Errorf("%s: %d, want 1", q, n)
		}
	}

	if n := count(`SELECT count(*) FROM events WHERE kind = 'ci_fixed' AND agent IN ($1, 'hubot')`, DeletedAccount); n != 2 {
		t.Errorf("ci_fixed events: %d as they should be, want 2", n)
	}
	if n := count(`SELECT count(*) FROM agents_seen WHERE name = 'octo/builder' AND login = $1 AND accepted_by = $1 AND accepted_at IS NOT NULL`, DeletedAccount); n != 1 {
		t.Error("agents seen: octo's login or acceptance kept")
	}
	if n := count(`SELECT count(*) FROM agents_seen WHERE name = 'hubot/builder' AND login = 'hubot' AND accepted_by = 'hubot'`); n != 1 {
		t.Error("agents seen: hubot's changed")
	}
	rows, after, bad, err := db.LoadSettingsRows(ctx)
	if err != nil || len(bad) != 0 {
		t.Fatalf("settings: %v %v", bad, err)
	}
	if after <= changes {
		t.Error("settings: the counter of changes didn't move, so other copies keep the login")
	}
	app := rows["acme/app"]
	if app.Version != 2 || app.Settings.UpdatedBy != DeletedAccount || app.Settings.Paused.By != DeletedAccount+" (access key)" ||
		app.Settings.MergeStop.EndedBy != DeletedAccount || len(app.Settings.PausedAgents) != 1 || app.Settings.PausedAgents[0].By != DeletedAccount {
		t.Errorf("octo's settings: %+v", app)
	}
	if other := rows["acme/other"]; other.Version != 1 || other.Settings.UpdatedBy != "hubot" || other.Settings.Paused.By != "hubot" {
		t.Errorf("hubot's settings: %+v", other)
	}

	// Again: nothing more to do.
	if gone, err := db.DeleteAccountLaunchers(ctx, a, true); err != nil || len(gone) != 0 {
		t.Errorf("launchers again: %d %v", len(gone), err)
	}
	if got, err := db.DeleteAccount(ctx, a); err != nil || got != (AccountDeleted{}) {
		t.Errorf("again: %+v %v", got, err)
	}

	// Without an ID or a login nothing is deleted.
	for _, bad := range []Account{{ID: 2}, {Login: "hubot"}, {ID: 2, Login: DeletedAccount}} {
		if _, err := db.DeleteAccount(ctx, bad); err == nil {
			t.Errorf("%+v: deleted", bad)
		}
		if _, err := db.DeleteAccountLaunchers(ctx, bad, true); err == nil {
			t.Errorf("%+v: launchers deleted", bad)
		}
	}
}

// Changing a repository's integrations names the admin who did it, in the
// event log and on the connection. Deleting their account removes the
// connections they added, sealed secrets and all (docs/design/access,
// "Company-only accounts"), puts "a deleted account" in their place on
// the rest, and leaves others' alone (#346).
func TestDeleteAccountRenamesIntegrations(t *testing.T) {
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
	kinds := []string{"integration_added", "integration_changed", "integration_removed", "integration_secret_set", "integration_secret_removed", "integration_tested"}
	for _, k := range kinds {
		exec(`INSERT INTO events (at, repo, kind, agent) VALUES ($1, 'acme/app', $2, 'Octo'), ($1, 'acme/app', $2, 'hubot')`, now, k)
	}
	// c0 is octo's own (account 1), with a sealed secret; c1 is hubot's
	// (account 2) that octo changed; c2 is hubot's alone.
	exec(`INSERT INTO connections (id, level, level_id, integration, repo, sealed_secret, secrets_set, added_by, added_by_id, at, changed_by, changed) VALUES
		('c0', 'repo', 'acme/app', 'notifier', 'acme/app', '\x01'::bytea, $3, 'octo', 1, $1, 'octo', $1),
		('c1', 'repo', 'acme/app', 'tracker', 'acme/app', NULL, $2, 'hubot', 2, $1, 'Octo', $1),
		('c2', 'repo', 'acme/app', 'chat', 'acme/app', NULL, $3, 'hubot', 2, $1, 'hubot', $1)`, now,
		`{"token": {"at": "2026-11-16T14:02:00Z", "by": "octo"}, "signing": {"at": "2026-11-16T14:02:00Z", "by": "hubot"}}`,
		`{"token": {"at": "2026-11-16T14:02:00Z", "by": "hubot"}}`)

	a := Account{ID: 1, Login: "octo"}
	if _, err := db.DeleteAccountLaunchers(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	var ids []string
	rows, err := db.pool.Query(ctx, `SELECT id FROM connections ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if strings.Join(ids, ",") != "c1,c2" {
		t.Errorf("connections left %v, want octo's own (c0) removed with its secrets and hubot's kept", ids)
	}
	if _, err := db.DeleteAccount(ctx, a); err != nil {
		t.Fatal(err)
	}

	for _, k := range kinds {
		var agents []string
		rows, err := db.pool.Query(ctx, `SELECT agent FROM events WHERE kind = $1 ORDER BY agent`, k)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				t.Fatal(err)
			}
			agents = append(agents, a)
		}
		rows.Close()
		if strings.Join(agents, ",") != DeletedAccount+",hubot" {
			t.Errorf("%s: agents %v, want octo's renamed and hubot's kept", k, agents)
		}
	}
	type row struct{ added, changed, token, signing string }
	read := func(id string) row {
		t.Helper()
		var r row
		if err := db.pool.QueryRow(ctx, `SELECT added_by, changed_by, coalesce(secrets_set->'token'->>'by', ''), coalesce(secrets_set->'signing'->>'by', '') FROM connections WHERE id = $1`, id).
			Scan(&r.added, &r.changed, &r.token, &r.signing); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got, want := read("c1"), (row{"hubot", DeletedAccount, DeletedAccount, "hubot"}); got != want {
		t.Errorf("the connection octo changed: %+v, want %+v", got, want)
	}
	if got, want := read("c2"), (row{"hubot", "hubot", "hubot", ""}); got != want {
		t.Errorf("hubot's connection: %+v, want %+v", got, want)
	}
	var at string
	if err := db.pool.QueryRow(ctx, `SELECT secrets_set->'token'->>'at' FROM connections WHERE id = 'c1'`).Scan(&at); err != nil || at != "2026-11-16T14:02:00Z" {
		t.Errorf("when the token was set: %q %v", at, err)
	}
}

// Deleting an account removes the roles given to it (#4372), found by its
// Mergepace account ID (not the code host ID), and leaves another
// account's and a group's alone.
func TestDeleteAccountRemovesGrants(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	// octo is code host user 1, account 501; hubot is user 2, account 502:
	// the account IDs differ from the code host IDs.
	testIdentity(t, db, 501, "1", "x")
	testIdentity(t, db, 502, "2", "x")
	org, other := OrgKey("github.com", "100"), OrgKey("github.com", "200")
	for _, g := range []Grant{
		testGrant(org, 501, "1", GrantAdmin, now),
		testGrant(other, 501, "1", GrantViewer, now),
		{Level: levels.Project, LevelID: "p-1", GranteeKind: GranteeAccount, Grantee: "501", CodeHost: "github.com", CodeHostUserID: "1",
			Role: GrantMember, By: Who{ID: "9", Login: "owner"}, At: now},
		// Account 1 isn't octo's: only its code host ID is 1.
		testGrant(org, 1, "77", GrantMember, now),
		testGrant(org, 502, "2", GrantOwner, now),
		{Level: levels.Org, LevelID: org, GranteeKind: GranteeGroup, Grantee: "501", ProviderConfig: "entra",
			Role: GrantMember, By: Who{ID: "9", Login: "owner"}, At: now},
	} {
		if _, err := db.AddGrant(ctx, g, GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Personal != 4 {
		t.Errorf("personal rows deleted: %d, want 4 (the 3 grants and the account)", got.Personal)
	}
	rows, err := db.pool.Query(ctx, `SELECT grantee_kind || ' ' || grantee FROM grants ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"account 1", "account 502", "group 501"}; !slices.Equal(left, want) {
		t.Errorf("grants left: %v, want %v", left, want)
	}
	// Again: nothing more to do.
	if got, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil || got.Personal != 0 {
		t.Errorf("again: %+v %v", got, err)
	}
}

// Delete my account takes the person's login out of the approvals of the
// merge records too (#4390); other logins, even ones that contain it, and
// the rest of the Detail stay.
func TestDeleteAccountRenamesMergeApprovals(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	ins := func(pr int, detail string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, pr, detail) VALUES ($1, 'acme/app', 'merge_recorded', $2, $3)`, now, pr, detail); err != nil {
			t.Fatal(err)
		}
	}
	ins(1, events.MergeDetail(events.Merge{Head: "abc1234", By: events.MergedByMergepace(), ApprovalsKnown: true, Approvals: []string{"octo", "hubot/reviewer-1"}, Rule: "one approval"}))
	ins(2, events.MergeDetail(events.Merge{Head: "abc1234", By: events.MergedByAgent(), ApprovalsKnown: true, Approvals: []string{"octocat", "Octo/reviewer-2"}, Rule: "octo's rule"}))
	if _, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	rows, err := db.pool.Query(ctx, `SELECT pr, detail FROM events WHERE kind = 'merge_recorded'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var pr int
		var d string
		if err := rows.Scan(&pr, &d); err != nil {
			t.Fatal(err)
		}
		got[pr] = d
	}
	gone := events.MergeDeletedName()
	want := map[int]string{
		1: "abc1234 mergepace " + gone + ",hubot/reviewer-1 one approval",
		2: "abc1234 agent octocat," + gone + " octo's rule",
	}
	for pr, w := range want {
		if got[pr] != w {
			t.Errorf("PR %d: got %q, want %q", pr, got[pr], w)
		}
	}
}

// Delete my account puts DeletedAccount in place of the login of who gave
// a role (by their ID) and who handed a task out again (by login), and
// leaves other people's alone.
func TestDeleteAccountRenamesGrantorsAndResets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	org := OrgKey("github.com", "100")
	for _, g := range []Grant{
		{Level: levels.Org, LevelID: org, GranteeKind: GranteeAccount, Grantee: "601", CodeHost: "github.com", CodeHostUserID: "5",
			Role: GrantMember, By: Who{ID: "1", Login: "octo"}, At: now},
		{Level: levels.Org, LevelID: org, GranteeKind: GranteeAccount, Grantee: "602", CodeHost: "github.com", CodeHostUserID: "6",
			Role: GrantMember, By: Who{ID: "2", Login: "hubot"}, At: now},
	} {
		if _, err := db.AddGrant(ctx, g, GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range [][2]string{{"1", "Octo"}, {"2", "hubot"}} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO task_round_marks (repo, task, reset_at, reset_by, at) VALUES ('o/r', $1, $3, $2, $3)`, m[0], m[1], now); err != nil {
			t.Fatal(err)
		}
	}
	// Who made an organization and who linked a code account to one.
	for i, p := range []workspaces.Person{{ID: "1", Login: "octo"}, {ID: "2", Login: "hubot"}} {
		o, err := db.MakeWorkspace(ctx, fmt.Sprintf("Org %d", i), fmt.Sprintf("org-%d", i), p)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: fmt.Sprint(700 + i)}, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string][]string{
		`SELECT by_login FROM grants ORDER BY grantee`:                    {DeletedAccount, "hubot"},
		`SELECT reset_by FROM task_round_marks ORDER BY task`:             {DeletedAccount, "hubot"},
		`SELECT made_by_login FROM workspaces ORDER BY name`:              {DeletedAccount, "hubot"},
		`SELECT linked_by_login FROM workspace_sources ORDER BY owner_id`: {DeletedAccount, "hubot"},
	} {
		rows, err := db.pool.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
}
