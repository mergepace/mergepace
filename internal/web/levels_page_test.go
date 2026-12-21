package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// A role given in Mergepace shows acme's levels to someone who can open
// none of its repositories: read-only for a Viewer. An Admin by grant gets
// Change on the pages for the settings a grant may make stricter, saves
// only stricter values there, and is offered no looser lock and no Undo
// (#4366).
func TestLevelGrantsOnPages(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	ps.makeBlind("cat")
	org, project := peopleOrg, "project="+apiProjectID
	give := func(role string) {
		t.Helper()
		if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+org, fmt.Sprintf(`{"login":"cat","role":%q}`, role)); code != http.StatusOK {
			t.Fatalf("give cat %s: %d %v", role, code, out)
		}
	}
	version := func(q string, s levels.Setting) string {
		t.Helper()
		code, out := ps.call("owner", http.MethodGet, "/api/v1/levels/settings/"+string(s)+"?"+q, "")
		if code != http.StatusOK {
			t.Fatalf("read %s at %s: %d %v", s, q, code, out)
		}
		return strconv.FormatInt(int64(out["version"].(float64)), 10)
	}
	post := func(form url.Values) string {
		t.Helper()
		code, body := ps.page("cat", http.MethodPost, "/w/acme/rules", form)
		if code != http.StatusOK && code != http.StatusForbidden {
			t.Fatalf("cat posts %v: %d\n%s", form, code, body)
		}
		return body
	}

	// No role: acme isn't there for cat.
	for _, q := range []string{org, project} {
		if code, out := ps.call("cat", http.MethodGet, "/api/v1/levels/settings/agents?"+q, ""); code != http.StatusNotFound {
			t.Errorf("cat, no role, reads %s: %d %v", q, code, out)
		}
	}
	if code, _ := ps.page("cat", http.MethodGet, "/w/acme/rules", nil); code != http.StatusNotFound {
		t.Errorf("cat, no role, opens acme's page: %d", code)
	}

	// A Viewer sees acme and its project, read-only.
	give("viewer")
	for _, q := range []string{org, project} {
		if code, out := ps.call("cat", http.MethodGet, "/api/v1/levels/settings/agents?"+q, ""); code != http.StatusOK {
			t.Errorf("cat, Viewer, reads %s: %d %v", q, code, out)
		}
	}
	for _, path := range []string{"/w/acme/rules", "/w/acme/team", "/w/acme/people", "/w/acme/p/" + apiProjectID + "/rules"} {
		code, body := ps.page("cat", http.MethodGet, path, nil)
		if code != http.StatusOK {
			t.Fatalf("cat, Viewer, opens %s: %d\n%s", path, code, body)
		}
		mustNot(t, "Viewer at "+path, body, "?change=")
	}
	if code, out := grantPut(t, ps, "cat", org, levels.Agents, levels.AgentRange{Fewest: 1, Most: 2}); code != http.StatusForbidden {
		t.Errorf("cat, Viewer, changes agents: %d %v", code, out)
	}

	// An Admin by grant: Change on the settings a grant may make
	// stricter, never on trusted reviewers.
	give("admin")
	if code, out := grantPut(t, ps, "owner", org, levels.Agents, levels.AgentRange{Fewest: 1, Most: 6}); code != http.StatusOK {
		t.Fatalf("owner sets agents: %d %v", code, out)
	}
	_, body := ps.page("cat", http.MethodGet, "/w/acme/team", nil)
	mustHave(t, "Admin's How much", body, "You can make these rules stricter. Making them looser needs an owner of acme on GitHub.", "?change=agents")
	_, body = ps.page("cat", http.MethodGet, "/w/acme/rules", nil)
	mustHave(t, "Admin's Rules", body, "?change=merge")
	mustNot(t, "Admin's Rules", body, "?change=reviewers")

	// Stricter is saved, with no Undo (undoing it would be looser).
	body = post(url.Values{"setting": {"agents"}, "act": {"set"}, "value": {"1-4"}, "v": {version(org, levels.Agents)}})
	mustHave(t, "stricter", body, "Saved: ")
	mustNot(t, "stricter", body, ">Undo<")
	if got, _ := grantValue(t, ps, org, levels.Agents).(map[string]any); got["most"] != float64(4) {
		t.Errorf("agents after the stricter save: %v", got)
	}
	// Looser is refused with who can, never asked as "Looser:" to confirm.
	body = post(url.Values{"setting": {"agents"}, "act": {"set"}, "value": {"1-8"}, "v": {version(org, levels.Agents)}})
	mustHave(t, "looser", body, "Nothing was saved: This change makes the repositories in this organization looser, so only an owner of acme on GitHub can make it.")
	mustNot(t, "looser", body, ">Use it<")
	// More agents kept working is looser too.
	body = post(url.Values{"setting": {"agents"}, "act": {"set"}, "value": {"3-4"}, "v": {version(org, levels.Agents)}})
	mustHave(t, "more kept working", body, "Nothing was saved: This change makes the repositories in this organization looser")
	if got, _ := grantValue(t, ps, org, levels.Agents).(map[string]any); got["most"] != float64(4) || got["fewest"] != float64(1) {
		t.Errorf("agents after the refused saves: %v", got)
	}

	// Locks: "only stricter" is saved; then the lock question offers no
	// way back, and unlocking is refused.
	lock := func(to string) string {
		return post(url.Values{"setting": {"agents"}, "act": {"lock"}, "lock": {to}, "v": {version(org, levels.Agents)}})
	}
	body = lock("stricter")
	if !strings.Contains(body, "Saved") && strings.Contains(body, `name="confirm"`) {
		// The confirmation first: send it back.
		_, key, _ := strings.Cut(body, `name="confirm" value="`)
		key, _, _ = strings.Cut(key, `"`)
		body = post(url.Values{"setting": {"agents"}, "act": {"lock"}, "lock": {"stricter"}, "v": {version(org, levels.Agents)}, "confirm": {key}})
	}
	if code, out := ps.call("owner", http.MethodGet, "/api/v1/levels/settings/agents?"+org, ""); code != http.StatusOK || out["lock"] != "stricter" {
		t.Fatalf("lock after cat's only stricter: %d %v\n%s", code, out, body)
	}
	_, body = ps.page("cat", http.MethodGet, "/w/acme/team?change=agents", nil)
	mustHave(t, "lock question", body, `value="locked"`)
	mustNot(t, "lock question", body, `value="open"`)
	mustHave(t, "unlock", lock("open"), "Nothing was changed: Only an owner of acme on GitHub can make this change.")
}
