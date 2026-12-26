package web

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// #1359: a repository Mergepace started (Small, approval carrying over)
// follows a later change to the server's other merge rules, stricter or
// looser; its level holds only its own carry-over, never a copy of the
// rules.
func TestNewRepoFollowsMergeRulesChangedAbove(t *testing.T) {
	t.Parallel()

	app := tokenOnlyApp(t)
	fl := heldLevels(app)
	app.startNewSeen(context.Background(), "acme/app")
	settleBackground(t, app)
	written := heldWritten(fl)
	if written[levels.ApprovalCarriesOver] != true {
		t.Fatalf("level got %v, want the carry-over on", written)
	}
	if _, ok := written[levels.Merge]; ok {
		t.Error("the level got a copy of the merge rules")
	}
	for _, name := range []string{"people_approve", "tests_pass"} { // stricter, then looser
		p, _ := mergerule.Preset(name)
		app.Settings.Base.Merge = p
		got := app.Settings.Config("acme/app").Merge
		if got.Preset != name || !got.CarryOn() {
			t.Errorf("after %s on the server: preset %q, carry-over %v", name, got.Preset, got.CarryOn())
		}
	}
}
