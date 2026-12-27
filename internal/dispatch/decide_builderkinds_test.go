package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// connKind is a kind of work on for builders, on files, that names conn.
func connKind(name, files, conn string) reviewkinds.Kind {
	return reviewkinds.Kind{Name: name, Files: []string{files}, Text: "looks", Size: reviewkinds.SizeStandard,
		Builders: &reviewkinds.Builders{On: true, Text: "Told.", Connection: conn}}
}

// The first free task of each tier names the connection of the first kind
// it calls that names one; a tier whose first task names none, a task with
// no tier, and kinds naming no connection give nothing.
func TestFirstConnections(t *testing.T) {
	t.Parallel()
	page := connKind("Design", "**/templates/**", "l-browser")
	db := connKind("Database", "**/migrations/**", " l-db ")
	plain := connKind("Tests", "**/*_test.go", "")
	ks := []reviewkinds.Kind{plain, page, db}
	got := FirstConnections(ks, []FreeTask{
		{Tier: "", Paths: []string{"web/templates/fix.html"}},                          // the fix-main task: no tier
		{Tier: TierStandard, Paths: []string{"web/x_test.go", "web/templates/a.html"}}, // Tests names none: Design's
		{Tier: TierStandard, Paths: []string{"db/migrations/1.sql"}},                   // not the first standard one
		{Tier: TierStrong, Paths: []string{"db/migrations/2.sql"}},
		{Tier: TierLight, Paths: []string{"docs/x.md"}}, // calls no kind
	})
	want := map[Tier]KindConnection{TierStandard: {"Design", "l-browser"}, TierStrong: {"Database", "l-db"}}
	if len(got) != len(want) || got[TierStandard] != want[TierStandard] || got[TierStrong] != want[TierStrong] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := FirstConnections([]reviewkinds.Kind{plain}, []FreeTask{{Tier: TierStandard, Paths: []string{"x_test.go"}}}); got != nil {
		t.Fatalf("no kind names a connection, yet %+v", got)
	}
	off := page
	off.Builders = &reviewkinds.Builders{Text: "Told.", Connection: "l-browser"}
	if got := FirstConnections([]reviewkinds.Kind{off}, []FreeTask{{Tier: TierStandard, Paths: []string{"web/templates/a.html"}}}); got != nil {
		t.Fatalf("a kind off for builders named its connection: %+v", got)
	}
}

// connFacts is base with a free standard task whose kind (Design) names
// l-browser, and two usable builder connections.
func connFacts() Facts {
	f := base()
	f.FreeTask = true
	f.FreeTaskTier = TierStandard
	f.FirstConnection = map[Tier]KindConnection{TierStandard: {Kind: "Design", Connection: "l-browser"}}
	f.Launchers = map[Role]int{RoleBuilder: 2, RoleReviewer: 1}
	f.BuilderLaunchers = []LauncherRef{{ID: "l-main", Tier: TierStandard}, {ID: "L-Browser", Tier: TierStandard}}
	return f
}

// A free place on the connection a kind names gets the new-work start, and
// the start line says why. With none (not usable: paused, broken, gone or
// at its limits, so not among BuilderLaunchers), too weak for the task, or
// already starting someone this run, any other connection takes the task
// at once: the start is made, through no named connection.
func TestNewWorkThroughTheKindsConnection(t *testing.T) {
	t.Parallel()
	got := Decide(connFacts())
	if len(got.Starts) != 1 || got.Starts[0].Rule != RuleNewWork {
		t.Fatalf("starts %+v, want one new_work start", got.Starts)
	}
	s := got.Starts[0]
	if s.Launcher != "L-Browser" || s.LauncherTier != TierStandard {
		t.Fatalf("started through %q (%q), want L-Browser", s.Launcher, s.LauncherTier)
	}
	if !strings.Contains(s.Reason, "Started through L-Browser: the first free task is Design work, which goes to that connection first.") {
		t.Fatalf("the start line doesn't say why: %q", s.Reason)
	}
	for name, edit := range map[string]func(*Facts){
		"gone or paused": func(f *Facts) { f.BuilderLaunchers = f.BuilderLaunchers[:1] },
		"no launchers listed": func(f *Facts) {
			f.BuilderLaunchers = nil
		},
		"too weak for the task": func(f *Facts) {
			f.FreeTaskTier = TierStrong
			f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStrong: 1, TierStandard: 1}}
			f.FreeTiers = map[Tier]int{TierStrong: 1}
			f.FirstConnection = map[Tier]KindConnection{TierStrong: {Kind: "Design", Connection: "l-browser"}}
		},
		"named for another tier": func(f *Facts) {
			f.FirstConnection = map[Tier]KindConnection{TierStrong: {Kind: "Design", Connection: "l-browser"}}
		},
		"no kind names one": func(f *Facts) { f.FirstConnection = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := connFacts()
			edit(&f)
			got := Decide(f)
			if len(got.Starts) != 1 || got.Starts[0].Rule != RuleNewWork {
				t.Fatalf("starts %+v, held %+v: want one new_work start through any connection", got.Starts, got.Held)
			}
			if s := got.Starts[0]; s.Launcher != "" || strings.Contains(s.Reason, "Started through") {
				t.Fatalf("started through %q: %q", s.Launcher, s.Reason)
			}
		})
	}
}

// A connection already starting someone in this run has no free place:
// the new work goes to any other.
func TestConnectionFirstTakenThisRun(t *testing.T) {
	t.Parallel()
	f := connFacts()
	d := &decider{f: f}
	d.out.Starts = []StartRequest{{Role: RoleBuilder, Rule: RuleFixMain, Launcher: "L-Browser"}}
	s := StartRequest{Role: RoleBuilder, Rule: RuleNewWork, Tier: TierStandard}
	d.connectionFirst(&s)
	if s.Launcher != "" {
		t.Fatalf("started through %q, which is already starting someone", s.Launcher)
	}
}

// A paused connection is not among the usable builder launchers the
// decider picks from (pool.usableRefs), so it holds nothing.
func TestPausedConnectionHoldsNothing(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	kind := &launcher.Fake{}
	mk := func(id string, paused bool) *slot {
		return &slot{l: launcher.Launcher{ID: id, Repo: "acme/app", Kind: "fake", Role: launcher.RoleBuilder, Paused: paused}, kind: kind}
	}
	p := &pool{slots: []*slot{mk("l-main", false), mk("L-Browser", true)}}
	f := connFacts()
	f.BuilderLaunchers = p.usableRefs(launcher.RoleBuilder, at)
	got := Decide(f)
	if len(got.Starts) != 1 || got.Starts[0].Launcher != "" {
		t.Fatalf("starts %+v: want one start through any connection", got.Starts)
	}
}

// The start through the named connection counts in the same limits and
// budgets as any other: with the day's starts used up, or as many agents
// working as "Most agents at once" allows, none is made.
func TestConnectionFirstKeepsTheLimits(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*Facts){
		"budget used up": func(f *Facts) { f.Budget, f.StartsToday = 5, 5 },
		"most agents at once": func(f *Facts) {
			f.MaxAgents, f.ActiveAgents, f.PaceTarget = 2, 2, 3
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := connFacts()
			edit(&f)
			if got := Decide(f); len(got.Starts) != 0 {
				t.Fatalf("started %+v past the limit", got.Starts)
			}
		})
	}
}
