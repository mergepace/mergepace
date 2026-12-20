package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
)

// reportWithFlaky is the Report page of acme/app (stats of twoReposTwoDays,
// check on) after evs happened.
func reportWithFlaky(t *testing.T, evs ...events.Event) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	base, app := reportSite(t, j)
	app.DocsBase = "https://docs.example"
	app.Now = func() time.Time { return statsNow }
	app.Usage = twoReposTwoDays()
	app.App = ghapp.New(1, testAppKey(t), "http://127.0.0.1:1")
	for _, e := range evs {
		e.Repo = "acme/app"
		app.Events.Add(e)
	}
	_, body := get(t, noFollow(), fmt.Sprintf("%s/r/acme/app/report?days=7", base))
	return html.UnescapeString(body)
}

func flakyEvent(ago time.Duration, pr int, commit, job string, tests ...string) events.Event {
	return events.Event{Kind: events.Flaky, At: statsNow.Add(-ago), PR: pr, Detail: events.FlakyDetail(commit, job, tests)}
}

// The Report lists the tests that failed and then passed on one commit in
// the last 7 days, with the runs each broke and the minutes of held work,
// and What to change suggests fixing the flakiest.
func TestReportShowsFlakyTests(t *testing.T) {
	t.Parallel()
	h := time.Hour
	body := reportWithFlaky(t,
		events.Event{Kind: events.MainRed, At: statsNow.Add(-30 * h), Detail: "aaaaaaaaaaaa"},
		flakyEvent(29*h, 0, "aaaaaaaaaaaa", "test", "TestSlow"),
		events.Event{Kind: events.MainGreen, At: statsNow.Add(-28 * h), Detail: "aaaaaaaaaaaa"},
		flakyEvent(20*h, 4, "bbbbbbbbbbbb", "test", "TestSlow"),
		flakyEvent(10*h, 5, "cccccccccccc", "test", "TestSlow"),
		flakyEvent(2*h, 6, "dddddddddddd", "lint"),
	)
	inBodyOrder(t, body, `<span id="waste">Wasted work`, `<span id="flaky">Flaky tests`, `<span id="agents-title">Agents`)
	for _, want := range []string{
		"2 tests failed and then passed on the same commit in the last 7 days: 1 run on main and 3 runs on pull requests broke, and agents' new work was held for 2.0 h.",
		"TestSlow", "lint", "CI job (matched by job only)",
		"Pull request runs hold none.",
		"Test TestSlow failed 3 times and passed on re-run: fix it, it held agents for 2.0 h this week.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
}

// With no flaky test there is no section, and an old one doesn't count.
func TestReportNoFlakyTests(t *testing.T) {
	t.Parallel()
	body := reportWithFlaky(t, flakyEvent(8*24*time.Hour, 0, "aaaaaaaaaaaa", "test", "TestOld"))
	if strings.Contains(body, `id="flaky"`) || strings.Contains(body, "fix it") {
		t.Errorf("page shows a flaky section:\n%s", body)
	}
}

// What to change shows each suggestion once (#2929): the first 3 open, the
// rest folded under "More suggestions (N)", and the ones this server can't
// open a page for folded apart, without a dead-end line. A link to one of
// Mergepace's own pages reads "Open the setting".
func TestReportWhatToChangeShowsEachOnce(t *testing.T) {
	t.Parallel()
	app := statsPage(t, nil)
	open := func(id, anchor string) statsAdvice {
		return statsAdvice{ID: id, Kind: "ask", Sentence: "Do " + id + ".", Action: string(stats.ActionOpen), Link: anchor}
	}
	a := statsAnswer{EndedPulls: 10, Suggestions: []statsAdvice{
		open("one", stats.AnchorInstructions),
		open("two", stats.AnchorPace),
		{ID: "unavail", Kind: "ask", Sentence: "Do unavail.", Action: string(stats.ActionUnavailable)},
		open("three", stats.AnchorYours),
		{ID: "four", Kind: "ask", Sentence: "Do four.", Action: string(stats.ActionHost), HostPage: stats.HostTask, HostRef: "#44"},
		{ID: "five", Kind: string(stats.KindDone), Sentence: "Do five."},
	}}
	v := &reportStatsView{}
	v.suggestions(app, "acme/app", a)
	var b bytes.Buffer
	if err := app.pageTemplates("report").ExecuteTemplate(&b, "report-change", v); err != nil {
		t.Fatal(err)
	}
	body := html.UnescapeString(b.String())
	for _, s := range []string{"Do one.", "Do two.", "Do three.", "Do four.", "Do five.", "Do unavail."} {
		if n := strings.Count(body, s); n != 1 {
			t.Errorf("%q shows %d times, want once:\n%s", s, n, body)
		}
	}
	inBodyOrder(t, body, "What to change</span> <span class=\"hint\">5 suggestions</span>",
		"Do one.", "Do two.", "Do three.", "<summary>More suggestions (2)</summary>", "Do four.", "Open #44 ↗", "Do five.",
		"<summary>Suggestions not available here (1)</summary>", "Do unavail.", "Mergepace makes a suggested change by itself only when it is never looser and costs nothing")
	for _, href := range []string{`href="/r/acme/app/rules#instructions">Open the setting<`, `href="/r/acme/app/rules#handout">Open the setting<`, `href="/r/acme/app/team#yours">Open the setting<`} {
		if !strings.Contains(body, href) {
			t.Errorf("no %s in:\n%s", href, body)
		}
	}
	if strings.Contains(body, replay.NotAvailable) || strings.Contains(body, "Nothing to change") {
		t.Errorf("a dead end or nothing to change in:\n%s", body)
	}

	// Only suggestions this server can't open: nothing to change here, and
	// those stay folded.
	v = &reportStatsView{}
	v.suggestions(app, "acme/app", statsAnswer{EndedPulls: 10, Suggestions: a.Suggestions[2:3]})
	if v.Nothing == "" || v.Count != "" || len(v.Suggestions) != 0 || len(v.NotHere) != 1 {
		t.Errorf("only unavailable: %+v", v)
	}
}

// On the Report page, the week's top suggestions aren't repeated under
// This week vs last week: each shows once, in What to change (#2929).
func TestReportWeekDoesNotRepeatSuggestions(t *testing.T) {
	t.Parallel()
	f := twoReposTwoDays()
	w, ok := statsPage(t, f).weeklyReview(context.Background(), "acme/app", false, func(h string) string { return h })
	if !ok || len(w.Suggestions) == 0 {
		t.Fatalf("the week has no suggestions to compare: %+v", w)
	}
	body := statsReport(t, f, true, 7)
	for _, sg := range w.Suggestions {
		if n := strings.Count(body, sg.Sentence); n != 1 {
			t.Errorf("%q shows %d times, want once:\n%s", sg.Sentence, n, body)
		}
	}
	if strings.Contains(body, "The top ") {
		t.Errorf("the week still lists its top suggestions:\n%s", body)
	}
	inBodyOrder(t, body, `<span id="change">`, "Nothing to change right now.", "<summary>Suggestions not available here (2)</summary>")
}

// fakePrevented is usageRows plus the saved events "What Mergepace
// prevented" counts. It counts them as the database does: the events in
// [from, to) only, grouped by kind and detail, and it keeps the period
// it was asked for.
type fakePrevented struct {
	*fakeReportUsage
	evs []stats.Event
	err error

	mu       sync.Mutex
	from, to time.Time
}

func (f *fakePrevented) PreventedCounts(_ context.Context, _ string, from, to time.Time) ([]stats.PreventedGroup, error) {
	f.mu.Lock()
	f.from, f.to = from, to
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	type key struct{ kind, detail string }
	groups := map[key]*stats.PreventedGroup{}
	tasks := map[key]map[string]bool{}
	var order []key
	for _, e := range f.evs {
		if e.At.Before(from) || !e.At.Before(to) {
			continue
		}
		k := key{e.Kind, strings.ToLower(strings.TrimSpace(e.Detail))}
		if groups[k] == nil {
			groups[k], tasks[k] = &stats.PreventedGroup{Kind: k.kind, Detail: k.detail}, map[string]bool{}
			order = append(order, k)
		}
		groups[k].Events++
		if e.Task != "" {
			tasks[k][e.Task] = true
		}
	}
	var out []stats.PreventedGroup
	for _, k := range order {
		g := *groups[k]
		g.Tasks = len(tasks[k])
		out = append(out, g)
	}
	return out, nil
}

func preventedEvent(ago time.Duration, kind, task, detail string) stats.Event {
	return stats.Event{Event: events.Event{Repo: "acme/app", Kind: kind, At: statsNow.Add(-ago), Task: task, Detail: detail}}
}

func preventedReport(t *testing.T, f *fakePrevented) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, body := get(t, noFollow(), base+"/r/acme/app/report?days=7")
	return html.UnescapeString(body)
}

// The Usage section shows each count of what Mergepace prevented in the
// period, as plain counts, and leaves out what is outside the period.
func TestReportShowsWhatMergepacePrevented(t *testing.T) {
	t.Parallel()
	h := time.Hour
	body := preventedReport(t, &fakePrevented{fakeReportUsage: usageRows(), evs: []stats.Event{
		preventedEvent(h, events.StartHeld, "", "budget"),
		preventedEvent(2*h, events.StartHeld, "", "budget"),
		preventedEvent(3*h, events.StartHeld, "", "paused"),
		preventedEvent(4*h, events.TaskAsked, "", "files_in_use"),
		preventedEvent(5*h, events.TaskHeld, "#5", "run_limit"),
		preventedEvent(6*h, events.TaskHeld, "#6", "review_rounds"),
		preventedEvent(7*h, events.TaskHeld, "#6", "review_rounds"),
		preventedEvent(20*24*h, events.StartHeld, "", "budget"), // before the period
		preventedEvent(-2*24*h, events.StartHeld, "", "budget"), // after the period
	}})
	inBodyOrder(t, body, `<span id="usage-title">Usage`, "What Mergepace prevented", "2 agent starts held back over the usage budget",
		"1 agent start held back while paused", "1 time an agent was sent to other work because another agent was changing the same files",
		"1 run stopped at the run limit", "1 task set aside after too many rounds of review", `id="agents-title"`)
	if strings.Contains(body, "Nothing prevented") {
		t.Errorf("says nothing prevented:\n%s", body)
	}
}

// The counts are asked for the period only, with both ends set: the day
// after the period's last day ends it, so a past period never reads up to
// today.
func TestReportPreventedCountsThePeriodOnly(t *testing.T) {
	t.Parallel()
	f := &fakePrevented{fakeReportUsage: usageRows()}
	preventedReport(t, f)
	f.mu.Lock()
	from, to := f.from, f.to
	f.mu.Unlock()
	today := time.Date(statsNow.Year(), statsNow.Month(), statsNow.Day(), 0, 0, 0, 0, time.UTC)
	if want := today.AddDate(0, 0, 1); !to.Equal(want) {
		t.Errorf("to = %v, want %v (the end of the period's last day)", to, want)
	}
	if from.IsZero() || !from.Before(to) || from.Before(today.AddDate(0, 0, -7)) {
		t.Errorf("from = %v, want the period's first day (to %v)", from, to)
	}
}

// Tasks set aside stays hidden until review_rounds is recorded: not a 0.
func TestReportPreventedHidesTasksSetAside(t *testing.T) {
	t.Parallel()
	body := preventedReport(t, &fakePrevented{fakeReportUsage: usageRows(), evs: []stats.Event{
		preventedEvent(time.Hour, events.TaskAsked, "", "files_in_use"),
	}})
	if !strings.Contains(body, "1 time an agent was sent to other work") || strings.Contains(body, "set aside") {
		t.Errorf("tasks set aside shown, or the clash missing:\n%s", body)
	}
}

// With every count 0 there is one short line, not an empty list.
func TestReportPreventedAllZero(t *testing.T) {
	t.Parallel()
	body := preventedReport(t, &fakePrevented{fakeReportUsage: usageRows()})
	if !strings.Contains(body, "What Mergepace prevented") || !strings.Contains(body, "Nothing prevented this period.") {
		t.Errorf("no short line:\n%s", body)
	}
	if strings.Contains(body, "held back") || strings.Contains(body, "<ul></ul>") {
		t.Errorf("empty block:\n%s", body)
	}
}

// When the counts can't be read the section is left out, with no error on
// the page and the rest of Usage still drawn.
func TestReportPreventedReadError(t *testing.T) {
	t.Parallel()
	body := preventedReport(t, &fakePrevented{fakeReportUsage: usageRows(), err: errors.New("db down")})
	if strings.Contains(body, "What Mergepace prevented") || strings.Contains(body, "db down") || strings.Contains(body, "Nothing prevented") {
		t.Errorf("the page shows the failed counts:\n%s", body)
	}
	if !strings.Contains(body, `<span id="usage-title">Usage`) {
		t.Errorf("Usage is gone:\n%s", body)
	}
}

// Counts only: no token or dollar figure is in the section.
func TestReportPreventedHasNoMoney(t *testing.T) {
	t.Parallel()
	body := preventedReport(t, &fakePrevented{fakeReportUsage: usageRows(), evs: []stats.Event{preventedEvent(time.Hour, events.StartHeld, "", "budget")}})
	i := strings.Index(body, "<h4>What Mergepace prevented")
	if i < 0 {
		t.Fatalf("no section:\n%s", body)
	}
	sec := body[i:]
	if j := strings.Index(sec, "</section>"); j > 0 {
		sec = sec[:j]
	}
	if strings.ContainsAny(sec, "$€£") || strings.Contains(strings.ToLower(sec), "token") {
		t.Errorf("a token or dollar figure in:\n%s", sec)
	}
}

// #3312: the GitHub calls card shows in every state of the Report's body,
// a read that failed on the limit included, with its times for the
// viewer's clock and no internal names; without a database it says what
// the last 24 hours need, with the How link.
func TestReportShowsGitHubCalls(t *testing.T) {
	t.Parallel()

	use := github.HourUse{Calls: map[string]int{"merge check": 4800, "rules page": 150}, Limit: 5000, Remaining: 0,
		Reset: time.Now().UTC().Add(20 * time.Minute).Truncate(time.Minute), AllCopies: true}
	busiest := time.Now().UTC().Truncate(time.Hour).Add(-5 * time.Hour)
	for name, c := range map[string]struct {
		j       *job
		past    []github.HourCalls
		err     error
		want    []string
		notWant []string
	}{
		"failed on the limit": {
			j:    &job{Started: time.Now(), Done: true, Err: "GitHub's API limit is used up"},
			past: []github.HourCalls{{Hour: busiest, Calls: map[string]int{"dispatcher": 6000}}},
			want: []string{`<span id="calls-title">GitHub calls</span>`, "This hour: 4,950 calls to GitHub, against a limit of 5,000 an hour; 0 left until <time datetime=",
				"Main callers: merge checks 4,800, pages 150.", "Busiest hour in the last 24 hours: 6,000 calls, from <time datetime=\"" + busiest.Format(time.RFC3339) + "\">", ", mostly dispatcher."},
			notWant: []string{"only with a database", "rules page", "merge check "},
		},
		"reading, no database": {
			j:       &job{Started: time.Now(), Progress: "Reading CI runs"},
			err:     github.ErrNoCallStore,
			want:    []string{`<span id="calls-title">GitHub calls</span>`, "Main callers: merge checks 4,800, pages 150.", "The last 24 hours, and the calls of other copies of this server, show only with a database. Whoever runs this server sets DATABASE_URL.", `<a href="https://docs.example/hosting.md" rel="noopener noreferrer">How ↗</a>`},
			notWant: []string{"Busiest"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base, app := reportSite(t, c.j)
			app.DocsBase = "https://docs.example"
			app.Router.Src = pastSource{Source: app.Router.Src, use: use, known: true, past: c.past, err: c.err}
			_, body := get(t, noFollow(), base+"/r/acme/app/report")
			for _, w := range c.want {
				if !strings.Contains(body, w) {
					t.Errorf("no %q in:\n%s", w, body)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(body, w) {
					t.Errorf("%q shown in:\n%s", w, body)
				}
			}
		})
	}
}

// Wasted work counts the starts that found no task in the period (#3079),
// even where the Usage section is hidden, and only those of the period.
func TestReportWastedCountsEmptyStarts(t *testing.T) {
	t.Parallel()
	body := preventedReport(t, &fakePrevented{fakeReportUsage: usageRows(), evs: []stats.Event{
		preventedEvent(time.Hour, events.StartEmpty, "", "light files,after"),
		preventedEvent(2*time.Hour, events.StartEmpty, "", "- -"),
		preventedEvent(30*24*time.Hour, events.StartEmpty, "", "light tier"), // outside the period
	}})
	if !strings.Contains(body, "Agent starts that found no task: 2.") {
		t.Errorf("Wasted work has no count of 2:\n%s", body)
	}
}

// Each Numbers tile links to the suggestion that fixes it, opening the fold
// it is in, or says "On track" with no link (#4195).
func TestReportTilesLinkToSuggestions(t *testing.T) {
	t.Parallel()
	app := statsPage(t, nil)
	adv := func(id string, d time.Duration) statsAdvice {
		return statsAdvice{ID: id, Kind: "ask", Sentence: "Do " + id + ".", Action: string(stats.ActionOpen), Link: stats.AnchorPace, TimeInvolved: d}
	}
	render := func(a statsAnswer) (string, *reportStatsView) {
		v := &reportStatsView{}
		v.suggestions(app, "acme/app", a)
		b := &reportBody{Rep: &replay.Report{DefaultBranch: "main"}, Stats: v, State: "ready", Updated: statsNow}
		var out bytes.Buffer
		if err := app.pageTemplates("report").ExecuteTemplate(&out, "report-numbers", b); err != nil {
			t.Fatal(err)
		}
		var ch bytes.Buffer
		if err := app.pageTemplates("report").ExecuteTemplate(&ch, "report-change", v); err != nil {
			t.Fatal(err)
		}
		return out.String() + ch.String(), v
	}
	tile := func(body, number string) string {
		_, rest, _ := strings.Cut(body, `data-number="`+number+`"`)
		tileHTML, _, _ := strings.Cut(rest, "</div>")
		return tileHTML
	}

	// Everything fires: the merge time tile links to the biggest wait, the
	// merged tile to file_clash, the cancelled tile to tests_wait.
	body, v := render(statsAnswer{EndedPulls: 10, Suggestions: []statsAdvice{
		adv(stats.SuggestMergeWait, 5*time.Hour), adv(stats.SuggestReviewerWait, 3*time.Hour), adv(stats.SuggestFileClash, 2*time.Hour),
		adv(stats.SuggestTestsWait, time.Hour), adv(stats.SuggestRoomForMore, 0),
	}})
	for number, id := range map[string]string{"time-to-merge": stats.SuggestMergeWait, "merged": stats.SuggestFileClash, "cancelled": stats.SuggestTestsWait} {
		if h := tile(body, number); !strings.Contains(h, `href="#suggestion-`+id+`"`) || strings.Contains(h, "On track") {
			t.Errorf("tile %s doesn't link to %s: %s", number, id, h)
		}
		// Three links say "See what to change": each names its tile.
		if want := `aria-label="See what to change: ` + map[string]string{"time-to-merge": "Typical time to merge", "merged": "Merged", "cancelled": "Test runs cancelled"}[number] + `"`; !strings.Contains(tile(body, number), want) {
			t.Errorf("tile %s link lacks %s: %s", number, want, tile(body, number))
		}
		if !strings.Contains(body, `id="suggestion-`+id+`"`) {
			t.Errorf("no target suggestion-%s in:\n%s", id, body)
		}
	}
	if !v.MoreOpen || !strings.Contains(body, `class="more-suggestions" open>`) {
		t.Errorf("tests_wait is folded under More, so More shows open: %+v\n%s", v, body)
	}

	// Nothing fires: every tile says "On track" and links nowhere.
	body, _ = render(statsAnswer{EndedPulls: 10, Suggestions: []statsAdvice{adv(stats.SuggestFlakyTest, time.Hour)}})
	for _, number := range []string{"time-to-merge", "merged", "cancelled"} {
		if h := tile(body, number); !strings.Contains(h, "On track") || strings.Contains(h, "href=") {
			t.Errorf("tile %s should say On track: %s", number, h)
		}
	}

	// A wait Mergepace already handles is no place to send people: the
	// tile links to the one that can change, or says On track.
	done := adv(stats.SuggestReviewerWait, 5*time.Hour)
	done.Kind = string(stats.KindDone)
	body, _ = render(statsAnswer{EndedPulls: 10, Suggestions: []statsAdvice{done, adv(stats.SuggestMergeWait, 3*time.Hour)}})
	if h := tile(body, "time-to-merge"); !strings.Contains(h, `href="#suggestion-`+stats.SuggestMergeWait+`"`) {
		t.Errorf("tile should skip the done wait and link to merge_wait: %s", h)
	}
	body, _ = render(statsAnswer{EndedPulls: 10, Suggestions: []statsAdvice{done}})
	if h := tile(body, "time-to-merge"); !strings.Contains(h, "On track") || strings.Contains(h, "href=") {
		t.Errorf("only a done wait: tile should say On track: %s", h)
	}

	// Too few pull requests: no suggestions worked out, so the tiles claim
	// nothing.
	body, _ = render(statsAnswer{EndedPulls: 1})
	if strings.Contains(body, "On track") || strings.Contains(body, "See what to change") {
		t.Errorf("tiles say something without suggestions:\n%s", body)
	}
}
