package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
)

// PauseEvents gives the last pause event before the window and the ones in
// it, oldest first, for the repository only.
func TestPauseEvents(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	addAuditRows(t, db, "acme/app", events.PausedEverything, now.Add(-100*time.Hour))
	addAuditRows(t, db, "Acme/App", events.ResumedEverything, now.Add(-50*time.Hour))
	addAuditRows(t, db, "acme/app", events.PausedEverything, now.Add(-30*time.Hour))
	addAuditRows(t, db, "acme/app", events.PRMerged, now.Add(-20*time.Hour))
	addAuditRows(t, db, "acme/other", events.PausedEverything, now.Add(-20*time.Hour))
	got, err := db.PauseEvents(context.Background(), "ACME/app", now.Add(-48*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Kind != events.PausedEverything || got[1].Kind != events.ResumedEverything || got[2].Kind != events.PausedEverything {
		t.Fatalf("events = %+v", got)
	}
	// A window that starts after every event holds the last of each kind,
	// so a pause or hold that began earlier is known.
	addAuditRows(t, db, "acme/app", events.MergeHoldStarted, now.Add(-25*time.Hour))
	got, err = db.PauseEvents(context.Background(), "acme/app", now.Add(-time.Hour), now)
	if err != nil || len(got) != 3 || got[0].Kind != events.ResumedEverything || got[1].Kind != events.PausedEverything || got[2].Kind != events.MergeHoldStarted {
		t.Fatalf("events = %+v, err %v", got, err)
	}
}

// Pausing an organization and then its project saves each period as it
// starts and ends, and LevelPausePeriods gives them for the repositories
// below, joined where they overlap; another organization's pause and a
// pause turned off by "Use the parent value" are kept apart (#5711).
func TestLevelPausePeriods(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'fabrikam'), ('github.com', '900', 'other')`); err != nil {
		t.Fatal(err)
	}
	org := orgRef(appRepo)
	otherOrg := levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "900"), Name: "other"}
	window := func() (time.Time, time.Time) { n := time.Now(); return n.Add(-time.Hour), n.Add(time.Hour) }
	periods := func(repo string) []events.StopPeriod {
		t.Helper()
		from, to := window()
		ps, err := db.LevelPausePeriods(ctx, repo, from, to)
		if err != nil {
			t.Fatal(err)
		}
		return ps
	}
	if ps := periods("fabrikam/app"); len(ps) != 0 {
		t.Fatalf("nothing paused: %+v", ps)
	}

	// The organization pauses, then resumes: one closed period.
	if _, err := db.SetSetting(ctx, org, alice, levels.StartsPaused, true, 0, "Paused"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, otherOrg, alice, levels.StartsPaused, true, 0, "Paused"); err != nil {
		t.Fatal(err)
	}
	if ps := periods("FABRIKAM/App"); len(ps) != 1 || ps[0].To.Before(time.Now().Add(30*time.Minute)) {
		t.Fatalf("while paused, want one period lasting to the window's end: %+v", ps)
	}
	if _, err := db.SetSetting(ctx, org, alice, levels.StartsPaused, false, 1, "Resumed"); err != nil {
		t.Fatal(err)
	}
	ps := periods("fabrikam/app")
	if len(ps) != 1 || ps[0].To.After(time.Now()) || ps[0].To.Before(ps[0].From) {
		t.Fatalf("after resuming, want one closed period: %+v", ps)
	}
	closed := ps[0]

	// The workspace pauses one repository (a project's pause, copied onto
	// each of its repositories when projects became groups, #326): a
	// second period, for that repository only.
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: "", To: p.ID, Who: alice}); err != nil {
		t.Fatal(err)
	}
	setByWorkspace := func(v string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, version, repo_name, workspace_set_by, workspace_value, workspace_from)
			VALUES ('repo', $1, 'starts_paused', 1, 'fabrikam/app', 'workspace', $2::jsonb, $3)
			ON CONFLICT (level_kind, level_key, setting) DO UPDATE SET workspace_value = EXCLUDED.workspace_value, version = level_settings.version + 1`,
			RepoKey(appRepo.Host, appRepo.RepoID), v, p.ID); err != nil {
			t.Fatal(err)
		}
	}
	setByWorkspace("true")
	if ps := periods("fabrikam/app"); len(ps) != 2 || !ps[0].From.Equal(closed.From) || !ps[1].From.After(closed.From) {
		t.Fatalf("with the repository paused by the workspace: %+v", ps)
	}
	if ps := periods("fabrikam/web"); len(ps) != 1 {
		t.Fatalf("another repository has only the organization's: %+v", ps)
	}
	// Out of the project, the pause stays: it is the repository's now.
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: p.ID, To: "", Who: alice}); err != nil {
		t.Fatal(err)
	}
	if ps := periods("fabrikam/app"); len(ps) != 2 || ps[1].To.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("after leaving the project: %+v", ps)
	}
	setByWorkspace("false")
	if ps := periods("fabrikam/app"); len(ps) != 2 || ps[1].To.After(time.Now()) {
		t.Fatalf("the pause ends when the workspace lifts it: %+v", ps)
	}

	// Saved, so a new connection (a restart) reads the same.
	from, to := window()
	again, err := (&DB{pool: db.pool}).LevelPausePeriods(ctx, "fabrikam/app", from, to)
	if err != nil || len(again) != 2 {
		t.Fatalf("read again: %+v, %v", again, err)
	}
	// A window after the pauses holds none of them.
	if ps, err := db.LevelPausePeriods(ctx, "fabrikam/app", to, to.Add(time.Hour)); err != nil || len(ps) != 0 {
		t.Fatalf("a later window: %+v, %v", ps, err)
	}
	// The other organization's own repositories still see its pause.
	if ps := periods("other/app"); len(ps) != 1 {
		t.Fatalf("other organization: %+v", ps)
	}
	// A project takes no pause any more.
	if _, err := db.SetSetting(ctx, p.Ref(), alice, levels.StartsPaused, true, 0, "Paused"); !errors.Is(err, ErrProjectNoSettings) {
		t.Fatalf("a project's pause: %v, want refused", err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO level_pause_periods (level_kind, level_key, from_at) VALUES ('project', $1, now())`, p.ID); err == nil {
		t.Fatal("a project's pause period was saved")
	}
}
