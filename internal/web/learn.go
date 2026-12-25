package web

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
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

// saved is repo's level with the settings in force there and its saved
// settings, for a ctx of keptIDsOnly. While they can't be told from what is
// kept (the repository's ID or owner isn't in memory, or its saved settings
// don't record the ID yet) it is runner.ErrNotKnown: nothing is broken, and
// a quiet repository can stay that way for days (#1012).
func (l learnSource) saved(ctx context.Context, repo string) (*levelCall, levels.Effective, settings.Settings, error) {
	s := l.s
	fail := func(err error) (*levelCall, levels.Effective, settings.Settings, error) {
		if settingsUnknown(err) {
			err = runner.ErrNotKnown
		}
		return nil, levels.Effective{}, settings.Settings{}, err
	}
	if s.Settings == nil || !s.settingsReady() {
		return fail(errLearnLoading)
	}
	rid := s.readRepoID(ctx, repo)
	if rid.byID && rid.id == "" {
		// Asked before levelsRepo, which would read the owner from the
		// code host in the background: without the ID that can't match.
		return fail(runner.ErrNotKnown)
	}
	if _, err := s.levelsRepo(ctx, repo, rid); settingsUnknown(err) {
		return fail(err)
	}
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return fail(errors.New(note))
	}
	st, _, err := s.settingsChecked(ctx, repo)
	if settingsStop(err) {
		return fail(err)
	}
	return c, eff, st, nil
}

func (l learnSource) Facts(ctx context.Context, repo string, tg runner.Target, now time.Time) (runner.Facts, error) {
	s := l.s
	ctx = keptIDsOnly(ctx)
	setting, ok := trialSetting(tg.Setting)
	if !ok {
		return runner.Facts{}, errors.New("no trial changes " + tg.Setting)
	}
	c, eff, st, err := l.saved(ctx, repo)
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
	for _, f := range store.FlowDays(whole, agents) {
		d := at(f.Day)
		d.Waits, d.WaitSeconds, d.FlowSeconds, d.Merged = f.Waits, f.WaitSeconds, f.FlowSeconds, f.Merged
		d.Breaks, d.Reviewed, d.Asked = f.Breaks, f.Reviewed, f.Asked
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

// Instruction trials (#557, docs/design/learning/README.md,
// "Instructions"): learnSource is also runner.TextSource, and trialText
// lays an open trial's block over what a builder start is told. The logic
// (sides, what counts, the decision) is internal/learn/runner's.

var _ runner.TextSource = learnSource{}

// trialStarts is the database's starts of a trial and their sides
// (*store.DB).
type trialStarts interface {
	TrialStarts(ctx context.Context, repo string, trialID int64) ([]store.TrialStart, error)
	SaveStartTrial(ctx context.Context, repo, startID string, trialID int64, side learn.Side) error
	StartTrialSide(ctx context.Context, repo, startID string) (int64, learn.Side, bool, error)
}

// trialStartsOf is db's starts of trials, when db keeps them.
func trialStartsOf(db LevelsStore) (trialStarts, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	t, ok := db.(trialStarts)
	return t, ok
}

// TextFacts are repo's saved facts for a trial of role's text: try in
// force and offered, a lock above the rules for agents, the pause, when a
// person last changed the rules for agents, and the role's own text now.
func (l learnSource) TextFacts(ctx context.Context, repo, role string, now time.Time) (runner.TextFacts, error) {
	s := l.s
	ctx = keptIDsOnly(ctx)
	c, eff, st, err := l.saved(ctx, repo)
	if err != nil {
		return runner.TextFacts{}, err
	}
	by, err := byHandAt(ctx, c, levels.AgentRules)
	if err != nil {
		return runner.TextFacts{}, err
	}
	f := runner.TextFacts{
		Offered:     s.Config.TryOffered(ownerOf(repo)),
		LockedAbove: s.lockedAbove(c, levels.AgentRules),
		Paused:      st.Paused != nil && !st.Paused.Ended(now),
		ByHand:      by,
	}
	f.Apply, _ = eff.Get(levels.SuggestionsApply).Value.(string)
	if i := instructionsBlock(st.AgentRules, role); i >= 0 {
		f.Was = st.AgentRules[i].Text
	}
	return f, nil
}

// TrialTasks are the tasks the starts saved with t took, from the saved
// runs and task rounds: a start's round of a task is its first taken from
// the start on. Given back is a round that ended unmerged by a start whose
// run opened no pull request; changes asked, a round with a review round;
// undone, one whose merge was reverted.
func (l learnSource) TrialTasks(ctx context.Context, repo string, t learn.Trial, now time.Time) ([]runner.TrialTask, error) {
	s := l.s
	db, ok := trialStartsOf(s.levelsStore())
	rd, rok := s.Usage.(tokenReportReader)
	if !ok || !rok {
		return nil, errors.New("this server keeps no starts or usage to count a trial on")
	}
	starts, err := db.TrialStarts(ctx, repo, t.ID)
	if err != nil || len(starts) == 0 {
		return nil, err
	}
	repos := []string{repo}
	runs, err := rd.UsageRuns(ctx, repos, t.Started, now)
	if err != nil {
		return nil, err
	}
	// Rounds from before the trial too, so a task first taken outside it
	// isn't counted for the trial's start that took it again.
	rounds, err := rd.UsageTasks(ctx, repos, t.Started.Add(-runner.TextFor), now)
	if err != nil {
		return nil, err
	}
	var broke map[int]bool
	if s.Events != nil {
		broke = brokeMain(s.Events.KeptLonger(repo))
	}
	return trialTasksOf(starts, runs, rounds, broke), nil
}

// brokeMain are the pull requests whose merge broke main's tests, from the
// saved main_red events (numbers only).
func brokeMain(evs []events.Event) map[int]bool {
	out := map[int]bool{}
	for _, e := range evs {
		if e.Kind == events.MainRed && e.PR > 0 {
			out[e.PR] = true
		}
	}
	return out
}

// trialTasksOf joins a trial's starts with their runs and task rounds;
// broke are the pull requests whose merge broke main.
func trialTasksOf(starts []store.TrialStart, runs []store.UsageRun, rounds []store.UsageTask, broke map[int]bool) []runner.TrialTask {
	byRun := make(map[string]store.UsageRun, len(runs))
	for _, r := range runs {
		byRun[r.Run] = r
	}
	byTask := map[string][]store.UsageTask{}
	for _, x := range rounds {
		k := strings.ToLower(x.Task)
		byTask[k] = append(byTask[k], x)
	}
	var out []runner.TrialTask
	for _, st := range starts {
		run, ok := byRun[st.ID]
		if !ok {
			continue
		}
		for _, task := range run.Tasks {
			rs := byTask[strings.ToLower(task)]
			var mine *store.UsageTask
			firstTaken := time.Time{}
			for i := range rs {
				if firstTaken.IsZero() || rs[i].Taken.Before(firstTaken) {
					firstTaken = rs[i].Taken
				}
				if !rs[i].Taken.Before(st.At) && (mine == nil || rs[i].Taken.Before(mine.Taken)) {
					mine = &rs[i]
				}
			}
			if mine == nil {
				continue
			}
			x := runner.TrialTask{Task: task, Start: st.ID, Side: st.Side, Taken: mine.Taken, FirstTaken: firstTaken, Ended: mine.Ended,
				GivenBack:    !mine.Ended.IsZero() && mine.Seconds == nil && len(run.PRs) == 0,
				ChangesAsked: mine.ReviewRounds > 0, Undone: mine.Reverted,
				BrokeMain: slices.ContainsFunc(run.PRs, func(n int) bool { return broke[n] })}
			if run.Status == store.RunReported && run.Usage != nil {
				x.Tokens, x.TokensKnown = *run.Usage, true
			}
			out = append(out, x)
		}
	}
	return out
}

// errTextLooser: adding the block would make a rule looser, so Mergepace
// saves nothing by itself.
var errTextLooser = errors.New("adding the text would make a rule looser")

// SaveKeptText adds added to role's own instructions block in repo, by
// Mergepace, through the Rules page's save (updateHeld: the levels'
// checks, the rules' limits, the settings history and its Undo). Only the
// builders' text; a block that holds added already saves nothing.
func (l learnSource) SaveKeptText(ctx context.Context, repo, role, added, because string) error {
	s := l.s
	if !runner.MayTryText(role) {
		return runner.ErrRoleRefused
	}
	added = strings.TrimSpace(added)
	if added == "" {
		return runner.ErrNotAdded
	}
	var looser bool
	_, _, err := s.updateHeld(keptIDsOnly(ctx), asServer, repo, func(st *settings.Settings) {
		looser = false
		blocks := slices.Clone(st.AgentRules)
		i := instructionsBlock(blocks, role)
		was := ""
		if i >= 0 {
			was = strings.TrimSpace(blocks[i].Text)
		}
		if strings.Contains(was, added) {
			return
		}
		text := added
		if was != "" {
			text = was + "\n\n" + added
		}
		next := *st
		next.AgentRules = setRoleBlock(blocks, i, role, text)
		if len(settings.AgentRulesLooser(*st, next)) > 0 {
			looser = true
			return
		}
		st.AgentRules = next.AgentRules
		st.UpdatedBy, st.UpdatedAt = learnName, s.Now().UTC()
	})
	if err != nil {
		return err
	}
	if looser {
		return errTextLooser
	}
	s.Log.Info("settings change", "repo", repo, "by", learnName, "change", "what "+roleTold(role)+" are told: "+because)
	s.afterAgentRules(repo)
	return nil
}

// errTextChanged: the role's text isn't what the trial left, so nothing is
// taken out.
var errTextChanged = errors.New("the text was changed since")

// UndoKeptText takes added out of role's own instructions block in repo,
// through the same save as SaveKeptText (history, limits and Undo). It does
// it only when the block is still exactly what the kept change left: what
// it was before (was) with added after it. Anything else changes nothing
// (errTextChanged), so what an admin wrote stays word for word.
func (l learnSource) UndoKeptText(ctx context.Context, repo, role, was, added, because string) error {
	s := l.s
	if !runner.MayTryText(role) {
		return runner.ErrRoleRefused
	}
	was, added = strings.TrimSpace(was), strings.TrimSpace(added)
	if added == "" {
		return runner.ErrNotAdded
	}
	want := added
	if was != "" {
		want = was + "\n\n" + added
	}
	var changed, looser bool
	_, _, err := s.updateHeld(keptIDsOnly(ctx), asServer, repo, func(st *settings.Settings) {
		changed, looser = false, false
		blocks := slices.Clone(st.AgentRules)
		i := instructionsBlock(blocks, role)
		if i < 0 || strings.TrimSpace(blocks[i].Text) != want {
			changed = true
			return
		}
		next := *st
		next.AgentRules = setRoleBlock(blocks, i, role, was)
		if len(settings.AgentRulesLooser(*st, next)) > 0 {
			looser = true
			return
		}
		st.AgentRules = next.AgentRules
		st.UpdatedBy, st.UpdatedAt = learnName, s.Now().UTC()
	})
	if err != nil {
		return err
	}
	if changed {
		return errTextChanged
	}
	if looser {
		return errTextLooser
	}
	s.Log.Info("settings change", "repo", repo, "by", learnName, "change", "what "+roleTold(role)+" are told: "+because)
	s.afterAgentRules(repo)
	return nil
}

// trialText is the block st's run is told after the admins' text from
// repo's open instruction trial, "" for none. The start's trial and side
// are saved the first time (the first saved is kept); a fix start gets the
// side of the start that opened its pull request. Anything that can't be
// read or saved lays nothing, so the start is told the saved text alone.
func (l learnSource) trialText(ctx context.Context, st launcher.Start) string {
	db := l.s.levelsStore()
	t, ok := openTrialOf(ctx, db, st.Repo)
	if !ok || !runner.IsText(t) || !runner.MayTryText(string(st.Role)) {
		return ""
	}
	starts, ok := trialStartsOf(db)
	if !ok {
		return ""
	}
	now := l.s.Now()
	f, err := l.TextFacts(ctx, st.Repo, string(st.Role), now)
	if err != nil {
		l.s.Log.Warn("start_info: couldn't read a trial's facts; the start gets the saved text alone", "repo", st.Repo, "start", st.ID, "err", err)
		return ""
	}
	if runner.AddedText(t, string(st.Role), learn.SideNew, f, now) == "" {
		return "" // the trial doesn't hold now: nothing is laid or saved
	}
	id, side, found, err := starts.StartTrialSide(ctx, st.Repo, st.ID)
	if err != nil || !found {
		return ""
	}
	if id == 0 {
		side, ok = runner.TrialSide(t, string(st.Role), st.ID, l.openerSide(ctx, starts, st, t))
		if !ok {
			return ""
		}
		if err := starts.SaveStartTrial(ctx, st.Repo, st.ID, t.ID, side); err != nil {
			l.s.Log.Warn("start_info: couldn't save a start's side of a trial; it gets the saved text alone", "repo", st.Repo, "start", st.ID, "err", err)
			return ""
		}
		if id, side, _, err = starts.StartTrialSide(ctx, st.Repo, st.ID); err != nil {
			return ""
		}
	}
	if id != t.ID {
		return ""
	}
	return runner.AddedText(t, string(st.Role), side, f, now)
}

// openerSide is the side saved for the start that opened the pull request
// st fixes, from the saved runs: old when st fixes none, the opener isn't
// in t, or it can't be read. A fix start never adds a task to the count
// (each task counts for the start that took it first).
func (l learnSource) openerSide(ctx context.Context, starts trialStarts, st launcher.Start, t learn.Trial) learn.Side {
	if st.PR <= 0 {
		return ""
	}
	rd, ok := l.s.Usage.(tokenReportReader)
	if !ok {
		return learn.SideOld
	}
	runs, err := rd.UsageRuns(ctx, []string{st.Repo}, t.Started, l.s.Now())
	if err != nil {
		return learn.SideOld
	}
	for _, r := range runs { // oldest first
		if r.Run == st.ID || !slices.Contains(r.PRs, st.PR) {
			continue
		}
		id, side, found, err := starts.StartTrialSide(ctx, st.Repo, r.Run)
		if err == nil && found && id == t.ID {
			return side
		}
		break
	}
	return learn.SideOld
}

// Lessons (#558, #914; docs/design/learning/README.md, "Lessons"):
// learnSource is also runner.LessonSource, on saved data only: the file
// patterns of reviewers' blocking findings (never their text), the files
// saved for the repository's merged pull requests and the rules for agents
// in force. The logic (folders, counts, the sentence) is internal/learn's.

var _ runner.LessonSource = learnSource{}

// lessonFindingsRead bounds the saved patterns one lesson read takes: as
// many as a repository keeps.
const lessonFindingsRead = store.FindingsMax

// errLessonRules: some rules for agents couldn't be read, so no lesson is
// tried (one of them may already say it).
var errLessonRules = errors.New("some rules for agents couldn't be read")

// BlockingFindings are repo's saved file patterns of blocking findings
// since since, one entry per pull request, newest first. Without a store
// that keeps them there are none.
func (l learnSource) BlockingFindings(ctx context.Context, repo string, since time.Time) ([]learn.Finding, error) {
	fs, ok := l.s.Launch.Store.(FindingStore)
	if !ok {
		return nil, nil
	}
	rows, err := fs.RepeatedFindings(ctx, repo, since, time.Time{}, 1, lessonFindingsRead)
	if err != nil {
		return nil, err
	}
	return lessonFindings(rows), nil
}

// lessonFindings turns the saved counts (each pattern with its pull
// requests) into one entry per pull request with its patterns, dated by
// the newest review of any of them (the store read only those since the
// window began), newest first.
func lessonFindings(rows []store.FindingCount) []learn.Finding {
	byPull := map[int]*learn.Finding{}
	for _, r := range rows {
		for _, pr := range r.PRs {
			f := byPull[pr]
			if f == nil {
				f = &learn.Finding{Pull: pr}
				byPull[pr] = f
			}
			if !slices.Contains(f.Patterns, r.Pattern) {
				f.Patterns = append(f.Patterns, r.Pattern)
			}
			if r.Last.After(f.At) {
				f.At = r.Last
			}
		}
	}
	out := make([]learn.Finding, 0, len(byPull))
	for _, f := range byPull {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b learn.Finding) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return b.Pull - a.Pull
	})
	return out
}

// KnownFiles are the files saved for repo's merged pull requests: only
// their folders can become a lesson. None saved, or no store: none.
func (l learnSource) KnownFiles(ctx context.Context, repo string) ([]string, error) {
	if l.s.MergedFiles == nil {
		return nil, nil
	}
	merges, err := l.s.MergedFiles.MergedFiles(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range merges {
		out = append(out, m.Files...)
	}
	return out, nil
}

// AgentRules are the rules for agents in force for builders in repo, every
// level's, as one text (each rule's title and text). When any level can't
// be read it fails, so no lesson is tried.
func (l learnSource) AgentRules(ctx context.Context, repo string) (string, error) {
	rp := l.s.allRulesFor(keptIDsOnly(ctx), repo)
	if rp.held() {
		return "", errLessonRules
	}
	var b strings.Builder
	for _, r := range agentrules.ForRole(rp.Rules, agentrules.RoleBuilder) {
		b.WriteString(r.Title + "\n" + r.Text + "\n")
	}
	return b.String(), nil
}

// textTrialDB is what starting an instruction trial saves with
// (*store.DB): the open trial, the 90 days, and the new row (the database
// refuses a second open one, also from two server copies at once).
type textTrialDB interface {
	openTrials
	TriedSince(ctx context.Context, repo, changeKey string, since time.Time) (bool, error)
	StartTrial(ctx context.Context, t learn.Trial) (store.TrialResult, error)
}

// startTextTrial starts repo's instruction trial of idea at now
// (runner.NewTextTrial's checks on the saved facts, then the open trial
// and the 90 days). The caller decides who may start it: the helper's
// suggestion by itself, an agent's proposal only on an admin's press.
func (l learnSource) startTextTrial(ctx context.Context, repo string, idea runner.TextIdea, now time.Time) (learn.Trial, error) {
	db := l.s.levelsStore()
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	tdb, ok := db.(textTrialDB)
	if !ok {
		return learn.Trial{}, errors.New("this server keeps no trials")
	}
	f, err := l.TextFacts(ctx, repo, idea.Role, now)
	if err != nil {
		return learn.Trial{}, err
	}
	t, err := runner.NewTextTrial(repo, idea, f, rand.Uint64(), now)
	if err != nil {
		return learn.Trial{}, err
	}
	if _, open, err := tdb.OpenTrial(ctx, repo); err != nil || open {
		if err != nil {
			return learn.Trial{}, err
		}
		return learn.Trial{}, runner.ErrTrialOpen
	}
	if tried, err := tdb.TriedSince(ctx, repo, t.ChangeKey, now.Add(-runner.NotAgainFor)); err != nil || tried {
		if err != nil {
			return learn.Trial{}, err
		}
		return learn.Trial{}, runner.ErrTriedLately
	}
	saved, err := tdb.StartTrial(ctx, t)
	if err != nil {
		if _, open, oerr := tdb.OpenTrial(ctx, repo); oerr == nil && open {
			return learn.Trial{}, runner.ErrTrialOpen
		}
		return learn.Trial{}, err
	}
	l.s.Log.Info("trial started", "repo", repo, "trial", saved.ID, "role", idea.Role, "source", idea.Source)
	return saved.Trial, nil
}
