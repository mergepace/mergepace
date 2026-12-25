package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
)

// JobName is the runner's job on the due-work scheduler, and its saved
// rows: keep it the same between versions.
const JobName = "learning trials"

// How often the job looks at a repository, and the design's periods.
const (
	// TryingEvery is how often a trying trial is looked at: its stops
	// (two merges that broke main, a pause, a lock above) come from saved
	// facts the stats worker and the settings write.
	TryingEvery = time.Hour
	// IdleEvery is how often a repository with no trial of its own is
	// looked at for one to start. Only Mergepace's own saved facts are
	// read, never the code host.
	IdleEvery = 6 * time.Hour
	// WatchFor is how long merges are watched after the last day, for the
	// undone count, before the trial is decided.
	WatchFor = 7 * day
	// NotAgainFor is how long a change dropped, stopped or undone isn't
	// tried again in a repository.
	NotAgainFor = 90 * day
	// LookAgainAfter is how long after it was kept a kept change is looked
	// at again: until then no other trial of the same number starts.
	LookAgainAfter = 30 * day
	// resultsRead is how many saved trials are read for a kept one.
	resultsRead = 20
)

// Why codes of a trial ended at once (learn.Why.Code), besides the
// arithmetic's own.
const (
	EndNotTry        = "not_try"         // suggestions.apply isn't try any more
	EndNotOffered    = "not_offered"     // the server stopped offering try
	EndLockedAbove   = "locked_above"    // a level above locks the setting
	EndPaused        = "paused"          // everything is paused
	EndSettingChange = "setting_changed" // an admin changed the setting
	EndOutOfRange    = "out_of_range"    // the range no longer holds the value tried
)

// Facts are what the runner reads about one thing a trial changes in a
// repository's settings, all saved.
type Facts struct {
	// Apply is suggestions.apply in force (config.SuggestionsTry …).
	Apply string
	// Offered is whether the server offers try to the repository's
	// organization (config.Config.TryOffered).
	Offered bool
	// Range is the number's range in force and RangeOK whether it may be
	// tried (config.TrialRanges.Range); not used for the changes
	// Mergepace already makes.
	Range   config.TrialRange
	RangeOK bool
	// LockedAbove is whether a level above the repository locks the
	// setting (locked or only stricter).
	LockedAbove bool
	// Paused is whether everything is paused in the repository.
	Paused bool
	// Saved is the number as saved in the repository's settings (the most
	// agents at once: the most of "Agents at the same time"); for a change
	// Mergepace already makes, 1 when it is in force already, else 0.
	Saved int
	// ByHand is when a person last changed the setting (zero: never);
	// Mergepace's own changes don't count.
	ByHand time.Time
}

// Day is one UTC day's saved numbers of a repository.
type Day struct {
	Day time.Time // the UTC date
	// Waits is how many times a pull request waited for the reviewer agent,
	// and WaitSeconds how long in all.
	Waits       int
	WaitSeconds int64
	// FlowSeconds is the time spent that day in every part of a task, from
	// its start to merged: over Merged, the time a task took.
	FlowSeconds int64
	// Breaks is how many merges broke main; Merged how many pull requests
	// merged, and Undone how many of those were undone within 7 days.
	Breaks, Merged, Undone int
	// Reviewed is how many pull requests were reviewed, and Asked how many
	// of them had changes asked.
	Reviewed, Asked int
	// Tokens is the usage reported, by RunsReported of Runs runs.
	Tokens             float64
	RunsReported, Runs int
}

// Source reads the saved facts the runner decides from and saves a kept
// value. Nothing it reads is the code host.
type Source interface {
	// Facts are the repository's settings for tg, as saved.
	Facts(ctx context.Context, repo string, tg Target, now time.Time) (Facts, error)
	// Problems are the problems the Report's rules name now that a trial
	// may help (reviewers at once: the reviewer_wait rule where more
	// reviewers would help; the most agents: room_for_more; the most open
	// pull requests per folder: folder_queue with folders first on; and
	// the two changes Mergepace already makes, from their auto rules).
	Problems(ctx context.Context, repo string, now time.Time) ([]Problem, error)
	// Days are the repository's saved numbers of the UTC days from from
	// to to, both included.
	Days(ctx context.Context, repo string, from, to time.Time) ([]Day, error)
	// SaveKept saves value for tg at the repository's own level, by
	// Mergepace, as an ordinary change with its history and Undo (for a
	// change Mergepace already makes, value 1 makes it); because says why,
	// in words.
	SaveKept(ctx context.Context, repo string, tg Target, value int, because string) error
}

// Runner is the job. Seed, when set, picks a new trial's seed (tests);
// otherwise it is random.
type Runner struct {
	Store  learn.Store
	Source Source
	Seed   func() uint64
}

// errNotSet: the runner was made without its store or source.
var errNotSet = errors.New("learning trials: the runner has no store of trials or no saved facts to read")

// ErrNotKnown is a Source's answer for a repository whose saved facts can't
// be told without asking the code host, which the job never does: its ID or
// owner isn't kept in memory, as after a restart or while nobody uses it.
// That is no failure: Run looks again later.
var ErrNotKnown = errors.New("Mergepace doesn't have this repository's ID at hand, so its saved settings can't be read; it looks again later")

// Run is the job's run for repo (duework.Job.Run's signature): it starts,
// watches or ends repo's one trial and says when repo is next due. A read
// that fails is an error, so the scheduler tries again later; a trial left
// trying meanwhile still ends at its saved end. Facts that aren't known now
// (ErrNotKnown) are no error: repo is looked at again at its usual pace.
func (r *Runner) Run(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	if r == nil || r.Store == nil || r.Source == nil {
		return time.Time{}, errNotSet
	}
	now = now.UTC()
	t, open, err := r.Store.Open(ctx, repo)
	if err != nil {
		return time.Time{}, err
	}
	every, look := IdleEvery, r.maybeStart
	if open {
		every = TryingEvery
		look = func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
			return r.goOn(ctx, repo, t, now)
		}
	}
	next, err := look(ctx, repo, now)
	if errors.Is(err, ErrNotKnown) {
		return now.Add(every), nil
	}
	return next, err
}

// goOn watches or ends t, repo's open trial.
func (r *Runner) goOn(ctx context.Context, repo string, t learn.Trial, now time.Time) (time.Time, error) {
	if IsText(t) {
		return r.text(ctx, repo, t, now)
	}
	if !IsNumber(t.Setting) && !isAuto(t.Setting) {
		// Another kind of trial: one trial at a time.
		return now.Add(IdleEvery), nil
	}
	switch t.State {
	case stateTrying:
		return r.trying(ctx, repo, t, now)
	case stateWatching:
		return r.watching(ctx, repo, t, now)
	}
	return now.Add(IdleEvery), nil
}

// endCode is why t must end at once given f, "" when it may go on. The
// value laid on the days the saved value isn't in force must still be in
// the range: the new value, or for a look again the value before it.
func endCode(t learn.Trial, f Facts) string {
	switch {
	case f.Apply != config.SuggestionsTry:
		return EndNotTry
	case !f.Offered:
		return EndNotOffered
	case f.LockedAbove:
		return EndLockedAbove
	case f.Paused:
		return EndPaused
	case f.ByHand.After(t.Started):
		return EndSettingChange
	}
	if isAuto(t.Setting) {
		// Made in the meantime (by an admin, or Mergepace under auto).
		if f.Saved != 0 {
			return EndSettingChange
		}
		return ""
	}
	if b, _ := intOf(base(t)); f.Saved != b {
		return EndSettingChange
	}
	laid := t.New
	if lookAgain(t) {
		laid = t.Old
	}
	v, _ := intOf(laid)
	if !f.RangeOK || v < f.Range.Fewest || v > f.Range.Most {
		return EndOutOfRange
	}
	return ""
}

// trying looks at a trying trial: it ends at once on endCode or two merges
// that broke main on its new days, and moves to watching after its last day.
func (r *Runner) trying(ctx context.Context, repo string, t learn.Trial, now time.Time) (time.Time, error) {
	f, err := r.Source.Facts(ctx, repo, targetOf(t), now)
	if err != nil {
		return time.Time{}, err
	}
	if code := endCode(t, f); code != "" {
		return r.finish(ctx, t, stateStopped, learn.Why{Code: code}, now)
	}
	if first := FirstDay(t); !now.Before(first) {
		last := now
		if !now.Before(t.Ends) {
			last = t.Ends.Add(-day)
		}
		days, err := r.Source.Days(ctx, repo, first, last)
		if err != nil {
			return time.Time{}, err
		}
		_, g := compare(t, days)
		if g.NewBreaks >= learn.StopBreaks {
			_, why := learn.DecideDays(nil, true, g)
			return r.notKept(ctx, repo, t, stateStopped, why, now)
		}
	}
	if !now.Before(t.Ends) {
		if err := r.Store.Finish(ctx, t.ID, stateWatching, learn.Why{Code: stateWatching}, now); err != nil {
			return time.Time{}, err
		}
		return t.Ends.Add(WatchFor), nil
	}
	if next := now.Add(TryingEvery); next.Before(t.Ends) {
		return next, nil
	}
	return t.Ends, nil
}

// watching decides a watched trial once its watch is over, by the fixed
// arithmetic (learn.DecideDays). A kept value is saved first, and only
// while nothing would have ended the trial; then the trial is finished,
// so a save that fails is tried again on the next run.
func (r *Runner) watching(ctx context.Context, repo string, t learn.Trial, now time.Time) (time.Time, error) {
	if due := t.Ends.Add(WatchFor); now.Before(due) {
		return due, nil
	}
	days, err := r.Source.Days(ctx, repo, FirstDay(t), t.Ends.Add(-day))
	if err != nil {
		return time.Time{}, err
	}
	pairs, g := compare(t, days)
	v, why := learn.DecideDays(pairs, true, g)
	switch v {
	case learn.Stopped:
		return r.notKept(ctx, repo, t, stateStopped, why, now)
	case learn.Kept:
	default:
		return r.notKept(ctx, repo, t, stateDropped, why, now)
	}
	f, err := r.Source.Facts(ctx, repo, targetOf(t), now)
	if err != nil {
		return time.Time{}, err
	}
	if code := endCode(t, f); code != "" {
		return r.finish(ctx, t, stateStopped, learn.Why{Code: code}, now)
	}
	if !lookAgain(t) {
		// A look again that passes keeps the value in force: nothing to save.
		nv, _ := intOf(t.New)
		if isAuto(t.Setting) {
			nv = 1
		}
		if err := r.Source.SaveKept(ctx, repo, targetOf(t), nv, KeptBecause(t, why)); err != nil {
			return time.Time{}, err
		}
	}
	return r.finish(ctx, t, stateKept, why, now)
}

// notKept ends t without keeping it, as the arithmetic says (why). A look
// again that no longer passes puts the value before the kept one back,
// with a line in the setting's history, and only while nothing would have
// ended the trial (an admin who changed the setting since is left alone).
// state is how t ends: dropped, or stopped.
func (r *Runner) notKept(ctx context.Context, repo string, t learn.Trial, state string, why learn.Why, now time.Time) (time.Time, error) {
	if lookAgain(t) {
		f, err := r.Source.Facts(ctx, repo, targetOf(t), now)
		if err != nil {
			return time.Time{}, err
		}
		if code := endCode(t, f); code != "" {
			return r.finish(ctx, t, stateStopped, learn.Why{Code: code}, now)
		}
		old, _ := intOf(t.Old)
		if err := r.Source.SaveKept(ctx, repo, targetOf(t), old, PutBackBecause(t)); err != nil {
			return time.Time{}, err
		}
	}
	return r.finish(ctx, t, state, why, now)
}

// finish saves how t ended and says when its repository is next due.
func (r *Runner) finish(ctx context.Context, t learn.Trial, state string, why learn.Why, now time.Time) (time.Time, error) {
	if err := r.Store.Finish(ctx, t.ID, state, why, now); err != nil {
		return time.Time{}, err
	}
	return now.Add(IdleEvery), nil
}

// maybeStart starts repo's next trial when try is in force and offered and
// nothing is paused: first the look again at a kept number that is due,
// then the problem the Report names with the most waiting that has a trial
// it may start (startable). Two server copies starting one at once: the
// store keeps one.
func (r *Runner) maybeStart(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	idle := now.Add(IdleEvery)
	results, err := r.Store.Results(ctx, repo, resultsRead)
	if err != nil {
		return time.Time{}, err
	}
	if t, ok, err := r.lookAgainDue(ctx, repo, results, now); err != nil || ok {
		if err != nil {
			return time.Time{}, err
		}
		return r.start(ctx, repo, t, now)
	}
	problems, err := r.Source.Problems(ctx, repo, now)
	if err != nil {
		return time.Time{}, err
	}
	slices.SortStableFunc(problems, func(a, b Problem) int { return cmp.Compare(b.Waited, a.Waited) })
	for _, p := range problems {
		t, ok, err := r.startable(ctx, repo, p, results, now)
		if err != nil {
			return time.Time{}, err
		}
		if ok {
			return r.start(ctx, repo, t, now)
		}
	}
	if next, ok, err := r.startLesson(ctx, repo, now); err != nil || ok {
		return next, err
	}
	return idle, nil
}

// allows reports whether f lets any trial start.
func allows(f Facts) bool {
	return f.Apply == config.SuggestionsTry && f.Offered && !f.LockedAbove && !f.Paused
}

// startable is the trial p may start, when every condition holds: try in
// force and offered, not paused, no lock above, a usable range that holds
// the new value (numbers) or the change not in force yet (the changes
// Mergepace already makes), no kept change of the setting in the last
// LookAgainAfter, and the change not dropped, stopped or undone in the
// last NotAgainFor.
func (r *Runner) startable(ctx context.Context, repo string, p Problem, results []learn.Trial, now time.Time) (learn.Trial, bool, error) {
	if !IsNumber(p.Setting) && !isAuto(p.Setting) {
		return learn.Trial{}, false, nil
	}
	f, err := r.Source.Facts(ctx, repo, p.Target, now)
	if err != nil || !allows(f) {
		return learn.Trial{}, false, err
	}
	t := learn.Trial{Repo: repo, Setting: p.Setting, Source: p.Source, Goal: goalOf(p.Setting), Started: now}
	if isAuto(p.Setting) {
		if f.Saved != 0 || (p.Setting == SettingOneAtATime && p.Path == "") {
			return learn.Trial{}, false, nil
		}
		t.Old, t.New = json.RawMessage("false"), json.RawMessage("true")
		if p.Setting == SettingOneAtATime {
			b, _ := json.Marshal(p.Path)
			t.Old, t.New = json.RawMessage(`""`), json.RawMessage(b)
		}
		t.ChangeKey = ChangeKey(p.Target, 0, 1)
	} else {
		nv, ok := NewValue(p.Setting, f.Saved, f.Range, f.RangeOK)
		if !ok {
			return learn.Trial{}, false, nil
		}
		t.Old, t.New, t.ChangeKey = raw(f.Saved), raw(nv), ChangeKey(p.Target, f.Saved, nv)
	}
	if keptLately(results, p.Setting, now) {
		return learn.Trial{}, false, nil
	}
	if tried, err := r.Store.TriedSince(ctx, repo, t.ChangeKey, now.Add(-NotAgainFor)); err != nil || tried {
		return learn.Trial{}, false, err
	}
	return t, true, nil
}

// lookAgainDue is the look again at repo's newest kept number when it is
// due: LookAgainAfter after it was kept, not looked at again yet, its kept
// value still the one saved, nobody changed the setting since it was kept,
// try still in force and the range still holding the value before it.
func (r *Runner) lookAgainDue(ctx context.Context, repo string, results []learn.Trial, now time.Time) (learn.Trial, bool, error) {
	for _, kept := range results {
		if kept.State != stateKept || lookAgain(kept) || !IsNumber(kept.Setting) {
			continue
		}
		keptAt := kept.Ends.Add(WatchFor)
		if now.Before(keptAt.Add(LookAgainAfter)) || looked(results, kept) {
			continue
		}
		f, err := r.Source.Facts(ctx, repo, targetOf(kept), now)
		if err != nil {
			return learn.Trial{}, false, err
		}
		nv, nok := intOf(kept.New)
		old, ook := intOf(kept.Old)
		if !allows(f) || !nok || !ook || f.Saved != nv || f.ByHand.After(keptAt) ||
			!f.RangeOK || old < f.Range.Fewest || old > f.Range.Most || !inLimits(kept.Setting, old) {
			// Left alone: an admin changed it since, or it can't be tried.
			continue
		}
		t := learn.Trial{Repo: repo, ChangeKey: againKey(kept), Setting: kept.Setting, Source: SourceLookAgain,
			Goal: kept.Goal, Old: kept.Old, New: kept.New, Started: now}
		return t, true, nil
	}
	return learn.Trial{}, false, nil
}

// looked reports whether results hold the look again at kept already.
func looked(results []learn.Trial, kept learn.Trial) bool {
	return slices.ContainsFunc(results, func(t learn.Trial) bool {
		return lookAgain(t) && t.ChangeKey == againKey(kept) && t.Started.After(kept.Started)
	})
}

// start saves t with its seed and its 14 days, from the next whole UTC day.
func (r *Runner) start(ctx context.Context, repo string, t learn.Trial, now time.Time) (time.Time, error) {
	first := now.Truncate(day).Add(day)
	t.Seed, t.Ends = r.seed(), first.Add(learn.TrialDays*day)
	if _, err := r.Store.Start(ctx, t); err != nil {
		// Another copy started one first: it goes on with that one.
		if _, open, oerr := r.Store.Open(ctx, repo); oerr == nil && open {
			return now.Add(TryingEvery), nil
		}
		return time.Time{}, err
	}
	return first, nil
}

// keptLately reports whether results hold a change of setting kept less
// than LookAgainAfter after its watch ended (a look again counts too).
func keptLately(results []learn.Trial, setting string, now time.Time) bool {
	return slices.ContainsFunc(results, func(t learn.Trial) bool {
		return t.State == stateKept && t.Setting == setting && now.Before(t.Ends.Add(WatchFor+LookAgainAfter))
	})
}

func (r *Runner) seed() uint64 {
	if r.Seed != nil {
		return r.Seed()
	}
	return rand.Uint64()
}
