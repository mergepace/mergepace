package runner

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
)

var (
	agentsProblem = Problem{Target: Target{Setting: config.TrialAgents}, Source: SourceRoomForMore, Waited: 2 * time.Hour}
	folderProblem = Problem{Target: Target{Setting: config.TrialMaxOpenPerFolder}, Source: SourceFolderQueue, Waited: 3 * time.Hour}
	firstProblem  = Problem{Target: Target{Setting: SettingFoldersFirst}, Source: SourceFolderQueue, Waited: 4 * time.Hour}
	clashProblem  = Problem{Target: Target{Setting: SettingOneAtATime, Path: "internal/web/server.go"}, Source: SourceFileClash, Waited: 5 * time.Hour}
)

// The problem with the most waiting goes first; one whose trial can't
// start gives way to the next; still one trial at a time.
func TestMostWaitingFirst(t *testing.T) {
	t.Parallel()
	r, st, src := newRun(t)
	src.problems = []Problem{reviewersProblem, agentsProblem}
	run(t, r, start)
	tr := st.only(t)
	if tr.Setting != config.TrialAgents || tr.Goal != GoalTaskTime || tr.Source != SourceRoomForMore ||
		tr.ChangeKey != "agents:2->3" || string(tr.Old) != "2" || string(tr.New) != "3" {
		t.Fatalf("trial %+v", tr)
	}
	run(t, r, start.Add(time.Hour))
	st.only(t)

	r, st, src = newRun(t)
	src.problems = []Problem{reviewersProblem, agentsProblem}
	at := tryFacts()
	at.Range.Most = 2 // agents can't go up: reviewers are tried instead
	src.bySetting = map[string]Facts{config.TrialAgents: at}
	run(t, r, start)
	if tr := st.only(t); tr.Setting != config.TrialReviewParallel {
		t.Fatalf("trial of %s, want reviewers at once", tr.Setting)
	}
}

// The most open pull requests per folder is tried one lower, as the
// folder_queue rule asks.
func TestFolderNumberGoesDown(t *testing.T) {
	t.Parallel()
	r, st, src := newRun(t)
	src.problems = []Problem{folderProblem}
	run(t, r, start)
	if tr := st.only(t); tr.ChangeKey != "max_open_per_folder:2->1" || string(tr.New) != "1" || tr.Goal != GoalTaskTime {
		t.Fatalf("trial %+v", tr)
	}
	for _, c := range []struct {
		number    string
		saved     int
		rg        config.TrialRange
		want      int
		wantOK    bool
		rangeRead bool
	}{
		{config.TrialMaxOpenPerFolder, 2, config.TrialRange{Fewest: 1, Most: 4}, 1, true, true},
		{config.TrialMaxOpenPerFolder, 4, config.TrialRange{Fewest: 1, Most: 2}, 2, true, true},
		{config.TrialMaxOpenPerFolder, 1, config.TrialRange{Fewest: 1, Most: 4}, 0, false, true},
		{config.TrialMaxOpenPerFolder, 3, config.TrialRange{Fewest: 3, Most: 4}, 0, false, true},
		{config.TrialAgents, 8, config.TrialRange{Fewest: 4, Most: 16}, 9, true, true},
		{config.TrialAgents, 100, config.TrialRange{Fewest: 4, Most: 100}, 0, false, true},
		{config.TrialAgents, 8, config.TrialRange{Fewest: 4, Most: 16}, 0, false, false},
		{"other", 2, config.TrialRange{Fewest: 1, Most: 4}, 0, false, true},
	} {
		if got, ok := NewValue(c.number, c.saved, c.rg, c.rangeRead); got != c.want || ok != c.wantOK {
			t.Errorf("%+v: got %d %v", c, got, ok)
		}
	}
}

// Each number's value is laid only over its own setting.
func TestValueOfEachNumber(t *testing.T) {
	t.Parallel()
	first := start.Truncate(day).Add(day)
	n := 0
	for learn.DaySide(7, n) != learn.SideNew {
		n++
	}
	onNew := first.Add(time.Duration(n)*day + time.Hour)
	tr := learn.Trial{State: stateTrying, Setting: config.TrialAgents, Old: raw(8), New: raw(9), Seed: 7, Ends: first.Add(learn.TrialDays * day)}
	if v := Value(tr, config.TrialAgents, 8, onNew); v != 9 {
		t.Fatalf("agents: %d", v)
	}
	if v := Value(tr, config.TrialReviewParallel, 8, onNew); v != 8 {
		t.Fatalf("reviewers under a trial of agents: %d", v)
	}
	tr.New = raw(101)
	if v := Value(tr, config.TrialAgents, 8, onNew); v != 8 {
		t.Fatalf("agents out of limits: %d", v)
	}
	tr = learn.Trial{State: stateTrying, Setting: config.TrialMaxOpenPerFolder, Old: raw(2), New: raw(1), Seed: 7, Ends: first.Add(learn.TrialDays * day)}
	if v := Value(tr, config.TrialMaxOpenPerFolder, 2, onNew); v != 1 {
		t.Fatalf("per folder: %d", v)
	}
}

// The two changes Mergepace already makes are measured day by day: laid
// on the new days only, ended when made in the meantime, saved when kept.
func TestAutoChangesMeasured(t *testing.T) {
	t.Parallel()
	off := tryFacts()
	off.Saved, off.RangeOK = 0, false // no range needed
	r, st, src := newRun(t)
	src.facts, src.problems = off, []Problem{folderProblem, firstProblem}
	run(t, r, start)
	tr := st.only(t)
	if tr.Setting != SettingFoldersFirst || tr.ChangeKey != "routing.folders_first:on" || string(tr.New) != "true" || tr.Goal != GoalTaskTime {
		t.Fatalf("trial %+v", tr)
	}
	newDays := 0
	for n := 0; n < learn.TrialDays; n++ {
		at := FirstDay(tr).Add(time.Duration(n)*day + time.Hour)
		_, on := On(tr, SettingFoldersFirst, at)
		if on != (learn.DaySide(tr.Seed, n) == learn.SideNew) {
			t.Fatalf("day %d: on %v", n, on)
		}
		if on {
			newDays++
		}
		if _, other := On(tr, SettingOneAtATime, at); other {
			t.Fatal("laid over another setting")
		}
	}
	if newDays != 7 {
		t.Fatalf("%d new days", newDays)
	}
	if _, on := On(tr, SettingFoldersFirst, tr.Ends); on {
		t.Fatal("laid after the end")
	}
	src.days = func(n int, s learn.Side) Day {
		flow := int64(36000 + 600*(n/2))
		if s == learn.SideNew {
			flow = flow * 6 / 10
		}
		return Day{FlowSeconds: 4 * flow, Merged: 4, Reviewed: 4}
	}
	run(t, r, tr.Ends)
	run(t, r, tr.Ends.Add(WatchFor))
	if got := st.only(t); got.State != stateKept || len(src.saves) != 1 || src.saves[0] != (saving{Target{Setting: SettingFoldersFirst}, 1}) {
		t.Fatalf("kept: %s, saves %+v", got.State, src.saves)
	}

	// One pull request at a time for a file: the file is laid; an admin
	// adding it meanwhile ends the trial.
	r, st, src = newRun(t)
	src.facts, src.problems = off, []Problem{clashProblem}
	run(t, r, start)
	tr = st.only(t)
	var p string
	if json.Unmarshal(tr.New, &p) != nil || p != clashProblem.Path || tr.ChangeKey != "routing.one_at_a_time:internal/web/server.go" {
		t.Fatalf("trial %+v", tr)
	}
	for n := 0; n < learn.TrialDays; n++ {
		if path, on := On(tr, SettingOneAtATime, FirstDay(tr).Add(time.Duration(n)*day)); on && path != clashProblem.Path {
			t.Fatalf("path %q", path)
		}
	}
	src.set(func(f *Facts) { f.Saved = 1 })
	run(t, r, start.Add(3*day))
	if got := st.only(t); got.State != stateStopped || st.whys[got.ID].Code != EndSettingChange {
		t.Fatalf("made meanwhile: %s %+v", got.State, st.whys[got.ID])
	}

	// Already in force: nothing to measure.
	r, st, src = newRun(t)
	on := off
	on.Saved = 1
	src.facts, src.problems = on, []Problem{firstProblem}
	run(t, r, start)
	if len(st.trials) != 0 {
		t.Fatal("tried a change already in force")
	}
}

// keptAt is a kept trial of 2 to 3 reviewers at once that ended long
// before start.
func keptTrial(ago time.Duration) learn.Trial {
	ends := start.Add(-ago)
	return learn.Trial{ID: 1, Repo: repo, ChangeKey: ChangeKey(Target{Setting: config.TrialReviewParallel}, 2, 3), Setting: config.TrialReviewParallel,
		Source: SourceReviewerWait, Goal: GoalReviewerWait, State: stateKept, Old: raw(2), New: raw(3), Seed: 5,
		Started: ends.Add(-15 * day), Ends: ends}
}

// A kept number is compared once more, 30 days after it was kept: kept
// value in force on the new days, the value before it on the old days.
func TestLookAgain(t *testing.T) {
	t.Parallel()
	kept3 := tryFacts()
	kept3.Saved = 3

	// Not due yet: nothing starts (and no other trial of it).
	r, st, src := newRun(t)
	src.facts = kept3
	st.trials = []learn.Trial{keptTrial(WatchFor + LookAgainAfter - day)}
	run(t, r, start)
	if len(st.trials) != 1 {
		t.Fatal("looked again too soon")
	}

	// Due: the look again starts before any problem.
	r, st, src = newRun(t)
	src.facts, src.problems = kept3, []Problem{agentsProblem}
	st.trials = []learn.Trial{keptTrial(WatchFor + LookAgainAfter)}
	run(t, r, start)
	if len(st.trials) != 2 {
		t.Fatalf("%d trials", len(st.trials))
	}
	again := st.trials[1]
	if again.Source != SourceLookAgain || again.Setting != config.TrialReviewParallel || string(again.Old) != "2" || string(again.New) != "3" {
		t.Fatalf("look again %+v", again)
	}
	for n := 0; n < learn.TrialDays; n++ {
		at := FirstDay(again).Add(time.Duration(n)*day + time.Hour)
		want := 3
		if learn.DaySide(again.Seed, n) == learn.SideOld {
			want = 2
		}
		if v := Value(again, config.TrialReviewParallel, 3, at); v != want {
			t.Fatalf("day %d: %d, want %d", n, v, want)
		}
	}
	// No clear difference any more: the value before is put back.
	src.days = func(n int, _ learn.Side) Day { return Day{Waits: 5, WaitSeconds: 15000 + int64(n)} }
	run(t, r, again.Ends)
	run(t, r, again.Ends.Add(WatchFor))
	if got := st.trials[1]; got.State != stateDropped || len(src.saves) != 1 || src.saves[0].value != 2 {
		t.Fatalf("put back: %s, saves %+v", got.State, src.saves)
	}
	// Once only: the look again isn't looked at again.
	run(t, r, again.Ends.Add(WatchFor+day))
	if len(st.trials) != 3 || st.trials[2].Source == SourceLookAgain {
		t.Fatalf("trials after the look again: %+v", st.trials)
	}

	// Still better: kept, nothing saved.
	r, st, src = newRun(t)
	src.facts = kept3
	st.trials = []learn.Trial{keptTrial(WatchFor + LookAgainAfter)}
	run(t, r, start)
	again = st.trials[1]
	src.seed = again.Seed
	src.days = better
	run(t, r, again.Ends)
	run(t, r, again.Ends.Add(WatchFor))
	if got := st.trials[1]; got.State != stateKept || len(src.saves) != 0 {
		t.Fatalf("still better: %s, saves %+v", got.State, src.saves)
	}

	// An admin changed it since it was kept: left alone.
	for name, f := range map[string]func(*Facts){
		"by hand":     func(f *Facts) { f.ByHand = start.Add(-day) },
		"other value": func(f *Facts) { f.Saved = 4 },
	} {
		r, st, src = newRun(t)
		src.facts, src.problems = kept3, nil
		f(&src.facts)
		st.trials = []learn.Trial{keptTrial(WatchFor + LookAgainAfter)}
		run(t, r, start)
		if len(st.trials) != 1 {
			t.Errorf("%s: looked again", name)
		}
	}

	// Changed by hand during the look again: stopped, nothing put back.
	r, st, src = newRun(t)
	src.facts = kept3
	st.trials = []learn.Trial{keptTrial(WatchFor + LookAgainAfter)}
	run(t, r, start)
	again = st.trials[1]
	src.days = func(n int, _ learn.Side) Day { return Day{Waits: 5, WaitSeconds: 15000 + int64(n)} }
	run(t, r, again.Ends)
	src.set(func(f *Facts) { f.ByHand = again.Ends.Add(day) })
	run(t, r, again.Ends.Add(WatchFor))
	if got := st.trials[1]; got.State != stateStopped || len(src.saves) != 0 {
		t.Fatalf("changed during: %s, saves %+v", got.State, src.saves)
	}
}

// The time from a task's start to merged is the day's time in every part
// over its merges; a day with no merge has no value.
func TestTaskTimeGoal(t *testing.T) {
	t.Parallel()
	if v, ok := goalValue(GoalTaskTime, Day{FlowSeconds: 7200, Merged: 2, Waits: 1, WaitSeconds: 60}); !ok || v != 3600 {
		t.Fatalf("task time %v %v", v, ok)
	}
	if _, ok := goalValue(GoalTaskTime, Day{FlowSeconds: 7200}); ok {
		t.Fatal("a value with no merge")
	}
	if v, ok := goalValue(GoalReviewerWait, Day{FlowSeconds: 7200, Merged: 2, Waits: 3, WaitSeconds: 90}); !ok || v != 30 {
		t.Fatalf("reviewer wait %v %v", v, ok)
	}
}
