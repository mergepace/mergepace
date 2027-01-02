package web

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/workspaces"
)

var workspaceTabLink = regexp.MustCompile(`<a href="([^"]*)"( aria-current="page")?>([^<]+)</a>`)

// workspaceTabsOn are the workspace's tabs on page, and the one that is on.
func workspaceTabsOn(t *testing.T, page string) (names, links []string, on string) {
	t.Helper()
	_, nav, ok := strings.Cut(page, `<nav aria-label="Workspace">`)
	if !ok {
		t.Fatalf("no workspace tabs on the page:\n%s", page)
	}
	nav, _, _ = strings.Cut(nav, "</nav>")
	for _, m := range workspaceTabLink.FindAllStringSubmatch(nav, -1) {
		names, links = append(names, m[3]), append(links, m[1])
		if m[2] != "" {
			on += m[3]
		}
	}
	return names, links, on
}

// twoRepoWorkspace is workspace FABRIKAM with acme/app and acme/web.
func twoRepoWorkspace(t *testing.T) (*levelPageSite, *orgPageStore) {
	t.Helper()
	return newOrgPageSite(t, "", []string{"acme/web"}, nil)
}

// A workspace has five tabs, each a page that opens with itself on.
func TestWorkspaceTabs(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	want := []string{"Home", "Defaults", "Knowledge", "People", "Workspace"}
	names, links, on := workspaceTabsOn(t, mustGet(t, o, "/w/fabrikam"))
	if !slices.Equal(names, want) || on != "Home" {
		t.Fatalf("tabs %v, %q on; want %v with Home on", names, on, want)
	}
	for i, link := range links {
		page := mustGet(t, o, link)
		if again, _, on := workspaceTabsOn(t, page); !slices.Equal(again, want) || on != want[i] {
			t.Errorf("%s: tabs %v, %q on; want %s on", link, again, on, want[i])
		}
		wantIn(t, link, page, "<h1>"+want[i]+"</h1>")
	}
}

// One repository has nothing to share, so Defaults is no tab; its address
// still answers.
func TestDefaultsHiddenWithOneRepository(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", nil, nil)
	names, _, _ := workspaceTabsOn(t, mustGet(t, o, "/w/fabrikam"))
	if want := []string{"Home", "People", "Workspace"}; !slices.Equal(names, want) {
		t.Errorf("tabs %v, want %v", names, want)
	}
	wantIn(t, "its address", mustGet(t, o, "/w/fabrikam/defaults"), "What does every repository start with?", "How careful")
}

// The old addresses lead to Defaults, with the panel of what they named.
func TestOldWorkspaceAddresses(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	for from, to := range map[string]string{
		"/rules":                  "/defaults",
		"/team?x=1":               "/defaults?x=1",
		"/rules?change=merge":     "/defaults?open=level",
		"/team?change=agents":     "/defaults?open=atonce",
		"/rules?open=agent-rules": "/knowledge?open=addrule",
		"/rules?open=speed":       "/defaults?open=speed",
		"/rules?audit=x":          "/settings?audit=x&open=ws4",
		"/projects":               "?open=group",
		"/settings?connect=x":     "/knowledge?connect=x&open=d6",
	} {
		code, page := o.get("/w/fabrikam" + from)
		if code != http.StatusSeeOther || !strings.Contains(page, `href="/w/fabrikam`+to+`"`) {
			t.Errorf("%s: %d %s, want a redirect to %s", from, code, page, to)
			continue
		}
		mustGet(t, o, "/w/fabrikam"+to)
	}
	if code, _ := o.get("/w/nobody/rules"); code != http.StatusNotFound {
		t.Errorf("a workspace that isn't there: %d, want 404", code)
	}
}

// Defaults says how many repositories differ from each default, and its panel
// which ones; whether repositories may change it is asked there, with the
// preview and the rights it always had.
func TestDefaultListsWhoDiffers(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	o.fl.put(apiRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 3}})
	page := mustGet(t, o, "/w/fabrikam/defaults")
	wantIn(t, "how much", featureRow(t, page, "d4"), "1 of 2 changed something here")
	wantIn(t, "how careful", featureRow(t, page, "defaults"), "Same everywhere")

	_, body := o.post("/w/fabrikam/panel/atonce", form("lock", "stricter", "lock_of", "agents", "v", "0"), asPanel)
	wantIn(t, "stale or asked", body, "Keep it as it is")
	page = mustGet(t, o, "/w/fabrikam/defaults?open=atonce")
	wantIn(t, "panel", page, "Can repositories change it?", belowAnything, belowStricter, belowLocked, "Who differs", ">acme/app</a>")
	wantNotIn(t, "panel", page, ">acme/web</a></span>")

	ask := form("lock", "locked", "lock_of", "agents", "v", "0")
	_, body = o.post("/w/fabrikam/panel/atonce", ask, asPanel)
	if len(o.fl.savesMade()) != 0 {
		t.Fatal("the lock was saved before it was confirmed")
	}
	ask.Set("confirm", confirmOf(t, body))
	_, body = o.post("/w/fabrikam/panel/atonce", ask, asPanel)
	saves := o.fl.savesMade()
	if len(saves) != 1 || saves[0].changes[0].Lock != levels.Locked || saves[0].changes[0].Setting != levels.Agents {
		t.Fatalf("saves: %+v\n%s", saves, body)
	}
	wantIn(t, "saved", body, "Saved: ")
	if _, body = o.post("/w/fabrikam/panel/atonce", form("lock", "open", "lock_of", "agents", "v", "0"), asPanel); !strings.Contains(body, "Nothing was ") || len(o.fl.savesMade()) != 1 {
		t.Errorf("a lock changed meanwhile was saved over:\n%s", body)
	}
	if _, body = o.post("/w/fabrikam/panel/atonce", form("lock", "open", "lock_of", "merge", "v", "0"), asPanel); len(o.fl.savesMade()) != 1 {
		t.Errorf("a panel changed another one's lock:\n%s", body)
	}

	m, _ := twoRepoWorkspace(t)
	m.role(acmeMember, http.StatusOK)
	m.perm("write")
	wantNotIn(t, "member", mustGet(t, m, "/w/fabrikam/defaults?open=atonce"), `name="lock"`)
	if code, _ := m.post("/w/fabrikam/panel/atonce", ask); code != http.StatusForbidden || len(m.fl.savesMade()) != 0 {
		t.Errorf("a member's lock: %d, %d saves", code, len(m.fl.savesMade()))
	}
}

// Who does what and When something goes wrong say what is in force.
func TestDefaultsSayWhatIsInForce(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	o.fl.put(apiOrg, levels.StopAfterBreak, levels.Entry{Value: "off"})
	page := mustGet(t, o, "/w/fabrikam/defaults")
	wantIn(t, "when something goes wrong", featureRow(t, page, "d2"), "When main breaks: keep going. When work is stuck: tell me.")
	wantIn(t, "who does what", featureRow(t, page, "d3"), "Every repository starts with builders and reviewers.")
	wantNotIn(t, "who does what", featureRow(t, page, "d3"), "the QA tester", "the improver")
}

// A default set here can go back to Mergepace's own value.
func TestDefaultGoesBack(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	wantNotIn(t, "nothing set", mustGet(t, o, "/w/fabrikam/defaults?open=speed"), "Back to the default")
	o.fl.put(apiOrg, levels.MaxPerHour, levels.Entry{Value: 60})
	// The button names the value the repositories go back to.
	wantIn(t, "set", mustGet(t, o, "/w/fabrikam/defaults?open=speed"), "Back to the default (")
	wantNotIn(t, "set", mustGet(t, o, "/w/fabrikam/defaults?open=speed"), "Use this server&#39;s value", "Use this server's value")
	_, body := o.post("/w/fabrikam/panel/speed", form("turn", "follow", "v.merge.max_per_hour", "1"), asPanel)
	if saves := o.fl.savesMade(); len(saves) != 1 || saves[0].changes[0].Value != nil {
		t.Fatalf("saves %+v\n%s", saves, body)
	}
	// One the workspace holds for its repositories needs a value to hold.
	o, _ = twoRepoWorkspace(t)
	o.fl.put(apiOrg, levels.MaxPerHour, levels.Entry{Value: 60, Lock: levels.Locked})
	wantNotIn(t, "locked", mustGet(t, o, "/w/fabrikam/defaults?open=speed"), "Back to the default")
	o.post("/w/fabrikam/panel/speed", form("turn", "follow", "v.merge.max_per_hour", "1"), asPanel)
	if saves := o.fl.savesMade(); len(saves) != 0 {
		t.Errorf("locked: saves %+v", saves)
	}
}

// asPanel marks a post as made in the side panel.
func asPanel(r *http.Request) *http.Request {
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Target", "panel")
	return r
}

// featureRow is the row of feature id on page.
func featureRow(t *testing.T, page, id string) string {
	t.Helper()
	return textAfter(t, page, `id="feature-`+id+`"`, "</a>")
}

// Everything the old Rules and Team of a workspace saved has a panel reached
// from Defaults, and no row there leads nowhere.
func TestEveryDefaultCanBeSet(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	panelLink := regexp.MustCompile(`hx-get="(/w/fabrikam/panel/([a-z0-9_]+))"`)
	saved := map[levels.Setting]bool{}
	page := mustGet(t, o, "/w/fabrikam/defaults")
	todo, seen := []string{page, mustGet(t, o, "/w/fabrikam/knowledge")}, map[string]bool{}
	for len(todo) > 0 {
		page, todo = todo[0], todo[1:]
		for _, m := range panelLink.FindAllStringSubmatch(page, -1) {
			if seen[m[2]] {
				continue
			}
			seen[m[2]] = true
			code, body := o.getHX(m[1])
			if code != http.StatusOK || !strings.Contains(body, `data-panel="`+m[2]+`"`) {
				t.Errorf("%s: %d\n%s", m[1], code, body)
				continue
			}
			todo = append(todo, body)
			f, _ := featurelist.ByID(m[2])
			if strings.Contains(body, `class="mp-panel-form"`) || m[2] == "addrule" && strings.Contains(body, `id="agent-rules-form"`) {
				for _, set := range f.Settings {
					saved[set] = true
				}
			}
		}
	}
	for _, set := range append(append(rulesSettings(), teamSettings()...), levels.UsageBudgets, levels.AgentRules) {
		if !saved[set] {
			t.Errorf("%s can't be set from Defaults or Knowledge", set)
		}
	}
}

// Projects are groups on Home; a project's address opens Home narrowed to it.
func TestProjectsAreGroupsOnHome(t *testing.T) {
	t.Parallel()
	o, _ := projectsPageSite(t)
	withWebRepo(o)
	page := mainOf(mustGet(t, o, "/w/acme"))
	wantIn(t, "home", page, `<a href="/w/acme/p/`+apiProjectID+`">Mobile app</a></h2>`, "Other repositories</h2>")
	wantIn(t, "the row", featureRow(t, page, "group"), "1 group")
	page = mainOf(mustGet(t, o, "/w/acme?open=group"))
	wantIn(t, "the panel", page, `id="projects"`, "Make a group", `action="/w/acme/projects"`)

	page = mainOf(mustGet(t, o, "/w/acme/p/"+apiProjectID))
	wantIn(t, "a group", page, "<h1>Mobile app</h1>", "acme/app")
	wantNotIn(t, "a group", page, "acme/web</strong>", `id="feature-newws"`)
}

// New workspace never picks an account by itself.
func TestNewWorkspacePicksNoAccount(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", []string{"octo/tool"}, map[string]string{"octo": "1"})
	for _, at := range []string{"/organizations/new", "/w/fabrikam?open=newws"} {
		page := mustGet(t, o, at)
		wantIn(t, at, page, `name="code" value="github.com:1"`, `name="code" value="skip" checked`)
		if n := strings.Count(page, `name="code"`); strings.Count(page, "checked") != 1 || n < 2 {
			t.Errorf("%s: %d choices, want only the last one picked", at, n)
		}
	}
}

// The People page says what each role may do, in the design's words, and
// lists everyone once with their role and where it comes from.
func TestRolesSayWhatTheyMayDo(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"cat","role":"member"}`); code != http.StatusOK {
		t.Fatalf("give cat a role: %d %v", code, out)
	}
	_, page := ps.page("owner", http.MethodGet, "/w/acme/people", nil)
	wantIn(t, "roles", page, "Sees names, numbers, settings and task titles, never code.", "Also groups repositories.",
		"Also makes rules stricter and invites people.", "Also gives every role and renames the workspace.",
		"Taking work, pausing agents, merging and loosening a rule always need access on GitHub.")
	wantIn(t, "an old link to the form", featureRow(t, page, "people"), `data-parts="invite"`)
	if n := strings.Count(page, `<ul class="ui-rows" aria-labelledby="people-title">`); n != 1 {
		t.Errorf("%d lists of people, want 1", n)
	}
	if n := strings.Count(mainOf(page), ">People</h2>"); n != 1 {
		t.Errorf("%d cards called People, want 1", n)
	}
	_, card, _ := strings.Cut(page, `id="people"`)
	card, _, _ = strings.Cut(card, "</section>")
	wantIn(t, "the card", card, `id="feature-people"`)
	_, list, _ := strings.Cut(page, `aria-labelledby="people-title">`)
	list, _, _ = strings.Cut(list, "</section>")
	wantIn(t, "the list", list, "cat", "Member", "Remove")
}

// Home's number is how many items it lists under Needs you: the lines about
// the monthly cap are there, and not among them.
func TestHomeCountsWhatItLists(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	now := time.Now()
	needs := []orgNeed{{Text: "acme/app: look at 1", Link: "/r/acme/app/today"}, {Text: "acme/app: look at 2", Link: "/r/acme/app/today"}}
	o.app.orgLast.put("acme/app", orgRow{Name: "acme/app", Link: "/r/acme/app", Going: goingOK, hasData: true, needs: 2}, needs, now)
	o.app.orgLast.put("acme/web", orgRow{Name: "acme/web", Link: "/r/acme/web", Going: goingOK, hasData: true}, nil, now)
	o.app.OrgCapState = func(_ context.Context, org string, _ time.Time) orglimits.CapState {
		return orglimits.CapState{Org: org, Cap: 100, Used: 85, Near: true, MonthEnd: now.Add(48 * time.Hour)}
	}
	page := mainOf(mustGet(t, o, "/w/fabrikam"))
	wantIn(t, "the cap", page, "has used 85 of 100 merged agent pull requests", `href="/w/fabrikam/settings?open=plan"`)
	if n := strings.Count(page, "of 100 merged agent pull requests"); n != 1 {
		t.Errorf("the cap is on Home %d times, want once", n)
	}
	wantIn(t, "the line", page, "2 repositories. 2 things need you.")
	_, list, ok := strings.Cut(page, `id="needs-you"`)
	if !ok {
		t.Fatalf("no Needs you on Home:\n%s", page)
	}
	list, _, _ = strings.Cut(list, "</section>")
	if n := strings.Count(list, `<li class="ui-row"`); n != 2 || strings.Contains(list, "merged agent pull requests") {
		t.Errorf("%d items under Needs you, want 2 and no cap:\n%s", n, list)
	}
	wantIn(t, "its number", page, `Needs you <span class="mp-count">2</span>`)
}

// A workspace with no connected account can still be named, deleted and
// connected, and says what People waits for.
func TestWorkspaceWithoutAccountWorks(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b9", Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	for id, want := range map[string]string{"ws1": `value="Fresh"`, "ws2": "No account is connected yet.", "ws5": "Type Fresh to delete it"} {
		wantIn(t, id, mustGet(t, o, "/w/fresh/settings?open="+id), `data-panel="`+id+`"`, want)
		if code, body := o.getHX("/w/fresh/panel/" + id); code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s alone: %d\n%s", id, code, body)
		}
	}
	page := mustGet(t, o, "/w/fresh/settings")
	wantNotIn(t, "rows that need an account", page, `id="feature-ws4"`, `id="feature-plan"`)
	wantIn(t, "people", mustGet(t, o, "/w/fresh/people"), "octo", "Owner", "Connect an account")
	if code, _ := o.getHX("/w/fresh/panel/speed"); code != http.StatusNotFound {
		t.Errorf("a default with nothing connected: %d, want 404", code)
	}
}

// A usage budget's amounts are usage: a panel shows them only to those who
// may see usage, as the old page did.
func TestBudgetPanelHidesAmounts(t *testing.T) {
	t.Parallel()
	budget := levels.Entry{Value: weekly(7_000_000)}
	o, _ := newOrgPageSite(t, "", nil, nil)
	o.fl.put(apiOrg, levels.UsageBudgets, budget)
	wantIn(t, "admin", mustGet(t, o, "/w/fabrikam/defaults?open=budget"), `name="usage_budgets" value="7`)
	o, _ = newOrgPageSite(t, "", nil, nil)
	o.fl.put(apiOrg, levels.UsageBudgets, budget)
	o.role(acmeMember, http.StatusOK)
	o.perm("read")
	page := mustGet(t, o, "/w/fabrikam/defaults?open=budget")
	wantIn(t, "reader", page, budgetHiddenText)
	_, row, _ := strings.Cut(mustGet(t, o, "/w/fabrikam/defaults?open=d4"), "The most tokens your agents may use in a day or a week.")
	row, _, _ = strings.Cut(row, "Open</a>")
	wantIn(t, "reader's row", row, budgetHiddenText)
	wantNotIn(t, "reader's row", row, "None")
	wantNotIn(t, "reader", page, "7000000", "7M", `name="usage_budgets" value="7`, `name="lock"`)
}
