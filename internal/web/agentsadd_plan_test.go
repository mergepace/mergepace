package web

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// The top of the screen: the plan's lines with Add for a gap, "Everything it
// needs is connected" without one, and a plain line when it can't be made.
func TestAgentsScreenPlanTop(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	_, b := getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	if app.Router == nil {
		if !strings.Contains(b, "Couldn't work out what this repository needs") {
			t.Errorf("no router and no plain line:\n%s", b)
		}
		return
	}
	if !strings.Contains(b, "Everything it needs is connected") && !strings.Contains(b, `class="button" href="/r/acme/app/agents?`) {
		t.Errorf("neither connected nor a gap with Add:\n%s", b)
	}

	// A known gap: free strong tasks, room for one agent by the pace, and
	// no agent connected. Its line says what is missing and has an Add link
	// that opens the routine; the computer form is filled in from the plan.
	settleBackground(t, app) // the first page's access check still reads the router
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Router = &route.Router{Src: gapSource{Source: app.Router.Src}, Leases: app.Router.Leases, Config: app.Router.Config, ConfigFor: app.Router.ConfigFor, Now: time.Now}
	forgetTeamFacts(app)
	_, b = getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	m := regexp.MustCompile(`<a class="button ui-act" href="([^"]*)">Add</a>`).FindStringSubmatch(b)
	if m == nil || strings.Contains(b, "Everything it needs is connected") {
		t.Fatalf("no Add link for the gap:\n%s", b)
	}
	u, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/r/acme/app/agents" || q.Get("open") != "addagent" || q.Has("role") || q.Has("tier") || q.Has("slots") {
		t.Fatalf("Add link %s: want the routine, with no role, tier or slots", u)
	}
	if !strings.Contains(b, "No strong builder launcher</span>") {
		t.Errorf("the plan line doesn't say what is missing, or sends to the tab it is on:\n%s", b)
	}
	_, b = get(t, c, srv.URL+onTeam(u.RequestURI()))
	if !strings.Contains(b, `<div id="add-steps">`) {
		t.Errorf("the Add link doesn't open the box:\n%s", b)
	}
	_, b = getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, `name="tier" value="strong" checked`) || strings.Contains(b, `name="tier" value="standard" checked`) || !regexp.MustCompile(`name="slots"[^>]*value="1"`).MatchString(b) {
		t.Errorf("Add agents isn't filled in from the link (strong only, 1 slot):\n%s", b)
	}
}

// A gap bigger than a line can ask for: with a pace target above the most
// slots a line may ask for, and as many free tasks, the Add link and the
// filled-in "Add agents" ask for that most (setupSlotsMax), not the gap.
func TestAgentsScreenSlotsCapped(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	if app.Router == nil {
		t.Skip("no router")
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	want := setupSlotsMax + 2
	cfg := app.Router.Config
	cfg.Pace.MinAgents, cfg.Pace.MaxAgents = want, want
	app.Router = &route.Router{Src: gapSource{Source: app.Router.Src, tasks: want}, Leases: app.Router.Leases, Config: cfg, Now: time.Now}
	_, b := getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, "Builders: 0 working of "+strconv.Itoa(want)+" needed ("+strconv.Itoa(want)+" strong)") {
		t.Fatalf("the plan doesn't miss %d strong builders:\n%s", want, b)
	}
	m := regexp.MustCompile(`<a class="button ui-act" href="([^"]*)">Add</a>`).FindStringSubmatch(b)
	if m == nil {
		t.Fatalf("no Add link for the gap:\n%s", b)
	}
	if !strings.Contains(html.UnescapeString(m[1]), "open=addagent") {
		t.Fatalf("Add link %s doesn't open the routine", m[1])
	}
	slots := regexp.MustCompile(`name="slots"[^>]*value="` + strconv.Itoa(setupSlotsMax) + `"`)
	if !slots.MatchString(b) {
		t.Errorf("Add agents isn't filled in with %d slots from the plan:\n%s", setupSlotsMax, b)
	}
}

// gapSource is a code host with free strong tasks: tasks of them, or two
// when tasks is 0.
type gapSource struct {
	route.Source
	tasks int
}

func (g gapSource) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	task := func(n int) github.Issue {
		return github.Issue{Number: n, Title: "Task", Labels: []github.Label{{Name: "agent-ready"}, {Name: "agent-strong"}}, CreatedAt: time.Now().Add(-time.Hour)}
	}
	n := g.tasks
	if n == 0 {
		n = 2
	}
	var out []github.Issue
	for i := 1; i <= n; i++ {
		out = append(out, task(i))
	}
	return out, nil
}

// #2389: with the planner on, Add agents says that routines and webhooks
// added from now on serve the planner role too; with it off, nothing
// about the planner shows.
func TestAgentsScreenPlannerLine(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	line := `id="planner-agent"`
	if _, b := getTeam(t, c, srv.URL+"/r/acme/app/agents"); strings.Contains(b, line) || strings.Contains(b, "build, review and plan") {
		t.Fatalf("planner off, but the page names it:\n%s", b)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestions }); err != nil {
		t.Fatal(err)
	}
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, line) || !strings.Contains(b, "serve every role: build, review and plan") {
		t.Fatalf("planner on, but the page doesn't say new launchers plan:\n%s", b)
	}
	if strings.Contains(b, "and improve") {
		t.Fatalf("improver off, but the page names it:\n%s", b)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Improver = config.ImproverOnceADay }); err != nil {
		t.Fatal(err)
	}
	_, b = getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, "build, review, plan (answer builders' questions) and improve") {
		t.Fatalf("planner and improver on, but the page doesn't name both:\n%s", b)
	}
	// The improver alone shows the note too.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = "" }); err != nil {
		t.Fatal(err)
	}
	_, b = getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, `id="planner-agent"`) || !strings.Contains(b, "serve every role: build, review and improve") {
		t.Fatalf("improver alone on, but the page doesn't say so:\n%s", b)
	}
}
