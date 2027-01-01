package web

import (
	"context"
	"encoding/json"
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

	"github.com/mergepace/mergepace/internal/safe"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/readfail"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/weekrows"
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
			v.Href, v.Label = repoPath(rep.Repo)+"/agents?open=atonce", "Open the settings"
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
	// Head is the page head: the Report and its question.
	Head ui.PageHead
	// Periods is the Period group, one link each.
	Periods []periodLink
	Body    *reportBody
}

// periodLink is one choice in the Period group.
type periodLink struct {
	Days  int
	Label string
	Href  string
	On    bool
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
	host *codehost.Info // the repository's own code host; nil on the main one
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
	// mainUntested is reportFacts.MainUntested.
	mainUntested bool
	// Saved is "Updated 3 minutes ago · updating" while the git-host facts
	// shown are saved ones (reportFactsFor); "" otherwise.
	Saved    string
	Progress string
	Err      string
	Busy     bool // couldn't start a read now; the part tries again shortly
	Rep      *replay.Report
	// Older is "Numbers from 5 minutes ago · updating" while the numbers are
	// the last finished ones and new ones are being made (reportNumbers).
	Older string
	// Updated is when the numbers shown were worked out: now for the
	// tiles counted from the stored numbers (they are read on each visit;
	// when the last finished ones were made while Older says so),
	// the start of the GitHub read for the tiles counted from it (#5651).
	Updated time.Time
	// Poll is true while the part has more to bring in: a read that runs,
	// or the changed files of a finished one.
	Poll bool
	// Again says how a ready Report brings in a newer read ("" when none
	// is due): "load" on the page, so opening it starts one when the read
	// shown is over refreshAge old, then "every 15s" while that runs. "load" too while Older is set.
	Again string
	// NewerSoon: the report shown is too old to download while a newer one
	// is being read (downloadWaits).
	NewerSoon bool
	Cells     []dayCell
	Hot       []hotRow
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
	// TokenReport is the token report's suggestion card (usage_suggest.go,
	// #159), from the saved suggestions; nil when none waits.
	TokenReport *tokenReportCard
	// Learned is "What Mergepace learned" (#555), from the saved trials; nil
	// when this server keeps none.
	Learned *learnedView
	// WouldHave is "What Mergepace would have done" (wouldhave.go), nil
	// when it isn't shown.
	WouldHave *wouldHaveView
	// Period names the days in full; Sections are the page's rows, and Panel
	// the row whose panel is drawn ("" on the page).
	Period   string
	Sections []ui.Features
	Panel    string
}

// PartHref is where the body asks for itself again: the page's rows, or the
// inside of the panel it is drawn in.
func (b *reportBody) PartHref() string {
	q := "?" + reportQuery(b.Days, b.Show, b.Limit, b.Before) + "&full=1"
	if b.Skip > 0 {
		q += "&skip=" + strconv.Itoa(b.Skip)
	}
	if b.Panel != "" {
		q += "&panel=" + b.Panel
	}
	return repoPath(b.Repo) + "/report/part" + q
}

// PartID is the element that is swapped then.
func (b *reportBody) PartID() string {
	if b.Panel != "" {
		return "report-panel"
	}
	return "report-body"
}

// SkipAction is the suggestion card's Skip: the same page showing the next
// suggestion. Nothing is saved.
func (b *reportBody) SkipAction(next int) *uiAction {
	skip := *b
	skip.Skip = next
	href, _, _ := strings.Cut(weekrows.At(repoPath(b.Repo), b.Days, "suggestion-card"), "#")
	return &uiAction{Label: "Skip", Href: href + "&skip=" + strconv.Itoa(next) + "#suggestion-card", Get: skip.PartHref(), Target: "#" + b.PartID(), Aria: "Skip this suggestion"}
}

// skipOf is the ?skip= of the Report: 0 when missing or not a small count.
func skipOf(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("skip"))
	if err != nil || n < 0 || n > 100 {
		return 0
	}
	return n
}

// Downloadable is whether "Download the data (JSON)" has its file: the
// numbers are read and so are the changed files, as report.json waits
// for. Until then the button is off and says "Not ready yet" (#3062).
func (b *reportBody) Downloadable() bool {
	return b != nil && b.State == "ready" && b.Rep != nil && !b.Rep.FilesPending && !b.NewerSoon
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
	// ChangeBack is where "Change back" leads (Settings › What changed here),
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
// and there is none) and builds what the Report shows under its header. Its
// numbers may be the last finished ones, no older than oldest (reportNumbers).
func (s *Server) reportBodyFor(ctx context.Context, repo string, days int, show string, limit int, before string, start, seeUsage, changeBack bool, mayUndo func() bool, facts *reportFacts, oldest time.Duration) *reportBody {
	b := &reportBody{Repo: repo, Days: days, Show: show, Limit: limit, Before: before, host: hostInfo(s.Router, repo)}
	c, ok, busy := s.latestOrStart(repo, days, start)
	b.Busy = busy
	var made time.Time // when Stats was
	switch {
	case !ok:
		b.State, b.Poll = "start", true
	case !c.Done:
		b.State, b.Progress, b.Poll = "reading", strings.TrimSuffix(c.Progress, "…"), true
	case c.Err != "" || c.Report == nil:
		b.State, b.Err = "failed", c.Err
	default:
		b.State, b.Rep, b.Updated = "ready", c.Report, c.Started
		switch {
		case !start && s.Now().Sub(c.Started) > refreshAge:
			b.Again = "load"
		case start && newerReadRuns(s, repo, days, c.Started):
			b.Again = "every 15s"
		}
		b.Poll = c.Report.FilesPending
		b.NewerSoon = downloadWaits(s, repo, days, c)
		b.Cells = dayCells(c.Report, s.storedRedDays(ctx, repo, c.Report))
		for _, h := range c.Report.HotFiles {
			b.Hot = append(b.Hot, hotRow{Path: h.Path, AtOnce: h.MaxOverlap + 1})
		}
		b.mainUntested = facts != nil && facts.MainUntested
		b.Stats, made = reportNumbers(ctx, s, repo, days, seeUsage, mayUndo, facts, oldest)
		b.RepWindow = periodWords(c.Report.From, c.Report.To)
	}
	b.Window = periodWords(statsPeriod(days, s.Now()))
	if b.Stats != nil && b.Stats.Counted {
		b.Updated = made
	}
	if old := s.Now().Sub(made); b.Stats != nil && old > reportKeptNow {
		b.Older = "Numbers from " + agoText(old) + " · updating"
		if b.Again == "" {
			b.Again = "load" // the new ones, being made
		}
	}
	b.Activity = s.activityList(ctx, s.auditReader(), repo, days, show, limit, before, changeBack)
	b.Calls = s.reportCallsFor(ctx, repo)
	b.FirstMerge = s.firstMergeLine(ctx, repo)
	return b
}

// downloadMaxAge is how old the stored report may be to be downloaded while
// a newer read runs. After a quiet time the last one can be days old: the
// page may show it with its age, a file can't say so.
const downloadMaxAge = 24 * time.Hour

// downloadWaits reports whether shown, the stored report of repo over days,
// is too old to download now because a newer one is being read. When that
// read ends without a report, the old one is offered again.
func downloadWaits(s *Server, repo string, days int, shown job) bool {
	to := shown.Report.To
	return !to.IsZero() && s.Now().Sub(to) > downloadMaxAge && newerReadRuns(s, repo, days, shown.Started)
}

// newerReadRuns says whether a read of repo over days started after shown
// still runs, its changed files included.
func newerReadRuns(s *Server, repo string, days int, shown time.Time) bool {
	rid := s.reportRepoID(repo)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if sameRepoRead(j, repo, rid) && j.Days == days && j.Started.After(shown) && (!j.Done || j.Report != nil && j.Report.FilesPending) {
			return true
		}
	}
	return false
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

// reportPage is the repository's Report: seven rows, each opening its chart
// and its parts in a side panel (weekrows). A stored read is drawn in the page
// itself, so it works without script; otherwise the page asks the body part to
// start one (only a page's own request starts reads). It asks the code host
// for nothing: who the person is comes from the answers already kept, and the
// part asks again when there is none.
func (s *Server) reportPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.rememberRepo(w, r, repo)
	look := r.WithContext(withKeptHost(r.Context()))
	b := reportBodyOf(s, look, repo, s.days(r, repo), false, reportKeptOldest)
	look = look.WithContext(context.WithValue(look.Context(), reportBodyKey{}, b))
	rd := &reportData{Repo: repo, Days: b.Days, Head: reportHead, Body: b}
	for _, p := range reportPeriods {
		rd.Periods = append(rd.Periods, periodLink{Days: p.Days, Label: p.Label, Href: "?days=" + strconv.Itoa(p.Days), On: p.Days == b.Days})
	}
	s.render(w, "report", "layout.html", s.page(look, pageData{Title: "Report for " + repo, Repo: repo, Repos: s.myRepos(r), Tab: tabReport, ReportPage: rd}))
}

// reportBodyKey holds the body a page is drawn with, for the panel in it.
type reportBodyKey struct{}

// reportBodyOf is the Report's body as r asks for it: the filter, the page of
// events and the suggestions passed over are in its address. oldest is how old
// kept numbers may be (reportNumbers). Drawn from kept state alone, with no kept
// role for the person, it asks for itself again at once: that request reads the
// role. The role is looked up before the body is drawn, as one that arrives
// meanwhile may not be in it.
func reportBodyOf(s *Server, r *http.Request, repo string, days int, start bool, oldest time.Duration) *reportBody {
	if b, _ := r.Context().Value(reportBodyKey{}).(*reportBody); b != nil && b.Repo == repo {
		here := *b
		return &here
	}
	roleUnread := keptHost(r.Context()) && s.Auth != nil && !s.keptAccessKnown(r, repo)
	facts, saved := s.reportFactsFor(r, repo)
	see := s.usageShown(r, repo)
	b := s.reportBodyFor(r.Context(), repo, days, showFilter(r), showLimit(r), beforeCursor(r), start, see, s.mayChangeBack(r, repo, showFilter(r)), s.mayUndo(r, repo), facts, oldest)
	b.Saved, b.Skip = saved, skipOf(r)
	b.WouldHave = s.wouldHaveFor(r, repo, days)
	if roleUnread && !b.Poll {
		b.Again = "load"
	}
	b.Learned = reportLearned(s, r, repo, days)
	if see {
		b.TokenReport = s.tokenReportCardFor(r.Context(), repo)
	}
	s.withMakeTask(r, repo, b.Stats)
	b.chartsAfterMakeTask(s, repo)
	if b.Stats != nil && r.URL.Query().Get("undone") == "1" {
		b.Stats.Undone = msgUndone
	}
	from, to := statsPeriod(days, s.Now())
	b.Period = periodLong(from, to)
	v := &panelValues{s: s, r: r, ctx: r.Context(), sp: panelSpot{repo: repo, base: repoPath(repo)}}
	week := weekFactsOf(b, s.Now())
	for _, sec := range featurelist.Sections(featurelist.Report) {
		out := ui.Features{ID: "section-" + strings.ReplaceAll(strings.ToLower(sec.Name), " ", "-"), Title: sec.Name}
		for _, f := range sec.Features {
			out.Rows = append(out.Rows, reportRow(v, f, week))
		}
		b.Sections = append(b.Sections, out)
	}
	return b
}

// reportPanelAt are the addresses of a Report row's panel, which keep the
// period.
func reportPanelAt(sp panelSpot, f featurelist.Feature, days int) panels.Page {
	at, q := sp.at(f), "?days="+strconv.Itoa(days)
	panel, closed := at.Panel, at.Close
	at.Self, at.Close = at.Self+q, closed+q
	at.Panel = func(id string) string { return panel(id) + q }
	at.Open = func(id string) string { return closed + q + "&open=" + id }
	return at
}

// reportRow is a row of the Report with what its panel shows in a few words.
func reportRow(v *panelValues, f featurelist.Feature, facts weekrows.Facts) ui.Row {
	row := panels.Row(f, v, reportPanelAt(v.sp, f, facts.Days))
	line, value, tone := weekrows.Say(f.ID, facts)
	if line != "" {
		row.Line = line
	}
	row.Value, row.Tone = value, tone
	if f.ID == weekrows.Learned && value == "" {
		row.Value = "Open" // what it tried isn't known
	}
	held := weekrows.Parts(f.ID)
	if f.ID == weekrows.Tokens {
		held = append(slices.Clone(held), "github-calls")
	}
	row.Data = []ui.Field{{Name: "parts", Value: strings.Join(held, " ")}}
	return row
}

// reportPanel fills the panel of a Report row: its chart, then its parts. days
// comes from the panel's address.
//
// The first answer is built from saved data alone, as the page is (withKeptHost,
// reportKeptOldest): it never waits on the code host or on new numbers. Numbers
// older than a minute say their age and the panel asks for new ones behind it
// (reportBodyPart).
func reportPanel(s *Server, r *http.Request, v *panelValues, f featurelist.Feature, p *ui.Panel) {
	r = r.WithContext(withKeptHost(r.Context()))
	b := reportBodyOf(s, r, v.sp.repo, s.days(r, v.sp.repo), false, reportKeptOldest)
	b.Panel = f.ID
	at := reportPanelAt(v.sp, f, b.Days)
	p.Self, p.Close.Href = at.Self, at.Close
	row := reportRow(v, f, weekFactsOf(b, s.Now()))
	p.Row = &row
	body, err := s.partial("report", "report-panel", b)
	if err != nil {
		s.Log.Error("report panel", "panel", f.ID, "err", err)
		p.Problem = "This part of the Report can't be shown just now. Try again in a minute."
	}
	p.Body = body
	next := map[string]struct{ label, id string }{weekrows.Time: {"See agents at once", "atonce"}, weekrows.Main: {"See what happens then", "flaky"}, weekrows.Tokens: {"Set a budget", "budget"}}
	if n, ok := next[f.ID]; ok {
		if to, ok := v.sp.feature(r.Context(), s, n.id); ok {
			p.Save = &ui.Action{Label: n.label, Href: v.sp.at(to).Open(n.id)}
		}
	}
}

// weekFactsOf are b's numbers as the rows say them.
func weekFactsOf(b *reportBody, now time.Time) weekrows.Facts {
	f := weekrows.Facts{Days: b.Days, Waiting: b.State == "start" || b.State == "reading"}
	f.TrialsRead = b.Learned != nil && !b.Learned.Unread
	if b.Learned != nil && len(b.Learned.Rows) > 0 {
		f.Trial, f.TrialState = b.Learned.Rows[0].Text, b.Learned.Rows[0].Pill.Text
	}
	if b.State != "ready" || b.Rep == nil {
		return f
	}
	f.Listed, f.HasListed = b.Rep.PullsMerged, true
	v := b.Stats
	if v == nil {
		return f
	}
	if f.Trial == "" && len(v.Applied) > 0 {
		f.Trial, f.TrialState = v.Applied[0].Text, "Changed"
	}
	if c := v.CardAt(0); c != nil {
		f.Advice = c.Sentence
		for _, r := range append(slices.Clone(v.Suggestions), v.More...) {
			if !r.Done {
				f.Advices++
			}
		}
	}
	if !v.Counted {
		return f
	}
	f.Counted = true
	f.Merged, f.LastWeek, f.HasLastWeek = v.Merged, v.weekLast, v.hasWeek
	f.Total, f.Ended, f.Usual = v.timeTotal, v.ended, v.usual
	if v.timeStack != nil {
		f.Steps, f.Unit = v.timeStack.Items, v.timeStack.Unit
	}
	from, to := statsPeriod(b.Days, now)
	f.Untested = b.mainUntested && b.Rep.MainRuns == 0
	f.Red, f.Length = v.mainRed, min(now.Sub(from), to.AddDate(0, 0, 1).Sub(from))
	f.GreenText, f.Green = v.greenText, v.green
	if v.RedTime != nil {
		f.Breaks = len(v.RedTime.episodes)
	}
	builders, others := codeAgents(v.Agents, v.Merged)
	for _, a := range builders {
		f.Agents = append(f.Agents, weekrows.Agent{Name: a.Name, Merged: a.merged})
	}
	f.Others = max(others, 0)
	f.Runs, f.Idle = v.runs, v.runsIdle
	if u := v.Usage; u != nil && !u.Hidden && !u.Failed && !u.NoReports {
		f.Usage = u.Total
	}
	return f
}

// reportBodyPart is the Report's rows for htmx, or with ?panel= the inside of
// one panel: it starts a read when there is none (or "Try again" asks,
// ?retry=1), and polls while one runs.
func (s *Server) reportBodyPart(w http.ResponseWriter, r *http.Request, repo string, days int) {
	// Only the page itself starts reading: htmx sends HX-Request, which
	// another site can't add to a plain link or redirect.
	start := r.Header.Get("HX-Request") == "true" && r.Header.Get("Sec-Fetch-Site") != "cross-site"
	if start && r.URL.Query().Get("retry") == "1" {
		s.retryRead(repo, days)
	}
	b := reportBodyOf(s, r, repo, days, start, reportKeptNow)
	b.Part = true
	if id := r.URL.Query().Get("panel"); slices.Contains(weekrows.IDs, id) {
		b.Panel = id
		s.render(w, "report", "report-panel", b)
		return
	}
	s.render(w, "report", "reportbody", b)
}

// retryRead starts a new read of repo over days when the last one failed:
// "Try again" doesn't wait out the minutes a visit would.
func (s *Server) retryRead(repo string, days int) {
	rid := s.reportRepoID(repo)
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *job
	for _, j := range s.jobs {
		if sameRepoRead(j, repo, rid) && j.Days == days && (latest == nil || j.Started.After(latest.Started)) {
			latest = j
		}
	}
	if latest == nil || !latest.Done || latest.Err == "" {
		return
	}
	j := &job{ID: newID(), Repo: repo, Days: days, Started: s.Now(), Progress: "Starting", rid: rid}
	if s.addJobLocked(j) {
		safe.Go("replay run", func() { s.run(j) })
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
	host *codehost.Info // as reportBody's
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
	// window are the changes Applied is made of for each viewer.
	window []store.SuggestionApplied
	// inWindow are the suggestions Applied stands for (suggestShown).
	inWindow map[int]bool
	// Headline is Numbers: the six headline numbers of the period against
	// the days before (headlineOver, the same function Today and the digest
	// use); HeadlineBefore names those days. Nil when they can't be read.
	Headline       []reportHeadline
	HeadlineBefore string
	// MoreLines are the lines under the numbers ("Undone within 7 days" …);
	// MoreSetupAt is the setup the tokens line sends people to.
	MoreLines   []stats.MoreLine
	MoreSetupAt string
	// ReadyToMerged is "From start to merged" for the details beside "Open to
	// merged" (MergeUsual, MergeSlow): "3 h usual, 1 in 10 took over 9 h", or "".
	ReadyToMerged string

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
	// FirstCheck is how many new tasks passed the task check on the first
	// try (stats.FirstCheckLine); "" when none has a saved result.
	FirstCheck string

	// Flaky tests of the last 7 days: Flaky is nil when there were none.
	Flaky *reportFlaky
	// RedTime is "Main red time" (saved events), nil when main wasn't red
	// in the period.
	RedTime *reportMainRed
	// AppErrors is "Errors from your app" (#575), nil when no error was
	// fixed, came back or waited in the period.
	AppErrors *reportAppErrors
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
	greenText          string  // main's share as Today shows it (the headline's)
	green              float64 // the same share, 0 to 1
	weekThis, weekLast int
	hasWeek            bool
	timeTotal          time.Duration
	ended              int           // the agents' pull requests that ended in the period
	usual              time.Duration // the headline's usual time to merge
	runs, runsIdle     int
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
// it broke and how long merging waited.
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
			"and merging waited " + stats.Duration(f.Held) + ".",
		Note: "Merging waits while main's tests fail on those commits, until they pass again. A failed run on a pull request holds up only that pull request.",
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
	x := s.statsStore()
	if x == nil {
		return nil, false
	}
	w, _, ok := s.weeklyReviewWeeks(ctx, &reportRead{x: x, repo: repo, now: s.Now()}, withUsage, link)
	return w, ok
}

// weekPair is the two weeks This week vs last week compares.
type weekPair struct{ This, Last stats.Week }

// weeklyReviewWeeks is weeklyReview with the two weeks it was said from,
// for the Report's answer and its merged-per-day line (#196): read once.
// On the Report rd holds the visit's rows and the saved facts, so nothing here
// asks the code host.
func (s *Server) weeklyReviewWeeks(ctx context.Context, rd *reportRead, withUsage bool, link func(string) string) (*digest.Week, weekPair, bool) {
	repo, now := rd.repo, rd.now
	repos := []string{repo}
	from, to := statsPeriod(weekDays, now)
	rows, err := rd.within(ctx, from, to)
	if err != nil {
		s.Log.Warn("weekly review", "repo", repo, "err", err)
		return nil, weekPair{}, false
	}
	before := now.AddDate(0, 0, -weekDays)
	pFrom, pTo := statsPeriod(weekDays, before)
	prev, err := rd.within(ctx, pFrom, pTo)
	if err != nil {
		s.Log.Warn("weekly review", "repo", repo, "err", err)
		return nil, weekPair{}, false
	}
	// Runs are read from the start of a period to now: last week keeps only
	// its own, or this week's idle runs would count in both.
	prev.runs = slices.DeleteFunc(prev.runs, func(r store.StatsRun) bool { return !r.Started.Before(pTo.AddDate(0, 0, 1)) })
	facts := rd.facts
	if facts == nil {
		f := s.statsFacts(ctx, repos)
		facts = &f
	}
	a := sumStats(repos, weekDays, now, rows, *facts)
	b := sumStats(repos, weekDays, before, prev, statsFacts{})
	// Where counting began: the first stored day, looking back a while
	// before last week so a quiet week isn't taken for one not counted.
	since := time.Time{}
	early, err := rd.x.StatsDays(ctx, repos, pFrom.AddDate(0, 0, -weekLookBack), pFrom.AddDate(0, 0, -1))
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
		eps := rd.episodes(ctx, s, pFrom)
		fillRed(&this, eps, from, to, now)
		fillRed(&last, eps, pFrom, pTo, now)
	}
	pair := weekPair{This: this, Last: last}
	// Tokens per merged pull request: the Usage section's number (only
	// pull requests whose runs all reported), with how many it is from.
	var tokens *stats.WeekRow
	if usage := s.reportUsageReader(); withUsage && usage != nil {
		thisPer, errThis := readPerMerged(ctx, usage, repo, mergedIn(rows.pulls, from, to))
		lastPer, errLast := readPerMerged(ctx, usage, repo, mergedIn(prev.pulls, pFrom, pTo))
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
		Head: []string{"Agent", "Tasks taken", "Pull requests", "Merged", "Changes asked, average", "Usual time to merge, rounded up", "Runs", "Did nothing", "Given back"}}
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
	t := &uiTable{Label: "Not through Mergepace", RowHead: true, Head: []string{"Account", "Pull requests", "Merged", "Usual time to merge, rounded up"}}
	for _, a := range v.Accounts {
		t.Rows = append(t.Rows, []template.HTML{cellText(a.Name), cellText(a.PRs), cellText(a.Merged), cellText(a.Usual)})
	}
	return t
}

// Table is the flaky tests.
func (f *reportFlaky) Table() *uiTable {
	t := &uiTable{Label: "Flaky tests", RowHead: true, Head: []string{"Test", "Commits", "Runs on main", "Runs on pull requests", "Merging held"}}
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

// FailedNotice is the read that stopped, with its cause (readFailText) and its retry.
func (b *reportBody) FailedNotice() *uiNotice {
	text := b.Err
	if text == "" {
		text = readfail.Unknown
	}
	return &uiNotice{Tone: toneBad, Text: text, Action: &uiAction{Label: "Try again", Href: fmt.Sprintf("/r/%s/report?days=%d", b.Repo, b.Days),
		Get: b.PartHref() + "&retry=1", Target: "#" + b.PartID()}}
}

// ReadingNotice is the line while a read runs.
func (b *reportBody) ReadingNotice() *uiNotice {
	p := b.Progress
	if p == "" {
		p = "Starting"
	}
	return &uiNotice{Text: fmt.Sprintf("Reading the last %d days from %s: %s. This takes about a minute the first time.", b.Days, b.HostTitle(), p)}
}

// HostTitle is what the repository's own code host is called on screen.
func (b *reportBody) HostTitle() string { return inWordsOf(b.host, hostName) }

// HostTitle is reportBody.HostTitle, for the parts drawn from the stats.
func (v *reportStatsView) HostTitle() string { return inWordsOf(v.host, hostName) }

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

// reportHeadline is one of Numbers' six tiles: Today's tile and the key that
// names it.
type reportHeadline struct {
	weekTile
	Key string
}

// "What Mergepace learned" (#555, docs/design/learning/README.md, "What a
// person sees"): the saved trials of one repository, newest first, drawn
// from the database, never from the code host. The sentences come from
// internal/learn (learn.Words); this only draws them and takes Stop and Undo.

// learnedShown is how many trials show before "Show more".
const learnedShown = 10

// trialLog is the saved trials (*store.DB).
type trialLog interface {
	TrialResults(ctx context.Context, repo string, limit int) ([]store.TrialResult, error)
	FinishTrial(ctx context.Context, id int64, state string, why learn.Why, now time.Time) error
}

// trialLogOf is db's saved trials, when db keeps them.
func trialLogOf(db LevelsStore) (trialLog, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	t, ok := db.(trialLog)
	return t, ok
}

// learnedView is the Report's "What Mergepace learned".
type learnedView struct {
	Repo string
	Days int
	// Note is the one sentence shown when there is nothing to list.
	Note string
	Rows []learnedRow
	// Unread: the trials can't be read just now (Note says so).
	Unread bool
	More   *uiAction
}

// learnedRow is one trial: its sentence and, for those who may, its button.
type learnedRow struct {
	Pill   *uiPill
	Text   string
	Detail string
	Action *uiAction
	Hint   string
}

func learnedTone(state string) string {
	switch state {
	case "kept":
		return toneOK
	case "stopped", "undone":
		return toneWarn
	}
	return ""
}

// learnedFor is the view of repo's trials: at most learnedShown, or all with
// all set. apply is the repository's "Apply suggestions"; can says whether
// the viewer may stop and undo. A trial log that can't be read says so and
// shows no buttons.
func learnedFor(ctx context.Context, log trialLog, repo string, days int, all, can bool, apply string, now time.Time) *learnedView {
	v := &learnedView{Repo: repo, Days: days}
	limit := learnedShown + 1
	if all {
		limit = 200
	}
	rows, err := log.TrialResults(ctx, repo, limit)
	if err != nil {
		v.Unread = true
		v.Note = "The trials can't be read just now. Reload this page in a minute."
		return v
	}
	if len(rows) == 0 {
		v.Note = learn.Empty(apply)
		return v
	}
	if !all && len(rows) > learnedShown {
		rows = rows[:learnedShown]
		v.More = &uiAction{Label: "Show more", Href: "?days=" + strconv.Itoa(days) + "&open=" + weekrows.Learned + "&learned=all#learned"}
	}
	for _, r := range rows {
		l := learn.Words(learn.Row{Trial: r.Trial, Why: r.Why, Finished: r.Finished, Undone: r.Undone}, now)
		row := learnedRow{Pill: &uiPill{Text: strings.ToUpper(l.State[:1]) + l.State[1:], Tone: pillTone(learnedTone(l.State))}, Text: l.Text, Detail: l.Detail}
		undo := l.Undo && undoable(r.Trial)
		switch {
		case (l.Stop || undo) && !can:
			row.Hint = "Only the repository's admins can change this."
		case l.Stop:
			row.Action = learnedAction("Stop", repo+"/report/learn/stop", r.ID, days)
		case undo:
			row.Action = learnedAction("Undo", repo+"/report/learn/undo", r.ID, days)
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// undoable says whether a kept change can be put back: the three numbers
// and the text added for builders. The two changes Mergepace already makes
// are undone from their own notice.
func undoable(t learn.Trial) bool {
	return runner.IsNumber(t.Setting) || (runner.IsText(t) && runner.MayTryText(t.Role))
}

func learnedAction(label, path string, id int64, days int) *uiAction {
	a := uiPostAction(label, repoPath(path), "id", strconv.FormatInt(id, 10), "days", strconv.Itoa(days))
	a.Plain = true
	return a
}

// reportLearned is the Report's "What Mergepace learned" for the viewer, or
// nil when this server keeps no trials.
func reportLearned(s *Server, r *http.Request, repo string, days int) *learnedView {
	log, ok := trialLogOf(s.levelsStore())
	if !ok {
		return nil
	}
	apply := ""
	if _, eff, _, ok := s.repoLevelRead(keptIDsOnly(r.Context()), repo); ok {
		apply, _ = eff.Get(levels.SuggestionsApply).Value.(string)
	}
	return learnedFor(r.Context(), log, repo, days, r.URL.Query().Get("learned") == "all", s.canEdit(r.Context(), r, repo), apply, s.Now())
}

// learnEnd returns the handler that ends a trial at a person's press. Stop
// (undo false) ends repo's running trial: the saved value is in force again
// from the next decision. Undo puts the old value back after a kept change,
// when nobody changed the setting since, and tells the trial log; the same
// change isn't tried again for 90 days (the log's "undone").
func learnEnd(s *Server, undo bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { endTrialRequest(s, w, r, undo) }
}

func endTrialRequest(s *Server, w http.ResponseWriter, r *http.Request, undo bool) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	if ok, problem := s.mayEdit(ctx, r, repo); !ok {
		if problem != "" {
			http.Error(w, problem, http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Only the repository's admins can stop or undo a trial. Ask one of them to press the button on this Report.", http.StatusForbidden)
		return
	}
	log, ok := trialLogOf(s.levelsStore())
	if !ok {
		w.Header().Set("Retry-After", "60")
		http.Error(w, msgUndoNoStore, http.StatusServiceUnavailable)
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	rows, err := log.TrialResults(ctx, repo, 200)
	i := slices.IndexFunc(rows, func(x store.TrialResult) bool { return x.ID == id })
	if err != nil {
		w.Header().Set("Retry-After", "60")
		http.Error(w, msgUndoNoStore, http.StatusServiceUnavailable)
		return
	}
	if i < 0 {
		http.Error(w, "That trial isn't there any more. Reload the Report to see where it stands.", http.StatusConflict)
		return
	}
	code, problem := endTrial(ctx, s, log, repo, rows[i], undo)
	if problem != "" {
		http.Error(w, problem, code)
		return
	}
	s.Log.Info("trial ended by a person", "repo", repo, "by", s.user(r), "trial", id, "undo", undo)
	http.Redirect(w, r, weekrows.At(repoPath(repo), statsDaysOr(r.PostFormValue("days")), "learned"), http.StatusSeeOther)
}

// statsDaysOr is the period in v, or the week.
func statsDaysOr(v string) int {
	if d, ok := statsDays(v); ok && v != "" {
		return d
	}
	return weekDays
}

// endTrial stops a running trial (undo false) or undoes a kept one (undo
// true: the old value is saved back, only when the saved value is still the
// kept one). code and problem say why nothing was done ("" when it was).
func endTrial(ctx context.Context, s *Server, log trialLog, repo string, t store.TrialResult, undo bool) (code int, problem string) {
	now := s.Now()
	if !undo {
		if t.State != "trying" && t.State != "watching" {
			return http.StatusConflict, "That trial has ended already. Reload the Report to see how."
		}
		if err := log.FinishTrial(ctx, t.ID, "stopped", learn.Why{Code: learn.CodeStoppedByPerson}, now); err != nil {
			s.Log.Warn("trial: couldn't save that it was stopped", "repo", repo, "err", err)
			return http.StatusServiceUnavailable, "Nothing was stopped: the database isn't answering. Try again in a minute."
		}
		return 0, ""
	}
	if t.State != "kept" || !t.Undone.IsZero() || !undoable(t.Trial) {
		return http.StatusConflict, "There is nothing to undo here any more. To change the setting now, open Agents."
	}
	if runner.IsText(t.Trial) {
		return undoText(ctx, s, log, repo, t, now)
	}
	old, errOld := strconv.Atoi(string(t.Old))
	nv, errNew := strconv.Atoi(string(t.New))
	if errOld != nil || errNew != nil {
		return http.StatusConflict, "There is nothing to undo here any more. To change the setting now, open Agents."
	}
	tg := runner.Target{Setting: t.Setting}
	_, eff, note, ok := s.repoLevelRead(keptIDsOnly(ctx), repo)
	if !ok {
		return http.StatusServiceUnavailable, "Nothing was undone. " + note
	}
	if cur, ok := trialLevelValue(eff, t.Setting); !ok || cur != nv {
		return http.StatusConflict, "Nothing was undone: the setting was changed since. To change it now, open Agents."
	}
	because := "undone after a trial: " + strconv.Itoa(old) + " again"
	if t.Setting == config.TrialReviewParallel {
		because = "undone after a trial: " + strconv.Itoa(old) + " reviewers at once again"
	}
	if err := (learnSource{s}).SaveKept(ctx, repo, tg, old, because); err != nil {
		return http.StatusConflict, "Nothing was undone: " + err.Error() + ". To change the setting yourself, open Agents."
	}
	if err := log.FinishTrial(ctx, t.ID, "undone", t.Why, now); err != nil {
		s.Log.Warn("trial: couldn't save that a change was undone", "repo", repo, "err", err)
	}
	return 0, ""
}

// undoText takes the text a kept trial added out of what builders are told,
// only when nobody changed that text since, and tells the trial log (the
// same text isn't tried again for 90 days).
func undoText(ctx context.Context, s *Server, log trialLog, repo string, t store.TrialResult, now time.Time) (int, string) {
	var was, added string
	if json.Unmarshal(t.Old, &was) != nil || json.Unmarshal(t.New, &added) != nil {
		return http.StatusConflict, "There is nothing to undo here any more. To change the text now, open Agents › Builders."
	}
	because := "undone after a trial: the text it added is taken out again"
	if err := (learnSource{s}).UndoKeptText(ctx, repo, t.Role, was, added, because); err != nil {
		if errors.Is(err, errTextChanged) {
			return http.StatusConflict, "Nothing was undone: the text was changed since. To change it now, open Agents › Builders."
		}
		return http.StatusConflict, "Nothing was undone: " + err.Error() + ". To change the text yourself, open Agents › Builders."
	}
	if err := log.FinishTrial(ctx, t.ID, "undone", t.Why, now); err != nil {
		s.Log.Warn("trial: couldn't save that a change was undone", "repo", repo, "err", err)
	}
	return 0, ""
}
