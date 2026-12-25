package web

// The Report's summary, suggestion card and charts (#196; docs/design/app,
// "Screens › Report", mockups/Report.dc.html): the answer in one sentence,
// one suggestion with Apply and Skip, changes merged per day against last
// week, where a change spends its time, was main green hour by hour, and
// what each agent did. Everything here is worked out from what the Report
// already reads (the saved numbers, the saved events and the stored read):
// nothing here asks the git host.

import (
	"html/template"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// reportCharts is the Report's four charts, each with the line under it.
// A chart that has nothing to draw says so in its None line.
type reportCharts struct {
	Merged     ui.Bars
	MergedLine string
	MergedNone string

	Time     *ui.Stack
	TimeLine string
	TimeNone string

	Main       ui.Strip
	MainLine   string
	MainAction *uiAction

	Agents     *uiTable
	AgentsNone string
}

// Section heads of the charts, as the mockup words them.
func (reportCharts) MergedSection() ui.Section {
	return ui.Section{ID: "chart-merged", Title: "Changes merged per day"}
}

func (reportCharts) TimeSection() ui.Section {
	return ui.Section{ID: "chart-time", Title: "Where a change spends its time"}
}

func (reportCharts) MainSection() ui.Section {
	return ui.Section{ID: "chart-main", Title: "Was main green?"}
}

func (reportCharts) AgentsSection() ui.Section {
	return ui.Section{ID: "chart-agents", Title: "What each agent did"}
}

// mergedPerDay is a bar a day of [from, to] (UTC dates) with the agent pull
// requests merged that day (mergedIn's count, the one the Merged number
// shows). A week's bars are named by weekday, longer periods by the day of
// the month. With last week's count (hasLast), its daily average is the
// dashed line.
func mergedPerDay(pulls []store.StatsPull, from, to time.Time, lastWeek int, hasLast bool) ui.Bars {
	n := int(to.Sub(from)/(24*time.Hour)) + 1
	b := ui.Bars{Label: "Changes merged per day", Items: make([]ui.Bar, max(n, 0))}
	for i := range b.Items {
		d := from.AddDate(0, 0, i)
		b.Items[i].Label = d.Format("Mon")
		if n > weekDays {
			b.Items[i].Label = d.Format("2")
		}
	}
	for _, p := range mergedIn(pulls, from, to) {
		if i := int(dayOfUTC(p.Ended).Sub(from) / (24 * time.Hour)); i >= 0 && i < n {
			b.Items[i].Value++
		}
	}
	if hasLast && lastWeek > 0 {
		b.Ref = math.Round(float64(lastWeek)/weekDays*10) / 10
		b.RefLabel = "last week's daily average"
	}
	return b
}

// timeStepLabels are the flow's steps as the chart names them: waiting for
// an agent and waiting to merge are both waiting in line.
var timeStepLabels = map[string]string{
	stats.StepWorking: "Writing", stats.StepTests: "Tests", stats.StepReview: "Review",
	stats.StepAgent: "Waiting in line", stats.StepApproved: "Waiting in line",
}

// timeStepStates colour the parts: writing is moving, tests run, a review
// waits; waiting in line is the neutral one.
var timeStepStates = map[string]string{"Writing": ui.StateDone, "Tests": ui.StateNow, "Review": ui.StateHold, "Waiting in line": ""}

// endedFlowOf is the flow of only the agent pull requests that ended in
// [from, to] (UTC dates), each with its whole time, and how many they are.
// A pull request still open adds nothing: its wait so far isn't a change's
// time yet. The flow isn't shown (no steps) with fewer than 5.
func endedFlowOf(pulls []store.StatsPull, from, to time.Time) (stats.FlowStrip, int) {
	end := to.AddDate(0, 0, 1)
	sums := map[string]*stats.FlowPart{}
	var order []string
	ended := 0
	for _, p := range pulls {
		if p.Outcome == stats.OutcomeOpen || p.Ended.Before(from) || !p.Ended.Before(end) {
			continue
		}
		ended++
		for name, part := range p.Parts {
			fp := sums[name]
			if fp == nil {
				fp = &stats.FlowPart{Part: name}
				sums[name] = fp
				order = append(order, name)
			}
			fp.Seconds += part.Seconds
			fp.Started += part.Starts
		}
	}
	in := stats.FlowStripInput{EndedPulls: ended}
	for _, name := range order {
		in.Parts = append(in.Parts, *sums[name])
	}
	return stats.Flow(in), ended
}

// timeStackOf is "Where a change spends its time": the flow's time in each
// step, divided by the agent pull requests that ended in the period (the
// flow counts only those, see endedFlowOf), so each part is an average
// change's. Minutes, or hours when an average change takes three hours or
// more. nil when the flow isn't shown (too few pull requests).
func timeStackOf(f stats.FlowStrip, ended int) (*ui.Stack, string) {
	if len(f.Steps) == 0 || ended <= 0 {
		return nil, ""
	}
	order := []string{"Writing", "Tests", "Review", "Waiting in line"}
	secs := map[string]float64{}
	var total float64
	for _, st := range f.Steps {
		if l, ok := timeStepLabels[st.Name]; ok {
			per := float64(st.Seconds) / float64(ended)
			secs[l] += per
			total += per
		}
	}
	s := &ui.Stack{Label: "Where a change spends its time", Unit: "min"}
	scale := 60.0
	if total >= 3*3600 {
		s.Unit, scale = "h", 3600
	}
	for _, l := range order {
		v := secs[l] / scale
		if s.Unit == "h" {
			v = math.Round(v*10) / 10
		} else {
			v = math.Round(v)
		}
		s.Items = append(s.Items, ui.Segment{Label: l, Value: v, State: timeStepStates[l]})
	}
	return s, "Average change: " + stats.Duration(time.Duration(total)*time.Second) + " from start to main."
}

// redSpan is a time main's tests were failing.
type redSpan struct{ From, To time.Time }

// redSpansOf are the saved episodes of main red (an open one runs to now);
// without saved events, the failing runs of the stored read.
func redSpansOf(eps []stats.RedEpisode, rep *replay.Report, haveEvents bool, now time.Time) []redSpan {
	var out []redSpan
	if haveEvents {
		for _, e := range eps {
			end := e.End
			if e.Open || end.IsZero() {
				end = now
			}
			out = append(out, redSpan{From: e.Start, To: end})
		}
		return out
	}
	if rep != nil {
		for _, w := range rep.RedMain {
			out = append(out, redSpan{From: w.From, To: w.To})
		}
	}
	return out
}

// mainStripOf is "Was main green?": a row a day of [from, to] (UTC dates),
// a cell an hour (UTC), broken when main was red at any time in it. Today's
// row stops at the hour now is in.
func mainStripOf(red []redSpan, from, to, now time.Time) ui.Strip {
	s := ui.Strip{Label: "Was main green, hour by hour (UTC)"}
	n := int(to.Sub(from)/(24*time.Hour)) + 1
	for i := range max(n, 0) {
		day := from.AddDate(0, 0, i)
		hours := 24
		if now.Before(day.Add(24 * time.Hour)) {
			hours = max(0, int(now.Sub(day)/time.Hour)+1)
		}
		row := ui.StripRow{Label: day.Format("Mon"), Green: make([]bool, hours)}
		if n > weekDays {
			row.Label = day.Format("Mon 2")
		}
		for h := range row.Green {
			start := day.Add(time.Duration(h) * time.Hour)
			end := start.Add(time.Hour)
			row.Green[h] = true
			for _, r := range red {
				if r.From.Before(end) && r.To.After(start) {
					row.Green[h] = false
					break
				}
			}
		}
		s.Rows = append(s.Rows, row)
	}
	return s
}

// agentBarsOf is "What each agent did": a bar per agent that writes code
// (reviewers that merged nothing left out), the most merged first, with the
// numbers in the table's label as well as beside each bar. merged is the
// number at the top of the page: what no agent here built is the last row,
// so the rows add up to it. nil when there is none.
func agentBarsOf(agents []reportAgent, merged int) *uiTable {
	var rows []reportAgent
	other := merged
	for _, a := range agents {
		if !a.reviewer || a.merged > 0 {
			rows = append(rows, a)
			other -= a.merged
		}
	}
	if len(rows) == 0 {
		return nil
	}
	slices.SortStableFunc(rows, func(a, b reportAgent) int {
		if a.merged != b.merged {
			return b.merged - a.merged
		}
		return strings.Compare(a.Name, b.Name)
	})
	top := float64(max(rows[0].merged, other, 1))
	// Agents that merged nothing are rows of empty bars: the label counts
	// them, and every agent stays under For engineers.
	idle := 0
	if rows[0].merged > 0 {
		n := slices.IndexFunc(rows, func(a reportAgent) bool { return a.merged == 0 })
		if n > 0 {
			idle, rows = len(rows)-n, rows[:n]
		}
	}
	t := &uiTable{RowHead: true, Head: []string{"Agent", "Pull requests merged"}}
	words := make([]string, 0, len(rows))
	for _, a := range rows {
		n := strconv.Itoa(a.merged)
		t.Rows = append(t.Rows, []template.HTML{cellText(a.Name), cellBar(float64(a.merged), top, n, false)})
		words = append(words, a.Name+" "+n)
	}
	if other > 0 {
		n := strconv.Itoa(other)
		t.Rows = append(t.Rows, []template.HTML{cellText(otherPulls), cellBar(float64(other), top, n, false)})
		words = append(words, otherPulls+" "+n)
	}
	t.Label = "What each agent did, pull requests merged: " + strings.Join(words, ", ")
	if idle > 0 {
		more := plural(idle, "more agent", "more agents") + " merged nothing"
		t.Rows = append(t.Rows, []template.HTML{cellText(more), ""})
		t.Label += ", " + more
	}
	return t
}

// otherPulls is the row of merged pull requests whose agent isn't known: no
// agent took a task for them, only a reviewer asked about them.
const otherPulls = "Agent not known"

// answerFacts are the numbers the answer is said from.
type answerFacts struct {
	Days    int
	Counted bool // the saved numbers were read: Merged is the agents' count
	Merged  int
	// ThisWeek and LastWeek are the merged counts of This week vs last
	// week (HasWeek when it was read).
	ThisWeek, LastWeek int
	HasWeek            bool
	MainRed            time.Duration
	Flaky              int
	BigName, BigShare  string
	// HostMerged is the stored read's count of all pull requests merged,
	// said while nothing is counted yet.
	HostMerged int
}

const (
	// manyTimesPct is the change from last week, in percent, from which the
	// answer gives last week's count instead: "up 2793%" says nothing.
	manyTimesPct = 200
	// mainRedMinShare is the part of the period main must have been broken
	// for it to be the one thing to fix while a biggest wait is known.
	mainRedMinShare = 0.05
)

// mainRedIsWorst says that main being broken is what to fix first: nothing
// is known to wait, or main was broken for mainRedMinShare of the period.
func (f answerFacts) mainRedIsWorst() bool {
	period := time.Duration(f.Days) * 24 * time.Hour
	return f.MainRed > 0 && (f.BigName == "" || f.MainRed.Seconds() >= mainRedMinShare*period.Seconds())
}

// reportAnswerOf is the Report's answer card: what merged (against last
// week, for a week), then the one thing to fix.
func reportAnswerOf(f answerFacts) *uiStatus {
	a := &uiStatus{ID: "report-answer"}
	switch {
	case !f.Counted:
		a.Title = plural(f.HostMerged, "pull request", "pull requests") + " merged in the last " + strconv.Itoa(f.Days) + " days."
	case f.Days != weekDays:
		a.Title = "Agents merged " + plural(f.Merged, "change", "changes") + " in the last " + strconv.Itoa(f.Days) + " days."
	default:
		a.Title = "Agents merged " + plural(f.Merged, "change", "changes")
		switch {
		case !f.HasWeek || f.LastWeek == 0:
		case f.ThisWeek == f.LastWeek:
			a.Title += ", the same as last week"
		case changePct(f.ThisWeek, f.LastWeek) < stats.HeadlineChangePct:
			// The limit Today and the digest use, so they agree.
			a.Title += ", about the same as last week"
		case f.ThisWeek > f.LastWeek && changePct(f.ThisWeek, f.LastWeek) >= manyTimesPct:
			a.Title += ", up from " + strconv.Itoa(f.LastWeek) + " last week"
		case f.ThisWeek > f.LastWeek:
			a.Title += ", up " + strconv.Itoa(changePct(f.ThisWeek, f.LastWeek)) + "% on last week"
		default:
			a.Title += ", down " + strconv.Itoa(changePct(f.ThisWeek, f.LastWeek)) + "% on last week"
		}
		a.Title += "."
	}
	switch {
	case f.mainRedIsWorst():
		a.Text = "The one thing to fix: main was broken for " + stats.Duration(f.MainRed)
		if f.Flaky > 0 {
			a.Text += ", and " + plural(f.Flaky, "test fails", "tests fail") + " at random"
		}
		a.Text += "."
	case f.BigName != "":
		a.Text = "The biggest wait: " + f.BigName + ", " + f.BigShare + " of all waiting."
	}
	return a
}

// changePct is how far this is from last, in whole percent of last.
func changePct(this, last int) int {
	return int(math.Round(math.Abs(float64(this-last)) / float64(last) * 100))
}

// reportCard is the one suggestion shown open: its sentence, Apply (it
// opens the page where the change is made), Make one task when it has one,
// and Skip, which shows the next one.
type reportCard struct {
	reportSuggestion
	Skip int // the skip= of the next one
}

// Apply is the card's one filled button: it opens the setting.
func (c *reportCard) Apply() *uiAction {
	if c.Href == "" {
		return nil
	}
	return &uiAction{Label: "Apply", Href: c.Href, Primary: true, Aria: "Apply: " + c.Link}
}

// CardAt is the suggestion to show after skip have been skipped: the
// suggestions to do, in What to change's order, leaving out what Mergepace
// already does. nil when there is none (or all were skipped).
func (v *reportStatsView) CardAt(skip int) *reportCard {
	if v == nil {
		return nil
	}
	var todo []reportSuggestion
	for _, r := range append(slices.Clone(v.Suggestions), v.More...) {
		if !r.Done {
			todo = append(todo, r)
		}
	}
	if skip < 0 || skip >= len(todo) {
		return nil
	}
	return &reportCard{reportSuggestion: todo[skip], Skip: skip + 1}
}

// chartsFor builds the charts of a ready read: from the stored numbers when
// they were read (Stats), and main's hours from the saved events or, without
// them, the stored read's failing runs.
func (s *Server) chartsFor(repo string, days int, rep *replay.Report, v *reportStatsView) *reportCharts {
	now := s.Now()
	from, to := statsPeriod(days, now)
	c := &reportCharts{}
	var eps []stats.RedEpisode
	if v != nil && v.RedTime != nil { // nil: main wasn't red in the period
		eps = v.RedTime.episodes
	}
	c.Main = mainStripOf(redSpansOf(eps, rep, s.Events != nil, now), from, to, now)
	c.MainLine = "Red is broken."
	if v == nil || !v.Counted {
		c.MergedNone = "Shows once Mergepace has counted the merges."
		c.TimeNone = c.MergedNone
		c.AgentsNone = c.MergedNone
		return c
	}
	c.Merged = v.mergedBars
	if c.Merged.Ref > 0 {
		c.MergedLine = "Dashed line: last week's daily average."
	}
	c.Time, c.TimeLine = v.timeStack, v.timeLine
	if c.Time == nil {
		c.TimeNone = "Shows once 5 pull requests from agents have ended."
		if c.TimeLine != "" {
			c.TimeNone, c.TimeLine = c.TimeLine, ""
		}
	}
	c.Agents = agentBarsOf(v.Agents, v.Merged)
	if c.Agents == nil {
		c.AgentsNone = "No agent has asked for work in this period."
	}
	for _, r := range append(slices.Clone(v.Suggestions), v.More...) {
		if r.MakeTask != "" {
			c.MainAction = &uiAction{Label: "Make one task", Href: r.MakeTask}
			break
		}
	}
	if c.MainAction == nil && v.Flaky != nil {
		c.MainAction = &uiAction{Label: "See the tests that fail at random", Href: "#flaky-fold"}
	}
	return c
}

// Answer is the Report's answer card for a ready read.
func (b *reportBody) Answer() *uiStatus {
	if b == nil || b.State != "ready" || b.Rep == nil {
		return nil
	}
	f := answerFacts{Days: b.Days, HostMerged: b.Rep.PullsMerged}
	if v := b.Stats; v != nil && v.Counted {
		f.Counted, f.Merged = true, v.Merged
		f.ThisWeek, f.LastWeek, f.HasWeek = v.weekThis, v.weekLast, v.hasWeek
		f.MainRed, f.BigName, f.BigShare = v.mainRed, v.BigName, v.BigShare
		if v.Flaky != nil {
			f.Flaky = v.Flaky.Count
		}
	}
	return reportAnswerOf(f)
}

// reportHeadOf is the Report's page head: "Your week", "Your month" or
// "Last N days", and the days it covers with the repository.
func reportHeadOf(repo string, days int, now time.Time) ui.PageHead {
	from, to := statsPeriod(days, now)
	h := ui.PageHead{Title: "Last " + strconv.Itoa(days) + " days", Line: periodLong(from, to) + " · " + strings.Replace(repo, "/", " / ", 1)}
	switch days {
	case weekDays:
		h.Title = "Your week"
	case monthDays:
		h.Title = "Your month"
	}
	return h
}

// monthDays is the Report's Month.
const monthDays = 30

// periodLong names the days [from, to] in full: "13 to 19 December",
// "28 November to 4 December".
func periodLong(from, to time.Time) string { return periodSpan(from, to, "2 January", " to ") }

// chartsAfterMakeTask draws the charts of a ready read, once "Make one
// task" is known (withMakeTask), so "Was main green?" can lead to it.
func (b *reportBody) chartsAfterMakeTask(s *Server, repo string) {
	if b.State == "ready" && b.Rep != nil {
		b.Charts = s.chartsFor(repo, b.Days, b.Rep, b.Stats)
	}
}
