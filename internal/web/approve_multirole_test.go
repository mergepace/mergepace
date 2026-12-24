package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/settings"
)

// approveAs is approve_pr's checks and approval for a connector session
// (agent is login/name) of pull request 42's head abc123.
func (s *Server) approveAs(ctx context.Context, agent string) (approvals.Approval, error) {
	if err := s.mcpRoleCheck(ctx, "acme/app", agent, useApprove); err != nil {
		return approvals.Approval{}, err
	}
	return s.approve(ctx, "acme/app", 42, agent, "abc123")
}

// #796: a launcher with several roles that keeps RunsAs's account ID binds
// that account: renamed, its connector calls are still held to the
// launcher's starts; whoever takes the old login isn't. A session whose
// account ID isn't known matches by login (stricter), and a launcher saved
// without an ID compares by login.
func TestMultiRoleRunsAsByAccountID(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	db := newStartsDB()
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo", RunsAsID: 1}
	db.saved["l-2"] = launcher.Launcher{ID: "l-2", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "hubot"}
	app.Launch.Store = db
	ctx := context.Background()
	as := func(login string, id int64) context.Context {
		return context.WithValue(ctx, mcpUserKey{}, &oauth.User{Login: login, ID: id})
	}
	for _, c := range []struct {
		name    string
		ctx     context.Context
		login   string
		refused bool
	}{
		{"the account, renamed", as("octo-new", 1), "octo-new", true},
		{"the account, same login", as("octo", 1), "octo", true},
		{"a new owner of the old login", as("octo", 2), "octo", false},
		{"the old login, account unknown", ctx, "octo", true},
		{"a launcher without an ID, by login", as("hubot", 7), "hubot", true},
		{"another login", as("someone", 9), "someone", false},
	} {
		msg, err := app.roleRefusal(c.ctx, "acme/app", c.login+"/rev", "", c.login, useApprove)
		if err != nil || (msg != "") != c.refused {
			t.Errorf("%s: %q %v, want refused %v", c.name, msg, err, c.refused)
		}
	}
}

// A run of a launcher with several roles can use only a start of that
// launcher, still open, and approve only under a start whose run never took
// a claim under any name (#662): start IDs are listed in repo_status, so
// borrowing another's must not count.
func TestMultiRoleStartMustBeTheLaunchers(t *testing.T) {
	_, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	now := time.Now()
	rev := func(id, lid string, at time.Time, res launcher.Result) launcher.Start {
		return launcher.Start{ID: id, Repo: "acme/app", LauncherID: lid, Role: launcher.RoleReviewer, Rule: "review", PR: 42, Head: "abc123", At: at, Result: res}
	}
	db := newStartsDB(
		rev("s-00000000a1", "l-1", now.Add(-time.Minute), launcher.ResultSent),
		rev("s-00000000e9", "l-other", now.Add(-time.Minute), launcher.ResultSent),
		rev("s-00000000e8", "l-1", now.Add(-48*time.Hour), launcher.ResultSent),
		rev("s-00000000e7", "l-1", now.Add(-time.Minute), launcher.ResultFailed),
		rev("s-00000000a2", "l-1", now.Add(-time.Minute), launcher.ResultPending),
		rev("s-00000000a3", "l-1", now.Add(-time.Minute), launcher.ResultSent),
		rev("s-00000000a4", "l-1", now.Add(-time.Minute), launcher.ResultSent),
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-other", Role: launcher.RoleBuilder, Rule: "new_work", Task: "#5", At: now.Add(-time.Minute), Result: launcher.ResultSent},
	)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	app.Launch.Store = db
	// Runs of a2, a3 and a4 took claims under other names: in the saved log,
	// held now, and in recent events.
	db.claimed = []string{"octo/other-s-00000000a2"}
	if _, err := app.Router.Leases.Grant("acme/app", "octo/b-s-00000000a3", "#6", nil, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	app.Events.Add(events.Event{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "hubot/x-S-00000000A4", Task: "#7"})
	ctx := context.Background()
	for _, c := range []struct {
		agent string
		use   roleUse
		want  string
	}{
		{"octo/borrow-s-00000000e9", useApprove, "wasn't made by launcher l-1"},
		{"octo/b-s-00000000c1", useTake, "wasn't made by launcher l-1"},
		{"octo/rev-s-00000000e8", useApprove, "is over"},
		{"octo/rev-s-00000000e7", useApprove, "is over"},
		{"octo/rev-s-00000000a2", useApprove, "took a task"},
		{"octo/rev-s-00000000a3", useApprove, "took a task"},
		{"octo/rev-s-00000000a4", useApprove, "took a task"},
	} {
		msg, err := app.roleRefusal(ctx, "acme/app", c.agent, "", "octo", c.use)
		if err != nil || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q %v, want refused with %q", c.agent, msg, err, c.want)
		}
	}
	if msg, err := app.roleRefusal(ctx, "acme/app", "octo/rev-s-00000000a1", "", "octo", useApprove); msg != "" || err != nil {
		t.Fatalf("the launcher's own open reviewer start: %q %v, want allowed", msg, err)
	}
	// Another login isn't the launcher's run: another launcher's start is its own.
	if msg, err := app.roleRefusal(ctx, "acme/app", "hubot/rev-s-00000000e9", "", "hubot", useApprove); msg != "" || err != nil {
		t.Fatalf("another login: %q %v, want allowed", msg, err)
	}
	// Through the connector, the borrowed start's approval doesn't count.
	octo := context.WithValue(ctx, mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if _, err := app.approveAs(octo, "octo/borrow-s-00000000e9"); err == nil {
		t.Fatal("approval under another launcher's reviewer start: allowed")
	}
	// A start's claims that can't be read refuse (fail closed).
	app.per.roleMemo.clear()
	app.roleMemo() // fresh memo
	if _, err := app.startOf(ctx, "acme/app", "s-00000000a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.multiRoleLaunchers(ctx, "acme/app", "octo", 0); err != nil {
		t.Fatal(err)
	}
	db.setDown()
	if _, err := app.roleRefusal(ctx, "acme/app", "octo/rev-s-00000000a1", "", "octo", useApprove); err == nil {
		t.Fatal("claims unreadable: allowed, want refused")
	}
}

// One login may run several launchers with several roles (one per tier,
// say): each one's own starts are allowed, and a start of a launcher that
// login doesn't run is still refused.
func TestMultiRoleLaunchersShareRunsAs(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	now := time.Now().Add(-time.Minute)
	start := func(id, lid string, role launcher.Role) launcher.Start {
		st := launcher.Start{ID: id, Repo: "acme/app", LauncherID: lid, Role: role, At: now, Result: launcher.ResultSent}
		if role == launcher.RoleReviewer {
			st.Rule, st.PR, st.Head = "review", 42, "abc123"
		} else {
			st.Rule, st.Task = "new_work", "#5"
		}
		return st
	}
	db := newStartsDB(
		start("s-00000000a1", "l-1", launcher.RoleBuilder),
		start("s-00000000a2", "l-1", launcher.RoleReviewer),
		start("s-00000000b1", "l-2", launcher.RoleBuilder),
		start("s-00000000b2", "l-2", launcher.RoleReviewer),
		start("s-00000000c1", "l-3", launcher.RoleBuilder),
	)
	both := []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}
	db.saved["l-2"] = launcher.Launcher{ID: "l-2", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: both, RunsAs: "Octo", Tier: "strong"}
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: both, RunsAs: "octo", Tier: "light"}
	db.saved["l-3"] = launcher.Launcher{ID: "l-3", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: both, RunsAs: "hubot"}
	app.Launch.Store = db
	ctx := context.Background()
	for _, c := range []struct {
		agent string
		use   roleUse
	}{
		{"octo/b-s-00000000a1", useTake},
		{"octo/rev-s-00000000a2", useApprove},
		{"octo/b-s-00000000b1", useTake},
		{"octo/rev-s-00000000b2", useApprove},
	} {
		if msg, err := app.roleRefusal(ctx, "acme/app", c.agent, "", "octo", c.use); msg != "" || err != nil {
			t.Errorf("%s: %q %v, want allowed", c.agent, msg, err)
		}
	}
	msg, err := app.roleRefusal(ctx, "acme/app", "octo/b-s-00000000c1", "", "octo", useTake)
	if err != nil || !strings.Contains(msg, "wasn't made by launchers l-1 and l-2") {
		t.Errorf("another login's launcher's start: %q %v, want refused naming l-1 and l-2", msg, err)
	}
	msg, err = app.roleRefusal(ctx, "acme/app", "octo/b1", "", "octo", useTake)
	if err != nil || !strings.Contains(msg, "runs launchers l-1 and l-2, which start several roles") {
		t.Errorf("no start ID: %q %v, want refused naming l-1 and l-2", msg, err)
	}
}

// #1484: an approval that adds no reviewer for the commit (the same stable
// name under another start ID, or another name through the same access
// key) is answered same_reviewer, saying so and what is needed next; a
// plain repeat and a first approval stay "approved". The counting is
// unchanged: still one reviewer.
func TestApproveSameReviewerSaysSo(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	approve := func(agent string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/approve", "tok", `{"repo":"acme/app","pr":42,"agent":"`+agent+`","head":"abc123"}`)
	}
	if code, out := approve("reviewer-s-1111"); code != http.StatusOK || out["status"] != "approved" || out["message"] != nil {
		t.Fatalf("first approval: %d %v", code, out)
	}
	if code, out := approve("reviewer-s-1111"); code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("the same name again: %d %v", code, out)
	}
	code, out := approve("reviewer-s-2222")
	if code != http.StatusOK || out["status"] != "same_reviewer" || out["counts_with"] != "reviewer" {
		t.Fatalf("another start ID of the same name: %d %v", code, out)
	}
	msg, _ := out["message"].(string)
	for _, want := range []string{"adds no reviewer", "earlier approval by reviewer as one reviewer", "another name, through its own access key", "#42"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	// Another name through the same key: one reviewer too.
	if code, out := approve("other"); code != http.StatusOK || out["status"] != "same_reviewer" ||
		!strings.Contains(out["message"].(string), "the same access key") {
		t.Fatalf("another name through the same key: %d %v", code, out)
	}
	// Nothing counts that didn't: still one reviewer.
	app.forgetPR("acme/app", 42)
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false || !strings.Contains(out["why"].(string), "(1 so far)") {
		t.Fatalf("approvals of one reviewer counted apart: %v", out)
	}
}

// approve_pr through the connector answers the same way: two start IDs of
// one reviewer name are one reviewer, and so are two names of one account
// (#1633).
func TestApprovePRSameReviewerConnector(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	ctx := context.Background()
	for i, c := range []struct {
		agent, status string
		id            int64
	}{
		{"octo/reviewer-s-1111", "approved", 1},
		{"octo/reviewer-s-2222", "same_reviewer", 1},
		{"octo/reviewer-2", "same_reviewer", 1}, // another name of the same account: the same reviewer
		{"lead/reviewer-s-3333", "approved", 9},
	} {
		a, err := app.approve(connectorCtx(strings.Split(c.agent, "/")[0], c.id), "acme/app", 42, c.agent, "abc123")
		if err != nil {
			t.Fatalf("%d %s: %v", i, c.agent, err)
		}
		out := app.approveAnswer(ctx, a)
		if out["status"] != c.status {
			t.Errorf("%d %s: %v, want %s", i, c.agent, out, c.status)
		}
		if c.agent == "octo/reviewer-2" && !strings.Contains(fmt.Sprint(out["message"]), "all connector sessions of one GitHub account are one reviewer") {
			t.Errorf("another name of the same account: %v", out["message"])
		}
	}
}

// #1494: same_reviewer compares only with approvals that count. An earlier
// approval through the same key whose session has since claimed a task
// (so it no longer counts) doesn't make the next one "the same reviewer";
// two start IDs of one name approving at the same moment go by the order
// the approvals are listed in (the order the merge rules take them).
func TestSameReviewerOnlyWithCountedApprovals(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	claimed := map[string]bool{}
	app.AgentClaimed = func(_ context.Context, _, agent string) (bool, error) { return claimed[agent], nil }
	approve := func(agent string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/approve", "tok", `{"repo":"acme/app","pr":42,"agent":"`+agent+`","head":"abc123"}`)
	}
	if code, out := approve("old"); code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("first approval: %d %v", code, out)
	}
	claimed["old"] = true // its session took a task since: it doesn't count any more
	if code, out := approve("other"); code != http.StatusOK || out["status"] != "approved" || out["message"] != nil {
		t.Fatalf("same key after an approval that doesn't count: %d %v, want approved", code, out)
	}

	// The same moment: the one listed first counts, the other is the same reviewer.
	ctx := context.Background()
	at := time.Now()
	first := approvals.Approval{Repo: "acme/app", PR: 43, SHA: "def456", Agent: "octo/reviewer-s-1111", At: at, MakerID: 1}
	second := first
	second.Agent = "octo/reviewer-s-2222"
	app.Approvals.Add(first)
	app.Approvals.Add(second)
	if out := app.approveAnswer(ctx, first); out["status"] != "approved" {
		t.Errorf("the one listed first: %v, want approved", out)
	}
	if out := app.approveAnswer(ctx, second); out["status"] != "same_reviewer" || out["counts_with"] != "octo/reviewer" {
		t.Errorf("the one listed second: %v, want same_reviewer with octo/reviewer", out)
	}
}

// #1841: an approval an older server copy saved during a rollout has no
// base (""). same_reviewer compares a new approval with it whenever it
// counts on the new one's base (approvals.Approval.OnBase): the default
// branch, and no base change since it was given. Otherwise (another
// base, a base change since, a timeline that can't be read) it doesn't
// count, so the new approval adds a reviewer.
func TestSameReviewerWithApprovalSavedWithoutBase(t *testing.T) {
	t.Parallel()

	at := time.Now().Add(-time.Hour)
	for _, c := range []struct {
		name, base, timeline, want string
	}{
		{"the default branch, no change since", "main", "", "same_reviewer"},
		{"the base changed since", "main", `[{"event":"base_ref_changed","created_at":"` + at.Add(time.Minute).UTC().Format(time.RFC3339) + `"}]`, "approved"},
		{"the timeline can't be read", "main", "500", "approved"},
		{"another base", "release", "", "approved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, app, h := mergeSite(t)
			app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
			h.timeline = c.timeline
			old := approvals.Approval{Repo: "acme/app", PR: 42, SHA: "abc123", Agent: "octo/reviewer-s-1111", At: at, MakerID: 1}
			now := old
			now.Agent, now.At, now.Base = "octo/reviewer-s-2222", time.Now(), c.base
			app.Approvals.Add(old)
			app.Approvals.Add(now)
			if out := app.approveAnswer(context.Background(), now); out["status"] != c.want {
				t.Fatalf("%v, want %s", out, c.want)
			}
		})
	}
}

// #4132: a login that runs a launcher with several roles may also run
// single-role launchers (a reviewer-only one, builders by tier). Their
// starts are that connector's own: builders take tasks and reviewers
// approve under them. A start of a launcher another login runs is still
// refused, and the other checks (open, never claimed) still apply.
func TestSingleRoleLauncherBesideMultiRole(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	now := time.Now()
	start := func(id, lid string, role launcher.Role, at time.Time) launcher.Start {
		st := launcher.Start{ID: id, Repo: "acme/app", LauncherID: lid, Role: role, At: at, Result: launcher.ResultSent}
		if role == launcher.RoleReviewer {
			st.Rule, st.PR, st.Head = "review", 42, "abc123"
		} else {
			st.Rule, st.Task = "new_work", "#5"
		}
		return st
	}
	db := newStartsDB(
		start("s-00000000a1", "l-rev", launcher.RoleReviewer, now.Add(-time.Minute)),
		start("s-00000000a2", "l-build", launcher.RoleBuilder, now.Add(-time.Minute)),
		start("s-00000000a3", "l-rev", launcher.RoleReviewer, now.Add(-48*time.Hour)),
		start("s-00000000a4", "l-rev", launcher.RoleReviewer, now.Add(-time.Minute)),
		start("s-00000000c1", "l-hubot", launcher.RoleBuilder, now.Add(-time.Minute)),
	)
	db.saved["l-multi"] = launcher.Launcher{ID: "l-multi", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	db.saved["l-rev"] = launcher.Launcher{ID: "l-rev", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, RunsAs: "octo", Tier: "strong"}
	db.saved["l-build"] = launcher.Launcher{ID: "l-build", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo", Tier: "strong"}
	db.saved["l-hubot"] = launcher.Launcher{ID: "l-hubot", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "hubot"}
	app.Launch.Store = db
	db.claimed = []string{"octo/other-s-00000000a4"}
	ctx := context.Background()
	for _, c := range []struct {
		agent string
		use   roleUse
	}{
		{"octo/rev-s-00000000a1", useApprove},
		{"octo/b-s-00000000a2", useTake},
	} {
		if msg, err := app.roleRefusal(ctx, "acme/app", c.agent, "", "octo", c.use); msg != "" || err != nil {
			t.Errorf("%s: %q %v, want allowed", c.agent, msg, err)
		}
	}
	for _, c := range []struct {
		agent string
		use   roleUse
		want  string
	}{
		{"octo/b-s-00000000c1", useTake, "wasn't made by launchers l-build, l-multi and l-rev"},
		{"octo/rev-s-00000000a3", useApprove, "is over"},
		{"octo/rev-s-00000000a4", useApprove, "took a task"},
	} {
		msg, err := app.roleRefusal(ctx, "acme/app", c.agent, "", "octo", c.use)
		if err != nil || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q %v, want refused with %q", c.agent, msg, err, c.want)
		}
	}
	// Without a start ID the connector is still held to starting several
	// roles' launcher only.
	msg, err := app.roleRefusal(ctx, "acme/app", "octo/b1", "", "octo", useTake)
	if err != nil || !strings.Contains(msg, "runs launcher l-multi, which starts several roles") {
		t.Errorf("no start ID: %q %v, want refused naming l-multi", msg, err)
	}
}

// #4180: one account runs a builder launcher and a reviewer launcher, and
// adds a launcher with several roles while their runs work. A start of
// any of them is accepted the same way by every tool that checks a
// start's launcher (next_task, add_files, renew_claim, approve_pr), before
// and after the launcher is added and the remembered launchers and starts
// are read again; a start of another account's launcher is refused by
// each, saying what to do next.
func TestOneStartSameAnswerFromEveryTool(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	clock := &fakeClock{t: time.Now()}
	app.Now = clock.Now
	start := func(id, lid string, role launcher.Role) launcher.Start {
		st := launcher.Start{ID: id, Repo: "acme/app", LauncherID: lid, Role: role, At: clock.Now().Add(-time.Minute), Result: launcher.ResultSent}
		if role == launcher.RoleReviewer {
			st.Rule, st.PR, st.Head = "review", 7, "abc1234"
		} else {
			st.Rule, st.Task = "new_work", "#5"
		}
		return st
	}
	db := newStartsDB(
		start("s-00000000b1", "l-build", launcher.RoleBuilder),
		start("s-00000000b2", "l-multi", launcher.RoleBuilder),
		start("s-00000000a1", "l-rev", launcher.RoleReviewer),
		start("s-00000000c1", "l-hubot", launcher.RoleBuilder),
		start("s-00000000c2", "l-hubot", launcher.RoleReviewer),
	)
	db.saved["l-build"] = launcher.Launcher{ID: "l-build", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1, Tier: "strong"}
	db.saved["l-rev"] = launcher.Launcher{ID: "l-rev", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, RunsAs: "octo", RunsAsID: 1, Tier: "strong"}
	db.saved["l-hubot"] = launcher.Launcher{ID: "l-hubot", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "hubot", RunsAsID: 2}
	app.Launch.Store = db
	octo := connectorCtx("octo", 1)
	call := mcpToolsOf(app)
	for _, b := range []string{"b-s-00000000b1", "b-s-00000000b2"} {
		l, err := app.Router.Leases.GrantBy("acme/app", "octo/"+b, "account:1", "#9-"+b, []string{"x/" + b + "/**"}, time.Hour, clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		for round := range 3 {
			if _, err := call(octo, "next_task", `{"repo":"acme/app","agent":"`+b+`"}`); err != nil {
				t.Fatalf("%s, round %d: next_task: %v", b, round, err)
			}
			if _, err := call(octo, "add_files", `{"lease_id":"`+l.ID+`","paths":["y/`+b+`/f`+fmt.Sprint(round)+`.go"]}`); err != nil {
				t.Fatalf("%s, round %d: add_files: %v", b, round, err)
			}
			if _, err := call(octo, "renew_claim", `{"lease_id":"`+l.ID+`"}`); err != nil {
				t.Fatalf("%s, round %d: renew_claim: %v", b, round, err)
			}
			if round == 0 && b == "b-s-00000000b1" {
				// The account adds a launcher with several roles mid-run.
				db.mu.Lock()
				db.saved["l-multi"] = launcher.Launcher{ID: "l-multi", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
					Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo", RunsAsID: 1}
				db.mu.Unlock()
			}
			clock.Add(multiRoleTTL + startTTL) // what is remembered is read again
		}
	}
	if err := app.mcpRoleCheck(octo, "acme/app", "octo/rev-s-00000000a1", useApprove); err != nil {
		t.Fatalf("approve_pr under the reviewer launcher's start: %v", err)
	}
	// Another account's launcher's start: refused by each, the same way.
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000c1", "account:1", "#11", []string{"z/**"}, time.Hour, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := "Start s-00000000c1 wasn't made by launchers l-build, l-multi and l-rev"
	for name, args := range map[string]string{
		"next_task":   `{"repo":"acme/app","agent":"b-s-00000000c1"}`,
		"add_files":   `{"lease_id":"` + l.ID + `","paths":["z2/a.go"]}`,
		"renew_claim": `{"lease_id":"` + l.ID + `"}`,
	} {
		_, err := call(octo, name, args)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "give back any claim you hold (release_claim), stop, and ask an admin") {
			t.Errorf("%s: %v, want refused with %q and what to do", name, err, want)
		}
	}
	want = strings.Replace(want, "s-00000000c1", "s-00000000c2", 1)
	if err := app.mcpRoleCheck(octo, "acme/app", "octo/rev-s-00000000c2", useApprove); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("approve_pr: %v, want refused with %q", err, want)
	}
}

// mcpToolsOf calls app's connector tools by name.
func mcpToolsOf(app *Server) func(ctx context.Context, name, args string) (any, error) {
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	return func(ctx context.Context, name, args string) (any, error) {
		return tools[name].Call(ctx, json.RawMessage(args))
	}
}

// #4613: a launcher whose account can't be read (runsAsUnread) or is
// disputed (runsAsDisputed) still restricts the connector of its login
// (find matches it by login), but its starts are nobody's own until the
// account is read (all never matches it). A launcher whose account is
// read, or that keeps none, matches as before.
func TestMultiRoleSetUnreadOrDisputed(t *testing.T) {
	t.Parallel()

	for _, acc := range []int64{runsAsUnread, runsAsDisputed} {
		set := multiRoleSet{launchers: []multiRoleRun{
			{id: "l-bad-multi", login: "octo", accID: acc, multi: true},
			{id: "l-bad-one", login: "octo", accID: acc},
			{id: "l-by-login", login: "octo"},
			{id: "l-read", login: "octo", accID: 3},
		}}
		for _, c := range []struct {
			login     string
			id        int64
			find, all string
		}{
			{"octo", 0, "l-bad-multi", "l-by-login l-read"},
			{"octo", 3, "l-bad-multi", "l-by-login l-read"},
			{"octo", 9, "l-bad-multi", "l-by-login"},
			{"octo-new", 3, "", "l-read"},
			{"hubot", 0, "", ""},
			{"hubot", acc, "", ""},
		} {
			if got := strings.Join(set.find(c.login, c.id), " "); got != c.find {
				t.Errorf("account %d: find(%s, %d) = %q, want %q", acc, c.login, c.id, got, c.find)
			}
			if got := strings.Join(set.all(c.login, c.id), " "); got != c.all {
				t.Errorf("account %d: all(%s, %d) = %q, want %q", acc, c.login, c.id, got, c.all)
			}
		}
	}
}
