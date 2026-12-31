package web

import (
	"bytes"
	"fmt"
	"html"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The Report's charts (#196; docs/design/app, "Screens › Report") are built
// from the saved numbers the Report already reads: no new read.

func mergedPull(at time.Time) store.StatsPull {
	return store.StatsPull{Repo: "acme/app", Outcome: stats.OutcomeMerged, Opened: at.Add(-time.Hour), Ended: at}
}

// Merged per day: one bar a day of the period, named by its weekday, with
// last week's daily average as the dashed line, all in the words.
func TestReportMergedPerDay(t *testing.T) {
	t.Parallel()
	from, to := statsPeriod(7, statsNow) // Sat 7 Nov to Fri 13 Nov
	pulls := []store.StatsPull{
		mergedPull(from.Add(2 * time.Hour)), mergedPull(from.Add(5 * time.Hour)),
		mergedPull(to.Add(23 * time.Hour)),
		mergedPull(to.Add(25 * time.Hour)), // after the period
		{Repo: "acme/app", Outcome: stats.OutcomeClosed, Ended: from.Add(time.Hour)},
	}
	b := mergedPerDay(pulls, from, to, 14, true)
	if got := fmt.Sprint(len(b.Items), b.Items[0], b.Items[6], b.Ref); got != "7 {Sat 2 false} {Fri 1 false} 2" {
		t.Fatalf("bars and ref (last week's 14 over 7 days) = %s", got)
	}
	if got := b.Text(); got != "Changes merged per day: Sat 2, Sun 0, Mon 0, Tue 0, Wed 0, Thu 0, Fri 1. Last week's daily average 2" {
		t.Errorf("text = %q", got)
	}
	if nb := mergedPerDay(pulls, from, to, 0, false); nb.Ref != 0 {
		t.Errorf("without last week: ref = %v, want none", nb.Ref)
	}
	month := mergedPerDay(pulls, statsPeriodFrom(30), to, 3, true)
	if len(month.Items) != 30 || month.Items[0].Label != "15" || month.Items[29].Label != "13" {
		t.Errorf("a month's bars are named by the day of the month: first %q, last %q", month.Items[0].Label, month.Items[29].Label)
	}
}

func statsPeriodFrom(days int) time.Time {
	from, _ := statsPeriod(days, statsNow)
	return from
}

// Where a change spends its time: the flow's steps averaged per change, with
// waiting for an agent and waiting to merge as two parts: more agents help
// only the first.
func TestReportSplitsTheWait(t *testing.T) {
	t.Parallel()
	f := stats.FlowStrip{Steps: []stats.FlowStep{
		{Name: stats.StepAgent, Seconds: 60 * 10},
		{Name: stats.StepWorking, Seconds: 60 * 220},
		{Name: stats.StepTests, Seconds: 60 * 80},
		{Name: stats.StepReview, Seconds: 60 * 60},
		{Name: stats.StepApproved, Seconds: 60 * 30},
		{Name: stats.StepMerged},
	}}
	s, total := timeStackOf(f, 10)
	if s == nil {
		t.Fatal("no stack")
	}
	if got := s.Text(); got != "Where a change spends its time: Waiting for an agent 1 min, Writing 22 min, Tests 8 min, Review 6 min, Waiting to merge 3 min" {
		t.Errorf("text = %q", got)
	}
	want := []string{"", ui.StateDone, ui.StateNow, ui.StateHold, ui.StateNext}
	for i, sg := range s.Items {
		if sg.State != want[i] {
			t.Errorf("%s state %q, want %q", sg.Label, sg.State, want[i])
		}
	}
	if total != 40*time.Minute {
		t.Errorf("total = %s", total)
	}
	if s, _ := timeStackOf(stats.FlowStrip{}, 3); s != nil {
		t.Error("too few pull requests: no stack")
	}
	long, _ := timeStackOf(stats.FlowStrip{Steps: []stats.FlowStep{{Name: stats.StepWorking, Seconds: 3600 * 50}}}, 10)
	if long.Unit != "h" || long.Items[1].Value != 5 {
		t.Errorf("long changes are in hours: %+v", long)
	}
}

// The average change counts only pull requests that ended in the period,
// with their whole time: one still open, however long it waits, changes
// neither the average nor its bar, and a week and a month over the same
// changes say the same.
func TestReportTimeStackIgnoresOpen(t *testing.T) {
	t.Parallel()
	from, to := statsPeriod(7, statsNow)
	var pulls []store.StatsPull
	for i := range 5 {
		p := mergedPull(from.Add(time.Duration(i+1) * 3 * time.Hour))
		p.Parts = map[string]store.StatsPart{
			stats.PartWorking: {Seconds: 600, Starts: 1},
			stats.PartMerge:   {Seconds: 300, Starts: 1},
		}
		pulls = append(pulls, p)
	}
	stack := func(ps []store.StatsPull, days int) (string, time.Duration) {
		f, t2 := statsPeriod(days, statsNow)
		fl, n := endedFlowOf(ps, f, t2)
		s, line := timeStackOf(fl, n)
		if s == nil {
			t.Fatal("no stack")
		}
		return s.Text(), line
	}
	text, line := stack(pulls, 7)
	if line != 15*time.Minute {
		t.Errorf("total = %s", line)
	}
	open := store.StatsPull{Repo: "acme/app", Outcome: stats.OutcomeOpen, Opened: from,
		Parts: map[string]store.StatsPart{stats.PartReviewPeople: {Seconds: 9 * 3600, Starts: 1}}}
	withOpen := append(slices.Clone(pulls), open)
	if t2, l2 := stack(withOpen, 7); t2 != text || l2 != line {
		t.Errorf("an open pull request changed the average: %q, %q", t2, l2)
	}
	if t3, l3 := stack(withOpen, 30); t3 != text || l3 != line {
		t.Errorf("a month says %q, %q; the week said %q, %q", t3, l3, text, line)
	}
	if fl, n := endedFlowOf(pulls[:4], from, to); len(fl.Steps) != 0 || n != 4 {
		t.Errorf("4 ended pull requests: no flow, got %d steps", len(fl.Steps))
	}
}

// Was main green: a row a day, a cell an hour; a cell is broken when main
// was red at any time in it; today's row stops at the current hour.
func TestReportMainStrip(t *testing.T) {
	t.Parallel()
	from, to := statsPeriod(7, statsNow) // now is 15:00 on the last day: its row has 16 hours
	red := []redSpan{
		{From: from.Add(9*time.Hour + 30*time.Minute), To: from.Add(11 * time.Hour)},
		{From: to.Add(14 * time.Hour), To: statsNow},
	}
	s := mainStripOf(red, from, to, statsNow)
	if len(s.Rows) != 7 || s.Rows[0].Label != "Sat" || len(s.Rows[0].Green) != 24 || len(s.Rows[6].Green) != 16 {
		t.Fatalf("rows = %d, first %+v, last has %d hours", len(s.Rows), s.Rows[0].Label, len(s.Rows[6].Green))
	}
	for h, g := range s.Rows[0].Green {
		if broken := h == 9 || h == 10; g == broken {
			t.Errorf("Sat %02d:00 green=%v", h, g)
		}
	}
	if s.Rows[6].Green[14] || !s.Rows[6].Green[13] || !s.Rows[6].Green[15] {
		t.Errorf("today: %v", s.Rows[6].Green)
	}
	if !strings.Contains(s.Text(), "Sat broken 2 of 24 hours") || !strings.Contains(s.Text(), "Fri broken 1 of 16 hours") {
		t.Errorf("text = %q", s.Text())
	}
}

// What each agent did: a bar per agent that writes code, most merged first;
// reviewers are left out; the numbers are in the label too.
func TestReportAgentBars(t *testing.T) {
	t.Parallel()
	tb := agentBarsOf([]reportAgent{
		{Name: "builder-b", merged: 2},
		{Name: "reviewer", reviewer: true, reviews: 9},
		{Name: "builder-a", merged: 5},
		{Name: "builder-c"},
	}, 7)
	if tb == nil || len(tb.Rows) != 3 {
		t.Fatalf("table %+v", tb)
	}
	if string(tb.Rows[0][0]) != "builder-a" || !strings.Contains(string(tb.Rows[0][1]), `width="100.0%"`) || !strings.Contains(string(tb.Rows[1][1]), `width="40.0%"`) {
		t.Errorf("rows %v", tb.Rows)
	}
	if tb.Label != "What each agent did, pull requests merged: builder-a 5, builder-b 2, 1 more agent merged nothing" {
		t.Errorf("label %q", tb.Label)
	}
	if agentBarsOf([]reportAgent{{Name: "reviewer", reviewer: true}}, 0) != nil {
		t.Error("only reviewers: no chart")
	}
}

// The answer: what merged, against last week for a week, and the one thing
// to fix.
func TestReportAnswer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		f           answerFacts
		title, text string
	}{
		{"up", answerFacts{Days: 7, Counted: true, Merged: 164, ThisWeek: 164, LastWeek: 134, HasWeek: true, MainRed: 18*time.Hour + 42*time.Minute, Flaky: 3},
			"Agents merged 164 changes, up 22% on last week.", "The one thing to fix: main was broken for 18 h 42 min, and 3 tests fail at random."},
		{"down", answerFacts{Days: 7, Counted: true, Merged: 5, ThisWeek: 5, LastWeek: 10, HasWeek: true, BigName: "the reviewer agent", BigShare: "31%"},
			"Agents merged 5 changes, down 50% on last week.", "The biggest wait, open changes included: the reviewer agent, 31% of all waiting."},
		{"three times as many", answerFacts{Days: 7, Counted: true, Merged: 405, ThisWeek: 405, LastWeek: 14, HasWeek: true},
			"Agents merged 405 changes, up from 14 last week.", ""},
		{"just under three times", answerFacts{Days: 7, Counted: true, Merged: 29, ThisWeek: 29, LastWeek: 10, HasWeek: true},
			"Agents merged 29 changes, up 190% on last week.", ""},
		// Main was broken for 1.5% of the week while changes waited (#1055).
		{"main broke briefly, work waited", answerFacts{Days: 7, Counted: true, Merged: 5, MainRed: 151 * time.Minute, Flaky: 8, BigName: "an agent", BigShare: "52%"},
			"Agents merged 5 changes.", "The biggest wait, open changes included: an agent, 52% of all waiting."},
		{"main broke briefly, no wait known", answerFacts{Days: 7, Counted: true, Merged: 5, MainRed: 151 * time.Minute},
			"Agents merged 5 changes.", "The one thing to fix: main was broken for 2 h 31 min."},
		{"main broke for a twentieth of the week", answerFacts{Days: 7, Counted: true, Merged: 5, MainRed: 504 * time.Minute, BigName: "an agent", BigShare: "52%"},
			"Agents merged 5 changes.", "The one thing to fix: main was broken for 8 h 24 min."},
		{"same", answerFacts{Days: 7, Counted: true, Merged: 1, ThisWeek: 1, LastWeek: 1, HasWeek: true},
			"Agents merged 1 change, the same as last week.", ""},
		// Today calls a change this small "about the same" (#528).
		{"a little down", answerFacts{Days: 7, Counted: true, Merged: 183, ThisWeek: 183, LastWeek: 226, HasWeek: true},
			"Agents merged 183 changes, about the same as last week.", ""},
		{"a little up", answerFacts{Days: 7, Counted: true, Merged: 119, ThisWeek: 119, LastWeek: 100, HasWeek: true},
			"Agents merged 119 changes, about the same as last week.", ""},
		{"at the limit", answerFacts{Days: 7, Counted: true, Merged: 80, ThisWeek: 80, LastWeek: 100, HasWeek: true},
			"Agents merged 80 changes, down 20% on last week.", ""},
		{"month", answerFacts{Days: 30, Counted: true, Merged: 40, ThisWeek: 9, LastWeek: 3, HasWeek: true},
			"Agents merged 40 changes in the last 30 days.", ""},
		{"from GitHub", answerFacts{Days: 7, HostMerged: 12},
			"12 pull requests merged in the last 7 days.", ""},
	}
	for _, c := range cases {
		a := reportAnswerOf(c.f)
		if a.Title != c.title || a.Text != c.text {
			t.Errorf("%s: %q / %q, want %q / %q", c.name, a.Title, a.Text, c.title, c.text)
		}
	}
}

// The suggestion card: the first suggestion to do (not one Mergepace
// already does), the next after Skip, none once all are skipped.
func TestReportSuggestionCard(t *testing.T) {
	t.Parallel()
	mk := func(id, sentence string, done bool) reportSuggestion {
		r := reportSuggestion{Done: done}
		r.id, r.Sentence, r.Href = id, sentence, "/r/acme/app/rules"
		return r
	}
	v := &reportStatsView{Suggestions: []reportSuggestion{mk("a", "First.", false), mk("b", "Second.", false), mk("c", "On.", true)}, More: []reportSuggestion{mk("d", "Fourth.", false)}}
	for skip, want := range map[int]string{0: "First.", 1: "Second.", 2: "Fourth."} {
		c := v.CardAt(skip)
		if c == nil || c.Sentence != want {
			t.Errorf("skip %d: %+v, want %q", skip, c, want)
		}
	}
	if c := v.CardAt(3); c != nil {
		t.Errorf("all skipped: %+v, want none", c)
	}
	if c := v.CardAt(0); c.Skip != 1 {
		t.Errorf("Skip leads to %d, want 1", c.Skip)
	}
	if (*reportStatsView)(nil).CardAt(0) != nil {
		t.Error("no numbers: no card")
	}
}

// The Report page follows its design (docs/design/lean): Back to Today, its
// question, Week / Month, the answer with the days it covers, seven rows; then
// each row's panel, with its chart (labelled with its numbers) and its parts.
func TestReportPageFollowsItsDesign(t *testing.T) {
	t.Parallel()
	body := statsReport(t, twoReposTwoDays(), true, 7)
	inBodyOrder(t, body,
		`class="back" href="/r/acme/app/today">Back to Today`,
		`<h1>Report</h1>`, `<p>How did the week go, and what could be better?</p>`,
		`aria-label="Period"`, `aria-current="true">Week</a>`, `href="?days=30">Month</a>`,
		`id="report-line"`, `class="status-card"`, "Agents merged ", "7 to 13 November", `id="feature-rp1"`, `id="feature-rp7"`,
		`id="chart-merged"`, `role="img" aria-label="Changes merged per day: Sat 0`,
		`id="chart-time"`, `Where a change spends its time`,
		`id="chart-main"`, `role="img" aria-label="Was main green, hour by hour (UTC): Sat broken`, "Red: main's tests were failing.",
		`id="chart-agents"`, `data-fold="what-to-change"`)
	inBodyOrder(t, body, `id="chart-merged"`, `id="numbers"`, `id="download"`, `id="chart-time"`, `data-fold="where-the-time-went"`, `id="chart-main"`)
	if strings.Contains(body, `id="pause-block"`) || strings.Contains(body, "Full report") {
		t.Error("the Report still shows the old head")
	}
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%d h1, want 1", n)
	}
	if n := len(filledButton.FindAllString(body, -1)); n > 1 {
		t.Errorf("%d filled buttons, want at most Apply", n)
	}
}

// Month is the 30 days; Skip shows the next suggestion, and nothing is
// saved by it.
func TestReportMonthAndSkip(t *testing.T) {
	t.Parallel()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 30
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = twoReposTwoDays()
	_, month := getReport(t, noFollow(), base+"/r/acme/app/report?days=30")
	month = html.UnescapeString(month)
	for _, want := range []string{"<h1>Report</h1>", "15 October to 13 November", `aria-current="true">Month</a>`, "Agents merged ", "in the last 30 days."} {
		if !strings.Contains(month, want) {
			t.Errorf("month: no %q", want)
		}
	}
	// The page and the part that polls both take ?skip= (the card itself:
	// TestReportCardTemplate).
	for _, u := range []string{"/r/acme/app/report?days=30&skip=99", "/r/acme/app/report/part?days=30&full=1&panel=rp7&skip=99"} {
		if _, b := getReport(t, noFollow(), base+u); !strings.Contains(b, "No more suggestions for now.") {
			t.Errorf("%s: skip isn't kept", u)
		}
	}
}

// The suggestion card: one suggestion with Apply (the one filled button,
// opening the setting) and Skip to the next; none once all are skipped.
func TestReportCardTemplate(t *testing.T) {
	t.Parallel()
	app := statsPage(t, nil)
	open := func(id, anchor string) statsAdvice {
		return statsAdvice{ID: id, Kind: "ask", Sentence: "Do " + id + ".", Action: string(stats.ActionOpen), Link: anchor}
	}
	v := &reportStatsView{}
	v.suggestions(app, "acme/app", statsAnswer{EndedPulls: 10, Suggestions: []statsAdvice{open("one", stats.AnchorInstructions), open("two", stats.AnchorPace)}})
	draw := func(skip int) string {
		var b bytes.Buffer
		if err := app.pageTemplates("report").ExecuteTemplate(&b, "report-card", &reportBody{Repo: "acme/app", Days: 7, Stats: v, Skip: skip, Panel: "rp7"}); err != nil {
			t.Fatal(err)
		}
		return html.UnescapeString(b.String())
	}
	first := draw(0)
	inBodyOrder(t, first, `id="suggestion-card"`, "<strong>Suggestion:</strong> Do one.",
		`class="button primary ui-act" href="/r/acme/app/agents?open=z_prompt" aria-label="Open the setting: Open the setting">Open the setting</a>`,
		`href="/r/acme/app/report?days=7&open=rp7&skip=1#suggestion-card"`, `aria-label="Skip this suggestion">Skip</a>`)
	if n := len(filledButton.FindAllString(first, -1)); n != 1 {
		t.Errorf("%d filled buttons in the card, want 1", n)
	}
	if second := draw(1); !strings.Contains(second, "Do two.") || !strings.Contains(second, "skip=2#") {
		t.Errorf("after Skip: %s", second)
	}
	if none := draw(2); !strings.Contains(none, "No more suggestions for now.") || strings.Contains(none, "Apply") {
		t.Errorf("all skipped: %s", none)
	}
	if strings.TrimSpace(draw(0)) == "" || strings.TrimSpace((func() string {
		var b bytes.Buffer
		_ = app.pageTemplates("report").ExecuteTemplate(&b, "report-card", &reportBody{Days: 7})
		return b.String()
	})()) != "" {
		t.Error("no numbers: the card must draw nothing")
	}
}
