package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// ---- The one-choice Rules page (#282) ----

var answerVersion = regexp.MustCompile(`(?:data-version=|name="v" value=)"([0-9a-f]+)"`)

// rulesVersionOn is the version the page's answers carry.
func rulesVersionOn(t *testing.T, page string) string {
	t.Helper()
	m := answerVersion.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no version on the page:\n%s", page)
	}
	return m[1]
}

// pressed reports whether answer name is shown as the one in force on
// Change who may merge.
func pressed(page, name string) bool {
	return strings.Contains(page, `class="answer on" for="answer-`+name+`"`)
}

// pick posts a pick of answer name with version v, plus extra fields.
func pick(t *testing.T, site, name, v string, extra ...string) (*http.Response, string) {
	t.Helper()
	f := url.Values{"action": {"answer:" + name}, "v": {v}}
	for i := 0; i+1 < len(extra); i += 2 {
		f.Set(extra[i], extra[i+1])
	}
	return sendMerge(t, noFollow(), site, f)
}

func savedMerge(app *Server) *mergerule.Policy {
	st, _ := app.Settings.Get("acme/app")
	return st.Merge
}

// While nothing is saved, the recommended answer is in force, and pressing
// it saves nothing.
func TestAnswersServerDefault(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	for _, want := range []string{"Who may merge agents' pull requests?", "Only people approve", "A reviewer agent checks", "Recommended",
		"Agents merge small changes", "Agents merge when tests pass", "This repository uses the server&#39;s rules. Nobody has saved rules for it yet.",
		"Another agent reviews each pull request, then Mergepace merges it. Docs merge on their own. Risky files wait for a person.",
		"Everything merges once tests pass. Risky files wait for a person. Fastest.", "Tests must pass first in every choice."} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %q:\n%s", want, b)
		}
	}
	if !pressed(b, "only_docs") || pressed(b, "people_approve") || strings.Count(b, `class="answer on" for=`) != 1 {
		t.Fatalf("server default not the one pressed:\n%s", b)
	}
	resp, _ := pick(t, srv.URL, "only_docs", rulesVersionOn(t, b))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=answer&unchanged=1#answers" {
		t.Fatalf("pressing the default: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if savedMerge(app) != nil {
		t.Fatalf("pressing the server default saved rules: %+v", savedMerge(app))
	}
}

// A stricter answer saves at once, keeping what isn't part of an answer.
func TestAnswersStricterSavesAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	resp, _ := pick(t, srv.URL, "people_approve", rulesVersionOn(t, b))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve#answers" {
		t.Fatalf("pick: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	want, _ := mergerule.Preset("people_approve")
	if got := savedMerge(app); got == nil || !sameRules(*got, want) || got.Preset != "people_approve" {
		t.Fatalf("saved %+v, want %+v", got, want)
	}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge?saved=answer")
	if !pressed(b, "people_approve") || strings.Contains(b, "Nobody has saved rules") {
		t.Fatalf("after the pick:\n%s", b)
	}
}

// A looser answer shows the "Looser:" lines first and saves nothing until
// "Use it"; "Use it" saves only while the rules are still the ones shown.
func TestAnswersLooserConfirm(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	v := rulesVersionOn(t, b)
	resp, b := pick(t, srv.URL, "tests_pass", v)
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, `id="change-preview"`) || !strings.Contains(b, "Looser:") ||
		!strings.Contains(b, `name="confirm" value="1"`) || !strings.Contains(b, ">Use it</button>") || savedMerge(app) != nil {
		t.Fatalf("looser pick: %d saved=%v\n%s", resp.StatusCode, savedMerge(app), b)
	}
	resp, _ = pick(t, srv.URL, "tests_pass", v, "confirm", "1")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d", resp.StatusCode)
	}
	want, _ := mergerule.Preset("tests_pass")
	if got := savedMerge(app); got == nil || !sameRules(*got, want) {
		t.Fatalf("saved %+v", got)
	}
	// "Use it" again, from a page shown before the rules changed, for
	// another answer: nothing saved.
	resp, b = pick(t, srv.URL, "small_changes", v, "confirm", "1")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "these rules changed since you opened the page") || !pressed(b, "tests_pass") {
		t.Fatalf("stale Use it: %d\n%s", resp.StatusCode, b)
	}
	if got := savedMerge(app); !sameRules(*got, want) {
		t.Fatalf("stale Use it saved %+v", got)
	}
}

// A pick from a page that is out of date saves nothing, even a stricter one,
// and the page shows the rules as they are now.
func TestAnswersStaleVersion(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	old := rulesVersionOn(t, b)
	if resp, _ := pick(t, srv.URL, "small_changes", old, "confirm", "1"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first pick: %d", resp.StatusCode)
	}
	resp, b := pick(t, srv.URL, "people_approve", old)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing was saved: these rules changed") || !pressed(b, "small_changes") ||
		rulesVersionOn(t, b) == old {
		t.Fatalf("stale pick: %d\n%s", resp.StatusCode, b)
	}
	if got, want := savedMerge(app), mustPreset(t, "small_changes"); !sameRules(*got, want) {
		t.Fatalf("stale pick saved %+v", got)
	}
}

func mustPreset(t *testing.T, name string) mergerule.Policy {
	t.Helper()
	p, ok := mergerule.Preset(name)
	if !ok {
		t.Fatal(name)
	}
	return p
}

// A double click (two posts from the same page) saves once, and both
// answers say it's saved.
func TestAnswersDoubleClickSavesOnce(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	v := rulesVersionOn(t, b)
	saves := 0
	before := app.Settings.Version()
	for i := range 2 {
		want := "/r/acme/app/rules?saved=answer#answers"
		if i == 0 {
			want = "/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve#answers"
		}
		resp, _ := pick(t, srv.URL, "people_approve", v)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
			t.Fatalf("click: %d %s", resp.StatusCode, resp.Header.Get("Location"))
		}
		if now := app.Settings.Version(); now != before {
			saves++
			before = now
		}
	}
	if saves != 1 {
		t.Fatalf("saved %d times, want 1", saves)
	}
}

// Rules that match none of the answers show as "Your own rules", and
// leaving them always asks first, listing what is removed.
func TestAnswersOwnRules(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	own := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Tests", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Billing", When: mergerule.Cond{Touches: []string{"billing/**"}}, Then: mergerule.Outcome{Kind: mergerule.People, People: 2}},
		{Name: "Hotfix", When: mergerule.Cond{Labels: []string{"hotfix"}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &own }); err != nil {
		t.Fatal(err)
	}
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if !strings.Contains(b, "Your own rules (4 rules)") || strings.Contains(b, `class="answer on" for=`) || !strings.Contains(b, `<a href="/r/acme/app/rules/customize">Advanced rules</a>`) {
		t.Fatalf("own rules:\n%s", b)
	}
	resp, b := pick(t, srv.URL, "people_approve", rulesVersionOn(t, b))
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, `id="change-preview"`) || !strings.Contains(b, "Removed: ") {
		t.Fatalf("leaving own rules: %d\n%s", resp.StatusCode, b)
	}
	if got := savedMerge(app); !sameRules(*got, own) {
		t.Fatalf("saved without confirming: %+v", got)
	}
}

// With nobody else to approve, an answer that needs a person warns before
// saving, and "Use a reviewer agent for risky files" saves it with a
// reviewer agent on the risky-files and security-alert lines.
func TestAnswersNoApprovers(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	note := htmlText("Only you can approve pull requests here, and agents open theirs under your account, so you can't approve those. Choices that need a person warn you before saving. Pick a reviewer agent, or add a reviewer account.")
	// #2932: the limit is said once, above the answers, never in each.
	if !strings.Contains(b, "Risky files need 1 person other than you.") || !strings.Contains(b, "Every pull request needs 1 person other than you.") ||
		strings.Count(b, note) != 1 || strings.Contains(b, "nobody else can approve here yet") ||
		strings.Index(b, note) > strings.Index(b, `class="answer-list"`) {
		t.Fatalf("no approvers:\n%s", b)
	}
	// The cards and the note agree (#2760): none says nobody at all can
	// give the approval while the note says you can approve.
	if strings.Contains(b, "nobody here can give") {
		t.Fatalf("a card contradicts the note:\n%s", b)
	}
	v := rulesVersionOn(t, b)
	resp, b := pick(t, srv.URL, "small_changes", v)
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, `id="answers-warn"`) || !strings.Contains(b, ">Use a reviewer agent for risky files</button>") ||
		!strings.Contains(b, htmlText("Nothing is saved yet. Only you can approve pull requests here, and agents open theirs under your account, so you can't approve those. A choice that needs a person can never be met. Pick a reviewer agent, or add a reviewer account.")) ||
		!strings.Contains(b, `href="/r/acme/app/agents">Add a reviewer account</a>`) || savedMerge(app) != nil {
		t.Fatalf("warning: %d\n%s", resp.StatusCode, b)
	}
	resp, _ = pick(t, srv.URL, "small_changes", v, "risky", "reviewer", "confirm", "1")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reviewer for risky files: %d", resp.StatusCode)
	}
	got := savedMerge(app)
	if got == nil || got.Rules[1].Then.Kind != mergerule.ReviewerAgent || got.Rules[2].Then.Kind != mergerule.ReviewerAgent {
		t.Fatalf("saved %+v", got)
	}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if !pressed(b, "small_changes") || !strings.Contains(b, "Bigger ones get a reviewer agent. Risky files get a reviewer agent.") {
		t.Fatalf("after:\n%s", b)
	}
}

// #2784: picking the answer already in force still shows the one-person
// warning when risky files need a person nobody can give.
func TestAnswersNoApproversInForce(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	v := rulesVersionOn(t, b)
	if !pressed(b, recommendedAnswer) {
		t.Fatalf("expected %s in force:\n%s", recommendedAnswer, b)
	}
	resp, b := pick(t, srv.URL, recommendedAnswer, v)
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, `id="answers-warn"`) || !strings.Contains(b, ">Use a reviewer agent for risky files</button>") || savedMerge(app) != nil {
		t.Fatalf("in force: %d\n%s", resp.StatusCode, b)
	}
	if resp, _ = pick(t, srv.URL, recommendedAnswer, v, "risky", "reviewer", "confirm", "1"); resp.StatusCode != http.StatusSeeOther || savedMerge(app) == nil {
		t.Fatalf("use a reviewer agent: %d", resp.StatusCode)
	}
	saved := *savedMerge(app)

	// #2859: with risky files on a reviewer agent, the card in force
	// carries that choice (only that card), so pressing it again keeps it:
	// no warning, nothing saved.
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if !pressed(b, recommendedAnswer) || !strings.Contains(b, `value="answer:`+recommendedAnswer+`:reviewer"`) || strings.Count(b, `:reviewer"`) != 1 {
		t.Fatalf("the card in force doesn't carry risky=reviewer, or another card does:\n%s", b)
	}
	v = rulesVersionOn(t, b)
	resp, b = pick(t, srv.URL, recommendedAnswer+":reviewer", v)
	if resp.StatusCode != http.StatusSeeOther || strings.Contains(b, `id="answers-warn"`) || !sameRules(*savedMerge(app), saved) {
		t.Fatalf("pressing the card in force again: %d\n%s", resp.StatusCode, b)
	}
	// Any other suffix is refused, saving nothing.
	if resp, b = pick(t, srv.URL, recommendedAnswer+":person", v); resp.StatusCode == http.StatusSeeOther || !strings.Contains(b, "Choose one of the four answers.") || !sameRules(*savedMerge(app), saved) {
		t.Fatalf("unknown risky choice: %d\n%s", resp.StatusCode, b)
	}
}

// "Only people approve" saved with a reviewer agent for risky files says so:
// the card never claims every pull request still needs a person.
func TestAnswersPeopleRiskyReviewerText(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	v := rulesVersionOn(t, b)
	resp, b := pick(t, srv.URL, "people_approve", v)
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, `id="answers-warn"`) || savedMerge(app) != nil {
		t.Fatalf("warning: %d\n%s", resp.StatusCode, b)
	}
	resp, b = pick(t, srv.URL, "people_approve", v, "risky", "reviewer")
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, `id="change-preview"`) || !strings.Contains(b, "Looser:") || savedMerge(app) != nil {
		t.Fatalf("reviewer for risky files asks first: %d\n%s", resp.StatusCode, b)
	}
	if resp, _ = pick(t, srv.URL, "people_approve", v, "risky", "reviewer", "confirm", "1"); resp.StatusCode != http.StatusSeeOther || savedMerge(app) == nil {
		t.Fatalf("use it: %d", resp.StatusCode)
	}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	want := "Every pull request needs 1 person other than you, except risky files and open security alerts, which get a reviewer agent."
	if !pressed(b, "people_approve") || !strings.Contains(b, want) {
		t.Fatalf("after, no approvers:\n%s", b)
	}
	want = "A person approves every pull request, except risky files and open security alerts, which get a reviewer agent."
	if got := answerText("people_approve", true, true, false); got != want {
		t.Fatalf("with approvers: %q", got)
	}
}

// With "Mergepace merges" off, no answer promises that Mergepace merges.
func TestAnswersMergingOff(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	off := false
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MergepaceMerges = &off }); err != nil {
		t.Fatal(err)
	}
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if !strings.Contains(b, "then an agent merges it.") || strings.Contains(b, "Mergepace merges it") || strings.Contains(b, "Fastest") {
		t.Fatalf("merging off:\n%s", b)
	}
}

// People without admin access see the choices but can't pick one, and are
// told who can; the server checks admin access again on the pick.
func TestAnswersReadOnly(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	_, b := get(t, c, srv.URL+"/r/acme/app/rules/merge")
	if !strings.Contains(b, `<fieldset class="answer-list" disabled>`) || strings.Contains(b, `hx-trigger="change" hx-target="#change-merge"`) ||
		!strings.Contains(b, "Only the repository&#39;s admins can change who may merge. Ask one of them.") {
		t.Fatalf("read-only:\n%s", b)
	}
	resp, _ := sendMerge(t, c, srv.URL, url.Values{"action": {"answer:people_approve"}, "v": {rulesVersionOn(t, b)}})
	if resp.StatusCode != http.StatusForbidden || savedMerge(app) != nil {
		t.Fatalf("pick without admin: %d", resp.StatusCode)
	}
}

// Without repository settings the rules come from the server's
// .mergepace.yml: shown, marked, and read-only.
func TestAnswersFromFile(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.Settings = nil
	mountApp(t, srv, app)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if !strings.Contains(b, "These rules come from the server&#39;s .mergepace.yml") || !pressed(b, "only_docs") ||
		!strings.Contains(b, `<fieldset class="answer-list" disabled>`) || strings.Contains(b, "Nobody has saved rules") {
		t.Fatalf("from file:\n%s", b)
	}
}

// An answer that isn't one of the four is refused.
func TestAnswersUnknown(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	if resp, _ := pick(t, srv.URL, "agents_green", "x"); resp.StatusCode != http.StatusUnprocessableEntity || savedMerge(app) != nil {
		t.Fatalf("unknown answer: %d", resp.StatusCode)
	}
}

func TestAnswerOf(t *testing.T) {
	t.Parallel()

	for _, n := range answerNames {
		if got, rr := answerOf(mustPreset(t, n)); got != n || rr {
			t.Errorf("%s read back as %q %v", n, got, rr)
		}
		p, _ := answerPolicy(n, mergerule.Default(), nil, true)
		if got, rr := answerOf(p); got != n || !rr {
			t.Errorf("%s with a reviewer for risky files read back as %q %v", n, got, rr)
		}
	}
	if got, _ := answerOf(mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}); got != "" {
		t.Errorf("no tests line read back as %q", got)
	}
}

// With a server brake set and nothing saved, pressing the server's answer
// still saves nothing: the brake the server fills in isn't a change.
func TestAnswersServerDefaultWithServerBrake(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.Settings.Base.Merge.MaxPerHour = 5
	app.Config.Merge.MaxPerHour = 5
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if !pressed(b, "only_docs") {
		t.Fatalf("server default not pressed:\n%s", b)
	}
	resp, _ := pick(t, srv.URL, "only_docs", rulesVersionOn(t, b))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=answer&unchanged=1#answers" {
		t.Fatalf("pressing the default: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := savedMerge(app); got != nil {
		t.Fatalf("pressing the server default saved rules: %+v", got)
	}
}

// A pick never copies the server's brake into the repository's rules: an
// unset brake stays unset, so a later stricter server brake applies. The
// repository's own saved brake is kept.
func TestAnswersKeepServerBrake(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.Settings.Base.Merge.MaxPerHour = 10
	app.Config.Merge.MaxPerHour = 10
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if resp, _ := pick(t, srv.URL, "small_changes", rulesVersionOn(t, b), "confirm", "1"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("small_changes: %d", resp.StatusCode)
	}
	if got := savedMerge(app); got == nil || got.MaxPerHour != 0 {
		t.Fatalf("small_changes saved the server's brake: %+v", got)
	}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if resp, _ := pick(t, srv.URL, "people_approve", rulesVersionOn(t, b)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("people_approve: %d", resp.StatusCode)
	}
	if got := savedMerge(app); got == nil || got.MaxPerHour != 0 || !sameRules(*got, mustPreset(t, "people_approve")) {
		t.Fatalf("people_approve saved %+v", got)
	}
	app.Settings.Base.Merge.MaxPerHour = 2
	if got := app.Settings.Config("acme/app").Merge.MaxPerHour; got != 2 {
		t.Fatalf("server tightened its brake to 2, repository allows %d an hour", got)
	}

	// The repository's own brake stays as saved.
	setBrake(t, app, 3, mergerule.StopUntilPerson)
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	if resp, _ := pick(t, srv.URL, "only_docs", rulesVersionOn(t, b), "confirm", "1"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("only_docs: %d", resp.StatusCode)
	}
	if got := savedMerge(app); got == nil || got.MaxPerHour != 3 || got.StopAfterBreak != mergerule.StopUntilPerson {
		t.Fatalf("own brake not kept: %+v", got)
	}
}

// sendMergeHX posts the rules form as htmx does.
func sendMergeHX(t *testing.T, c *http.Client, site string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/settings/merge", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// answersCard is Change who may merge's #change-merge, the part htmx swaps
// in after a pick.
func answersCard(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="change-merge"`)
	if i < 0 {
		t.Fatalf("no answers card:\n%s", page)
	}
	return page[i:]
}

// With script, a pick that fails answers 200 (htmx drops 4xx and 5xx) with
// the problem inside #change-merge, the part htmx swaps in.
func TestAnswersProblemWithScript(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	_, b := get(t, c, srv.URL+"/r/acme/app/rules/merge")
	v := rulesVersionOn(t, b)

	resp, b := sendMergeHX(t, c, srv.URL, url.Values{"action": {"answer:agents_green"}, "v": {v}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(answersCard(t, b), "Choose one of the four answers.") || savedMerge(app) != nil {
		t.Fatalf("unknown answer: %d\n%s", resp.StatusCode, b)
	}

	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	resp, b = sendMergeHX(t, c, srv.URL, url.Values{"action": {"answer:people_approve"}, "v": {v}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(answersCard(t, b), "Only the repository&#39;s admins can change its merge rules.") || savedMerge(app) != nil {
		t.Fatalf("without admin: %d\n%s", resp.StatusCode, b)
	}
	// Without script it's still a 403 with the problem on the page.
	if resp, b := sendMerge(t, c, srv.URL, url.Values{"action": {"answer:people_approve"}, "v": {v}}); resp.StatusCode != http.StatusForbidden ||
		!strings.Contains(b, "Only the repository&#39;s admins can change its merge rules.") {
		t.Fatalf("without admin, no script: %d", resp.StatusCode)
	}
}

// With the repository's ID readable (as in production) and nothing saved,
// a pick that saves nothing writes no settings: pressing the server's
// answer, a stale version, the "Looser:" question shown first, and a
// second click on what is already in force.
func TestAnswersSaveNothingWithID(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.Settings.CurrentID = func(context.Context, string) (string, string) { return "github.com", "42" }
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	v := rulesVersionOn(t, b)
	before := app.Settings.Version()
	nothing := func(what string) {
		t.Helper()
		if _, ok := app.Settings.Get("acme/app"); ok || app.Settings.Version() != before {
			t.Fatalf("%s wrote settings", what)
		}
	}
	if resp, _ := pick(t, srv.URL, "only_docs", v); resp.Header.Get("Location") != "/r/acme/app/rules?saved=answer&unchanged=1#answers" {
		t.Fatalf("server's answer: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	nothing("pressing the server's answer")
	if resp, _ := pick(t, srv.URL, "people_approve", "0"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale: %d", resp.StatusCode)
	}
	nothing("a stale pick")
	if resp, b := pick(t, srv.URL, "tests_pass", v); resp.StatusCode != http.StatusOK || !strings.Contains(b, "Looser:") {
		t.Fatalf("looser: %d\n%s", resp.StatusCode, b)
	}
	nothing("the Looser: question")

	// A real pick saves, with the ID; a second click writes nothing more.
	if resp, _ := pick(t, srv.URL, "people_approve", v); resp.Header.Get("Location") != "/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve#answers" {
		t.Fatalf("pick: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok || st.RepoID != "42" || st.Merge == nil {
		t.Fatalf("saved %+v, %v", st, ok)
	}
	before = app.Settings.Version()
	if resp, _ := pick(t, srv.URL, "people_approve", v); resp.Header.Get("Location") != "/r/acme/app/rules?saved=answer#answers" {
		t.Fatalf("second click: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if app.Settings.Version() != before {
		t.Fatal("a second click wrote settings")
	}
}

// #1228: one name for each thing: the answers' titles are the presets'
// own (answerTitles is mergerule.PresetTitles), so Start from and the
// answers can't differ. #1296: what can still go wrong is an answer with
// no preset title (a name missing from PresetTitles), which would show a
// card with no name, or two answers with the same name.
func TestPresetTitlesMatchAnswers(t *testing.T) {
	t.Parallel()

	seen := map[string]string{}
	for _, n := range answerNames {
		title := strings.TrimSpace(answerTitles[n])
		if title == "" {
			t.Errorf("answer %s has no title", n)
			continue
		}
		if other, ok := seen[title]; ok {
			t.Errorf("answers %s and %s are both called %q", other, n, title)
		}
		seen[title] = n
	}
}
