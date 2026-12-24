package dispatch

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// oneChange is a repository with a free task and requested changes on #7.
func oneChange() Facts {
	f := fitsFacts()
	f.PaceTarget = 3
	f.ActiveAgents = 2
	f.ChangesRequested = []ChangeRequest{{PR: 7, ReviewID: "r7", Task: "#70"}}
	return f
}

// fixStart is a builder started for oneChange's review that called in.
func fixStart() Start {
	return Start{ID: "s-1111aaaa", Role: RoleBuilder, Rule: RuleChanges, PR: 7, Head: "h7", ReviewID: "r7", Task: "#70",
		At: ago(2 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}
}

// A fix that starts, or waits only for the pace, keeps its place.
func TestFixWaitsStartedOrHeldForPace(t *testing.T) {
	t.Parallel()
	started := Decide(oneChange())
	if len(started.Starts) != 1 || started.Starts[0].Rule != RuleChanges || !slices.Equal(started.FixWaits, []string{"#70"}) {
		t.Fatalf("starts %+v, fix waits %q, want one fix start for #70", started.Starts, started.FixWaits)
	}
	f := oneChange()
	f.ActiveAgents, f.FixPaceReached = 3, true
	if got := Decide(f); len(got.Starts) != 0 || !slices.Equal(got.FixWaits, []string{"#70"}) {
		t.Fatalf("held for the pace: starts %+v, fix waits %q, want none and #70", got.Starts, got.FixWaits)
	}
}

// A fix whose tries are used up can't start, so it keeps no place and new
// work goes on.
func TestFixWithNoTryLeftKeepsNoPlace(t *testing.T) {
	t.Parallel()
	f := oneChange()
	for range ChangesTries {
		s := fixStart()
		s.ID, s.At, s.LastSeen, s.Ended, s.ClaimGranted = "", ago(3*time.Hour), ago(2*time.Hour), true, true
		f.Starts = append(f.Starts, s)
	}
	got := Decide(f)
	if len(got.FixWaits) != 0 {
		t.Errorf("fix waits %q, want none", got.FixWaits)
	}
	if len(got.Starts) != 1 || got.Starts[0].Rule != RuleNewWork {
		t.Errorf("starts %+v, want one new-work start", got.Starts)
	}
}

// A fixer that called in and holds no claim yet will take the last place:
// next_task keeps it, so a builder for new work would find nothing.
func TestNewWorkWaitsForAFixersClaim(t *testing.T) {
	t.Parallel()
	f := oneChange()
	f.Starts = []Start{fixStart()}
	got := Decide(f)
	if len(got.Starts) != 0 || holdText(got.Held) == "" {
		t.Fatalf("starts %+v, held %+v, want none and a reason", got.Starts, got.Held)
	}
	if !slices.Equal(got.FixWaits, []string{"#70"}) {
		t.Errorf("fix waits %q, want #70", got.FixWaits)
	}
	// Room for both: new work starts.
	f.PaceTarget, f.FreeTasks, f.FreeTiers = 4, 2, map[Tier]int{TierStandard: 2}
	if got := Decide(f); len(got.Starts) != 1 || got.Starts[0].Rule != RuleNewWork {
		t.Errorf("with room for both: starts %+v, want one new-work start", got.Starts)
	}
	// Refused, or its claim given back: it takes no place.
	for name, change := range map[string]func(*Start){
		"refused":    func(s *Start) { s.HeldBy = 9 },
		"given back": func(s *Start) { s.ClaimGranted = true },
		"ended":      func(s *Start) { s.Ended = true },
	} {
		s := fixStart()
		change(&s)
		f := oneChange()
		f.ChangesRequested, f.Starts = nil, []Start{s}
		if got := Decide(f); len(got.FixWaits) != 0 || len(got.Starts) != 1 {
			t.Errorf("%s: starts %+v, fix waits %q, want new work and no place kept", name, got.Starts, got.FixWaits)
		}
	}
}

// Each run tells the router which fixes keep a place, none included.
func TestRunNotesFixWaits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.facts = RepoFacts{PaceTarget: 2, ChangesRequested: []ChangeRequest{{PR: 7, ReviewID: "r7", Task: "#70"}}}
	var noted [][]string
	h.runner.NoteFixWaits = func(_ string, tasks []string) { noted = append(noted, tasks) }
	for range 2 {
		if err := h.runner.Run(context.Background(), "acme/app"); err != nil {
			t.Fatal(err)
		}
		h.facts.ChangesRequested = nil
		h.clock.t = h.clock.t.Add(time.Hour)
	}
	if len(noted) != 2 || !slices.Equal(noted[0], []string{"#70"}) || len(noted[1]) != 0 {
		t.Fatalf("noted %q, want #70, then none", noted)
	}
}

// Builders on their way take the places next_task and claim_task still
// have (ClaimRoom), so none is started for a place another is about to
// take: it would be told to wait.
func TestNewWorkCountsBuildersOnTheirWay(t *testing.T) {
	t.Parallel()
	coming := func(id string) Start {
		return Start{ID: id, Role: RoleBuilder, Rule: RuleNewWork, Tier: TierStandard, At: ago(3 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}
	}
	with := func(change func(*Start)) []Start {
		s := coming("s-1")
		change(&s)
		return []Start{s}
	}
	for name, c := range map[string]struct {
		room   int
		starts []Start
		want   int
	}{
		"room":                   {room: 1, want: 1},
		"one coming":             {room: 1, starts: []Start{coming("s-1")}},
		"two coming":             {room: 2, starts: []Start{coming("s-1"), coming("s-2")}},
		"one coming, one to go":  {room: 2, starts: []Start{coming("s-1")}, want: 1},
		"a fixer coming":         {room: 1, starts: []Start{fixStart()}},
		"room not known":         {starts: []Start{coming("s-1")}, want: 1},
		"came and found nothing": {room: 1, starts: with(func(s *Start) { s.Ended = true }), want: 1},
		"came and gave back":     {room: 1, starts: with(func(s *Start) { s.ClaimGranted = true }), want: 1},
		"holds its task":         {room: 1, starts: with(func(s *Start) { s.ID = "s-held" }), want: 1},
	} {
		f := fitsFacts()
		f.PaceTarget, f.ActiveAgents, f.ClaimRoom, f.Starts = 9, 2, c.room, c.starts
		f.FreeTasks, f.FreeTiers = 5, map[Tier]int{TierStandard: 5}
		f.LastMerge = ago(2 * time.Minute)
		f.Claiming = map[string]bool{"s-held": true}
		got := Decide(f)
		if len(got.Starts) != c.want || c.want == 0 && holdText(got.Held) == "" {
			t.Errorf("%s: starts %+v, held %q, want %d", name, got.Starts, holdText(got.Held), c.want)
		}
	}
}

// Fixes wait for a place too, and keep the first one that frees.
func TestFixWaitsForBuildersOnTheirWay(t *testing.T) {
	t.Parallel()
	f := oneChange()
	f.FreeTask, f.FreeTasks, f.FreeTiers, f.ClaimRoom = false, 0, nil, 1
	other := fixStart()
	other.ID, other.PR, other.ReviewID, other.Task = "s-2222bbbb", 8, "r8", "#80"
	f.Starts = []Start{other}
	got := Decide(f)
	if len(got.Starts) != 0 || holdText(got.Held) == "" || !slices.Contains(got.FixWaits, "#70") {
		t.Fatalf("starts %+v, held %q, fix waits %q, want none started and #70 kept", got.Starts, holdText(got.Held), got.FixWaits)
	}
	f.ClaimRoom = 2
	if got := Decide(f); len(got.Starts) != 1 || got.Starts[0].Rule != RuleChanges {
		t.Fatalf("with a free place: starts %+v, want the fix", got.Starts)
	}
}
