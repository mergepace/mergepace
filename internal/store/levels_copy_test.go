package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/levels"
)

// The copy writes a repository's settings at its level as the server, with
// history and audit, and marks it copied in the same transaction; copying it
// again writes nothing. A setting already stored with the same value (a copy
// cut off before) is left as it is, one with another value is written over.
func TestCopyRepoLevel(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ref := repoRef(appRepo)
	lvl := levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{
		levels.Label:        {Value: "ready", Lock: levels.Open},
		levels.ClaimMinutes: {Value: 90, Lock: levels.Open},
		levels.Agents:       {Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Open},
	}}
	// Left by an earlier copy cut off halfway (or anything else): the same
	// label, another number of agents.
	if _, err := db.pool.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES
		('repo', $1, 'label', '"ready"', 1), ('repo', $1, 'agents', '{"fewest":1,"most":2}', 1)`, ref.ID); err != nil {
		t.Fatal(err)
	}
	before, _ := db.SettingsVersion(ctx)
	n, copied, err := db.CopyRepoLevel(ctx, "FABRIKAM/App", appRepo, "organization", lvl)
	if err != nil || !copied || n != 2 {
		t.Fatalf("copy = %d, %v, %v; want 2 written", n, copied, err)
	}
	if v, _ := db.SettingsVersion(ctx); v != before+1 {
		t.Errorf("settings version = %d, want %d (bumped once)", v, before+1)
	}
	chain, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if got := chain.Repo.Level.Settings; !reflect.DeepEqual(got, lvl.Settings) {
		t.Errorf("stored %+v, want %+v", got, lvl.Settings)
	}
	if v := chain.Repo.Version(levels.Label); v != 1 {
		t.Errorf("label version = %d, want 1 (the same value is left as it is)", v)
	}
	if v := chain.Repo.Version(levels.Agents); v != 2 {
		t.Errorf("agents version = %d, want 2", v)
	}
	h, err := db.History(ctx, ref, levels.ClaimMinutes)
	if err != nil || len(h) != 1 || !h[0].By.IsServer() || h[0].Summary != levels.CopySummary {
		t.Errorf("history = %+v, %v; want one entry by the server", h, err)
	}
	audit, err := db.AuditFor(ctx, ref, 10)
	if err != nil || len(audit) != 2 || !audit[0].By.IsServer() {
		t.Errorf("audit = %+v, %v; want two entries by the server", audit, err)
	}
	var login, kind string
	if err := db.pool.QueryRow(ctx, `SELECT owner_login, kind FROM host_owners WHERE host = $1 AND owner_id = $2`, appRepo.Host, appRepo.OwnerID).Scan(&login, &kind); err != nil || login != "fabrikam" || kind != "organization" {
		t.Errorf("org row = %q %q, %v", login, kind, err)
	}
	progress, err := db.LevelsCopyProgress(ctx)
	if err != nil || !progress["fabrikam/app"].Copied {
		t.Fatalf("progress = %+v, %v; want fabrikam/app copied", progress, err)
	}
	// Again (another start, or a level changed since): nothing written.
	lvl.Settings[levels.Label] = levels.Entry{Value: "other"}
	if n, copied, err := db.CopyRepoLevel(ctx, "fabrikam/app", appRepo, "organization", lvl); err != nil || copied || n != 0 {
		t.Fatalf("copy again = %d, %v, %v; want nothing", n, copied, err)
	}
	if chain, _ := db.ReadChain(ctx, appRepo); chain.Repo.Level.Settings[levels.Label].Value != "ready" {
		t.Errorf("label = %v after copying again, want ready", chain.Repo.Level.Settings[levels.Label].Value)
	}
}

// The copy refuses what doesn't fit, writing nothing.
func TestCopyRepoLevelRefuses(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	good := levels.Level{Ref: repoRef(appRepo), Settings: map[levels.Setting]levels.Entry{levels.Label: {Value: "ready"}}}
	for name, x := range map[string]struct {
		name, kind string
		repo       Repository
		lvl        levels.Level
	}{
		"no name":         {"", "account", appRepo, good},
		"no repo ID":      {"fabrikam/app", "account", Repository{Host: "github.com", OwnerID: "100", Name: "fabrikam/app"}, good},
		"unknown kind":    {"fabrikam/app", "bot", appRepo, good},
		"another level":   {"fabrikam/app", "account", webRepo, good},
		"unknown setting": {"fabrikam/app", "account", appRepo, levels.Level{Ref: good.Ref, Settings: map[levels.Setting]levels.Entry{"colour": {Value: "red"}}}},
		"wrong type":      {"fabrikam/app", "account", appRepo, levels.Level{Ref: good.Ref, Settings: map[levels.Setting]levels.Entry{levels.Label: {Value: 3}}}},
		"locked":          {"fabrikam/app", "account", appRepo, levels.Level{Ref: good.Ref, Settings: map[levels.Setting]levels.Entry{levels.Label: {Value: "x", Lock: levels.Locked}}}},
	} {
		if _, _, err := db.CopyRepoLevel(ctx, x.name, x.repo, x.kind, x.lvl); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if p, _ := db.LevelsCopyProgress(ctx); len(p) != 0 {
		t.Errorf("progress = %+v, want none", p)
	}
}

// A repository is given up at its 10th failed try, once, with an audit
// entry; a copied one isn't counted.
func TestLevelsCopyFailed(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i := 1; i <= 11; i++ {
		tries, gaveUp, err := db.LevelsCopyFailed(ctx, "fabrikam/gone", "", "the code host can't find it", 10)
		if err != nil {
			t.Fatal(err)
		}
		if want := min(i, 10); tries != want || gaveUp != (i == 10) {
			t.Fatalf("try %d: tries %d, gave up %v", i, tries, gaveUp)
		}
	}
	p, err := db.LevelsCopyProgress(ctx)
	if err != nil || !p["fabrikam/gone"].GivenUp || p["fabrikam/gone"].LastError != "the code host can't find it" {
		t.Fatalf("progress = %+v, %v", p, err)
	}
	audit, err := db.AuditFor(ctx, levels.Ref{Kind: levels.Repo}, 10)
	if err != nil || len(audit) != 1 || audit[0].What != "settings copy given up" || audit[0].Level.Name != "fabrikam/gone" || !audit[0].By.IsServer() {
		t.Fatalf("audit = %+v, %v; want one give-up entry", audit, err)
	}
	if _, copied, err := db.CopyRepoLevel(ctx, "fabrikam/app", appRepo, "account", levels.Level{Ref: repoRef(appRepo)}); err != nil || !copied {
		t.Fatalf("copy = %v, %v", copied, err)
	}
	if tries, gaveUp, err := db.LevelsCopyFailed(ctx, "fabrikam/app", "", "x", 1); err != nil || tries != 0 || gaveUp {
		t.Fatalf("failed try after the copy = %d, %v, %v; want not counted", tries, gaveUp, err)
	}
	if _, _, err := db.LevelsCopyFailed(ctx, "", "", "x", 10); err == nil {
		t.Fatal("no error without a name")
	}
	// A row that knows its repository's ID: the entry is that
	// repository's, so its audit lists it.
	ref := levels.Ref{Kind: levels.Repo, ID: RepoKey("github.com", "77")}
	if _, gaveUp, err := db.LevelsCopyFailed(ctx, "fabrikam/locked", ref.ID, "the code host refused to read it (403)", 1); err != nil || !gaveUp {
		t.Fatalf("give up fabrikam/locked = %v, %v", gaveUp, err)
	}
	if audit, err := db.AuditFor(ctx, ref, 10); err != nil || len(audit) != 1 || audit[0].What != "settings copy given up" || audit[0].Level.Name != "fabrikam/locked" {
		t.Fatalf("repository's audit = %+v, %v; want its give-up entry", audit, err)
	}
}

// The copy's end is written once.
func TestMarkLevelsCopied(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if done, err := db.LevelsCopied(ctx); err != nil || done {
		t.Fatalf("copied = %v, %v before the copy", done, err)
	}
	if first, err := db.MarkLevelsCopied(ctx, 3, "v1"); err != nil || !first {
		t.Fatalf("mark = %v, %v", first, err)
	}
	if first, err := db.MarkLevelsCopied(ctx, 9, "v2"); err != nil || first {
		t.Fatalf("mark again = %v, %v; want kept", first, err)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT rows_copied FROM levels_migration`).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("rows copied = %d, %v", rows, err)
	}
	if done, err := db.LevelsCopied(ctx); err != nil || !done {
		t.Fatalf("copied = %v, %v after the copy", done, err)
	}
}

// A repository is settled once the copy moved it or gave it up; one the
// copy hasn't reached (or has no saved row) isn't.
func TestRepoLevelSettled(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	settled := func(name string) bool {
		t.Helper()
		ok, err := db.RepoLevelSettled(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if settled("fabrikam/app") {
		t.Fatal("settled before the copy")
	}
	if _, _, err := db.LevelsCopyFailed(ctx, "fabrikam/app", "", "x", 10); err != nil {
		t.Fatal(err)
	}
	if settled("fabrikam/app") {
		t.Fatal("settled after one failed try")
	}
	if _, copied, err := db.CopyRepoLevel(ctx, "fabrikam/app", appRepo, "account", levels.Level{Ref: repoRef(appRepo)}); err != nil || !copied {
		t.Fatalf("copy = %v, %v", copied, err)
	}
	if !settled("FABRIKAM/App") {
		t.Fatal("not settled after the copy")
	}
	if _, _, err := db.LevelsCopyFailed(ctx, "fabrikam/gone", "", "x", 1); err != nil {
		t.Fatal(err)
	}
	if !settled("fabrikam/gone") {
		t.Fatal("not settled once given up")
	}
}

// Settings waiting for a repository's level are kept until removed at the
// seq they were read at: a second add merges (the caller's merge), moves
// the seq and the settings version, and two adds at once both land.
func TestLevelPending(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	stricter := func(was, add LevelPending) LevelPending {
		out := add
		if was.Mode != "" {
			out.Mode = was.Mode // the test's "stricter": the first mode stays
		}
		if was.Agents {
			out.Agents, out.Fewest, out.Most = true, min(was.Fewest, add.Fewest, out.Fewest), min(was.Most, add.Most, out.Most)
			if !add.Agents {
				out.Fewest, out.Most = was.Fewest, was.Most
			}
		}
		return out
	}
	for name, bad := range map[string]LevelPending{
		"no name":       {Mode: "watch", By: alice},
		"nothing":       {Repo: "fabrikam/app", By: alice},
		"no one":        {Repo: "fabrikam/app", Mode: "watch"},
		"agents upside": {Repo: "fabrikam/app", Agents: true, Fewest: 3, Most: 1, By: alice},
	} {
		if _, _, err := db.AddLevelPending(ctx, bad, stricter); err == nil {
			t.Errorf("%s: kept", name)
		}
	}
	v0, _ := db.SettingsVersion(ctx)
	first, added, err := db.AddLevelPending(ctx, LevelPending{Repo: "Fabrikam/App", Mode: "watch", By: ServerWho}, stricter)
	if err != nil || !added || first.Seq == 0 || first.Repo != "fabrikam/app" {
		t.Fatalf("first: %+v %v %v", first, added, err)
	}
	if v, _ := db.SettingsVersion(ctx); v <= v0 {
		t.Fatalf("settings version %d, want past %d", v, v0)
	}
	second, added, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/app", Mode: "full", Agents: true, Fewest: 1, Most: 2, By: alice}, stricter)
	if err != nil || added || second.Seq <= first.Seq || second.Mode != "watch" || !second.Agents || second.Most != 2 || second.By != alice {
		t.Fatalf("second: %+v %v %v", second, added, err)
	}
	if got, ok, err := db.LevelPendingFor(ctx, "FABRIKAM/app"); err != nil || !ok || got != second {
		t.Fatalf("read back: %+v %v %v, want %+v", got, ok, err, second)
	}
	if list, more, err := db.LevelsPending(ctx); err != nil || more || len(list) != 1 || list[0] != second {
		t.Fatalf("list: %+v %v %v", list, more, err)
	}
	if gone, err := db.DropLevelPending(ctx, "fabrikam/app", first.Seq); err != nil || gone {
		t.Fatalf("removed at an older seq: %v %v", gone, err)
	}
	if gone, err := db.DropLevelPending(ctx, "fabrikam/app", second.Seq); err != nil || !gone {
		t.Fatalf("not removed at its seq: %v %v", gone, err)
	}
	if _, ok, err := db.LevelPendingFor(ctx, "fabrikam/app"); err != nil || ok {
		t.Fatalf("still there: %v %v", ok, err)
	}
	// Two adds for a repository with nothing waiting, at once: both land.
	var wg sync.WaitGroup
	for _, p := range []LevelPending{
		{Repo: "fabrikam/web", Mode: "watch", By: alice},
		{Repo: "fabrikam/web", Agents: true, Fewest: 1, Most: 1, By: bob},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := db.AddLevelPending(ctx, p, stricter); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got, ok, err := db.LevelPendingFor(ctx, "fabrikam/web"); err != nil || !ok || got.Mode != "watch" || !got.Agents || got.Most != 1 {
		t.Fatalf("after two adds at once: %+v %v %v, want both", got, ok, err)
	}
}

// Past MaxLevelPending rows, the list says it is cut short; a batch reads
// on from a name; a failed save's add is taken back only while the row is
// still its own; and a row whose repository is gone (no saved row, not
// changed for a while) is removed, never one that has its saved row
// (#2858).
func TestLevelPendingPastTheCapAndTidy(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO level_pending (repo, mode, by_id, by_login, seq)
		SELECT 'many/r' || lpad(i::text, 5, '0'), 'watch', '', 'mergepace', nextval('level_pending_seq') FROM generate_series(1, $1) i`, MaxLevelPending+1); err != nil {
		t.Fatal(err)
	}
	list, more, err := db.LevelsPending(ctx)
	if err != nil || !more || len(list) != MaxLevelPending || list[0].Repo != "many/r00001" {
		t.Fatalf("list past the cap: %d rows, more %v, %v", len(list), more, err)
	}
	batch, err := db.LevelsPendingAfter(ctx, "many/r00002", 2)
	if err != nil || len(batch) != 2 || batch[0].Repo != "many/r00003" || batch[1].Repo != "many/r00004" {
		t.Fatalf("batch: %+v %v", batch, err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_pending`); err != nil {
		t.Fatal(err)
	}

	alice := Who{ID: "1", Login: "alice"}
	stricter := func(was, add LevelPending) LevelPending {
		out := add
		out.Mode = was.Mode
		return out
	}
	first, _, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/app", Mode: "watch", By: ServerWho}, stricter)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/app", Mode: "full", Agents: true, Fewest: 1, Most: 1, By: alice}, stricter)
	if err != nil {
		t.Fatal(err)
	}
	if _, put, err := db.RestoreLevelPending(ctx, first, first.Seq); err != nil || put {
		t.Fatalf("put back over a newer add: %v %v", put, err)
	}
	v0, _ := db.SettingsVersion(ctx)
	back, put, err := db.RestoreLevelPending(ctx, first, second.Seq)
	if err != nil || !put || back.Seq <= second.Seq || back.Mode != "watch" || back.Agents || back.By != ServerWho {
		t.Fatalf("put back: %+v %v %v", back, put, err)
	}
	if v, _ := db.SettingsVersion(ctx); v <= v0 {
		t.Fatalf("settings version %d, want past %d", v, v0)
	}
	if got, _, _ := db.LevelPendingFor(ctx, "fabrikam/app"); got != back {
		t.Fatalf("read back: %+v, want %+v", got, back)
	}

	// fabrikam/app has no saved row; fabrikam/web has one.
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at) VALUES ('fabrikam/web', '{"repo":"fabrikam/web"}', now())`); err != nil {
		t.Fatal(err)
	}
	web, _, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/web", Mode: "watch", By: ServerWho}, stricter)
	if err != nil {
		t.Fatal(err)
	}
	if gone, err := db.DropLevelPendingGone(ctx, "fabrikam/app", back.Seq, time.Now().Add(-time.Hour)); err != nil || gone {
		t.Fatalf("removed a row changed just now: %v %v", gone, err)
	}
	later := time.Now().Add(time.Hour)
	if gone, err := db.DropLevelPendingGone(ctx, "fabrikam/app", second.Seq, later); err != nil || gone {
		t.Fatalf("removed at an older seq: %v %v", gone, err)
	}
	if gone, err := db.DropLevelPendingGone(ctx, "fabrikam/web", web.Seq, later); err != nil || gone {
		t.Fatalf("removed a row whose repository has its saved row: %v %v", gone, err)
	}
	if gone, err := db.DropLevelPendingGone(ctx, "fabrikam/app", back.Seq, later); err != nil || !gone {
		t.Fatalf("not removed once its repository is gone: %v %v", gone, err)
	}
}

// A given-up row is read with its repository's chain (by the repository's
// ID, or by name when it has none) until a later copy moves it: that copy
// clears "given up", with an audit entry, and keeps a value set at the
// level meanwhile (#2838).
func TestGivenUpRowKeptUntilCopied(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('fabrikam/app', '{"repo":"fabrikam/app","label":"strict","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '200'),
		('fabrikam/web', '{"repo":"fabrikam/web","label":"ready","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), '', ''),
		('fabrikam/bad', '{"repo":"fabrikam/bad","colour":"red"}', now(), 'github.com', '202')`); err != nil {
		t.Fatal(err)
	}
	badRepo := Repository{Host: "github.com", OwnerID: "100", RepoID: "202", OwnerLogin: "fabrikam", Name: "fabrikam/bad"}
	// Not given up yet: nothing kept.
	if c, err := db.ReadChain(ctx, appRepo); err != nil || c.Kept != nil {
		t.Fatalf("chain before giving up = %+v, %v; want nothing kept", c.Kept, err)
	}
	for _, name := range []string{"fabrikam/app", "fabrikam/web", "fabrikam/bad"} {
		if _, gaveUp, err := db.LevelsCopyFailed(ctx, name, "", "x", 1); err != nil || !gaveUp {
			t.Fatalf("give up %s = %v, %v", name, gaveUp, err)
		}
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil || c.Kept == nil || c.Kept.Unreadable || c.Kept.Name != "fabrikam/app" || c.Kept.Settings.Label != "strict" || c.Kept.Settings.RepoID != "200" {
		t.Fatalf("kept = %+v, %v; want fabrikam/app's row", c.Kept, err)
	}
	// Renamed: the row is found by the repository's ID.
	renamed := appRepo
	renamed.Name = "fabrikam/app2"
	if c, err := db.ReadChain(ctx, renamed); err != nil || c.Kept == nil || c.Kept.Name != "fabrikam/app" {
		t.Fatalf("kept after a rename = %+v, %v", c.Kept, err)
	}
	// No ID saved: found by name, without one.
	if c, err := db.ReadChain(ctx, webRepo); err != nil || c.Kept == nil || c.Kept.Name != "fabrikam/web" || c.Kept.Settings.RepoID != "" {
		t.Fatalf("kept by name = %+v, %v", c.Kept, err)
	}
	// Can't be read: kept as unreadable, never as none.
	if c, err := db.ReadChain(ctx, badRepo); err != nil || c.Kept == nil || !c.Kept.Unreadable {
		t.Fatalf("kept unreadable = %+v, %v", c.Kept, err)
	}

	// A value set at the level meanwhile is kept by the later copy.
	ref := repoRef(appRepo)
	if _, err := db.SaveAsServer(ctx, ref, []Change{{Setting: levels.ClaimMinutes, Value: 30}}); err != nil {
		t.Fatal(err)
	}
	before, err := db.SettingsVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lvl := levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{
		levels.Label:        {Value: "strict"},
		levels.ClaimMinutes: {Value: 90},
	}}
	written, copied, err := db.CopyRepoLevel(ctx, "fabrikam/app", appRepo, "account", lvl)
	if err != nil || !copied || written != 1 {
		t.Fatalf("copy of a given-up row = %d, %v, %v; want copied, one setting", written, copied, err)
	}
	if p, _ := db.LevelsCopyProgress(ctx); !p["fabrikam/app"].Copied || p["fabrikam/app"].GivenUp {
		t.Fatalf("progress = %+v; want copied, no longer given up", p["fabrikam/app"])
	}
	c, err = db.ReadChain(ctx, appRepo)
	if err != nil || c.Kept != nil || c.SettingsVersion <= before {
		t.Fatalf("chain after the copy = kept %+v, version %d (was %d), %v", c.Kept, c.SettingsVersion, before, err)
	}
	if got := c.Repo.Level.Settings; got[levels.Label].Value != "strict" || got[levels.ClaimMinutes].Value != 30 {
		t.Fatalf("level after the copy = %+v; want the row's label and the level's claim minutes", got)
	}
	audit, err := db.AuditFor(ctx, ref, 10)
	if err != nil || len(audit) == 0 || audit[0].What != "settings copy done" {
		t.Fatalf("audit = %+v, %v; want the copy done entry first", audit, err)
	}
}

// A given-up row follows its repository through a rename (RenameRepo moves
// the row, not the try): it is still kept, and still listed to try again,
// under its new name; a repository saved later under the old name isn't
// taken for it. A try given up before tries were linked to IDs is linked
// at the next start (LinkGivenUp); one whose row was renamed away before
// that can't be told apart and keeps nothing for a later row under its
// name (#2838).
func TestGivenUpRowFollowsRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('fabrikam/app', '{"repo":"fabrikam/app","label":"strict","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '200'),
		('fabrikam/web', '{"repo":"fabrikam/web","label":"web","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '201'),
		('fabrikam/old', '{"repo":"fabrikam/old","label":"old","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '202')`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fabrikam/app", "fabrikam/web", "fabrikam/old"} {
		if _, gaveUp, err := db.LevelsCopyFailed(ctx, name, "", "x", 1); err != nil || !gaveUp {
			t.Fatalf("give up %s = %v, %v", name, gaveUp, err)
		}
	}
	// fabrikam/web and fabrikam/old were given up before tries were linked.
	if _, err := db.pool.Exec(ctx, `UPDATE levels_copy_tries SET host = '', repo_id = '' WHERE repo IN ('fabrikam/web', 'fabrikam/old')`); err != nil {
		t.Fatal(err)
	}
	rename := func(id, to string) {
		t.Helper()
		if _, err := db.RenameRepo(ctx, "github.com", id, to); err != nil {
			t.Fatal(err)
		}
	}
	// fabrikam/old is renamed before it is linked: its try is lost.
	rename("202", "fabrikam/older")
	if err := db.LinkGivenUp(ctx); err != nil {
		t.Fatal(err)
	}
	rename("200", "fabrikam/app2")
	rename("201", "fabrikam/web2")

	for _, r := range []Repository{
		{Host: "github.com", OwnerID: "100", RepoID: "200", OwnerLogin: "fabrikam", Name: "fabrikam/app2"},
		{Host: "github.com", OwnerID: "100", RepoID: "201", OwnerLogin: "fabrikam", Name: "fabrikam/web2"},
	} {
		c, err := db.ReadChain(ctx, r)
		if err != nil || c.Kept == nil || c.Kept.Name != r.Name || c.Kept.Settings.RepoID != r.RepoID {
			t.Fatalf("%s after a rename: kept %+v, %v; want its given-up row", r.Name, c.Kept, err)
		}
	}
	got, err := db.GivenUpRows(ctx)
	if err != nil || len(got) != 2 || got["fabrikam/app"] != "fabrikam/app2" || got["fabrikam/web"] != "fabrikam/web2" {
		t.Fatalf("given-up rows = %v, %v; want fabrikam/app and fabrikam/web under their new names", got, err)
	}

	// Other repositories saved later under the old names aren't kept.
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('fabrikam/app', '{"repo":"fabrikam/app","label":"new"}', now(), 'github.com', '300'),
		('fabrikam/old', '{"repo":"fabrikam/old","label":"new"}', now(), '', '')`); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Repository{
		{Host: "github.com", OwnerID: "100", RepoID: "300", OwnerLogin: "fabrikam", Name: "fabrikam/app"},
		{Host: "github.com", OwnerID: "100", RepoID: "301", OwnerLogin: "fabrikam", Name: "fabrikam/old"},
	} {
		if c, err := db.ReadChain(ctx, r); err != nil || c.Kept != nil {
			t.Fatalf("%s saved later: kept %+v, %v; want nothing kept", r.Name, c.Kept, err)
		}
	}
}

// A stricter save waiting for a repository's level follows the repository
// when it is renamed (#2872): found under the new name, with the old name
// no longer resolving; of two waiting, the newer is kept.
func TestLevelPendingFollowsRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('fabrikam/app', '{"repo":"fabrikam/app","label":"a","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '200'),
		('fabrikam/web', '{"repo":"fabrikam/web","label":"w","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '201')`); err != nil {
		t.Fatal(err)
	}
	keep := func(was, add LevelPending) LevelPending { return add }
	if _, _, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/app", Mode: "watch", By: alice}, keep); err != nil {
		t.Fatal(err)
	}
	// A newer row already waits under the web repository's new name.
	if _, _, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/web", Mode: "watch", By: alice}, keep); err != nil {
		t.Fatal(err)
	}
	newer, _, err := db.AddLevelPending(ctx, LevelPending{Repo: "fabrikam/web2", Mode: "full", By: ServerWho}, keep)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.RenameRepo(ctx, "github.com", "200", "fabrikam/app2"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.LevelPendingFor(ctx, "fabrikam/app"); err != nil || ok {
		t.Fatalf("old name still has a waiting row: %v, %v", ok, err)
	}
	p, ok, err := db.LevelPendingFor(ctx, "fabrikam/app2")
	if err != nil || !ok || p.Mode != "watch" || p.By.ID != alice.ID {
		t.Fatalf("waiting row under the new name = %+v, %v, %v", p, ok, err)
	}

	if _, err := db.RenameRepo(ctx, "github.com", "201", "fabrikam/web2"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.LevelPendingFor(ctx, "fabrikam/web"); ok {
		t.Fatal("old name still has a waiting row")
	}
	p, ok, err = db.LevelPendingFor(ctx, "fabrikam/web2")
	if err != nil || !ok || p.Seq != newer.Seq || p.Mode != "full" {
		t.Fatalf("the newer waiting row isn't kept: %+v, %v, %v", p, ok, err)
	}
}

// pendingRechecks lists the queued rechecks as "kind key name@version".
func pendingRechecks(t *testing.T, db *DB) []string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `SELECT level_kind || ' ' || level_key || ' ' || name || '@' || version FROM level_rechecks ORDER BY level_kind, level_key`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Every change that can change merge decisions queues its recheck in its
// own transaction, and the saving copy is told at once: a repository's,
// an organization's, each of a renamed project's repositories, a
// repository moved in or out, and a deleted project's repositories.
func TestSavesQueueRechecks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	var kicks atomicCount
	db.OnRechecks(kicks.add)
	clear := func() {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks`); err != nil {
			t.Fatal(err)
		}
	}
	want := func(name string, kicked int, rows ...string) {
		t.Helper()
		if got := pendingRechecks(t, db); !(len(got) == 0 && len(rows) == 0) && !reflect.DeepEqual(got, rows) {
			t.Errorf("%s: queued %q, want %q", name, got, rows)
		}
		if n := kicks.take(); n != kicked {
			t.Errorf("%s: %d kicks, want %d", name, n, kicked)
		}
		clear()
	}
	app, web := "repo github.com:200 fabrikam/app", "repo github.com:201 fabrikam/web"

	v, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.RiskyFiles, []string{"**/billing/**"}, 0, "Risky files: 1 pattern.")
	if err != nil {
		t.Fatal(err)
	}
	want("repository", 1, fmt.Sprintf("%s@%d", app, v))

	// The same value again changes nothing: nothing to recheck.
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.RiskyFiles, []string{"**/billing/**"}, 1, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	want("unchanged", 0)

	// What no merge decision reads queues nothing.
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "ready", 0, "Task label: ready."); err != nil {
		t.Fatal(err)
	}
	want("task label", 0)

	v, err = db.SetSetting(ctx, orgRef(appRepo), alice, levels.RiskyFiles, []string{"**/auth/**"}, 0, "Risky files: 1 pattern.")
	if err != nil {
		t.Fatal(err)
	}
	want("organization", 1, fmt.Sprintf("org github.com:100 fabrikam@%d", v))

	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	want("a project made, empty", 0)
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	v, _ = db.SettingsVersion(ctx)
	want("repository moved in", 1, fmt.Sprintf("%s@%d", app, v))
	if err := db.AddRepo(ctx, p.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	clear()
	kicks.take()

	// A project holds no settings since projects became groups (#326):
	// its lock is refused, and nothing is queued.
	if _, err := db.Save(ctx, p.Ref(), alice, []Change{{Setting: levels.RiskyFiles, Op: SetLock, Lock: levels.Locked, Value: []string{"**/x/**"}, Summary: "Locked."}}); !errors.Is(err, ErrProjectNoSettings) {
		t.Fatalf("project lock: %v, want refused", err)
	}
	want("project lock refused", 0)

	// Renamed, each of its repositories is checked again: rules copied
	// from it are named after it (#327).
	if err := db.RenameProject(ctx, p.ID, "Phone app", alice); err != nil {
		t.Fatal(err)
	}
	v, _ = db.SettingsVersion(ctx)
	want("project renamed", 1, fmt.Sprintf("%s@%d", app, v), fmt.Sprintf("%s@%d", web, v))

	if _, err := db.RemoveRepo(ctx, p.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	v, _ = db.SettingsVersion(ctx)
	want("repository moved out", 1, fmt.Sprintf("%s@%d", web, v))

	if err := db.DeleteProject(ctx, p.ID, alice); err != nil {
		t.Fatal(err)
	}
	v, _ = db.SettingsVersion(ctx)
	want("project deleted", 1, fmt.Sprintf("%s@%d", app, v))

	// A save refused (an older version) queues nothing.
	if _, err := db.SetSetting(ctx, repoRef(appRepo), bob, levels.RiskyFiles, []string{"late/**"}, 0, "Risky files: late."); err == nil {
		t.Fatal("a save at an older version was taken")
	}
	want("refused", 0)
}

// atomicCount counts kicks.
type atomicCount struct {
	mu sync.Mutex
	n  int
}

// The saving copy takes its rechecks at once; another copy only after the
// grace, and nobody takes one taken until its lease ends. Done removes it
// unless a newer change queued it again, which stays, free to take. It
// outlives a restart: a new handle on the database takes what is left.
func TestTakeRechecks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.RiskyFiles, []string{"**/billing/**"}, 0, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	if got, err := db.TakeRechecks(ctx, levels.RecheckGrace, 10); err != nil || len(got) != 0 {
		t.Fatalf("another copy before the grace: %v, %v; want none", got, err)
	}
	got, err := db.TakeRechecks(ctx, 0, 10)
	if err != nil || len(got) != 1 || got[0].Kind != levels.Repo || got[0].Name != "fabrikam/app" || got[0].Key != "github.com:200" || got[0].Version != 1 {
		t.Fatalf("the saving copy: %+v, %v", got, err)
	}
	taken := got[0]
	if again, err := db.TakeRechecks(ctx, 0, 10); err != nil || len(again) != 0 {
		t.Fatalf("taken again within its lease: %v, %v", again, err)
	}

	// Renewed while this copy is on it: still taken after its first lease.
	if _, err := db.pool.Exec(ctx, `UPDATE level_rechecks SET taken_until = now() + interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if err := db.RenewRechecks(ctx, []levels.Recheck{taken}); err != nil {
		t.Fatal(err)
	}
	var left float64
	if err := db.pool.QueryRow(ctx, `SELECT extract(epoch FROM taken_until - now()) FROM level_rechecks`).Scan(&left); err != nil || left < levels.RecheckLease.Seconds()-60 {
		t.Fatalf("after renewing: %v s left, %v; want about a lease", left, err)
	}

	// A newer change while it is being done: Done keeps it, free again.
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.RiskyFiles, []string{"**/later/**"}, 1, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	if err := db.RecheckDone(ctx, taken); err != nil {
		t.Fatal(err)
	}
	if got := pendingRechecks(t, db); len(got) != 1 || got[0] != "repo github.com:200 fabrikam/app@2" {
		t.Fatalf("after Done of the older one: %v", got)
	}
	// Renewing the older one doesn't take the newer one, free to be taken.
	if err := db.RenewRechecks(ctx, []levels.Recheck{taken}); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := db.pool.QueryRow(ctx, `SELECT taken_until IS NULL FROM level_rechecks`).Scan(&free); err != nil || !free {
		t.Fatalf("renewing an older version took the newer one: free %v, %v", free, err)
	}

	// A restart: a new handle takes what was left once its lease ends.
	if got, err := db.TakeRechecks(ctx, 0, 10); err != nil || len(got) != 1 {
		t.Fatalf("take the newer one: %v, %v", got, err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE level_rechecks SET taken_until = now() - interval '1 second', queued_at = now() - interval '2 minutes'`); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(ctx, db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	got, err = restarted.TakeRechecks(ctx, levels.RecheckGrace, 10)
	if err != nil || len(got) != 1 || got[0].Version != 2 {
		t.Fatalf("after a restart: %+v, %v", got, err)
	}
	if err := restarted.RecheckDone(ctx, got[0]); err != nil {
		t.Fatal(err)
	}
	if got := pendingRechecks(t, db); len(got) != 0 {
		t.Fatalf("after Done: %v", got)
	}

	// One copy at a time holds a repository's recheck lock.
	l, ok, err := db.TryRecheckLock(ctx, "fabrikam/app")
	if err != nil || !ok {
		t.Fatalf("recheck lock: %v, %v", ok, err)
	}
	if _, ok, _ := restarted.TryRecheckLock(ctx, "FABRIKAM/App"); ok {
		t.Fatal("two copies hold one repository's recheck lock")
	}
	l.Unlock()
	l2, ok, err := restarted.TryRecheckLock(ctx, "fabrikam/app")
	if err != nil || !ok {
		t.Fatalf("after the first let go: %v, %v", ok, err)
	}
	l2.Unlock()
}
