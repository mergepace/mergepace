package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// suggestionView is one of the replay's suggestions as the Report shows it:
// what Mergepace would change, and the one thing to do about it (design,
// docs/design/stats "Suggestions that act").
type suggestionView struct {
	replay.Suggestion
	// Done is true when Mergepace already does it: shown under "Already
	// on", not as a to-do.
	Done bool
	// Href and Label are the one action: a setting or a guide. Both are ""
	// when Done or when the action isn't available here.
	Href, Label string
	// Post is the button's address instead of Href: Mergepace opens a pull
	// request (the light first step, ciFirstStepOffered).
	Post string
	// Unavailable is true when there is no page to act on yet: the screen
	// says replay.NotAvailable instead of a dead end.
	Unavailable bool
}

// suggestionViews are the suggestions the Report shows for rep. A
// suggestion for something Mergepace can't do yet is left out. A reader who
// may not change the setup (mayChange false) gets no button that opens a
// pull request, only the guide link; the server refuses the press anyway.
func (s *Server) suggestionViews(rep *replay.Report, mayChange bool) []suggestionView {
	if rep == nil {
		return nil
	}
	dispatcherOn := s.startsAgentsFor(rep.Repo)
	var out []suggestionView
	for _, sg := range rep.Shown(dispatcherOn) {
		v := suggestionView{Suggestion: sg}
		switch {
		case sg.Kind == replay.KindDone:
			v.Done = true
		case sg.Target == replay.TargetHandout:
			v.Href, v.Label = repoPath(rep.Repo)+"/rules#handout", "Open the settings"
		case sg.Target == replay.TargetCIDoc && mayChange && s.ciFirstStepOffered(rep.Repo):
			v.Post, v.Label = repoPath(rep.Repo)+"/setup/"+setupCIFirstStep, ciFirstStepButton
		case sg.Target == replay.TargetCIDoc && s.ciDocsURL() != "":
			v.Href, v.Label = s.ciDocsURL(), "See how"
		default:
			v.Unavailable = true
		}
		out = append(out, v)
	}
	return out
}

// suggestionGroups splits the suggestions into what is already on and what
// a person can change, so a done item never sits under a "change" heading.
type suggestionGroups struct{ Done, Todo []suggestionView }

func (s *Server) suggestionGroups(rep *replay.Report, mayChange bool) suggestionGroups {
	var g suggestionGroups
	for _, v := range s.suggestionViews(rep, mayChange) {
		if v.Done {
			g.Done = append(g.Done, v)
		} else {
			g.Todo = append(g.Todo, v)
		}
	}
	return g
}

// startsAgentsFor is true when Mergepace can start agents for repo: the
// dispatcher runs and repo has a launcher that is neither paused nor
// broken. A repository without one is told to set pace itself.
func (s *Server) startsAgentsFor(repo string) bool {
	if s.Launch.Held == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return len(s.workingLaunchers(ctx, repo)) > 0
}

// The Report's periods (3, 7, 14 and 30 days), as the Period group shows.
// reportPeriods are the Period choices, Week and Month (docs/design/app,
// "Screens › Report"); ?days=3 and ?days=14 still open, with neither on.
var reportPeriods = []struct {
	Days  int
	Label string
}{{weekDays, "Week"}, {monthDays, "Month"}}

// Activity filters ("Everything that happened"): the ?show= value, and the
// words on its link. The empty value is Everything.
var activityFilters = []struct{ Key, Label string }{
	{"", "Everything"}, {"merged", "Merged"}, {"problems", "Problems"}, {"reviews", "Reviews"}, {"tasks", "Tasks taken"}, {"changes", "Changes and actions"},
}

// activityStep is how many more events "Show older" loads.
const activityStep = 50

// reportData is the repository's Report page (reportPage).
type reportData struct {
	Repo string
	Days int
	// Head is the page head: "Your week" and the days it covers.
	Head ui.PageHead
	// Periods is the Period group, one link each.
	Periods []periodLink
	// WouldHave is "What Mergepace would have done" (wouldhave.go), nil
	// when it isn't shown.
	WouldHave *wouldHaveView
	Body      *reportBody
}

// periodLink is one choice in the Period group.
type periodLink struct {
	Days  int
	Label string
	Href string
	On   bool
}

// dayCell is one day of "Tests on main, day by day".
type dayCell struct {
	From time.Time
	Red  bool
}

// hotRow is one file of "Files changed by several pull requests at once".
type hotRow struct {
	Path string
	// AtOnce is the most pull requests open on it at the same time.
	AtOnce int
}

// reportBody is everything under the Report's header: it is drawn by the
// page when a read is stored, and loaded by the part that polls while one
// runs (reportBodyPart).
type reportBody struct {
	uiMsg
	Repo string
	Days int
	Show string // the activity filter's key
	// Limit is how many events the list asked for; Before is where the
	// next page of "Changes and actions" starts (a store.AuditCursor).
	Limit  int
	Before string
	// State is what to draw: "start" (nothing read yet: the page asks the
	// part to start one), "reading", "failed" or "ready".
	State string
	// Saved is "Updated 3 minutes ago · updating" while the git-host facts
	// shown are saved ones (reportFactsFor); "" otherwise.
	Saved    string
	Progress string
	Err      string
	Busy     bool // couldn't start a read now; the part tries again shortly
	Rep      *replay.Report
	// Updated is when the numbers shown were worked out: now for the
	// tiles counted from the stored numbers (they are read on each visit),
	// the start of the GitHub read for the tiles counted from it (#5651).
	Updated time.Time
	// Poll is true while the part has more to bring in: a read that runs,
	// or the changed files of a finished one.
	Poll  bool
	Cells []dayCell
	Hot   []hotRow
	// Window names the period's days ("7–13 Nov") for the tiles counted
	// from the stored numbers; RepWindow names the days of the read from
	// GitHub (its own From and To, #3266) for the tiles counted from it.
	// Each tile says its own.
	Window    string
	RepWindow string
	Activity  *activityView
	// Calls is the "GitHub calls" card (hoststate.go), nil when there is
	// no git host to count.
	Calls *reportCalls
	// FirstMerge is the line "First agent pull request merged 2.2 h after
	// the first run." (#1241): empty (no line) unless a first run step came
	// before the first merge. It doesn't depend on the period.
	FirstMerge string
	// Stats are "What to change", "Where the time went" and "Wasted work"
	// (stats.go's numbers), drawn when a read is ready.
	Stats *reportStatsView
	// Part: drawn by the part that polls (reportBodyPart), which also
	// brings the header's download button up to date.
	Part bool
	// Skip is how many suggestions Skip has passed (?skip=), and Charts
	// the four charts of a ready read (reportcharts.go, #196).
	Skip   int
	Charts *reportCharts
}

// SkipAction is the suggestion card's Skip: the same page showing the next
// suggestion. Nothing is saved.
func (b *reportBody) SkipAction(next int) *uiAction {
	return &uiAction{Label: "Skip", Href: "?days=" + strconv.Itoa(b.Days) + "&skip=" + strconv.Itoa(next) + "#suggestion-card", Aria: "Skip this suggestion"}
}

// skipOf is the ?skip= of the Report: 0 when missing or not a small count.
func skipOf(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("skip"))
	if err != nil || n < 0 || n > 100 {
		return 0
	}
	return n
}

	return "Last " + strconv.Itoa(b.Days) + " days in one line"
}

// Downloadable is whether "Download the data (JSON)" has its file: the
// numbers are read and so are the changed files, as report.json waits
// for. Until then the button is off and says "Not ready yet" (#3062).
func (b *reportBody) Downloadable() bool {
	return b != nil && b.State == "ready" && b.Rep != nil && !b.Rep.FilesPending
}

// activityView is "Everything that happened": the filter group, the list
// and "Show older".
type activityView struct {
	uiMsg
	Repo    string
	Days    int
	Show    string
	Filters []activityFilter
	Rows    []activityRow
	// ChangeBack is where "Change back" leads (Rules › Recent changes),
	// set only in the filter "Changes and actions" for someone who may
	// change the repository's rules; "" shows no link.
	ChangeBack string
	// MoreHref is the "Show older" link (the next 50), "" when nothing
	// older is held.
	MoreHref string
	MorePart string // the same for htmx: the list alone
	Limit    int
	// Intro is the line above the list of "Changes and actions" when it
	// reads the database ("" otherwise); Notice says the database
	// couldn't be read ("" when it could).
	Intro  string
	Notice string
	// AllHref is "Everything that happened" on the Overview: the Report's
	// list, with the same filter.
	AllHref string
}

// activityRow is a row of the list: the sentence, and whether it is a
// saved setting change, which "Change back" can lead to.
type activityRow struct {
	activity
	Setting bool
	// UndoAt is where "Change back" leads when the change isn't a saved
	// setting and Recent changes can't undo it (undoPathOf); "" for
	// Recent changes.
	UndoAt string
}

// activityFilter is one choice in the Show group.
type activityFilter struct {
	Label string
	Href  string // the page, for a browser without script
	Part  string // the list alone, for htmx
	On    bool
}

// dayCells splits rep's period into days (24 hours each, from its start)
// and marks those with tests failing on the default branch. A day with
// stored numbers (red, by its UTC date) is marked from them, the same time
// main failed that the other screens show; a day without falls back to the
// failing runs the code host lists in rep.
func dayCells(rep *replay.Report, red map[time.Time]bool) []dayCell {
	n := int((rep.To.Sub(rep.From) + 24*time.Hour - 1) / (24 * time.Hour))
	n = max(1, min(n, 30))
	cells := make([]dayCell, n)
	for i := range cells {
		from := rep.From.Add(time.Duration(i) * 24 * time.Hour)
		to := from.Add(24 * time.Hour)
		cells[i].From = from
		if r, ok := red[dayOfUTC(from)]; ok {
			cells[i].Red = r
			continue
		}
		for _, w := range rep.RedMain {
			if w.From.Before(to) && w.To.After(from) {
				cells[i].Red = true
			}
		}
	}
	return cells
}

// dayOfUTC is t's date at midnight UTC, as stored days are keyed.
func dayOfUTC(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// storedRedDays is, for each day of rep's period with stored numbers for
// the whole repository, whether main's tests failed that day. nil when
// there is no database or it can't be read: the strip then keeps the code
// host's runs.
func (s *Server) storedRedDays(ctx context.Context, repo string, rep *replay.Report) map[time.Time]bool {
	x := s.statsStore()
	if x == nil {
		return nil
	}
	days, err := x.StatsDays(ctx, []string{repo}, dayOfUTC(rep.From), dayOfUTC(rep.To))
	if err != nil {
		s.Log.Warn("report red days", "repo", repo, "err", err)
		return nil
	}
	red := map[time.Time]bool{}
	for _, d := range days {
		if d.Agent != "" {
			continue
		}
		k := dayOfUTC(d.Day)
		red[k] = red[k] || d.MainRedSeconds > 0
	}
	return red
}

// reportBodyFor reads the stored report (starting one when start is set
// and there is none) and builds what the Report shows under its header.
func (s *Server) reportBodyFor(ctx context.Context, repo string, days int, show string, limit int, before string, start, seeUsage, changeBack bool, mayUndo func() bool, facts *reportFacts) *reportBody {
	b := &reportBody{Repo: repo, Days: days, Show: show, Limit: limit, Before: before}
	c, ok, busy := s.latestOrStart(repo, days, start)
	b.Busy = busy
	switch {
	case !ok:
		b.State, b.Poll = "start", true
	case !c.Done:
		b.State, b.Progress, b.Poll = "reading", strings.TrimSuffix(c.Progress, "…"), true
	case c.Err != "" || c.Report == nil:
		b.State, b.Err = "failed", c.Err
	default:
		b.State, b.Rep, b.Updated = "ready", c.Report, c.Started
		b.Poll = c.Report.FilesPending
		b.Cells = dayCells(c.Report, s.storedRedDays(ctx, repo, c.Report))
		for _, h := range c.Report.HotFiles {
			b.Hot = append(b.Hot, hotRow{Path: h.Path, AtOnce: h.MaxOverlap + 1})
		}
		b.Stats = s.reportStatsViewFor(ctx, repo, days, seeUsage, mayUndo, facts)
		b.RepWindow = periodWords(c.Report.From, c.Report.To)
	}
	b.Window = periodWords(statsPeriod(days, s.Now()))
	if b.Stats != nil && b.Stats.Counted {
		b.Updated = s.Now()
	}
	b.Activity = s.activityList(ctx, s.auditReader(), repo, days, show, limit, before, changeBack)
	b.Calls = s.reportCallsFor(ctx, repo)
	b.FirstMerge = s.firstMergeLine(ctx, repo)
	return b
}

// FirstMergeReader reads when a repository's first run and first merged
// agent pull request were recorded (store.DB.OnboardingTimes). Without one,
// the Report leaves the line out.
type FirstMergeReader interface {
	OnboardingTimes(ctx context.Context, repo string) (code, taken, firstMerge time.Time, err error)
}

// firstMergeLine is the Report's time to first merge, from the saved
// onboarding steps (no GitHub call), or "" when it isn't counted.
func (s *Server) firstMergeLine(ctx context.Context, repo string) string {
	r, _ := s.Usage.(FirstMergeReader)
	if r == nil {
		return ""
	}
	code, taken, merged, err := r.OnboardingTimes(ctx, repo)
	if err != nil {
		s.Log.Warn("report first merge", "repo", repo, "err", err)
		return ""
	}
	return stats.FirstMergeLine(code, taken, merged)
}

// reportPage is the repository's Report. A stored read is drawn in the
// page itself, so it works without script; otherwise the page asks the
// body part to start one (only a page's own request starts reads).
func (s *Server) reportPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.rememberRepo(w, r, repo)
	d := s.page(r, pageData{Title: "Report for " + repo, Repo: repo, Repos: s.myRepos(r), Tab: tabReport})
	days := s.days(r, repo)
	rd := &reportData{Repo: repo, Days: days, Head: reportHeadOf(repo, days, s.Now()), WouldHave: s.wouldHaveFor(r, repo, days)}
	for _, p := range reportPeriods {
		rd.Periods = append(rd.Periods, periodLink{Days: p.Days, Label: p.Label, Href: "?days=" + strconv.Itoa(p.Days), On: p.Days == days})
	}
	facts, saved := s.reportFactsFor(r, repo)
	rd.Body = s.reportBodyFor(r.Context(), repo, days, showFilter(r), showLimit(r), beforeCursor(r), false, s.usageShown(r, repo), s.mayChangeBack(r, repo, showFilter(r)), s.mayUndo(r, repo), facts)
	rd.Body.Saved, rd.Body.Skip = saved, skipOf(r)
	s.withMakeTask(r, repo, rd.Body.Stats)
	rd.Body.chartsAfterMakeTask(s, repo)
	if rd.Body.Stats != nil && r.URL.Query().Get("undone") == "1" {
		rd.Body.Stats.Undone = msgUndone
	}
	d.ReportPage = rd
	s.render(w, "report", "layout.html", d)
}

// reportBodyPart is the Report's body for htmx: it starts a read when
// there is none (or "Try again" asks, ?retry=1), and polls while one runs.
func (s *Server) reportBodyPart(w http.ResponseWriter, r *http.Request, repo string, days int) {
	// Only the page itself starts reading: htmx sends HX-Request, which
	// another site can't add to a plain link or redirect.
	start := r.Header.Get("HX-Request") == "true" && r.Header.Get("Sec-Fetch-Site") != "cross-site"
	if start && r.URL.Query().Get("retry") == "1" {
		s.retryRead(repo, days)
	}
	facts, saved := s.reportFactsFor(r, repo)
	b := s.reportBodyFor(r.Context(), repo, days, showFilter(r), showLimit(r), beforeCursor(r), start, s.usageShown(r, repo), s.mayChangeBack(r, repo, showFilter(r)), s.mayUndo(r, repo), facts)
	b.Saved, b.Skip = saved, skipOf(r)
	s.withMakeTask(r, repo, b.Stats)
	b.chartsAfterMakeTask(s, repo)
	b.Part = true
	s.render(w, "report", "reportbody", b)
}

// retryRead starts a new read of repo over days when the last one failed:
// "Try again" doesn't wait out the minutes a visit would.
func (s *Server) retryRead(repo string, days int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *job
	for _, j := range s.jobs {
		if strings.EqualFold(j.Repo, repo) && j.Days == days && (latest == nil || j.Started.After(latest.Started)) {
			latest = j
		}
	}
	if latest == nil || !latest.Done || latest.Err == "" {
		return
	}
	j := &job{ID: newID(), Repo: repo, Days: days, Started: s.Now(), Progress: "Starting"}
	if s.addJobLocked(j) {
		go s.run(j)
	}
}

// slowestPulls is how many pull requests "Slowest pull requests" lists.
const slowestPulls = 5

// reportStatsView is the Report's three stats sections: "What to change",
// "Where the time went" and "Wasted work", drawn from the stored numbers
// (stats.go) and nothing else. It is drawn under a ready read; when it
// can't be read, the sections say why instead.
type reportStatsView struct {
	uiMsg
	// Trains is "CI runs saved by trains" (#5872); nil when trains ran
	// none in the period or can't be read.
	Trains *reportTrains
	// MainRed is how long main's tests failed in the period, from the
	// stored days ("3.6 h failing", or "none failing"); "" when they weren't counted (#5651).
	MainRed string
	// NoDatabase: without one, the sections are one note (no_database);
	// HostingDoc is its "How" link, "" when there is none.
	NoDatabase bool
	HostingDoc string
	// Failed is the sentence when a database is set but couldn't be read.
	Failed string
	// Lost are the events_lost notes, one per day; Few is the few_days note.
	Lost []string
	Few  string
	// Dropped is the note that events were dropped unsaved since this
	// server started (events.Log.DroppedTotal); empty, as in normal
	// running, when none were.
	Dropped string

	// Flow is the Flow strip above What to change; nil when it isn't shown (#6469).
	Flow *reportFlow

	// What to change: each suggestion once (#2929). Suggestions are the
	// first reportTopOpen open, More the rest of them, folded; NotHere are
	// the ones this server has no page for yet, folded apart.
	Count       string // "3 suggestions": Suggestions and More
	Suggestions []reportSuggestion
	More        []reportSuggestion
	NotHere     []reportSuggestion
	Nothing     string // nothing_to_suggest
	TooFew      string // not enough pull requests yet
	// Applied are the changes Mergepace made whose Undo is still offered
	// (#4935), newest first, above the suggestions (anchor #applied);
	// Undone says an Undo just went through.
	Applied []reportApplied
	Undone  string
	// Made are the tasks made with "Make one task" in the last 7 days
	// that weren't undone, each with Undo (report_maketask.go, #34).
	Made []reportMade
	// inWindow are the suggestions Applied stands for (suggestShown).
	inWindow map[int]bool
	// MoreOpen and NotHereOpen: a tile links to a suggestion folded there,
	// so the fold shows open (#4195).
	MoreOpen, NotHereOpen bool
	// tiles is each Numbers tile's link to the suggestion that fixes it
	// (reportTiles); nil until the suggestions are worked out.
	tiles map[string]*reportTile

	// Where the time went.
	NoData  bool   // no_data_yet
	NoCheck string // no_check: the sentence, "" when the check runs
	SetupAt string // Setup, where the check is turned on
	// SinkTitle and SinkText are the biggest time sink in one sentence.
	SinkTitle, SinkText string
	// BigName and BigShare are the same biggest wait for "This week in one
	// line" and the fold's summary ("the reviewer agent", "31%").
	BigName, BigShare string
	Parts             []reportPart
	NotKnown          string
	WaitTotal         string
	WorkTotal         string
	Slow              []slowPull

	// Week is "This week vs last week": nil when the stored numbers can't
	// be read (the other sections say why). WeekThis and WeekLast name its
	// columns with their days ("This week, 7–13 Nov").
	Week               *digest.Week
	WeekThis, WeekLast string

	// Counted: the stored numbers of the period were read, so the
	// Report's tiles show them (each number once, from the same function
	// as the sections and This week vs last week): Merged is mergedIn's
	// count, MayBeLow when a day of the period lost events, and Stopped
	// and StoppedMinutes are the test runs stopped by a newer push, as
	// Wasted work says them.
	Counted  bool
	Merged   int
	MayBeLow bool
	// MergeUsual and MergeSlow are the time to merge of those same pull
	// requests (the middle one, and the slowest 1 in 10), as This week vs
	// last week's "Time to merge (usual)" says it; "" when none merged.
	MergeUsual, MergeSlow string
	Stopped               int
	StoppedMinutes        int

	// Wasted work, one line each.
	Wasted []string

	// Usage is the Usage section: nil without a store of usage rollups.
	Usage *reportUsage
	// SelfHealed is "Mergepace fixed by itself" (#3952), nil when the
	// counts can't be read.
	SelfHealed *reportSelfHealed

	// Flaky tests of the last 7 days: Flaky is nil when there were none.
	Flaky *reportFlaky
	// RedTime is "Main red time" (saved events), nil when main wasn't red
	// in the period.
	RedTime *reportMainRed
	// Quarantine is the quarantined tests and how often each failed in
	// the period (#4002): nil when none is quarantined.
	Quarantine *reportQuarantine

	// Agents: one row per stable agent name, the accounts that opened
	// pull requests without asking Mergepace apart, and the reviews made
	// on the code host. NoAgents is the section's no_data_yet state.
	NoAgents bool
	// Reviews is the reviews of all agents in the period: Numbers' "reviews",
	// the same count as the Reviews column.
	Reviews int
	Agents  []reportAgent
	// AgentsUsage: the Agents table has the Usage column (the person may
	// see usage and it was read).
	AgentsUsage bool
	Accounts    []reportAccount
	HostReviews string // "Reviews on GitHub (by account, not by agent): …", "" for none

	// For the answer and the charts (reportcharts.go, #196): merged per
	// day with last week's average, where a change spends its time, how
	// long main failed, and This week vs last week's merged counts.
	mergedBars         ui.Bars
	timeStack          *ui.Stack
	timeLine           string
	mainRed            time.Duration
	weekThis, weekLast int
	hasWeek            bool
}

// QuarantineReader reads a repository's quarantined tests and how often
// each failed in [from, to) (store.DB.QuarantineFailures). Without one the
// Report leaves the section out.
type QuarantineReader interface {
	QuarantineFailures(ctx context.Context, repo string, from, to time.Time) (map[string]int, []QuarantinedTest, error)
}

// QuarantinedTest is one quarantined test: its flaky test issue (0 when
// not found yet).
type QuarantinedTest = store.QuarantinedTest

// reportQuarantine is the Report's "Quarantined tests" section.
type reportQuarantine struct {
	Count int
	Note  string
	Rows  []reportQuarantineRow
}

// reportQuarantineRow is one quarantined test.
type reportQuarantineRow struct {
	Name     string
	Issue    int
	IssueURL string // "" until the issue is found
	Failures string
}

// quarantineFor builds the section from the saved list and failed tests,
// or nil when nothing is quarantined or the read fails.
func (s *Server) quarantineFor(ctx context.Context, repo string, from, to time.Time, days int) *reportQuarantine {
	r, _ := s.Usage.(QuarantineReader)
	if r == nil {
		return nil
	}
	// The saved failed tests end at the period's end: to is a day's start.
	counts, list, err := r.QuarantineFailures(ctx, repo, from, to.AddDate(0, 0, 1))
	if err != nil {
		s.Log.Warn("report quarantine", "repo", repo, "err", err)
		return nil
	}
	if len(list) == 0 {
		return nil
	}
	v := &reportQuarantine{Count: len(list), Note: "Failures are counted from the failed test runs Mergepace read in this period."}
	if days > 7 {
		v.Note += " It keeps them for a week, so a longer period shows the last 7 days."
	}
	for _, q := range list {
		row := reportQuarantineRow{Name: q.Test, Issue: q.Issue, Failures: strconv.Itoa(counts[q.Test])}
		if q.Issue > 0 {
			row.IssueURL = "https://github.com/" + repo + "/issues/" + strconv.Itoa(q.Issue)
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// reportFlaky is the Report's "Flaky tests" section.
type reportFlaky struct {
	Count   int    // how many flaky tests, for the fold's summary
	Summary string // "3 tests failed and then passed on the same commit: …"
	Rows    []reportFlakyRow
	More    string // "Showing the 10 most often flaky of 14.", "" when all are shown
	Note    string // how the minutes are counted
}

// reportFlakyRow is one flaky test: how many main and pull request runs
// it broke and the minutes of held work.
type reportFlakyRow struct {
	Name, Kind      string // Kind: "test", or "CI job (matched by job only)"
	Main, PRs, Held string
	Commits         string
}

// reportFlakyFor builds the section from the repository's flaky events, or
// nil when no test was flaky in the last 7 days.
func reportFlakyFor(f stats.FlakySummary) *reportFlaky {
	if f.Total == 0 {
		return nil
	}
	v := &reportFlaky{
		Count: f.Total,
		Summary: plural(f.Total, "test", "tests") + " failed and then passed on the same commit in the last 7 days: " +
			plural(f.Main, "run", "runs") + " on main and " + plural(f.PRs, "run", "runs") + " on pull requests broke, " +
			"and agents' new work was held for " + stats.Duration(f.Held) + ".",
		Note: "Held work counts the time main was failing on those commits, until its tests passed again. Pull request runs hold none.",
	}
	for _, t := range f.Tests {
		kind := "test"
		if t.JobOnly {
			kind = "CI job (matched by job only)"
		}
		v.Rows = append(v.Rows, reportFlakyRow{Name: t.Name, Kind: kind, Commits: strconv.Itoa(t.Commits),
			Main: strconv.Itoa(t.Main), PRs: strconv.Itoa(t.PRs), Held: stats.Duration(t.Held)})
	}
	if f.Total > len(f.Tests) {
		v.More = "Showing the " + strconv.Itoa(len(f.Tests)) + " most often flaky of " + strconv.Itoa(f.Total) + "."
	}
	return v
}

// reportAgent is one row of the Report's "Agents" table. "—" means it doesn't
// apply or there is nothing to say.
type reportAgent struct {
	Name                                 string
	Tasks, PRs, Merged, Rounds, Usual    string
	Runs, DidNothing, GivenBack, Reviews string
	Idle                                 bool // half or more of its runs did nothing
	// Usage is its usage over the period (usageOf), drawn only when the
	// table has the Usage column.
	Usage string
	// For the Usage cell: the agent's lower-case name, merged pull
	// requests and reviews, and whether it reviews.
	key             string
	merged, reviews int
	reviewer        bool
}

// reportAccount is a code host account's pull requests that didn't go through
// Mergepace ("Not through Mergepace").
type reportAccount struct {
	Name, PRs, Merged, Usual string
}

// reportSuggestion is one suggestion of "What to change".
type reportSuggestion struct {
	orgSuggestion
	Why  string
	Done bool // Mergepace already does it
	// MakeTask is where rule 26's "Make one task" opens its confirm page,
	// for a viewer with write access (report_maketask.go); "" otherwise.
	MakeTask string
}

// reportApplied is one change Mergepace made, shown with Undo for 7 days:
// what it did on which day, the numbers behind it, and Undo for those who
// may change the setting (the rest are told who can).
type reportApplied struct {
	ID      int64
	Text    string
	Numbers string
	CanUndo bool
	Undo    string // where Undo posts
	Days    int    // the Report's period, kept after Undo
}

// Pill is the line's label: what Mergepace did on its own.
func (a reportApplied) Pill() *uiPill {
	return &uiPill{Text: "Mergepace did this", Tone: pillTone(toneGreen)}
}

// UndoAction is the line's one action: a plain post (the Report is drawn
// again after it), keeping the period.
func (a reportApplied) UndoAction() *uiAction {
	u := uiPostAction("Undo", a.Undo, "id", strconv.FormatInt(a.ID, 10), "days", strconv.Itoa(a.Days))
	u.Plain, u.Primary = true, true
	return u
}

// reportAppliedOf is the Report's line for each change in window, for the
// period of days; mayUndo says whether the viewer may undo them (asked
// only when there is one).
func reportAppliedOf(repo string, days int, window []store.SuggestionApplied, mayUndo func() bool) []reportApplied {
	if len(window) == 0 {
		return nil
	}
	can := mayUndo != nil && mayUndo()
	out := make([]reportApplied, 0, len(window))
	for _, r := range window {
		did := suggestDid(targetOf(r))
		if did == "" {
			continue
		}
		out = append(out, reportApplied{ID: r.ID, CanUndo: can, Undo: repoPath(repo) + "/report/undo", Days: days,
			Text:    notify.CleanText("Mergepace did this on "+r.AppliedAt.UTC().Format("Mon 2 Jan")+": "+did, 300) + ".",
			Numbers: notify.CleanText(r.Because, 300)})
	}
	return out
}

// reportPart is one part of "Where the time went".
type reportPart struct {
	Name           string
	Hours, Average string
	Started        int
	Share          string
	Seconds, Max   float64 // for the bar
	Biggest        bool
}

// slowPull is one of the slowest pull requests with where its time went.
type slowPull struct {
	PR    string
	URL   string
	Agent string
	Total string
	Parts string
	secs  int64
	num   int
}

// weekView is the Overview's "This week" (#281).
type weekView struct {
	ReportHref string
	Tiles      []weekTile
}

// weekTile is one number of "This week": Num is "–" when it isn't known.
// Hint says what it measures, when that needs saying.
type weekTile struct {
	Num   string
	Label string
	Hint  string
}

// weekFor is "This week": merged, the typical time to merge and the merges
// that broke main, from the stored statistics and numbers; the rest of the
// week's numbers are on the Report (#2928). Merged is the Report's Merged tile at 7 days:
// mergedIn's count once anything is counted, GitHub's count of all pull
// requests before that (#3266). It reads nothing from the code host, and
// starts no read.
func (s *Server) weekFor(ctx context.Context, repo string) *weekView {
	const dash = "–"
	merged, usual, failed := dash, dash, dash
	counted, now := false, s.Now()
	if x := s.statsStore(); x != nil {
		from, to := statsPeriod(weekDays, now)
		repos := []string{repo}
		if rows, err := readStatsRows(ctx, x, repos, from, to, now); err == nil {
			a := sumStats(repos, weekDays, now, rows, statsFacts{})
			if a.State != statsNoDataYet {
				counted = true
				m := mergedNumbersOf(rows.pulls, from, to)
				merged = strconv.Itoa(m.N)
				if m.N > 0 {
					usual = replay.FormatHours(m.Usual.Hours())
				}
			}
		}
	}
	if c, ok, _ := s.latestOrStart(repo, weekDays, false); ok && c.Done && c.Err == "" && c.Report != nil {
		// Until something is counted (or while the store can't be read),
		// GitHub's count stands in, as on the Report's Merged tile.
		if !counted {
			merged = strconv.Itoa(c.Report.PullsMerged)
		}
	}
	// The one total of how long main's tests failed on the Overview
	// (#2923): the "Last N days" summary leaves out its own, the code
	// host's runs of any workflow.
	brokeLabel, brokeHint := "merges broke the tests on main", ""
	if t, ok := s.mainTotalsFor(ctx, repo, weekDays); ok {
		failed = strconv.Itoa(t.Merges)
		if t.Merges > 0 {
			brokeLabel += " (failing " + t.Failing() + ")"
			brokeHint = stats.MainTotalsHint
		}
	}
	return &weekView{ReportHref: repoPath(repo) + "/report?days=7", Tiles: []weekTile{
		{Num: merged, Label: "pull requests merged"}, {Num: usual, Label: "typical time to merge"},
		{Num: failed, Label: brokeLabel, Hint: brokeHint},
	}}
}

// weekForViewer is weekFor for the person on r. The week has no number that
// depends on who looks (the security alerts moved to the Report, #2928).
func (s *Server) weekForViewer(r *http.Request, repo string) *weekView {
	return s.weekFor(r.Context(), repo)
}

// weekDays is how long "This week" is: the 7 days the Report's own period
// of 7 days covers, so the numbers match the Report at ?days=7.
const weekDays = 7

// weekLookBack is how many days before last week the review looks for
// counted days, to tell a quiet week from one before counting started.
const weekLookBack = 60

// mainRedIn is how long main's tests failed in the stored days (the whole
// repository's rows, not each agent's): the one total that Today, the
// digest, This week vs last week and the Report's Numbers and More show.
func mainRedIn(days []store.StatsDay) time.Duration {
	var secs int64
	for _, day := range days {
		if day.Agent == "" {
			secs += day.MainRedSeconds
		}
	}
	return secondsOf(secs)
}

// weekOf is one week's numbers, from the same sums and rows the Report's
// sections use: a is sumStats of the week and rows what it was read from.
// since is the first day anything was counted (zero when nothing was): a
// week that began before it, or with is Partial; one with a day that lost events is Lost (its numbers show, marked).
func weekOf(a statsAnswer, rows statsRows, from, to, since time.Time) stats.Week {
	w := stats.Week{Ended: a.EndedPulls, TasksDropped: a.Wasted.TasksNoPR}
	w.RunsIdle, _ = idleRunsIn(rows.agents)
	w.Partial = since.IsZero() || since.After(from)
	w.Lost = lostIn(rows.days)
	for _, day := range rows.days {
		if day.Agent != "" {
			continue
		}
		w.Reviewed += day.PRsReviewed
		w.ChangesAsked += day.PRsChangesAsked
	}
	w.MainRed = mainRedIn(rows.days)
	m := mergedNumbersOf(rows.pulls, from, to)
	w.Merged, w.MergeMedian = m.N, m.Usual
	return w
}

// weeklyReview is repo's "This week vs last week": the numbers, and the
// top suggestions as the Org page orders them (problems first, then by the
// time involved), each with at most its one action. link turns one of
// Mergepace's own pages into the address shown ("" drops the link, as a
// server with no public address does). ok is false when the stored numbers
// can't be read; nothing is then said about the week. withUsage adds the
// row "Tokens per merged pull request": only for people who may see the
// repository's usage, or for a digest sent to its chosen destination.
func (s *Server) weeklyReview(ctx context.Context, repo string, withUsage bool, link func(string) string) (*digest.Week, bool) {
	w, _, ok := s.weeklyReviewWeeks(ctx, repo, withUsage, link)
	return w, ok
}

// weekPair is the two weeks This week vs last week compares.
type weekPair struct{ This, Last stats.Week }

// weeklyReviewWeeks is weeklyReview with the two weeks it was said from,
// for the Report's answer and its merged-per-day line (#196): read once.
func (s *Server) weeklyReviewWeeks(ctx context.Context, repo string, withUsage bool, link func(string) string) (*digest.Week, weekPair, bool) {
	x := s.statsStore()
	if x == nil {
		return nil, weekPair{}, false
	}
	now, repos := s.Now(), []string{repo}
	from, to := statsPeriod(weekDays, now)
	rows, err := readStatsRows(ctx, x, repos, from, to, now)
	if err != nil {
		s.Log.Warn("weekly review", "repo", repo, "err", err)
		return nil, weekPair{}, false
	}
	before := now.AddDate(0, 0, -weekDays)
	pFrom, pTo := statsPeriod(weekDays, before)
	prev, err := readStatsRows(ctx, x, repos, pFrom, pTo, now)
	if err != nil {
		s.Log.Warn("weekly review", "repo", repo, "err", err)
		return nil, weekPair{}, false
	}
	// Runs are read from the start of a period to now: last week keeps only
	// its own, or this week's idle runs would count in both.
	prev.runs = slices.DeleteFunc(prev.runs, func(r store.StatsRun) bool { return !r.Started.Before(pTo.AddDate(0, 0, 1)) })
	a := sumStats(repos, weekDays, now, rows, s.statsFacts(ctx, repos))
	b := sumStats(repos, weekDays, before, prev, statsFacts{})
	// Where counting began: the first stored day, looking back a while
	// before last week so a quiet week isn't taken for one not counted.
	since := time.Time{}
	early, err := x.StatsDays(ctx, repos, pFrom.AddDate(0, 0, -weekLookBack), pFrom.AddDate(0, 0, -1))
	if err != nil {
		s.Log.Warn("weekly review", "repo", repo, "err", err)
		return nil, weekPair{}, false
	}
	for _, list := range [][]store.StatsDay{early, prev.days, rows.days} {
		for _, d := range list {
			if d.Agent == "" && (since.IsZero() || d.Day.Before(since)) {
				since = d.Day.UTC()
			}
		}
	}
	this, last := weekOf(a, rows, from, to, since), weekOf(b, prev, pFrom, pTo, since)
	if s.Events != nil {
		eps := stats.MainRedEpisodes(s.Events.KeptLonger(repo), now)
		fillRed(&this, eps, from, to, now)
		fillRed(&last, eps, pFrom, pTo, now)
	}
	pair := weekPair{This: this, Last: last}
	// Tokens per merged pull request: the Usage section's number (only
	// pull requests whose runs all reported), with how many it is from.
	var tokens *stats.WeekRow
	if rd := s.reportUsageReader(); withUsage && rd != nil {
		thisPer, errThis := readPerMerged(ctx, rd, repo, mergedIn(rows.pulls, from, to))
		lastPer, errLast := readPerMerged(ctx, rd, repo, mergedIn(prev.pulls, pFrom, pTo))
		if errThis != nil || errLast != nil {
			// No row rather than a wrong one.
			s.Log.Warn("weekly review usage", "repo", repo, "err", errors.Join(errThis, errLast))
		} else {
			r := weekTokensRow(thisPer, lastPer, this, last)
			tokens = &r
		}
	}

	w := &digest.Week{Suggestions: []digest.WeekSuggestion{}}
	if !this.HasData() && !last.HasData() {
		w.Note = stats.WeekNoData()
		return w, pair, true
	}
	w.Numbers = stats.WeekRows(this, last)
	if tokens != nil {
		// After the time to merge, where WeekRows put it before.
		at := min(2, len(w.Numbers))
		w.Numbers = slices.Insert(w.Numbers, at, *tokens)
	}
	if !stats.EnoughData(a.EndedPulls) {
		w.Note = stats.WeekNotEnough(a.EndedPulls)
		return w, pair, true
	}
	var todo []orgSuggestion
	for _, sg := range a.Suggestions {
		if sg.Kind != string(stats.KindDone) { // Mergepace does it: never a to-do
			todo = append(todo, s.orgSuggestionOf(repo, a, sg))
		}
	}
	sort.SliceStable(todo, func(i, j int) bool { return orgBefore(todo[i], todo[j]) })
	for _, o := range todo[:min(orgTopMax, len(todo))] {
		sg := digest.WeekSuggestion{Sentence: o.Sentence, Numbers: o.Numbers}
		switch {
		case o.Href == "":
			sg.Action = stats.NotAvailable
		case strings.HasPrefix(o.Href, "/"):
			if l := link(o.Href); l != "" {
				sg.Action, sg.Link = o.Link, l
			}
		default:
			sg.Action, sg.Link = o.Link, o.Href
		}
		w.Suggestions = append(w.Suggestions, sg)
	}
	if len(w.Suggestions) == 0 {
		w.Note = stats.WeekNothing()
	}
	return w, pair, true
}

// The Report's Usage section (usage design, "Screens › Report", U16 part
// 1: the four numbers, the tier comparison and the Agents table's Usage
// column), read for the Report's period from the stored rollups:
// usage_daily for the numbers, stats_pulls' usage columns for merged pull
// requests, and usage_tasks for each task's tier.

// The Report's tables, built for the shared "table" component (#4148).

// pathCell is a file path, set in the mono face.
func pathCell(p string) template.HTML {
	return `<span class="path">` + cellText(p) + `</span>`
}

// TimeTable is "Where the time went": each part, its time and its share.
func (v *reportStatsView) TimeTable() *uiTable {
	t := &uiTable{Label: "Time in each part", RowHead: true, Num: []int{1, 2, 3},
		Head: []string{"Part", "Time in all", "Times it started", "Average each time", "Share of waiting"}}
	for _, p := range v.Parts {
		name := cellText(p.Name)
		if p.Biggest {
			name = cellBold(p.Name)
		}
		t.Rows = append(t.Rows, []template.HTML{name, cellText(p.Hours), cellText(strconv.Itoa(p.Started)), cellText(p.Average), cellBar(p.Seconds, p.Max, p.Share, false)})
	}
	return t
}

// AgentsTable is "Agents": one row per agent name.
func (v *reportStatsView) AgentsTable() *uiTable {
	t := &uiTable{Label: "Agents", RowHead: true,
		Head: []string{"Agent", "Tasks taken", "Pull requests", "Merged", "Changes asked, average", "Usual time to merge", "Runs", "Did nothing", "Given back"}}
	if v.AgentsUsage {
		t.Head = append(t.Head, "Usage")
	}
	t.Head = append(t.Head, "Reviews")
	for _, a := range v.Agents {
		nothing := cellText(a.DidNothing)
		if a.Idle {
			nothing = cellBold(a.DidNothing)
		}
		row := []template.HTML{cellText(a.Name), cellText(a.Tasks), cellText(a.PRs), cellText(a.Merged), cellText(a.Rounds), cellText(a.Usual), cellText(a.Runs), nothing, cellText(a.GivenBack)}
		if v.AgentsUsage {
			row = append(row, cellText(a.Usage))
		}
		t.Rows = append(t.Rows, append(row, cellText(a.Reviews)))
	}
	return t
}

// AccountsTable is "Not through Mergepace".
func (v *reportStatsView) AccountsTable() *uiTable {
	t := &uiTable{Label: "Not through Mergepace", RowHead: true, Head: []string{"Account", "Pull requests", "Merged", "Usual time to merge"}}
	for _, a := range v.Accounts {
		t.Rows = append(t.Rows, []template.HTML{cellText(a.Name), cellText(a.PRs), cellText(a.Merged), cellText(a.Usual)})
	}
	return t
}

// Table is the flaky tests.
func (f *reportFlaky) Table() *uiTable {
	t := &uiTable{Label: "Flaky tests", RowHead: true, Head: []string{"Test", "Commits", "Runs on main", "Runs on pull requests", "Held agents"}}
	for _, r := range f.Rows {
		name := cellText(r.Name)
		if r.Kind != "test" {
			name = cells(name, " ", `<span class="hint">`+cellText(r.Kind)+`</span>`)
		}
		t.Rows = append(t.Rows, []template.HTML{name, cellText(r.Commits), cellText(r.Main), cellText(r.PRs), cellText(r.Held)})
	}
	return t
}

// Table is the quarantined tests.
func (q *reportQuarantine) Table() *uiTable {
	t := &uiTable{Label: "Quarantined tests", RowHead: true, Head: []string{"Test", "Issue", "Failed"}}
	for _, r := range q.Rows {
		issue := cellText("not filed yet")
		if r.Issue != 0 {
			issue = cellLink(r.IssueURL, "#"+strconv.Itoa(r.Issue)+" ↗", true)
		}
		t.Rows = append(t.Rows, []template.HTML{cellText(r.Name), issue, cellText(r.Failures)})
	}
	return t
}

// TiersTable is "Light, standard and strong agents compared".
func (u *reportUsage) TiersTable() *uiTable {
	t := &uiTable{Label: "Agents by tier", RowHead: true, Head: []string{"Agent kind", "Tasks taken", "Merged", "Review rounds, average", "Usage per merged", "Usual time to merge"}}
	for _, r := range u.Tiers {
		t.Rows = append(t.Rows, []template.HTML{cells(cellText(r.Name), "<br>", `<span class="hint">`+cellText(r.Label)+`</span>`), cellText(r.Tasks), cellText(r.Merged), cellText(r.Rounds), cellText(r.PerMerged), cellText(r.TTM)})
	}
	return t
}

// FailedNotice is the read that stopped on GitHub's limit, with its retry.
func (b *reportBody) FailedNotice() *uiNotice {
	text := "GitHub stopped answering partway through. It limits how much one app can read per hour. Try again in a few minutes."
	if b.Err != "" {
		text += " " + b.Err
	}
	return &uiNotice{Tone: toneBad, Text: text, Action: &uiAction{Label: "Try again", Href: fmt.Sprintf("/r/%s/report?days=%d", b.Repo, b.Days),
		Get: fmt.Sprintf("/r/%s/report/part?days=%d&full=1&retry=1", b.Repo, b.Days), Target: "#report-body"}}
}

// ReadingNotice is the line while a read runs.
func (b *reportBody) ReadingNotice() *uiNotice {
	p := b.Progress
	if p == "" {
		p = "Starting"
	}
	return &uiNotice{Text: fmt.Sprintf("Reading the last %d days from GitHub: %s. This takes about a minute the first time.", b.Days, p)}
}

// NoReportsNotice says no agent reports usage yet, with Setup's step.
func (u *reportUsage) NoReportsNotice() *uiNotice {
	return &uiNotice{Tone: toneWarn, Text: "No agent reports its usage here yet. Runs are counted, but how much they used is not known. Claude Code and Codex can report it with a small step; other agents stay \"not known\".",
		Action: &uiAction{Label: "Set up usage reports", Href: u.SetupAt}}
}

// NoDBNotice says the wait times and suggestions need a database.
func (v *reportStatsView) NoDBNotice(rest string) *uiNotice {
	n := &uiNotice{Tone: toneWarn, Text: "Wait times and suggestions need a database. Without one, Mergepace can't keep the numbers they're made from. " + rest + " Whoever runs this server sets DATABASE_URL."}
	if v.HostingDoc != "" {
		n.Action = &uiAction{Label: "How ↗", Href: v.HostingDoc}
	}
	return n
}

// NoCheckNotice says wait times after a pull request opens need the check.
func (v *reportStatsView) NoCheckNotice() *uiNotice {
	return &uiNotice{Tone: toneWarn, Text: "Wait times after a pull request opens need Mergepace's check.", Action: &uiAction{Label: "Turn it on in Setup", Href: v.SetupAt}}
}

// replayHotTable is the replay page's "Files many open pull requests
// touched at once", for the shared "table" component.
func replayHotTable(r *replay.Report) *uiTable {
	t := &uiTable{Label: "Files many open pull requests touched at once", RowHead: true, Num: []int{1},
		Head: []string{"File", "Pull requests", "Other open PRs on it, on average"}}
	var max float64
	for _, h := range r.HotFiles {
		max = math.Max(max, h.AvgOverlap)
	}
	for _, h := range r.HotFiles {
		file := pathCell(h.Path)
		if h.Generated {
			file = cells(file, ` <span class="tag">generated</span>`)
		}
		t.Rows = append(t.Rows, []template.HTML{file, cellText(strconv.Itoa(h.Pulls)),
			cellBar(h.AvgOverlap, max, fmt.Sprintf("%.1f (up to %d)", h.AvgOverlap, h.MaxOverlap), false)})
	}
	return t
}
