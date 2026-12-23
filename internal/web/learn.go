package web

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// Wiring of "Mergepace tries changes and keeps what helps" (#553,
// docs/design/learning/README.md): the trial runner's job, the saved
// facts it reads (runner.Source) and the value of "Reviewers at once" the
// dispatcher lays over the saved one. The logic is internal/learn/runner;
// nothing here reads the code host.

// learnEvery is how often, outside requests mode, the server runs the
// trial job's due pairs (each repository says its own next time).
const learnEvery = 10 * time.Minute

// learnName is Mergepace's name on a kept value's line in What happened.
const learnName = "Mergepace (trial)"

// openTrials is the database's read of a repository's open trial
// (*store.DB).
type openTrials interface {
	OpenTrial(ctx context.Context, repo string) (store.TrialResult, bool, error)
}

// trialsOf is db's trials, when db keeps them.
func trialsOf(db LevelsStore) (openTrials, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	t, ok := db.(openTrials)
	return t, ok
}

// reviewersInForce is "Reviewers at once" for repo at now: saved, with
// repo's open trial laid over it (runner.Value). No trial, one that can't
// be read or no database: saved.
func reviewersInForce(ctx context.Context, db LevelsStore, repo string, saved int, now time.Time) int {
	if db == nil {
		return saved
	}
	trials, ok := trialsOf(db)
	if !ok {
		return saved
	}
	t, open, err := trials.OpenTrial(ctx, repo)
	if err != nil || !open {
		return saved
	}
	return runner.Value(t.Trial, saved, now)
}

// KeepLearning returns the trial job's loop on trials: it registers the
// job on the due-work scheduler for the repositories with saved settings,
// and outside requests mode runs its due pairs every learnEvery until ctx
// ends. Without a scheduler or saved settings it does nothing.
func (s *Server) KeepLearning(trials learn.Store) func(context.Context) {
	return func(ctx context.Context) {
		if s.Due == nil || s.Settings == nil || trials == nil {
			return
		}
		r := &runner.Runner{Store: trials, Source: learnSource{s}}
		err := s.Due.Register(duework.Job{
			Name:  runner.JobName,
			Repos: s.savedDeployRepos,
			Run: func(rctx context.Context, repo string, now time.Time) (next time.Time, err error) {
				safe.Step(rctx, runner.JobName, func() { next, err = r.Run(rctx, repo, now) })
				return next, err
			},
		})
		if err != nil {
			s.Log.Warn("learning trials: couldn't register its job", "err", err)
			return
		}
		if s.requestsMode() {
			<-ctx.Done()
			return
		}
		ctx = background(ctx, runner.JobName)
		t := time.NewTicker(learnEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := s.Due.RunJobs(ctx, time.Minute, runner.JobName); err != nil && ctx.Err() == nil {
				s.Log.Warn("learning trials: some saved facts couldn't be read; they are read again later", "err", err)
			}
		}
	}
}

// learnSource is runner.Source on this server's saved facts: the
// settings at levels, the pause, the saved stats, events and usage. Every
// read uses the repository IDs kept in memory, never the code host.
type learnSource struct{ s *Server }

var _ runner.Source = learnSource{}

// errLearnLoading: the saved settings are still loading.
var errLearnLoading = errors.New("saved settings are still loading")

func (l learnSource) Facts(ctx context.Context, repo string, now time.Time) (runner.Facts, error) {
	s := l.s
	ctx = keptIDsOnly(ctx)
	if s.Settings == nil || !s.settingsReady() {
		return runner.Facts{}, errLearnLoading
	}
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return runner.Facts{}, errors.New(note)
	}
	st, _, err := s.settingsChecked(ctx, repo)
	if err != nil {
		return runner.Facts{}, err
	}
	by, err := byHandAt(ctx, c, levels.ReviewParallel)
	if err != nil {
		return runner.Facts{}, err
	}
	f := runner.Facts{
		Offered:     s.Config.TryOffered(ownerOf(repo)),
		LockedAbove: s.lockedAbove(c, levels.ReviewParallel),
		Paused:      st.Paused != nil && !st.Paused.Ended(now),
		Saved:       st.Reviewers(),
		ByHand:      by,
	}
	f.Apply, _ = eff.Get(levels.SuggestionsApply).Value.(string)
	rg, _ := eff.Get(levels.SuggestionsRanges).Value.(config.TrialRanges)
	f.Range, f.RangeOK = rg.Range(config.TrialReviewParallel)
	return f, nil
}

// reviewersWouldHelp reports whether sg is the Report's reviewer_wait
// rule in its variant where more reviewers at once help: the reviewer can
// be started and no start was held back by the budget or a launcher's
// limit.
func reviewersWouldHelp(sg stats.Suggestion) bool {
	return sg.ID == stats.SuggestReviewerWait && sg.Kind == stats.KindDone
}

func (l learnSource) Helps(ctx context.Context, repo string, now time.Time) (bool, error) {
	ans, err := l.s.readSeeableStats(keptIDsOnly(ctx), []string{repo}, suggestApplyDays, now)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(ans.suggested, reviewersWouldHelp), nil
}

func (l learnSource) Days(ctx context.Context, repo string, from, to time.Time) ([]runner.Day, error) {
	s := l.s
	x := s.statsStore()
	if x == nil {
		return nil, errors.New("this server keeps no stats")
	}
	repos := []string{repo}
	whole, err := x.StatsDays(ctx, repos, from, to)
	if err != nil {
		return nil, err
	}
	agents, err := x.StatsAgentDays(ctx, repos, from, to)
	if err != nil {
		return nil, err
	}
	byDay := map[time.Time]*runner.Day{}
	at := func(t time.Time) *runner.Day {
		k := t.UTC().Truncate(24 * time.Hour)
		if d := byDay[k]; d != nil {
			return d
		}
		d := &runner.Day{Day: k}
		byDay[k] = d
		return d
	}
	for _, r := range whole {
		d := at(r.Day)
		p := r.Parts[stats.PartReviewAgent]
		d.Waits, d.WaitSeconds = p.Starts, p.Seconds
		d.Breaks, d.Reviewed, d.Asked = r.MainBreaks, r.PRsReviewed, r.PRsChangesAsked
	}
	for _, r := range agents {
		if !r.Account {
			at(r.Day).Merged += r.Merged
		}
	}
	if s.Events != nil {
		for _, m := range undoneMerges(s.Events.KeptLonger(repo)) {
			if !m.Before(from.UTC().Truncate(24*time.Hour)) && !m.After(to) {
				at(m).Undone++
			}
		}
	}
	if rd := s.reportUsageReader(); rd != nil {
		used, err := rd.UsageDays(ctx, repos, from, to)
		if err != nil {
			return nil, err
		}
		for _, u := range used {
			d := at(u.Day)
			if u.Usage != nil {
				d.Tokens += *u.Usage
			}
			d.RunsReported += u.RunsReported
			d.Runs += u.RunsReported + u.RunsNotKnown
		}
	}
	out := make([]runner.Day, 0, len(byDay))
	for _, d := range byDay {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b runner.Day) int { return a.Day.Compare(b.Day) })
	return out, nil
}

// undoneMerges are when each merge in evs was made that a revert undid
// within stats.UndoWindow (revertsOf: numbers only, never text).
func undoneMerges(evs []events.Event) []time.Time {
	mergedAt := map[int]time.Time{}
	for _, e := range evs {
		if e.Kind == events.PRMerged {
			mergedAt[e.PR] = e.At
		}
	}
	var out []time.Time
	for _, r := range revertsOf(evs) {
		if m, ok := mergedAt[r.Undone]; ok && !r.At.Before(m) && r.At.Sub(m) <= stats.UndoWindow {
			out = append(out, m)
		}
	}
	return out
}

// SaveKept saves value as repo's own "Reviewers at once", by Mergepace,
// through the same checks and save as the settings API (history included),
// refused under a lock above. A higher value is looser: the admin
// confirmed it when they picked try and its range ("Looser:"), and the
// runner checks the range again before it calls this.
func (l learnSource) SaveKept(ctx context.Context, repo string, value int, because string) error {
	s := l.s
	c, eff, note, ok := s.repoLevelRead(keptIDsOnly(ctx), repo)
	if !ok {
		return errors.New(note)
	}
	if v, _ := eff.Get(levels.ReviewParallel).Value.(int); v == value {
		return nil
	}
	if s.lockedAbove(c, levels.ReviewParallel) {
		return errors.New("a level above locks reviewers at once")
	}
	d, _ := levels.Lookup(levels.ReviewParallel)
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: value, Version: c.own.Version(d.Setting)})
	if p != nil {
		return errors.New(p.detail)
	}
	if p, _ := s.commitLevelChangeAs(ctx, asServer, learnName, c, d, ck, settingMove{name: because}); p != nil {
		return errors.New(p.detail)
	}
	s.afterSettings(repo)
	return nil
}
