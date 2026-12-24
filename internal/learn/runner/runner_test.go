package runner

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
)

// memStore is learn.Store in memory, refusing a second open trial as the
// database does.
type memStore struct {
	mu     sync.Mutex
	trials []learn.Trial
	whys   map[int64]learn.Why
}

func (m *memStore) Open(_ context.Context, repo string) (learn.Trial, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.trials {
		if t.Repo == repo && (t.State == stateTrying || t.State == stateWatching) {
			return t, true, nil
		}
	}
	return learn.Trial{}, false, nil
}

func (m *memStore) Start(ctx context.Context, t learn.Trial) (learn.Trial, error) {
	if _, open, _ := m.Open(ctx, t.Repo); open {
		return learn.Trial{}, errors.New("already trying")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t.ID, t.State = int64(len(m.trials)+1), stateTrying
	m.trials = append(m.trials, t)
	return t, nil
}

func (m *memStore) Finish(_ context.Context, id int64, state string, why learn.Why, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.whys == nil {
		m.whys = map[int64]learn.Why{}
	}
	for i := range m.trials {
		if m.trials[i].ID == id {
			m.trials[i].State = state
			m.whys[id] = why
		}
	}
	return nil
}

func (m *memStore) Results(_ context.Context, repo string, limit int) ([]learn.Trial, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []learn.Trial
	for i := len(m.trials) - 1; i >= 0 && len(out) < limit; i-- {
		if m.trials[i].Repo == repo {
			out = append(out, m.trials[i])
		}
	}
	return out, nil
}

func (m *memStore) TriedSince(_ context.Context, repo, key string, since time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.trials {
		if t.Repo == repo && t.ChangeKey == key && (t.State == stateDropped || t.State == stateStopped) && !t.Ends.Before(since) {
			return true, nil
		}
	}
	return false, nil
}

func (m *memStore) only(t *testing.T) learn.Trial {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.trials) != 1 {
		t.Fatalf("%d trials, want 1", len(m.trials))
	}
	return m.trials[0]
}

// saving is one SaveKept call.
type saving struct {
	tg    Target
	value int
}

// fakeSource is a Source of fixed facts (the same for every setting
// unless bySetting has its own); days gives each day's numbers by its
// trial day and side.
type fakeSource struct {
	mu        sync.Mutex
	facts     Facts
	bySetting map[string]Facts
	factErr   error
	problems  []Problem
	days      func(n int, s learn.Side) Day
	seed      uint64
	first     time.Time
	saves     []saving
	saveErr   error
}

func (f *fakeSource) Facts(_ context.Context, _ string, tg Target, _ time.Time) (Facts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.bySetting[tg.Setting]; ok {
		return v, f.factErr
	}
	return f.facts, f.factErr
}

func (f *fakeSource) Problems(context.Context, string, time.Time) ([]Problem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.problems), nil
}

func (f *fakeSource) Days(_ context.Context, _ string, from, to time.Time) ([]Day, error) {
	var out []Day
	for at := from.Truncate(day); !at.After(to); at = at.Add(day) {
		n := int(at.Sub(f.first) / day)
		if f.days == nil {
			continue
		}
		d := f.days(n, learn.DaySide(f.seed, n))
		d.Day = at
		out = append(out, d)
	}
	return out, nil
}

func (f *fakeSource) SaveKept(_ context.Context, _ string, tg Target, v int, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saves = append(f.saves, saving{tg, v})
	return nil
}

// saved are the values saved, in order.
func (f *fakeSource) saved() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, len(f.saves))
	for i, s := range f.saves {
		out[i] = s.value
	}
	return out
}

func (f *fakeSource) set(fn func(*Facts)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.facts)
}

const repo = "acme/app"

// reviewersProblem is the Report's reviewer_wait rule where more
// reviewers would help.
var reviewersProblem = Problem{Target: Target{Setting: config.TrialReviewParallel}, Source: SourceReviewerWait, Waited: time.Hour}

var start = time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)

func tryFacts() Facts {
	return Facts{Apply: config.SuggestionsTry, Offered: true, Range: config.TrialRange{Fewest: 1, Most: 4}, RangeOK: true, Saved: 2}
}

func newRun(t *testing.T) (*Runner, *memStore, *fakeSource) {
	t.Helper()
	st := &memStore{}
	src := &fakeSource{facts: tryFacts(), problems: []Problem{reviewersProblem}, seed: 7, first: start.Truncate(day).Add(day)}
	return &Runner{Store: st, Source: src, Seed: func() uint64 { return 7 }}, st, src
}

func run(t *testing.T, r *Runner, now time.Time) time.Time {
	t.Helper()
	next, err := r.Run(context.Background(), repo, now)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func TestValue(t *testing.T) {
	t.Parallel()
	first := start.Truncate(day).Add(day)
	tr := learn.Trial{State: stateTrying, Setting: config.TrialReviewParallel, Old: json.RawMessage("2"), New: json.RawMessage("3"),
		Seed: 7, Started: start, Ends: first.Add(learn.TrialDays * day)}
	if v := Value(tr, config.TrialReviewParallel, 2, start); v != 2 {
		t.Fatalf("before day 0: %d", v)
	}
	newDays, oldDays := 0, 0
	for n := 0; n < learn.TrialDays; n++ {
		at := first.Add(time.Duration(n)*day + 5*time.Hour)
		want := 2
		if learn.DaySide(7, n) == learn.SideNew {
			want, newDays = 3, newDays+1
		} else {
			oldDays++
		}
		if v := Value(tr, config.TrialReviewParallel, 2, at); v != want {
			t.Fatalf("day %d: %d, want %d", n, v, want)
		}
	}
	if newDays != 7 || oldDays != 7 {
		t.Fatalf("new days %d, old %d", newDays, oldDays)
	}
	onNew := first
	for n := 0; learn.DaySide(7, n) != learn.SideNew; n++ {
		onNew = first.Add(time.Duration(n+1) * day)
	}
	if Value(tr, config.TrialReviewParallel, 2, onNew) != 3 {
		t.Fatal("not new on a new day")
	}
	for name, mod := range map[string]func(*learn.Trial){
		"watching":          func(x *learn.Trial) { x.State = stateWatching },
		"kept":              func(x *learn.Trial) { x.State = stateKept },
		"other setting":     func(x *learn.Trial) { x.Setting = config.TrialAgents },
		"unreadable new":    func(x *learn.Trial) { x.New = json.RawMessage(`"x"`) },
		"no new":            func(x *learn.Trial) { x.New = nil },
		"new out of limits": func(x *learn.Trial) { x.New = json.RawMessage("51") },
		"unreadable old":    func(x *learn.Trial) { x.Old = json.RawMessage("{") },
		"past the end":      func(x *learn.Trial) { x.Ends = onNew },
		"zero trial":        func(x *learn.Trial) { *x = learn.Trial{} },
	} {
		x := tr
		mod(&x)
		if v := Value(x, config.TrialReviewParallel, 2, onNew); v != 2 {
			t.Errorf("%s: %d, want the saved 2", name, v)
		}
	}
	if v := Value(tr, config.TrialReviewParallel, 5, onNew); v != 5 {
		t.Fatalf("saved changed since the start: %d, want 5", v)
	}
}

func TestNewValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		saved  int
		rg     config.TrialRange
		ok     bool
		want   int
		wantOK bool
	}{
		{2, config.TrialRange{Fewest: 1, Most: 4}, true, 3, true},
		{2, config.TrialRange{Fewest: 4, Most: 6}, true, 4, true},  // double
		{2, config.TrialRange{Fewest: 5, Most: 6}, true, 0, false}, // more than double
		{3, config.TrialRange{Fewest: 1, Most: 3}, true, 0, false}, // at the most already
		{2, config.TrialRange{Fewest: 1, Most: 4}, false, 0, false},
		{0, config.TrialRange{Fewest: 1, Most: 4}, true, 0, false},
		{1, config.TrialRange{Fewest: 1, Most: 4}, true, 2, true},
	} {
		if got, ok := NewValue(config.TrialReviewParallel, c.saved, c.rg, c.ok); got != c.want || ok != c.wantOK {
			t.Errorf("%+v: got %d %v", c, got, ok)
		}
	}
}

func TestStartsOnlyWhenEverythingAllows(t *testing.T) {
	t.Parallel()
	for name, mod := range map[string]func(*fakeSource){
		"ask":           func(s *fakeSource) { s.facts.Apply = config.SuggestionsAsk },
		"auto":          func(s *fakeSource) { s.facts.Apply = config.SuggestionsAuto },
		"not offered":   func(s *fakeSource) { s.facts.Offered = false },
		"locked above":  func(s *fakeSource) { s.facts.LockedAbove = true },
		"paused":        func(s *fakeSource) { s.facts.Paused = true },
		"no range":      func(s *fakeSource) { s.facts.RangeOK = false },
		"at the most":   func(s *fakeSource) { s.facts.Range.Most = 2 },
		"rule not seen": func(s *fakeSource) { s.problems = nil },
	} {
		r, st, src := newRun(t)
		mod(src)
		if next := run(t, r, start); !next.Equal(start.Add(IdleEvery)) {
			t.Errorf("%s: next %v", name, next)
		}
		if len(st.trials) != 0 {
			t.Errorf("%s: started a trial", name)
		}
	}
	r, st, src := newRun(t)
	src.factErr = errors.New("settings can't be read")
	if _, err := r.Run(context.Background(), repo, start); err == nil || len(st.trials) != 0 {
		t.Fatalf("unreadable facts: %v, %d trials", err, len(st.trials))
	}

	r, st, _ = newRun(t)
	first := start.Truncate(day).Add(day)
	if next := run(t, r, start); !next.Equal(first) {
		t.Fatalf("next %v, want day 0 %v", next, first)
	}
	tr := st.only(t)
	if tr.ChangeKey != "review_parallel:2->3" || string(tr.Old) != "2" || string(tr.New) != "3" || tr.Seed != 7 ||
		!tr.Ends.Equal(first.Add(14*day)) || tr.Source != SourceReviewerWait || tr.Goal != GoalReviewerWait {
		t.Fatalf("trial %+v", tr)
	}
}

func TestNotAgainAfterDroppedOrKept(t *testing.T) {
	t.Parallel()
	r, st, _ := newRun(t)
	st.trials = []learn.Trial{{ID: 1, Repo: repo, ChangeKey: ChangeKey(Target{Setting: config.TrialReviewParallel}, 2, 3), Setting: config.TrialReviewParallel, State: stateDropped, Ends: start.Add(-80 * day)}}
	run(t, r, start)
	if len(st.trials) != 1 {
		t.Fatal("tried again within 90 days")
	}
	run(t, r, start.Add(11*day))
	if len(st.trials) != 2 {
		t.Fatal("not tried after 90 days")
	}

	r, st, _ = newRun(t)
	st.trials = []learn.Trial{{ID: 1, Repo: repo, ChangeKey: ChangeKey(Target{Setting: config.TrialReviewParallel}, 1, 2), Setting: config.TrialReviewParallel, State: stateKept, Ends: start.Add(-20 * day)}}
	run(t, r, start)
	if len(st.trials) != 1 {
		t.Fatal("tried again within 30 days of a kept change")
	}
	run(t, r, start.Add(18*day))
	if len(st.trials) != 2 {
		t.Fatal("kept change not looked at again after 30 days")
	}
}

func TestOneTrialAtATime(t *testing.T) {
	t.Parallel()
	r, st, src := newRun(t)
	st.trials = []learn.Trial{{ID: 1, Repo: repo, Setting: config.TrialAgents, State: stateTrying, Ends: start.Add(day)}}
	run(t, r, start)
	if len(st.trials) != 1 {
		t.Fatal("started a second trial next to another number's")
	}
	// Two copies: each runner starts, the store keeps one.
	r2 := &Runner{Store: st, Source: src, Seed: func() uint64 { return 9 }}
	st.trials = nil
	var wg sync.WaitGroup
	for _, x := range []*Runner{r, r2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := x.Run(context.Background(), repo, start); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	st.only(t)
}

func TestEndsAtOnce(t *testing.T) {
	t.Parallel()
	for code, mod := range map[string]func(*Facts){
		EndNotTry:        func(f *Facts) { f.Apply = config.SuggestionsAuto },
		EndNotOffered:    func(f *Facts) { f.Offered = false },
		EndLockedAbove:   func(f *Facts) { f.LockedAbove = true },
		EndPaused:        func(f *Facts) { f.Paused = true },
		EndSettingChange: func(f *Facts) { f.ByHand = start.Add(2 * day) },
		EndOutOfRange:    func(f *Facts) { f.Range.Most = 2 },
	} {
		r, st, src := newRun(t)
		run(t, r, start)
		src.set(mod)
		run(t, r, start.Add(3*day))
		if tr := st.only(t); tr.State != stateStopped || st.whys[tr.ID].Code != code {
			t.Errorf("%s: %s %q", code, tr.State, st.whys[tr.ID].Code)
		}
	}
	r, st, src := newRun(t)
	run(t, r, start)
	src.set(func(f *Facts) { f.Saved = 4 })
	run(t, r, start.Add(3*day))
	if tr := st.only(t); tr.State != stateStopped || st.whys[tr.ID].Code != EndSettingChange {
		t.Fatalf("saved value changed: %s %+v", tr.State, st.whys[tr.ID])
	}
}

func TestStopsOnTwoBreaksOfTheNewSide(t *testing.T) {
	t.Parallel()
	r, st, src := newRun(t)
	run(t, r, start)
	src.days = func(n int, s learn.Side) Day {
		if s == learn.SideOld {
			return Day{Breaks: 3} // the old side's breaks don't stop it
		}
		return Day{}
	}
	run(t, r, start.Add(5*day))
	if tr := st.only(t); tr.State != stateTrying {
		t.Fatalf("stopped on the old side's breaks: %s", tr.State)
	}
	src.days = func(n int, s learn.Side) Day {
		if s == learn.SideNew && n < 4 {
			return Day{Breaks: 1}
		}
		return Day{}
	}
	run(t, r, start.Add(5*day))
	if tr := st.only(t); tr.State != stateStopped || st.whys[tr.ID].Code != "stopped_broke_main" {
		t.Fatalf("%s %+v", tr.State, st.whys[tr.ID])
	}
}

// better is a history where the new days' reviews wait 30% less.
func better(n int, s learn.Side) Day {
	wait := int64(3000 + 300*(n/2))
	if s == learn.SideNew {
		wait = wait * 7 / 10
	}
	return Day{Waits: 5, WaitSeconds: 5 * wait, Merged: 4, Reviewed: 4, Asked: 1}
}

func TestWatchesThenDecidesOnce(t *testing.T) {
	t.Parallel()
	r, st, src := newRun(t)
	run(t, r, start)
	src.days = better
	tr := st.only(t)
	if next := run(t, r, tr.Ends.Add(-time.Hour)); !next.Equal(tr.Ends) {
		t.Fatalf("on the last day: next %v", next)
	}
	if next := run(t, r, tr.Ends); !next.Equal(tr.Ends.Add(WatchFor)) || st.only(t).State != stateWatching {
		t.Fatalf("after the last day: next %v, %s", next, st.only(t).State)
	}
	if next := run(t, r, tr.Ends.Add(3*day)); !next.Equal(tr.Ends.Add(WatchFor)) || len(src.saved()) != 0 {
		t.Fatalf("while watching: next %v, saved %v", next, src.saved())
	}
	src.saveErr = errors.New("database down")
	if _, err := r.Run(context.Background(), repo, tr.Ends.Add(WatchFor)); err == nil || st.only(t).State != stateWatching {
		t.Fatalf("a failed save must leave it watching: %v %s", err, st.only(t).State)
	}
	src.saveErr = nil
	run(t, r, tr.Ends.Add(WatchFor))
	if got := st.only(t); got.State != stateKept || len(src.saved()) != 1 || src.saved()[0] != 3 {
		t.Fatalf("kept: %s, saved %v", got.State, src.saved())
	}
	run(t, r, tr.Ends.Add(WatchFor+day))
	if len(src.saved()) != 1 || len(st.trials) != 1 {
		t.Fatalf("decided twice: saved %v, %d trials", src.saved(), len(st.trials))
	}
}

func TestDroppedOrChangedNeverSaves(t *testing.T) {
	t.Parallel()
	// No real difference: dropped, nothing saved.
	r, st, src := newRun(t)
	run(t, r, start)
	src.days = func(n int, _ learn.Side) Day { return Day{Waits: 5, WaitSeconds: 15000 + int64(n)} }
	tr := st.only(t)
	run(t, r, tr.Ends)
	run(t, r, tr.Ends.Add(WatchFor))
	if got := st.only(t); got.State != stateDropped || len(src.saved()) != 0 {
		t.Fatalf("no difference: %s, saved %v", got.State, src.saved())
	}
	// Better, but an admin changed the setting while it was watched.
	r, st, src = newRun(t)
	run(t, r, start)
	src.days = better
	tr = st.only(t)
	run(t, r, tr.Ends)
	src.set(func(f *Facts) { f.ByHand = tr.Ends.Add(day) })
	run(t, r, tr.Ends.Add(WatchFor))
	if got := st.only(t); got.State != stateStopped || len(src.saved()) != 0 {
		t.Fatalf("changed while watched: %s, saved %v", got.State, src.saved())
	}
	// Better, but merges of the new side were undone.
	r, st, src = newRun(t)
	run(t, r, start)
	src.days = func(n int, s learn.Side) Day {
		d := better(n, s)
		if s == learn.SideNew && n < 4 {
			d.Undone = 1
		}
		return d
	}
	tr = st.only(t)
	run(t, r, tr.Ends)
	run(t, r, tr.Ends.Add(WatchFor))
	if got := st.only(t); got.State != stateDropped || st.whys[got.ID].Code != "undone" || len(src.saved()) != 0 {
		t.Fatalf("undone: %s %+v, saved %v", got.State, st.whys[got.ID], src.saved())
	}
}

func TestRestartCarriesOn(t *testing.T) {
	t.Parallel()
	r, st, src := newRun(t)
	run(t, r, start)
	tr := st.only(t)
	mid := FirstDay(tr).Add(6*day + time.Hour)
	before := Value(tr, config.TrialReviewParallel, 2, mid)
	// A new runner (a restart, or another copy) with a different seed
	// source reads the saved trial: the same days, the same value.
	again := &Runner{Store: st, Source: src, Seed: func() uint64 { return 99 }}
	if next := run(t, again, mid); !next.Equal(mid.Add(TryingEvery)) {
		t.Fatalf("next %v", next)
	}
	got, _, _ := st.Open(context.Background(), repo)
	if got.Seed != tr.Seed || !got.Ends.Equal(tr.Ends) || Value(got, config.TrialReviewParallel, 2, mid) != before {
		t.Fatalf("not the same trial after a restart: %+v", got)
	}
}

func TestCompareGuardsAndTokens(t *testing.T) {
	t.Parallel()
	first := start.Truncate(day).Add(day)
	tr := learn.Trial{Seed: 7, Goal: GoalReviewerWait, Ends: first.Add(14 * day)}
	var days []Day
	for n := 0; n < learn.TrialDays; n++ {
		d := Day{Day: first.Add(time.Duration(n) * day), Waits: 2, WaitSeconds: 600, Merged: 2, Reviewed: 2, Tokens: 100, RunsReported: 7, Runs: 10}
		if learn.DaySide(7, n) == learn.SideNew {
			d.Asked, d.Tokens = 1, 300
		}
		days = append(days, d)
	}
	days = append(days, Day{Day: first.Add(-day), Breaks: 5}, Day{Day: first.Add(14 * day), Breaks: 5}, Day{Day: first, Breaks: 5})
	pairs, g := compare(tr, days)
	if len(pairs) != 7 || !pairs[0].HasNew || !pairs[0].HasOld || pairs[0].New != 300 {
		t.Fatalf("pairs %+v", pairs)
	}
	if g.NewBreaks+g.OldBreaks != 0 {
		t.Fatalf("days outside the trial or twice counted: %+v", g)
	}
	if g.NewAsked != 0.5 || g.OldAsked != 0 || !g.TokensKnown || g.NewTokens != 150 || g.OldTokens != 50 {
		t.Fatalf("guards %+v", g)
	}
	for i := range days {
		days[i].RunsReported = 6
	}
	if _, g := compare(tr, days); g.TokensKnown {
		t.Fatal("tokens known with 60% of runs reporting")
	}
}
