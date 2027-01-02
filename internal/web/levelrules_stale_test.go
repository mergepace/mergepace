package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
)

var levelRuleHidden = regexp.MustCompile(`name="(rule_(?:was|name)\.\d+)" value="([^"]*)"`)

// levelRulesRead is a workspace with two rules, and the form its page posts
// for them when nothing is changed.
func levelRulesRead(t *testing.T) (o *levelPageSite, put func(...agentrules.Block), posted url.Values) {
	t.Helper()
	o = newLevelPageSite(t)
	put = func(b ...agentrules.Block) { o.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: b}) }
	put(agentrules.Block{Title: "Small steps", Text: "One change each."}, agentrules.Block{Title: "Clear names", Text: "Say what it does."})
	code, page := o.get("/w/acme/knowledge?open=addrule")
	posted = levelRulesForm("0", "rule_title.0", "Small steps", "rule_text.0", "One change each.", "rule_roles.0", "1",
		"rule_title.1", "Clear names", "rule_text.1", "Say what it does.", "rule_roles.1", "1")
	found := levelRuleHidden.FindAllStringSubmatch(page, -1)
	if code != http.StatusOK || len(found) != 4 {
		t.Fatalf("%d: the page sends %d of 4 fields that say what it read\n%s", code, len(found), page)
	}
	for _, m := range found {
		posted.Set(m[1], html.UnescapeString(m[2]))
	}
	return o, put, posted
}

// The workspace's page posts every rule it shows: a change to one is saved
// beside someone else's change to another, which stays as they left it.
func TestLevelRuleSaveIgnoresAnotherRulesChange(t *testing.T) {
	t.Parallel()
	o, put, posted := levelRulesRead(t)
	put(agentrules.Block{Title: "Small steps", Text: "Keep changes small."}, agentrules.Block{Title: "Clear names", Text: "Say what it does."})
	posted.Set("rule_text.1", "Say what it is.")
	code, page := o.post("/w/acme/rules", posted)
	if code != http.StatusOK || strings.Contains(page, ruleChangedWords) {
		t.Fatalf("refused: %d\n%s", code, page)
	}
	posted.Set("confirm", rulesConfirm(t, page))
	code, page = o.post("/w/acme/rules", posted)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 {
		t.Fatalf("%d, %d saves\n%s", code, len(saves), page)
	}
	if got := levelSavedRules(t, saves[0]); len(got) != 2 || got[0].Text != "Keep changes small." || got[1].Text != "Say what it is." {
		t.Fatalf("saved %+v", got)
	}
}

// The rule being changed was changed by someone else: refused, with what it
// says now beside what was typed.
func TestLevelRuleChangedMeanwhileIsRefused(t *testing.T) {
	t.Parallel()
	o, put, posted := levelRulesRead(t)
	put(agentrules.Block{Title: "Small steps", Text: "One change each."}, agentrules.Block{Title: "Clear names", Text: "Someone else's words."})
	posted.Set("rule_text.1", "My words.")
	_, page := o.post("/w/acme/rules", posted)
	page = html.UnescapeString(page)
	for _, want := range []string{ruleChangedWords, "It says now: Clear names: Someone else's words.", ">My words.</textarea>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if n := len(o.fl.savesMade()); n != 0 {
		t.Fatalf("%d saves, want none", n)
	}
}

// The rule being changed was removed: what was typed for it, and never another
// rule's text, is in the box that adds a rule.
func TestLevelRuleRemovedMeanwhileIsOfferedAgain(t *testing.T) {
	t.Parallel()
	o, put, posted := levelRulesRead(t)
	put(agentrules.Block{Title: "Small steps", Text: "One change each."})
	posted.Set("rule_text.1", "My words.")
	_, page := o.post("/w/acme/rules", posted)
	page = html.UnescapeString(page)
	for _, want := range []string{ruleGoneWords + " Add it again below.", `name="new_title" value="Clear names"`, `rows="3">My words.</textarea>`, ">One change each.</textarea>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if n := len(o.fl.savesMade()); n != 0 {
		t.Fatalf("%d saves, want none", n)
	}
}
