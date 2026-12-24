package web

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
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

// openTrialOf is repo's open trial in db; false with none, one that can't
// be read or no database (the saved settings are in force).
func openTrialOf(ctx context.Context, db LevelsStore, repo string) (learn.Trial, bool) {
	if db == nil {
		return learn.Trial{}, false
	}
	trials, ok := trialsOf(db)
	if !ok {
		return learn.Trial{}, false
	}
	t, open, err := trials.OpenTrial(ctx, repo)
	if err != nil || !open {
		return learn.Trial{}, false
	}
	return t.Trial, true
}

// reviewersInForce is "Reviewers at once" for repo at now: saved, with
// repo's open trial laid over it (runner.Value). No trial, one that can't
// be read or no database: saved.
func reviewersInForce(ctx context.Context, db LevelsStore, repo string, saved int, now time.Time) int {
	t, ok := openTrialOf(ctx, db, repo)
	if !ok {
		return saved
	}
	return runner.Value(t, config.TrialReviewParallel, saved, now)
}

// trialWait is how long the router waits for a repository's open trial
// before it uses the saved settings.
const trialWait = 2 * time.Second

// routerTrial gives route.Router.Trial: repo's open trial, read from the
// database store gives (saved data, never the code host). One that can't
// be read in time is none: the saved settings are in force.
func routerTrial(store func() LevelsStore) func(repo string) (learn.Trial, bool) {
	return func(repo string) (learn.Trial, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), pageWait(trialWait))
		defer cancel()
		return openTrialOf(ctx, store(), repo)
	}
}

// KeepLearning returns s's trial job loop on trials: it registers the
// job on the due-work scheduler for the repositories with saved settings,
// and outside requests mode runs its due pairs every learnEvery until ctx
// ends. Without a scheduler or saved settings it does nothing.
func KeepLearning(s *Server, trials learn.Store) func(context.Context) {
	return func(ctx context.Context) {
		if s.Due == nil || s.Settings == nil || trials == nil {
			return
		}
		r := &runner.Runner{Store: trials, Source: learnSource{s}}
		if !registerDue(s.Due, s.Log, runner.JobName, s.savedDeployRepos, r.Run) {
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

func (l learnSource) Facts(ctx context.Context, repo string, tg runner.Target, now time.Time) (runner.Facts, error) {
	s := l.s
	ctx = keptIDsOnly(ctx)
	if s.Settings == nil || !s.settingsReady() {
		return runner.Facts{}, errLearnLoading
	}
	setting, ok := trialSetting(tg.Setting)
	if !ok {
		return runner.Facts{}, errors.New("no trial changes " + tg.Setting)
	}
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return runner.Facts{}, errors.New(note)
	}
	st, _, err := s.settingsChecked(ctx, repo)
	if err != nil {
		return runner.Facts{}, err
	}
	by, err := byHandAt(ctx, c, setting)
	if err != nil {
		return runner.Facts{}, err
	}
	f := runner.Facts{
		Offered:     s.Config.TryOffered(ownerOf(repo)),
		LockedAbove: s.lockedAbove(c, setting),
		Paused:      st.Paused != nil && !st.Paused.Ended(now),
		ByHand:      by,
	}
	f.Apply, _ = eff.Get(levels.SuggestionsApply).Value.(string)
	rg, _ := eff.Get(levels.SuggestionsRanges).Value.(config.TrialRanges)
	f.Range, f.RangeOK = rg.Range(tg.Setting)
	if tg.Setting == config.TrialReviewParallel {
		f.Saved = st.Reviewers()
		return f, nil
	}
	// The others are what the router lays a trial over: the settings in
	// force without one.
	cfg, err := s.Router.SavedConfigOf(repo)
	if err != nil {
		return runner.Facts{}, err
	}
	f.Saved = trialSavedOf(cfg, tg)
	return f, nil
}

// trialSetting is the setting at levels a trial of number changes.
func trialSetting(number string) (levels.Setting, bool) {
	switch number {
	case config.TrialReviewParallel:
		return levels.ReviewParallel, true
	case config.TrialAgents:
		return levels.Agents, true
	case config.TrialMaxOpenPerFolder:
		return levels.MaxOpenPerFolder, true
	case runner.SettingFoldersFirst:
		return levels.FoldersFirst, true
	case runner.SettingOneAtATime:
		return levels.OneAtATime, true
	}
	return "", false
}

// trialSavedOf is tg's value in cfg as runner.Facts.Saved has it.
func trialSavedOf(cfg config.Config, tg runner.Target) int {
	switch tg.Setting {
	case config.TrialAgents:
		return cfg.Pace.MaxAgents
	case config.TrialMaxOpenPerFolder:
		return cfg.OpenPerFolder()
	case runner.SettingFoldersFirst:
		if cfg.FoldersFirstOn() {
			return 1
		}
	case runner.SettingOneAtATime:
		if slices.ContainsFunc(cfg.Routing.OneAtATime, func(p string) bool { return strings.EqualFold(p, tg.Path) }) {
			return 1
		}
	}
	return 0
}

// reviewersWouldHelp reports whether sg is the Report's reviewer_wait
// rule in its variant where more reviewers at once help: the reviewer can
// be started and no start was held back by the budget or a launcher's
// limit.
func reviewersWouldHelp(sg stats.Suggestion) bool {
	return sg.ID == stats.SuggestReviewerWait && sg.Kind == stats.KindDone
}

func (l learnSource) Problems(ctx context.Context, repo string, now time.Time) ([]runner.Problem, error) {
	ans, err := l.s.readSeeableStats(keptIDsOnly(ctx), []string{repo}, suggestApplyDays, now)
	if err != nil {
		return nil, err
	}
	var out []runner.Problem
	for _, sg := range ans.suggested {
		if p, ok := trialProblemOf(sg); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// trialProblemOf is the trial the Report's suggestion sg may start: more
// reviewers at once (reviewer_wait, where they help), more agents at once
// (room_for_more), fewer open pull requests per folder (folder_queue with
// folders first already on), or measuring a change Mergepace already
// makes (folder_queue with folders first off, file_clash for a file).
func trialProblemOf(sg stats.Suggestion) (runner.Problem, bool) {
	p := runner.Problem{Source: "report:" + sg.ID, Waited: sg.TimeInvolved}
	switch {
	case reviewersWouldHelp(sg):
		p.Setting = config.TrialReviewParallel
	case sg.ID == stats.SuggestRoomForMore:
		p.Setting = config.TrialAgents
	case sg.ID == stats.SuggestFolderQueue && sg.Kind == stats.KindDone:
		p.Setting = config.TrialMaxOpenPerFolder
	case sg.ID == stats.SuggestFolderQueue || sg.ID == stats.SuggestFileClash:
		t, ok := stats.Target(sg)
		if !ok || t.Setting == stats.TargetFirst {
			return runner.Problem{}, false
		}
		p.Setting, p.Path = t.Setting, t.Path
	default:
		return runner.Problem{}, false
	}
	return p, true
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
		for _, part := range r.Parts {
			d.FlowSeconds += part.Seconds
		}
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

// SaveKept saves value as repo's own setting tg, by Mergepace, through the
// same checks and save as the settings API (history included), refused
// under a lock above. A value the range allows is one the admin confirmed
// when they picked try and its range ("Looser:"), and the runner checks
// the range again before it calls this. A kept change Mergepace already
// makes is made as its auto suggestion makes it, with its notice and Undo.
func (l learnSource) SaveKept(ctx context.Context, repo string, tg runner.Target, value int, because string) error {
	s := l.s
	ctx = keptIDsOnly(ctx)
	if tg.Setting == runner.SettingFoldersFirst || tg.Setting == runner.SettingOneAtATime {
		return l.saveAuto(ctx, repo, tg, because)
	}
	setting, ok := trialSetting(tg.Setting)
	if !ok {
		return errors.New("no trial changes " + tg.Setting)
	}
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return errors.New(note)
	}
	if cur, ok := trialLevelValue(eff, tg.Setting); ok && cur == value {
		return nil
	}
	var v any = value
	if setting == levels.Agents {
		cur, _ := eff.Get(levels.Agents).Value.(levels.AgentRange)
		v = levels.AgentRange{Fewest: min(cur.Fewest, value), Most: value}
	}
	if s.lockedAbove(c, setting) {
		return errors.New("a level above locks this setting")
	}
	d, _ := levels.Lookup(setting)
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: v, Version: c.own.Version(d.Setting)})
	if p != nil {
		return errors.New(p.detail)
	}
	if p, _ := s.commitLevelChangeAs(ctx, asServer, learnName, c, d, ck, settingMove{name: because}); p != nil {
		return errors.New(p.detail)
	}
	s.afterSettings(repo)
	return nil
}

// trialLevelValue is number's value in force at levels, as a trial reads
// it (the most agents at once: the most of "Agents at the same time"); ok
// is false when it can't be read.
func trialLevelValue(eff levels.Effective, number string) (int, bool) {
	switch number {
	case config.TrialReviewParallel:
		v, ok := eff.Get(levels.ReviewParallel).Value.(int)
		return v, ok
	case config.TrialMaxOpenPerFolder:
		v, ok := eff.Get(levels.MaxOpenPerFolder).Value.(int)
		return v, ok
	case config.TrialAgents:
		r, ok := eff.Get(levels.Agents).Value.(levels.AgentRange)
		return r.Most, ok
	}
	return 0, false
}

// saveAuto makes the kept change tg, one Mergepace already makes, as its
// auto suggestion does (suggestApplier.Apply): one claimed row, the
// notice, What happened and Undo.
func (l learnSource) saveAuto(ctx context.Context, repo string, tg runner.Target, because string) error {
	s := l.s
	sg := stats.Suggestion{ID: stats.SuggestFolderQueue, Kind: stats.KindAuto,
		Numbers: []stats.Number{{Label: "Trial", Value: because}}}
	if tg.Setting == runner.SettingOneAtATime {
		sg.ID = stats.SuggestFileClash
		sg.Numbers = append(sg.Numbers, stats.Number{Label: "File", Value: tg.Path})
	}
	t, ok := stats.Target(sg)
	if !ok || t.Setting != tg.Setting {
		return errors.New("this kept change can't be made")
	}
	_, err := suggestApplier{s: s, db: s.applyStore}.Apply(ctx, repo, sg, t, s.Now())
	return err
}
