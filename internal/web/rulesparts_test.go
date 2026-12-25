package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// #6056: (Trusted CI statuses, the fourth, is tested with its own fixtures in rules_ci_test.go.) The Rules page's folds with a form of their own start closed
// without their contents, and fill when opened.

// rulesPartInside is what each lazy fold holds once it is drawn.
var rulesPartInside = map[string]string{
	"agent-rules": `<section id="agent-rules"`,
	"no-tests":    `id="no-tests-list"`,
	"tasks":       `id="source-github"`,
}

func rulesFoldGet(t *testing.T, site, part string, hx bool) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, site+"/r/acme/app/rules/fold?part="+part, nil)
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestRulesClosedFoldsCarryNoContents(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	_, closed := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	for part, inside := range rulesPartInside {
		if !strings.Contains(closed, `hx-get="/r/acme/app/rules/fold?part=`+part+`"`) {
			t.Errorf("%s: the closed page has no placeholder that fills it", part)
		}
		if strings.Contains(closed, inside) {
			t.Errorf("%s: the closed page draws its contents (%s)", part, inside)
		}
	}
	// Opened by a link, the same page carries every one inside it.
	var open []string
	for part := range rulesPartInside {
		open = append(open, "open="+part)
	}
	_, all := get(t, noFollow(), site.URL+"/r/acme/app/rules?"+strings.Join(open[:1], "&"))
	for part, inside := range rulesPartInside {
		_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules?open="+part)
		if !strings.Contains(page, inside) {
			t.Errorf("%s: ?open=%s does not show its contents", part, part)
		}
		if len(page) <= len(closed) {
			t.Errorf("%s: the page opened (%d bytes) is no bigger than the closed one (%d)", part, len(page), len(closed))
		}
	}
	_ = all
}

func TestRulesFoldPartFillsWhenOpened(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	for part, inside := range rulesPartInside {
		code, body, _ := rulesFoldGet(t, site.URL, part, true)
		if code != http.StatusOK || !strings.Contains(body, inside) {
			t.Errorf("%s: %d, want its contents:\n%.300s", part, code, body)
		}
		if strings.Contains(body, `id="rules-body"`) || strings.Contains(body, "<html") {
			t.Errorf("%s: answers more than the fold's body", part)
		}
	}
}

func TestRulesFoldPartRefusals(t *testing.T) {
	t.Parallel()
	site, _ := settingsSite(t)
	if code, _, _ := rulesFoldGet(t, site.URL, "nothing", true); code != http.StatusNotFound {
		t.Errorf("an unknown part: %d, want 404", code)
	}
	// Without script it goes to the page with the fold open.
	code, _, h := rulesFoldGet(t, site.URL, "tasks", false)
	if code != http.StatusSeeOther || h.Get("Location") != "/r/acme/app/rules?open=tasks" {
		t.Errorf("without htmx: %d to %q, want the page with ?open=tasks", code, h.Get("Location"))
	}
}

// #6056: Rules' More starts closed and fills when it is opened, through the
// shared lazyfold (#6055).

func TestRulesFirstLoadLeavesMoreOut(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules")
	if len(page) >= 40<<10 {
		t.Errorf("the first load of Rules is %d bytes, want under 40 KB", len(page))
	}
	for _, want := range []string{
		`<details class="limit-group more-settings" id="more-settings" hx-get="/r/acme/app/rules/more" hx-trigger="toggle once"`,
		`href="/r/acme/app/rules?open=more#more-settings">Show it</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the first load lacks %q", want)
		}
	}
	for _, gone := range []string{`id="handout"`, `id="more-planner"`, `value="save_all"`} {
		if strings.Contains(page, gone) {
			t.Errorf("the first load carries %q, which is More's", gone)
		}
	}
}

func TestRulesMoreFillsWhenOpened(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	code, part := getHX(t, http.DefaultClient, site.URL+"/r/acme/app/rules/more")
	if code != http.StatusOK {
		t.Fatalf("opening More answered %d", code)
	}
	for _, want := range []string{`id="handout"`, `id="more-planner"`, `value="save_all"`, `id="stop-using"`} {
		if !strings.Contains(part, want) {
			t.Errorf("the part lacks %q", want)
		}
	}
	if strings.Contains(part, "<html") || strings.Contains(part, `id="rules-form"`) && strings.Contains(part, "What Mergepace does") {
		t.Error("the part is more than More")
	}
	// A link to a part opens it with its contents in the page.
	_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	i := strings.Index(page, `<details class="limit-group more-settings" id="more-settings" open>`)
	if i < 0 || !strings.Contains(page[i:], `id="more-planner"`) {
		t.Error("?open=more didn't open More with its contents")
	}
}

func TestRulesMoreWithoutScriptGoesToThePage(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	resp, err := noFollow().Get(site.URL + "/r/acme/app/rules/more")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?open=more#more-settings" {
		t.Fatalf("without htmx: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// A save comes back to a Rules page with More's contents in it (read fresh
// as always): what the save says sits in More, and a closed More would hide it.
func TestRulesSaveAnswerCarriesMore(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	c := noFollow()
	resp, _ := sendForm(t, c, site.URL, openRules(t, c, site.URL))
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "/rules?") {
		t.Fatalf("a save answered %d to %q", resp.StatusCode, loc)
	}
	if _, after := get(t, c, site.URL+loc); !strings.Contains(after, `id="more-planner"`) {
		t.Error("the page a save comes back to lacks More's contents")
	}
}

// Each part of Customize is a fold that says what it is set to now: closed
// on the plain load, open where a link names a part in it, and all open on
// a full page that answers a save or a question.
func TestCustomizeFoldsSayTheirValue(t *testing.T) {
	t.Parallel()
	srv, _, _ := mergeSite(t)
	page := func(q string) string {
		_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules"+q)
		return b
	}
	tag := func(b, id string) string {
		_, after, ok := strings.Cut(b, `<details class="limit-group" id="fold-`+id+`"`)
		if !ok {
			t.Fatalf("no fold %s", id)
		}
		head, _, _ := strings.Cut(after, "</summary>")
		return head
	}
	folds := []string{"mode", "answers", "open-prs", "agents", "safety"}
	plain, named, saved := page(""), page("?open=approvers"), page("?saved=1")
	for _, id := range folds {
		head := tag(plain, id)
		if !strings.HasPrefix(head, "><summary>") {
			t.Errorf("%s is open on the plain load: %s", id, head)
		}
		if strings.Contains(head, `<span class="hint"></span>`) {
			t.Errorf("%s doesn't say what it is set to: %s", id, head)
		}
		if open := strings.HasPrefix(tag(named, id), " open>"); open != (id == "safety") {
			t.Errorf("?open=approvers: %s open is %v", id, open)
		}
		if !strings.HasPrefix(tag(saved, id), " open>") {
			t.Errorf("%s is closed after a save without script", id)
		}
	}
	if head := tag(plain, "safety"); !strings.Contains(head, "merges an hour") {
		t.Errorf("Merge safety says %s", head)
	}
}
