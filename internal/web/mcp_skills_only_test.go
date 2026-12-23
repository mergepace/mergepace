package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

// start_info says skills_only in force (#180): off unless a level turns it
// on, and on when the levels can't be read (fail closed).
func TestStartInfoSkillsOnly(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: time.Now().Add(-time.Minute), Result: launcher.ResultPending})
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	app.LevelsChanged()
	ctx := connectorCtx("octo", 1)
	read := func() bool {
		t.Helper()
		got, err := ask(ctx, `{"start_id":"s-00000000f1"}`)
		if err != nil {
			t.Fatal(err)
		}
		return got.SkillsOnly
	}
	if read() {
		t.Fatal("skills_only on with nothing set")
	}
	fl.set(&fl.org, levelsOrg, levels.SkillsOnly, levels.Entry{Value: true})
	app.LevelsChanged()
	if !read() {
		t.Fatal("skills_only set at the organization isn't in the answer")
	}
	fl.setFail(true)
	app.LevelsChanged()
	if !read() {
		t.Fatal("levels that can't be read must count as skills_only on")
	}
}
