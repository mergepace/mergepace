package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// ---- Rules: one choice, the gates picture, what agents should know, stuck
// work and the Customize fold (docs/design/app, Screens › Rules; #195) ----

// rulesTopPart is the page before the Customize fold.
func rulesTopPart(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="customize-fold"`)
	if i < 0 {
		t.Fatalf("the Rules page has no Customize fold:\n%s", page)
	}
	return page[:i]
}

// The page asks one question with three choice cards, the level in force
// picked; picking one posts the one pick every answer takes.
func TestRulesOneChoice(t *testing.T) {
	t.Parallel()
	srv, _, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	top := rulesTopPart(t, b)
	has(t, top,
		"One question: how careful should Mergepace be before a change joins main?",
		`<form method="post" action="/r/acme/app/settings/merge" hx-post="/r/acme/app/settings/merge" hx-target="#rules-body" hx-swap="outerHTML" hx-sync="#rules-body:replace" id="rules-level" class="rules-level" data-autosubmit>`,
		`role="radiogroup" aria-label="How careful"`,
		`name="action" value="answer:only_docs" checked>`, `<span class="choice-title">Careful</span>`,
		`name="action" value="answer:small_changes">`, `<span class="choice-title">Balanced</span>`,
		`name="action" value="answer:tests_pass">`, `<span class="choice-title">Fast</span>`,
		`<noscript><button type="submit" class="secondary">Use this</button></noscript>`)
	if v := rulesVersionOn(t, top); !strings.Contains(top, `name="v" value="`+v+`"`) {
		t.Errorf("the choice doesn't send the rules' version")
	}
	if form := top[strings.Index(top, `id="rules-level"`):]; strings.Contains(form[:strings.Index(form, "</form>")], " disabled>") {
		t.Errorf("an admin can't pick:\n%s", top)
	}
}

// The gates picture follows the choice in force.
func TestRulesGatesFollowTheChoice(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	top := rulesTopPart(t, b)
	has(t, top, `What happens to each change with “Careful”`, `<ol class="mp-gates" aria-label="What happens to each change">`,
		"Tests pass", "Reviewer reads it", "A reviewer agent reads every change. Docs merge on their own. Risky files: they wait for a person.",
		"Up to date with main", "Re-tested on the newest main.", "One at a time", "at most 30 an hour", `<li class="mp-gate-end">main</li>`)

	p, _ := mergerule.Preset("tests_pass")
	p.Preset = "tests_pass"
	p.FreshBase = mergerule.FreshBaseOff()
	saveLines(t, app, p)
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	top = rulesTopPart(t, b)
	has(t, top, `What happens to each change with “Fast”`, `name="action" value="answer:tests_pass" checked>`,
		"Only risky files: they wait for a person.", `<li class="mp-gate off">`, "Skipped: merges without waiting for the newest main.")
}

// Rules none of the three choices are show no card picked, say what is in
// force, and keep every choice one pick away on Change who may merge.
func TestRulesOwnRulesPickNone(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	p, _ := mergerule.Preset("people_approve")
	p.Preset = "people_approve"
	saveLines(t, app, p)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	top := rulesTopPart(t, b)
	if strings.Contains(top, `" checked>`) {
		t.Errorf("a card is picked for rules none of them are:\n%s", top)
	}
	has(t, top, "Now: Only people approve.", `href="/r/acme/app/rules/merge"`, "A person approves every change.")
}

// A looser pick from the top still asks first ("Looser:", nothing saved);
// a stricter one saves at once and the page says so.
func TestRulesPickKeepsLooser(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	v := rulesVersionOn(t, rulesTopPart(t, b))
	resp, b := sendMerge(t, noFollow(), srv.URL, url.Values{"action": {"answer:tests_pass"}, "v": {v}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, "Looser:") || !strings.Contains(b, "Nothing is saved yet.") || savedMerge(app) != nil {
		t.Fatalf("looser pick from Rules: %d saved=%v\n%s", resp.StatusCode, savedMerge(app), b)
	}
	resp, _ = sendMerge(t, noFollow(), srv.URL, url.Values{"action": {"answer:people_approve"}, "v": {v}})
	if resp.StatusCode != http.StatusSeeOther || savedMerge(app) == nil {
		t.Fatalf("stricter pick: %d", resp.StatusCode)
	}
	_, b = get(t, noFollow(), srv.URL+resp.Header.Get("Location"))
	top := rulesTopPart(t, b)
	// The saved line (with Undo where the save can be undone) sits above
	// the choice, not inside the closed fold.
	has(t, top, `id="saved-line"`, "Saved: Careful → Only people approve")
}

// People without admin access see the choice in force and can't pick.
func TestRulesChoiceReadOnly(t *testing.T) {
	t.Parallel()
	srv, _, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	_, b := get(t, c, srv.URL+"/r/acme/app/rules")
	top := rulesTopPart(t, b)
	has(t, top, `name="action" value="answer:only_docs" checked disabled>`, `name="action" value="answer:tests_pass" disabled>`)
	if strings.Contains(top, "<noscript><button") {
		t.Errorf("a person who can't pick gets a Use this button:\n%s", top)
	}
}

// A repository's When work gets stuck shows the recovery choice in force and
// who works it out; the page saves nothing for it (the organization's Rules
// does, TestRulesWhenWorkGetsStuck).
func TestRepoRulesWhenWorkGetsStuck(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	top := rulesTopPart(t, b)
	has(t, top, `id="stuck-work"`, "When work gets stuck", `id="stuck-tell"`, "Tell me", "Fix what&#39;s safe, then tell me", `id="stuck-off"`,
		"Worked out by: rules only.")
	if on := strings.Count(top[strings.Index(top, `id="stuck-work"`):], ">On</span>"); on != 1 || !strings.Contains(top, `id="stuck-tell"`) {
		t.Errorf("When work gets stuck marks %d choices On, want Tell me alone", on)
	}
	if formDisabled(top[strings.Index(top, `id="stuck-work"`):]) {
		t.Error("When work gets stuck draws disabled controls; it shows the choice in force")
	}

	srv, app, _ = mergeSite(t)
	app.Settings.Base.Recovery.Mode = "fix" // before the site's first load
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	top = rulesTopPart(t, b)
	fix := top[strings.Index(top, `id="stuck-fix"`):]
	if !strings.Contains(fix[:strings.Index(fix, "</li>")], ">On</span>") {
		t.Errorf("Fix what's safe isn't marked On:\n%s", top)
	}
}

// Every page and action Rules, Customize, Decisions, Security and the merge
// settings had keeps a way in from Rules: in the Customize fold, closed on
// a plain load and open after a save.
func TestRulesEveryActionHasAHome(t *testing.T) {
	t.Parallel()
	srv, _, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	i := strings.Index(b, `id="customize-fold"`)
	if i < 0 {
		t.Fatal("no Customize fold")
	}
	fold := b[i:]
	has(t, b, `<details class="ui-fold rules-customize" id="customize-fold">`,
		`<a href="/r/acme/app/knowledge"`, // what agents should know, on a page of its own
		"<summary>Customize: per-folder rules, required checks, security, loaded rules</summary>")
	has(t, fold,
		`href="/r/acme/app/rules/customize"`, // per-folder rules, each line
		`href="/r/acme/app/rules/merge"`,     // every choice of who may merge
		`href="/r/acme/app/rules/loaded"`,    // the rules file Mergepace loaded
		`href="/r/acme/app/security"`,        // security findings (admins)
		`id="rules-form"`, `id="mode"`, `id="answers"`, `id="more-settings"`)
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules?open=pace")
	has(t, b, `<details class="ui-fold rules-customize" id="customize-fold" open>`)
}
