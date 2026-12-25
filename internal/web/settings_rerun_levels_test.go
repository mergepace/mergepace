package web

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// ci.rerun_failed_on_main set on an organization, a project or a repository
// reaches the settings in force, which the router reads to re-run main's
// failed jobs; a lock above keeps a repository from turning it on, and a
// value Mergepace can't read counts as off (#29).
func TestRerunFailedOnMainFromLevels(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	server := serverLevelOf(cfg)
	if e := server.Settings[levels.RerunFailedOnMain]; e.Value != false {
		t.Errorf("server's value %v, want off", e.Value)
	}
	on := cfg
	on.CI.RerunFailedOnMain = true
	if e := serverLevelOf(on).Settings[levels.RerunFailedOnMain]; e.Value != true {
		t.Errorf("server file's on: %v", e.Value)
	}
	inForce := func(base config.Config, c levels.Chain) bool {
		t.Helper()
		eff, err := levels.Resolve(c, serverLevelOf(base))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := effectiveConfig(base, eff)
		if err != nil {
			t.Fatal(err)
		}
		return out.CI.RerunFailedOnMain
	}
	repo := &levels.Level{Ref: levelsRepo}
	if inForce(cfg, levels.Chain{Repo: repo}) {
		t.Error("nothing set: on")
	}
	org := &levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{levels.RerunFailedOnMain: {Value: true}}}
	if !inForce(cfg, levels.Chain{Org: org, Repo: repo}) {
		t.Error("organization's on did not reach the repository")
	}
	own := &levels.Level{Ref: levelsRepo, Settings: map[levels.Setting]levels.Entry{levels.RerunFailedOnMain: {Value: true}}}
	if !inForce(cfg, levels.Chain{Repo: own}) {
		t.Error("repository's own on was lost")
	}
	// The server's file says on; an open organization may turn it off.
	off := &levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{levels.RerunFailedOnMain: {Value: false}}}
	if inForce(on, levels.Chain{Org: off, Repo: repo}) {
		t.Error("organization's off did not reach the repository")
	}
	// A stricter off above keeps the repository's own on from counting.
	off.Settings[levels.RerunFailedOnMain] = levels.Entry{Value: false, Lock: levels.Stricter}
	if inForce(cfg, levels.Chain{Org: off, Repo: own}) {
		t.Error("a stricter off above did not hold")
	}
}

// A lock, or a stricter off, above holds the re-run off for the router even
// when the repository's own .mergepace.yml says on (RerunFailedOnMainHeldOff).
func TestRerunFailedOnMainHeldOffAbove(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	held := func(entry levels.Entry, project bool) bool {
		t.Helper()
		set := map[levels.Setting]levels.Entry{levels.RerunFailedOnMain: entry}
		chain := levels.Chain{Org: &levels.Level{Ref: levelsOrg, Settings: set}, Repo: &levels.Level{Ref: levelsRepo}}
		if project {
			// Set by the workspace on the repository, where a project's
			// value is since projects became groups (#327).
			chain = levels.Chain{Repo: workspaceOn(levelsRepo, set)}
		}
		eff, err := levels.Resolve(chain, serverLevelOf(cfg))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := effectiveConfig(cfg, eff)
		if err != nil {
			t.Fatal(err)
		}
		return out.CI.RerunFailedOnMainHeldOff
	}
	for _, project := range []bool{false, true} {
		if !held(levels.Entry{Value: false, Lock: levels.Locked}, project) {
			t.Errorf("project %v: locked off not held", project)
		}
		if !held(levels.Entry{Value: false, Lock: levels.Stricter}, project) {
			t.Errorf("project %v: stricter off not held", project)
		}
		if held(levels.Entry{Value: true, Lock: levels.Stricter}, project) {
			t.Errorf("project %v: stricter on holds it off", project)
		}
		if held(levels.Entry{Value: false}, project) {
			t.Errorf("project %v: an open off holds it off: the file may still turn it on", project)
		}
	}
}

// A project's, an organization's or the repository's own "on", read from the
// saved levels, reaches the router's own reading of the setting (RerunOnFor,
// what the re-run uses) (#29, #73).
func TestRerunFailedOnMainReachesRouter(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(fl *fakeLevels, e levels.Entry){
		"organization": func(fl *fakeLevels, e levels.Entry) {
			fl.set(&fl.org, levelsOrg, levels.RerunFailedOnMain, e)
		},
		"project": func(fl *fakeLevels, e levels.Entry) {
			fl.setWorkspace(levels.RerunFailedOnMain, e)
		},
		"repository": func(fl *fakeLevels, e levels.Entry) {
			fl.set(&fl.repo, levelsRepo, levels.RerunFailedOnMain, e)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, app, fl := levelsOnSite(t)
			ctx := context.Background()
			if app.Router.RerunOnFor(ctx, "acme/app") {
				t.Fatal("nothing set: on")
			}
			set(fl, levels.Entry{Value: true})
			fl.bump()
			app.LevelsChanged()
			if !app.Router.RerunOnFor(ctx, "acme/app") {
				t.Errorf("%s's on did not reach the router", name)
			}
		})
	}
}
