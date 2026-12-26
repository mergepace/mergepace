package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
)

// workspaceSettingsMigration is migration 0216's file name.
const workspaceSettingsMigration = "migrations/0216_workspace_settings_levels.sql"

// laterReferenceMigrations are the migrations that add the columns
// today's references code reads and writes: the must-read ones (#1226) and
// each reference's last good read (#1364).
var laterReferenceMigrations = []string{"migrations/0224_must_read.sql", "migrations/0226_reference_last_good.sql"}

// The fixed data of the settings move (#326): the workspace FABRIKAM with
// the code accounts fabrikam (github.com:100) and beta (github.com:101),
// sharing one set of workspace values (a locked label "org-ready" is
// overridden below, see each test); project Mobile app under fabrikam with
// fabrikam/app and fabrikam/web. The project sets:
//
//	label            "mobile", open
//	agents           1 to 3, only stricter
//	merges per hour  2, locked
//	rules for agents a principle (project:p1) naming its one reference, locked
//	references       the style guide (saved, with its pin)
//	starting paused  on (its pause open since it was saved)
//
// fabrikam/app sets its own label "app", agents 2 to 3, and ten references
// and two rules of its own (its settings row); fabrikam/web sets nothing.
type settingsFixture struct {
	project Project
	style   agentrules.Reference
	rule    agentrules.Block
	own     []agentrules.Reference
	// values are the project's values and locks as seeded (each value as
	// the store reads it back), for the chain before the move.
	values map[levels.Setting]levels.Entry
}

func seedProjectSettings(t *testing.T, db *DB) settingsFixture {
	t.Helper()
	ctx := context.Background()
	testLinkedOrg(t, db, "FABRIKAM", 100, "fabrikam", "beta")
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Repository{appRepo, webRepo} {
		if err := db.AddRepo(ctx, p.ID, r, alice); err != nil {
			t.Fatal(err)
		}
	}
	f := settingsFixture{project: p, values: map[levels.Setting]levels.Entry{}, style: agentrules.Reference{Source: "web", Address: "https://example.com/style", Title: "Style guide"}}
	f.rule = agentrules.Block{Title: "Follow the style guide", Text: "Code follows the style guide.",
		Principle: agentrules.Principle{ID: "p1", CheckedBy: "reviewer", References: []string{f.style.Ref()}}}
	for _, c := range []struct {
		s     levels.Setting
		value any
		lock  levels.Lock
	}{
		{levels.Label, "mobile", ""},
		{levels.Agents, levels.AgentRange{Fewest: 1, Most: 3}, levels.Stricter},
		{levels.MaxPerHour, 2, levels.Locked},
		{levels.AgentRules, []agentrules.Block{f.rule}, levels.Locked},
		{levels.References, []agentrules.Reference{f.style}, ""},
		{levels.StartsPaused, true, ""},
	} {
		if _, err := beforeTheMove(ctx, db, p.Ref(), alice, c.s, c.value, false, c.lock, "Set before the move."); err != nil {
			t.Fatal(err)
		}
		f.values[c.s] = levels.Entry{Value: seededValue(t, c.s, c.value), Lock: cmp.Or(c.lock, levels.Open)}
	}
	// SaveReferences and References are today's: they use the columns of
	// later migrations, so those run first (all IF NOT EXISTS: running
	// them again later changes nothing).
	for _, name := range laterReferenceMigrations {
		sql, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SaveReferences(ctx, RefLevelProject, RefAt("fabrikam", p.ID), []agentrules.Reference{f.style}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Change{
		{Setting: levels.Label, Op: SetValue, Value: "app"},
		{Setting: levels.Agents, Op: SetValue, Value: levels.AgentRange{Fewest: 2, Most: 3}},
	} {
		if _, err := db.SaveRepo(ctx, appRepo, alice, []Change{c}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		f.own = append(f.own, agentrules.Reference{Source: "web", Address: fmt.Sprintf("https://example.com/own/%d", i), Title: fmt.Sprintf("Own %d", i)})
	}
	putRules(t, db, appRepo, []agentrules.Block{{Title: "Small PRs", Text: "Keep them small."}, {Title: "Tests", Text: "Add tests."}}, f.own)
	return f
}

// before is the chain fabrikam/app or fabrikam/web resolved as it was
// before the move: c's organization, and the repository's own values (read
// after the move) under the project's values and locks as the fixture
// seeded them, not as the migration wrote them. A chain has no project
// level any more (#327), so the seeded values sit where the move puts
// them, set by the workspace on the repository and named after the
// project: comparing the two proves the copied values and locks are the
// project's.
func (f settingsFixture) before(c StoredChain) levels.Chain {
	repo := levels.Level{Ref: c.Repo.Level.Ref, Settings: map[levels.Setting]levels.Entry{}}
	for s, e := range c.Repo.Level.Settings {
		e.Workspace = nil
		if e.IsSet() {
			repo.Settings[s] = e
		}
	}
	from := f.project.Ref()
	for s, v := range f.values {
		e := repo.Settings[s]
		e.Workspace = &levels.FromWorkspace{SetBy: levels.SetByWorkspace, Value: v.Value, Lock: v.Lock, CopiedFrom: &from}
		repo.Settings[s] = e
	}
	return levels.Chain{Org: &c.Org.Level, Repo: &repo}
}

// seededValue is v as the store reads setting s back.
func seededValue(t *testing.T, s levels.Setting, v any) any {
	t.Helper()
	d, ok := levels.Lookup(s)
	if !ok {
		t.Fatalf("unknown setting %s", s)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeValue(d, raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func settingsSnapshot(t *testing.T, db *DB) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT level_kind || ' ' || level_key || ' ' || setting || ' ' || coalesce(value::text, '-') || ' ' || lock || ' ' || version || ' ' ||
			workspace_set_by || ' ' || coalesce(workspace_value::text, '-') || ' ' || workspace_lock || ' ' || workspace_from FROM level_settings ORDER BY 1`,
		`SELECT level_kind || ' ' || level_key || ' ' || setting || ' ' || version || ' ' || summary FROM level_settings_history ORDER BY 1`,
		`SELECT level_kind || ' ' || level_key || ' ' || from_at::text || ' ' || coalesce(to_at::text, 'open') FROM level_pause_periods ORDER BY 1`,
		`SELECT level_kind || ' ' || level_key || ' ' || version FROM level_rechecks ORDER BY 1`,
		`SELECT version::text FROM settings_version`,
		`SELECT count(*)::text FROM audit`,
		`SELECT level || ' ' || repo || ' ' || address FROM agent_references ORDER BY 1`,
	} {
		b.WriteString(strings.Join(rolesRows(t, db, q), "\n") + "\n--\n")
	}
	return b.String()
}

// Migration 0216 on fixed data: each project value is set by the workspace
// on each of its repositories with its lock, next to the repository's own;
// every repository resolves exactly as before; the project's rules keep
// their principle's id and still find their reference, which is still
// served, while the repository's own list keeps its limits; the open
// pause is the same pause on each repository; each copied value writes one
// history entry and each repository is checked again; running it twice
// changes nothing, and migration 0218 then finds nothing left.
func TestWorkspaceSettingsMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceSettingsMigration)); err != nil {
		t.Fatal(err)
	}
	todaysPeople(t, db)
	f := seedProjectSettings(t, db)
	var pausedFrom time.Time
	if err := db.pool.QueryRow(ctx, `SELECT from_at FROM level_pause_periods WHERE level_kind = 'project' AND to_at IS NULL`).Scan(&pausedFrom); err != nil {
		t.Fatalf("the project's open pause before the move: %v", err)
	}
	sql, err := fs.ReadFile(migrations, workspaceSettingsMigration)
	if err != nil {
		t.Fatal(err)
	}
	var was string
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if now := settingsSnapshot(t, db); run == 2 && now != was {
			t.Fatalf("running it again changed:\n%s\nto\n%s", was, now)
		} else {
			was = now
		}
	}
	if n := countRows(t, db, `SELECT count(*) FROM level_settings WHERE level_kind = 'project'`); n != 0 {
		t.Fatalf("the project still holds %d values", n)
	}
	// It leaves nothing migration 0218 refuses.
	runDropProject(t, db)
	server := levels.Level{Ref: levels.Ref{Kind: levels.Server}}
	for _, r := range []Repository{appRepo, webRepo} {
		c, err := db.ReadChain(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		// Set by the workspace, with the project's lock and where it
		// came from.
		for s, lock := range map[levels.Setting]levels.Lock{levels.Label: "open", levels.Agents: levels.Stricter, levels.MaxPerHour: levels.Locked, levels.AgentRules: levels.Locked, levels.StartsPaused: "open"} {
			w := c.Repo.Level.Settings[s].Workspace
			if w == nil || w.SetBy != levels.SetByWorkspace || w.Lock != lock || w.CopiedFrom == nil || w.CopiedFrom.ID != f.project.ID || w.CopiedFrom.Name != "Mobile app" {
				t.Errorf("%s %s: set by the workspace %+v, want lock %s from the project", r.Name, s, w, lock)
			}
		}
		after, err := levels.Resolve(c.Chain(), server)
		if err != nil {
			t.Fatalf("%s after the move: %v", r.Name, err)
		}
		before, err := levels.Resolve(f.before(c), server)
		if err != nil {
			t.Fatalf("%s before the move: %v", r.Name, err)
		}
		for _, s := range []levels.Setting{levels.Label, levels.Agents, levels.MaxPerHour, levels.StartsPaused, levels.AgentRules, levels.References} {
			if b, a := before.Get(s).Value, after.Get(s).Value; !reflect.DeepEqual(b, a) {
				t.Errorf("%s %s: %#v after the move, %#v before", r.Name, s, a, b)
			}
		}
		// The rule keeps its principle's id, so a waiver or an override
		// of it still matches, and still finds its reference.
		rules := after.Rules()
		if len(rules) != 1 || rules[0].ID != "project:p1" || rules[0].From.Level != agentrules.LevelProject || rules[0].From.ID != f.project.ID || rules[0].From.Label != "Rules from project Mobile app" {
			t.Errorf("%s rules: %+v", r.Name, rules)
		}
		refs := after.References()
		if len(refs) != 1 || refs[0].Level.Kind != levels.Group || refs[0].Level.ID != f.project.ID || refs[0].Reference.Ref() != f.style.Ref() {
			t.Errorf("%s references: %+v", r.Name, refs)
		}
		// One history entry for each copied value.
		if n := countRows(t, db, `SELECT count(*) FROM level_settings_history WHERE level_kind = 'repo' AND level_key = $1 AND summary LIKE 'Copied from project Mobile app when projects became groups%'`,
			RepoKey(r.Host, r.RepoID)); n != 6 {
			t.Errorf("%s: %d history entries, want 6", r.Name, n)
		}
		// The open pause is the same pause, from the same time.
		ps, err := db.LevelPausePeriods(ctx, r.Name, pausedFrom.Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil || len(ps) != 1 || !ps[0].From.Equal(pausedFrom.UTC()) {
			t.Errorf("%s pauses: %+v, %v; want one from %v", r.Name, ps, err, pausedFrom)
		}
		if n := countRows(t, db, `SELECT count(*) FROM level_rechecks WHERE level_kind = 'repo' AND level_key = $1`, RepoKey(r.Host, r.RepoID)); n != 1 {
			t.Errorf("%s: %d rechecks queued, want 1", r.Name, n)
		}
	}
	// Its own label and agents stay fabrikam/app's own.
	c, _ := db.ReadChain(ctx, appRepo)
	if e := c.Repo.Level.Settings[levels.Label]; e.Value != "app" {
		t.Errorf("fabrikam/app's own label: %+v", e)
	}
	// The project's reference is still saved, with its pin, where its rule
	// finds it; the repository's own ten stay its own, and its own list
	// still saves with its limits.
	if saved, err := db.References(ctx, RefLevelProject, RefAt("fabrikam", f.project.ID)); err != nil || len(saved) != 1 {
		t.Fatalf("the project's saved references: %+v, %v", saved, err)
	}
	row, _, err := db.SettingsRow(ctx, appRepo.Name)
	if err != nil || len(row.Settings.AgentReferences) != 10 || len(row.Settings.AgentRules) != 2 {
		t.Fatalf("fabrikam/app's own list: %+v, %v", row.Settings, err)
	}
	if _, err := db.PutSettings(ctx, row.Settings, row.Version); err != nil {
		t.Errorf("fabrikam/app's own list with 11 references in total: %v", err)
	}
	// The project's history says where its values went, and the
	// workspace's history has one entry for the project.
	if n := countRows(t, db, `SELECT count(*) FROM level_settings_history WHERE level_kind = 'project' AND summary LIKE 'Copied to each of the project''s 2 repositories%'`); n != 6 {
		t.Errorf("%d project history entries, want 6", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM audit WHERE level_kind = 'project' AND what = 'settings moved'`); n != 1 {
		t.Errorf("%d audit entries, want 1", n)
	}
}

// Step 2 has nothing to move: a workspace's code accounts share one set of
// values (kept under the workspace's ID since migration 0158), so they
// can't disagree, and a repository added afterwards, of either account,
// reads the same values.
func TestWorkspaceSettingsShared(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	testLinkedOrg(t, db, "FABRIKAM", 100, "fabrikam", "beta")
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.MaxPerHour, 2, 0, "Merges per hour: 2."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockSetting(ctx, orgRef(appRepo), alice, levels.MaxPerHour, levels.Stricter, 1, "Only stricter."); err != nil {
		t.Fatal(err)
	}
	beta := Repository{Host: "github.com", OwnerID: "101", RepoID: "300", OwnerLogin: "beta", Name: "beta/api"}
	later := Repository{Host: "github.com", OwnerID: "101", RepoID: "301", OwnerLogin: "beta", Name: "beta/later"}
	for _, r := range []Repository{appRepo, beta, later} {
		c, err := db.ReadChain(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if e := c.Org.Level.Settings[levels.MaxPerHour]; e.Value != 2 || e.Lock != levels.Stricter {
			t.Errorf("%s reads the workspace's %+v, want 2, only stricter", r.Name, e)
		}
	}
}

// Migration 0216 runs in one transaction: when it fails, every project
// value and pause is as it was, it isn't recorded as run, and the error
// names it.
func TestWorkspaceSettingsMigrationFails(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	files := migrationsBefore(workspaceSettingsMigration)
	if err := db.migrateFrom(ctx, files); err != nil {
		t.Fatal(err)
	}
	todaysPeople(t, db)
	seedProjectSettings(t, db)
	sql, err := fs.ReadFile(migrations, workspaceSettingsMigration)
	if err != nil {
		t.Fatal(err)
	}
	files[workspaceSettingsMigration] = &fstest.MapFile{Data: append(sql, "\nSELECT 1 / 0;\n"...)}
	err = db.migrateFrom(ctx, files)
	if err == nil || !strings.Contains(err.Error(), workspaceSettingsMigration) {
		t.Fatalf("a failing migration: %v; want an error naming %s", err, workspaceSettingsMigration)
	}
	var project, copied, pauses, recorded int
	if err := db.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM level_settings WHERE level_kind = 'project'),
		(SELECT count(*) FROM information_schema.columns WHERE table_name = 'level_settings' AND column_name = 'workspace_from'),
		(SELECT count(*) FROM level_pause_periods WHERE level_kind = 'project'),
		(SELECT count(*) FROM schema_migrations WHERE name = $1)`, workspaceSettingsMigration).Scan(&project, &copied, &pauses, &recorded); err != nil {
		t.Fatal(err)
	}
	if project != 6 || copied != 0 || pauses != 1 || recorded != 0 {
		t.Fatalf("after the failure: %d project values, column %d, %d project pauses, recorded %d; want 6, 0, 1, 0", project, copied, pauses, recorded)
	}
}

// A deleted project's references stay saved while a repository still
// names them (its rules copied there, #326), so they are still served;
// those of a project whose repositories name none go with it.
func TestDeletedProjectKeepsMovedReferences(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	style := []agentrules.Reference{{Source: "web", Address: "https://example.com/style", Title: "Style guide"}}
	saved := func(p Project) int {
		t.Helper()
		refs, err := db.References(ctx, RefLevelProject, RefAt("fabrikam", p.ID))
		if err != nil {
			t.Fatal(err)
		}
		return len(refs)
	}
	var moved, plain Project
	for i, name := range []string{"Mobile app", "Web"} {
		p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", name, alice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SaveReferences(ctx, RefLevelProject, RefAt("fabrikam", p.ID), style, time.Now()); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			moved = p
		} else {
			plain = p
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, version, repo_name, workspace_set_by, workspace_value, workspace_from)
		VALUES ('repo', $1, 'references', 1, 'fabrikam/app', 'workspace', $2::jsonb, $3)`, RepoKey(appRepo.Host, appRepo.RepoID), `[{"source":"web","address":"https://example.com/style","title":"Style guide"}]`, moved.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Project{moved, plain} {
		if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
			t.Fatal(err)
		}
	}
	if n := saved(moved); n != 1 {
		t.Errorf("the moved project's references after its delete: %d, want 1 kept", n)
	}
	if n := saved(plain); n != 0 {
		t.Errorf("the other project's references after its delete: %d, want none", n)
	}
	// Still named after the project, as it was deleted.
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Repo.Level.Settings[levels.References].Workspace; w == nil || w.CopiedFrom == nil || w.CopiedFrom.ID != moved.ID || w.CopiedFrom.Name != "Mobile app" {
		t.Errorf("copied from: %+v", w)
	}
}
