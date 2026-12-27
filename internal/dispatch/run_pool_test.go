package dispatch

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// A connection a kind of work names is only tried first: when an earlier
// start of the same run that names no connection (here the fixer for a
// broken main) takes its one place, the new work it was named for starts
// on the other connection at once, and its line doesn't say it went
// through the named one (docs/design/kinds/builders.md, "Which agent": an
// order, not a condition).
func TestRunPreferredConnectionFallsBackToAnother(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.kind.Limit = NearLimit + 1 // one place an hour on each connection
	// The named connection is the older one, so pick gives the fixer it.
	h.addLauncher("l-builder000a", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-builder000b", "acme/app", launcher.RoleBuilder)
	h.facts = RepoFacts{
		FreeTask: true, FreeTaskTier: TierStandard, WatchdogStart: true,
		MainRed: true, MainHead: "h1", PaceTarget: 2,
		FirstConnection: map[Tier]KindConnection{TierStandard: {Kind: "Design", Connection: "l-builder000a"}},
	}
	h.run()
	made := h.store.made(0)
	if len(made) != 2 {
		t.Fatalf("starts %+v, want the fixer and the new work\n%s", made, h.logs.String())
	}
	byRule := map[string]launcher.Start{}
	for _, s := range made {
		byRule[s.Rule] = s
	}
	fix, work := byRule[string(RuleFixMain)], byRule[string(RuleNewWork)]
	if fix.LauncherID != "l-builder000a" {
		t.Fatalf("the fixer started through %q, want l-builder000a: %+v", fix.LauncherID, made)
	}
	if work.LauncherID != "l-builder000b" {
		t.Fatalf("the new work started through %q, want the other connection: %+v", work.LauncherID, made)
	}
	if strings.Contains(work.Reason, "Started through") {
		t.Fatalf("the new work's line says it went through the named connection: %q", work.Reason)
	}
}

// Through drops a preferred launcher that isn't the one the start went
// through, with the sentence that named it; a launcher a request names
// (not only prefers) stays.
func TestStartThroughPreferred(t *testing.T) {
	t.Parallel()
	req := StartRequest{Role: RoleBuilder, Tier: TierStandard, Launcher: "l-builder000a", LauncherTier: TierStandard}
	got := req
	got.Preferred = " Started through l-builder000a."
	got.Reason = "Free task." + got.Preferred
	if back := got.Through("l-builder000b"); back.Launcher != "" || back.Preferred != "" || back.Reason != "Free task." || back.LauncherTier != TierStandard {
		t.Fatalf("Through another: %+v", back)
	}
	if same := got.Through("l-builder000a"); same.Reason != got.Reason || same.Launcher != "l-builder000a" {
		t.Fatalf("Through the preferred one: %+v", same)
	}
	if same := req.Through("l-builder000b"); same != req {
		t.Fatalf("a named launcher changed: %+v", same)
	}
}
