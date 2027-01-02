package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

var ruleConfirmField = regexp.MustCompile(`name="confirm" value="([^"]*)"`)

// houseRulesSite saves two told rules and answers them as saved.
func houseRulesSite(t *testing.T) (srv *siteUnderTest, app *Server, c *http.Client, saved []agentrules.Block) {
	t.Helper()
	s, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Small steps", Text: "One change per pull request."}, {Title: "Clear names", Text: "Name things for what they do."}}
	}); err != nil {
		t.Fatal(err)
	}
	return &siteUnderTest{URL: s.URL}, app, c, agentSaved(t, app).AgentRules
}

type siteUnderTest struct{ URL string }

// ruleForm is what the panel of rule at (of blocks) posts for Save.
func ruleForm(blocks []agentrules.Block, at int, title, text string) url.Values {
	n := "." + string(rune('0'+at))
	return url.Values{"action": {"save"}, "rule_title" + n: {title}, "rule_text" + n: {text},
		knowledge.WasField + n: {knowledge.Print(blocks[at])}, knowledge.NameField + n: {blocks[at].Title}, "rule_roles" + n: {"1"}}
}

// saveAnswering posts form; when it asks "Looser:" first, it presses yes.
func saveAnswering(t *testing.T, c *http.Client, site string, form url.Values) (int, string) {
	t.Helper()
	code, sec := agentRulesSend(t, c, site, form, true)
	if m := ruleConfirmField.FindStringSubmatch(sec); m != nil {
		form.Set("confirm", html.UnescapeString(m[1]))
		form.Set("v", agentRulesVersionField.FindStringSubmatch(sec)[1])
		code, sec = agentRulesSend(t, c, site, form, true)
	}
	return code, sec
}

// A rule removed in another tab is said to be removed: the panel never falls
// back to the rule that now sits at its place, and nothing is saved.
func TestRuleRemovedMeanwhileIsNotShownAsAnother(t *testing.T) {
	t.Parallel()
	srv, app, c, rules := houseRulesSite(t)
	form := ruleForm(rules, 0, "Small steps!", "One change per pull request, please.")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = st.AgentRules[1:] }); err != nil {
		t.Fatal(err)
	}
	code, sec := agentRulesSend(t, c, srv.URL, form, true)
	if code != http.StatusOK || !strings.Contains(sec, ruleGoneWords) || !strings.Contains(sec, "Add it again") {
		t.Fatalf("removed: %d\n%s", code, sec)
	}
	if strings.Contains(sec, "Name things for what they do.") || strings.Contains(sec, "rule_remove.0") {
		t.Errorf("the panel shows another rule:\n%s", sec)
	}
	if got := agentSaved(t, app).AgentRules; len(got) != 1 || got[0].Title != "Clear names" {
		t.Fatalf("saved: %+v", got)
	}
	// "Add it again" brings back what was typed.
	m := regexp.MustCompile(`name="add_title" value="([^"]*)"`).FindStringSubmatch(sec)
	if m == nil || html.UnescapeString(m[1]) != "Small steps!" {
		t.Fatalf("Add it again lacks the typed title:\n%s", sec)
	}
	again := url.Values{"action": {"add"}, "words": {"One change per pull request, please."}, "add_title": {"Small steps!"}, "check": {"no"}}
	if code, sec := agentRulesSend(t, c, srv.URL, again, true); code != http.StatusOK || !strings.Contains(sec, "Saved") {
		t.Fatalf("add again: %d\n%s", code, sec)
	}
	if got := agentSaved(t, app).AgentRules; len(got) != 2 || got[1].Title != "Small steps!" || got[1].Text != "One change per pull request, please." {
		t.Fatalf("after add again: %+v", got)
	}
}

// Another rule changing is no reason to refuse: the whole list has no single
// version for a change of one rule.
func TestChangeOfAnotherRuleDoesNotRefuseASave(t *testing.T) {
	t.Parallel()
	srv, app, c, rules := houseRulesSite(t)
	form := ruleForm(rules, 1, "Clear names", "Name things for what they are.")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules[0].Text = "Keep changes small." }); err != nil {
		t.Fatal(err)
	}
	if code, sec := saveAnswering(t, c, srv.URL, form); code != http.StatusOK || strings.Contains(sec, ruleChangedWords) {
		t.Fatalf("refused: %d\n%s", code, sec)
	}
	got := agentSaved(t, app).AgentRules
	if got[0].Text != "Keep changes small." || got[1].Text != "Name things for what they are." {
		t.Fatalf("saved: %+v", got)
	}
}

// A rule that changed meanwhile is refused, with what was typed in the boxes
// beside what the rule says now.
func TestChangedRuleKeepsTypedTextNextToTheNewOne(t *testing.T) {
	t.Parallel()
	srv, app, c, rules := houseRulesSite(t)
	form := ruleForm(rules, 1, "Clear names", "My new words for it.")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules[1].Text = "Someone else's words." }); err != nil {
		t.Fatal(err)
	}
	code, sec := agentRulesSend(t, c, srv.URL, form, true)
	if code != http.StatusOK || !strings.Contains(sec, ruleChangedWords) {
		t.Fatalf("changed: %d\n%s", code, sec)
	}
	for _, want := range []string{"My new words for it.", "Someone else&#39;s words.", "It says now"} {
		if !strings.Contains(sec, want) {
			t.Errorf("panel lacks %q:\n%s", want, sec)
		}
	}
	if got := agentSaved(t, app).AgentRules; got[1].Text != "Someone else's words." {
		t.Fatalf("saved over a change: %+v", got)
	}
}

// The same words twice (case, spaces, a full stop at the end ignored) are
// refused with a link to the rule that is there.
func TestRuleCanNotBeAddedTwice(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := houseRulesSite(t)
	code, sec := agentRulesSend(t, c, srv.URL, url.Values{"action": {"add"}, "words": {"  one CHANGE per   pull request "}, "check": {"no"}}, true)
	if code != http.StatusOK || !strings.Contains(sec, ruleTwiceWords) || !strings.Contains(sec, "open=") {
		t.Fatalf("twice: %d\n%s", code, sec)
	}
	if got := agentSaved(t, app).AgentRules; len(got) != 2 {
		t.Fatalf("saved: %+v", got)
	}
}

// A rule or document title with a key in it isn't saved and the answer never
// repeats it; words about keys pass.
func TestRuleWithASecretIsRefused(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := houseRulesSite(t)
	key := "ghp_" + strings.Repeat("a1", 18)
	code, sec := agentRulesSend(t, c, srv.URL, url.Values{"action": {"add"}, "words": {"Deploy with token: \"" + key + "\""}, "check": {"no"}}, true)
	if code != http.StatusOK || !strings.Contains(sec, agentrules.SecretRefusal) {
		t.Fatalf("secret: %d\n%s", code, sec)
	}
	if got := agentSaved(t, app).AgentRules; len(got) != 2 {
		t.Fatalf("saved: %+v", got)
	}
	code, sec = agentRulesSend(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"Docs"}, "new_text": {"Fine."},
		"new_ref_source": {"web"}, "new_ref_address": {"https://docs.example.com/x"}, "new_ref_title": {"token = \"" + key + "\""}}, true)
	if !strings.Contains(sec, agentrules.SecretRefusal) || len(agentSaved(t, app).AgentReferences) != 0 {
		t.Fatalf("secret title: %d\n%s", code, sec)
	}
	if code, sec = agentRulesSend(t, c, srv.URL, url.Values{"action": {"add"}, "words": {"Never put passwords in code."}, "check": {"no"}}, true); strings.Contains(sec, agentrules.SecretRefusal) {
		t.Fatalf("words about passwords refused: %d\n%s", code, sec)
	}
}
