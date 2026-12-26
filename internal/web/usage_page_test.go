package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// fakeRunUsage is a RunLimitStore over fakeUsage: what each start used and
// reserved (by start ID), and the review hand-outs reserved, one per start
// and pull request as the store keeps them.
type fakeRunUsage struct {
	*fakeUsage
	mu       sync.Mutex
	used     map[string]store.RunUsed
	reserved []store.ReserveItem
	asked    int
	// hold, when set, is the hold every new reservation answers.
	hold *usage.Hold
	err  error
	// ended, when set, makes every reservation answer ErrRunNotInFlight
	// (the run already ended).
	ended bool
}

func (f *fakeRunUsage) RunUsed(_ context.Context, _, start string, _ *store.BudgetCount) (store.RunUsed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return store.RunUsed{}, f.err
	}
	return f.used[start], nil
}

func (f *fakeRunUsage) ReserveRun(_ context.Context, _ store.ReserveChain, item store.ReserveItem) (store.Reserved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.err != nil {
		return store.Reserved{}, f.err
	}
	if f.ended {
		return store.Reserved{}, store.ErrRunNotInFlight
	}
	for _, r := range f.reserved {
		if r.StartID == item.StartID && r.PR == item.PR && r.Kind == item.Kind {
			return store.Reserved{}, nil
		}
	}
	if f.hold != nil {
		return store.Reserved{Held: true, Hold: *f.hold}, nil
	}
	f.reserved = append(f.reserved, item)
	return store.Reserved{IDs: []int64{int64(len(f.reserved))}}, nil
}

// fakeHandOutUsage is route.HandOutUsage with fixed limits.
type fakeHandOutUsage struct {
	mu     sync.Mutex
	limits route.UsageLimits
	err    error
}

func (f *fakeHandOutUsage) Limits(context.Context, string, time.Time) (route.UsageLimits, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limits, f.err
}

func (f *fakeHandOutUsage) Reserve(context.Context, any, string, route.UsageLimits, route.Reservation) (usage.Hold, bool, error) {
	return usage.Hold{}, false, nil
}

func (f *fakeHandOutUsage) set(l route.UsageLimits) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = l
}

const (
	runBuilder  = "builder-s-00000000b1"
	runReviewer = "octo/reviewer-s-00000000a1"
)

// runLimitApp is handoutApp with settings at levels on (no setting saved:
// the defaults, 180 minutes and 5 reviews per run), a usage store that
// reads runs' usage (fakeRunUsage), usage limits on hand-outs with no
// budget (fakeHandOutUsage), and its API at srv with the server-wide key
// "tok".
func runLimitApp(t *testing.T) (app *Server, srv *httptest.Server, now *time.Time, fl *fakeLevels, ru *fakeRunUsage, hu *fakeHandOutUsage) {
	t.Helper()
	app, now = handoutApp(t)
	fl = &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	ru = &fakeRunUsage{fakeUsage: &fakeUsage{ids: map[string]bool{}}, used: map[string]store.RunUsed{}}
	app.Usage = ru
	hu = &fakeHandOutUsage{limits: route.UsageLimits{On: true}}
	app.Router.Usage = hu
	app.APIToken = "tok"
	srv = serveApp(t, app)
	return app, srv, now, fl, ru, hu
}

// runHeldEvents is the task_held run_limit events of repo, as "task agent".
func runHeldEvents(app *Server) []string {
	var out []string
	pending, _ := app.Events.Pending()
	for _, e := range pending {
		if e.Kind == events.TaskHeld && e.Detail == route.RunLimit {
			out = append(out, e.Task+" "+e.Agent)
		}
	}
	return out
}

// askedDetails is the task_asked details recorded for agent.
func askedDetails(app *Server, agent string) []string {
	var out []string
	pending, _ := app.Events.Pending()
	for _, e := range pending {
		if e.Kind == events.TaskAsked && e.Agent == agent {
			out = append(out, e.Detail)
		}
	}
	return out
}

// #315: a run past its most minutes per run is told run_limit at
// next_task and claim_task, and its claim isn't renewed (it ends at its
// time); each is recorded as task_held run_limit on the task it holds,
// once. Under the limit, or with a higher limit set, nothing changes.
func TestRunLimitMinutes(t *testing.T) {
	t.Parallel()

	app, srv, now, fl, _, _ := runLimitApp(t)
	ctx := context.Background()
	l, err := app.Router.Leases.Grant("acme/app", runBuilder, "#5", []string{"web/**"}, 4*time.Hour, *now)
	if err != nil {
		t.Fatal(err)
	}
	// 10 minutes in: not over.
	if res, held := app.runHeld(ctx, "acme/app", runBuilder); held {
		t.Fatalf("10 minutes in: %+v", res)
	}
	if out, held := app.renewHeld(ctx, l); held {
		t.Fatalf("10 minutes in, renew: %+v", out)
	}
	// 180 minutes after its start.
	*now = now.Add(170 * time.Minute)
	code, out := post(t, srv.URL+"/api/v1/next", "tok", `{"repo":"acme/app","agent":"`+runBuilder+`"}`)
	want := "This run reached its limit (180 min). Push what you have, unless your pull request is open, give the task back with release_claim and a why that says what is left, and stop."
	if code != http.StatusOK || out["status"] != "wait" || out["why"] != route.RunLimit || out["reason"] != want {
		t.Fatalf("next_task: %d %v", code, out)
	}
	code, out = post(t, srv.URL+"/api/v1/claim", "tok", `{"repo":"acme/app","agent":"`+runBuilder+`","task":"#6","paths":["api/**"]}`)
	if code != http.StatusOK || out["status"] != "wait" || out["why"] != route.RunLimit {
		t.Fatalf("claim_task: %d %v", code, out)
	}
	code, out = post(t, srv.URL+"/api/v1/renew", "tok", `{"lease_id":"`+l.ID+`"}`)
	if code != http.StatusOK || out["renewed"] != false || out["why"] != route.RunLimit || out["reason"] != want {
		t.Fatalf("renew_claim: %d %v", code, out)
	}
	if got, _ := app.Router.Leases.Get(l.ID, *now); !got.Expires.Equal(l.Expires) {
		t.Errorf("the claim was renewed: expires %v, was %v", got.Expires, l.Expires)
	}
	if got := runHeldEvents(app); !slices.Equal(got, []string{"#5 " + runBuilder}) {
		t.Errorf("task_held run_limit: %v, want once on #5", got)
	}
	if got := askedDetails(app, runBuilder); !slices.Equal(got, []string{"run_limit via next_task", "run_limit via claim_task"}) {
		t.Errorf("task_asked: %v", got)
	}

	// A higher limit set at the repository: renewed again.
	fl.set(&fl.repo, levelsRepo, levels.RunMinutes, levels.Entry{Value: 240})
	app.LevelsChanged()
	code, out = post(t, srv.URL+"/api/v1/renew", "tok", `{"lease_id":"`+l.ID+`"}`)
	if code != http.StatusOK || out["renewed"] != true || out["why"] != nil {
		t.Fatalf("renew under 240 minutes: %d %v", code, out)
	}
	// Settings that can't be read: the router answers (it reads them too
	// and hands nothing out), not a run limit.
	fl.setFail(true)
	app.LevelsChanged()
	if res, held := app.runHeld(ctx, "acme/app", runBuilder); held {
		t.Fatalf("settings unread: %+v", res)
	}
	if _, err := app.approveRunCheck(ctx, "acme/app", "reviewer-s-00000000a1", 8); !errors.Is(err, errRunUnread) {
		t.Fatalf("approve with settings unread: %v, want refused", err)
	}
	if got := handOutAs(ctx, app, runReviewer, false, waitingAnswer(8, "bbb111")); got != nil && got.Status == handoutYours {
		t.Fatalf("hand-out with settings unread: %+v", got)
	}
}

// #315: a run without a start ID counts its minutes from each claim: the
// claim's renewal is refused once the claim is older than the limit, and
// its usage isn't checked.
func TestRunLimitMinutesWithoutStart(t *testing.T) {
	t.Parallel()

	app, _, now, _, ru, _ := runLimitApp(t)
	ctx := context.Background()
	l, err := app.Router.Leases.Grant("acme/app", "poller", "#5", []string{"web/**"}, 4*time.Hour, now.Add(-179*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if out, held := app.renewHeld(ctx, l); held {
		t.Fatalf("179 minutes: %+v", out)
	}
	*now = now.Add(time.Minute)
	out, held := app.renewHeld(ctx, l)
	if !held || out.Renewed || out.Why != route.RunLimit {
		t.Fatalf("180 minutes: %+v", out)
	}
	if res, held := app.runHeld(ctx, "acme/app", "poller"); !held || res.Why != route.RunLimit {
		t.Fatalf("next_task at 180 minutes: %+v", res)
	}
	// Another agent, with no claim, isn't held.
	if res, held := app.runHeld(ctx, "acme/app", "other"); held {
		t.Fatalf("an agent with no claim: %+v", res)
	}
	if ru.asked != 0 {
		t.Errorf("a run without a start reserved %d times", ru.asked)
	}
}

// #315: most usage per run: a set limit for the run's role, or twice what
// the run reserved while a usage budget is set; none otherwise. It is
// checked at report_usage (snapshots) and next_task, with the sentence
// naming the limit; a reviewer's sentence says to finish its review.
func TestRunLimitUsage(t *testing.T) {
	t.Parallel()

	app, srv, _, fl, ru, _ := runLimitApp(t)
	ctx := context.Background()
	ru.used["s-00000000b1"] = store.RunUsed{Used: 300_000, Reserved: 100_000, Role: "builder"}
	report := func(id, kind string) map[string]any {
		t.Helper()
		code, out := post(t, srv.URL+"/api/v1/usage", "tok", `{"repo":"acme/app","report_id":"`+id+`","agent":"`+runBuilder+`","start_id":"s-00000000b1","kind":"`+kind+`","tokens":{"read":1}}`)
		if code != http.StatusAccepted {
			t.Fatalf("report %s: %d %v", id, code, out)
		}
		return out
	}
	// No budget, no limit: off.
	if out := report("u1", "snapshot"); out["why"] != nil {
		t.Fatalf("no limit: %v", out)
	}
	// A budget: twice what it reserved (200k), and it used 300k.
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 5_000_000, Window: settings.WindowRolling, Hours: 5}}})
	app.LevelsChanged()
	want := "This run reached its limit (180 min / about 200k tokens). Push what you have, unless your pull request is open, give the task back with release_claim and a why that says what is left, and stop."
	if out := report("u2", "snapshot"); out["why"] != route.RunLimit || out["reason"] != want {
		t.Fatalf("over twice reserved: %v", out)
	}
	if res, held := app.runHeld(ctx, "acme/app", runBuilder); !held || res.Why != route.RunLimit || res.Reason != want {
		t.Fatalf("next_task over twice reserved: %+v", res)
	}
	// A final report ends the run: nothing to tell it.
	if out := report("u3", "final"); out["why"] != nil {
		t.Fatalf("final report: %v", out)
	}
	// A set limit for builders above what it used: not over.
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{Value: settings.RunUsage{"builder": 400_000}})
	app.LevelsChanged()
	if res, held := app.runHeld(ctx, "acme/app", runBuilder); held {
		t.Fatalf("under a set limit: %+v", res)
	}
	// A reviewer run over it is told to finish its review.
	ru.used["s-00000000a1"] = store.RunUsed{Used: 900_000, Reserved: 100_000, Role: "reviewer"}
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{Value: settings.RunUsage{"reviewer": 500_000}})
	app.LevelsChanged()
	got := handOutAs(ctx, app, runReviewer, false, waitingAnswer(8, "bbb111"))
	if got == nil || got.Status != handoutHeld || got.Why != route.RunLimit || got.Message != route.ReviewRunLimit {
		t.Fatalf("reviewer over its usage: %+v", got)
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Errorf("%d hand-outs to a run past its limit", n)
	}
	// Usage that can't be read: nothing handed out (fail closed).
	ru.mu.Lock()
	ru.err = errors.New("down")
	ru.mu.Unlock()
	if res, held := app.runHeld(ctx, "acme/app", runBuilder); !held || res.Why != "" || res.Reason != runLimitUnread {
		t.Fatalf("usage unread: %+v", res)
	}
	if got := handOutAs(ctx, app, runReviewer, false, waitingAnswer(8, "bbb111")); got == nil || got.Status != handoutHeld || got.Why != "" {
		t.Fatalf("reviewer, usage unread: %+v", got)
	}
}

// #315: a reviewer run's can_merge on a head waiting for a reviewer agent
// is a review hand-out: it reserves one review estimate (asking again, or
// once more after the hand-out lapsed, reserves nothing more), is held by
// quiet hours, a plan limit or a budget it doesn't fit (recorded as
// task_asked via can_merge), and after 5 reviews (the default) the 6th
// pull request is refused, at can_merge and at approve_pr.
func TestRunLimitReviews(t *testing.T) {
	t.Parallel()

	app, srv, now, _, ru, hu := runLimitApp(t)
	ctx := context.Background()
	for i := range 5 {
		pr := 20 + i
		got := handOutAs(ctx, app, runReviewer, false, waitingAnswer(pr, fmt.Sprintf("%040x", pr)))
		if got == nil || got.Status != handoutYours {
			t.Fatalf("review %d: %+v", i+1, got)
		}
		if i == 0 {
			// Asking again, and again once the hand-out lapsed: one
			// reservation for the pull request.
			handOutAs(ctx, app, runReviewer, false, waitingAnswer(pr, fmt.Sprintf("%040x", pr)))
			*now = now.Add(dispatch.HandoutIdle)
			if got := handOutAs(ctx, app, runReviewer, false, waitingAnswer(pr, fmt.Sprintf("%040x", pr))); got == nil || got.Status != handoutYours {
				t.Fatalf("again after it lapsed: %+v", got)
			}
		}
		if i < 4 {
			*now = now.Add(dispatch.HandoutIdle) // lapses, so the run may take the next
		}
	}
	if len(ru.reserved) != 5 {
		t.Fatalf("%d reservations, want one per pull request: %+v", len(ru.reserved), ru.reserved)
	}
	for _, r := range ru.reserved {
		if r.StartID != "s-00000000a1" || r.Kind != usage.ReserveReview || !r.Finishing || r.HighEnd <= 0 {
			t.Errorf("reservation %+v", r)
		}
	}
	// The 6th (while the 5th is still its own): refused, at can_merge and
	// at approve_pr (not recorded).
	got := handOutAs(ctx, app, runReviewer, false, waitingAnswer(30, fmt.Sprintf("%040x", 30)))
	if got == nil || got.Status != handoutHeld || got.Why != route.RunLimit || got.Message != route.ReviewRunLimit {
		t.Fatalf("6th review: %+v", got)
	}
	if len(ru.reserved) != 5 {
		t.Errorf("the 6th reserved: %+v", ru.reserved)
	}
	code, out := post(t, srv.URL+"/api/v1/approve", "tok", fmt.Sprintf(`{"repo":"acme/app","pr":30,"agent":"reviewer-s-00000000a1","head":"%040x"}`, 30))
	if code != http.StatusOK || out["status"] != "not_approved" || out["why"] != route.RunLimit || !strings.Contains(fmt.Sprint(out["reason"]), "5 reviews per run") {
		t.Fatalf("approve_pr of the 6th: %d %v", code, out)
	}
	if n := countKind(app, events.Approved); n != 0 {
		t.Errorf("%d approvals recorded", n)
	}
	// One of its 5 may still be approved: the check lets it through.
	if _, err := app.approveRunCheck(ctx, "acme/app", "reviewer-s-00000000a1", 24); err != nil {
		t.Errorf("approving one of its own 5: %v", err)
	}
	if got := askedDetails(app, runReviewer); !slices.Contains(got, "run_limit via can_merge") {
		t.Errorf("task_asked: %v", got)
	}

	// Another reviewer start: quiet hours hold it, then a plan limit,
	// then a budget it doesn't fit; nothing is reserved or handed out.
	other := "octo/reviewer-s-00000000a2"
	ans := waitingAnswer(40, fmt.Sprintf("%040x", 40))
	hu.set(route.UsageLimits{On: true, QuietUntil: now.Add(time.Hour)})
	if got := handOutAs(ctx, app, other, false, ans); got == nil || got.Status != handoutHeld || got.Why != route.QuietHours || !strings.Contains(got.Message, "quiet hours") {
		t.Fatalf("quiet hours: %+v", got)
	}
	hu.set(route.UsageLimits{On: true, PlanHeldUntil: now.Add(time.Hour), PlanWindow: usage.FiveHourWindow})
	if got := handOutAs(ctx, app, other, false, ans); got == nil || got.Status != handoutHeld || got.Why != route.PlanLimit {
		t.Fatalf("plan limit: %+v", got)
	}
	hu.set(route.UsageLimits{On: true})
	ru.mu.Lock()
	ru.hold = &usage.Hold{Why: usage.WhyUsageBudget, Until: now.Add(time.Hour)}
	ru.mu.Unlock()
	if got := handOutAs(ctx, app, other, false, ans); got == nil || got.Status != handoutHeld || got.Why != route.UsageBudget {
		t.Fatalf("budget: %+v", got)
	}
	if got := askedDetails(app, other); !slices.Equal(got, []string{"quiet_hours via can_merge", "plan_limit via can_merge", "usage_budget via can_merge"}) {
		t.Errorf("task_asked: %v", got)
	}
	if _, ok := dispatch.HandoutFor(handouts(app), 40, ans.Head); ok {
		t.Errorf("#40 handed out while held: %+v", handouts(app))
	}
	// Limits that can't be read: nothing handed out.
	ru.mu.Lock()
	ru.hold = nil
	ru.mu.Unlock()
	hu.mu.Lock()
	hu.err = errors.New("down")
	hu.mu.Unlock()
	if got := handOutAs(ctx, app, other, false, ans); got == nil || got.Status != handoutHeld || got.Message != usageLimitsUnread {
		t.Fatalf("limits unread: %+v", got)
	}
}

// #315: a reviewer start whose run already ended (ErrRunNotInFlight)
// checks a review fits the budgets without reserving it (nothing would end
// the reservation). A connector session without a start ID is handed
// nothing at all (#3439), so it neither checks nor reserves.
func TestRunLimitReviewWithoutStartChecksFit(t *testing.T) {
	t.Parallel()

	app, _, now, _, ru, hu := runLimitApp(t)
	ru.ended = true
	ctx := context.Background()
	full := route.BudgetLimit{BudgetState: usage.BudgetState{Level: "repo", Name: "every 5 hours", Amount: 1_000_000, Counted: 999_000, PaceRoom: -1, Visible: true, FreesAt: now.Add(time.Hour)}}
	hu.set(route.UsageLimits{On: true, At: *now, Budgets: []route.BudgetLimit{full}})
	if got := handOutAs(ctx, app, "octo/reviewer", true, waitingAnswer(8, "bbb111")); got != nil {
		t.Fatalf("a session without a start ID: %+v", got)
	}
	if ru.asked != 0 {
		t.Errorf("a session without a start ID asked to reserve (%d calls)", ru.asked)
	}
	const agent = "octo/reviewer-s-00000000a1"
	got := handOutAs(ctx, app, agent, true, waitingAnswer(8, "bbb111"))
	if got == nil || got.Status != handoutHeld || got.Why != route.UsageBudget || !strings.Contains(got.Message, "the next review needs") {
		t.Fatalf("doesn't fit: %+v", got)
	}
	full.Counted = 0
	hu.set(route.UsageLimits{On: true, At: *now, Budgets: []route.BudgetLimit{full}})
	if got := handOutAs(ctx, app, agent, true, waitingAnswer(8, "bbb111")); got == nil || got.Status != handoutYours {
		t.Fatalf("fits: %+v", got)
	}
	if len(ru.reserved) != 0 {
		t.Errorf("a run that ended reserved %+v", ru.reserved)
	}
}

// #315: through the connector, a run past its minutes gets run_limit at
// next_task, claim_task, report_usage (a snapshot) and renew_claim (not
// renewed); a run under it is renewed with renewed true.
func TestRunLimitThroughTheConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	fl := &fakeLevels{version: 1}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	app.Usage = &fakeRunUsage{fakeUsage: &fakeUsage{ids: map[string]bool{}}, used: map[string]store.RunUsed{}}
	now := time.Now()
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: []launcher.Start{
		{ID: "s-00000000b1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-3 * time.Hour), MCPLogin: "octo", MCPID: 1},
		{ID: "s-00000000b2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-time.Hour)},
	}}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	call := func(name, args string) any {
		t.Helper()
		out, err := mcpTool(t, app, name)(octo, args)
		if err != nil {
			t.Fatalf("%s %s: %v", name, args, err)
		}
		return out
	}
	if out := call("next_task", `{"repo":"acme/app","agent":"b-s-00000000b1"}`).(withRepo); out.Status != route.Wait || out.Why != route.RunLimit {
		t.Fatalf("next_task: %+v", out)
	}
	if out := call("claim_task", `{"repo":"acme/app","agent":"b-s-00000000b1","task":"#6","paths":["a.go"]}`).(withRepo); out.Status != route.Wait || out.Why != route.RunLimit {
		t.Fatalf("claim_task: %+v", out)
	}
	if out := call("report_usage", `{"repo":"acme/app","report_id":"c1","agent":"b-s-00000000b1","start_id":"s-00000000b1","tokens":{"read":1}}`).(map[string]string); out["why"] != route.RunLimit {
		t.Fatalf("report_usage: %+v", out)
	}
	over, err := app.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000b1", "account:1", "#9", []string{"x/**"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if out := call("renew_claim", `{"lease_id":"`+over.ID+`"}`).(renewAnswer); out.Renewed || out.Why != route.RunLimit || !out.Expires.Equal(over.Expires) {
		t.Fatalf("renew_claim past the limit: %+v", out)
	}
	under, err := app.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000b2", "account:1", "#10", []string{"y/**"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if out := call("renew_claim", `{"lease_id":"`+under.ID+`"}`).(renewAnswer); !out.Renewed || out.Why != "" {
		t.Fatalf("renew_claim under the limit: %+v", out)
	}
}

// fakeMedianUsage is fakeRunUsage that also reads the median usage of a
// run's role and tier's past runs (RunMedianStore, #2868).
type fakeMedianUsage struct {
	*fakeRunUsage
	median float64
	runs   int
	err    error
	asked  int
}

func (f *fakeMedianUsage) RunUsageMedian(_ context.Context, _, _ string, limit int) (float64, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if limit != levels.RunUsageDefaultSample {
		return 0, 0, fmt.Errorf("read %d runs, want %d", limit, levels.RunUsageDefaultSample)
	}
	return f.median, f.runs, f.err
}

// #2868: with no budget and no limit set, a run's most usage per run is 5
// times the median of its role and tier's past runs once 10 reported, and
// off before; a set limit, a limit turned off or a budget wins; a median
// that can't be read holds the run (fail closed).
func TestRunLimitUsageMedianWithoutBudget(t *testing.T) {
	t.Parallel()

	app, _, _, fl, ru, _ := runLimitApp(t)
	ctx := context.Background()
	mu := &fakeMedianUsage{fakeRunUsage: ru, median: 50_000, runs: 9}
	app.Usage = mu
	ru.used["s-00000000b1"] = store.RunUsed{Used: 300_000, Reserved: 100_000, Role: "builder"}
	held := func() (route.Result, bool) {
		t.Helper()
		return app.runHeld(ctx, "acme/app", runBuilder)
	}
	// 9 runs reported: off.
	if res, h := held(); h {
		t.Fatalf("9 runs: %+v", res)
	}
	// 10: 5 × 50k = 250k, and it used 300k.
	mu.runs = 10
	want := "This run reached its limit (180 min / about 250k tokens). Push what you have, unless your pull request is open, give the task back with release_claim and a why that says what is left, and stop."
	if res, h := held(); !h || res.Why != route.RunLimit || res.Reason != want {
		t.Fatalf("10 runs: %+v", res)
	}
	// Under 5 times the median (5 × 70k = 350k): not over.
	mu.median = 70_000
	if res, h := held(); h {
		t.Fatalf("under 350k: %+v", res)
	}
	mu.median = 50_000
	asked := mu.asked
	// A limit set for builders wins (400k, not 250k).
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{Value: settings.RunUsage{"builder": 400_000}})
	app.LevelsChanged()
	if res, h := held(); h {
		t.Fatalf("under a set limit: %+v", res)
	}
	// Turned off for builders: off.
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{Value: settings.RunUsage{"builder": settings.RunUsageOff}})
	app.LevelsChanged()
	if res, h := held(); h {
		t.Fatalf("turned off: %+v", res)
	}
	if mu.asked != asked {
		t.Errorf("the median was read %d more times with a limit set or off", mu.asked-asked)
	}
	// A budget wins: twice what it reserved (200k).
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{})
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 5_000_000, Window: settings.WindowRolling, Hours: 5}}})
	app.LevelsChanged()
	if res, h := held(); !h || !strings.Contains(res.Reason, "about 200k tokens") {
		t.Fatalf("with a budget: %+v", res)
	}
	if mu.asked != asked {
		t.Errorf("the median was read with a budget set")
	}
	// No budget again, and the median can't be read: held, no code.
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{})
	app.LevelsChanged()
	mu.mu.Lock()
	mu.err = errors.New("down")
	mu.mu.Unlock()
	if res, h := held(); !h || res.Why != "" || res.Reason != runLimitUnread {
		t.Fatalf("median unread: %+v", res)
	}
}
