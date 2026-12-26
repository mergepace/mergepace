package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

var (
	pageInput    = regexp.MustCompile(`<input\b([^>]*)>`)
	pageSelect   = regexp.MustCompile(`(?s)<select\b([^>]*)>(.*?)</select>`)
	pageTextarea = regexp.MustCompile(`(?s)<textarea\b([^>]*)>(.*?)</textarea>`)
	pageAttr     = regexp.MustCompile(`([a-z][a-z-]*)(?:="([^"]*)")?`)
	pageSelected = regexp.MustCompile(`<option value="([^"]*)"\s*selected`)
	pageFirstOpt = regexp.MustCompile(`<option value="([^"]*)"`)
)

// pageForm is what pressing a button of the Rules page's #rules-form sends
// as the page in body shows it: the fields inside the form and those that
// join it by their form attribute (the hand-out settings), as a browser
// collects them (no unchecked boxes, no disabled fields).
func pageForm(t *testing.T, body string) url.Values {
	t.Helper()
	start := strings.Index(body, `id="rules-form"`)
	if start < 0 {
		t.Fatalf("no rules form:\n%s", body)
	}
	end := start + strings.Index(body[start:], "</form>")
	in := func(loc []int, attrs map[string]string) bool {
		return attrs["form"] == "rules-form" || (loc[0] > start && loc[0] < end)
	}
	attrsOf := func(s string) map[string]string {
		m := map[string]string{}
		for _, a := range pageAttr.FindAllStringSubmatch(s, -1) {
			m[a[1]] = html.UnescapeString(a[2])
		}
		return m
	}
	v := url.Values{}
	for _, loc := range pageInput.FindAllStringSubmatchIndex(body, -1) {
		a := attrsOf(body[loc[2]:loc[3]])
		if a["name"] == "" || !in(loc, a) {
			continue
		}
		if _, off := a["disabled"]; off {
			continue
		}
		if a["type"] == "checkbox" || a["type"] == "radio" {
			if _, on := a["checked"]; !on {
				continue
			}
		}
		v.Add(a["name"], a["value"])
	}
	for _, loc := range pageSelect.FindAllStringSubmatchIndex(body, -1) {
		a := attrsOf(body[loc[2]:loc[3]])
		if a["name"] == "" || !in(loc, a) {
			continue
		}
		opts := body[loc[4]:loc[5]]
		if m := pageSelected.FindStringSubmatch(opts); m != nil {
			v.Add(a["name"], html.UnescapeString(m[1]))
		} else if m := pageFirstOpt.FindStringSubmatch(opts); m != nil {
			v.Add(a["name"], html.UnescapeString(m[1]))
		}
	}
	for _, loc := range pageTextarea.FindAllStringSubmatchIndex(body, -1) {
		a := attrsOf(body[loc[2]:loc[3]])
		if a["name"] == "" || !in(loc, a) {
			continue
		}
		v.Add(a["name"], html.UnescapeString(body[loc[4]:loc[5]]))
	}
	return v
}

// sendLines adds the rule lines in force to v, as a post that still sends
// them would: the Rules page sends none (Customize is the one editor for
// lines, #3225). The test then changes one of them.
func sendLines(t *testing.T, app *Server, v url.Values) {
	t.Helper()
	p := app.Settings.Base.Merge
	if st, ok := app.Settings.Get("acme/app"); ok {
		p = st.Apply(app.Settings.Base).Merge
	}
	for k, vs := range rulesLines(p) {
		v[k] = vs
	}
	// As the grid did: a count box always holds a number (1 when unset).
	for k := range rulesLines(p) {
		if pre, ok := strings.CutSuffix(k, "then"); ok {
			for _, n := range []string{"people", "reviewers"} {
				if v.Get(pre+n) == "" {
					v.Set(pre+n, "1")
				}
			}
		}
	}
}

// openRules reads the Rules page and what its Save would send.
func openRules(t *testing.T, c *http.Client, site string) url.Values {
	t.Helper()
	code, body := get(t, c, site+"/r/acme/app/rules?open=more")
	if code != http.StatusOK {
		t.Fatalf("rules page: %d", code)
	}
	v := pageForm(t, body)
	v.Set("repo", "acme/app")
	v.Set("action", saveAllAction)
	return v
}

// confirmIn is the "Use it" of the Save/Discard bar in body: the confirm
// value and the action it sends, or ok false.
func confirmIn(body string) (confirm, action string, ok bool) {
	i := strings.Index(body, `id="save-bar"`)
	if i < 0 {
		return "", "", false
	}
	m := regexp.MustCompile(`name="confirm" value="([^"]*)">\s*<button type="submit" form="rules-form" formaction="/r/acme/app/settings" name="action" value="([^"]*)"`).FindStringSubmatch(body[i:])
	if m == nil {
		return "", "", false
	}
	return html.UnescapeString(m[1]), m[2], true
}

// rulesFormButtons are the submit buttons of #rules-form in body, in page
// order: those inside it and those that join it by their form attribute.
func rulesFormButtons(body string) []string {
	start := strings.Index(body, `id="rules-form"`)
	end := start + strings.Index(body[start:], "</form>")
	var out []string
	for _, loc := range regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindAllStringIndex(body, -1) {
		b := body[loc[0]:loc[1]]
		if strings.Contains(b, `form="rules-form"`) || (loc[0] > start && loc[0] < end) {
			out = append(out, b)
		}
	}
	return out
}

// The Rules page has one Save/Discard bar, at the bottom; both parts'
// fields belong to the one form it saves, and Discard reloads the page.
func TestRulesPageOneSaveBar(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	if n := strings.Count(body, `value="save_all" class="secondary">Save</button>`); n != 1 {
		t.Fatalf("%d Save buttons for the whole page, want 1:\n%s", n, body)
	}
	// Enter in any field presses the same Save: the form's first submit
	// button in the page (its default) is an off-screen one with the same
	// action, not a "Start from" choice or "Show all". Off-screen, not
	// hidden: a hidden default button may not answer Enter.
	if first := rulesFormButtons(body)[0]; !strings.Contains(first, `value="save_all"`) || !strings.Contains(first, `class="sr-only"`) || strings.Contains(first, " hidden") {
		t.Errorf("the rule lines' first button is %s, want the off-screen Save", first)
	}
	for _, old := range []string{">Save rules<", `value="save">Save</button>`, `<form class="card settings"`} {
		if strings.Contains(body, old) {
			t.Errorf("still there: %s", old)
		}
	}
	bar := strings.Index(body, `id="save-bar"`)
	if bar < strings.Index(body, `id="handout"`) || bar < strings.Index(body, `id="rules-form"`) {
		t.Error("the Save/Discard bar isn't at the bottom")
	}
	for _, want := range []string{`<a class="button secondary" href="/r/acme/app/rules">Discard</a>`,
		`<option value="agent-ready" selected>agent-ready (not on the repository yet)</option>`,
		`<input type="hidden" form="rules-form" name="hv" value="`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
}

// customRules saves rules and hand-out settings of the repository's own,
// so both parts' "Use the defaults" show.
func customRules(t *testing.T, app *Server) {
	t.Helper()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		p, _ := mergerule.Preset("people_approve")
		st.Merge, st.ClaimMinutes = &p, 30
	}); err != nil {
		t.Fatal(err)
	}
}

// ---- Saves of the settings levels hold (#2810) ----
