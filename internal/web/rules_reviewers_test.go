package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// riskyReviewerRules are the "A reviewer agent checks" rules with 1
// reviewer agent on risky files and open security alerts (#5635).
func riskyReviewerRules() mergerule.Policy {
	reviewer := mergerule.Outcome{Kind: mergerule.ReviewerAgent}
	return mergerule.Answers{AgentsMerge: mergerule.MergeOnlyDocs, Rest: reviewer, Risky: reviewer,
		RiskyFiles: []string{mergerule.RiskyMarker}}.Lines()
}

// #5635: while only one account can approve, the risky-files line on
// What's on now says why it asks 1 reviewer agent and leads to adding a
// reviewer account, never offering 2; once a second reviewer account can
// approve, it offers "Use 2 reviewer agents for risky files" as one button.
func TestRulesRiskyReviewersOneOrTwoAccounts(t *testing.T) {
	t.Parallel()
	const one = "Only one account can approve here, so risky files and open security alerts get 1 reviewer agent: 2 could never both approve. Add a reviewer account to ask for 2."
	const two = "A second reviewer account can approve here, so risky files and open security alerts can get 2 reviewer agents."
	const button = `name="action" value="risky_two_reviewers"`
	for _, second := range []bool{false, true} {
		srv, app, _ := mergeSite(t)
		app.Settings.Base.Merge = riskyReviewerRules()
		if second {
			app.Settings.Base.Merge.Reviewers = []string{"review-bot[bot]"}
		}
		_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules?open=more")
		b = html.UnescapeString(b)
		if got := strings.Contains(b, one) && strings.Contains(b, `href="/r/acme/app/agents?open=addagent">Add a reviewer account`); got == second {
			t.Errorf("second account %v: one-account note shown %v\n%s", second, got, b)
		}
		if got := strings.Contains(b, two) && strings.Contains(b, button) && strings.Contains(b, "Use 2 reviewer agents for risky files"); got != second {
			t.Errorf("second account %v: Use 2 reviewer agents shown %v\n%s", second, got, b)
		}
	}
}

// #5635: "Use 2 reviewer agents for risky files" saves the rules with 2
// reviewer agents on the risky-files and security-alert lines at once (it
// is stricter), keeping every other line. It saves nothing while only one
// account can approve, or with a version that is out of date.
func TestRulesUseTwoReviewersForRisky(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	app.Settings.Base.Merge = riskyReviewerRules()
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules?open=more")
	v := rulesVersionOn(t, b)

	// Only one account can approve: refused, nothing saved.
	resp, body := sendMerge(t, noFollow(), srv.URL, url.Values{"action": {riskyTwoAction}, "v": {v}})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(html.UnescapeString(body), riskyTwoOnlyOn) || savedMerge(app) != nil {
		t.Fatalf("one account: %d saved=%v\n%s", resp.StatusCode, savedMerge(app), body)
	}

	settleBackground(t, app)
	app.Settings.Base.Merge.Reviewers = []string{"review-bot[bot]"}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules?open=more")
	v = rulesVersionOn(t, b)
	// An out-of-date version: nothing saved.
	resp, _ = sendMerge(t, noFollow(), srv.URL, url.Values{"action": {riskyTwoAction}, "v": {"0123abcd"}})
	if resp.StatusCode != http.StatusConflict || savedMerge(app) != nil {
		t.Fatalf("stale: %d saved=%v", resp.StatusCode, savedMerge(app))
	}
	resp, _ = sendMerge(t, noFollow(), srv.URL, url.Values{"action": {riskyTwoAction}, "v": {v}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/r/acme/app/rules?saved=rules") {
		t.Fatalf("Use 2: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	got := savedMerge(app)
	want, _ := riskyTwoReviewers(app.Settings.Base.Merge) // the trusted reviewer account kept
	if got == nil || !sameRules(*got, want) {
		t.Fatalf("saved %+v, want %+v", got, want)
	}
	for _, r := range got.Rules {
		if (r.Name == mergerule.LineRisky || r.Name == mergerule.LineAlerts) && r.Then.ReviewersNeeded() != 2 {
			t.Fatalf("%s: %+v", r.Name, r.Then)
		}
	}
	// Pressed again (now 2): nothing more to do, nothing changes.
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules?open=more")
	if strings.Contains(b, `value="risky_two_reviewers"`) {
		t.Fatalf("offered again at 2:\n%s", b)
	}
	resp, _ = sendMerge(t, noFollow(), srv.URL, url.Values{"action": {riskyTwoAction}, "v": {rulesVersionOn(t, b)}})
	if resp.StatusCode != http.StatusConflict || !sameRules(*savedMerge(app), want) {
		t.Fatalf("again: %d %+v", resp.StatusCode, savedMerge(app))
	}
}

// #5635: a change of only what risky files get reads in What's on now's
// words, on the Saved line and in Recent changes; any other change of the
// lines doesn't pass for one.
func TestRiskyChangeText(t *testing.T) {
	t.Parallel()
	one := riskyReviewerRules()
	two, _ := riskyTwoReviewers(one)
	if got, only := riskyChangeText(two, one); !only || got != "Risky files and open security alerts: 2 reviewer agents → 1 reviewer agent" {
		t.Fatalf("2 → 1: %q %v", got, only)
	}
	if got, _ := riskyChangeText(one, one); got != "" {
		t.Fatalf("same: %q", got)
	}
	people, _ := mergerule.Preset("people_approve")
	if got, only := riskyChangeText(two, people); only || got != "Risky files and open security alerts: 2 reviewer agents → 1 person approves" {
		t.Fatalf("more than risky files: %q %v", got, only)
	}
	if got, _ := riskyChangeText(nil, one); got != "" {
		t.Fatalf("not set: %q", got)
	}
}
