package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// #1098: start_info shows a ref from another tracker (linear:ENG-4) as
// why.task, the same pattern the worker's start text reads refs with; free
// text still isn't shown.
func TestStartInfoShowsTrackerRefs(t *testing.T) {
	t.Parallel()

	_, app, db, ask := startInfoApp(t)
	now := time.Now()
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", Task: "linear:ENG-4", At: now.Add(-time.Minute), Result: launcher.ResultPending},
		launcher.Start{ID: "s-00000000f2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", Task: "linear: ENG 4", At: now.Add(-time.Minute), Result: launcher.ResultPending})
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if got, err := ask(octo, `{"start_id":"s-00000000f1"}`); err != nil || got.Why.Task != "linear:ENG-4" {
		t.Fatalf("tracker ref: %+v %v", got.Why, err)
	}
	if got, err := ask(octo, `{"start_id":"s-00000000f2"}`); err != nil || got.Why.Task != "" {
		t.Fatalf("free text: %+v %v", got.Why, err)
	}
	if !prompts.IsTaskRef("linear:ENG-4") || prompts.IsTaskRef("linear: ENG 4") {
		t.Fatal("the shared ref pattern")
	}
}

// #957: a builder worker's work check offers no fix-main work while main is
// red only because CI lost its runner; a real failure is work.
func TestWorkPeekNoFixMainWhileRunnerLost(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := serveApp(t, app)
	tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "", 0, app.Now())
	app.Issued.Add(c, app.Now())
	peek := func() any {
		t.Helper()
		st, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app","tier":"standard"}`)
		if st != http.StatusOK {
			t.Fatalf("peek: %d %v", st, out)
		}
		return out["work"]
	}
	h.set(func() {
		h.red = true
		h.extra["/repos/acme/app/actions/runs/1/jobs"] = lostJobs
	})
	if w := peek(); w != false {
		t.Fatalf("runner lost: work %v, want false", w)
	}
	// The same red main with a real failure (a new router: lost answers
	// are kept per run attempt) is work for a fixer.
	h.set(func() { delete(h.extra, "/repos/acme/app/actions/runs/1/jobs") })
	app.Router = &route.Router{Src: app.Router.Src, Leases: h.leases, Config: app.Router.Config, Now: h.clock}
	if w := peek(); w != true {
		t.Fatalf("real failure: work %v, want true", w)
	}
}

// #1677: a worker key's start keys are writes, so while GitHub can't
// answer about its maker they stop once the cached answer has expired,
// with what to do next.
func TestWorkerStartKeyRefusedWhenMakerUnchecked(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	tok, c, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "rev", 5, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	startKey := func() (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/work/start-key", tok, `{"repo":"acme/app"}`)
	}
	if code, out := startKey(); code != http.StatusOK {
		t.Fatalf("maker with write: %d %v", code, out)
	}
	h.mu.Lock()
	h.badPerm = "rev"
	h.mu.Unlock()
	// Within the cached answer's life: still works.
	now = now.Add(permTTL - time.Minute)
	if code, out := startKey(); code != http.StatusOK {
		t.Fatalf("outage, cached answer: %d %v", code, out)
	}
	// Past it, the kept answer doesn't count for a write.
	now = now.Add(2 * time.Minute)
	if code, out := startKey(); code != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(out["error"]), "Try again in a minute") {
		t.Fatalf("outage, cached answer expired: %d %v", code, out)
	}
	// The same goes for peeking at work.
	if code, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app"}`); code != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(out["error"]), "still has write access") {
		t.Fatalf("outage, peek: %d %v", code, out)
	}
}

// #1720: a key Mergepace has no record of is told so, not called
// cancelled; a cancelled key still says it was cancelled.
func TestUnlistedKeyIsNotCalledCancelled(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	now := time.Now()
	unlisted, _, _ := app.Tokens.Make("acme/app", "octo", now)
	code, body := call(t, "POST", srv.URL+"/api/v1/next", unlisted, `{"repo":"acme/app","agent":"a1"}`)
	if code != http.StatusUnauthorized || !strings.Contains(body, "Mergepace has no record of this access key. Make a new one on the repository's Agents tab.") ||
		strings.Contains(body, "cancelled") {
		t.Fatalf("unlisted key: %d %s", code, body)
	}

	cancelled, c, _ := app.Tokens.Make("acme/app", "octo", now)
	if err := app.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Issued.Cancel(c.Nonce, "octo", now); err != nil {
		t.Fatal(err)
	}
	code, body = call(t, "POST", srv.URL+"/api/v1/next", cancelled, `{"repo":"acme/app","agent":"a1"}`)
	if code != http.StatusUnauthorized || !strings.Contains(body, "This access key was cancelled.") {
		t.Fatalf("cancelled key: %d %s", code, body)
	}
}

// Through the API only a start key, or the worker key a start was answered
// to, may take a start: not the server-wide key, an access key from the
// Agents tab, another worker or a worker key without a nonce (#1664).
func TestMayTakeStart(t *testing.T) {
	t.Parallel()

	st := launcher.Start{ID: "s-00000000a1", Repo: "acme/app", Holder: "n1"}
	for _, c := range []struct {
		name  string
		c     agenttoken.Claims
		isKey bool
		want  bool
	}{
		{"server-wide key", agenttoken.Claims{}, false, false},
		{"access key", agenttoken.Claims{Nonce: "n1"}, true, false},
		{"start key", agenttoken.Claims{Kind: agenttoken.KindStart, Nonce: "n9", Repo: "acme/app", Start: "s-00000000a1"}, true, true},
		{"another start's key", agenttoken.Claims{Kind: agenttoken.KindStart, Nonce: "n9", Repo: "acme/app", Start: "s-00000000b1"}, true, false},
		{"the same start ID in another repository", agenttoken.Claims{Kind: agenttoken.KindStart, Nonce: "n9", Repo: "acme/other", Start: "s-00000000a1"}, true, false},
		{"start key without a start", agenttoken.Claims{Kind: agenttoken.KindStart, Nonce: "n9", Repo: "acme/app"}, true, false},
		{"worker it was answered to", agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "n1"}, true, true},
		{"another worker", agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "n2"}, true, false},
		{"worker without a nonce", agenttoken.Claims{Kind: agenttoken.KindWorker}, true, false},
	} {
		if got := mayTakeStart(c.c, c.isKey, st); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if mayTakeStart(agenttoken.Claims{Kind: agenttoken.KindWorker}, true, launcher.Start{}) {
		t.Error("a worker key without a nonce took a start answered to no worker")
	}
}

// #2388: start_info for a planner start answers with the planner text and
// its version; builder and reviewer texts stay what they were.
func TestStartInfoPlannerText(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	now := time.Now()
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000a7", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "question", Task: "#7", At: now.Add(-time.Minute), Result: launcher.ResultPending})
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	got, err := ask(octo, `{"start_id":"s-00000000a7"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != "planner" || !strings.HasPrefix(got.RoleText, strings.TrimRight(prompts.Planner("acme/app", "", "", ""), "\n")) || got.RoleTextVersion == "" {
		t.Fatalf("planner answer: role %q version %q\n%s", got.Role, got.RoleTextVersion, got.RoleText)
	}
	if got.RoleText == prompts.Builder("acme/app", "") || got.RoleText == prompts.Reviewer("acme/app") {
		t.Fatal("the planner got another role's text")
	}
	if rev := startInfoAs(t, app, "s-00000000d3"); !strings.HasPrefix(rev.RoleText, strings.TrimRight(prompts.Reviewer("acme/app"), "\n")) {
		t.Fatal("the reviewer text changed")
	}
}

// An improver's start key is told what it is, not that it is a reviewer's
// or builder's: refused tasks and approvals both say it files issues.
func TestRoleAllowsImprover(t *testing.T) {
	t.Parallel()
	const want = "This is an improver's start key: it files issues from the team report, it can't take tasks or approve pull requests."
	for _, need := range []string{agenttoken.RoleBuilder, agenttoken.RoleReviewer} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/next", nil)
		r = r.WithContext(context.WithValue(r.Context(), keyClaimsKey{}, agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000d3", Repo: "acme/app", Role: agenttoken.RoleImprover}))
		w := httptest.NewRecorder()
		if roleAllows(w, r, need) || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), want) {
			t.Errorf("need %s: %d %s, want 403 %q", need, w.Code, w.Body, want)
		}
	}
}

// A planner's role text names the repository's own task and plan labels
// (#2470), and the defaults when its settings can't be read.
func TestStartInfoPlannerLabels(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000a8", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "plan", Task: "#7", At: time.Now().Add(-time.Minute), Result: launcher.ResultPending})
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	cfgFor := app.Router.ConfigFor
	app.Router.ConfigFor = func(repo string) (config.Config, error) {
		c := app.Router.Config
		c.Tasks.Label, c.Tasks.PlanLabel = "ready", "to-plan"
		c.Tasks.StrongLabel, c.Tasks.LightLabel = "big-agent", "small-agent"
		return c, nil
	}
	got, err := ask(octo, `{"start_id":"s-00000000a8"}`)
	want := prompts.PlannerScoped("acme/app", prompts.PlannerLabels{Task: "ready", Plan: "to-plan", Strong: "big-agent", Light: "small-agent"}, time.Time{}, nil, prompts.Scope{Rule: "plan", Blocks: &prompts.Blocks{}})
	if err != nil || !strings.HasPrefix(got.RoleText, strings.TrimRight(want, "\n")) || !strings.Contains(got.RoleText, `the task label "ready" only`) || !strings.Contains(got.RoleText, `the plan label "to-plan"`) ||
		!strings.Contains(got.RoleText, `"big-agent" and "small-agent"`) {
		t.Fatalf("custom labels: %v\n%s", err, got.RoleText)
	}
	app.Router.ConfigFor = cfgFor
	_ = cfgFor
}

// #2462: a planner key's work check says there is work only when rule 3b
// would start a planner now: the planner on, a question waiting, a
// standard tier served, and no planner already working. Starts that can't
// be read are no answer (503), never work; any other role has none.
func TestWorkPeekPlanner(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	srv := serveApp(t, app)
	tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "planner", "", 0, app.Now())
	app.Issued.Add(c, app.Now())
	peek := func(tier string) (int, any) {
		t.Helper()
		st, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app","tier":"`+tier+`"}`)
		return st, out["work"]
	}
	h.set(func() {
		h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`, `{"number":71,"title":"Task a","body":"Paths: a/**","labels":[{"name":"agent-ready"}]}`, `{"number":72,"title":"Task b","body":"Paths: b/**","labels":[{"name":"agent-ready"}]}`, `{"number":73,"title":"Task c","body":"Paths: c/**","labels":[{"name":"agent-ready"}]}`} // free tasks: no runway start
		h.notes[11] = "[" + note("boss", "Question: which way?", -time.Hour, false) + "]"
		h.perms["boss"] = "write"
	})
	// The planner is off by default: a question waits, but no work.
	if st, w := peek("standard"); st != http.StatusOK || w != false {
		t.Fatalf("planner off: %d work %v, want 200 false", st, w)
	}
	h.app.Router.Config.Planner = "questions"
	if st, w := peek("standard"); st != http.StatusOK || w != true {
		t.Fatalf("question waiting: %d work %v, want 200 true", st, w)
	}
	// Planner starts are standard: a worker serving only light gets none.
	if st, w := peek("light"); st != http.StatusOK || w != false {
		t.Fatalf("light only: %d work %v, want 200 false", st, w)
	}
	// Any other role has no work, whatever waits (fail closed).
	for _, role := range []dispatch.Role{dispatch.RoleBuilder, dispatch.RoleReviewer, "qa"} {
		if _, w, err := app.roleWork(context.Background(), "acme/app", role, dispatch.TierStrong); w || err != nil {
			t.Fatalf("role %q: work %v, err %v, want none", role, w, err)
		}
	}
	// A planner already started (not yet called in) holds the next one.
	db.mu.Lock()
	db.starts = []launcher.Start{{Repo: "acme/app", ID: "s-1", Role: launcher.RolePlanner, Rule: string(dispatch.RulePlanner), Task: "#12", Head: "#12", At: dispatchNow.Add(-time.Minute)}}
	db.mu.Unlock()
	if st, w := peek("standard"); st != http.StatusOK || w != false {
		t.Fatalf("planner working: %d work %v, want 200 false", st, w)
	}
	// The issue's question already had its planner start since it was asked.
	db.mu.Lock()
	db.starts = []launcher.Start{{Repo: "acme/app", ID: "s-2", Role: launcher.RolePlanner, Rule: string(dispatch.RulePlanner), Task: "#11", Head: "#11", At: dispatchNow.Add(-50 * time.Minute), CalledIn: dispatchNow.Add(-49 * time.Minute), Ended: dispatchNow.Add(-40 * time.Minute)}}
	db.mu.Unlock()
	if st, w := peek("standard"); st != http.StatusOK || w != false {
		t.Fatalf("question answered: %d work %v, want 200 false", st, w)
	}
	// Starts that can't be read: no answer, never work.
	app.Launch.Store = startsDown{&agentLaunchersDB{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}}}
	if st, w := peek("standard"); st != http.StatusServiceUnavailable || w != nil {
		t.Fatalf("starts down: %d work %v, want 503", st, w)
	}
}

// #2500: a planner key's work check reports the repository's own
// question, task and plan labels, for the role text of a start the worker
// makes itself; settings that can't be read leave them out (the worker
// then starts no planner), and other roles get none.
func TestWorkPeekPlannerLabels(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	srv := serveApp(t, app)
	key := func(role string) string {
		tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, role, "", 0, app.Now())
		app.Issued.Add(c, app.Now())
		return tok
	}
	planner, builder := key("planner"), key("builder")
	app.Router.Config.Planner = "questions"
	app.Router.Config.Tasks.QuestionLabel = "ask-us"
	app.Router.Config.Tasks.Label = "todo"
	app.Router.Config.Tasks.PlanLabel = "idea"
	st, out := post(t, srv.URL+"/api/v1/work/peek", planner, `{"repo":"acme/app"}`)
	l, _ := out["labels"].(map[string]any)
	if st != http.StatusOK || l["question"] != "ask-us" || l["task"] != "todo" || l["plan"] != "idea" {
		t.Fatalf("planner: %d %v, want the repository's labels", st, out)
	}
	if _, out := post(t, srv.URL+"/api/v1/work/peek", builder, `{"repo":"acme/app"}`); out["labels"] != nil {
		t.Fatalf("builder: %v, want no labels", out)
	}
	app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("down") }
	if _, out := post(t, srv.URL+"/api/v1/work/peek", planner, `{"repo":"acme/app"}`); out["labels"] != nil {
		t.Fatalf("settings unread: %v, want no labels", out)
	}
}

// #2462: an improver key's work check says there is work only when rule 7a
// would start an improver now: on, something merged since its last start
// and its period passed since then.
func TestWorkPeekImprover(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	srv := serveApp(t, app)
	tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "improver", "", 0, app.Now())
	app.Issued.Add(c, app.Now())
	peek := func() any {
		t.Helper()
		st, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app"}`)
		if st != http.StatusOK || out["role"] != "improver" {
			t.Fatalf("peek: %d %v", st, out)
		}
		return out["work"]
	}
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 10, At: dispatchNow.Add(-2 * time.Hour)})
	// Off by default.
	if w := peek(); w != false {
		t.Fatalf("improver off: work %v, want false", w)
	}
	h.app.Router.Config.Improver = "every_6h"
	if w := peek(); w != true {
		t.Fatalf("merged, never ran: work %v, want true", w)
	}
	// It ran after that merge: nothing new to look at.
	db.mu.Lock()
	db.starts = []launcher.Start{{Repo: "acme/app", ID: "s-1", Role: launcher.RoleImprover, Rule: string(dispatch.RuleImprover), At: dispatchNow.Add(-time.Hour), CalledIn: dispatchNow.Add(-time.Hour), Ended: dispatchNow.Add(-30 * time.Minute)}}
	db.mu.Unlock()
	if w := peek(); w != false {
		t.Fatalf("ran since the merge: work %v, want false", w)
	}
	// It ran before the merge, but within its period: it waits.
	db.mu.Lock()
	db.starts[0].At, db.starts[0].CalledIn, db.starts[0].Ended = dispatchNow.Add(-3*time.Hour), dispatchNow.Add(-3*time.Hour), dispatchNow.Add(-150*time.Minute)
	db.mu.Unlock()
	if w := peek(); w != false {
		t.Fatalf("within its period: work %v, want false", w)
	}
}

// #2535: a polling planner worker's own start is recorded with the rule
// and task Mergepace decided, so the work check and the dispatcher count
// it: one follow-up start for a merged pull request, and no second while
// it runs or after it ended.
func TestWorkerStartRecordsFollowUps(t *testing.T) {
	t.Parallel()
	h, fake := followUpsHost(t, config.PlannerAll)
	w := newWorkerStartHost(t, h, fake.fakeLaunchers, "planner")
	out := w.peek()
	if out["work"] != true || out["rule"] != "follow_ups" || out["task"] != "#5" {
		t.Fatalf("peek: %v, want follow-ups of #5", out)
	}
	st, ok := w.startKey("follow_ups", "#5")
	if !ok || st.Role != launcher.RolePlanner || st.Rule != string(dispatch.RuleFollowUps) || st.Task != "#5" || st.Head != "#5" || st.LauncherID != "" {
		t.Fatalf("recorded %v %+v, want a follow-up start for #5", ok, st)
	}
	if out := w.peek(); out["work"] != false || out["rule"] != nil {
		t.Fatalf("while it runs: %v, want no work", out)
	}
	w.end()
	if out := w.peek(); out["work"] != false {
		t.Fatalf("after it ended: %v, want no work (its follow-ups are being filed)", out)
	}
}

// #2555: two planner workers asking for a start key at once for the same
// follow-ups record one follow-up start; the other is a plain planner
// start with no task.
func TestWorkerStartConcurrentRecordsOnce(t *testing.T) {
	t.Parallel()
	h, fake := followUpsHost(t, config.PlannerAll)
	m := &meetingStarts{followUpPullsFake: fake, met: make(chan struct{})}
	h.app.Launch.Store = m
	w := newWorkerStartHost(t, h, fake.fakeLaunchers, "planner")
	// The pull requests and issues are read once first, as a worker's peek
	// does before it asks for a key.
	if out := w.peek(); out["work"] != true || out["rule"] != "follow_ups" || out["task"] != "#5" {
		t.Fatalf("peek: %v, want follow-ups of #5", out)
	}
	m.mu.Lock()
	m.armed = true
	m.mu.Unlock()
	before := len(fake.starts)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			req, _ := http.NewRequest(http.MethodPost, w.srv.URL+"/api/v1/work/start-key", strings.NewReader(`{"repo":"acme/app","tier":"standard","rule":"follow_ups","task":"#5"}`))
			req.Header.Set("Authorization", "Bearer "+w.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			codes[i] = resp.StatusCode
		})
	}
	wg.Wait()
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("start keys: %v, want both made", codes)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	added := fake.starts[before:]
	followUps := 0
	for _, st := range added {
		if st.Rule == string(dispatch.RuleFollowUps) {
			followUps++
			if st.Task != "#5" {
				t.Errorf("follow-up start for %q, want #5", st.Task)
			}
		} else if st.Rule != string(dispatch.RulePlanner) || st.Task != "" {
			t.Errorf("other start %+v, want a plain planner start", st)
		}
	}
	if len(added) != 2 || followUps != 1 {
		t.Fatalf("recorded %+v, want one follow-up start and one plain start", added)
	}
}

// #2535: a question start and a plan start are recorded as such, so a
// question isn't answered twice and a plan counts as plan.
func TestWorkerStartRecordsQuestionsAndPlans(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	h.app.Launch.Store = db
	w := newWorkerStartHost(t, h, db, "planner")
	h.set(func() {
		h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`, `{"number":71,"title":"Task a","body":"Paths: a/**","labels":[{"name":"agent-ready"}]}`, `{"number":72,"title":"Task b","body":"Paths: b/**","labels":[{"name":"agent-ready"}]}`, `{"number":73,"title":"Task c","body":"Paths: c/**","labels":[{"name":"agent-ready"}]}`} // free tasks: no runway start
		h.notes[11] = "[" + note("boss", "Question: which way?", -time.Hour, false) + "]"
		h.perms["boss"] = "write"
	})
	h.app.Router.Config.Planner = config.PlannerQuestions
	out := w.peek()
	if out["work"] != true || out["rule"] != "planner" || out["task"] != "#11" {
		t.Fatalf("question peek: %v", out)
	}
	if st, ok := w.startKey("planner", "#11"); !ok || st.Rule != string(dispatch.RulePlanner) || st.Task != "#11" || st.Head != "#11" {
		t.Fatalf("question start: %v %+v", ok, st)
	}
	w.end()
	if out := w.peek(); out["work"] != false {
		t.Fatalf("question answered: %v, want no work", out)
	}

	h2 := newDispatchHost(t)
	db2 := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	h2.app.Launch.Store = db2
	w2 := newWorkerStartHost(t, h2, db2, "planner")
	h2.set(func() {
		h2.issues = []string{`{"number":12,"title":"Big idea","body":"Do it.","labels":[{"name":"plan"}]}`, `{"number":71,"title":"Task a","body":"Paths: a/**","labels":[{"name":"agent-ready"}]}`, `{"number":72,"title":"Task b","body":"Paths: b/**","labels":[{"name":"agent-ready"}]}`, `{"number":73,"title":"Task c","body":"Paths: c/**","labels":[{"name":"agent-ready"}]}`}
		h2.extra["/repos/acme/app/issues/12/events"] = fmt.Sprintf(`[{"event":"labeled","actor":{"login":"boss"},"label":{"name":"plan"},"created_at":%q}]`, dispatchNow.Add(-time.Hour).Format(time.RFC3339))
		h2.perms["boss"] = "write"
	})
	h2.app.Router.Config.Planner = config.PlannerQuestionsAndPlans
	out = w2.peek()
	if out["work"] != true || out["rule"] != "plan" || out["task"] != "#12" {
		t.Fatalf("plan peek: %v", out)
	}
	if st, ok := w2.startKey("plan", "#12"); !ok || st.Rule != string(dispatch.RulePlan) || st.Task != "#12" || st.Head != "#12" {
		t.Fatalf("plan start: %v %+v", ok, st)
	}
	w2.end()
	if out := w2.peek(); out["work"] != false {
		t.Fatalf("planned: %v, want no work", out)
	}

	// #2693: an idea start is recorded as an idea start with its task, so
	// the same idea isn't handed out again once the run ends.
	h3 := newDispatchHost(t)
	db3 := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	h3.app.Launch.Store = db3
	w3 := newWorkerStartHost(t, h3, db3, "planner")
	h3.set(func() {
		h3.issues = []string{`{"number":13,"title":"Nice idea","body":"Do it.","labels":[{"name":"idea"}]}`, `{"number":71,"title":"Task a","body":"Paths: internal/a/a.go","labels":[{"name":"agent-ready"}]}`, `{"number":72,"title":"Task b","body":"Paths: internal/b/b.go","labels":[{"name":"agent-ready"}]}`, `{"number":73,"title":"Task c","body":"Paths: internal/c/c.go","labels":[{"name":"agent-ready"}]}`}
		h3.extra["/repos/acme/app/issues/13/events"] = fmt.Sprintf(`[{"event":"labeled","actor":{"login":"boss"},"label":{"name":"idea"},"created_at":%q}]`, dispatchNow.Add(-time.Hour).Format(time.RFC3339))
		h3.perms["boss"] = "write"
	})
	h3.app.Router.Config.Planner = config.PlannerAll
	h3.app.Router.Config.Ideas = config.IdeasDecide
	out = w3.peek()
	if out["work"] != true || out["rule"] != "idea" || out["task"] != "#13" {
		t.Fatalf("idea peek: %v", out)
	}
	if st, ok := w3.startKey("idea", "#13"); !ok || st.Rule != string(dispatch.RuleIdea) || st.Task != "#13" || st.Head != "#13" {
		t.Fatalf("idea start: %v %+v", ok, st)
	}
	w3.end()
	if out := w3.peek(); out["work"] != false {
		t.Fatalf("idea decided: %v, want no work", out)
	}
}

// #2535: what the worker sends is only compared: a rule or task that
// isn't Mergepace's decision, or none (an older worker), is recorded as a
// plain planner start with no task, which still holds the next one while
// it runs. A builder key's start is recorded by nobody here, as before.
func TestWorkerStartRecordsOnlyItsOwnDecision(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ rule, task string }{{"plan", "#5"}, {"follow_ups", "#7"}, {"", ""}} {
		h, fake := followUpsHost(t, config.PlannerAll)
		w := newWorkerStartHost(t, h, fake.fakeLaunchers, "planner")
		st, ok := w.startKey(c.rule, c.task)
		if !ok || st.Role != launcher.RolePlanner || st.Rule != string(dispatch.RulePlanner) || st.Task != "" || st.Head != "" {
			t.Fatalf("sent %q %q: recorded %v %+v, want a plain planner start", c.rule, c.task, ok, st)
		}
		if out := w.peek(); out["work"] != false {
			t.Fatalf("sent %q %q: %v, want no work while it runs", c.rule, c.task, out)
		}
	}

	h, fake := followUpsHost(t, config.PlannerAll)
	w := newWorkerStartHost(t, h, fake.fakeLaunchers, "builder")
	before := len(fake.starts)
	if _, ok := w.startKey("follow_ups", "#5"); ok || len(fake.starts) != before {
		t.Fatalf("builder key: a start was recorded: %+v", fake.starts)
	}
}

// #2535: a start that can't be recorded gets no start key (it wouldn't be
// counted); one whose key then can't be made is marked failed, so it
// doesn't count.
func TestWorkerStartUnrecorded(t *testing.T) {
	t.Parallel()
	h, fake := followUpsHost(t, config.PlannerAll)
	w := newWorkerStartHost(t, h, fake.fakeLaunchers, "planner")
	fake.mu.Lock()
	fake.down = true
	fake.mu.Unlock()
	st, out := post(t, w.srv.URL+"/api/v1/work/start-key", w.token, `{"repo":"acme/app","rule":"follow_ups","task":"#5"}`)
	if st != http.StatusServiceUnavailable || out["token"] != nil {
		t.Fatalf("store down: %d %v, want 503 and no key", st, out)
	}
	fake.mu.Lock()
	fake.down = false
	fake.mu.Unlock()
	for range agenttoken.MaxLiveStarts {
		w.startKey("", "")
	}
	if st, out := post(t, w.srv.URL+"/api/v1/work/start-key", w.token, `{"repo":"acme/app"}`); st != http.StatusTooManyRequests || out["token"] != nil {
		t.Fatalf("too many runs: %d %v, want 429", st, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	last := fake.starts[len(fake.starts)-1]
	if last.Role != launcher.RolePlanner || last.Result != launcher.ResultFailed {
		t.Fatalf("start with no key: %+v, want it marked failed", last)
	}
}

// #2564: two planner work checks at once on a cold cache both find the
// question waiting: the second waits for the read under way instead of
// answering "couldn't read". A read that really fails is still no work,
// for both.
func TestRoleWorkConcurrentColdReads(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, failing bool) (*Server, *gateTransport) {
		h := newDispatchHost(t)
		h.app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
		h.app.Router.Config.Planner = config.PlannerQuestions
		h.set(func() {
			h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`, `{"number":71,"title":"Task a","body":"Paths: a/**","labels":[{"name":"agent-ready"}]}`, `{"number":72,"title":"Task b","body":"Paths: b/**","labels":[{"name":"agent-ready"}]}`, `{"number":73,"title":"Task c","body":"Paths: c/**","labels":[{"name":"agent-ready"}]}`} // free tasks: no runway start
			h.notes[11] = "[" + note("boss", "Question: which way?", -time.Hour, false) + "]"
			h.perms["boss"] = "write"
			h.failing["questions"] = failing
		})
		g := &gateTransport{next: githubtest.HTTP(h.srv).Transport, started: make(chan struct{}), release: make(chan struct{})}
		h.app.Router.Src = &github.Client{BaseURL: h.srv.URL, HTTP: &http.Client{Transport: g}}
		return h.app, g
	}
	both := func(t *testing.T, app *Server, g *gateTransport) [2]bool {
		t.Helper()
		var got [2]bool
		var errs [2]error
		var wg sync.WaitGroup
		check := func(i int) {
			_, got[i], errs[i] = app.roleWork(t.Context(), "acme/app", dispatch.RolePlanner, dispatch.TierStrong)
		}
		wg.Go(func() { check(0) })
		<-g.started // the first read is under way
		second := make(chan struct{})
		go func() { defer close(second); check(1) }()
		// The second call either joins the read under way (the fix) or
		// answers at once (the bug); either way, then let the read go on.
		waitUntil(t, "the second check to join the read or answer", func() bool {
			select {
			case <-second:
				return true
			default:
			}
			return questionsOf(app).joinersOf("questions", "acme/app") != 0
		})
		close(g.release)
		wg.Wait()
		<-second
		for i, err := range errs {
			if err != nil {
				t.Fatalf("check %d: %v", i, err)
			}
		}
		return got
	}

	app, g := setup(t, false)
	if got := both(t, app, g); !got[0] || !got[1] {
		t.Fatalf("work = %v, want both to find the question waiting", got)
	}
	app, g = setup(t, true)
	if got := both(t, app, g); got[0] || got[1] {
		t.Fatalf("failed read: work = %v, want none for both", got)
	}
}

// A caller that joins a read under way and whose own request ends first
// gets "can't tell" (nothing starts), not an empty list.
func TestPlannerListsJoinerGivesUp(t *testing.T) {
	t.Parallel()

	p := &plannerLists{}
	started, release := make(chan struct{}), make(chan struct{})
	read := func(context.Context, string) ([]route.Question, bool) {
		close(started)
		<-release
		return []route.Question{{Ref: "#1"}}, false
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if list, unread := p.join(context.Background(), "questions", "acme/app", read); unread || len(list) != 1 {
			t.Errorf("first: %v %v, want the list", list, unread)
		}
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if list, unread := p.join(ctx, "questions", "Acme/App", read); !unread || list != nil {
		t.Errorf("joiner gone: %v %v, want unread", list, unread)
	}
	close(release)
	<-done
	if n := p.joinersOf("questions", "acme/app"); n != 0 {
		t.Errorf("a finished read is still kept: %d joiners", n)
	}
}

func TestAskedVia(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]string{
		route.UsageBudget: "usage_budget via next_task", route.UsagePace: "usage_pace via next_task",
		route.QuietHours: "quiet_hours via next_task", route.PlanLimit: "plan_limit via next_task",
		route.FilesInUse: route.FilesInUse, "": "",
	} {
		if got := askedVia(route.Result{Status: route.Wait, Why: why}, "next_task").Why; got != want {
			t.Errorf("askedVia(%q) = %q, want %q", why, got, want)
		}
	}
}

// "Remove needs-answer" (#3365) is for people with write access, and only
// for a question that is settled now: with nothing settled it changes
// nothing and says so.
func TestRemoveQuestionLabelOnlyWhenSettled(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	press := func() (int, string) {
		form := strings.NewReader("ref=%2312")
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/remove-question-label", form)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	if code, body := press(); code != http.StatusForbidden || !strings.Contains(body, "write access") {
		t.Errorf("read access: %d %q, want 403 saying who may", code, body)
	}
	forgetPerms(app)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	if code, body := press(); code != http.StatusConflict || !strings.Contains(body, "Nothing was changed") {
		t.Errorf("nothing settled: %d %q, want 409 and nothing changed", code, body)
	}
}

// The planner's start_info text names the repository's saved design.paths,
// and the default when none are saved.
func TestStartInfoPlannerDesignPaths(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	now := app.Now()
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "question", Task: "#7", At: now.Add(-time.Minute), Result: launcher.ResultPending})
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if got := app.designPaths(context.Background(), "acme/app"); !slices.Equal(got, []string{"docs/design/**"}) {
		t.Fatalf("not saved: %v", got)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DesignPaths = []string{"specs/**", "rfcs/*.md"} }); err != nil {
		t.Fatal(err)
	}
	got, err := ask(octo, `{"start_id":"s-00000000e2"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.RoleText, "under specs/**, rfcs/*.md, one of the tasks") {
		t.Fatalf("planner text lacks the saved paths:\n%s", got.RoleText)
	}
}
