package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// pickFirst posts a pick of "How careful" as the first run does.
func pickFirst(t *testing.T, p *panelSite, level, v string, more url.Values) (int, string, string) {
	t.Helper()
	form := url.Values{"action": {"answer:" + level}, "v": {v}, "page": {firstRunPage}}
	for k, val := range more {
		form[k] = val
	}
	resp, body := sendMerge(t, p.c, p.srv.URL, form)
	return resp.StatusCode, resp.Header.Get("Location"), body
}

// rulesNow is the version a pick of "How careful" is checked against.
func (p *panelSite) rulesNow() string {
	p.t.Helper()
	cfg, err := p.app.repoConfigSaved(p.t.Context(), "acme/app")
	if err != nil {
		p.t.Fatal(err)
	}
	cfg, ok := p.app.teamRules(p.t.Context(), "acme/app", cfg)
	if !ok {
		p.t.Fatal("the rules can't be read")
	}
	return rulesVersion(cfg.Merge, p.saved(levels.Merge) != nil)
}

// A stricter level saves at once and goes on; the same press again (a double
// click, its version now old) saves once and says nothing went wrong; another
// level from the same old page saves nothing.
func TestFirstRunPickSavesOnce(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	v := p.rulesNow()
	for i := range 2 {
		code, to, body := pickFirst(t, p, "people_approve", v, nil)
		if code != http.StatusSeeOther || !strings.HasPrefix(to, "/start?repo=acme%2Fapp&step=tour&saved=answer") {
			t.Fatalf("press %d: %d to %q\n%s", i+1, code, to, body)
		}
	}
	if n := len(p.hl.savesMade()); n != 1 {
		t.Errorf("saved %d times, want once", n)
	}
	if got, _ := p.saved(levels.Merge).(mergerule.Policy); answerNameOf(got) != "people_approve" {
		t.Errorf("saved %+v", got)
	}
	if code, _, _ := pickFirst(t, p, "tests_pass", v, url.Values{"confirm": {"1"}}); code != http.StatusConflict || len(p.hl.savesMade()) != 1 {
		t.Errorf("an old page's other level: %d, %d saves", code, len(p.hl.savesMade()))
	}
}

// The step's own pick is saved when the rules are saved at the repository's
// level and not in its old row; a change made since still saves nothing.
func TestFirstRunPickFromItsPage(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	p.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
	set := func(name string) {
		rules, _ := mergerule.Preset(name)
		p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: rules})
		p.app.LevelsChanged()
	}
	set("tests_pass")
	page := func() string {
		_, body := get(t, p.c, p.srv.URL+"/start?repo=acme/app&step="+stepCareful)
		if !strings.Contains(body, `value="answer:tests_pass`) {
			t.Fatalf("no choice:\n%s", body)
		}
		return rulesVersionOn(t, body)
	}
	old := page()
	set("only_docs")
	if code, _, body := pickFirst(t, p, "people_approve", old, url.Values{"confirm": {"1"}}); code != http.StatusConflict || len(p.hl.savesMade()) != 0 {
		t.Fatalf("from a page before the change: %d, %d saves\n%s", code, len(p.hl.savesMade()), body)
	}
	if code, _, body := pickFirst(t, p, "people_approve", page(), nil); code != http.StatusSeeOther {
		t.Fatalf("from the page as it is: %d\n%s", code, body)
	}
	if got, _ := p.saved(levels.Merge).(mergerule.Policy); answerNameOf(got) != "people_approve" {
		t.Errorf("saved %+v", got)
	}
}

// Leaving rules of the repository's own always asks first, whatever the level.
func TestFirstRunPickOverOwnRulesAsks(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: ownFolderRules(t)})
	p.app.LevelsChanged()
	code, _, body := pickFirst(t, p, "people_approve", p.rulesNow(), nil)
	if code != http.StatusOK || !strings.Contains(body, "instead of your own rules?") || !strings.Contains(body, "Billing") || !strings.Contains(body, ">Keep my rules</a>") {
		t.Fatalf("%d\n%s", code, body)
	}
	if got, _ := p.saved(levels.Merge).(mergerule.Policy); len(got.Rules) != len(ownFolderRules(t).Rules) {
		t.Errorf("the own rules went without a yes: %+v", got)
	}
}

// carefulAbove has the workspace set Careful with lock on it.
func carefulAbove(lock levels.Lock) func(*panelSite) {
	return func(p *panelSite) {
		careful, _ := mergerule.Preset("only_docs")
		p.hl.setWorkspace(levels.Merge, levels.Entry{Value: careful, Lock: lock})
		p.app.LevelsChanged()
	}
}

// Whoever may not change the rules, or can't be confirmed, saves nothing; nor
// does a level the ones above don't allow, or a name that isn't a level.
func TestFirstRunPickRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set  func(p *panelSite)
		pick string
		code int
		says string
	}{
		"not an admin":        {func(p *panelSite) { p.setPerm("write") }, "tests_pass", http.StatusForbidden, "admins can change its merge rules"},
		"outage":              {func(p *panelSite) { p.setPerm("outage") }, "tests_pass", http.StatusServiceUnavailable, "Try again in a minute"},
		"no such level":       {func(*panelSite) {}, "anything", http.StatusUnprocessableEntity, "Choose one of the four answers"},
		"locked above":        {carefulAbove(levels.Locked), "tests_pass", 0, "Nothing was saved"},
		"only stricter above": {carefulAbove(levels.Stricter), "tests_pass", 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			v := p.rulesNow()
			c.set(p)
			if name != "not an admin" && name != "outage" {
				v = p.rulesNow()
			}
			code, to, body := pickFirst(t, p, c.pick, v, url.Values{"confirm": {"1"}})
			if to != "" || code == http.StatusSeeOther || c.code != 0 && code != c.code {
				t.Errorf("%d to %q, want %d", code, to, c.code)
			}
			if !strings.Contains(body, c.says) {
				t.Errorf("doesn't say %q:\n%s", c.says, body)
			}
			if p.saved(levels.Merge) != nil || len(p.hl.savesMade()) != 0 {
				t.Errorf("saved %v", p.saved(levels.Merge))
			}
		})
	}
}
