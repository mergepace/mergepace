package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// Picking a ready-made team asks for the page with the answer a radio sends,
// and swaps in the block it finds there: with script and without.
func TestTeamPickFindsItsBlock(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	panel := j.open("z_team")
	m := regexp.MustCompile(`<input type="radio" name="(answer)" value="([^"]+)" hx-get="([^"]+)"`).FindStringSubmatch(panel)
	if m == nil {
		t.Fatalf("no answer asks before saving:\n%s", panel)
	}
	at := m[3] + "?" + m[1] + "=" + m[2]
	_, _, hx := j.hx(http.MethodGet, at, nil)
	_, plain := get(t, j.c, j.srv.URL+at)
	for how, body := range map[string]string{"script": hx, "no script": html.UnescapeString(plain)} {
		if !strings.Contains(body, `id="team"`) || !strings.Contains(body, "Set up your team as ") || !strings.Contains(body, `name="confirm"`) {
			t.Errorf("%s: %s has no team to swap in:\n%s", how, at, body)
		}
	}
}

// An agent seen here before doesn't do a job Mergepace starts agents for: the
// panel doesn't say so, and the answer it picks first can be saved.
func TestAnAgentSeenBeforeIsNoConnection(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	now := time.Now()
	j.app.Tokens, _ = agenttoken.NewSigner(testKey)
	_, key, err := j.app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: "acme/app"}}, string(launcher.RoleQA), "octo", 1, "group-1", now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.app.Issued.AddNamed(key, "laptop", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	old := agents.Agent{Name: "octo/tester", Via: agents.ViaKey, KeyID: key.Nonce, FirstSeen: now.Add(-time.Hour), LastSeen: now}
	if _, err := j.app.SeenAgents.Store.NoteAgent(context.Background(), "acme/app", old); err != nil {
		t.Fatal(err)
	}
	j.app.SeenAgents.Forget("acme/app")
	panel := j.open("qa")
	has(t, panel, "octo/tester")
	lacks(t, panel, "The agent that does it now", `value="already"`)
	has(t, panel, `name="who" value="l-a" checked`)
	j.save("qa", url.Values{"qa": {config.QADaily}})
	if j.saved(levels.QA) != config.QADaily || !slices.Contains(j.roles("l-a"), launcher.RoleQA) {
		t.Fatalf("saved %v, roles %v", j.saved(levels.QA), j.roles("l-a"))
	}
}

// Testing a connection from Builders asks for that panel's list every few
// seconds: it holds what the panel does, not an error.
func TestBuildersListIsThePanels(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	j.app.WaitTeamReads()
	panel := j.open("builders")
	_, _, list := j.hx(http.MethodGet, "/r/acme/app/agents/list?of=builders", nil)
	has(t, list, `id="yours-card"`, "Are there enough?", `id="launcher-l-a"`)
	const no = "Couldn't work out what this repository needs"
	if strings.Contains(list, no) != strings.Contains(panel, no) {
		t.Errorf("the panel and its list disagree:\n%s", list)
	}
	lacks(t, list, no)
}

// No panel of the page waits for the code host.
func TestAgentsPanelsDontWaitForTheHost(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	sh := stallRouter(t, app)
	getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	sh.on()
	defer sh.free()
	forgetTeamFacts(app) // as after a restart
	*app.agentsPlanCache() = agentsPlans{}
	app.Router.Invalidate("acme/app")
	client := *c
	for _, id := range []string{"addagent", "z_team", "builders", "connections"} {
		// The host answers nothing until the end of the test, so a panel that
		// waits for it never comes.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/r/acme/app/panel/"+id, nil)
		req.Header.Set("HX-Request", "true")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("%s waits for the code host: %v", id, err)
		}
		body := readAll(t, resp)
		cancel()
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `data-panel="`+id+`"`) {
			t.Errorf("%s: %d\n%s", id, resp.StatusCode, body)
		}
	}
}

// "Add" beside a job with no agent opens the form for that job, and a refusal
// there keeps it.
func TestAddForAMissingJobKeepsTheJob(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	if got := addFor("acme/app", launcher.RoleQA); got != "/r/acme/app/agents?open=addagent&role=qa" {
		t.Fatalf("Add: %q", got)
	}
	cfg := config.Default()
	cfg.QA = config.QADaily
	j.app.Deploys = &deployFacts{}
	if miss := j.app.qaMissing(context.Background(), "acme/app", cfg, nil); len(miss) != 2 || miss[0].Add != "/r/acme/app/agents?open=qa" || miss[1].Add != "/r/acme/app/agents?open=addagent&role=qa" {
		t.Fatalf("missing: %+v", miss)
	}
	srv, app, h, c, _, _ := routineSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	forgetPerms(app)
	code, _, body := postRoutine(t, c, srv.URL, "", url.Values{"role": {"triage"}})
	if code != http.StatusForbidden {
		t.Fatalf("someone with write access added an agent: %d", code)
	}
	has(t, body, "It reads text from strangers, so it gets this one job.")
}

// Saving a team one of whose jobs has no agent goes on to Add an agent, and
// what was saved comes along with Undo.
func TestTeamSavedShowsWhereItGoesOn(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	_, page := get(t, j.c, j.srv.URL+"/r/acme/app/agents?open=addagent&role=planner&team=saved&was=just_me")
	j.save("planner", url.Values{"planner": {config.PlannerQuestions}})
	_, after := get(t, j.c, j.srv.URL+"/r/acme/app/agents?open=addagent&role=planner&team=saved&was=just_me")
	has(t, page, `data-panel="addagent"`)
	has(t, after, `data-panel="addagent"`, "Saved: Just me →", ">Undo</a>")
}

// Giving an agent a job asks for the right to change that agent, also of
// someone who may change the setting.
func TestGivingAJobAsksForTheAgentToo(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	j.setPerm("write")
	r := httptest.NewRequest(http.MethodPost, "/r/acme/app/panel/qa", nil)
	at, _ := url.Parse(j.srv.URL)
	for _, ck := range j.c.Jar.Cookies(at) {
		r.AddCookie(ck)
	}
	sp := panelSpot{repo: "acme/app", base: repoPath("acme/app")}
	f, ok := sp.feature(j.app, "qa")
	if !ok {
		t.Fatal("no QA tester")
	}
	p := &panelSave{panelValues: readPanelValues(r.Context(), j.app, r, sp), f: f}
	job, why, code := p.jobFor(url.Values{"who": {"l-a"}}, []panels.Change{{}})
	if job != nil || code != http.StatusForbidden || !strings.Contains(why, "Only the admins of acme/app") {
		t.Fatalf("job %v, %d %q", job, code, why)
	}
}

// Turning a job on changes the agent's jobs and nothing else of it, and wakes
// the dispatcher.
func TestGivingAJobChangesNothingElse(t *testing.T) {
	t.Parallel()
	l := builderAgent("l-a")
	l.Tier = "strong"
	j := newJobSite(t, l)
	woken := make(chan string, 10)
	j.app.Launch.Kick = func(repo string) { woken <- repo }
	was := j.db.saved["l-a"]
	j.save("qa", url.Values{"qa": {config.QADaily}})
	now := j.db.saved["l-a"]
	if !now.ServesRole(launcher.RoleQA) {
		t.Fatalf("roles %v", now.Serves())
	}
	now.Role, now.Roles = was.Role, was.Roles
	if a, b := fmt.Sprintf("%+v", was), fmt.Sprintf("%+v", now); a != b {
		t.Errorf("more than its jobs changed:\n%s\n%s", a, b)
	}
	select {
	case repo := <-woken:
		if repo != "acme/app" {
			t.Errorf("woke %q", repo)
		}
	default:
		t.Error("the dispatcher wasn't woken")
	}
}

// A key just made is on the answer that made it, and no panel read shows it,
// nor what a connection keeps.
func TestNoAgentsPanelHoldsASecret(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	j.app.Tokens, _ = agenttoken.NewSigner(testKey)
	j.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	postAgentsForm(t, j.c, j.srv.URL, "/connect/tokens", "", url.Values{"repo": {"acme/app"}, "name": {"laptop"}})
	key := regexp.MustCompile(`\b` + agenttoken.Prefix)
	for _, f := range featurelist.All() {
		if f.Page != featurelist.Agents {
			continue
		}
		_, _, body := j.hx(http.MethodGet, "/r/acme/app/panel/"+f.ID, nil)
		if key.MatchString(body) || strings.Contains(body, "tok-xyz") || strings.Contains(body, string(j.db.saved["l-a"].Sealed)) {
			t.Errorf("%s holds a secret", f.ID)
		}
	}
}

// TestAgentsPassBrowser opens the page and its larger panels with agents in
// them on a phone and a desktop, in both themes (e2e/phone.mjs). It runs only
// with MERGEPACE_E2E=1 (e2e/README.md).
func TestAgentsPassBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"), builderAgent("l-b"))
	if _, err := j.app.SeenAgents.Store.NoteAgent(t.Context(), "acme/app", agents.Agent{Name: "octo/builder", Via: agents.ViaKey, FirstSeen: time.Now(), LastSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
	const at = "/r/acme/app/agents"
	browserPass(t, j.srv.URL, []phonePage{{"Agents", at, true}, {"Agents builders", at + "?open=builders", true}, {"Agents qa", at + "?open=qa", true},
		{"Agents connections", at + "?open=connections", true}, {"Agents team", at + "?open=z_team", true}, {"Agents limits", at + "?open=limits", true}},
		"E2E_COOKIE="+cookieLine(j.srv.URL, j.c))
}
