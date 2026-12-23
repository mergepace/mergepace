package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// agentRulesFold is the Rules for agents fold of a level's page.
func agentRulesFold(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `<details class="card more-item" id="more-agent-rules"`)
	if i < 0 {
		t.Fatalf("no Rules for agents on the page:\n%s", page)
	}
	j := strings.Index(page[i:], "</details>")
	return page[i : i+j]
}

// rulesConfirm is the key the section's "Use it" sends back, from the
// page's text (unescaped, so it may hold quotes).
func rulesConfirm(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)name="confirm" value="(.*?)">`).FindStringSubmatch(agentRulesFold(t, page))
	if m == nil {
		t.Fatalf("no question in the section:\n%s", page)
	}
	return m[1]
}

// levelRulesForm is a save of Rules for agents at a level's version v, with
// kv's fields.
func levelRulesForm(v string, kv ...string) url.Values {
	return form(append([]string{"setting", "agent_rules", "action", "save", "v", v}, kv...)...)
}

// levelSavedRules is the rules for agents a save set, or nil for "Use the
// [parent] value".
func levelSavedRules(t *testing.T, sv fakeSave) []agentrules.Block {
	t.Helper()
	c := sv.changes[0]
	if c.Setting != levels.AgentRules {
		t.Fatalf("saved %s, want agent_rules", c.Setting)
	}
	if c.Op == store.UseParent {
		return nil
	}
	b, ok := c.Value.([]agentrules.Block)
	if !ok {
		t.Fatalf("saved %T", c.Value)
	}
	return b
}

// The organization's Rules › More › Rules for agents is the repository's
// section (one partial): the server's rules from above, "Only the starter
// rules apply here" with "Add rules here", and the closing order line. Its
// admin adds, edits and removes the organization's rules with Save; a
// removal asks "Looser:" first, and a save over a change made meanwhile
// saves nothing.
func TestLevelAgentRulesOrganization(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/rules")
	fold := agentRulesFold(t, page)
	wantIn(t, "fold", fold, "<strong>Rules for agents</strong>", "Only the basic rules from this server apply here.", `<a href="#new_title">Add rules here</a>`,
		"Never push to main", `<span class="ui-pill">from this server</span>`, agentRulesOrder, `action="/w/acme/rules"`,
		`name="setting" value="agent_rules"`, `name="v" value="0"`, "Rules set for organization acme", "Never put secrets in rules")
	wantIn(t, "fold", fold, "Documents the rules point to", `name="rv" value="0"`, "must be in organization acme")
	wantNotIn(t, "fold", fold, `id="more-agent-rules" open`, "references not shown")
	if _, page := o.get("/w/acme/rules?open=agent-rules"); !strings.Contains(page, `id="more-agent-rules" open`) {
		t.Errorf("?open=agent-rules doesn't open the fold")
	}

	code, page := o.post("/w/acme/rules", levelRulesForm("0", "new_title", "No vendor names", "new_text", "Only in adapters."))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].level != apiOrg || saves[0].who.Login != "octo" {
		t.Fatalf("add: %d, %+v\n%s", code, saves, page)
	}
	if got := levelSavedRules(t, saves[0]); len(got) != 1 || got[0].Title != "No vendor names" || got[0].Text != "Only in adapters." {
		t.Fatalf("added %+v", got)
	}
	fold = agentRulesFold(t, page)
	wantIn(t, "added", fold, `id="more-agent-rules" open`, "Saved. Agents get the new rules from their next request.", `name="rule_title.0" value="No vendor names"`, `name="v" value="1"`)
	wantNotIn(t, "added", fold, "Only the basic rules from this server apply here.")

	// An edit stops the rule being sent as it was: asked first too, as the
	// settings API asks.
	edit := levelRulesForm("1", "rule_title.0", "No vendor names outside adapters", "rule_text.0", "Only in adapters.")
	_, page = o.post("/w/acme/rules", edit)
	edit.Set("confirm", rulesConfirm(t, page))
	code, page = o.post("/w/acme/rules", edit)
	if saves := o.fl.savesMade(); code != http.StatusOK || len(saves) != 2 || levelSavedRules(t, saves[1])[0].Title != "No vendor names outside adapters" {
		t.Fatalf("edit: %d, %d saves\n%s", code, len(saves), page)
	}

	// A save sent with an older version saves nothing; with script it is
	// still 200, with the section saying so.
	stale := levelRulesForm("1", "new_title", "Late", "new_text", "x")
	if code, page := o.post("/w/acme/rules", stale); code != http.StatusConflict || len(o.fl.savesMade()) != 2 ||
		!strings.Contains(agentRulesFold(t, page), "These rules or references changed while you were looking.") {
		t.Errorf("stale: %d, %d saves", code, len(o.fl.savesMade()))
	}
	if code, _ := o.post("/w/acme/rules", stale, func(r *http.Request) *http.Request { r.Header.Set("HX-Request", "true"); return r }); code != http.StatusOK {
		t.Errorf("stale with script: %d, want 200", code)
	}

	// Removing it is looser: asked first, then Use it saves.
	rm := levelRulesForm("2", "rule_remove.0", "1")
	_, page = o.post("/w/acme/rules", rm)
	if len(o.fl.savesMade()) != 2 {
		t.Fatalf("removed before Use it")
	}
	fold = agentRulesFold(t, page)
	wantIn(t, "looser", fold, "Nothing is saved yet. This change is looser:", "Looser:", ">Use it<", `name="rule_remove.0" value="1" checked`)
	rm.Set("confirm", rulesConfirm(t, page))
	code, page = o.post("/w/acme/rules", rm)
	saves = o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 3 || levelSavedRules(t, saves[2]) != nil {
		t.Fatalf("remove: %d, %d saves\n%s", code, len(saves), page)
	}
	wantIn(t, "removed", agentRulesFold(t, page), "Only the basic rules from this server apply here.")
}

// Use the starter rules (#5347): shown to those who may change the
// organization's rules while it has none of its own; one press saves the
// starter blocks through the ordinary save; a second does nothing.
func TestLevelAgentRulesUseStarter(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/rules")
	wantNotIn(t, "words", page, "starter rules", "Starter rules")
	wantIn(t, "offer", agentRulesFold(t, page), "Copy these rules here", `value="starter"`, "They stay in force from this server either way.")

	press := func(v string) url.Values { return form("setting", "agent_rules", "action", "starter", "v", v) }
	code, page := o.post("/w/acme/rules", press("0"))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].level != apiOrg || saves[0].who.Login != "octo" {
		t.Fatalf("press: %d, %+v\n%s", code, saves, page)
	}
	if got := levelSavedRules(t, saves[0]); !sameJSON(got, agentrules.Clean(agentrules.Starter())) {
		t.Fatalf("saved %+v, want the starter rules", got)
	}
	fold := agentRulesFold(t, page)
	wantIn(t, "saved", fold, "Saved. Agents get the new rules from their next request.", `name="rule_title.0" value="Stay inside the task`)
	wantNotIn(t, "saved", fold, "Copy these rules here")

	// A second press, with the rules there, changes nothing.
	if code, page := o.post("/w/acme/rules", press("1")); code != http.StatusOK || len(o.fl.savesMade()) != 1 ||
		!strings.Contains(agentRulesFold(t, page), "Nothing changed.") {
		t.Errorf("second press: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// Nobody who may not change the organization's rules is offered the
// button, and a project's page never has it.
func TestLevelAgentRulesUseStarterNotOffered(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	_, page := o.get(projectPage + "/rules")
	wantNotIn(t, "project", agentRulesFold(t, page), "Copy these rules here")
	code, _ := o.post(projectPage+"/rules", form("setting", "agent_rules", "action", "starter", "v", "0"))
	if code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 0 {
		t.Errorf("project press: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// On a project's page the organization's rules come from above, each
// with where it comes from, and a save adds to the project's own.
func TestLevelAgentRulesProject(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}})
	_, page := o.get(projectPage + "/rules")
	fold := agentRulesFold(t, page)
	wantIn(t, "project", fold, "Org rule", `<span class="ui-pill">from organization acme</span>`, `action="`+projectPage+`/rules"`, "Rules set for project Mobile app", agentRulesOrder)
	wantNotIn(t, "project", fold, "Only the basic rules from this server apply here.", "🔒")
	code, page := o.post(projectPage+"/rules", levelRulesForm("0", "new_title", "Project rule", "new_text", "From the project."))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].level != apiProject || levelSavedRules(t, saves[0])[0].Title != "Project rule" {
		t.Fatalf("project add: %d, %+v\n%s", code, saves, page)
	}
	wantIn(t, "saved", agentRulesFold(t, page), "Org rule", `name="rule_title.0" value="Project rule"`)
}

// Under the organization's lock the project's rules set before it show as
// text, "Added before acme locked rules", with only Remove: no new rule,
// an edit refused in the design's words, and removing allowed.
func TestLevelAgentRulesBelowLock(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}, Lock: levels.Locked})
	o.fl.put(apiProject, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Old rule", Text: "From before."}}})
	_, page := o.get(projectPage + "/rules")
	fold := agentRulesFold(t, page)
	wantIn(t, "locked", fold, "🔒 acme locked rules: nothing new can be added here", "An admin of acme can unlock them.",
		"Old rule", "Added before acme locked rules: you can remove it, not change it.", `name="rule_remove.0"`)
	wantNotIn(t, "locked", fold, `name="rule_title.0"`, `id="new_title"`, "Add rules here")
	for _, c := range []struct {
		name string
		f    url.Values
		want string
	}{
		{"edit", levelRulesForm("1", "rule_title.0", "Changed", "rule_text.0", "From before."), "acme locked rules: you can remove this block, not change it."},
		{"add", levelRulesForm("1", "new_title", "New", "new_text", "x"), "acme locked rules: you can't add a rule here."},
	} {
		code, page := o.post(projectPage+"/rules", c.f)
		if code != http.StatusConflict || len(o.fl.savesMade()) != 0 {
			t.Errorf("%s under the lock: %d, %d saves", c.name, code, len(o.fl.savesMade()))
		}
		wantIn(t, c.name, agentRulesFold(t, page), c.want)
	}
	rm := levelRulesForm("1", "rule_remove.0", "1")
	if _, page := o.post(projectPage+"/rules", rm); len(o.fl.savesMade()) == 0 && strings.Contains(page, `name="confirm"`) {
		rm.Set("confirm", rulesConfirm(t, page))
		o.post(projectPage+"/rules", rm)
	}
	if saves := o.fl.savesMade(); len(saves) != 1 || saves[0].level != apiProject || levelSavedRules(t, saves[0]) != nil {
		t.Fatalf("remove under the lock: %+v", saves)
	}
}

// A viewer whose read-level answer doesn't carry the organization's and
// project's rules (read access to a public repository) sees "(not
// shown)" and no titles, and no form; live write shows them. Their post
// is refused (fail closed), as is a token's.
func TestLevelAgentRulesNotShown(t *testing.T) {
	t.Parallel()
	setup := func(perm string) *levelPageSite {
		o, _ := newProjectPageSite(t)
		o.role(acmeMember, http.StatusOK)
		o.perm(perm)
		o.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org secret rule", Text: "Org text."}}})
		o.fl.put(apiProject, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Project secret rule", Text: "Project text."}}})
		return o
	}
	o := setup("read")
	_, page := o.get(projectPage + "/rules")
	fold := agentRulesFold(t, page)
	wantIn(t, "reader on project", fold, "From organization acme (not shown)", "From project Mobile app (not shown)", "Never push to main", agentRulesOrder)
	wantNotIn(t, "reader on project", fold, "Org secret rule", "Org text.", "Project secret rule", "Project text.", "<form", "<input")
	_, page = o.get("/w/acme/rules")
	fold = agentRulesFold(t, page)
	wantIn(t, "reader on organization", fold, "From organization acme (not shown)", "Only the admins of acme on GitHub can change them.")
	wantNotIn(t, "reader on organization", fold, "Org secret rule", "<form")
	if code, _ := o.post(projectPage+"/rules", levelRulesForm("1", "new_title", "Sneaky", "new_text", "x")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("reader's post: %d, %d saves", code, len(o.fl.savesMade()))
	}

	o = setup("write")
	_, page = o.get(projectPage + "/rules")
	fold = agentRulesFold(t, page)
	wantIn(t, "writer", fold, "Org secret rule", "Project secret rule", "Only the admins of acme on GitHub can change them.")
	wantNotIn(t, "writer", fold, "(not shown)", "<form")
	if code, _ := o.post(projectPage+"/rules", levelRulesForm("1", "new_title", "Sneaky", "new_text", "x")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("writer's post: %d, %d saves", code, len(o.fl.savesMade()))
	}
	o.role(acmeAdmin, http.StatusOK)
	if code, _ := o.post(projectPage+"/rules", levelRulesForm("1", "new_title", "Sneaky", "new_text", "x"), bearer("shared-token")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("a token's post: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// An Admin given in Mergepace alone never changes rules for agents (it
// needs the code host role), and sees the organization's only as "(not
// shown)": a grant never makes a read-level answer carry them.
func TestLevelAgentRulesGrantAlone(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	ps.makeBlind("cat")
	if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"cat","role":"admin"}`); code != http.StatusOK {
		t.Fatalf("give cat admin: %d %v", code, out)
	}
	if code, out := grantPut(t, ps, "owner", peopleOrg, levels.AgentRules, []agentrules.Block{{Title: "Org secret rule", Text: "Org text."}}); code != http.StatusOK {
		t.Fatalf("owner sets acme's rules: %d %v", code, out)
	}
	code, page := ps.page("cat", http.MethodGet, "/w/acme/rules", nil)
	if code != http.StatusOK {
		t.Fatalf("cat opens acme's Rules: %d\n%s", code, page)
	}
	fold := agentRulesFold(t, html.UnescapeString(page))
	wantIn(t, "grant", fold, "From organization acme (not shown)", "Only an owner of acme on GitHub can change these.")
	wantNotIn(t, "grant", fold, "Org secret rule", "Org text.", "<form")
	code, page = ps.page("cat", http.MethodPost, "/w/acme/rules", levelRulesForm("1", "new_title", "Sneaky", "new_text", "x"))
	if code != http.StatusForbidden || !strings.Contains(html.UnescapeString(page), "Nothing was saved: changing rules for agents needs an owner of acme on GitHub.") {
		t.Errorf("cat's save: %d\n%s", code, page)
	}
	if code, out := ps.call("owner", http.MethodGet, "/api/v1/levels/settings/agent_rules?"+peopleOrg, ""); code != http.StatusOK || !strings.Contains(fmt.Sprint(out), "Org secret rule") || strings.Contains(fmt.Sprint(out), "Sneaky") {
		t.Errorf("after cat's save: %d %v", code, out)
	}
}

// The organization's admins get the lock question in Rules for agents,
// saved through the same lock path as the other settings (asked first,
// then saved); others get none, and a post is refused.
func TestLevelAgentRulesLockQuestion(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/rules")
	wantNotIn(t, "no rules yet", agentRulesFold(t, page), "agent-rules-lock")
	o.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}})
	_, page = o.get("/w/acme/rules")
	wantIn(t, "lock question", agentRulesFold(t, page), `id="agent-rules-lock"`, `name="act" value="lock"`,
		"Can repositories in acme add their own rules for agents?", belowAnything, belowLocked, "Save the lock")

	f := form("setting", "agent_rules", "act", "lock", "lock", "locked", "v", "1")
	code, page := o.post("/w/acme/rules", f)
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
		t.Fatalf("lock asked: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "confirm", page, ">Lock it<", "Keep it as it is", `id="more-agent-rules" open`)
	f.Set("confirm", confirmOf(t, page))
	code, page = o.post("/w/acme/rules", f)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Setting != levels.AgentRules ||
		saves[0].changes[0].Op != store.SetLock || saves[0].changes[0].Lock != levels.Locked {
		t.Fatalf("lock saved: %d, %+v\n%s", code, saves, page)
	}
	wantIn(t, "locked", page, `id="more-agent-rules" open`)

	m := newLevelPageSite(t)
	m.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}})
	m.role(`{"state":"active","role":"member","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`, http.StatusOK)
	_, page = m.get("/w/acme/rules")
	wantNotIn(t, "member", agentRulesFold(t, page), "agent-rules-lock", "Save the lock")
	if code, _ := m.post("/w/acme/rules", f); code != http.StatusForbidden || len(m.fl.savesMade()) != 0 {
		t.Errorf("member's lock: %d, %d saves", code, len(m.fl.savesMade()))
	}
}
