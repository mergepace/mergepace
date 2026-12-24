package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// pickSite is acme/app's Rules page, where the accounts in approvers can
// approve pull requests.
func pickSite(t *testing.T, approvers ...string) (*httptest.Server, *Server) {
	t.Helper()
	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return approvers, nil }
	return srv, app
}

// levelFields is what Rules sends when level name is picked on page.
func levelFields(t *testing.T, page, name string) url.Values {
	t.Helper()
	top := rulesTopPart(t, page)
	has(t, top, `<input type="hidden" name="page" value="rules">`)
	return url.Values{"page": {rulesLevelPage}, "action": {"answer:" + name}, "v": {rulesVersionOn(t, top)}}
}

// pickLevel picks level name on Rules as the page's script does.
func pickLevel(t *testing.T, site, name string) (*http.Response, string) {
	t.Helper()
	_, page := get(t, noFollow(), site+"/r/acme/app/rules")
	return hxRulesPost(t, noFollow(), site, "/r/acme/app/settings/merge", levelFields(t, page, name))
}

// useIt presses Use it on ask, the question a pick was answered with.
func useIt(t *testing.T, site, ask string) string {
	t.Helper()
	for _, f := range formsOf("the question", ask) {
		if f.label != "Use it" {
			continue
		}
		if !f.hx || f.target != rulesBodyID || f.action != "/r/acme/app/settings/merge" {
			t.Fatalf("Use it: %+v", f)
		}
		_, b := hxRulesPost(t, noFollow(), site, f.action, f.fields)
		return b
	}
	t.Fatalf("no Use it:\n%s", ask)
	return ""
}

// asked fails unless a pick was answered with the question alone, for its
// place under the choice.
func asked(t *testing.T, resp *http.Response, ask string) {
	t.Helper()
	if !isPartialAnswer(resp, ask, "<") || strings.Contains(ask, "rules-gates") || resp.Header.Get("HX-Retarget") != "#level-ask" || resp.Header.Get("HX-Reswap") != "innerHTML" {
		t.Fatalf("not the question alone: %d %v\n%s", resp.StatusCode, resp.Header, ask)
	}
}

// A level that lets more through is asked about under the choice, in the
// page's own names. Nothing is saved until Use it, which saves and stays on
// Rules, with the rest of the page as it was; a stricter one saves at once.
func TestRulesPickAsksUnderTheChoice(t *testing.T) {
	t.Parallel()

	srv, app := pickSite(t, "octo", "ann")
	resp, ask := pickLevel(t, srv.URL, "tests_pass")
	asked(t, resp, ask)
	inOrder(t, ask, "Fast instead of Careful?", "Everything merges once tests pass. Risky files wait for a person. Nothing is saved yet.",
		"Looser:", ">Use it</button>", ">Keep Careful</a>", "Your open pull requests: 1 could merge, 0 would wait.")
	lacks(t, ask, "Only you can approve", "Agents merge when", "Back to Rules")
	if savedMerge(app) != nil {
		t.Fatal("saved before Use it")
	}
	body := useIt(t, srv.URL, ask)
	has(t, body, "Saved: Careful → Fast", `value="answer:tests_pass" checked>`, "What happens to each change with “Fast”")
	lacks(t, body, `id="customize-fold" open`, "Fast instead of")
	if got := savedMerge(app); got == nil || !sameRules(*got, mustPreset(t, "tests_pass")) {
		t.Fatalf("saved %+v", got)
	}
	_, body = pickLevel(t, srv.URL, "small_changes")
	has(t, body, `<div id="rules-body"`, "Saved: Fast → Balanced", `value="answer:small_changes" checked>`)
}

// Without script the same question stands on the Rules page itself.
func TestRulesPickWithoutScript(t *testing.T) {
	t.Parallel()

	srv, app := pickSite(t, "octo", "ann")
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	f := levelFields(t, page, "tests_pass")
	resp, b := sendMerge(t, noFollow(), srv.URL, f)
	if resp.StatusCode != http.StatusOK || savedMerge(app) != nil {
		t.Fatalf("pick: %d saved %v", resp.StatusCode, savedMerge(app))
	}
	inOrder(t, rulesTopPart(t, b), "<h1", `id="rules-level"`, `value="answer:tests_pass" checked>`, "Fast instead of Careful?", ">Use it</button>", "What happens to each change with “Careful”")
	lacks(t, b, `id="customize-fold" open`)

	// Use this on the level in force saves nothing and says so.
	f.Set("action", "answer:only_docs")
	resp, _ = sendMerge(t, noFollow(), srv.URL, f)
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/r/acme/app/rules?saved=answer&unchanged=1#saved-line" {
		t.Fatalf("the level in force: %d %s", resp.StatusCode, loc)
	}
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules?saved=answer&unchanged=1")
	has(t, rulesTopPart(t, b), "Nothing changed. This was already the choice.")
	if savedMerge(app) != nil {
		t.Fatalf("the level in force saved %+v", savedMerge(app))
	}
}

// Someone alone gets one question, not a warning first: it says a reviewer
// agent reads risky files, because nobody else can approve, and how to have a
// person read them. The levels after it keep that reader.
func TestRulesPickAlone(t *testing.T) {
	t.Parallel()

	srv, app := pickSite(t, "octo")
	riskyTo := func() string {
		t.Helper()
		p := savedMerge(app)
		if p == nil {
			t.Fatal("nothing saved")
		}
		return p.Rules[1].Then.Kind
	}
	resp, ask := pickLevel(t, srv.URL, "small_changes")
	asked(t, resp, ask)
	inOrder(t, ask, "Balanced instead of Careful?", "Risky files get a reviewer agent.", "Looser:", ">Use it</button>",
		htmlText(noApproversSentence), `href="/r/acme/app/agents">Add a reviewer account</a>`)
	has(t, useIt(t, srv.URL, ask), "Saved: Careful → Balanced", "Risky files: they get a reviewer agent.")
	if got := riskyTo(); got != mergerule.ReviewerAgent {
		t.Fatalf("risky files go to %q", got)
	}

	resp, ask = pickLevel(t, srv.URL, "tests_pass")
	asked(t, resp, ask)
	has(t, ask, "Fast instead of Balanced?", "Risky files get a reviewer agent.")
	lacks(t, ask, htmlText(noApproversSentence), "was 1 person")

	useIt(t, srv.URL, ask)
	_, body := pickLevel(t, srv.URL, "small_changes")
	has(t, body, "Saved: Fast → Balanced")
	if got := riskyTo(); got != mergerule.ReviewerAgent {
		t.Fatalf("after two more picks risky files go to %q", got)
	}
}

// A level the levels above don't allow, and one picked on a page that is out
// of date, save nothing: the page comes back with the level in force picked,
// and says why under it.
func TestRulesPickRefusedInPlace(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	docs, _ := mergerule.Preset("only_docs")
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: docs, Lock: levels.Stricter})
	app.LevelsChanged()
	before := len(fl.savesMade())
	resp, b := pickLevel(t, srv.URL, "tests_pass")
	if !isPartialAnswer(resp, b, `<div id="rules-body"`) || len(fl.savesMade()) != before {
		t.Fatalf("refused: %d, %d saves\n%s", resp.StatusCode, len(fl.savesMade())-before, b)
	}
	inOrder(t, rulesTopPart(t, b), `value="answer:only_docs" checked>`, focusMark,
		htmlText("These rules can't be saved: organization acme lets its projects and repositories only make the merge rules stricter."),
		htmlText("or ask an admin of organization acme to change the organization's rules."))

	site, app2 := pickSite(t, "octo", "ann")
	_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules")
	f := levelFields(t, page, "tests_pass")
	_, ask := pickLevel(t, site.URL, "small_changes")
	useIt(t, site.URL, ask)
	resp, b = hxRulesPost(t, noFollow(), site.URL, "/r/acme/app/settings/merge", f)
	if !isPartialAnswer(resp, b, `<div id="rules-body"`) {
		t.Fatalf("out of date: %d\n%s", resp.StatusCode, b)
	}
	has(t, rulesTopPart(t, b), "Nothing was saved: these rules changed since you opened the page.", focusMark, `value="answer:small_changes" checked>`)
	if v := rulesVersionOn(t, rulesTopPart(t, b)); v == f.Get("v") || !sameRules(*savedMerge(app2), mustPreset(t, "small_changes")) {
		t.Fatalf("version %q, saved %+v", v, savedMerge(app2))
	}
	if resp, b = sendMerge(t, noFollow(), site.URL, f); resp.StatusCode != http.StatusConflict || !strings.Contains(rulesTopPart(t, b), "Nothing was saved") {
		t.Fatalf("out of date, without script: %d", resp.StatusCode)
	}
}

// Every page calls a level by the one name Rules gives it.
func TestLevelsHaveOneName(t *testing.T) {
	t.Parallel()

	srv, _ := pickSite(t, "octo", "ann")
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
	inOrder(t, b, "Only people approve", "✓ Careful", "Another agent reviews each pull request", "Balanced", "Changes up to 300 lines", "Fast", "Everything merges once tests pass.")
	lacks(t, b, "A reviewer agent checks", "Agents merge small changes", "Agents merge when tests pass")
	if got := undoValueText(levels.Def{}, mustPreset(t, "small_changes")); got != "Balanced" {
		t.Errorf("the saved line calls it %q", got)
	}
}
