package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/lease"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
)

// GET /api/v1/repos/{owner}/{name}/agent-plan answers the plan with the
// same scope rules as GET /api/v1/status, which carries it too.
func TestAPIAgentPlan(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))

	code, body := call(t, "GET", srv.URL+"/api/v1/repos/acme/app/agent-plan", tok, "")
	if code != http.StatusOK {
		t.Fatalf("own repository: %d %s", code, body)
	}
	var p agentplan.Plan
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatalf("not a plan: %v\n%s", err, body)
	}
	if !strings.HasPrefix(p.Builders.Text, "Builders: ") || !strings.HasPrefix(p.Reviewers.Text, "Reviewers: ") || p.Text == "" {
		t.Fatalf("plan without its lines: %s", body)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/repos/other/x/agent-plan", tok, ""); code != http.StatusForbidden {
		t.Fatalf("another repository: %d, want 403", code)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/repos/acme/app/agent-plan", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no key: %d, want 401", code)
	}
	code, body = call(t, "GET", srv.URL+"/api/v1/status", tok, "")
	if code != http.StatusOK || !strings.Contains(body, `"agent_plan": {`) || !strings.Contains(body, `"builders"`) {
		t.Fatalf("status without agent_plan: %d %s", code, body)
	}
}

// Connected: one agent per live wait (not held, not ended), plus working
// launchers of other kinds, each counted for every role it serves.
func TestAgentPlanConnected(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	fl := &fakeLaunchers{saved: map[string]launcher.Launcher{
		"web":    {ID: "web", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, Tier: "strong"},
		"both":   {ID: "both", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}},
		"paused": {ID: "paused", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Paused: true},
		"broken": {ID: "broken", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Broken: "never called in"},
		"worker": {ID: "worker", Repo: "acme/app", Kind: launcher.KindWorker, Role: launcher.RoleBuilder},
		"other":  {ID: "other", Repo: "acme/other", Kind: "webhook", Role: launcher.RoleBuilder},
	}}
	app.Launch.Store = fl
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }

	h := &app.hub
	h.mu.Lock()
	h.init()
	wait := func(nonce, role string, tiers ...string) *waiter {
		w := &waiter{key: agenttoken.Claims{Nonce: nonce, Role: role}, tiers: map[string]bool{}, repos: map[string]bool{"acme/app": true}}
		for _, t := range tiers {
			w.tiers[t] = true
		}
		h.add(w)
		return w
	}
	wait("strong-builder", agenttoken.RoleBuilder, "standard", "strong")
	wait("held", agenttoken.RoleBuilder, "strong")
	h.held["held"] = true
	// Held for the code host's limit, or for its account's: not counted.
	wait("host-held", agenttoken.RoleBuilder, "strong")
	wait("account-held", agenttoken.RoleReviewer, "strong")
	h.hostHeld = map[string]time.Time{"host-held": now.Add(time.Hour)}
	h.acctHeld = map[string]time.Time{"account-held": now.Add(time.Minute)}
	gone := wait("gone", agenttoken.RoleBuilder, "strong")
	gone.ended = true
	lingers := wait("lingers", agenttoken.RoleReviewer, "light")
	lingers.ended, lingers.lingerUntil = true, now.Add(time.Second)
	h.mu.Unlock()

	q := &route.Queue{Ready: 2, Tasks: []route.Queued{{Task: route.Task{Ref: "#1", Tier: "strong"}}, {Task: route.Task{Ref: "#2"}, WaitsFor: "PR #3"}, {Task: route.Task{Ref: "#4"}}}}
	p := app.planFor(context.Background(), "acme/app", route.Status{Target: 3}, q, nil)
	if p.Builders.Need != 2 || p.Builders.NeedTiers["strong"] != 1 || p.Builders.NeedTiers["standard"] != 1 {
		t.Errorf("builders needed: %+v", p.Builders)
	}
	// The waiting strong worker and the two-role launcher (standard): the
	// launchers, not agents working (none is).
	if p.Builders.Launchers != 2 || p.Builders.LauncherTiers["strong"] != 1 || p.Builders.LauncherTiers["standard"] != 1 || p.Builders.Missing != 0 || p.Builders.Have != 0 {
		t.Errorf("builders connected: %+v", p.Builders)
	}
	// The strong reviewer launcher, the two-role launcher and the
	// lingering light wait.
	if p.Reviewers.Launchers != 3 || p.Reviewers.LauncherTiers["strong"] != 1 || p.Reviewers.LauncherTiers["light"] != 1 {
		t.Errorf("reviewers connected: %+v", p.Reviewers)
	}
	if _, _, ok := app.plans.Lasting("acme/app", now); !ok {
		t.Error("the plan wasn't noted")
	}
	// #1572 item 4: the keys held for GitHub's limits are named, with when
	// they get work again, as their own waits are told.
	if !strings.HasSuffix(p.Builders.Text, " · 1 held for GitHub's limits: gets work again at 13:00 UTC") {
		t.Errorf("builders: %q", p.Builders.Text)
	}
	if !strings.HasSuffix(p.Reviewers.Text, " · 1 held for GitHub's limits: gets work again at 12:01 UTC") {
		t.Errorf("reviewers: %q", p.Reviewers.Text)
	}
}

// A launcher held because its reviewers' approvals can't count (the Setup
// page's kept answer) doesn't count as a connected reviewer; its builders
// do, and so does another reviewer launcher (#2162).
func TestAgentPlanHeldReviewer(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"both": {ID: "both", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}},
		"rev":  {ID: "rev", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer},
	}}
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	keepHold(app, "acme/app", map[string]dispatch.CantApprove{"both": dispatch.CantApproveSameAccount})
	var builders, reviewers, held int
	for _, a := range app.workingLaunchers(context.Background(), "acme/app") {
		switch {
		case a.Role == agentplan.RoleBuilder:
			builders++
			if a.Held {
				t.Error("the builder is held")
			}
		case a.Held:
			held++
		default:
			reviewers++
		}
	}
	if builders != 1 || reviewers != 1 || held != 1 {
		t.Fatalf("builders %d, reviewers %d, held reviewers %d: want 1 each", builders, reviewers, held)
	}
}

// #1572 item 4: a line missing an agent says which keys are held for
// GitHub's limits in the plan's text too; the first to get work again
// gives the time.
func TestAgentPlanSaysHostHeld(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	p := agentplan.Make(agentplan.Facts{PaceTarget: 1, FreeTasks: 1, FreeTiers: []string{"standard"}})
	if !p.Gap {
		t.Fatalf("no gap: %+v", p)
	}
	sayHostHeld(&p, map[string]hostHeldRole{agentplan.RoleBuilder: {n: 2, until: now.Add(26 * time.Hour)}}, now)
	want := "Builders: 0 working of 1 needed · 2 held for GitHub's limits: gets work again at 8 Nov 14:00 UTC. No builder launcher: add one on the Agents tab."
	if p.Text != want {
		t.Errorf("text %q, want %q", p.Text, want)
	}
}

// Waiting reviews come from the kept merge decisions of the agents' pull
// requests on their current head; a rule asking two reviewer agents and a
// risky head ask for two strong reviewers.
func TestAgentPlanWaiting(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	wants := func(pr int, head string, reviewers int, risky bool) {
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: pr, Head: head, CI: github.ChecksPassing, Checked: time.Now(),
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: reviewers}, Needs: "Waiting for a review."}, risky: risky})
	}
	wants(1, "aaa", 2, true)
	wants(2, "old", 1, false) // decided on an older head
	wants(3, "ccc", 1, false) // a draft (a person's, #1553)
	pull := func(n int, head, branch string) github.PullRequest {
		var p github.PullRequest
		p.Number, p.Head.SHA, p.Head.Ref, p.User.Login = n, head, branch, "octo"
		p.Draft = branch == "people/three"
		p.Base.Repo, p.Head.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		return p
	}
	open := []github.PullRequest{pull(1, "aaa", "claude/one"), pull(2, "bbb", "claude/two"), pull(3, "ccc", "people/three")}
	got, second, _ := app.planWaiting(context.Background(), "acme/app", neutral(open), nil)
	if len(got) != 1 || got[0].Reviewers != 2 || !got[0].Strong || len(second) != 0 {
		t.Fatalf("waiting: %+v, second reviewer: %v", got, second)
	}
	p := app.planFor(context.Background(), "acme/app", route.Status{}, nil, neutral(open))
	if p.Reviewers.Need != 2 || p.Reviewers.NeedTiers["strong"] != 2 || p.Reviewers.Missing != 2 {
		t.Fatalf("reviewers: %+v", p.Reviewers)
	}
	// A head a reviewer Mergepace started already approved gets no more
	// reviewer starts, so it asks for no reviewer agent (#1484); another
	// head of the same pull request, or a session's approval, still does.
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.Approved, Agent: "octo/reviewer", PR: 1, Detail: "aaa"})
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.Approved, Agent: "octo/reviewer-s-0000aaaa", PR: 1, Detail: "zzz"})
	if got, second, _ := app.planWaiting(context.Background(), "acme/app", neutral(open), nil); len(got) != 1 || len(second) != 0 {
		t.Fatalf("waiting after other approvals: %+v, second reviewer: %v", got, second)
	}
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.Approved, Agent: "octo/reviewer-s-0000aaaa", PR: 1, Detail: "aaa"})
	// Its rule asks for 2 reviewer agents: it still waits, for a second
	// reviewer Mergepace can't start, and the plan says so rather than
	// "nothing waits" (#2881). No reviewer is asked for: nothing counts
	// differently.
	got, second, _ = app.planWaiting(context.Background(), "acme/app", neutral(open), nil)
	if len(got) != 0 || !slices.Equal(second, []int{1}) {
		t.Fatalf("waiting after a started reviewer approved the head: %+v, second reviewer: %v", got, second)
	}
	p = app.planFor(context.Background(), "acme/app", route.Status{}, nil, neutral(open))
	// PR #2 has no decision for its head here (#3611): the plan says so.
	want := "Reviewers: PR #1 needs a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent · not known yet whether #2 wait for a review: Mergepace is still checking them"
	if p.Reviewers.Need != 0 || p.Reviewers.Missing != 1 || !p.Gap || p.Reviewers.Text != want || p.Text != want+"." {
		t.Fatalf("plan with a second reviewer missing: %+v", p)
	}
	// A rule asking 1 reviewer agent: the started reviewer's approval is
	// the one it asks, so nothing is said.
	wants(1, "aaa", 1, true)
	if got, second, _ := app.planWaiting(context.Background(), "acme/app", neutral(open), nil); len(got) != 0 || len(second) != 0 {
		t.Fatalf("one reviewer asked: %+v, second reviewer: %v", got, second)
	}
	// Rules that never ask a reviewer agent need none.
	app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	if p := app.planFor(context.Background(), "acme/app", route.Status{}, nil, neutral(open)); p.Reviewers.Need != 0 {
		t.Fatalf("rules never ask: %+v", p.Reviewers)
	}
}

// A person's pull request that isn't a draft or from a fork counts under
// reviewers like an agent's (#1553); a fork, a draft and a head a started
// reviewer already approved don't.
func TestAgentPlanWaitingPeople(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	pull := func(n int, head, headRepo string, draft bool) github.PullRequest {
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: n, Head: head, CI: github.ChecksPassing, Checked: time.Now(),
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1}, Needs: "Waiting for a review."}})
		var p github.PullRequest
		p.Number, p.Head.SHA, p.Head.Ref, p.User.Login, p.Draft = n, head, fmt.Sprintf("people/%d", n), "alex", draft
		p.Base.Repo, p.Head.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: headRepo}
		return p
	}
	open := []github.PullRequest{
		pull(1, "h1", "acme/app", false),
		pull(2, "h2", "fork/app", false),
		pull(3, "h3", "acme/app", true),
		pull(4, "h4", "acme/app", false),
	}
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.Approved, Agent: "octo/reviewer-s-0000aaaa", PR: 4, Detail: "h4"})
	got, second, _ := app.planWaiting(context.Background(), "acme/app", neutral(open), nil)
	if len(got) != 1 || len(second) != 0 {
		t.Fatalf("waiting: %+v, second reviewer: %v, want only #1", got, second)
	}
	p := app.planFor(context.Background(), "acme/app", route.Status{}, nil, neutral(open))
	if p.Reviewers.Need != 1 || p.Reviewers.Missing != 1 {
		t.Fatalf("reviewers: %+v", p.Reviewers)
	}
}

// The Setup row shows only once a gap has lasted 30 minutes, and counts on
// the tab; it links to the Agents screen.
func TestAgentPlanSetupRow(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	gap := agentplan.Make(agentplan.Facts{RulesAskReviewer: true, Waiting: []agentplan.Review{{Reviewers: 1, Strong: true}}})

	app.plans.Note("acme/app", gap, now)
	now = now.Add(29 * time.Minute)
	n, _ := app.setupTab(t.Context(), "acme/app")
	if _, ok := app.agentPlanRow("acme/app"); ok || n != 0 {
		t.Fatal("a row before the gap lasted 30 minutes")
	}
	app.plans.Note("acme/app", gap, now)
	now = now.Add(time.Minute)
	r, ok := app.agentPlanRow("acme/app")
	if !ok || r.State != setupcheck.Problem || r.Title != "Agents: the repository needs a strong reviewer and none is connected" ||
		!strings.Contains(r.Detail, "Reviewers: 0 working of 1 needed (1 strong). No strong reviewer launcher: add one on the Agents tab.") || !strings.Contains(r.Detail, "keeps handing out the work it can start") {
		t.Fatalf("row: %+v %v", r, ok)
	}
	if n, _ := app.setupTab(t.Context(), "acme/app"); n != 1 {
		t.Fatalf("tab count %d, want 1", n)
	}
	links := cardLinks("https://github.com", "acme/app", "", r)
	if len(links) != 1 || links[0].Href != "/r/acme/app/agents?open=addagent" {
		t.Fatalf("links: %+v", links)
	}
	// Closed: gone at once.
	app.plans.Note("acme/app", agentplan.Make(agentplan.Facts{}), now)
	if _, ok := app.agentPlanRow("acme/app"); ok {
		t.Fatal("a row after the gap closed")
	}
}

// NotePlan never makes a repository without a cached snapshot cost a git
// host read: the dispatcher's backstop runs it for every installed
// repository, idle ones included.
func TestNotePlanStaysOffTheGitHost(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	gh := fakeHost(t)
	t.Cleanup(gh.Close)
	counting := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gh.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(counting.Close)
	client := &github.Client{BaseURL: counting.URL, HTTP: githubtest.HTTP(counting)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}

	app.NotePlan(context.Background(), "acme/app")
	if n := calls.Load(); n != 0 {
		t.Fatalf("NotePlan with no snapshot made %d git host calls, want 0", n)
	}
	if _, _, ok := app.plans.Lasting("acme/app", time.Now()); ok {
		t.Error("a plan was noted without a snapshot")
	}

	// With a snapshot cached, the plan is noted.
	if _, err := app.Router.Status(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	app.NotePlan(context.Background(), "acme/app")
	if _, _, ok := app.plans.Lasting("acme/app", time.Now()); !ok {
		t.Error("the plan wasn't noted for a repository with a cached snapshot")
	}
}

// #2270 item 1: as in the dispatcher (#1841), a started reviewer's
// approval given at or before the base branch last changed holds nothing,
// so the plan asks a reviewer agent for that head again; a timeline that
// can't be read keeps the hold.
func TestAgentPlanWaitingBaseChanged(t *testing.T) {
	t.Parallel()

	at := dispatchNow.Add(-10 * time.Minute)
	for _, c := range []struct {
		name     string
		timeline string // "" : can't be read
		waits    bool
	}{
		{"changed after the approval", `[{"event":"base_ref_changed","created_at":"` + at.Add(time.Minute).Format(time.RFC3339) + `"}]`, true},
		{"never changed", `[]`, false},
		{"timeline can't be read", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.set(func() {
				h.pulls = []string{agentPull(1, "h1", -time.Hour)}
				if c.timeline != "" {
					h.extra["/repos/acme/app/issues/1/timeline"] = c.timeline
				}
			})
			h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
			h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 1, Agent: "octo/reviewer-s-1111aa", Detail: "h1", At: at})
			ctx := context.Background()
			open, err := h.app.Router.OpenPulls(ctx, "acme/app")
			if err != nil {
				t.Fatal(err)
			}
			if got, _, _ := h.app.planWaiting(ctx, "acme/app", open, nil); (len(got) == 1) != c.waits {
				t.Fatalf("waiting %+v, want waiting %v", got, c.waits)
			}
		})
	}
}

// repo_status's held says a start_approved hold for a pull request waiting
// for a second reviewer in the plan's words (#2881); other holds, and a
// start_approved hold the plan doesn't name, keep their own.
func TestHeldWhySecondReviewer(t *testing.T) {
	t.Parallel()

	plan := agentplan.Make(agentplan.Facts{RulesAskReviewer: true, SecondReviewer: []int{12}})
	hold := dispatch.HeldReason{Why: dispatch.StartApprovedWhy(12, false), Code: dispatch.HeldStartApproved, PR: 12}
	if got, want := heldWhy(hold, plan), "PR #12 needs a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent."; got != want {
		t.Errorf("held %q, want %q", got, want)
	}
	other := dispatch.HeldReason{Why: dispatch.StartApprovedWhy(13, false), Code: dispatch.HeldStartApproved, PR: 13}
	if got := heldWhy(other, plan); got != other.Why {
		t.Errorf("a pull request the plan doesn't name: %q", got)
	}
	budget := dispatch.HeldReason{Why: "Today's 24 starts are used up.", Code: dispatch.HoldBudget, PR: 12}
	if got := heldWhy(budget, plan); got != budget.Why {
		t.Errorf("another hold: %q", got)
	}
}

// #2881: a head a reviewer Mergepace started already approved, whose rule
// needs 2 reviewer agents, says what to do on the board even when the
// dispatcher's last run gave no start_approved hold for it, never "Start
// the reviewer". Before that approval it still says none was started.
func TestStuckStartApprovedWithoutHold(t *testing.T) {
	t.Parallel()

	board := func(approved bool) string {
		app, srv := boardServer(t)
		now := time.Now()
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, Needs: "Waiting for a review of this commit (1 so far)."}})
		app.Events.Add(events.Event{At: now.Add(-80 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 2, Detail: "test"})
		if approved {
			app.Events.Add(events.Event{At: now.Add(-60 * time.Minute), Repo: "acme/app", Kind: events.Approved, PR: 2, Detail: "abc123", Agent: "octo/reviewer-s-0000aaaa"})
		}
		code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
		if code != http.StatusOK {
			t.Fatalf("%d\n%s", code, body)
		}
		return body
	}
	if body := board(false); !strings.Contains(body, "no reviewer has been started for it") || strings.Contains(body, html.EscapeString(stuck.StartsCountAsOneFix)) {
		t.Errorf("before the approval:\n%s", body)
	}
	if body := board(true); strings.Contains(body, "no reviewer has been started for it") || strings.Contains(body, "Start the reviewer") || !strings.Contains(body, html.EscapeString(stuck.StartsCountAsOneFix)) {
		t.Errorf("after a started reviewer approved it:\n%s", body)
	}
}

func TestFileWaitHeldNamesBigClashes(t *testing.T) {
	t.Parallel()
	if got := fileWaitHeld(nil); got != nil {
		t.Errorf("no queue: %v", got)
	}
	q := &route.Queue{FileWaits: []route.FileWait{
		{Holder: "#319", Entry: "docs/guide/whats-new/*-319-*.md", Tasks: 8},
		{Holder: "#7", Entry: "a.go", Tasks: 2},
	}}
	got := fileWaitHeld(q)
	if len(got) != 1 || got[0] != "8 tasks wait for files held by #319 (docs/guide/whats-new/*-319-*.md)." {
		t.Errorf("held: %q", got)
	}
}

// Have counts the agents working now, each by the tier of the launcher
// that started it, not the launchers (#3364): runs through one strong
// launcher are strong builders working, a run through a paused launcher
// still counts, a fixer counts as a builder and a claim no start is known
// for counts as standard. The one strong launcher covers
// the strong work: no gap.
func TestAgentPlanCountsRunning(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.Router.Now = app.Now
	at := now.Add(-time.Minute)
	fl := &fakeLaunchers{
		saved: map[string]launcher.Launcher{
			"strong": {ID: "strong", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Tier: "strong"},
			"rev":    {ID: "rev", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, Paused: true},
			"light":  {ID: "light", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Tier: "light", Broken: "never called in"},
		},
		starts: []launcher.Start{
			{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "strong", Role: launcher.RoleBuilder, At: at, CalledIn: at},
			{ID: "s-bbbbbbbbbb", Repo: "acme/app", LauncherID: "strong", Role: launcher.RoleBuilder, At: at, CalledIn: at},
			{ID: "s-cccccccccc", Repo: "acme/app", LauncherID: "strong", Role: launcher.RoleBuilder, PR: 9, At: at},
			{ID: "s-dddddddddd", Repo: "acme/app", LauncherID: "light", Role: launcher.RoleBuilder, At: at},
			// Its launcher is paused now; the run still works.
			{ID: "s-eeeeeeeeee", Repo: "acme/app", LauncherID: "rev", Role: launcher.RoleReviewer, PR: 9, At: at},
			// Ended: not working.
			{ID: "s-ffffffffff", Repo: "acme/app", LauncherID: "strong", Role: launcher.RoleBuilder, At: at, Ended: at},
		},
	}
	app.Launch.Store = fl
	// One run holds a claim (counted once), and an agent connected by hand.
	if _, err := app.Router.Leases.Grant("acme/app", "builder-s-aaaaaaaaaa", "#1", []string{"a.go"}, time.Hour, at); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Router.Leases.Grant("acme/app", "by-hand", "#2", []string{"b.go"}, time.Hour, at); err != nil {
		t.Fatal(err)
	}

	q := &route.Queue{Ready: 7, FreeTiers: map[string]int{"strong": 7}}
	p := app.planFor(context.Background(), "acme/app", route.Status{Target: 7}, q, nil)
	b := p.Builders
	if b.Need != 7 || b.Have != 5 || b.HaveTiers["strong"] != 3 || b.HaveTiers["light"] != 1 || b.HaveTiers["standard"] != 1 {
		t.Errorf("builders: %+v", b)
	}
	if b.Launchers != 1 || b.Missing != 0 || p.Gap {
		t.Errorf("one strong launcher covers the strong work: %+v, gap %v", b, p.Gap)
	}
	if want := "Builders: 5 working (3 strong, 1 light) of 7 needed (7 strong) · 1 launcher"; b.Text != want {
		t.Errorf("text %q, want %q", b.Text, want)
	}
	if p.Reviewers.Have != 1 || p.Reviewers.HaveTiers["standard"] != 1 || p.Reviewers.Launchers != 0 {
		t.Errorf("reviewers: %+v", p.Reviewers)
	}
}

// A busy waiting worker's run covers its tier (the worker isn't waiting, yet
// starts more once free); a run of a paused launcher covers nothing, so the
// gap shows and says what to add, or to resume the paused one.
func TestAgentPlanRunningCoversOnlyWhileItsLauncherStarts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		l       launcher.Launcher
		wantGap bool
	}{
		{"busy worker", launcher.Launcher{ID: "w", Repo: "acme/app", Kind: launcher.KindWorker, Role: launcher.RoleBuilder, Tier: "strong"}, false},
		{"paused worker", launcher.Launcher{ID: "w", Repo: "acme/app", Kind: launcher.KindWorker, Role: launcher.RoleBuilder, Tier: "strong", Paused: true}, true},
		{"broken worker", launcher.Launcher{ID: "w", Repo: "acme/app", Kind: launcher.KindWorker, Role: launcher.RoleBuilder, Tier: "strong", Broken: "never called in"}, true},
		{"paused webhook", launcher.Launcher{ID: "w", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Tier: "strong", Paused: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, _ := tokenServer(t)
			now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			app.Now = func() time.Time { return now }
			app.Router.Now = app.Now
			at := now.Add(-time.Minute)
			app.Launch.Store = &fakeLaunchers{
				saved:  map[string]launcher.Launcher{"w": tc.l},
				starts: []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "w", Role: launcher.RoleBuilder, At: at, CalledIn: at}},
			}
			q := &route.Queue{Ready: 2, FreeTiers: map[string]int{"strong": 2}}
			p := app.planFor(context.Background(), "acme/app", route.Status{Target: 2}, q, nil)
			b := p.Builders
			if b.Have != 1 || b.HaveTiers["strong"] != 1 {
				t.Errorf("working %d %v, want 1 strong", b.Have, b.HaveTiers)
			}
			if p.Gap != tc.wantGap || (b.Missing > 0) != tc.wantGap {
				t.Errorf("gap %v missing %d, want gap %v: %q", p.Gap, b.Missing, tc.wantGap, b.Text)
			}
			want := "No strong builder launcher: add one on the Agents tab"
			if tc.l.Paused {
				want = "No strong builder launcher is running: the one connected is paused. Press Resume on the Agents tab"
			}
			if tc.wantGap && !strings.Contains(b.Text, want) {
				t.Errorf("text %q doesn't say what to add", b.Text)
			}
		})
	}
}

// #4323: the agent plan, like the dispatcher, doesn't ask for a second
// reviewer while a run of another launcher reviews the head a run of one
// launcher approved.
func TestAgentPlanSecondReviewerWorking(t *testing.T) {
	t.Parallel()

	for _, ended := range []bool{false, true} {
		app, _ := tokenServer(t)
		app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
		now := time.Now()
		app.Now = func() time.Time { return now }
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 1, Head: "aaa", CI: github.ChecksPassing, Checked: now,
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, Needs: "Waiting for a review."}})
		app.Events.Add(events.Event{At: now, Repo: "acme/app", Kind: events.Approved, Agent: "octo/reviewer-s-000000a1", PR: 1, Detail: "aaa"})
		app.Launch.Store = secondReviewerStore(1, "aaa", now.Add(-5*time.Minute), ended)
		var pr github.PullRequest
		pr.Number, pr.Head.SHA, pr.Head.Ref, pr.User.Login = 1, "aaa", "claude/one", "octo"
		pr.Base.Repo, pr.Head.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		got, second, _ := app.planWaiting(context.Background(), "acme/app", neutral([]github.PullRequest{pr}), nil)
		if len(got) != 0 {
			t.Errorf("ended %v: waiting %+v, want none", ended, got)
		}
		if want := ended; (len(second) == 1) != want {
			t.Errorf("ended %v: second reviewer %v, want listed only once the second run ended", ended, second)
		}
	}
}

// A rule that needs 2 reviewer agents, with one account that can approve,
// is a gap in the plan before any pull request waits, as Rules says it
// can't be met (#5511); 1 reviewer agent is no gap.
func TestAgentPlanRuleNeedsMoreReviewers(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		reviewers int
		gap       bool
	}{{2, true}, {1, false}} {
		app, _ := tokenServer(t)
		app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: c.reviewers}}
		p := app.planFor(context.Background(), "acme/app", route.Status{}, nil, nil)
		if p.Gap != c.gap || (p.Reviewers.Missing > 0) != c.gap {
			t.Errorf("%d reviewers: gap %v, reviewers %+v", c.reviewers, p.Gap, p.Reviewers)
		}
		if c.gap && !strings.Contains(p.Text, agentplan.AccountsShortText) {
			t.Errorf("text %q doesn't say what to do", p.Text)
		}
	}
}
