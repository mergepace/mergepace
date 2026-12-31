package web

// The stats numbers, read: one reader sums the stored rows for a list of
// repositories and a period and runs the suggestions, for
// GET /api/v1/stats, the Report's JSON and, later, the screens (stats
// build steps 16 to 18). Design: docs/design/stats/README.md ("Sums and
// averages", "Wasted work", "Suggestions", "Data out").

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/pace"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// StatsStore reads the stored stats rows. *store.DB is one; the server
// finds it on Usage, as it finds ExportStore, so without a database there
// are no stats.
type StatsStore interface {
	StatsDays(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error)
	StatsPulls(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsPull, error)
	StatsTasks(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsTask, error)
	StatsFiles(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsFile, error)
	StatsBlockers(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsBlocker, error)
	StatsBreaks(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsBreak, error)
	StatsRuns(ctx context.Context, repos []string, since time.Time) ([]store.StatsRun, error)
	// StatsAgentDays reads each agent's and account's rows over a period
	// (StatsDays reads only the whole repository's), and StatsHostReviews
	// the reviews made on the code host, per account and day: the Report's
	// Agents table (#247) reads both.
	StatsAgentDays(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error)
	StatsHostReviews(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsHostReview, error)
}

// statsStore is the server's stats reader, or nil without a database.
func (s *Server) statsStore() StatsStore {
	x, _ := s.Usage.(StatsStore)
	return x
}

// The states of the stats (design, "Screens").
const (
	statsReady      = "ready"
	statsNoDataYet  = "no_data_yet" // nothing stored for these repositories yet
	statsFewDays    = "few_days"    // fewer than 5 ended agent pull requests in the period
	statsNoCheck    = "no_check"    // Mergepace's check is off: wait times after opening aren't known
	statsNoDatabase = "no_database"
	statsFailed     = "failed" // a database is set but the read failed (design, Report states)
)

// msgStatsNoDatabase is the answer without a database (design, "Restart
// safety").
const msgStatsNoDatabase = "Wait times and suggestions need a database. Whoever runs this server sets DATABASE_URL."

// msgStatsFailed is the answer when a database is set but can't be read
// (starting up, or not reachable for now).
const msgStatsFailed = "Couldn't read the numbers from the database. Try again in a minute."

// msgStatsNoCheck is what the Report says where the check is off.
const msgStatsNoCheck = "Wait times after a pull request opens need Mergepace's check. Turn it on in Setup."

// statsPeriods are the periods the stats can be read for, in days.
var statsPeriods = []int{3, 7, 14, 30}

// msgStatsDays answers a period that isn't one of them.
const msgStatsDays = `"days" must be 3, 7, 14 or 30, for example ?days=7.`

// partNames are the parts in the order shown, with their names on screen
// (design, "Parts").
var partNames = []struct{ part, name string }{
	{stats.PartAgent, "Waiting for an agent"},
	{stats.PartFreeTask, "Waiting for a free task"},
	{stats.PartWorking, "Writing"},
	{stats.PartTests, "Waiting for tests"},
	{stats.PartFixTests, "Fixing failed tests"},
	{stats.PartFixReview, "Fixing after changes were asked"},
	{stats.PartReviewAgent, "Waiting for the reviewer agent"},
	{stats.PartReviewPeople, "Waiting for people to approve"},
	{stats.PartMerge, "Waiting to merge"},
	{stats.PartHeld, "Held by the rules"},
	{stats.PartUnknown, "Not known (Mergepace's check isn't running here)"},
}

// waitingPart reports whether part counts as waiting: every part but
// working and unknown.
func waitingPart(part string) bool {
	return part != stats.PartWorking && part != stats.PartUnknown
}

// statsAnswer is the stats for some repositories and a period: the answer
// of GET /api/v1/stats and the Report JSON's "stats".
type statsAnswer struct {
	Repos []string `json:"repos"`
	Days  int      `json:"days"`
	From  string   `json:"from"` // the first UTC day
	To    string   `json:"to"`   // the last UTC day, included
	// Updated is when the newest row read was computed; nil before any.
	Updated *time.Time `json:"updated"`
	State   string     `json:"state"`
	// Message is the state's sentence for a person, or "" when ready.
	Message string `json:"message,omitempty"`
	// AccessMessage says that some repositories were left out because
	// Mergepace couldn't check the person's access to them just now
	// (msgStatsAccessUnchecked); "" when every one was checked.
	AccessMessage string `json:"access_message,omitempty"`
	// EndedPulls is how many agent pull requests ended in the period.
	EndedPulls     int           `json:"ended_pulls"`
	Parts          []statsPart   `json:"parts"`
	WaitingSeconds int64         `json:"waiting_seconds"`
	BiggestWait    *statsPart    `json:"biggest_wait"`
	Wasted         statsWasted   `json:"wasted"`
	Agents         []statsAgent  `json:"agents"`
	Suggestions    []statsAdvice `json:"suggestions"`
	// NothingToSuggest is the sentence shown when there is enough data and
	// no suggestion.
	NothingToSuggest string `json:"nothing_to_suggest,omitempty"`
	// MayBeIncomplete are the days (UTC dates) whose numbers may be low.
	MayBeIncomplete []string `json:"may_be_incomplete"`
	// FirstDay is the first UTC day with stored numbers, given with
	// few_days ("Counting since ..."); "" otherwise.
	FirstDay string `json:"first_day,omitempty"`
	// suggested are the suggestions as stats.Suggest gave them, for the
	// stats worker's applying of auto ones (suggestapply.go).
	suggested []stats.Suggestion
	// mergeUsual is the usual time to merge of the period's merged pull
	// requests from the saved histograms, which leave stopped hours out
	// (#5623): the one number Today and the Org page show. 0 when none.
	mergeUsual time.Duration
}

// statsPart is one part's numbers over the period.
type statsPart struct {
	Part    string `json:"part"`
	Name    string `json:"name"`
	Seconds int64  `json:"seconds"`
	Started int    `json:"started"`
	// AverageSeconds is Seconds over Started (0 when it never started).
	AverageSeconds int64 `json:"average_seconds"`
	// Share is the part's share of all waiting, 0 to 1; 0 for parts that
	// aren't waiting.
	Share float64 `json:"share"`
}

// statsWasted are the wasted-work counts (design, "Wasted work").
type statsWasted struct {
	// Runs are the runs that ended in the period, RunsIdle those that did
	// nothing: the "of M" of the sentences.
	Runs                int   `json:"runs"`
	RunsIdle            int   `json:"runs_idle"`
	TasksTaken          int   `json:"tasks_taken"`
	TasksNoPR           int   `json:"tasks_no_pr"`
	TasksGivenBack      int   `json:"tasks_given_back"`
	TasksRanOut         int   `json:"tasks_ran_out"`
	TestsStopped        int   `json:"tests_stopped"`
	TestsStoppedMinutes int64 `json:"tests_stopped_minutes"`
	PRsRedone           int   `json:"prs_redone"`
	// PRsClosed are the pull requests that closed without merging, and
	// TimeThrownSeconds the time on them. They aren't runs that did nothing.
	PRsClosed         int   `json:"prs_closed_unmerged"`
	TimeThrownSeconds int64 `json:"time_thrown_seconds"`
	MainBreaks        int   `json:"main_breaks"`
	// MainRedAfterMergeSeconds is how long main failed after the merges
	// that broke it.
	MainRedAfterMergeSeconds int64 `json:"main_red_after_merge_seconds"`
}

// statsAgent is one row of the per-agent table: one agent's numbers over the
// period, added up from its saved per-agent rows (as the Report's Agents
// table does). Accounts are not agents and are left out.
type statsAgent struct {
	Agent        string `json:"agent"`
	Tasks        int    `json:"tasks"`
	GivenBack    int    `json:"tasks_given_back"`
	PRs          int    `json:"prs"`
	Merged       int    `json:"merged"`
	ChangesAsked int    `json:"changes_asked"`
	Reviews      int    `json:"reviews"`
	Runs         int    `json:"runs"`
	// RunsIdle are the runs that did nothing.
	RunsIdle int `json:"runs_idle"`
	// UsualMergeSeconds is the usual time to merge of its pull requests, 0
	// when none merged.
	UsualMergeSeconds int64 `json:"usual_merge_seconds"`
}

// statsAdvice is one suggestion.
type statsAdvice struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"` // done or ask, as shown
	Sentence string         `json:"sentence"`
	Numbers  []stats.Number `json:"numbers"`
	Why      string         `json:"why"`
	// Action is what to do: open (a Mergepace page, Link), host (a page on
	// the code host, HostPage and HostRef), doc (Mergepace's docs, Link),
	// unavailable, or "" when Mergepace does it.
	Action   string `json:"action"`
	Link     string `json:"link,omitempty"`
	HostPage string `json:"host_page,omitempty"`
	HostRef  string `json:"host_ref,omitempty"`
	// TimeInvolved and Count order suggestions of several repositories as
	// stats.Suggest orders one's (the Org page's top 3); not in the answer.
	TimeInvolved time.Duration `json:"-"`
	Count        int           `json:"-"`
}

// statsFacts is what the suggestions need besides the stored rows: the
// settings and launchers in force. They are known for one repository; for
// several, the defaults apply.
type statsFacts struct {
	CheckOff bool
	// PlanBlocked is true when the code host's plan doesn't allow required
	// checks (Setup's answer, no new call); for several repositories, only
	// when it is so for every one.
	PlanBlocked bool
	// Required is true when the check is required on the default branch;
	// RequireUnknown when that isn't known (saved answers only, no call).
	// For several repositories it is required only when it is for each.
	Required, RequireUnknown bool
	// BlockerRoots follows blockers' After: lines to the first thing nobody
	// can take (route.Router.BlockerRoots), for one repository; nil when
	// unknown.
	BlockerRoots func(waiting map[string][]string) map[string]route.BlockerRoot
	// PullEnded says a pull request is known not to be open any more, for
	// one repository; nil when unknown. The stored rows only hold agents'.
	PullEnded             func(pr int) bool
	ClaimLength           time.Duration
	MergeGoal             time.Duration
	Generated             []string
	ReviewerLauncherWorks bool
	BuilderLauncherWorks  bool
	// Flaky are the flaky tests of the last 7 days: known for one
	// repository, from its events.
	Flaky stats.FlakySummary
	// MergeLimit is the merges an hour the code host's up-to-date rule
	// allows when that holds the pace target down (route.Status.
	// MergesPerHour), MergeCIMinutes the median minutes a merged pull
	// request's tests took: known for one repository, 0 when merging isn't
	// the limit.
	MergeLimit     int
	MergeCIMinutes float64
	// OpenTasks are the queued tasks and EmptyStarts the last day's starts
	// that found no task, by start reason (rules 26 and 27): known for one
	// repository, from saved data (the Report's saved facts, the saved
	// events) and never read from the git host on the request.
	OpenTasks   []stats.FlowTask
	EmptyStarts stats.EmptyByReason
	// RepeatedFindings are the file patterns blocking review findings
	// named in 3 or more reviews in 14 days (#868): known for one
	// repository, from the store.
	RepeatedFindings []stats.RepeatedFinding
}

// statsRows is everything read for one answer.
type statsRows struct {
	days     []store.StatsDay
	agents   []store.StatsDay // each agent's and account's rows
	pulls    []store.StatsPull
	tasks    []store.StatsTask
	files    []store.StatsFile
	blockers []store.StatsBlocker
	breaks   []store.StatsBreak
	runs     []store.StatsRun
	// flow are the saved daily flow facts of the period (rules 21 and 23);
	// none when the store keeps none or they couldn't be read.
	flow []stats.FlowDay
}

// FlowFactReader is what a StatsStore may also offer: the saved flow
// facts (*store.DB.FlowFactDays). A store without it leaves the flow rules
// out, so the server's stats store asserts it at build time.
type FlowFactReader interface {
	FlowFactDays(ctx context.Context, repos []string, from, to time.Time) ([]stats.FlowDay, error)
}

// statsPeriod is the period of days days ending on now's UTC day.
func statsPeriod(days int, now time.Time) (from, to time.Time) {
	now = now.UTC()
	to = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return to.AddDate(0, 0, 1-days), to
}

// msgStatsAccessUnchecked is the Stats answer's AccessMessage.
const msgStatsAccessUnchecked = "Mergepace couldn't check your access to some repositories just now, so they're left out. Reload in a minute."

// seeableRepos keeps the repositories r may see: for a call through the
// API, those its access key works on; for a page, those the person can
// open (canSee). Duplicates (ignoring case) are dropped. unchecked is true
// when some couldn't be checked just now: they're left out (fail closed).
func (s *Server) seeableRepos(r *http.Request, repos []string) (out []string, unchecked bool) {
	seen := map[string]bool{}
	for _, repo := range repos {
		if k := strings.ToLower(repo); validRepo(repo) && !seen[k] {
			seen[k] = true
			out = append(out, repo)
		}
	}
	if _, api := r.Context().Value(callInServer{}).(*Server); api {
		sc := scope(r)
		return slices.DeleteFunc(out, func(repo string) bool { return sc != "" && !strings.EqualFold(sc, repo) }), false
	}
	ok, err := s.visibleOr(r, out)
	if err != nil {
		s.Log.Warn("stats: access check", "err", err)
	}
	return slices.DeleteFunc(out, func(repo string) bool { return !ok[strings.ToLower(repo)] }), err != nil
}

// readStats is the one reader: the stats of the repositories r may see
// among repos, for days days ending today. Without a database the answer
// has state no_database and err is ErrNoDatabase; when the database is set
// but a read fails, the answer has state failed and err is the read's.
// The answer is never a zero value.
func (s *Server) readStats(r *http.Request, repos []string, days int) (statsAnswer, error) {
	return s.readStatsAt(r, repos, days, s.Now())
}

// readStatsAt is readStats for the period ending on now's day. A page's one
// repository gets the Report's saved facts (reportFactsFor), so the page
// never waits for the code host; an API call reads them now.
func (s *Server) readStatsAt(r *http.Request, repos []string, days int, now time.Time) (statsAnswer, error) {
	repos, unchecked := s.seeableRepos(r, repos)
	var facts *reportFacts
	if _, api := r.Context().Value(callInServer{}).(*Server); !api && len(repos) == 1 {
		facts, _ = s.reportFactsFor(r, repos[0])
	}
	a, err := seeableStatsWith(r.Context(), s, repos, days, now, facts)
	if unchecked {
		a.AccessMessage = msgStatsAccessUnchecked
	}
	return a, err
}

// readSeeableStats is readStatsAt for repos already checked.
func (s *Server) readSeeableStats(ctx context.Context, repos []string, days int, now time.Time) (statsAnswer, error) {
	return seeableStatsWith(ctx, s, repos, days, now, nil)
}

// seeableStatsWith is readSeeableStats with the Report's saved facts for
// one repository (nil: read as ever, statsFactsOf).
func seeableStatsWith(ctx context.Context, s *Server, repos []string, days int, now time.Time, facts *reportFacts) (statsAnswer, error) {
	from, to := statsPeriod(days, now)
	x := s.statsStore()
	if x == nil {
		a := emptyStats(repos, days, from, to)
		a.State, a.Message = statsNoDatabase, msgStatsNoDatabase
		return a, ErrNoDatabase
	}
	rows, err := readStatsRows(ctx, x, repos, from, to, now)
	if err != nil {
		a := emptyStats(repos, days, from, to)
		a.State, a.Message = statsFailed, msgStatsFailed
		return a, err
	}
	return sumStats(repos, days, now, rows, s.statsFactsOf(ctx, repos, facts)), nil
}

// readSeeableStatsEach is readSeeableStats for each of repos apart
// (already checked), from one read of the rows of all of them: the Org
// page puts every repository's suggestions in one order. The settings and
// launchers the suggestions need are read only for a repository with
// enough data for suggestions, and what the code host knows comes from the
// Report's saved facts (reportFactsFor, read behind the page on r): the page
// waited while every open task was listed again (#991). On an error every
// answer has the state readSeeableStats would give.
func (s *Server) readSeeableStatsEach(ctx context.Context, r *http.Request, repos []string, days int, now time.Time) ([]statsAnswer, error) {
	from, to := statsPeriod(days, now)
	out := make([]statsAnswer, len(repos))
	failed := func(state, msg string, err error) ([]statsAnswer, error) {
		for i, repo := range repos {
			out[i] = emptyStats([]string{repo}, days, from, to)
			out[i].State, out[i].Message = state, msg
		}
		return out, err
	}
	x := s.statsStore()
	if x == nil {
		return failed(statsNoDatabase, msgStatsNoDatabase, ErrNoDatabase)
	}
	rows, err := readStatsRows(ctx, x, repos, from, to, now)
	if err != nil {
		return failed(statsFailed, msgStatsFailed, err)
	}
	each := splitStatsRows(rows)
	// The settings are read for several repositories at once (at most
	// statsFactsAtOnce), not one after another.
	var wg sync.WaitGroup
	slots := make(chan struct{}, statsFactsAtOnce)
	for i, repo := range repos {
		one, kept := []string{repo}, each[strings.ToLower(repo)]
		a := sumStats(one, days, now, kept, statsFacts{CheckOff: !s.checksOn() || s.checkOff(repo)})
		out[i] = a
		if !stats.EnoughData(a.EndedPulls) {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		safe.Go("stats facts", func() { // a panic keeps the summary without its facts
			defer func() { <-slots; wg.Done() }()
			facts, _ := s.reportFactsFor(r, repo)
			out[i] = sumStats(one, days, now, kept, s.statsFactsOf(ctx, one, facts))
		})
	}
	wg.Wait()
	return out, nil
}

// statsFactsAtOnce is how many repositories' settings are read at once.
const statsFactsAtOnce = 8

// splitStatsRows splits rows by repository (lower case).
func splitStatsRows(rows statsRows) map[string]statsRows {
	out := map[string]statsRows{}
	at := func(repo string) (string, statsRows) { k := strings.ToLower(repo); return k, out[k] }
	for _, x := range rows.days {
		k, r := at(x.Repo)
		r.days = append(r.days, x)
		out[k] = r
	}
	for _, x := range rows.agents {
		k, r := at(x.Repo)
		r.agents = append(r.agents, x)
		out[k] = r
	}
	for _, x := range rows.pulls {
		k, r := at(x.Repo)
		r.pulls = append(r.pulls, x)
		out[k] = r
	}
	for _, x := range rows.tasks {
		k, r := at(x.Repo)
		r.tasks = append(r.tasks, x)
		out[k] = r
	}
	for _, x := range rows.files {
		k, r := at(x.Repo)
		r.files = append(r.files, x)
		out[k] = r
	}
	for _, x := range rows.blockers {
		k, r := at(x.Repo)
		r.blockers = append(r.blockers, x)
		out[k] = r
	}
	for _, x := range rows.breaks {
		k, r := at(x.Repo)
		r.breaks = append(r.breaks, x)
		out[k] = r
	}
	for _, x := range rows.runs {
		k, r := at(x.Repo)
		r.runs = append(r.runs, x)
		out[k] = r
	}
	for _, x := range rows.flow {
		k, r := at(x.Repo)
		r.flow = append(r.flow, x)
		out[k] = r
	}
	return out
}

// readStatsRows reads every row the answer sums. Runs are read from the
// period's start, or the last 24 hours when that is earlier (rule 8).
func readStatsRows(ctx context.Context, x StatsStore, repos []string, from, to, now time.Time) (statsRows, error) {
	var rows statsRows
	if len(repos) == 0 {
		return rows, nil
	}
	if len(repos) > store.MaxStatsRepos {
		return rows, store.ErrTooManyStats
	}
	var err error
	if rows.days, err = x.StatsDays(ctx, repos, from, to); err != nil {
		return rows, err
	}
	if rows.agents, err = x.StatsAgentDays(ctx, repos, from, to); err != nil {
		return rows, err
	}
	if rows.pulls, err = x.StatsPulls(ctx, repos, from, to); err != nil {
		return rows, err
	}
	if rows.tasks, err = x.StatsTasks(ctx, repos, from, to); err != nil {
		return rows, err
	}
	if rows.files, err = x.StatsFiles(ctx, repos, from, to); err != nil {
		return rows, err
	}
	if rows.blockers, err = x.StatsBlockers(ctx, repos, from, to); err != nil {
		return rows, err
	}
	if rows.breaks, err = x.StatsBreaks(ctx, repos, from, to); err != nil {
		return rows, err
	}
	since := from
	if dayAgo := now.Add(-24 * time.Hour); dayAgo.Before(since) {
		since = dayAgo
	}
	if rows.runs, err = x.StatsRuns(ctx, repos, since); err != nil {
		return rows, err
	}
	// The flow facts only add suggestions: a store that can't give them
	// leaves the rules out and the page without an error.
	if fr, ok := x.(FlowFactReader); ok {
		if days, err := fr.FlowFactDays(ctx, repos, from, to.AddDate(0, 0, 1)); err == nil {
			rows.flow = days
		}
	}
	return rows, nil
}

// statsFacts reads the settings and launchers the suggestions need. For
// one repository they are its own; for several, the defaults. The check is
// off for the group only when it is off for every repository.
func (s *Server) statsFacts(ctx context.Context, repos []string) statsFacts {
	return s.statsFactsOf(ctx, repos, nil)
}

// statsFactsOf is statsFacts; saved, when set, stands in for the two facts
// that read the git host (blocker roots, the merge limit) so the Report never
// waits for it (reportsnap.go). nil reads them as ever.
func (s *Server) statsFactsOf(ctx context.Context, repos []string, saved *reportFacts) statsFacts {
	f := statsFacts{CheckOff: len(repos) > 0, PlanBlocked: len(repos) > 0}
	notRequired, unknown := false, false
	for _, repo := range repos {
		st := ""
		if saved != nil && len(repos) == 1 {
			st = saved.Require
		}
		if st == "" {
			st = requireSaved(ctx, s, repo)
		}
		switch st {
		case "":
			unknown = true
		case github.Required:
		default:
			notRequired = true
		}
		if s.checksOn() && !s.checkOff(repo) {
			f.CheckOff = false
		}
		if s.Setup == nil || !s.planProblem(repo) {
			f.PlanBlocked = false
		}
	}
	f.Required = len(repos) > 0 && !notRequired && !unknown
	f.RequireUnknown = !notRequired && unknown
	if len(repos) != 1 {
		return f
	}
	repo := repos[0]
	if saved != nil {
		f.BlockerRoots, f.PullEnded = saved.rootsFor, saved.pullEnded
		f.MergeLimit, f.MergeCIMinutes = saved.MergeLimit, saved.MergeCI
		f.OpenTasks = saved.OpenTasks
	} else if s.Router != nil {
		f.BlockerRoots = func(waiting map[string][]string) map[string]route.BlockerRoot {
			return s.Router.BlockerRoots(ctx, repo, waiting)
		}
	}
	f.EmptyStarts = s.emptyStartsByReason(ctx, repo)
	if s.Events != nil {
		f.Flaky = stats.Flaky(s.Events.KeptLonger(repo), s.Now())
	}
	if cfg, err := s.repoConfigSaved(ctx, repo); err == nil {
		f.ClaimLength = time.Duration(cfg.Leases.TTLMinutes) * time.Minute
		f.MergeGoal = time.Duration(cfg.Pace.TargetMergeHours * float64(time.Hour))
		f.Generated = cfg.Generated
	}
	if saved == nil {
		f.MergeLimit, f.MergeCIMinutes = s.mergeLimitFacts(ctx, repo)
	}
	for _, rf := range s.repeatedFindings(ctx, repo, time.Time{}) {
		f.RepeatedFindings = append(f.RepeatedFindings, stats.RepeatedFinding{Pattern: rf.Pattern, Reviews: rf.Reviews, PRs: rf.PRs})
	}
	for _, a := range s.workingLaunchers(ctx, repo) {
		switch a.Role {
		case string(launcher.RoleReviewer):
			// A held one starts reviewers whose approvals can't count
			// (heldReviewers): it isn't a working reviewer launcher.
			if !a.Held {
				f.ReviewerLauncherWorks = true
			}
		case string(launcher.RoleBuilder):
			f.BuilderLauncherWorks = true
		}
	}
	return f
}

// emptyStartsByReason is the last day's starts that found no task, by start
// reason, from the saved events (rule 27); nil without them.
func (s *Server) emptyStartsByReason(ctx context.Context, repo string) stats.EmptyByReason {
	c, _ := s.Usage.(PreventedCounter)
	if c == nil || s.Now == nil {
		return nil
	}
	now := s.Now()
	groups, err := c.PreventedCounts(ctx, repo, now.Add(-emptyStartsWindow), now.Add(time.Minute))
	if err != nil {
		return nil
	}
	return stats.EmptyStartsByReason(groups)
}

// mergeLimitFacts reads whether merging holds repo's pace target down and
// the usual CI minutes of its merged pull requests, for the stats
// suggestion "Each merge waits for ... of CI". Both are 0 when merging isn't
// the limit or isn't known.
func (s *Server) mergeLimitFacts(ctx context.Context, repo string) (perHour int, ciMinutes float64) {
	if s.Router == nil || s.Router.MergedPulls == nil {
		return 0, 0
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil || st.MergesPerHour <= 0 {
		return 0, 0
	}
	now := s.Now()
	rows, err := s.Router.MergedPulls(ctx, repo, now.Add(-pace.MergeWindow), now)
	if err != nil {
		return 0, 0
	}
	ci := stats.MergeFlow(rows, now).CIMinutes
	if ci <= 0 {
		return 0, 0
	}
	return st.MergesPerHour, ci
}

// emptyStats is an answer with nothing counted yet.
func emptyStats(repos []string, days int, from, to time.Time) statsAnswer {
	return statsAnswer{
		Repos: append([]string{}, repos...), Days: days,
		From: from.Format(time.DateOnly), To: to.Format(time.DateOnly),
		Parts: []statsPart{}, Agents: []statsAgent{}, Suggestions: []statsAdvice{}, MayBeIncomplete: []string{},
	}
}

// sumStats adds up rows for the period of days days ending on now's day,
// and runs the suggestions. Times and counts are summed first and averages
// recomputed from the sums, never averaged.
func sumStats(repos []string, days int, now time.Time, rows statsRows, f statsFacts) statsAnswer {
	from, to := statsPeriod(days, now)
	repos = storedNames(repos, rows)
	a := emptyStats(repos, days, from, to)
	var updated time.Time
	note := func(t time.Time) {
		if t.After(updated) {
			updated = t
		}
	}

	// The days: parts, counts and histograms, whole repositories only.
	parts := map[string]store.StatsDayPart{}
	var d store.StatsDay
	var ttm, testWait stats.Histogram
	answers := map[string]int{}
	incomplete := map[string]bool{}
	for _, day := range rows.days {
		if day.Agent != "" {
			continue
		}
		note(day.ComputedAt)
		for name, p := range day.Parts {
			sum := parts[name]
			sum.Seconds += p.Seconds
			sum.Starts += p.Starts
			sum.Longest = max(sum.Longest, p.Longest)
			parts[name] = sum
		}
		d.MainBreaks += day.MainBreaks
		d.MainRedSeconds += day.MainRedSeconds
		d.MainRedSecondsAfterMerge += day.MainRedSecondsAfterMerge
		d.ReviewerRuns += day.ReviewerRuns
		d.ReviewerGapSeconds += day.ReviewerGapSeconds
		d.StartsHeldBudget += day.StartsHeldBudget
		d.StartsHeldLimit += day.StartsHeldLimit
		d.CommitsWithResults += day.CommitsWithResults
		d.CommitsFailed += day.CommitsFailed
		d.TestsRuns += day.TestsRuns
		d.TestsStopped += day.TestsStopped
		d.TestsStoppedMinutes += day.TestsStoppedMinutes
		d.PRsReviewed += day.PRsReviewed
		d.PRsChangesAsked += day.PRsChangesAsked
		d.ChangesAsked += day.ChangesAsked
		d.TasksTaken += day.TasksTaken
		d.TasksGivenBack += day.TasksGivenBack
		d.TasksRanOut += day.TasksRanOut
		for code, n := range day.TaskAsked {
			answers[code] += n
		}
		for i := range ttm {
			ttm[i] += day.TimeToMerge[i]
			testWait[i] += day.TestWait[i]
		}
		if day.MayBeIncomplete {
			incomplete[day.Day.Format(time.DateOnly)] = true
		}
	}
	for day := range incomplete {
		a.MayBeIncomplete = append(a.MayBeIncomplete, day)
	}
	sort.Strings(a.MayBeIncomplete)
	a.mergeUsual = usual(ttm)

	for _, p := range partNames {
		sum, ok := parts[p.part]
		if !ok {
			continue
		}
		if waitingPart(p.part) {
			a.WaitingSeconds += sum.Seconds
		}
		sp := statsPart{Part: p.part, Name: p.name, Seconds: sum.Seconds, Started: sum.Starts}
		if sum.Starts > 0 {
			sp.AverageSeconds = sum.Seconds / int64(sum.Starts)
		}
		a.Parts = append(a.Parts, sp)
	}
	for i := range a.Parts {
		p := &a.Parts[i]
		if waitingPart(p.Part) && a.WaitingSeconds > 0 {
			p.Share = float64(p.Seconds) / float64(a.WaitingSeconds)
		}
		if waitingPart(p.Part) && p.Seconds > 0 && (a.BiggestWait == nil || p.Seconds > a.BiggestWait.Seconds) {
			big := *p
			a.BiggestWait = &big
		}
	}

	// The pull requests: how many ended, time to merge for one repository,
	// redone and thrown away.
	fromAt, toAt := from, to.AddDate(0, 0, 1)
	var merged []time.Duration
	for _, p := range rows.pulls {
		note(p.ComputedAt)
		if p.Outcome == stats.OutcomeOpen || p.Ended.Before(fromAt) || !p.Ended.Before(toAt) {
			continue
		}
		a.EndedPulls++
		if p.Redone || p.Reopened {
			a.Wasted.PRsRedone++
		}
		switch p.Outcome {
		case stats.OutcomeClosed:
			a.Wasted.PRsClosed++
			for _, part := range p.Parts {
				a.Wasted.TimeThrownSeconds += part.Seconds
			}
		case stats.OutcomeMerged:
			merged = append(merged, p.Ended.Sub(p.Opened))
		}
	}
	if !updated.IsZero() {
		u := updated.UTC()
		a.Updated = &u
	}

	// The runs: idle ones in the period, and each agent's last 24 hours.
	dayAgo := now.Add(-24 * time.Hour)
	agents := map[string]*stats.AgentRuns{}
	var agentOrder []string
	var spans [][2]time.Time
	today := to
	for _, run := range rows.runs {
		end := run.Ended
		if end.IsZero() {
			end = now
		}
		if end.After(today) {
			spans = append(spans, [2]time.Time{run.Started, end})
		}
		if run.Started.Before(dayAgo) {
			continue
		}
		k := strings.ToLower(run.Repo) + "\x00" + strings.ToLower(run.Agent)
		ag := agents[k]
		if ag == nil {
			ag = &stats.AgentRuns{Name: run.Agent, Answers: map[string]int{}}
			agents[k] = ag
			agentOrder = append(agentOrder, k)
		}
		ag.Runs++
		if !run.DidSomething && !run.Ended.IsZero() {
			ag.Idle++
		}
		if run.Role == string(launcher.RoleReviewer) {
			ag.Reviewer = true
		}
		if strings.HasPrefix(run.Run, "s-") {
			ag.StartedByMergepace = true
		}
		for code, n := range run.Answers {
			ag.Answers[code] += n
		}
	}

	// Runs that did nothing: the same rows and count as the Report's.
	a.Wasted.RunsIdle, a.Wasted.Runs = idleRunsIn(rows.agents)
	a.Agents = sumAgents(rows.agents)

	a.Wasted.TasksGivenBack, a.Wasted.TasksRanOut = d.TasksGivenBack, d.TasksRanOut
	a.Wasted.TasksNoPR = d.TasksGivenBack + d.TasksRanOut
	a.Wasted.TestsStopped, a.Wasted.TestsStoppedMinutes = d.TestsStopped, d.TestsStoppedMinutes
	a.Wasted.MainBreaks = d.MainBreaks
	a.Wasted.TasksTaken = d.TasksTaken
	a.Wasted.MainRedAfterMergeSeconds = d.MainRedSecondsAfterMerge

	switch {
	case len(rows.days) == 0 && len(rows.pulls) == 0 && len(rows.runs) == 0 && len(a.Agents) == 0:
		a.State, a.Message = statsNoDataYet, "No numbers yet: Mergepace works them out every 15 minutes from what agents do. Come back once agents have opened pull requests."
	case f.CheckOff:
		a.State, a.Message = statsNoCheck, msgStatsNoCheck
	case !stats.EnoughData(a.EndedPulls):
		a.State, a.Message = statsFewDays, stats.NotEnoughYet(a.EndedPulls)
		for _, day := range rows.days {
			if d := day.Day.UTC().Format(time.DateOnly); a.FirstDay == "" || d < a.FirstDay {
				a.FirstDay = d
			}
		}
	default:
		a.State = statsReady
	}
	if !stats.EnoughData(a.EndedPulls) {
		return a
	}

	// The suggestions' inputs, from the sums above.
	wait := func(part string) stats.Wait {
		p := parts[part]
		return stats.Wait{Times: p.Starts, Total: secondsOf(p.Seconds), Longest: secondsOf(p.Longest)}
	}
	in := stats.SuggestInput{
		CheckOff:            f.CheckOff,
		CheckPlanBlocked:    f.PlanBlocked,
		CheckRequired:       f.Required,
		CheckRequireUnknown: f.RequireUnknown,
		PeopleWaits:         map[string]stats.Wait{stats.LineDefault: wait(store.PartReviewPeopleDefault)},
		CommitsWithResults:  d.CommitsWithResults,
		CommitsFailed:       d.CommitsFailed,
		FixTests:            secondsOf(parts[stats.PartFixTests].Seconds),
		PullsReviewed:       d.PRsReviewed,
		PullsChangesAsked:   d.PRsChangesAsked,
		FixReview:           secondsOf(parts[stats.PartFixReview].Seconds),
		ChangesAskedRounds:  d.ChangesAsked,
		TestWaitUsual:       usual(testWait),
		TestWaitSlowest:     secondsOf(parts[stats.PartTests].Longest),
		TestsWaited:         secondsOf(parts[stats.PartTests].Seconds),
		AllWaited:           secondsOf(a.WaitingSeconds),
		TestRuns:            d.TestsRuns,
		TestRunsStopped:     d.TestsStopped,
		StoppedRan:          time.Duration(d.TestsStoppedMinutes) * time.Minute,
		Generated:           f.Generated,
		TasksTaken:          d.TasksTaken,
		TasksGivenBack:      d.TasksGivenBack,
		TasksRanOut:         d.TasksRanOut,
		ClaimLength:         f.ClaimLength,
		ReviewerWaits:       wait(stats.PartReviewAgent),
		ReviewerRuns:        d.ReviewerRuns,
		StartsHeldBudget:    d.StartsHeldBudget,
		StartsHeldLimit:     d.StartsHeldLimit,
		MergeWaits:          wait(stats.PartMerge),
		AgentWaits:          wait(stats.PartAgent),
		MergeGoal:           f.MergeGoal,
		NoTaskAnswers:       map[string]int{},
		MostAgentsToday:     mostAtOnce(spans, today, now),

		ReviewerLauncherWorks: f.ReviewerLauncherWorks,
		BuilderLauncherWorks:  f.BuilderLauncherWorks,
		Flaky:                 f.Flaky.Tests,
		MergeLimit:            f.MergeLimit,
		MergeCIMinutes:        f.MergeCIMinutes,
		RepeatedFindings:      f.RepeatedFindings,
		OpenTasks:             f.OpenTasks,
		EmptyStarts:           f.EmptyStarts,
		Flow:                  stats.FlowInputOf(rows.flow),
	}
	if in.ClaimLength <= 0 {
		in.ClaimLength = 120 * time.Minute
	}
	if d.ReviewerRuns > 1 {
		in.ReviewerGap = secondsOf(d.ReviewerGapSeconds / int64(d.ReviewerRuns-1))
	}
	if len(repos) == 1 {
		in.MergeUsual = median(merged)
	} else {
		in.MergeUsual = usual(ttm)
	}
	in.MainRedShare = mainRedShare(d.MainRedSeconds, from, to, now)
	for code, n := range answers {
		if code != "assigned" {
			in.NoTaskAnswers[code] = n
		}
	}
	in.MainTotals = mainTotalsOf(d)
	breaks := make([]stats.SavedBreak, 0, len(rows.breaks))
	for _, b := range rows.breaks {
		breaks = append(breaks, stats.SavedBreak{Repo: b.Repo, Pull: b.PR, From: b.FailingFrom, To: b.FailingTo})
	}
	in.MainBreaks = stats.BreaksIn(breaks, from, now)
	in.Files = fileUses(rows.files, len(repos) > 1)
	in.Blockers = blockers(rows.blockers, rows.tasks, endedPulls(rows.pulls, rows.blockers, f.PullEnded), len(repos) > 1, f.BlockerRoots)
	for _, k := range agentOrder {
		in.Agents = append(in.Agents, *agents[k])
	}

	a.suggested = stats.Suggest(in)
	for _, sg := range a.suggested {
		adv := advice(sg, repos)
		if top, _, ok := stats.TopRepeatedFinding(f.RepeatedFindings, nil); ok && sg.ID == stats.SuggestRepeatedFindings && len(repos) == 1 {
			adv.Link = houseRuleFrom(repos[0], knowledge.FromReviews{Files: top.Pattern, Pulls: top.PRs})
		}
		a.Suggestions = append(a.Suggestions, adv)
	}
	if len(a.Suggestions) == 0 && a.State == statsReady {
		a.NothingToSuggest = stats.NothingToSuggest()
	}
	return a
}

// storedNames gives repos in the casing the stored rows use, so links and
// names don't echo the caller's casing. A repository with no rows keeps
// the name it was given.
func storedNames(repos []string, rows statsRows) []string {
	stored := map[string]string{}
	add := func(repo string) {
		if _, ok := stored[strings.ToLower(repo)]; !ok {
			stored[strings.ToLower(repo)] = repo
		}
	}
	for _, x := range rows.days {
		add(x.Repo)
	}
	for _, x := range rows.agents {
		add(x.Repo)
	}
	for _, x := range rows.pulls {
		add(x.Repo)
	}
	for _, x := range rows.tasks {
		add(x.Repo)
	}
	for _, x := range rows.runs {
		add(x.Repo)
	}
	out := make([]string, len(repos))
	for i, repo := range repos {
		out[i] = repo
		if name, ok := stored[strings.ToLower(repo)]; ok {
			out[i] = name
		}
	}
	return out
}

// sumAgents adds up the saved per-agent rows into one row per agent (the
// rows are kept by stable agent name, so two start IDs of one agent are one;
// ignoring case), in name order. Account rows are left out.
func sumAgents(days []store.StatsDay) []statsAgent {
	type total struct {
		row statsAgent
		ttm stats.Histogram
	}
	by := map[string]*total{}
	for _, d := range days {
		if d.Account {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(d.Agent))
		t := by[k]
		if t == nil {
			t = &total{row: statsAgent{Agent: d.Agent}}
			by[k] = t
		}
		t.row.Tasks += d.TasksTaken
		t.row.GivenBack += d.TasksGivenBack
		t.row.PRs += d.PRs
		t.row.Merged += d.Merged
		t.row.ChangesAsked += d.ChangesAsked
		t.row.Reviews += d.Reviews
		t.row.Runs += d.Runs
		t.row.RunsIdle += d.RunsIdle + d.RunsSilent
		for i := range t.ttm {
			t.ttm[i] += d.TimeToMerge[i]
		}
	}
	out := []statsAgent{}
	for _, k := range sortedMapKeys(by) {
		t := by[k]
		t.row.UsualMergeSeconds = int64(usual(t.ttm) / time.Second)
		out = append(out, t.row)
	}
	return out
}

// mainTotals is the wasted-work numbers as the one reading of "main broke".
func (w statsWasted) mainTotals() stats.MainTotals {
	return stats.MainTotals{Merges: w.MainBreaks, RedAfterMerge: secondsOf(w.MainRedAfterMergeSeconds)}
}

// mainTotalsOf is the one reading of "main broke" every screen uses: d's
// merges that broke main and the time main failed after them, red time
// that merges share counted once.
func mainTotalsOf(d store.StatsDay) stats.MainTotals {
	return stats.MainTotals{
		Merges:        d.MainBreaks,
		Red:           secondsOf(d.MainRedSeconds),
		RedAfterMerge: secondsOf(d.MainRedSecondsAfterMerge),
	}
}

// mainTotalsFor is repo's mainTotalsOf over the last days days, from the
// stored numbers; ok is false when they can't be read.
func (s *Server) mainTotalsFor(ctx context.Context, repo string, days int) (stats.MainTotals, bool) {
	x := s.statsStore()
	if x == nil {
		return stats.MainTotals{}, false
	}
	now := s.Now()
	from, to := statsPeriod(days, now)
	rows, err := readStatsRows(ctx, x, []string{repo}, from, to, now)
	if err != nil || len(rows.days) == 0 {
		// Nothing stored for the period isn't "main was fine".
		return stats.MainTotals{}, false
	}
	var d store.StatsDay
	for _, day := range rows.days {
		if day.Agent == "" {
			d.MainBreaks += day.MainBreaks
			d.MainRedSeconds += day.MainRedSeconds
			d.MainRedSecondsAfterMerge += day.MainRedSecondsAfterMerge
		}
	}
	return mainTotalsOf(d), true
}

// mainRedShare is the share of the period main's tests failed, 0 to 1.
// Today is only partly over, so it counts the time up to now for today.
func mainRedShare(redSeconds int64, from, to, now time.Time) float64 {
	span := minTime(to.AddDate(0, 0, 1), now).Sub(from)
	if span <= 0 {
		return 0
	}
	return float64(redSeconds) / span.Seconds()
}

// minTime is the earlier of a and b.
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func secondsOf(s int64) time.Duration { return time.Duration(s) * time.Second }

// median is the middle of list (the mean of the two middle ones for an
// even count), 0 for none.
func median(list []time.Duration) time.Duration {
	if len(list) == 0 {
		return 0
	}
	l := slices.Clone(list)
	slices.Sort(l)
	n := len(l)
	if n%2 == 1 {
		return l[n/2]
	}
	return (l[n/2-1] + l[n/2]) / 2
}

// usual is the median of a histogram, as its bucket's upper bound ("about
// N"); values past the last bound count as twice it. 0 when it is empty.
func usual(h stats.Histogram) time.Duration {
	var n int
	for _, c := range h {
		n += c
	}
	if n == 0 {
		return 0
	}
	half, seen := (n+1)/2, 0
	for i, c := range h {
		if seen += c; seen >= half {
			if i < len(stats.Buckets) {
				return stats.Buckets[i]
			}
			break
		}
	}
	return 2 * stats.Buckets[len(stats.Buckets)-1]
}

// mostAtOnce is the most runs going at the same time on today's UTC day
// (from today to now).
func mostAtOnce(spans [][2]time.Time, today, now time.Time) int {
	type edge struct {
		at time.Time
		d  int
	}
	var edges []edge
	for _, s := range spans {
		start := s[0]
		if start.Before(today) {
			start = today
		}
		if !s[1].After(start) || start.After(now) {
			continue
		}
		edges = append(edges, edge{start, 1}, edge{s[1], -1})
	}
	slices.SortFunc(edges, func(x, y edge) int {
		// An end sorts before a start at the same time.
		return cmp.Or(x.at.Compare(y.at), x.d-y.d)
	})
	most, n := 0, 0
	for _, e := range edges {
		n += e.d
		most = max(most, n)
	}
	return most
}

// refIn names a file or blocker of repo: just the name for one repository,
// "owner/name: name" across several, so two repositories' files stay
// apart.
func refIn(repo, name string, several bool) string {
	if several {
		return repo + ": " + name
	}
	return name
}

// fileUses sums each file over the period: the most pull requests at once,
// their average over the days it was changed, and the tasks that waited
// for it and for how long.
func fileUses(rows []store.StatsFile, several bool) []stats.FileUse {
	type sum struct {
		use  stats.FileUse
		days int
		most int
	}
	byKey := map[string]*sum{}
	var order []string
	for _, r := range rows {
		k := strings.ToLower(r.Repo) + "\x00" + r.Path
		x := byKey[k]
		if x == nil {
			x = &sum{use: stats.FileUse{Path: refIn(r.Repo, r.Path, several)}}
			byKey[k] = x
			order = append(order, k)
		}
		x.use.MostAtOnce = max(x.use.MostAtOnce, r.MostOpen)
		x.most += r.MostOpen
		x.days++
		x.use.TasksWaited += r.TasksWaited
		x.use.Waited += secondsOf(r.WaitedSeconds)
	}
	out := make([]stats.FileUse, 0, len(order))
	for _, k := range order {
		x := byKey[k]
		x.use.AverageAtOnce = float64(x.most) / float64(x.days)
		out = append(out, x.use)
	}
	return out
}

// endedPulls is the pull requests of the period that merged or closed, by
// blockers' key, and the pull requests blocking says tasks waited on that
// ended knows aren't open (a person's has no stored row). One still open,
// reopened, or not known isn't in it.
func endedPulls(pulls []store.StatsPull, blocking []store.StatsBlocker, ended func(pr int) bool) map[string]bool {
	out := map[string]bool{}
	for _, b := range blocking {
		if n, isPull := strings.CutPrefix(b.Blocker, "pr:"); isPull && ended != nil {
			if pr, err := strconv.Atoi(n); err == nil && ended(pr) {
				out[strings.ToLower(b.Repo)+"\x00"+b.Blocker] = true
			}
		}
	}
	for _, p := range pulls {
		if p.Outcome == stats.OutcomeMerged || p.Outcome == stats.OutcomeClosed {
			out[strings.ToLower(p.Repo)+"\x00pr:"+strconv.Itoa(p.PR)] = true
		}
	}
	return out
}

// blockers sums what tasks waited on over the period. A pull request in
// ended is gone: it is never named as the thing to merge first. Each blocker lists
// the task rounds that named it, sharing its time equally (stats_blockers
// keeps the time per blocker, not per task).
func blockers(rows []store.StatsBlocker, tasks []store.StatsTask, ended map[string]bool, several bool, roots func(map[string][]string) map[string]route.BlockerRoot) []stats.Blocker {
	type sum struct {
		repo, name string
		waited     int64
	}
	byKey := map[string]*sum{}
	var order []string
	for _, r := range rows {
		k := strings.ToLower(r.Repo) + "\x00" + r.Blocker
		x := byKey[k]
		if x == nil {
			x = &sum{repo: r.Repo, name: r.Blocker}
			byKey[k] = x
			order = append(order, k)
		}
		x.waited += r.WaitedSeconds
	}
	waiting := map[string][]string{}
	for _, t := range tasks {
		for _, b := range t.Blockers {
			k := strings.ToLower(t.Repo) + "\x00" + b
			if _, ok := byKey[k]; ok && !slices.Contains(waiting[k], t.Task) {
				waiting[k] = append(waiting[k], t.Task)
			}
		}
	}
	var found map[string]route.BlockerRoot
	if roots != nil && !several {
		ask := map[string][]string{}
		for _, k := range order {
			if x := byKey[k]; !strings.HasPrefix(x.name, "pr:") {
				ask[x.name] = waiting[k]
			}
		}
		found = roots(ask)
	}
	out := make([]stats.Blocker, 0, len(order))
	for _, k := range order {
		x := byKey[k]
		ref, isPull := x.name, strings.HasPrefix(x.name, "pr:")
		if isPull {
			ref = "#" + strings.TrimPrefix(ref, "pr:")
		}
		b := stats.Blocker{Ref: refIn(x.repo, ref, several), IsPull: isPull, Gone: isPull && ended[k]}
		if root, ok := found[x.name]; ok && !isPull {
			b.Root, b.NotTask, b.Gone = root.Ref, root.NotTask, root.Gone
		}
		if n := len(waiting[k]); n > 0 {
			each := secondsOf(x.waited / int64(n))
			for _, t := range waiting[k] {
				b.Tasks = append(b.Tasks, stats.BlockedTask{Ref: refIn(x.repo, t, several), Waited: each})
			}
		}
		out = append(out, b)
	}
	return out
}

// anchorPage is the Mergepace page a suggestion anchor is on ("" for none).
func anchorPage(anchor string) string {
	switch anchor {
	case stats.AnchorRequireCheck:
		return "setup"
	case stats.AnchorWho, stats.AnchorInstructions, stats.AnchorPace, stats.AnchorHouseRules:
		return "rules"
	case stats.AnchorBudget, stats.AnchorTwoTasks, stats.AnchorYours:
		return "agents"
	case stats.AnchorHot, stats.AnchorAll:
		return "report"
	}
	return ""
}

// advice is a suggestion as the answer gives it. A link to one of
// Mergepace's pages is given for one repository only (the pages are per
// repository); across several the anchor alone is.
func advice(sg stats.Suggestion, repos []string) statsAdvice {
	action := sg.Action()
	if action == stats.ActionPullRequest {
		// The answer and the Org page link to the guide; the button is the
		// repository's Report (ciFirstStepOffered).
		action = stats.ActionDoc
	}
	out := statsAdvice{ID: sg.ID, Kind: string(sg.ShownKind()), Sentence: sg.Sentence, Numbers: sg.Numbers, Why: sg.Why,
		Action: string(action), TimeInvolved: sg.TimeInvolved, Count: sg.Count}
	if out.Numbers == nil {
		out.Numbers = []stats.Number{}
	}
	switch action {
	case stats.ActionOpen:
		page := anchorPage(sg.Anchor)
		if strings.HasPrefix(sg.Anchor, stats.AnchorStartPrefix) {
			page = "agents"
		}
		out.Link = sg.Anchor
		if len(repos) == 1 && page != "" {
			out.Link = repoPath(repos[0]) + "/" + page + sg.Anchor
			if at, ok := orgAnchors[sg.Anchor]; ok && page == "rules" { // Rules has moved: its panel now
				out.Link = repoPath(repos[0]) + at[0]
			}
		}
	case stats.ActionHost:
		out.HostPage, out.HostRef = sg.HostLink, sg.HostRef
	case stats.ActionDoc:
		out.Link = sg.DocLink
	}
	return out
}

// statsDays reads ?days=: 7 when it is missing; ok is false for any value
// but 3, 7, 14 or 30.
func statsDays(v string) (int, bool) {
	if v == "" {
		return 7, true
	}
	d, err := strconv.Atoi(v)
	return d, err == nil && slices.Contains(statsPeriods, d)
}

// apiStats is GET /api/v1/stats?repo=owner/name&days=7: one repository's
// stats, for an access key that works on it.
func (s *Server) apiStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	if !validRepo(repo) {
		writeErr(w, http.StatusUnprocessableEntity, `"repo" must be owner/name, for example ?repo=acme/app.`)
		return
	}
	if !inScope(w, r, repo) {
		return
	}
	days, ok := statsDays(q.Get("days"))
	if !ok {
		writeErr(w, http.StatusUnprocessableEntity, msgStatsDays)
		return
	}
	a, err := s.readStats(r, []string{repo}, days)
	switch {
	case a.State == statsNoDatabase:
		writeErr(w, http.StatusServiceUnavailable, msgStatsNoDatabase)
	case err != nil:
		// A database is set but couldn't be read (starting up, or not
		// reachable for now): ErrNoDatabase from the store lands here too.
		s.Log.Warn("stats", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, msgStatsFailed)
	default:
		s.shownFor(r, &a)
		writeJSON(w, http.StatusOK, a)
	}
}

// shownFor sets the kinds a's suggestions show for its one repository
// (shownAt): auto only where Mergepace would make the change.
func (s *Server) shownFor(r *http.Request, a *statsAnswer) {
	if len(a.Repos) == 1 && len(a.Suggestions) > 0 {
		s.shownAt(r.Context(), a.Repos[0], a, s.Now())
	}
}

// reportStats is the Report JSON's "stats" for repo and the report's
// period, ending on made's day, with the page's saved facts (nil: read as
// ever). A period the stats don't
// offer (an old replay's) has none. Without a database it says so
// (no_database), and a failed read says that (failed): the report stands
// on its own either way.
func (s *Server) reportStats(r *http.Request, repo string, days int, made time.Time, facts *reportFacts) *statsAnswer {
	if !slices.Contains(statsPeriods, days) {
		return nil
	}
	repos, unchecked := s.seeableRepos(r, []string{repo})
	a, err := seeableStatsWith(r.Context(), s, repos, days, made, facts)
	if unchecked {
		a.AccessMessage = msgStatsAccessUnchecked
	}
	if err != nil && a.State != statsNoDatabase {
		s.Log.Warn("report stats", "repo", repo, "err", err)
	}
	s.shownFor(r, &a)
	return &a
}
