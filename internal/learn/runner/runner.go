package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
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

// Where a trial of reviewers at once comes from, and its goal.
const (
	SourceReviewerWait = "report:reviewer_wait"
	GoalReviewerWait   = "reviewer_wait"
)

// Why codes of a trial ended at once (learn.Why.Code), besides the
// arithmetic's own.
const (
	EndNotTry        = "not_try"         // suggestions.apply isn't try any more
	EndNotOffered    = "not_offered"     // the server stopped offering try
	EndLockedAbove   = "locked_above"    // a level above locks reviewers at once
	EndPaused        = "paused"          // everything is paused
	EndSettingChange = "setting_changed" // an admin changed reviewers at once
	EndOutOfRange    = "out_of_range"    // the range no longer holds the new value
)

// Facts are what the runner reads about a repository's settings, all saved.
type Facts struct {
	// Apply is suggestions.apply in force (config.SuggestionsTry …).
	Apply string
	// Offered is whether the server offers try to the repository's
	// organization (config.Config.TryOffered).
	Offered bool
	// Range is the range of reviewers at once in force and RangeOK whether
	// it may be tried (config.TrialRanges.Range).
	Range   config.TrialRange
	RangeOK bool
	// LockedAbove is whether a level above the repository locks reviewers
	// at once (locked or only stricter).
	LockedAbove bool
	// Paused is whether everything is paused in the repository.
	Paused bool
	// Saved is reviewers at once as saved in the repository's settings.
	Saved int
	// ByHand is when a person last changed reviewers at once (zero: never);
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
	// Facts are the repository's settings as saved.
	Facts(ctx context.Context, repo string, now time.Time) (Facts, error)
	// Helps reports whether the Report's reviewer_wait rule shows and more
	// reviewers at once would help (the reviewer can be started, and no
	// start was held back by the daily budget or a launcher's limit).
	Helps(ctx context.Context, repo string, now time.Time) (bool, error)
	// Days are the repository's saved numbers of the UTC days from from
	// to to, both included.
	Days(ctx context.Context, repo string, from, to time.Time) ([]Day, error)
	// SaveKept saves value as reviewers at once at the repository's own
	// level, by Mergepace, as an ordinary change with its history and Undo;
	// because says why, in words.
	SaveKept(ctx context.Context, repo string, value int, because string) error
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

// Run is the job's run for repo (duework.Job.Run's signature): it starts,
// watches or ends repo's trial of reviewers at once and says when repo is
// next due. A read that fails is an error, so the scheduler tries again
// later; a trial left trying meanwhile still ends at its saved end.
func (r *Runner) Run(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	if r == nil || r.Store == nil || r.Source == nil {
		return time.Time{}, errNotSet
	}
	now = now.UTC()
	t, open, err := r.Store.Open(ctx, repo)
	if err != nil {
		return time.Time{}, err
	}
	if !open {
		return r.maybeStart(ctx, repo, now)
	}
	if t.Setting != config.TrialReviewParallel {
		// Another number's or text's trial: one trial at a time.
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

// endCode is why t must end at once given f, "" when it may go on.
func endCode(t learn.Trial, f Facts) string {
	old, _ := intOf(t.Old)
	nv, _ := intOf(t.New)
	switch {
	case f.Apply != config.SuggestionsTry:
		return EndNotTry
	case !f.Offered:
		return EndNotOffered
	case f.LockedAbove:
		return EndLockedAbove
	case f.Paused:
		return EndPaused
	case f.ByHand.After(t.Started) || f.Saved != old:
		return EndSettingChange
	case !f.RangeOK || nv < f.Range.Fewest || nv > f.Range.Most:
		return EndOutOfRange
	}
	return ""
}

// trying looks at a trying trial: it ends at once on endCode or two merges
// that broke main on its new days, and moves to watching after its last day.
func (r *Runner) trying(ctx context.Context, repo string, t learn.Trial, now time.Time) (time.Time, error) {
	f, err := r.Source.Facts(ctx, repo, now)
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
			return r.finish(ctx, t, stateStopped, why, now)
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
	case learn.Kept:
		f, err := r.Source.Facts(ctx, repo, now)
		if err != nil {
			return time.Time{}, err
		}
		if code := endCode(t, f); code != "" {
			return r.finish(ctx, t, stateStopped, learn.Why{Code: code}, now)
		}
		nv, _ := intOf(t.New)
		if err := r.Source.SaveKept(ctx, repo, nv, KeptBecause(t, why)); err != nil {
			return time.Time{}, err
		}
		return r.finish(ctx, t, stateKept, why, now)
	case learn.Stopped:
		return r.finish(ctx, t, stateStopped, why, now)
	}
	return r.finish(ctx, t, stateDropped, why, now)
}

// finish saves how t ended and says when its repository is next due.
func (r *Runner) finish(ctx context.Context, t learn.Trial, state string, why learn.Why, now time.Time) (time.Time, error) {
	if err := r.Store.Finish(ctx, t.ID, state, why, now); err != nil {
		return time.Time{}, err
	}
	return now.Add(IdleEvery), nil
}

// maybeStart starts a trial of reviewers at once in repo when every
// condition holds: try in force and offered, a usable range that holds the
// new value, no lock above, not paused, no kept change of it in the last
// LookAgainAfter, the change not dropped, stopped or undone in the last
// NotAgainFor, and the Report's rule showing more reviewers would help.
// Two server copies starting one at once: the store keeps one.
func (r *Runner) maybeStart(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	idle := now.Add(IdleEvery)
	f, err := r.Source.Facts(ctx, repo, now)
	if err != nil {
		return time.Time{}, err
	}
	if f.Apply != config.SuggestionsTry || !f.Offered || f.LockedAbove || f.Paused {
		return idle, nil
	}
	nv, ok := NewValue(f.Saved, f.Range, f.RangeOK)
	if !ok {
		return idle, nil
	}
	if kept, err := r.keptLately(ctx, repo, now); err != nil || kept {
		return idle, err
	}
	key := ChangeKey(f.Saved, nv)
	if tried, err := r.Store.TriedSince(ctx, repo, key, now.Add(-NotAgainFor)); err != nil || tried {
		return idle, err
	}
	if helps, err := r.Source.Helps(ctx, repo, now); err != nil || !helps {
		return idle, err
	}
	first := now.Truncate(day).Add(day) // day 0 is the next whole UTC day
	t := learn.Trial{Repo: repo, ChangeKey: key, Setting: config.TrialReviewParallel,
		Source: SourceReviewerWait, Goal: GoalReviewerWait,
		Old: json.RawMessage(strconv.Itoa(f.Saved)), New: json.RawMessage(strconv.Itoa(nv)),
		Seed: r.seed(), Started: now, Ends: first.Add(learn.TrialDays * day)}
	if _, err := r.Store.Start(ctx, t); err != nil {
		// Another copy started one first: it goes on with that one.
		if _, open, oerr := r.Store.Open(ctx, repo); oerr == nil && open {
			return now.Add(TryingEvery), nil
		}
		return time.Time{}, err
	}
	return first, nil
}

// keptLately reports whether repo kept a change of reviewers at once less
// than LookAgainAfter after its watch ended.
func (r *Runner) keptLately(ctx context.Context, repo string, now time.Time) (bool, error) {
	list, err := r.Store.Results(ctx, repo, resultsRead)
	if err != nil {
		return false, err
	}
	for _, t := range list {
		if t.State == stateKept && t.Setting == config.TrialReviewParallel && now.Before(t.Ends.Add(WatchFor+LookAgainAfter)) {
			return true, nil
		}
	}
	return false, nil
}

func (r *Runner) seed() uint64 {
	if r.Seed != nil {
		return r.Seed()
	}
	return rand.Uint64()
}

// NewValue is the value a trial of reviewers at once tries from saved: one
// more, or the range's fewest when that is more, inside the range and the
// design's "half to double the value in force". ok is false when there is
// no such value (no usable range, or saved isn't a whole number from 1).
func NewValue(saved int, rg config.TrialRange, rangeOK bool) (int, bool) {
	if !rangeOK || saved < 1 {
		return 0, false
	}
	v := max(saved+1, rg.Fewest)
	if v > rg.Most || v > 2*saved || v > config.MaxTrialReviewParallel {
		return 0, false
	}
	return v, true
}

// ChangeKey names the change from old to nv, so the same change isn't
// tried again for NotAgainFor.
func ChangeKey(old, nv int) string {
	return fmt.Sprintf("%s:%d->%d", config.TrialReviewParallel, old, nv)
}

// KeptBecause is why a kept value was saved, in words, for the setting's
// history.
func KeptBecause(t learn.Trial, why learn.Why) string {
	old, _ := intOf(t.Old)
	nv, _ := intOf(t.New)
	return fmt.Sprintf("kept after a trial: %d reviewers at once instead of %d. Reviews waited %s on the days it was on, %s on the others.",
		nv, old, minutes(why.NewValue), minutes(why.OldValue))
}

// minutes is a wait in seconds as whole minutes.
func minutes(sec float64) string {
	m := int(sec/60 + 0.5)
	if m == 1 {
		return "1 min"
	}
	return strconv.Itoa(m) + " min"
}
