package web

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// foundLevelsSite is pickerSite with found entries and settings at levels
// read from a fakeLevels (levelsSite), so levels above acme/app can lock
// or floor its found files turned off.
func foundLevelsSite(t *testing.T) (string, *Server, *fakeLevels) {
	t.Helper()
	site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return site, app, fl
}

// #1199: a locked level's list decides at merge time, even when the
// repository's own settings hold an entry turned off.
func TestFoundOffLockedDecidesAtMergeTime(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	get(t, noFollow(), site+"/r/acme/app/rules")
	fl.set(&fl.repo, levelsRepo, levels.RiskyFoundOff, levels.Entry{Value: []string{"db/migrate/**"}})
	app.LevelsChanged()
	if p := policyOf(t, app, "acme/app"); strings.Contains(strings.Join(p.RiskyPaths(), " "), "db/migrate/**") {
		t.Fatalf("open: the repository's own entry should be off: %v", p.RiskyPaths())
	}
	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{}, Lock: levels.Locked})
	app.LevelsChanged()
	if p := policyOf(t, app, "acme/app"); !strings.Contains(strings.Join(p.RiskyPaths(), " "), "db/migrate/**") {
		t.Fatalf("locked: the repository's own entry still turns it off: %v", p.RiskyPaths())
	}
}

// #5135: under a lock from above, Customize and the Rules preview show a
// found entry as the rules in force treat it, not as the repository's own
// saved row (or level) turns it off.
func TestFoundOffShownAsInForceUnderLock(t *testing.T) {
	t.Parallel()

	site, app, fl := foundLevelsSite(t)
	get(t, noFollow(), site+"/r/acme/app/rules")
	st := app.Settings.For("acme/app")
	st.RiskyFoundOff = []string{"db/migrate/**"}
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	fl.set(&fl.repo, levelsRepo, levels.RiskyFoundOff, levels.Entry{Value: []string{"db/migrate/**"}})
	app.LevelsChanged()
	const shown = "without the found files you turned off: <code>db/migrate/**</code>"
	ctx := context.Background()
	// Open: the repository's own list is in force.
	if _, body := get(t, noFollow(), site+"/r/acme/app/merging/rules"); !strings.Contains(body, shown) {
		t.Fatalf("open: customize lacks the entry turned off:\n%s", body)
	}
	if p := app.policyWithFound(ctx, "acme/app", mergerule.Policy{}); slices.Contains(p.RiskyPaths(), "db/migrate/**") {
		t.Fatalf("open: preview treats the entry turned off as risky: %v", p.RiskyPaths())
	}

	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{Value: []string{}, Lock: levels.Locked})
	app.LevelsChanged()
	if _, body := get(t, noFollow(), site+"/r/acme/app/merging/rules"); strings.Contains(body, "without the found files you turned off") {
		t.Fatalf("locked: customize shows an entry off that the rules in force treat as risky:\n%s", body)
	}
	if p := app.policyWithFound(ctx, "acme/app", mergerule.Policy{}); !slices.Contains(p.RiskyPaths(), "db/migrate/**") {
		t.Fatalf("locked: preview doesn't treat the entry as risky: %v", p.RiskyPaths())
	}

	// Levels that can't be read turn nothing off (fail closed).
	fl.set(&fl.org, levelsOrg, levels.RiskyFoundOff, levels.Entry{})
	fl.setFail(true)
	app.LevelsChanged()
	if off := app.foundOffInForce(ctx, "acme/app"); len(off) != 0 {
		t.Fatalf("unread levels: %v turned off", off)
	}
}
