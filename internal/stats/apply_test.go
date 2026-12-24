package stats

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// autoFile is rule 9's suggestion for a file that isn't generated, as
// fileClash makes it.
func autoFile(t *testing.T, path string) Suggestion {
	t.Helper()
	s, ok := fileClash(SuggestInput{Files: []FileUse{{Path: path, MostAtOnce: 4, AverageAtOnce: 2, TasksWaited: 3, Waited: time.Hour}}})
	if !ok {
		t.Fatalf("fileClash(%s) not shown", path)
	}
	return s
}

// autoTask is rule 10's suggestion, as waitsOnTask makes it.
func autoTask(t *testing.T, ref string, pull bool) Suggestion {
	t.Helper()
	b := Blocker{Ref: ref, IsPull: pull, Tasks: []BlockedTask{{"#1", time.Hour}, {"#2", time.Hour}, {"#3", time.Hour}}}
	s, ok := waitsOnTask(SuggestInput{Blockers: []Blocker{b}})
	if !ok {
		t.Fatalf("waitsOnTask(%s) not shown", ref)
	}
	return s
}

// autoFolders is rule 21's suggestion where routing.folders_first is off,
// as folderQueue makes it.
func autoFolders(t *testing.T) Suggestion {
	t.Helper()
	in := flowWith(func(f *FlowInput) {
		f.FolderWaits = Wait{Times: 12, Total: 12 * 52 * time.Minute, Longest: 3 * time.Hour}
		f.FoldersFirstRead, f.FoldersFirstOff = true, true
	})
	s, ok := folderQueue(in)
	if !ok || s.Kind != KindAuto {
		t.Fatalf("folderQueue off: %+v, %v", s, ok)
	}
	return s
}

func TestDecide(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	day := 24 * time.Hour
	good := ApplyFacts{Read: true, Apply: config.SuggestionsAuto}
	with := func(f func(*ApplyFacts)) ApplyFacts {
		g := good
		f(&g)
		return g
	}
	twice := []time.Time{ago(15 * time.Minute), now}
	file, task, folders := autoFile(t, "api/openapi.yaml"), autoTask(t, "#44", false), autoFolders(t)

	for _, tc := range []struct {
		name  string
		s     Suggestion
		seen  []time.Time
		facts ApplyFacts
		apply bool
		why   string
	}{
		{"one tick", file, []time.Time{now}, good, false, WhyNotHeldTwice},
		{"no tick", file, nil, good, false, WhyNotHeldTwice},
		{"two ticks under 15 minutes apart", file, []time.Time{ago(14*time.Minute + 59*time.Second), now}, good, false, WhyNotHeldTwice},
		{"two ticks 15 minutes apart", file, twice, good, true, WhyApplied},
		{"two ticks 15 minutes apart, rule 10", task, twice, good, true, WhyApplied},
		{"two ticks 15 minutes apart, rule 21", folders, twice, good, true, WhyApplied},
		{"rule 21, one tick", folders, []time.Time{now}, good, false, WhyNotHeldTwice},
		{"rule 21, locked above", folders, twice, with(func(f *ApplyFacts) { f.LockedAbove = true }), false, WhyLocked},
		{"rule 21, set by hand 29 days ago", folders, twice, with(func(f *ApplyFacts) { f.SetByHand = ago(29 * day) }), false, WhySetByHand},
		{"rule 21, undone 29 days ago: paused 30 days", folders, twice, with(func(f *ApplyFacts) { f.Undone = ago(29 * day) }), false, WhyUndone},
		{"rule 21, undone 31 days ago", folders, twice, with(func(f *ApplyFacts) { f.Undone = ago(31 * day) }), true, WhyApplied},
		{"three ticks, the last two too close", file, []time.Time{ago(time.Hour), ago(5 * time.Minute), now}, good, false, WhyNotHeldTwice},
		{"three ticks, the last two 15 minutes apart", file, []time.Time{ago(time.Hour), ago(15 * time.Minute), now}, good, true, WhyApplied},
		{"the last tick after now", file, []time.Time{now, now.Add(time.Hour)}, good, false, WhyNotHeldTwice},
		// try does everything auto does: the three changes still happen.
		{"try mode, rule 9", file, twice, with(func(f *ApplyFacts) { f.Apply = config.SuggestionsTry }), true, WhyApplied},
		{"try mode, rule 10", task, twice, with(func(f *ApplyFacts) { f.Apply = config.SuggestionsTry }), true, WhyApplied},
		{"try mode, rule 21", folders, twice, with(func(f *ApplyFacts) { f.Apply = config.SuggestionsTry }), true, WhyApplied},
		// Offered try measures the two changes that can be switched by day
		// with a trial first; a task handed out first is still made.
		{"tried, rule 9", file, twice, with(func(f *ApplyFacts) { f.Apply, f.Tried = config.SuggestionsTry, true }), false, WhyTried},
		{"tried, rule 21", folders, twice, with(func(f *ApplyFacts) { f.Apply, f.Tried = config.SuggestionsTry, true }), false, WhyTried},
		{"tried, rule 10", task, twice, with(func(f *ApplyFacts) { f.Apply, f.Tried = config.SuggestionsTry, true }), true, WhyApplied},
		{"tried, locked above", file, twice, with(func(f *ApplyFacts) { f.Apply, f.Tried, f.LockedAbove = config.SuggestionsTry, true, true }), false, WhyLocked},
		{"try written with capitals and spaces", file, twice, with(func(f *ApplyFacts) { f.Apply = " TRY " }), true, WhyApplied},
		{"try mode, one tick", file, []time.Time{now}, with(func(f *ApplyFacts) { f.Apply = config.SuggestionsTry }), false, WhyNotHeldTwice},
		{"try mode, locked above", file, twice, with(func(f *ApplyFacts) { f.Apply = config.SuggestionsTry; f.LockedAbove = true }), false, WhyLocked},
		{"unreadable facts that say try", file, twice, ApplyFacts{Apply: config.SuggestionsTry}, false, WhyNotRead},
		{"ask mode", file, twice, with(func(f *ApplyFacts) { f.Apply = config.SuggestionsAsk }), false, WhyAskSet},
		{"mode not known", file, twice, with(func(f *ApplyFacts) { f.Apply = "always" }), false, WhyAskSet},
		{"mode not set", file, twice, with(func(f *ApplyFacts) { f.Apply = "" }), false, WhyAskSet},
		{"locked above", file, twice, with(func(f *ApplyFacts) { f.LockedAbove = true }), false, WhyLocked},
		{"set by hand 29 days ago", file, twice, with(func(f *ApplyFacts) { f.SetByHand = ago(29 * day) }), false, WhySetByHand},
		{"set by hand 31 days ago", file, twice, with(func(f *ApplyFacts) { f.SetByHand = ago(31 * day) }), true, WhyApplied},
		{"set by hand after now", file, twice, with(func(f *ApplyFacts) { f.SetByHand = now.Add(time.Hour) }), false, WhySetByHand},
		{"undone 29 days ago", task, twice, with(func(f *ApplyFacts) { f.Undone = ago(29 * day) }), false, WhyUndone},
		{"undone 31 days ago", task, twice, with(func(f *ApplyFacts) { f.Undone = ago(31 * day) }), true, WhyApplied},
		{"unreadable facts", file, twice, ApplyFacts{}, false, WhyNotRead},
		{"unreadable facts that say auto", file, twice, ApplyFacts{Apply: config.SuggestionsAuto}, false, WhyNotRead},
		{"an ask suggestion", Suggestion{ID: SuggestPeopleWait, Kind: KindAsk}, twice, good, false, WhyNotAuto},
		{"a done suggestion", Suggestion{ID: SuggestIdleRuns, Kind: KindDone}, twice, good, false, WhyNotAuto},
		{"auto kind on another rule", Suggestion{ID: SuggestPeopleWait, Kind: KindAuto}, twice, good, false, WhyNotAuto},
		{"generated file (ask)", autoFile(t, "go.sum"), twice, good, false, WhyNotAuto},
		{"a pull request blocker", autoTask(t, "#45", true), twice, good, false, WhyNotAuto},
	} {
		apply, why := Decide(tc.s, tc.seen, tc.facts, now)
		if apply != tc.apply || why != tc.why {
			t.Errorf("%s: Decide = %v, %q; want %v, %q", tc.name, apply, why, tc.apply, tc.why)
		}
	}
}

// Target says what each auto row changes, and nothing for a file or task it
// can't read.
func TestTarget(t *testing.T) {
	t.Parallel()
	if got, ok := Target(autoFile(t, "api/openapi.yaml")); !ok || got != (AutoTarget{Setting: TargetOneAtATime, Path: "api/openapi.yaml"}) {
		t.Errorf("rule 9: %+v, %v", got, ok)
	}
	if got, ok := Target(autoTask(t, "#44", false)); !ok || got != (AutoTarget{Setting: TargetFirst, Ref: "#44"}) {
		t.Errorf("rule 10: %+v, %v", got, ok)
	}
	if got, ok := Target(autoTask(t, "LIN-482", false)); !ok || got.Ref != "LIN-482" {
		t.Errorf("rule 10, another tracker: %+v, %v", got, ok)
	}
	if got, ok := Target(autoFolders(t)); !ok || got != (AutoTarget{Setting: TargetFoldersFirst}) || got.Key() != "on" {
		t.Errorf("rule 21: %+v, %v", got, ok)
	}
	for name, s := range map[string]Suggestion{
		"rule 21 where it is on or unread": func() Suggestion {
			s := autoFolders(t)
			s.Kind = KindDone
			return s
		}(),
		"file with a space": autoFile(t, "my file.go"),
		"file from the top": autoFile(t, "/etc/passwd"),
		"no file":           {ID: SuggestFileClash, Kind: KindAuto},
		"task ref unreadable": func() Suggestion {
			s := autoTask(t, "#44", false)
			s.HostRef = "#44; rm"
			return s
		}(),
		"no task": {ID: SuggestWaitsOnTask, Kind: KindAuto, HostLink: HostTask},
	} {
		if got, ok := Target(s); ok {
			t.Errorf("%s: %+v, want none", name, got)
		}
	}
	if FirstFor != 7*24*time.Hour {
		t.Errorf("FirstFor = %v, want 7 days", FirstFor)
	}
}
