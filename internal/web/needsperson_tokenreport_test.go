package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/usage"
)

func tokenApplyPath(id int64) string {
	return "/r/acme/app/usage-suggestions/" + strconv.FormatInt(id, 10) + "/apply"
}
func tokenSkipPath(id int64) string {
	return "/r/acme/app/usage-suggestions/" + strconv.FormatInt(id, 10) + "/skip"
}

var tokenNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func settingSuggestion(value any) helperuse.Change {
	return helperuse.Change{Kind: helperuse.KindSetting, Setting: string(levels.MaxPerHour), Value: value,
		Numbers: []helperuse.Number{{Label: "merges an hour at the busiest", Value: 30}}}
}

// keepTokens keeps a run's suggestions for acme/app, in memory.
func keepTokens(t *testing.T, app *Server, changes ...helperuse.Change) (*memHelperStore, []helperuse.Suggestion) {
	t.Helper()
	mem := &memHelperStore{}
	app.HelperUses = helperuse.Keeper{Store: mem}
	kept, err := app.HelperUses.Keep(context.Background(), "acme/app", helperuse.TokenReport, changes, tokenNow)
	if err != nil {
		t.Fatal(err)
	}
	return mem, kept
}

// An admin sees the first suggestion as one item with the numbers behind
// it and Apply and Skip, the helper's text as escaped words; Apply on a
// stricter setting saves it at the repository's level, marks it applied by
// who pressed it, adds a What happened line, and the next one then shows.
func TestTokenReportNeedsYouAndApply(t *testing.T) {
	t.Parallel()
	app, press, plain, live, _, fl := proposalsSitePlain(t, "admin")
	mem, kept := keepTokens(t, app, settingSuggestion(2.0),
		helperuse.Change{Kind: helperuse.KindRoleText, Role: "builder", Text: "Run <b>only</b> the tests you touched.", Numbers: []helperuse.Number{{Label: "runs that did nothing", Value: 3}}})
	body := live()
	for _, want := range []string{"Token report: Change merges per hour to 2 an hour", "merges an hour at the busiest: 30", "1 more suggestion after this one",
		`action="` + tokenApplyPath(kept[0].ID) + `"`, `action="` + tokenSkipPath(kept[0].ID) + `"`, ">Apply</button>", ">Skip</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("Needs you lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `action="`+tokenApplyPath(kept[1].ID)) {
		t.Error("the second suggestion has buttons while the first waits")
	}
	code, out := press(tokenApplyPath(kept[0].ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Saved: Merges per hour: 30 an hour → 2 an hour") {
		t.Fatalf("apply answered %d:\n%s", code, out)
	}
	if got := settingSaves(fl, levels.MaxPerHour); len(got) != 1 || got[0] != 2 {
		t.Fatalf("saved %v, want 2 once", got)
	}
	if st, by := mem.state(kept[0].ID); st != helperuse.StateApplied || by != "octo" {
		t.Fatalf("suggestion %s by %q, want applied by octo", st, by)
	}
	if evs := kindEvents(app, events.ProposalApplied); len(evs) != 1 || evs[0].Agent != "octo" {
		t.Fatalf("What happened: %+v", evs)
	}
	next := live()
	if !strings.Contains(next, "Token report: Change what builders are told") || strings.Contains(next, "more suggestion after") ||
		!strings.Contains(next, `<pre class="outside">Run `) {
		t.Fatalf("the next suggestion:\n%s", next)
	}
	// The same press again changes nothing: it is decided.
	if code, _ := plain(tokenApplyPath(kept[0].ID)); code != http.StatusConflict || len(settingSaves(fl, levels.MaxPerHour)) != 1 {
		t.Fatalf("a second Apply answered %d", code)
	}
}

// A looser suggestion is never applied without its "Looser:" confirmation:
// Apply asks and saves nothing, the suggestion keeps waiting, and Use it
// with the lines shown saves it and marks it applied.
func TestTokenReportLooserAsksFirst(t *testing.T) {
	t.Parallel()
	app, press, _, _, _, fl := proposalsSitePlain(t, "admin")
	mem, kept := keepTokens(t, app, settingSuggestion(60.0))
	code, out := press(tokenApplyPath(kept[0].ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Looser:") || !strings.Contains(out, ">Use it</button>") {
		t.Fatalf("answered %d without the question:\n%s", code, out)
	}
	if st, _ := mem.state(kept[0].ID); st != helperuse.StateWaiting || len(settingSaves(fl, levels.MaxPerHour)) != 0 {
		t.Fatalf("before Use it: %s, saved %v", st, settingSaves(fl, levels.MaxPerHour))
	}
	m := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no confirmation to send back:\n%s", out)
	}
	code, out = press(tokenApplyPath(kept[0].ID), url.Values{"confirm": {m[1]}})
	if code != http.StatusOK || !strings.Contains(out, "Saved: Merges per hour: 30 an hour → 60 an hour") {
		t.Fatalf("Use it answered %d:\n%s", code, out)
	}
	if st, _ := mem.state(kept[0].ID); st != helperuse.StateApplied {
		t.Fatalf("after Use it: %s", st)
	}
}

// Applying a role-text suggestion sets that role's instruction block, as an
// improver's proposal does, and marks it applied.
func TestTokenReportApplyRoleText(t *testing.T) {
	t.Parallel()
	app, press, _, _, _, _ := proposalsSitePlain(t, "admin")
	mem, kept := keepTokens(t, app, helperuse.Change{Kind: helperuse.KindRoleText, Role: "builder", Text: "Run only the tests you touched first."})
	code, out := press(tokenApplyPath(kept[0].ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Saved: what builders are told: added.") {
		t.Fatalf("apply answered %d:\n%s", code, out)
	}
	if st, by := mem.state(kept[0].ID); st != helperuse.StateApplied || by != "octo" {
		t.Fatalf("suggestion %s by %q", st, by)
	}
	st, _ := app.Settings.Get("acme/app")
	blocks := st.AgentRules
	if i := instructionsBlock(blocks, "builder"); i < 0 || blocks[i].Text != "Run only the tests you touched first." {
		t.Fatalf("the builders' block: %+v", blocks)
	}
}

// Skip decides it as skipped by who pressed it, and it no longer shows.
func TestTokenReportSkip(t *testing.T) {
	t.Parallel()
	app, press, _, live, _, fl := proposalsSitePlain(t, "admin")
	mem, kept := keepTokens(t, app, settingSuggestion(2.0))
	code, out := press(tokenSkipPath(kept[0].ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Skipped “Change merges per hour to 2 an hour”.") {
		t.Fatalf("skip answered %d:\n%s", code, out)
	}
	if st, by := mem.state(kept[0].ID); st != helperuse.StateSkipped || by != "octo" || len(fl.savesMade()) != 0 {
		t.Fatalf("suggestion %s by %q, %d saves", st, by, len(fl.savesMade()))
	}
	if strings.Contains(live(), "Token report:") {
		t.Fatal("a skipped suggestion still shows")
	}
}

// Someone who isn't an admin sees the item without buttons, and a sent
// Apply or Skip is refused: nothing saved or decided. A suggestion that
// can't be read as a change any more is refused too, and keeps waiting.
func TestTokenReportRefusals(t *testing.T) {
	t.Parallel()
	app, _, plain, live, _, fl := proposalsSitePlain(t, "write")
	mem, kept := keepTokens(t, app, settingSuggestion(2.0))
	body := live()
	if !strings.Contains(body, "Token report:") || !strings.Contains(body, "An admin can apply this.") || strings.Contains(body, tokenApplyPath(kept[0].ID)) {
		t.Fatalf("not an admin: the item without buttons expected:\n%s", body)
	}
	for _, path := range []string{tokenApplyPath(kept[0].ID), tokenSkipPath(kept[0].ID)} {
		if code, _ := plain(path); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", path, code)
		}
	}
	if st, _ := mem.state(kept[0].ID); st != helperuse.StateWaiting || len(fl.savesMade()) != 0 {
		t.Fatalf("refused presses changed something: %s, %d saves", st, len(fl.savesMade()))
	}

	admin, _, adminPlain, _, _, adminFl := proposalsSitePlain(t, "admin")
	m := &memHelperStore{}
	admin.HelperUses = helperuse.Keeper{Store: m}
	row, _ := m.SaveSuggestion(context.Background(), helperuse.Suggestion{Repo: "acme/app", Use: helperuse.TokenReport,
		Change: helperuse.Change{Kind: helperuse.KindSetting, Setting: "no.such.setting", Value: 1.0}}, tokenNow)
	if code, _ := adminPlain(tokenApplyPath(row.ID)); code != http.StatusConflict || len(adminFl.savesMade()) != 0 {
		t.Fatalf("an unknown setting answered %d", code)
	}
	if st, _ := m.state(row.ID); st != helperuse.StateWaiting {
		t.Fatalf("an unreadable suggestion is %s", st)
	}
	if code, _ := adminPlain(tokenApplyPath(row.ID + 99)); code != http.StatusConflict {
		t.Fatalf("a suggestion that isn't waiting answered %d", code)
	}
	admin.HelperUses = helperuse.Keeper{}
	if code, _ := adminPlain(tokenApplyPath(row.ID)); code != http.StatusServiceUnavailable {
		t.Fatalf("with nothing kept on this server: %d", code)
	}
}

// The Report's card lists the waiting suggestions with their numbers and
// the one way on (Today); the helper's text is escaped; with none waiting,
// or the viewer unable to see usage, no card. It reads saved suggestions
// only.
func TestTokenReportCard(t *testing.T) {
	t.Parallel()
	app, _, _, _, _, _ := proposalsSitePlain(t, "admin")
	_, _ = keepTokens(t, app, settingSuggestion(2.0),
		helperuse.Change{Kind: helperuse.KindRoleText, Role: "builder", Text: "<script>alert(1)</script> Be brief."})
	card := app.tokenReportCardFor(context.Background(), "acme/app")
	if card == nil || len(card.Rows) != 2 {
		t.Fatalf("card %+v", card)
	}
	var b strings.Builder
	if err := app.pageTemplates("report").ExecuteTemplate(&b, "usage-suggest", card); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Ways to use fewer tokens", "Change merges per hour to 2 an hour", "merges an hour at the busiest: 30",
		"Change what builders are told", `href="/r/acme/app#token-report"`, "&lt;script&gt;alert(1)&lt;/script&gt;", "Nothing changes until an admin applies it"} {
		if !strings.Contains(out, want) {
			t.Errorf("the card lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "<script>") {
		t.Errorf("the helper's text isn't escaped:\n%s", out)
	}
	if app.tokenReportCardFor(context.Background(), "acme/other") != nil {
		t.Error("a card for a repository with none waiting")
	}
	app.HelperUses = helperuse.Keeper{}
	if app.tokenReportCardFor(context.Background(), "acme/app") != nil {
		t.Error("a card with nothing kept on this server")
	}
}

// Token reports stopped (#483): finishedRuns keeps only runs that were
// sent, called in and are old enough, with whether each reported; each
// silent connection makes one row that links to its Setup step, and the
// item count adds them to the suggestions'.
func TestTokenReportsStoppedRows(t *testing.T) {
	t.Parallel()
	now := tokenNow
	old := now.Add(-48 * time.Hour)
	called := old.Add(time.Minute)
	starts := []launcher.Start{
		{ID: "s-0000000001", LauncherID: "claude", Result: launcher.ResultSent, At: old, CalledIn: called},
		{ID: "s-0000000002", LauncherID: "claude", Result: launcher.ResultSent, At: old, CalledIn: called},
		{ID: "s-0000000003", LauncherID: "claude", Result: launcher.ResultSent, At: now.Add(-time.Minute), CalledIn: now}, // too new
		{ID: "s-0000000004", LauncherID: "claude", Result: launcher.ResultSent, At: old},                                  // never called in
		{ID: "s-0000000005", LauncherID: "claude", Result: launcher.ResultFailed, At: old, CalledIn: called},              // not accepted
	}
	got := finishedRuns(starts, map[string]usageSeen{"s-0000000001": {any: true}}, now)
	if len(got) != 2 || !got[0].Reported || got[1].Reported {
		t.Fatalf("finishedRuns = %+v, want two runs, the first reported", got)
	}

	d := liveData{Repo: "acme/app"}
	n := tokenNeed{Silent: []usage.Silent{{Connection: "claude", Since: old, Runs: 11}}}
	rows := d.silentRows(n)
	if len(rows) != 1 || rows[0].Title != "Token reports stopped" || !strings.Contains(rows[0].Line, "last 11 runs") ||
		rows[0].Action == nil || rows[0].Action.Href != "/settings?repo=acme/app&open=setup#setup-usage_report" {
		t.Fatalf("rows = %+v", rows)
	}
	if n.Items() != 1 {
		t.Errorf("Items = %d, want 1", n.Items())
	}
	n.List = []helperuse.Suggestion{{}}
	if n.Items() != 2 {
		t.Errorf("Items with a suggestion = %d, want 2", n.Items())
	}
}

// Runs that did nothing (#22): the row names the most common answer and
// its one fix, counts as an item, and shows only over the limit, read from
// the saved starts and start_empty events.
func TestEmptyRunsRowAndNeed(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app"}
	n := tokenNeed{Empty: &stats.EmptyRuns{Starts: 767, Empty: 120, TopWhy: "pace_reached", TopCount: 80}}
	rows := d.silentRows(n)
	if len(rows) != 1 || rows[0].Title != "Many runs did nothing" || n.Items() != 1 ||
		!strings.Contains(rows[0].Line, "120 of 767 in the last 7 days") ||
		!strings.Contains(rows[0].Line, "enough agents are working (pace reached) (80)") ||
		!strings.Contains(rows[0].Line, "start fewer agents") || rows[0].Action == nil {
		t.Fatalf("rows = %+v items %d", rows, n.Items())
	}

	now := tokenNow
	mk := func(sent int, groups ...stats.PreventedGroup) *stats.EmptyRuns {
		var starts []launcher.Start
		for i := 0; i < sent; i++ {
			starts = append(starts, launcher.Start{ID: "s-" + strconv.Itoa(i), Result: launcher.ResultSent, At: now.Add(-time.Hour)})
		}
		return emptyRunsOf(starts, groups)
	}
	grp := stats.PreventedGroup{Kind: events.StartEmpty, Detail: events.StartEmptyDetailFor("-", "-", nil, "new_work", "no_free_task"), Events: 10}
	if e := mk(50, grp); e == nil || e.Empty != 10 || e.TopWhy != "no_free_task" {
		t.Fatalf("10 of 50 = %+v, want an item", e)
	}
	if e := mk(100, grp); e != nil {
		t.Fatalf("10 of 100 = %+v, want none (not over 10%%)", e)
	}
	grp.Events = 9
	if e := mk(20, grp); e != nil {
		t.Fatalf("9 empty = %+v, want none (under the minimum)", e)
	}
}
