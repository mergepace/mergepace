package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// #6095: an approved pull request held only because main moved shows as
// behind_main facts when nothing will update it, and not when a builder
// or Mergepace's own branch update is coming.
func TestStuckPRsBehindMain(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		held, moved bool
		want        bool
		conflicts   string // the conflicts setting: a builder comes when on
		updates     string // the branch_updates setting
		gaveUp      bool   // Mergepace tried to update the branch and stopped
		trainOn     bool   // a merge train runs for the repository
		train       string // the merge.train setting ("" keeps the default)
		fix         string // the fix wanted when want
		told        bool   // what the repository was told is kept (#1916)
	}{
		"held, moved":        {held: true, moved: true, want: true, conflicts: "off", updates: "off", fix: behindFixUpdatesOff},
		"held, not moved":    {held: true, conflicts: "off", updates: "off"},
		"not held":           {conflicts: "off", updates: "off"},
		"a builder comes":    {held: true, moved: true, conflicts: "on", updates: "off"},
		"an update comes":    {held: true, moved: true, conflicts: "off", updates: "on"},
		"given up, train":    {held: true, moved: true, want: true, conflicts: "off", updates: "on", gaveUp: true, train: "auto", fix: behindFixTrainCI},
		"given up, no train": {held: true, moved: true, want: true, conflicts: "off", updates: "on", gaveUp: true, train: "off", fix: behindFixUpdate},
		"a train runs":       {held: true, moved: true, conflicts: "off", updates: "off", trainOn: true},
		// On only by default (#1916): it comes once the repository was
		// told, which needs somewhere to keep that.
		"on by default":               {held: true, moved: true, conflicts: "off", told: true},
		"on by default, kept nowhere": {held: true, moved: true, want: true, conflicts: "off", fix: behindFixUpdatesOff},
	} {
		app, h := approvedSite(t, true)
		app.Settings.Base.Conflicts, app.Settings.Base.BranchUpdates = c.conflicts, c.updates
		if c.told {
			app.NewDefaults = newToldMem()
		}
		if c.train != "" {
			app.Settings.Base.Train.Mode = c.train
		}
		if c.trainOn {
			f := codehosttest.NewFake()
			st := app.train()
			st.ops, st.store, st.host = &trainOpsFake{f: f, on: true, base: trainSHA("ba5e"), ciState: github.ChecksPending}, &memTrains{}, f
		}
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		if !ans.Allowed {
			t.Fatalf("%s: decision %+v, want allowed", name, ans)
		}
		if c.held {
			app.noteFreshHeld(&ans, "Waiting: main moved under this pull request", "why", "needs", c.moved)
		}
		app.keepAnswer(ans)
		if c.gaveUp {
			app.branchTriedCache().Put(branchTryKey("acme/app", 42, ans.Head), branchTry{n: 1, done: true, gaveUp: true, first: time.Now().Add(-time.Hour)})
		}
		h.mu.Lock()
		reads := h.total
		h.mu.Unlock()
		items := app.stuckPRs(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}, nil)
		h.mu.Lock()
		if h.total != reads {
			t.Errorf("%s: %d code host reads, want none", name, h.total-reads)
		}
		h.mu.Unlock()
		var found bool
		for _, p := range items {
			if p.Number != 42 {
				continue
			}
			found = true
			if p.BehindMain != c.want {
				t.Errorf("%s: BehindMain %v, want %v (%+v)", name, p.BehindMain, c.want, p)
			}
			if p.BehindMainFix != c.fix {
				t.Errorf("%s: fix %q, want %q", name, p.BehindMainFix, c.fix)
			}
		}
		if !found {
			t.Errorf("%s: pull request missing", name)
		}
	}
}
