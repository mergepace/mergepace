package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// #1319: the App-install path (startNewRepos) starts a new repository with
// an approval that counts after main is merged in, saved on its row and
// written at its level, as the no-App path does.
func TestStartNewReposCarryOver(t *testing.T) {
	t.Parallel()

	app := tokenOnlyApp(t)
	fl := heldLevels(app)
	app.startNewRepos([]repoRef{{FullName: "acme/app"}})
	settleBackground(t, app)
	row, saved := app.Settings.Get("acme/app")
	if !saved || !app.Settings.Config("acme/app").Merge.CarryOn() || row.UpdatedBy != newRepoBy {
		t.Fatalf("saved %v %+v: want carry-over on, by %q", saved, row, newRepoBy)
	}
	if got := heldWritten(fl)[levels.ApprovalCarriesOver]; got != true {
		t.Errorf("level got %v, want true", got)
	}
	// A redelivered installation: saved already, so nothing changes.
	app.startNewRepos([]repoRef{{FullName: "acme/app"}})
	settleBackground(t, app)
	if n := len(fl.savesMade()); n != 1 {
		t.Errorf("saves at the level: %d, want 1", n)
	}
}

// A level above that locks it off, or allows only stricter, wins on the
// install path too: Small is saved, carry-over is not.
func TestStartNewReposCarryOverRefusedAbove(t *testing.T) {
	t.Parallel()

	for name, lock := range map[string]levels.Lock{"locked": levels.Locked, "stricter": levels.Stricter} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := tokenOnlyApp(t)
			fl := heldLevels(app)
			fl.set(&fl.org, levelsOrg, levels.ApprovalCarriesOver, levels.Entry{Value: false, Lock: lock})
			app.startNewRepos([]repoRef{{FullName: "acme/app"}})
			settleBackground(t, app)
			if _, saved := app.Settings.Get("acme/app"); !saved {
				t.Fatal("the repository was not started on Small")
			}
			if app.Settings.Config("acme/app").Merge.CarryOn() {
				t.Error("carry-over saved under a lock")
			}
			if _, ok := heldWritten(fl)[levels.ApprovalCarriesOver]; ok {
				t.Error("carry-over written at the level under a lock")
			}
		})
	}
}

// A repository with saved settings (a reinstall) keeps them.
func TestStartNewReposKeepsSavedSettings(t *testing.T) {
	t.Parallel()

	app := tokenOnlyApp(t)
	fl := heldLevels(app)
	app.Settings.StartNew("acme/app", "someone", app.Now())
	app.startNewRepos([]repoRef{{FullName: "acme/app"}})
	settleBackground(t, app)
	if app.Settings.Config("acme/app").Merge.CarryOn() {
		t.Error("a saved repository gained carry-over")
	}
	if len(fl.savesMade()) != 0 {
		t.Error("something was written at the level")
	}
}
