package watchdog

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// now is the fake clock every test reads.
var now = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// want is one expected finding: its invariant, PR, self-heal and Needs-you
// line ("" for none; a prefix match).
type want struct {
	inv      Invariant
	pr       int
	heal     Heal
	needsYou string
}

func check(t *testing.T, f Facts, wants []want) []Finding {
	t.Helper()
	got := Check(f, now)
	if len(got) != len(wants) {
		t.Fatalf("got %d findings, want %d: %+v", len(got), len(wants), got)
	}
	for i, w := range wants {
		g := got[i]
		if g.Invariant != w.inv || g.PR != w.pr || g.Heal != w.heal {
			t.Errorf("finding %d = %s #%d heal %q, want %s #%d heal %q", i, g.Invariant, g.PR, g.Heal, w.inv, w.pr, w.heal)
		}
		if (w.needsYou == "") != (g.NeedsYou == "") || !strings.HasPrefix(g.NeedsYou, w.needsYou) {
			t.Errorf("finding %d needs-you = %q, want prefix %q", i, g.NeedsYou, w.needsYou)
		}
		if g.Why == "" {
			t.Errorf("finding %d has no why", i)
		}
	}
	return got
}

func TestIdleTeam(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		f    Facts
		want []want
	}{
		{"idle, never started", Facts{ReadyTasks: 2}, []want{{IdleTeam, 0, HealStartBuilder, ""}}},
		{"idle, last start 10 min ago", Facts{ReadyTasks: 1, LastStart: ago(IdleAfter), LastStartReason: "new_work"}, []want{{IdleTeam, 0, HealStartBuilder, ""}}},
		{"just under 10 min", Facts{ReadyTasks: 1, LastStart: ago(IdleAfter - time.Second)}, nil},
		{"start in the future", Facts{ReadyTasks: 1, LastStart: now.Add(time.Minute)}, nil},
		{"an agent works", Facts{ReadyTasks: 3, AgentsWorking: 1, LastStart: ago(time.Hour)}, nil},
		{"no ready task", Facts{LastStart: ago(time.Hour)}, nil},
		// The watchdog's own start 15 min ago is the last one: no second
		// start inside 30 min, and the self-heal didn't help.
		{"watchdog start didn't help", Facts{ReadyTasks: 1, LastStart: ago(15 * time.Minute), LastWatchdogStart: ago(15 * time.Minute)},
			[]want{{IdleTeam, 0, HealNone, "1 task ready and no agent working: Mergepace started a builder at 11:45 UTC"}}},
		{"watchdog start just under 30 min ago", Facts{ReadyTasks: 1, LastStart: ago(WatchdogStartEvery - time.Second), LastWatchdogStart: ago(WatchdogStartEvery - time.Second)},
			[]want{{IdleTeam, 0, HealNone, "1 task ready"}}},
		// 30 min passed: one more start, still on Needs you.
		{"watchdog start 30 min ago", Facts{ReadyTasks: 1, LastStart: ago(WatchdogStartEvery), LastWatchdogStart: ago(WatchdogStartEvery)},
			[]want{{IdleTeam, 0, HealStartBuilder, "1 task ready"}}},
		// Another start came after the watchdog's: no Needs you yet, and
		// still no second watchdog start inside 30 min.
		{"other start after watchdog's", Facts{ReadyTasks: 1, LastStart: ago(12 * time.Minute), LastWatchdogStart: ago(20 * time.Minute)},
			[]want{{IdleTeam, 0, HealNone, ""}}},
		{"watchdog start in the future", Facts{ReadyTasks: 1, LastStart: ago(time.Hour), LastWatchdogStart: now.Add(time.Minute)},
			[]want{{IdleTeam, 0, HealNone, "1 task ready"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			check(t, tt.f, tt.want)
		})
	}
}

// TestIdleTeamOneStartPer30Min walks a fake clock minute by minute through
// two hours of an idle team, recording each start the watchdog asks for as
// the caller would: never two in 30 minutes.
func TestIdleTeamOneStartPer30Min(t *testing.T) {
	t.Parallel()
	f := Facts{ReadyTasks: 4, LastStart: ago(time.Hour)}
	var starts []time.Time
	for at := now; at.Before(now.Add(2 * time.Hour)); at = at.Add(time.Minute) {
		for _, x := range Check(f, at) {
			if x.Heal == HealStartBuilder {
				starts = append(starts, at)
				f.LastStart, f.LastWatchdogStart = at, at
			}
		}
	}
	if len(starts) != 4 {
		t.Fatalf("got %d starts in 2 h, want 4: %v", len(starts), starts)
	}
	for i := 1; i < len(starts); i++ {
		if d := starts[i].Sub(starts[i-1]); d < WatchdogStartEvery {
			t.Errorf("starts %v and %v only %s apart", starts[i-1], starts[i], d)
		}
	}
}

func TestUnnamedHold(t *testing.T) {
	t.Parallel()
	run := func(waiting, started int, held ...Hold) Facts {
		return Facts{LastRun: Run{At: ago(time.Minute), Waiting: waiting, Started: started, Held: held}, LastStart: ago(time.Minute)}
	}
	tests := []struct {
		name string
		f    Facts
		want []want
	}{
		{"nothing started, no reason", run(2, 0), []want{{UnnamedHold, 0, HealLog, UnnamedHoldLine}}},
		{"only blank reasons", run(1, 0, Hold{Code: " ", Why: "\t"}), []want{{UnnamedHold, 0, HealLog, UnnamedHoldLine}}},
		{"named by code", run(1, 0, Hold{Code: "budget"}), nil},
		{"named in words", run(1, 0, Hold{Why: "files held by #12"}), nil},
		{"one named among blank", run(1, 0, Hold{}, Hold{Code: "paused"}), nil},
		{"started one", run(3, 1), nil},
		{"nothing waiting", run(0, 0), nil},
		{"no run yet", Facts{LastRun: Run{Waiting: 1}, LastStart: ago(time.Minute)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			check(t, tt.f, tt.want)
		})
	}
}

func TestApprovedNotMerged(t *testing.T) {
	t.Parallel()
	pull := func(since time.Duration) Pull {
		return Pull{Number: 7, Head: "abc", CI: CIPassed, Approved: true, GreenApprovedSince: ago(since), MergeAnswer: "a required check is missing"}
	}
	tried := func(d time.Duration) []Tried { return []Tried{{Invariant: ApprovedNotMerged, PR: 7, At: ago(d)}} }
	tests := []struct {
		name string
		f    Facts
		want []want
	}{
		{"20 min", Facts{Pulls: []Pull{pull(MergeAfter)}}, []want{{ApprovedNotMerged, 7, HealRecheckMerge, ""}}},
		{"just under 20 min", Facts{Pulls: []Pull{pull(MergeAfter - time.Second)}}, nil},
		{"rechecked, still not merged", Facts{Pulls: []Pull{pull(time.Hour)}, Tried: tried(time.Minute)},
			[]want{{ApprovedNotMerged, 7, HealRecheckMerge, "Pull request #7 is green and approved but didn't merge: a required check is missing"}}},
		// A recheck before this head went green and approved was for
		// another condition.
		{"recheck older than the head", Facts{Pulls: []Pull{pull(time.Hour)}, Tried: tried(2 * time.Hour)}, []want{{ApprovedNotMerged, 7, HealRecheckMerge, ""}}},
		{"recheck of another PR", Facts{Pulls: []Pull{pull(time.Hour)}, Tried: []Tried{{Invariant: ApprovedNotMerged, PR: 8, At: ago(time.Minute)}}},
			[]want{{ApprovedNotMerged, 7, HealRecheckMerge, ""}}},
		{"no merge answer", Facts{Pulls: []Pull{{Number: 7, CI: CIPassed, Approved: true, GreenApprovedSince: ago(time.Hour)}}, Tried: tried(time.Minute)},
			[]want{{ApprovedNotMerged, 7, HealRecheckMerge, "Pull request #7 is green and approved but didn't merge: Mergepace has no merge answer"}}},
		{"not approved", Facts{Pulls: []Pull{{Number: 7, CI: CIPassed, GreenApprovedSince: ago(time.Hour)}}}, nil},
		{"CI not known", Facts{Pulls: []Pull{{Number: 7, Approved: true, GreenApprovedSince: ago(time.Hour)}}}, nil},
		{"since not known", Facts{Pulls: []Pull{{Number: 7, CI: CIPassed, Approved: true}}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.f.LastStart = ago(time.Minute)
			got := check(t, tt.f, tt.want)
			if len(got) == 1 && got[0].Head != tt.f.Pulls[0].Head {
				t.Errorf("head = %q, want %q", got[0].Head, tt.f.Pulls[0].Head)
			}
		})
	}
}

func TestMergeStopStale(t *testing.T) {
	t.Parallel()
	stop := func(green time.Duration) MergeStop { return MergeStop{On: true, MainGreenSince: ago(green)} }
	tests := []struct {
		name string
		f    Facts
		want []want
	}{
		{"main green 30 min", Facts{MergeStop: stop(MergeStopAfter)}, []want{{MergeStopStale, 0, HealEndMergeStop, ""}}},
		{"just under 30 min", Facts{MergeStop: stop(MergeStopAfter - time.Second)}, nil},
		{"ended, still on", Facts{MergeStop: stop(time.Hour), Tried: []Tried{{Invariant: MergeStopStale, At: ago(time.Minute)}}},
			[]want{{MergeStopStale, 0, HealEndMergeStop, "Merging is still stopped though main's tests pass"}}},
		// Main not green (or not known): the stop stays (fail closed).
		{"main not green", Facts{MergeStop: MergeStop{On: true}}, nil},
		{"stop off", Facts{MergeStop: MergeStop{MainGreenSince: ago(time.Hour)}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.f.LastStart = ago(time.Minute)
			check(t, tt.f, tt.want)
		})
	}
}

func TestStartsFoundNothing(t *testing.T) {
	t.Parallel()
	clash := []Skip{{Task: "#3408", File: "internal/web/server.go", Holder: "PR #3916"}}
	none := func(skips []Skip) Start { return Start{At: ago(5 * time.Minute), Skips: skips} }
	found := Start{At: ago(4 * time.Minute), FoundTask: true}
	tests := []struct {
		name  string
		f     Facts
		want  []want
		clash *Clash
	}{
		{"3 in a row", Facts{Starts: []Start{found, none(nil), none(nil), none(clash)}},
			[]want{{StartsFoundNothing, 0, HealNameClash, ""}}, &Clash{"#3408", "internal/web/server.go", "PR #3916"}},
		{"clash on an older start", Facts{Starts: []Start{none(clash), none(nil), none([]Skip{{Task: "#9"}})}},
			[]want{{StartsFoundNothing, 0, HealNameClash, ""}}, &Clash{"#3408", "internal/web/server.go", "PR #3916"}},
		{"named, still there", Facts{Starts: []Start{none(clash), none(clash), none(clash)}, Tried: []Tried{{Invariant: StartsFoundNothing, At: ago(time.Minute)}}},
			[]want{{StartsFoundNothing, 0, HealNameClash, "The last 3 agents started found no task: #3408 waits for internal/web/server.go, held by PR #3916"}}, &Clash{"#3408", "internal/web/server.go", "PR #3916"}},
		{"no clash to name", Facts{Starts: []Start{none(nil), none(nil), none(nil)}},
			[]want{{StartsFoundNothing, 0, HealNone, "The last 3 agents started found no task and Mergepace couldn't say why"}}, nil},
		{"the reason they got", Facts{EmptyWhy: "no free task", Starts: []Start{none(nil), none(nil), none(nil)}},
			[]want{{StartsFoundNothing, 0, HealNone, "The last 3 agents started found no task: no free task"}}, nil},
		{"told to wait for a place", Facts{EmptyWhy: "enough agents are working", EmptyNoPlace: true, Starts: []Start{none(nil), none(nil), none(nil)}}, nil, nil},
		{"a clash wins over the reason", Facts{EmptyWhy: "enough agents are working", EmptyNoPlace: true, Starts: []Start{none(nil), none(nil), none(clash)}},
			[]want{{StartsFoundNothing, 0, HealNameClash, ""}}, &Clash{"#3408", "internal/web/server.go", "PR #3916"}},
		{"2 in a row", Facts{Starts: []Start{none(clash), none(clash)}}, nil, nil},
		{"the newest found one", Facts{Starts: []Start{none(clash), none(clash), none(clash), found}}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.f.LastStart = ago(time.Minute)
			got := check(t, tt.f, tt.want)
			if len(got) == 1 && fmt.Sprint(got[0].Clash) != fmt.Sprint(tt.clash) {
				t.Errorf("clash = %+v, want %+v", got[0].Clash, tt.clash)
			}
		})
	}
}

func TestFailingNoFixer(t *testing.T) {
	t.Parallel()
	failing := Pull{Number: 5, Head: "def", Agent: true, CI: CIFailing, FailingSince: ago(time.Hour)}
	coming := failing
	coming.FixerComing = true
	person := failing
	person.Agent = false
	tests := []struct {
		name string
		f    Facts
		want []want
	}{
		{"no fixer", Facts{Pulls: []Pull{failing}}, []want{{FailingNoFixer, 5, HealStuckItem, ""}}},
		{"stuck item shown, still no fixer", Facts{Pulls: []Pull{failing}, Tried: []Tried{{Invariant: FailingNoFixer, PR: 5, At: ago(time.Minute)}}},
			[]want{{FailingNoFixer, 5, HealStuckItem, "Tests fail on pull request #5 and no agent is coming"}}},
		{"fixer coming", Facts{Pulls: []Pull{coming}}, nil},
		{"a person's PR", Facts{Pulls: []Pull{person}}, nil},
		{"CI not known", Facts{Pulls: []Pull{{Number: 5, Agent: true}}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.f.LastStart = ago(time.Minute)
			check(t, tt.f, tt.want)
		})
	}
}

func TestCheckFineRepository(t *testing.T) {
	t.Parallel()
	f := Facts{
		ReadyTasks: 3, AgentsWorking: 2, LastStart: ago(time.Minute),
		Starts:    []Start{{At: ago(3 * time.Minute)}, {At: ago(2 * time.Minute)}, {At: ago(time.Minute), FoundTask: true}},
		LastRun:   Run{At: ago(time.Minute), Waiting: 3, Started: 0, Held: []Hold{{Code: "pace_reached"}}},
		Pulls:     []Pull{{Number: 1, Agent: true, CI: CIPassed, Approved: true, GreenApprovedSince: ago(5 * time.Minute)}, {Number: 2, Agent: true, CI: CIFailing, FixerComing: true}},
		MergeStop: MergeStop{On: true, MainGreenSince: ago(10 * time.Minute)},
	}
	check(t, f, nil)
}

// TestCheckBounded: one finding per invariant per pull request (a pull
// request given twice counts once), ordered by number, and never more
// than MaxFindings.
func TestCheckBounded(t *testing.T) {
	t.Parallel()
	var pulls []Pull
	for n := 100; n >= 1; n-- {
		pulls = append(pulls, Pull{Number: n, Agent: true, CI: CIFailing}, Pull{Number: n, Agent: true, CI: CIFailing})
	}
	pulls = append(pulls, Pull{Number: 0, Agent: true, CI: CIFailing})
	got := Check(Facts{ReadyTasks: 1, Pulls: pulls}, now)
	if len(got) != MaxFindings {
		t.Fatalf("got %d findings, want %d", len(got), MaxFindings)
	}
	if got[0].Invariant != IdleTeam {
		t.Errorf("first finding = %s, want %s", got[0].Invariant, IdleTeam)
	}
	for i, x := range got[1:] {
		if x.Invariant != FailingNoFixer || x.PR != i+1 {
			t.Errorf("finding %d = %s #%d, want %s #%d", i+1, x.Invariant, x.PR, FailingNoFixer, i+1)
		}
	}

	few := Check(Facts{Pulls: pulls[:6], LastStart: ago(time.Minute)}, now)
	if len(few) != 3 {
		t.Errorf("3 pull requests given twice: got %d findings, want 3: %+v", len(few), few)
	}
}

// TestCheckPure: the same facts and time give the same findings, and
// Check doesn't change the facts it is given.
func TestCheckPure(t *testing.T) {
	t.Parallel()
	f := Facts{ReadyTasks: 1, Pulls: []Pull{{Number: 3, Agent: true, CI: CIFailing}, {Number: 2, Agent: true, CI: CIFailing}}}
	a, b := Check(f, now), Check(f, now)
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("two calls differ:\n%+v\n%+v", a, b)
	}
	if f.Pulls[0].Number != 3 {
		t.Errorf("Check reordered the facts' pull requests")
	}
}
