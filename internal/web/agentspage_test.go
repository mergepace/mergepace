package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

// The Agents page (agentspage.go): turning a job on gives an agent the job,
// the issue sorter gets an agent of its own, and the first day shows one thing.

// getTeam is a page of acme/app's agents with every panel that lists or adds
// something after it, as each opens from its row: what one page held before
// the lean pages.
func getTeam(t *testing.T, c *http.Client, address string) (int, string) {
	t.Helper()
	code, out := get(t, c, address)
	base, query, _ := strings.Cut(address, "/agents")
	query, _, _ = strings.Cut(query, "#")
	for _, id := range []string{"builders", "reviewers", "planner", "connections", "addagent", "z_team", "z_known", "keys"} {
		req, _ := http.NewRequest(http.MethodGet, base+"/panel/"+id+query, nil)
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		out += readAll(t, resp)
	}
	return code, out
}

// getPanel is one panel of acme/app, as its row opens it.
func getPanel(t *testing.T, c *http.Client, site, id string) string {
	t.Helper()
	code, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("panel %s: %d", id, code)
	}
	return body
}

// getForms is the page with the forms it held before the lean pages, which
// still save for a page that was open: a press that changes nothing answers
// with them.
func getForms(t *testing.T, c *http.Client, address string) (int, string) {
	t.Helper()
	site, query, _ := strings.Cut(address, "/r/acme/app/agents")
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/agents/usage"+strings.TrimSuffix(query, "#how-much"), strings.NewReader("nothing=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return http.StatusOK, readAll(t, resp)
}

// jobSite is panelSite with connections, and the real dispatcher over the
// server's own facts.
type jobSite struct {
	*panelSite
	db   *fakeLaunchers
	kind *launcher.Fake
	run  func() []launcher.Start
}

func newJobSite(t *testing.T, ls ...launcher.Launcher) *jobSite {
	t.Helper()
	p := newPanelSite(t)
	j := &jobSite{panelSite: p, db: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, kind: &launcher.Fake{KindName: "pasted", Pasted: true}}
	kinds := new(launcher.Registry)
	kinds.Register(j.kind)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	p.app.Launch.Store, p.app.Launch.Sealer, p.app.Launch.Kinds = j.db, sealer, kinds
	for _, l := range ls {
		l.Repo, l.Kind, l.URL, l.Created, l.CreatedBy = "acme/app", "pasted", fakeURL+l.ID, time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), "octo"
		l.Sealed = sealer.Seal(l.ID, "tok-xyz")
		j.db.saved[l.ID] = l
	}
	p.app.Deploys = &deployFacts{}
	runner := &dispatch.Runner{RepoFacts: func(ctx context.Context, repo string) (dispatch.RepoFacts, error) {
		// Only what the settings and the saved facts say about jobs: the
		// repository itself has no work.
		f := dispatch.RepoFacts{Repo: repo, PaceTarget: 3, LastMerge: time.Now().Add(-time.Minute)}
		cfg, err := p.app.repoConfigSaved(ctx, repo)
		if err != nil {
			return f, err
		}
		f.QALevel, f.SecurityLevel, f.TriageLevel, f.TriageDaily = cfg.QALevel(), cfg.SecurityLevel(), cfg.TriageLevel(), 4
		p.app.qaFacts(ctx, repo, &f, cfg)
		p.app.securityFacts(ctx, repo, &f, p.app.Events.Recent(repo, events.KeepPerRepo))
		if f.TriageLevel == config.TriageOn {
			f.TriageAsked = []int{20}
		}
		return f, nil
	}, Store: pausedRunStore{j.db}, Kinds: kinds, Sealer: sealer, Hold: p.app.StartsHold}
	j.run = func() []launcher.Start {
		t.Helper()
		j.db.mu.Lock()
		n := len(j.db.starts)
		j.db.mu.Unlock()
		if err := runner.Run(context.Background(), "acme/app"); err != nil {
			t.Fatal(err)
		}
		j.db.mu.Lock()
		defer j.db.mu.Unlock()
		return slices.Clone(j.db.starts[n:])
	}
	return j
}

func (j *jobSite) roles(id string) []launcher.Role {
	j.db.mu.Lock()
	defer j.db.mu.Unlock()
	return j.db.saved[id].Serves()
}

// due makes a job's next run due: a deploy, a risky merge a while ago.
func (j *jobSite) due(at time.Time) {
	_ = j.app.Deploys.(*deployFacts).SaveDeployFact(context.Background(), deploy.Fact{Repo: "acme/app", Deployed: true, DeployedAt: at, URL: "https://staging.example.com/"})
	j.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.RiskyMerged, At: at})
}

func builderAgent(id string) launcher.Launcher {
	return launcher.Launcher{ID: id, Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder}, RunsAs: "octo"}
}

func failSaves(h *histLevels, on bool) {
	h.fakeLevels.mu.Lock()
	h.fakeLevels.saveFail = on
	h.fakeLevels.mu.Unlock()
}

func startsOf(list []launcher.Start, role launcher.Role) int {
	n := 0
	for _, s := range list {
		if s.Role == role {
			n++
		}
	}
	return n
}

func TestTurnOnQATesterGivesItsJob(t *testing.T) {
	t.Parallel()
	turnOnGivesTheJob(t, "qa", config.QAAfterDeploy, levels.QA, launcher.RoleQA)
}

func TestTurnOnSecurityReviewerGivesItsJob(t *testing.T) {
	t.Parallel()
	turnOnGivesTheJob(t, "security", config.SecurityRiskyMerges, levels.Security, launcher.RoleSecurity)
}

func turnOnGivesTheJob(t *testing.T, id, value string, set levels.Setting, role launcher.Role) {
	j := newJobSite(t, builderAgent("l-a"), builderAgent("l-b"))
	j.due(time.Now().Add(-time.Hour))
	if got := startsOf(j.run(), role); got != 0 {
		t.Fatalf("off: %d starts", got)
	}
	panel := j.open(id)
	has(t, panel, "Who runs it?", `name="who" value="l-a" checked`, `name="who" value="l-b"`)

	// It asks first, and says that the agent gets the job; nothing is saved.
	form := panelForm(panel)
	form.Set(id, value)
	form.Set("who", "l-b")
	_, _, ask := j.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
	has(t, ask, `class="ui-looser"`, "It starts "+connRoleGroup(role)+" too.")
	if j.saved(set) != nil || slices.Contains(j.roles("l-b"), role) {
		t.Fatalf("saved before the yes: %v %v", j.saved(set), j.roles("l-b"))
	}
	_, _, done := j.hx(http.MethodPost, "/r/acme/app/panel/"+id, panelUseIt(ask))
	has(t, done, "Saved", `id="feature-`+id+`"`)
	lacks(t, done, "No agent does it")
	if j.saved(set) != value || !slices.Equal(j.roles("l-b"), []launcher.Role{launcher.RoleBuilder, role}) || slices.Contains(j.roles("l-a"), role) {
		t.Fatalf("saved %v, l-b %v, l-a %v", j.saved(set), j.roles("l-b"), j.roles("l-a"))
	}
	starts := j.run()
	if startsOf(starts, role) != 1 || starts[0].LauncherID != "l-b" {
		t.Fatalf("starts %+v, want one through l-b", starts)
	}

	// Undo turns it off and takes the job away again.
	_, _, undone := j.hx(http.MethodPost, "/r/acme/app/panel/"+id, url.Values{"undo": {panelUndoRe.FindStringSubmatch(done)[1]}})
	if strings.Contains(undone, `class="ui-looser"`) {
		_, _, undone = j.hx(http.MethodPost, "/r/acme/app/panel/"+id, panelUseIt(undone))
	}
	has(t, undone, "back as it was")
	if v := j.saved(set); v != nil && v != "off" || slices.Contains(j.roles("l-b"), role) {
		t.Fatalf("after Undo: %v, %v", v, j.roles("l-b"))
	}
}

// Both or neither: when the setting can't be saved, the agent doesn't keep the
// job; when the agent changed meanwhile, the setting isn't saved.
func TestTurnOnSavesBothOrNeither(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	yes := func(id, value string) url.Values {
		form := panelForm(j.open(id))
		form.Set(id, value)
		_, _, ask := j.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
		return panelUseIt(ask)
	}
	form := yes("qa", config.QADaily)
	j.db.beforeRoles = func() { j.db.beforeRoles = nil; failSaves(j.hl, true) }
	_, _, body := j.hx(http.MethodPost, "/r/acme/app/panel/qa", form)
	failSaves(j.hl, false)
	has(t, body, "Nothing was saved")
	if j.saved(levels.QA) != nil || !slices.Equal(j.roles("l-a"), []launcher.Role{launcher.RoleBuilder}) {
		t.Fatalf("the setting failed: %v, %v", j.saved(levels.QA), j.roles("l-a"))
	}

	form = yes("security", config.SecurityWeekly)
	j.db.beforeRoles = func() {
		j.db.beforeRoles = nil
		_, _ = j.db.set("acme/app", "l-a", func(l *launcher.Launcher) {
			l.Roles = []launcher.Role{launcher.RoleBuilder, launcher.RolePlanner}
		})
	}
	_, _, body = j.hx(http.MethodPost, "/r/acme/app/panel/security", form)
	has(t, body, "Nothing was saved", "changed since you opened this")
	if j.saved(levels.Security) != nil || slices.Contains(j.roles("l-a"), launcher.RoleSecurity) {
		t.Fatalf("the agent changed: %v, %v", j.saved(levels.Security), j.roles("l-a"))
	}
}

// Only those who may change the setting and the agent's jobs turn it on; an
// agent of nobody's can't be given it.
func TestTurnOnNeedsAnAgentThatMay(t *testing.T) {
	t.Parallel()
	alone := builderAgent("l-t")
	alone.Role, alone.Roles = launcher.RoleTriage, []launcher.Role{launcher.RoleTriage}
	j := newJobSite(t, alone)
	panel := j.open("qa")
	has(t, panel, "Add an agent", "role=qa")
	lacks(t, panel, "Turn on", `value="l-t"`)
	for who, want := range map[string]string{"": "no connected agent can take this job yet", "l-t": "no connected agent can take this job yet", "l-x": "no connected agent can take this job yet"} {
		_, _, body := j.hx(http.MethodPost, "/r/acme/app/panel/qa", url.Values{"qa": {"daily"}, "was.qa": {"off"}, "v.qa": {"0"}, "who": {who}})
		has(t, body, want)
	}
	j.setPerm("write")
	_, _, body := j.hx(http.MethodPost, "/r/acme/app/panel/qa", url.Values{"qa": {"daily"}, "who": {"l-t"}})
	has(t, body, "Nothing was saved")
	if j.saved(levels.QA) != nil || !slices.Equal(j.roles("l-t"), []launcher.Role{launcher.RoleTriage}) {
		t.Fatalf("saved %v, roles %v", j.saved(levels.QA), j.roles("l-t"))
	}
}

func TestTriageNeedsItsOwnAgent(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	panel := j.open("sorter")
	has(t, panel, "Add a read-only agent", "/panel/addagent?role=triage", "text from strangers")
	lacks(t, panel, "Turn on", `value="l-a"`)

	// Naming an agent that builds is refused, with why.
	for _, who := range []string{"l-a", ""} {
		_, _, body := j.hx(http.MethodPost, "/r/acme/app/panel/sorter", url.Values{"triage": {"on"}, "was.triage": {"off"}, "v.triage": {"0"}, "who": {who}})
		has(t, body, "needs an agent of its own that can only read")
	}
	// So is giving it the job under Connections, beside its own or instead.
	v := connVersion(j.db.saved["l-a"], false)
	for _, roles := range [][]string{{"builder", "triage"}, {"triage"}} {
		_, _, body := j.hx(http.MethodPost, "/r/acme/app/agents/launcher-change", url.Values{"launcher": {"l-a"}, "v": {v}, "tier": {"standard"}, "role": roles})
		has(t, body, "needs an agent of its own that can only read")
	}
	if j.saved(levels.Triage) != nil || !slices.Equal(j.roles("l-a"), []launcher.Role{launcher.RoleBuilder}) {
		t.Fatalf("saved %v, roles %v", j.saved(levels.Triage), j.roles("l-a"))
	}

	// Add an agent opens with that job picked, and says to give it read only.
	_, _, add := j.hx(http.MethodGet, "/r/acme/app/panel/addagent?role=triage", nil)
	has(t, add, "can only read your code")

	// With an agent of its own it turns on, and the dispatcher starts it.
	own := builderAgent("l-t")
	own.Repo, own.Kind, own.URL, own.Role, own.Roles = "acme/app", "pasted", fakeURL+"l-t", launcher.RoleTriage, nil
	own.Sealed = j.app.Launch.Sealer.Seal("l-t", "tok-xyz")
	if err := j.db.SaveLauncher(context.Background(), own); err != nil {
		t.Fatal(err)
	}
	has(t, j.open("sorter"), "Turn on")
	j.save("sorter", nil)
	starts := j.run()
	if j.saved(levels.Triage) != "on" || startsOf(starts, launcher.RoleTriage) != 1 || starts[0].LauncherID != "l-t" {
		t.Fatalf("saved %v, starts %+v", j.saved(levels.Triage), starts)
	}
}

func TestTurnOffStopsStarts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, on string
		set    levels.Setting
		role   launcher.Role
	}{
		{"qa", config.QAAfterDeploy, levels.QA, launcher.RoleQA},
		{"security", config.SecurityRiskyMerges, levels.Security, launcher.RoleSecurity},
		{"sorter", "on", levels.Triage, launcher.RoleTriage},
	} {
		t.Run(c.id, func(t *testing.T) {
			t.Parallel()
			l := builderAgent("l-a")
			if c.id == "sorter" {
				l.Role, l.Roles = c.role, nil
			}
			j := newJobSite(t, l)
			j.save(c.id, url.Values{string(c.set): {c.on}})
			j.due(time.Now().Add(-time.Hour))
			panel := j.open(c.id)
			form := panelForm(panel)
			form.Set("turn", "off")
			_, _, off := j.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, form)
			has(t, off, "keeps the job")
			if got := startsOf(j.run(), c.role); got != 0 {
				t.Fatalf("turned off, and %d started", got)
			}
			if !slices.Contains(j.roles("l-a"), c.role) {
				t.Fatal("its job went without a word")
			}
			// The same facts start one while it is on.
			j.save(c.id, url.Values{string(c.set): {c.on}})
			if got := startsOf(j.run(), c.role); got != 1 {
				t.Fatalf("turned on again: %d starts, want 1", got)
			}
		})
	}
}

func TestFirstDayShowsOneThing(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	_, page := get(t, j.c, j.srv.URL+"/r/acme/app/agents")
	main := page[strings.Index(page, `<main`):strings.Index(page, `</main>`)]
	has(t, main, "Connect an agent", "/panel/addagent", ">Now</h2>", "Nobody is working")
	// The settings are below it, folded and closed, so limits can be set first.
	fold := strings.Index(main, `<details class="ui-fold" id="agents-settings">`)
	if fold < 0 || strings.Contains(main[fold:fold+60], " open") {
		t.Fatalf("the settings must be in a closed fold:\n%s", main)
	}
	has(t, main[fold:], "How much", "Access keys")
	lacks(t, main[:fold], `class="mp-feature"`, "Add an agent")
	if n := len(regexp.MustCompile(`<(a|button) `).FindAllString(main[strings.Index(main, `id="agents"`):fold], -1)); n != 1 {
		t.Fatalf("%d things to press, want 1:\n%s", n, main)
	}

	// One agent that called in, or one connection, and every row is there.
	agentSeen(t, j.app, "octo/builder")
	_, page = get(t, j.c, j.srv.URL+"/r/acme/app/agents")
	has(t, page, "Who does what", "How much", "Set up", `id="feature-builders"`, `id="feature-perfolder"`, `id="feature-connections"`, `id="feature-keys"`)
	lacks(t, page, "No agent is connected")
}

// The page's old address, and what its links said, lead to the page with the
// panel they are about.
func TestTeamAddressOpensAgents(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	resp, err := j.c.Get(j.srv.URL + "/r/acme/app/team?add=routine")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/r/acme/app/agents?add=routine" {
		t.Fatalf("%d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for q, panel := range map[string]string{"?add=routine": "addagent", "?where=ci": "addagent", "?role=triage": "addagent", "?team=small": "z_team", "?open=older-agents": "builders", "?open=limits": "limits", "": ""} {
		_, page := get(t, j.c, j.srv.URL+"/r/acme/app/agents"+q)
		if got := strings.Contains(page, `data-panel="`+panel+`"`); got != (panel != "") {
			t.Errorf("%q: panel %q open %v", q, panel, got)
		}
	}
}

// Only agents you know: turning it on accepts those seen here, turning it off
// asks first, both in the panel.
func TestOnlyKnownAgentsInItsPanel(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	note := func(name string) {
		agentSeen(t, j.app, name)
		j.app.SeenAgents.Forget("acme/app")
	}
	note("octo/builder")
	form := url.Values{"panel": {"/r/acme/app/panel/z_known"}, "on": {"1"}}
	has(t, j.open("z_known"), "octo/builder", "Turn on")
	_, _, body := j.hx(http.MethodPost, "/r/acme/app/agents/only-known", form)
	has(t, body, `data-panel="z_known"`, "<strong>Yes</strong>", "Turn off")
	note("octo/late")
	has(t, j.open("z_known"), "not accepted yet", `Accept<span class="sr-only"> octo/late</span>`)
	_, _, ask := j.hx(http.MethodGet, "/r/acme/app/panel/z_known?off=1", nil)
	has(t, ask, `class="ui-looser"`, "octo/late")
	if !j.app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatal("turned off before the yes")
	}
	_, _, body = j.hx(http.MethodPost, "/r/acme/app/agents/only-known", panelUseIt(ask))
	has(t, body, `data-panel="z_known"`, "<strong>No</strong>")
	if j.app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatal("still on")
	}
}

// A value set here goes back to the workspace's in its panel, with Undo.
func TestPanelUsesTheWorkspaceValueAgain(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	j.hl.setWorkspace(levels.ReviewRounds, levels.Entry{Value: 2})
	j.app.LevelsChanged()
	lacks(t, j.open("limits"), "Use the workspace's value")
	j.save("limits", url.Values{"review_rounds": {"5"}})
	panel := j.open("limits")
	has(t, panel, "Use the workspace's value")
	v := regexp.MustCompile(`name="v.review_rounds" value="(\d+)"`).FindStringSubmatch(panel)
	form := url.Values{"turn": {"follow"}, "v.review_rounds": {v[1]}}
	_, _, body := j.hx(http.MethodPost, "/r/acme/app/panel/limits", form)
	if strings.Contains(body, `class="ui-looser"`) {
		_, _, body = j.hx(http.MethodPost, "/r/acme/app/panel/limits", panelUseIt(body))
	}
	has(t, body, "now the workspace's value", `name="review_rounds" value="2" checked`)
	if got := j.saved(levels.ReviewRounds); got != nil {
		t.Fatalf("still its own: %v", got)
	}
}

// Add an agent says where a key goes: an agent's own key stays with the
// agent; a key for the AI helper is added under AI helper, with a link.
func TestAddAgentSaysWhereAModelKeyGoes(t *testing.T) {
	t.Parallel()
	j := newJobSite(t)
	_, _, add := j.hx(http.MethodGet, "/r/acme/app/panel/addagent", nil)
	has(t, add, "An agent's own key stays on your computer or in your CI's secrets", `href="/w/acme/model-key"`, "under AI helper")
}
