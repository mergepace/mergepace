package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSaveAndReadChain(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Agents, levels.AgentRange{Fewest: 1, Most: 3}, 0, "Agents at the same time: 1 to 3."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockSetting(ctx, orgRef(appRepo), alice, levels.Agents, levels.Stricter, 1, "Only stricter below."); err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile-ready", 0, "Task label: mobile-ready."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, repoRef(appRepo), bob, levels.Agents, levels.AgentRange{Fewest: 2, Most: 5}, 0, "Agents at the same time: 2 to 5."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, repoRef(appRepo), bob, levels.RiskyFiles, []string{"**/billing/**"}, 0, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if c.SettingsVersion != 6 { // making a project changes no repository's settings; adding one does, then 5 saves
		t.Errorf("settings version = %d, want 6", c.SettingsVersion)
	}
	if c.Project == nil || c.Project.Level.Ref != p.Ref() {
		t.Fatalf("project = %+v, want %+v", c.Project, p.Ref())
	}
	if c.Org.Version(levels.Agents) != 2 || c.Project.Version(levels.Label) != 1 || c.Repo.Version(levels.Agents) != 1 || c.Repo.Version(levels.Label) != 0 {
		t.Errorf("versions: org %v, project %v, repo %v", c.Org.Versions, c.Project.Versions, c.Repo.Versions)
	}
	eff, err := levels.Resolve(c.Chain(), levels.Level{Ref: levels.Ref{Kind: levels.Server}})
	if err != nil {
		t.Fatal(err)
	}
	if got := eff.Get(levels.Agents).Value; got != (levels.AgentRange{Fewest: 2, Most: 3}) {
		t.Errorf("agents in force = %+v, want 2 to 3 (the organization's most is a floor)", got)
	}
	if got := eff.Get(levels.Label); got.Value != "mobile-ready" || got.From.Kind != levels.Project {
		t.Errorf("label in force = %+v, want mobile-ready from the project", got)
	}
	if got := eff.Get(levels.RiskyFiles).Value; fmt.Sprint(got) != "[**/billing/**]" {
		t.Errorf("risky files = %v", got)
	}
	// Another repository of the organization, in no project.
	c, err = db.ReadChain(ctx, webRepo)
	if err != nil || c.Project != nil || len(c.Repo.Level.Settings) != 0 || c.Org.Level.Settings[levels.Agents].Lock != levels.Stricter {
		t.Fatalf("web chain = %+v, %v", c, err)
	}

	// "Use the [parent] value" on a locked setting is refused: a lock needs
	// a value at its level (#216).
	if _, err := db.UseParentValue(ctx, orgRef(appRepo), alice, levels.Agents, 2, "Agents: use the server's value."); !errors.Is(err, ErrLockNeedsValue) || !strings.Contains(err.Error(), "Unlock it first") {
		t.Fatalf("use parent under its own lock: %v, want refused", err)
	}
	// Unlocking keeps the value; then "Use the [parent] value" leaves
	// nothing at the level (the row keeps its version).
	if _, err := db.LockSetting(ctx, orgRef(appRepo), alice, levels.Agents, levels.Open, 2, "Unlocked."); err != nil {
		t.Fatal(err)
	}
	c, _ = db.ReadChain(ctx, webRepo)
	if e := c.Org.Level.Settings[levels.Agents]; !e.IsSet() || e.Lock != levels.Open || c.Org.Version(levels.Agents) != 3 {
		t.Fatalf("after unlock: %+v version %d", e, c.Org.Version(levels.Agents))
	}
	if _, err := db.UseParentValue(ctx, orgRef(appRepo), alice, levels.Agents, 3, "Agents: use the server's value."); err != nil {
		t.Fatal(err)
	}
	c, _ = db.ReadChain(ctx, webRepo)
	if _, ok := c.Org.Level.Settings[levels.Agents]; ok || c.Org.Version(levels.Agents) != 4 {
		t.Fatalf("after use parent: %+v", c.Org)
	}
}

// The chain carries the slug of the organization its code account is linked
// to, so links are built from it and not from the login (#5505): after a
// rename the new slug comes, and a repository whose code account is linked
// to no organization has none.
func TestChainCarriesOrgSlug(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if c.Slug == "" {
		t.Fatalf("the chain has no slug for a linked code account: %+v", c)
	}
	o, _, err := db.WorkspaceOfAccount(ctx, appRepo.Host, appRepo.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := db.RenameWorkspace(ctx, o.ID, "Northwind Inc", "northwind", workspaces.Person{ID: alice.ID, Login: alice.Login}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if c, err = db.ReadChain(ctx, appRepo); err != nil || c.Slug != "northwind" || c.Slug != renamed.Slug || c.Workspace != "Northwind Inc" {
		t.Fatalf("after the rename: slug %q, name %q, err %v", c.Slug, c.Workspace, err)
	}
	oc, err := db.ReadOrgChain(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam")
	if err != nil || oc.Slug != "northwind" || oc.Workspace != "Northwind Inc" {
		t.Fatalf("organization chain: slug %q, name %q, err %v", oc.Slug, oc.Workspace, err)
	}
	pc, _, err := db.ReadProjectChain(ctx, p.ID)
	if err != nil || pc.Slug != "northwind" {
		t.Fatalf("project chain: slug %q, err %v", pc.Slug, err)
	}
	other := Repository{Host: "github.com", OwnerID: "999", RepoID: "300", OwnerLogin: "loner", Name: "loner/x"}
	if c, err = db.ReadChain(ctx, other); err != nil || c.Slug != "" || c.Workspace != "" || c.Org.Level.Ref.Name != "loner" {
		t.Fatalf("code account linked to no organization: slug %q, org %+v, err %v", c.Slug, c.Org, err)
	}
}

// A save made from an older version than the one stored is refused, with
// the screens' sentence; nothing is written.
func TestSaveRefusesNewerVersion(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	ref := repoRef(appRepo)
	if _, err := db.SetSetting(ctx, ref, alice, levels.Label, "a", 0, "Task label: a."); err != nil {
		t.Fatal(err)
	}
	v, _ := db.SettingsVersion(ctx)
	_, err := db.SetSetting(ctx, ref, bob, levels.Label, "b", 0, "Task label: b.")
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Setting != levels.Label {
		t.Fatalf("err = %v, want a conflict", err)
	}
	if !regexp.MustCompile(`^Someone else changed this at \d\d:\d\d\. Reload to see their change, then make yours again\.$`).MatchString(err.Error()) {
		t.Fatalf("message %q", err)
	}
	for _, c := range []Change{
		{Setting: levels.Label, Op: UseParent, Version: 5},
		{Setting: levels.Label, Op: SetLock, Lock: levels.Open, Version: 0},
	} {
		if _, err := db.Save(ctx, ref, bob, []Change{c}); !errors.As(err, &conflict) {
			t.Fatalf("%+v: err = %v, want a conflict", c, err)
		}
	}
	chain, _ := db.ReadChain(ctx, appRepo)
	if chain.Repo.Level.Settings[levels.Label].Value != "a" || chain.Repo.Version(levels.Label) != 1 {
		t.Fatalf("label = %+v, want a at version 1", chain.Repo)
	}
	if after, _ := db.SettingsVersion(ctx); after != v {
		t.Fatalf("settings version %d, want %d (unchanged)", after, v)
	}
	if _, err := db.SetSetting(ctx, ref, bob, levels.Label, "b", 1, "Task label: b."); err != nil {
		t.Fatalf("from the newest version: %v", err)
	}
	// The same value again changes nothing: no new version or history.
	if _, err := db.SetSetting(ctx, ref, bob, levels.Label, "b", 2, "Task label: b."); err != nil {
		t.Fatal(err)
	}
	if h, _ := db.History(ctx, ref, levels.Label); len(h) != 2 {
		t.Fatalf("history = %d rows, want 2", len(h))
	}
}

// Two saves that both read "never set" race: exactly one wins.
func TestSaveParallelFirstValue(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, fmt.Sprintf("l%d", i), 0, "Task label.")
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		var conflict *ConflictError
		switch {
		case err == nil:
			ok++
		case !errors.As(err, &conflict):
			t.Fatalf("err = %v, want nil or a conflict", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d saves won, want 1", ok)
	}
}

// A save of several settings is all or nothing.
func TestSaveAllOrNothing(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	ref := orgRef(appRepo)
	if _, err := db.SetSetting(ctx, ref, alice, levels.ClaimMinutes, 120, 0, "Take a task back after 120 minutes."); err != nil {
		t.Fatal(err)
	}
	v, _ := db.SettingsVersion(ctx)
	for name, bad := range map[string]Change{
		"stale version":   {Setting: levels.ClaimMinutes, Op: SetValue, Value: 90, Version: 0},
		"wrong type":      {Setting: levels.ClaimMinutes, Op: SetValue, Value: "90", Version: 1},
		"no stricter way": {Setting: levels.Label, Op: SetLock, Lock: levels.Stricter},
		"unknown setting": {Setting: "launcher_secret", Op: SetValue, Value: "s3cret"},
	} {
		_, err := db.Save(ctx, ref, alice, []Change{
			{Setting: levels.Agents, Op: SetValue, Value: levels.AgentRange{Fewest: 1, Most: 2}, Summary: "Agents 1 to 2."},
			{Setting: levels.Instructions, Op: SetValue, Value: "Be brief.", Summary: "Instructions."},
			bad,
		})
		if err == nil {
			t.Fatalf("%s: saved", name)
		}
		c, _ := db.ReadChain(ctx, appRepo)
		if len(c.Org.Level.Settings) != 1 || c.Org.Version(levels.Agents) != 0 || c.Org.Version(levels.ClaimMinutes) != 1 {
			t.Fatalf("%s: org after a refused save = %+v", name, c.Org)
		}
		if after, _ := db.SettingsVersion(ctx); after != v {
			t.Fatalf("%s: settings version moved to %d", name, after)
		}
	}
	a, _ := db.AuditFor(ctx, ref, 0)
	if len(a) != 1 {
		t.Fatalf("audit = %d entries, want 1 (refused saves write none)", len(a))
	}
	if strings.Contains(fmt.Sprint(a), "s3cret") {
		t.Fatal("a refused value reached the audit log")
	}
	// The same changes without the bad one save together, bumping the
	// counter once.
	if _, err := db.Save(ctx, ref, alice, []Change{
		{Setting: levels.Agents, Op: SetValue, Value: levels.AgentRange{Fewest: 1, Most: 2}, Summary: "Agents 1 to 2."},
		{Setting: levels.Instructions, Op: SetValue, Value: "Be brief.", Summary: "Instructions."},
		{Setting: levels.ClaimMinutes, Op: SetValue, Value: 90, Version: 1, Summary: "90 minutes."},
	}); err != nil {
		t.Fatal(err)
	}
	if after, _ := db.SettingsVersion(ctx); after != v+1 {
		t.Fatalf("settings version %d, want %d", after, v+1)
	}
	// A repository has no levels below it: no locks there.
	if _, err := db.LockSetting(ctx, repoRef(appRepo), alice, levels.Agents, levels.Locked, 0, "Lock."); err == nil {
		t.Fatal("locked a setting at a repository")
	}
	if _, err := db.SetSetting(ctx, levels.Ref{Kind: levels.Server}, alice, levels.Label, "x", 0, ""); err == nil {
		t.Fatal("saved at the server level")
	}
	if _, err := db.SetSetting(ctx, ref, Who{}, levels.Label, "x", 0, ""); err == nil {
		t.Fatal("saved without who")
	}
}

// History keeps the last 20 versions of a setting at a level; every change
// writes an audit entry, one line each.
func TestHistoryKeepsTwenty(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	ref := repoRef(appRepo)
	for i := 1; i <= 25; i++ {
		if _, err := db.SetSetting(ctx, ref, alice, levels.ClaimMinutes, 30+i, int64(i-1), fmt.Sprintf("Take a task back after %d minutes.\nSecond line.", 30+i)); err != nil {
			t.Fatal(err)
		}
	}
	// Another setting's history is counted apart.
	if _, err := db.SetSetting(ctx, ref, alice, levels.Label, "x", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	h, err := db.History(ctx, ref, levels.ClaimMinutes)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != HistoryKeep || h[0].Version != 25 || h[len(h)-1].Version != 6 {
		t.Fatalf("history: %d rows, versions %d to %d; want 20, 25 to 6", len(h), h[0].Version, h[len(h)-1].Version)
	}
	if h[0].ValueBefore != 54 || h[0].By != alice || h[0].Summary != "Take a task back after 55 minutes. Second line." {
		t.Fatalf("newest history row = %+v", h[0])
	}
	if h, _ := db.History(ctx, ref, levels.Label); len(h) != 1 || h[0].ValueBefore != nil {
		t.Fatalf("label history = %+v, want one row from not set", h)
	}
	a, _ := db.AuditFor(ctx, ref, 0)
	if len(a) != 26 || a[0].What != "label" || a[0].By != alice || a[0].Level.Name != "fabrikam/app" {
		t.Fatalf("audit: %d entries, newest %+v", len(a), a[0])
	}
	// Audit entries older than 400 days go.
	if _, err := db.pool.Exec(ctx, `UPDATE audit SET at = now() - interval '401 days' WHERE what = 'label'`); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteOldAudit(ctx, time.Now()); err != nil || n != 1 {
		t.Fatalf("deleted %d, %v; want 1", n, err)
	}
}

// No change made for a person can claim to be the server's, so the audit
// tells the server from an account named "server".
func TestServerWhoIsReserved(t *testing.T) {
	t.Parallel()

	if !ServerWho.IsServer() || (Who{Login: "server"}).IsServer() || (Who{ID: "7", Login: "server"}).IsServer() {
		t.Fatal("IsServer must be true for ServerWho only")
	}
	if err := ServerWho.check(); err == nil {
		t.Fatal("check accepted ServerWho for a change made for a person")
	}
	if err := (Who{ID: "7", Login: "server"}).check(); err != nil {
		t.Fatalf("an account named server: %v", err)
	}
	db := testDB(t)
	if _, err := db.MakeProject(context.Background(), "github.com", "100", "fabrikam", "X", ServerWho); err == nil {
		t.Fatal("MakeProject accepted ServerWho")
	}
}

// A save from a version a setting never had gets a conflict with no time.
func TestSaveConflictWithNoRow(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	_, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "x", 3, "Task label.")
	var conflict *ConflictError
	if !errors.As(err, &conflict) || !conflict.ChangedAt.IsZero() {
		t.Fatalf("err = %v, want a conflict with no time", err)
	}
	if err.Error() != "This changed since you read it. Reload to see the latest, then make your change again." {
		t.Fatalf("message %q", err)
	}
}

// A lock-only change keeps the saved value as it is: a label saved before
// the hidden-character check (#1992) can still be locked or unlocked
// without typing it again; setting new text with one is still refused
// (#2017).
func TestLockKeepsValueSavedBefore(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	ref := orgRef(appRepo)
	if _, err := db.SetSetting(ctx, ref, alice, levels.Label, "ready", 0, "Task label: ready."); err != nil {
		t.Fatal(err)
	}
	old := "on\u3164hold" // a Hangul filler: refused for new text since #1992
	if _, err := db.pool.Exec(ctx, `UPDATE level_settings SET value = to_jsonb($1::text)
		WHERE level_kind = $2 AND level_key = $3 AND setting = $4`, old, string(ref.Kind), rowKey(t, db, ref), string(levels.Label)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockSetting(ctx, ref, alice, levels.Label, levels.Locked, 1, "Locked."); err != nil {
		t.Fatalf("lock with a value saved before: %v", err)
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if e := c.Org.Level.Settings[levels.Label]; e.Value != old || e.Lock != levels.Locked {
		t.Fatalf("after lock: %+v, want %q locked", e, old)
	}
	if _, err := db.SetSetting(ctx, ref, alice, levels.Label, "new\u3164text", 2, "Task label."); err == nil || !strings.Contains(err.Error(), "invisible or control character") {
		t.Fatalf("new text with a hidden character: %v, want refused", err)
	}
	// The lock is still checked: a label has no stricter direction.
	if _, err := db.LockSetting(ctx, ref, alice, levels.Label, levels.Stricter, 2, "Stricter."); err == nil || !strings.Contains(err.Error(), "no stricter direction") {
		t.Fatalf("stricter on the label: %v, want refused", err)
	}
}

// Mergepace's own changes are saved as the server, at a repository only,
// with an audit entry by the server; a person's save still can't claim it.
func TestSaveAsServer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ref := repoRef(appRepo)
	if _, err := db.SaveAsServer(ctx, ref, []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only", Summary: "Mode: Watch only for a new repository."}}); err != nil {
		t.Fatal(err)
	}
	chain, err := db.ReadChain(ctx, appRepo)
	if err != nil || chain.Repo == nil || chain.Repo.Level.Settings[levels.Mode].Value != "watch_only" {
		t.Fatalf("chain = %+v, %v; want mode watch", chain.Repo, err)
	}
	audit, err := db.AuditFor(ctx, ref, 10)
	if err != nil || len(audit) != 1 || !audit[0].By.IsServer() {
		t.Fatalf("audit = %+v, %v; want one entry by the server", audit, err)
	}
	// Versions are checked as for any save.
	if _, err := db.SaveAsServer(ctx, ref, []Change{{Setting: levels.Mode, Op: SetValue, Value: "full"}}); err == nil {
		t.Fatal("a save over a newer version was taken")
	}
	org := levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "100"), Name: "fabrikam"}
	if _, err := db.SaveAsServer(ctx, org, []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only"}}); err == nil {
		t.Fatal("a server-made save at an organization was taken")
	}
	if _, err := db.Save(ctx, ref, ServerWho, []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only", Version: 1}}); err == nil {
		t.Fatal("Save accepted ServerWho")
	}
}

// A lock needs a value at its level (#216): a lock without one is refused,
// a lock that brings its value is one change (one version, one history row),
// and SaveRepo notes the repository's owner and name on its rows.
func TestLockNeedsAValue(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.LockSetting(ctx, orgRef(appRepo), alice, levels.Agents, levels.Locked, 0, "Locked."); !errors.Is(err, ErrLockNeedsValue) || !strings.Contains(err.Error(), "A lock needs a value") {
		t.Fatalf("a lock without a value: %v, want refused", err)
	}
	r := levels.AgentRange{Fewest: 1, Most: 3}
	if _, err := db.Save(ctx, orgRef(appRepo), alice, []Change{{Setting: levels.Agents, Op: SetLock, Lock: levels.Locked, Value: r, Summary: "Locked."}}); err != nil {
		t.Fatal(err)
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if e := c.Org.Level.Settings[levels.Agents]; e.Lock != levels.Locked || e.Value != r || c.Org.Version(levels.Agents) != 1 {
		t.Fatalf("locked with its value: %+v version %d", e, c.Org.Version(levels.Agents))
	}
	if h, err := db.History(ctx, orgRef(appRepo), levels.Agents); err != nil || len(h) != 1 || h[0].ValueBefore != nil || h[0].LockBefore != levels.Open {
		t.Fatalf("history: %+v, %v", h, err)
	}
	if _, err := db.SaveRepo(ctx, webRepo, alice, []Change{{Setting: levels.Agents, Op: SetValue, Value: levels.AgentRange{Fewest: 2, Most: 4}}}); err != nil {
		t.Fatal(err)
	}
	var owner, name string
	if err := db.pool.QueryRow(ctx, `SELECT owner_id, repo_name FROM level_settings WHERE level_kind = 'repo' AND level_key = $1`, RepoKey(webRepo.Host, webRepo.RepoID)).Scan(&owner, &name); err != nil {
		t.Fatal(err)
	}
	if owner != webRepo.OwnerID || name != webRepo.Name {
		t.Errorf("row notes owner %q, name %q; want %q, %q", owner, name, webRepo.OwnerID, webRepo.Name)
	}
	// A save without the repository keeps what the row noted.
	if _, err := db.Save(ctx, levels.Ref{Kind: levels.Repo, ID: RepoKey(webRepo.Host, webRepo.RepoID)}, alice, []Change{{Setting: levels.Agents, Op: SetValue, Value: levels.AgentRange{Fewest: 1, Most: 4}, Version: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT owner_id, repo_name FROM level_settings WHERE level_kind = 'repo' AND level_key = $1`, RepoKey(webRepo.Host, webRepo.RepoID)).Scan(&owner, &name); err != nil {
		t.Fatal(err)
	}
	if owner != webRepo.OwnerID || name != webRepo.Name {
		t.Errorf("after a save without the repository: owner %q, name %q", owner, name)
	}
}
