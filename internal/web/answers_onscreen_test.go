package web

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// focusMark is what app.js brings on screen (mpAsk): the question, the
// problem or the one-time secret a form is answered with. A form that posts
// as a whole page is answered with a page the browser shows from its top,
// so without the mark an answer further down looks like nothing happened.
const focusMark = ` tabindex="-1" data-focus`

func TestWholePageAnswersAskForTheFocus(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Mode = settings.ModeWatch }); err != nil {
		t.Fatal(err)
	}
	// Asked, and refused, in the panel Who merges on Merging.
	_, _, b := postAgentsForm(t, c, srv.URL, "/r/acme/app/mode", "", url.Values{"mode": {settings.ModeFull}})
	has(t, b, `aria-labelledby="panel-looser-title"`+focusMark)
	_, _, b = postAgentsForm(t, c, srv.URL, "/r/acme/app/mode", "", url.Values{"mode": {"turbo"}})
	has(t, panelOf(b), `<div id="panel-problem"`+focusMark+` class="ui-notice bad" role="alert"><p>Pick `)

	srv, _, _, c, _, _ = webhookSite(t)
	const add = "/r/acme/app/agents/launcher-new"
	_, _, b = postAgentsForm(t, c, srv.URL, add, "", url.Values{"kind": {"hook"}, "url": {""}})
	has(t, b, `id="launcher-hook-error"`+focusMark)
	_, _, b = postAgentsForm(t, c, srv.URL, add, "", url.Values{"kind": {"hook"}, "url": {"https://agents.example.com/start"}})
	has(t, b, `id="made-secret"`+focusMark)
}

// threeRules are the tests line and two rules of its own kinds.
func threeRules() mergerule.Policy {
	return mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Big", When: mergerule.Cond{MaxLines: 250, MaxFiles: 12}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}},
		{Name: "Docs", When: mergerule.Cond{OnlyIn: []string{"docs/**"}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
}

// A button on one rule is answered at that rule, not at the top of a long
// page; an edit redraws the page in place, so nothing takes the focus.
func TestCustomizeAnswersAtTheRulePressed(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	saveLines(t, app, threeRules())
	c := noFollow()
	fields := customizeFields(t, customizePage(t, c, srv.URL))
	for action, line := range map[string]string{
		"add:labels":   "4", // the new one
		"up:3":         "2", // where it went
		"down:2":       "3",
		"move:3:2":     "2",
		"cond:3:size":  "",
		"cond:3:lines": "3",
		"drop:2:files": "2",
		"remove:2":     "2", // the one after it
		"remove:3":     "2", // the last one: the one before it
	} {
		_, b := postCustomize(t, c, srv.URL, fields, action)
		if line == "" {
			continue // not a condition: nothing was pressed
		}
		if n := strings.Count(b, "data-focus"); n != 1 || !strings.Contains(b, `id="line-`+line+`"`+focusMark) {
			t.Errorf("%s: %d parts ask for the focus, want only rule %s", action, n, line)
		}
	}
	_, b := postCustomize(t, c, srv.URL, fields, "preview")
	lacks(t, b, "data-focus")
	_, b = postCustomize(t, c, srv.URL, fields, "cancel")
	has(t, b, `id="before-save"`+focusMark)

	// A new rule's empty picker is the hint: only Save calls it a problem.
	_, b = postCustomize(t, c, srv.URL, fields, "add:labels")
	lacks(t, b, "customize-problem")
	_, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	has(t, b, `id="customize-problem"`+focusMark, "Line 4: pick at least one label", `<span class="hint">4.</span>`)
}

// What is marked hidden is hidden whatever its class draws it as, and a
// link drawn as a button stands in line with the buttons beside it.
func TestHiddenAndButtonLineCSS(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(css), "[hidden] { display: none !important; }", "a.button.ui-act, .ui-act, .ui-act button { margin: 0; }")
}
