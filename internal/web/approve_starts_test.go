package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/settings"
)

// startsDB is fakeLaunchers that also reads and binds single starts
// (StartReader), as store.DB does.
type startsDB struct {
	*fakeLaunchers
	bound map[string]string // repo key + start ID → holder
	// claimed is the agent names of the saved claims (StartClaimed).
	claimed []string
	// beforeBind, when set, runs in BindStart before it looks at the start:
	// after the caller read the start, before it is bound (#2203).
	beforeBind func()
}

func newStartsDB(starts ...launcher.Start) *startsDB {
	return &startsDB{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: starts}, bound: map[string]string{}}
}

// setDown makes the database unreachable.
func (f *startsDB) setDown() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = true
}

func (f *startsDB) Start(_ context.Context, repo, id string) (launcher.Start, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return launcher.Start{}, false, ErrNoDatabase
	}
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == id {
			return st, true, nil
		}
	}
	return launcher.Start{}, false, nil
}

func (f *startsDB) StartsByID(_ context.Context, id string, n int) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, ErrNoDatabase
	}
	var out []launcher.Start
	for _, st := range f.starts {
		if st.ID == id && len(out) < n {
			out = append(out, st)
		}
	}
	return out, nil
}

func (f *startsDB) StartClaimed(_ context.Context, _ string, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	for _, a := range f.claimed {
		if _, got, ok := launcher.StartIDFromAgent(a); ok && strings.EqualFold(got, id) {
			return true, nil
		}
	}
	return false, nil
}

func (f *startsDB) BindStart(_ context.Context, repo, id, holder, heldBy string) (bool, error) {
	if f.beforeBind != nil {
		f.beforeBind()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	k := callInKey(repo, id)
	for i, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == id {
			if st.Holder != heldBy {
				return false, nil // answered to another worker since it was read (#2203)
			}
			if h := f.bound[k]; h != "" && h != holder {
				return false, nil
			}
			f.bound[k] = holder
			f.starts[i].BoundTo = holder // read back with the start, as store.DB does
			return true, nil
		}
	}
	return false, nil
}

// #2203: a start answered to another worker between the caller reading it
// and binding it isn't handed to the caller: it gets "already taken", and
// the start stays with the first worker.
func TestStartInfoAnsweredToAnotherWorkerMeanwhile(t *testing.T) {
	t.Parallel()

	site, app, db, _ := startInfoApp(t)
	now := time.Now()
	wtok, w, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(w, now)
	_, ow, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(ow, now)
	// s-00000000d3 is answered to w when read; the hook gives it to ow
	// before w's call binds it.
	set := func(holder string) {
		db.mu.Lock()
		defer db.mu.Unlock()
		for i := range db.starts {
			if db.starts[i].ID == "s-00000000d3" {
				db.starts[i].Holder = holder
			}
		}
	}
	set(w.Nonce)
	db.beforeBind = func() {
		db.beforeBind = nil
		set(ow.Nonce)
	}
	if code, body := call(t, "GET", site.URL+"/api/v1/starts/s-00000000d3", wtok, ""); code != http.StatusConflict || !strings.Contains(body, "already taken") {
		t.Fatalf("a start answered to another worker meanwhile: %d %s, want 409 already taken", code, body)
	}
}

// roleStarts are a builder start (s-00000000b1) and a reviewer start
// (s-00000000a1) in acme/app, made at made, by launcher l-1 (saved, with
// no runs_as, so its starts are nobody's in particular until their runs
// call in, not "launcher removed": #2146).
func roleStarts(made time.Time) *startsDB {
	return withLauncherL1(newStartsDB(
		launcher.Start{ID: "s-00000000b1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "new_work", Task: "#5", At: made, Result: launcher.ResultSent},
		launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review", PR: 42, Head: "abc123", At: made, Result: launcher.ResultSent},
	))
}

// withLauncherL1 saves launcher l-1 in acme/app (builders and reviewers,
// no runs_as) in db.
func withLauncherL1(db *startsDB) *startsDB {
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}}
	return db
}

// Each start is held to its role through the API (#662): a reviewer
// start can't take or keep tasks, a builder start can't approve, whether
// the start ID comes in the agent name or with a start key. A reviewer
// start approves, and its approval counts.
func TestStartRoleThroughTheAPI(t *testing.T) {
	srv, app, _ := mergeSite(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Launch.Store = roleStarts(time.Now().Add(-time.Minute))
	for _, c := range []struct{ path, body string }{
		{"next", `{"repo":"acme/app","agent":"rev-s-00000000a1"}`},
		{"claim", `{"repo":"acme/app","agent":"rev-s-00000000a1","task":"#5","paths":["web/**"]}`},
		{"approve", `{"repo":"acme/app","pr":42,"agent":"b-s-00000000b1","head":"abc123"}`},
	} {
		code, out := post(t, srv.URL+"/api/v1/"+c.path, "tok", c.body)
		if code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "This run was started as a") {
			t.Errorf("%s %s: %d %v, want refused for its role", c.path, c.body, code, out)
		}
	}
	// A claim held under a reviewer start's name can't be kept.
	l, err := app.Router.Leases.Grant("acme/app", "rev-s-00000000a1", "#9", []string{"x/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, out := post(t, srv.URL+"/api/v1/renew", "tok", `{"lease_id":"`+l.ID+`"}`); code != http.StatusForbidden {
		t.Errorf("renew under a reviewer start: %d %v", code, out)
	}
	app.Router.Leases.Release(l.ID)
	// The reviewer start approves; the approval counts. Its launcher
	// (roleStarts saves it) runs as nobody in particular, so the
	// server-wide key may approve under its name (#2145: a start whose
	// launcher is gone would refuse).
	if code, out := post(t, srv.URL+"/api/v1/approve", "tok", `{"repo":"acme/app","pr":42,"agent":"rev-s-00000000a1","head":"abc123"}`); code != http.StatusOK {
		t.Fatalf("reviewer start approving: %d %v", code, out)
	}
	app.forgetPR("acme/app", 42)
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != true {
		t.Fatalf("after the reviewer start's approval: %v", out)
	}
	// A start Mergepace can't read refuses (fail closed).
	app.per.roleMemo.clear()
	app.Launch.Store.(*startsDB).setDown()
	if code, out := post(t, srv.URL+"/api/v1/next", "tok", `{"repo":"acme/app","agent":"b-s-00000000b1"}`); code != http.StatusServiceUnavailable {
		t.Fatalf("start unreadable: %d %v", code, out)
	}
}

// A planner start is held to its role (launch design, "Each start is held
// to its role"): through the API and the connector it can't take, keep
// or approve, by its start ID or by its start key's role, and start_info
// gives it no instructions yet. Builder and reviewer starts are unchanged.
func TestPlannerStartHeldToItsRole(t *testing.T) {
	_, app := connectorApp(t, "write")
	made := time.Now().Add(-time.Minute)
	db := roleStarts(made)
	planner := launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RolePlanner, Rule: "question", At: made, Result: launcher.ResultSent}
	db.starts = append(db.starts, planner)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner}}
	app.Launch.Store = db
	ctx := context.Background()
	for _, use := range []roleUse{useTake, useApprove} {
		msg, err := app.roleRefusal(ctx, "acme/app", "plan-s-00000000c1", "", "", use)
		if err != nil || !strings.Contains(msg, "started as a planner") {
			t.Errorf("use %d: %q %v, want refused as a planner", use, msg, err)
		}
		// By its start key, under a name without the start ID.
		if msg, err := app.roleRefusal(ctx, "acme/app", "plan", "s-00000000c1", "", use); err != nil || !strings.Contains(msg, "started as a planner") {
			t.Errorf("start key, use %d: %q %v, want refused", use, msg, err)
		}
	}
	// Unchanged: the builder start takes, the reviewer start approves.
	if msg, err := app.roleRefusal(ctx, "acme/app", "b-s-00000000b1", "", "", useTake); msg != "" || err != nil {
		t.Fatalf("builder start: %q %v", msg, err)
	}
	if msg, err := app.roleRefusal(ctx, "acme/app", "rev-s-00000000a1", "", "", useApprove); msg != "" || err != nil {
		t.Fatalf("reviewer start: %q %v", msg, err)
	}

	// Through the connector: next_task, claim_task, renew_claim, approve_pr.
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	refused := func(name, args, want string) {
		t.Helper()
		_, err := tools[name].Call(octo, json.RawMessage(args))
		var ue *mcp.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, want) {
			t.Errorf("%s %s: %v, want %q", name, args, err, want)
		}
	}
	refused("next_task", `{"repo":"acme/app","agent":"plan-s-00000000c1"}`, "can't take tasks")
	refused("claim_task", `{"repo":"acme/app","agent":"plan-s-00000000c1","task":"#5","paths":["a.go"]}`, "can't take tasks")
	refused("approve_pr", `{"repo":"acme/app","agent":"plan-s-00000000c1","pr":7,"head":"abc1234"}`, "can't approve")
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/plan-s-00000000c1", "account:1", "#9", []string{"x/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	refused("renew_claim", `{"lease_id":"`+l.ID+`"}`, "can't take tasks")
	app.Router.Leases.Release(l.ID)

	// start_info answers a planner start with the planner text (#2388).
	if ans, err := app.startInfo(ctx, planner, "holder-1", "octo"); err != nil || !strings.HasPrefix(ans.RoleText, strings.TrimRight(prompts.Planner("acme/app", "", "", ""), "\n")) {
		t.Fatalf("start_info for a planner start: %v", err)
	}
}

// A planner's start key is refused next_task, claim_task, renew_claim and
// approve_pr through the API by its role, whatever the agent name, and
// says it is a planner's key; it is given no work to wait for.
func TestPlannerStartKeyThroughTheAPI(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.App = nil
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	repo := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	tok := ciStartKey(t, app, repo, "s-00000000c3", agenttoken.RolePlanner)
	for _, c := range []struct{ path, body, want string }{
		{"next", `{"repo":"acme/app","agent":"plan"}`, "planner's start key: it answers questions and plans, it can't take tasks"},
		{"claim", `{"repo":"acme/app","agent":"plan","task":"#5","paths":["web/**"]}`, "can't take tasks"},
		{"approve", `{"repo":"acme/app","pr":42,"agent":"plan","head":"abc123"}`, "planner's start key: it can't approve"},
	} {
		code, out := post(t, srv.URL+"/api/v1/"+c.path, tok, c.body)
		if code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), c.want) {
			t.Errorf("%s: %d %v, want %q", c.path, code, out, c.want)
		}
	}
	l, err := app.Router.Leases.Grant("acme/app", "plan", "#9", []string{"x/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, out := post(t, srv.URL+"/api/v1/renew", tok, `{"lease_id":"`+l.ID+`"}`); code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "planner's start key") {
		t.Errorf("renew with a planner's start key: %d %v", code, out)
	}
}

// An improver start is held to its role (launch design, "Shared rules for
// the four new roles"): through the API and the connector it can't take,
// keep or approve, by its start ID or by its start key's role, and
// start_info gives it the improver text.
func TestImproverStartHeldToItsRole(t *testing.T) {
	_, app := connectorApp(t, "write")
	made := time.Now().Add(-time.Minute)
	db := roleStarts(made)
	improver := launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleImprover, Rule: "improver", At: made, Result: launcher.ResultSent}
	db.starts = append(db.starts, improver)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RoleImprover}}
	app.Launch.Store = db
	ctx := context.Background()
	for _, use := range []roleUse{useTake, useApprove} {
		msg, err := app.roleRefusal(ctx, "acme/app", "imp-s-00000000d1", "", "", use)
		if err != nil || !strings.Contains(msg, "started as an improver") {
			t.Errorf("use %d: %q %v, want refused as an improver", use, msg, err)
		}
		if msg, err := app.roleRefusal(ctx, "acme/app", "imp", "s-00000000d1", "", use); err != nil || !strings.Contains(msg, "started as an improver") {
			t.Errorf("start key, use %d: %q %v, want refused", use, msg, err)
		}
	}

	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	refused := func(name, args, want string) {
		t.Helper()
		_, err := tools[name].Call(octo, json.RawMessage(args))
		var ue *mcp.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, want) {
			t.Errorf("%s %s: %v, want %q", name, args, err, want)
		}
	}
	refused("next_task", `{"repo":"acme/app","agent":"imp-s-00000000d1"}`, "started as an improver")
	refused("claim_task", `{"repo":"acme/app","agent":"imp-s-00000000d1","task":"#5","paths":["a.go"]}`, "can't take tasks")
	refused("approve_pr", `{"repo":"acme/app","agent":"imp-s-00000000d1","pr":7,"head":"abc1234"}`, "can't approve")
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/imp-s-00000000d1", "account:1", "#9", []string{"x/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	refused("renew_claim", `{"lease_id":"`+l.ID+`"}`, "can't take tasks")
	app.Router.Leases.Release(l.ID)

	// start_info answers an improver start with the improver text.
	if ans, err := app.startInfo(ctx, improver, "holder-1", "octo"); err != nil || !strings.HasPrefix(ans.RoleText, strings.TrimRight(prompts.Improver("acme/app"), "\n")) {
		t.Fatalf("start_info for an improver start: %v, want the improver text", err)
	}
}

// An improver's start key is refused next_task, claim_task, renew_claim
// and approve_pr through the API by its role, whatever the agent name.
func TestImproverStartKeyThroughTheAPI(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.App = nil
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	repo := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	tok := ciStartKey(t, app, repo, "s-00000000d3", agenttoken.RoleImprover)
	for _, c := range []struct{ path, body, want string }{
		{"next", `{"repo":"acme/app","agent":"imp"}`, "can't take tasks"},
		{"claim", `{"repo":"acme/app","agent":"imp","task":"#5","paths":["web/**"]}`, "can't take tasks"},
		{"approve", `{"repo":"acme/app","pr":42,"agent":"imp","head":"abc123"}`, "or approve pull requests"},
	} {
		code, out := post(t, srv.URL+"/api/v1/"+c.path, tok, c.body)
		if code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), c.want) {
			t.Errorf("%s: %d %v, want %q", c.path, code, out, c.want)
		}
	}
	l, err := app.Router.Leases.Grant("acme/app", "imp", "#9", []string{"x/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, out := post(t, srv.URL+"/api/v1/renew", tok, `{"lease_id":"`+l.ID+`"}`); code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "can't take tasks") {
		t.Errorf("renew with an improver's start key: %d %v", code, out)
	}
}

// QA tester, security reviewer and triage starts are held to their roles
// as the improver's are (#5348, #5595): by their start IDs through the
// connector, and by their start keys through the API, they can't take,
// keep or approve, nor report checks; start_info gives each its role
// text (triage's since #5832).
func TestQAAndSecurityStartsHeldToTheirRoles(t *testing.T) {
	_, app := connectorApp(t, "write")
	made := time.Now().Add(-time.Minute)
	db := roleStarts(made)
	qa := launcher.Start{ID: "s-00000000e1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleQA, Rule: "qa", At: made, Result: launcher.ResultSent}
	sec := launcher.Start{ID: "s-00000000e2", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleSecurity, Rule: "security", At: made, Result: launcher.ResultSent}
	tri := launcher.Start{ID: "s-00000000e6", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleTriage, Rule: "triage", At: made, Result: launcher.ResultSent}
	db.starts = append(db.starts, qa, sec, tri)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RoleQA, launcher.RoleSecurity, launcher.RoleTriage}}
	app.Launch.Store = db
	ctx := context.Background()
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	refused := func(name, args, want string) {
		t.Helper()
		_, err := tools[name].Call(octo, json.RawMessage(args))
		var ue *mcp.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, want) {
			t.Errorf("%s %s: %v, want %q", name, args, err, want)
		}
	}
	for _, st := range []launcher.Start{qa, sec, tri} {
		agent := "x-" + st.ID
		for _, use := range []roleUse{useTake, useApprove} {
			if msg, err := app.roleRefusal(ctx, "acme/app", agent, "", "", use); err != nil || !strings.Contains(msg, "started as "+aRole(st.Role)) {
				t.Errorf("%s, use %d: %q %v, want refused", st.Role, use, msg, err)
			}
			if msg, err := app.roleRefusal(ctx, "acme/app", "x", st.ID, "", use); err != nil || !strings.Contains(msg, "started as "+aRole(st.Role)) {
				t.Errorf("%s start key, use %d: %q %v, want refused", st.Role, use, msg, err)
			}
		}
		refused("next_task", `{"repo":"acme/app","agent":"`+agent+`"}`, "can't take tasks")
		refused("claim_task", `{"repo":"acme/app","agent":"`+agent+`","task":"#5","paths":["a.go"]}`, "can't take tasks")
		refused("approve_pr", `{"repo":"acme/app","agent":"`+agent+`","pr":7,"head":"abc1234"}`, "can't approve")
		l, err := app.Router.Leases.GrantBy("acme/app", "octo/"+agent, "account:1", "#9", []string{"x/**"}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		refused("renew_claim", `{"lease_id":"`+l.ID+`"}`, "can't take tasks")
		app.Router.Leases.Release(l.ID)
		// Each has role text, triage's naming the tool it answers with.
		ans, err := app.startInfo(ctx, st, "holder-1", "octo")
		if err != nil || ans.RoleText == "" {
			t.Errorf("start_info for a %s start: %v, want its role text", st.Role, err)
		}
		if st.Role == launcher.RoleTriage && !strings.Contains(ans.RoleText, "triage_note") {
			t.Errorf("start_info for a triage start doesn't give the triage text: %q", ans.RoleText)
		}
	}

	if got := aRole(launcher.RoleTriage); got != "a triage agent" {
		t.Errorf("aRole(triage) = %q, want %q", got, "a triage agent")
	}

	srv, app2, _ := mergeSite(t)
	app2.App = nil
	app2.Tokens, _ = agenttoken.NewSigner(testKey)
	repo := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	for i, c := range []struct{ role, words string }{
		{agenttoken.RoleQA, "This is a QA tester's start key"},
		{agenttoken.RoleSecurity, "This is a security reviewer's start key"},
		{agenttoken.RoleTriage, "This is a triage agent's start key: it sorts outside issues"},
	} {
		tok := ciStartKey(t, app2, repo, fmt.Sprintf("s-00000000e%d", i+3), c.role)
		for _, call := range []struct{ path, body, want string }{
			{"next", `{"repo":"acme/app","agent":"x"}`, "can't take tasks"},
			{"claim", `{"repo":"acme/app","agent":"x","task":"#5","paths":["web/**"]}`, "can't take tasks"},
			{"approve", `{"repo":"acme/app","pr":42,"agent":"x","head":"abc123"}`, "or approve pull requests"},
			{"checks", `{"repo":"acme/app","agent":"x","pr":42,"head":"abc123","checks":[{"name":"tests","result":"passed"}]}`, "can't report checks"},
		} {
			code, out := post(t, srv.URL+"/api/v1/"+call.path, tok, call.body)
			if msg := fmt.Sprint(out["error"]); code != http.StatusForbidden || !strings.Contains(msg, c.words) || !strings.Contains(msg, call.want) {
				t.Errorf("%s %s: %d %v, want %q", c.role, call.path, code, out, call.want)
			}
		}
		l, err := app2.Router.Leases.Grant("acme/app", "x", "#9", []string{"x/**"}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if code, out := post(t, srv.URL+"/api/v1/renew", tok, `{"lease_id":"`+l.ID+`"}`); code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), c.words) {
			t.Errorf("%s renew: %d %v", c.role, code, out)
		}
		app2.Router.Leases.Release(l.ID)
	}
}

// A start key is held to its start's role even under a name without the
// start ID.
func TestStartRoleOfAStartKey(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Launch.Store = roleStarts(time.Now().Add(-time.Minute))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/next", nil)
	r = r.WithContext(context.WithValue(r.Context(), keyClaimsKey{}, agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000a1", Repo: "acme/app", Role: agenttoken.RoleBuilder}))
	w := httptest.NewRecorder()
	if app.roleOK(w, r, "acme/app", "builder-1", useTake) || w.Code != http.StatusForbidden {
		t.Fatalf("a start key of a reviewer start taking a task: %d %s", w.Code, w.Body)
	}
}

// Through the connector: role refusals for next_task, claim_task,
// renew_claim and approve_pr; and a launcher with several roles whose
// runs use octo's connector: octo's calls without a start ID can't take
// tasks or approve, approvals count only under a reviewer start's ID
// (#662).
func TestStartRoleThroughTheConnector(t *testing.T) {
	_, app := connectorApp(t, "write")
	db := roleStarts(time.Now().Add(-time.Minute))
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	callTool := func(name, args string) (any, error) { return tools[name].Call(octo, json.RawMessage(args)) }
	refused := func(name, args, want string) {
		t.Helper()
		_, err := callTool(name, args)
		var ue *mcp.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, want) {
			t.Fatalf("%s %s: %v, want %q", name, args, err, want)
		}
	}
	refused("next_task", `{"repo":"acme/app","agent":"rev-s-00000000a1"}`, "can't take tasks")
	refused("claim_task", `{"repo":"acme/app","agent":"rev-s-00000000a1","task":"#5","paths":["a.go"]}`, "can't take tasks")
	refused("approve_pr", `{"repo":"acme/app","agent":"b-s-00000000b1","pr":7,"head":"abc1234"}`, "can't approve")
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/rev-s-00000000a1", "account:1", "#9", []string{"x/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	refused("renew_claim", `{"lease_id":"`+l.ID+`"}`, "can't take tasks")
	app.Router.Leases.Release(l.ID)
	// The builder start takes work.
	if _, err := callTool("next_task", `{"repo":"acme/app","agent":"b-s-00000000b1"}`); err != nil {
		t.Fatalf("builder start: %v", err)
	}

	// A launcher with several roles running as octo.
	db.mu.Lock()
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	db.mu.Unlock()
	app.per.roleMemo.clear()
	refused("approve_pr", `{"repo":"acme/app","agent":"rev","pr":7,"head":"abc1234"}`, "several roles")
	refused("approve_pr", `{"repo":"acme/app","agent":"rev-s-00000000ff","pr":7,"head":"abc1234"}`, "several roles") // not one of its starts
	refused("next_task", `{"repo":"acme/app","agent":"b1"}`, "several roles")
	refused("claim_task", `{"repo":"acme/app","agent":"b1","task":"#5","paths":["a.go"]}`, "several roles")
	refused("approve_pr", `{"repo":"acme/app","agent":"b-s-00000000b1","pr":7,"head":"abc1234"}`, "can't approve")
	// Renewing applies the same check: a claim held without a start ID
	// can't be kept by the launcher's login.
	held, err := app.Router.Leases.GrantBy("acme/app", "octo/b1", "account:1", "#10", []string{"y/**"}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	refused("renew_claim", `{"lease_id":"`+held.ID+`"}`, "several roles")
	ctx := context.Background()
	if msg, err := app.roleRefusal(ctx, "acme/app", "octo/rev-s-00000000a1", "", "octo", useApprove); msg != "" || err != nil {
		t.Fatalf("reviewer start of the launcher: %q %v, want allowed", msg, err)
	}
	if msg, err := app.roleRefusal(ctx, "acme/app", "octo/b1-s-00000000b1", "", "octo", useTake); msg != "" || err != nil {
		t.Fatalf("builder start of the launcher: %q %v, want allowed", msg, err)
	}
	// Another login's calls aren't the launcher's runs.
	if msg, err := app.roleRefusal(ctx, "acme/app", "hubot/rev", "", "hubot", useApprove); msg != "" || err != nil {
		t.Fatalf("another login: %q %v, want allowed", msg, err)
	}
	// Launchers that can't be read refuse.
	app.per.roleMemo.clear()
	db.setDown()
	if _, err := app.roleRefusal(ctx, "acme/app", "octo/rev", "", "octo", useApprove); err == nil {
		t.Fatal("launchers unreadable: allowed, want refused")
	}
}

// With a launcher with several roles, an approval through Mergepace counts
// only under a reviewer start's ID (#662).
func TestMultiRoleApprovalCountsWithReviewerStart(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	db := roleStarts(time.Now().Add(-time.Minute))
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if _, err := app.approveAs(octo, "octo/rev"); err == nil {
		t.Fatal("approval without a start ID: allowed")
	}
	if _, err := app.approveAs(octo, "octo/b-s-00000000b1"); err == nil {
		t.Fatal("approval under a builder start: allowed")
	}
	app.forgetPR("acme/app", 42)
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false {
		t.Fatalf("refused approvals count: %v", out)
	}
	if _, err := app.approveAs(octo, "octo/rev-s-00000000a1"); err != nil {
		t.Fatalf("approval under the reviewer start: %v", err)
	}
	app.forgetPR("acme/app", 42)
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != true {
		t.Fatalf("the reviewer start's approval doesn't count: %v", out)
	}
}
