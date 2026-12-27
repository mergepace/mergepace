package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/settings"
)

// A reviewer start's can_merge hands it the head; another reviewer is then
// told the head is taken, and gets it once the hand-out ends (30 minutes
// with no verdict).
func TestHandOutReviewerStart(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")

	got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, ans)
	if got == nil || got.Status != handoutYours || !got.Until.Equal(now.Add(dispatch.HandoutIdle)) {
		t.Fatalf("first reviewer: %+v", got)
	}
	live := handouts(app)
	if len(live) != 1 || live[0].PR != 8 || live[0].Head != "bbb111" || live[0].StartID != "s-00000000a1" {
		t.Fatalf("hand-outs: %+v", live)
	}
	// Asking again: still its own, nothing new recorded.
	*now = now.Add(time.Minute)
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("asking again: %+v", got)
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 1 {
		t.Fatalf("%d hand-out events, want 1", n)
	}
	// Another reviewer start: taken.
	got = handOutAs(ctx, app, "octo/reviewer-s-00000000a2", false, ans)
	if got == nil || got.Status != handoutTaken {
		t.Fatalf("second reviewer: %+v", got)
	}
	// 30 minutes with no verdict: the hand-out ends, the second gets it.
	*now = now.Add(dispatch.HandoutIdle)
	got = handOutAs(ctx, app, "octo/reviewer-s-00000000a2", false, ans)
	if got == nil || got.Status != handoutYours {
		t.Fatalf("after expiry: %+v", got)
	}
	if live := handouts(app); len(live) != 1 || live[0].StartID != "s-00000000a2" {
		t.Fatalf("hand-outs after expiry: %+v", live)
	}
}

// A builder's can_merge never hands out a head: a builder start's name, a
// connector session that claimed a task, a name through the API without a
// start ID, a start ID Mergepace doesn't know, or no name at all.
func TestHandOutNeverToBuilders(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	app.AgentClaimed = func(_ context.Context, _ string, agent string) (bool, error) { return agent == "octo/builder", nil }
	for _, c := range []struct {
		agent     string
		connector bool
	}{
		{"octo/builder-s-00000000b1", true}, // a builder start, even through the connector
		{"octo/builder-s-00000000b1", false},
		{"octo/builder", true},               // claimed a task
		{"octo/reviewer", false},             // the API: a name alone can't tell
		{"octo/reviewer-s-00000000ff", true}, // no such start
		{"", true},
	} {
		if got := handOutAs(ctx, app, c.agent, c.connector, ans); got != nil {
			t.Errorf("%q (connector %v): handed out %+v", c.agent, c.connector, got)
		}
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
}

// A planner start's can_merge never hands out a head (launch design,
// "The planner role"), through the connector or the API, whatever its
// account.
func TestHandOutNeverToPlanners(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	db := app.Launch.Store.(*fakeLaunchers)
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000c1", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "question", At: now.Add(-10 * time.Minute)})
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	for _, connector := range []bool{true, false} {
		if got := handOutAs(ctx, app, "octo/planner-s-00000000c1", connector, ans); got != nil {
			t.Errorf("planner start (connector %v): handed out %+v", connector, got)
		}
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
	// A reviewer start is still handed the head.
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", true, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("reviewer start after the planner: %+v", got)
	}
}

// An improver start's can_merge never hands out a head (launch design,
// "Shared rules for the four new roles"), through the connector or the
// API, whatever its account.
func TestHandOutNeverToImprovers(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	db := app.Launch.Store.(*fakeLaunchers)
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000d1", Repo: "acme/app", Role: launcher.RoleImprover, Rule: "improver", At: now.Add(-10 * time.Minute)})
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	for _, connector := range []bool{true, false} {
		if got := handOutAs(ctx, app, "octo/improver-s-00000000d1", connector, ans); got != nil {
			t.Errorf("improver start (connector %v): handed out %+v", connector, got)
		}
	}
	if got := handOutWithKey(app, "octo", "octo/improver-s-00000000d1", ans); got != nil {
		t.Errorf("improver start with a key: handed out %+v", got)
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
	// A reviewer start is still handed the head.
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", true, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("reviewer start after the improver: %+v", got)
	}
}

// A connector name with no start ID, from an account whose connector runs
// a launcher with several roles, is handed nothing: approve_pr would refuse
// it (roleRefusal), so planner, improver and builder runs of that launcher
// never hold a head (#2405). An account that runs no such launcher is
// still handed the head under a reviewer start's name.
func TestHandOutConnectorMultiRoleNeedsStartID(t *testing.T) {
	t.Parallel()

	for _, roles := range [][]launcher.Role{
		{launcher.RoleBuilder, launcher.RoleReviewer},
		{launcher.RoleReviewer, launcher.RolePlanner},
		{launcher.RoleReviewer, launcher.RoleImprover},
	} {
		app, _ := handoutApp(t)
		db := app.Launch.Store.(*fakeLaunchers)
		db.saved["l-9"] = launcher.Launcher{ID: "l-9", Repo: "acme/app", Kind: "webhook", Role: roles[0], Roles: roles, RunsAs: "octo", RunsAsID: accountIDOf("octo")}
		ctx := context.Background()
		ans := waitingAnswer(8, "bbb111")
		if got := handOutAs(ctx, app, "octo/reviewer", true, ans); got != nil {
			t.Errorf("%v: octo runs the launcher, a name without a start ID was handed %+v", roles, got)
		}
		if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
			t.Fatalf("%v: %d hand-out events, want none", roles, n)
		}
		if got := handOutAs(ctx, app, "hubot/reviewer-s-00000000a1", true, ans); got == nil || got.Status != handoutYours {
			t.Errorf("%v: an account that runs no such launcher, under a reviewer start's name: %+v", roles, got)
		}
	}
}

// The role of a connector's launchers that can't be read hands out
// nothing (fail closed).
func TestHandOutConnectorRoleUnread(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	db := app.Launch.Store.(*fakeLaunchers)
	db.down = true
	if got := handOutAs(context.Background(), app, "octo/reviewer", true, waitingAnswer(8, "bbb111")); got != nil {
		t.Fatalf("launchers unreadable: handed out %+v", got)
	}
}

// A connector session whose name has no start ID only reads can_merge's
// answer (#3439): it is handed nothing and reserves nothing, even when it
// never claimed a task, so it keeps no reviewer off the head. A reviewer
// start's name through the connector is still handed it.
func TestHandOutConnectorReviewer(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	for _, name := range []string{"octo/reviewer", "octo/reviewer-2"} {
		if got := handOutAs(ctx, app, name, true, ans); got != nil {
			t.Fatalf("%s, no start ID: handed %+v", name, got)
		}
	}
	if live := handouts(app); len(live) != 0 {
		t.Fatalf("a session without a start ID reserved %+v", live)
	}
	got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", true, ans)
	if got == nil || got.Status != handoutYours {
		t.Fatalf("connector reviewer start: %+v", got)
	}
	if live := handouts(app); len(live) != 1 || live[0].Agent != "octo/reviewer-s-00000000a1" || live[0].StartID != "s-00000000a1" {
		t.Fatalf("hand-outs: %+v", live)
	}
}

// Through the connector, only a login with write access is handed heads: a
// login that can only read the repository, or whose access can't be checked
// just now, gets its answer without a hand-out and holds nothing up.
func TestConnectorHandOutNeedsWriteAccess(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	var ahead atomic.Int64 // a refusal is kept for a minute: each check below is a new one (#1643)
	app.Now = func() time.Time { return now.Add(time.Duration(ahead.Load())) }
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil } // the account's claims (#1633)
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: []launcher.Start{
		{ID: "s-00000000a1", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", At: now.Add(-10 * time.Minute)},
	}}
	const agent = "octo/reviewer-s-00000000a1"
	set, _ := permSwitch(t, app, "read")
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	ans := waitingAnswer(8, "bbb111")
	for _, perm := range []string{"read", "none", "outage"} {
		set(perm)
		ahead.Add(int64(time.Minute))
		if got := app.connectorHandOut(ctx, agent, ans, false); got != nil {
			t.Fatalf("%s access: handed out %+v", perm, got)
		}
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
	set("write")
	ahead.Add(int64(time.Minute))
	if got := app.connectorHandOut(ctx, agent, ans, false); got == nil || got.Status != handoutYours {
		t.Fatalf("write access: %+v", got)
	}
}

// Through the API a reviewer start is handed a head only when apiApprove
// would take its approval (#1041, #1166): every refusal of the key
// (roleAllows, tokenBinding), of its name or key having claimed a task
// (approverRefusal, the key as Issued maps it: a start key counts as its
// worker key's setup group), and anything that can't be checked (no saved
// event log) hands out nothing. A key that may approve is handed the head.
func TestAPIHandOutOnlyToARunThatCouldApprove(t *testing.T) {
	t.Parallel()

	const agent = "reviewer-s-00000000a1"
	repo := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	for _, c := range []struct {
		name string
		// key makes the request's key on app; "" is the server-wide key.
		key   func(t *testing.T, app *Server) string
		setup func(t *testing.T, app *Server)
		yours bool
	}{
		{name: "server-wide key on an App server", key: func(*testing.T, *Server) string { return "" }},
		{name: "server-wide key without the App", key: func(*testing.T, *Server) string { return "" },
			setup: func(t *testing.T, app *Server) { app.App = nil }, yours: true},
		{name: "builder's start key", key: func(t *testing.T, app *Server) string {
			return ciStartKey(t, app, repo, "s-00000000b1", agenttoken.RoleBuilder)
		}, setup: func(t *testing.T, app *Server) { app.App = nil }},
		{name: "planner's start key", key: func(t *testing.T, app *Server) string {
			return ciStartKey(t, app, repo, "s-00000000c2", agenttoken.RolePlanner)
		}, setup: func(t *testing.T, app *Server) { app.App = nil }},
		{name: "CI start key with sign-in on", key: func(t *testing.T, app *Server) string {
			return ciStartKey(t, app, repo, "s-00000000c1", agenttoken.RoleReviewer)
		}, setup: func(t *testing.T, app *Server) { app.App, app.Auth = nil, &auth.Sessions{} }},
		{name: "CI start key without sign-in", key: func(t *testing.T, app *Server) string {
			return ciStartKey(t, app, repo, "s-00000000c1", agenttoken.RoleReviewer)
		}, setup: func(t *testing.T, app *Server) { app.App = nil }, yours: true},
		// A key with no maker while sign-in is on is refused before any
		// call (#1630, TestKeyMadeBeforeSignInRefusedWithSignIn).
		{name: "maker without write access, asked fresh", key: func(t *testing.T, app *Server) string {
			tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
			return tok
		}, setup: func(t *testing.T, app *Server) { withPermission(t, app, "read") }},
		{name: "key whose setup group claimed a task", key: func(t *testing.T, app *Server) string {
			return groupStartKey(t, app, repo, "g-claimed")
		}},
		{name: "start key of a group that never claimed", key: func(t *testing.T, app *Server) string {
			return groupStartKey(t, app, repo, "g-reviewers")
		}, yours: true},
		{name: "no saved event log", key: func(t *testing.T, app *Server) string {
			tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
			return tok
		}, setup: func(t *testing.T, app *Server) { app.KeyClaimed = nil }},
		// #1952: the run is checked by the request's key, not its name
		// only, before it is handed the head.
		{name: "key that claimed a task under another name", key: func(t *testing.T, app *Server) string {
			tok, c, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
			app.KeyClaimed = func(_ context.Context, _, key string) (bool, error) { return key == c.Nonce, nil }
			return tok
		}},
		{name: "a key that may approve", key: func(t *testing.T, app *Server) string {
			tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
			return tok
		}, yours: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, app, h, _ := reviewerSite(t)
			h.mu.Lock()
			h.reviews, h.comments = `[]`, `[]`
			h.mu.Unlock()
			setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository (#1612)
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			app.KeyClaimed = func(_ context.Context, _, key string) (bool, error) { return key == "g-claimed", nil }
			tok := c.key(t, app)
			if tok == "" {
				tok = "tok"
			}
			if c.setup != nil {
				c.setup(t, app)
			}
			code, out := post(t, srv.URL+"/api/v1/can-merge", tok, `{"repo":"acme/app","pr":42,"agent":"`+agent+`"}`)
			if code != http.StatusOK || out["allowed"] != false {
				t.Fatalf("can merge: %d %v", code, out)
			}
			rev, _ := out["review"].(map[string]any)
			if got := rev != nil && rev["status"] == handoutYours; got != c.yours {
				t.Fatalf("review %v, want handed out: %v", out["review"], c.yours)
			}
			if n := countKind(app, dispatch.EventReviewHandedOut); (n == 1) != c.yours {
				t.Fatalf("%d hand-out events", n)
			}
		})
	}
}

// Through the API, a run whose name, or the name apiApprove would store it
// under (<maker>/name), claimed a task is handed nothing, as approve would
// refuse it; nor is any run while the saved claims can't be read.
func TestAPIHandOutChecksTheName(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := reviewerSite(t)
	h.mu.Lock()
	h.reviews, h.comments = `[]`, `[]`
	h.mu.Unlock()
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
	ask := func() any {
		t.Helper()
		code, out := post(t, srv.URL+"/api/v1/can-merge", tok, `{"repo":"acme/app","pr":42,"agent":"reviewer-s-00000000a1"}`)
		if code != http.StatusOK {
			t.Fatalf("can merge: %d %v", code, out)
		}
		return out["review"]
	}
	for name, claimed := range map[string]func(string) bool{
		"the name as typed":    func(a string) bool { return a == "reviewer-s-00000000a1" },
		"the name as stored":   func(a string) bool { return a == "octo/reviewer-s-00000000a1" },
		"claims can't be read": nil,
	} {
		if claimed == nil {
			app.AgentClaimed = nil
		} else {
			app.AgentClaimed = func(_ context.Context, _, agent string) (bool, error) { return claimed(agent), nil }
		}
		if got := ask(); got != nil {
			t.Fatalf("%s claimed a task: handed %v", name, got)
		}
	}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	if rev, _ := ask().(map[string]any); rev == nil || rev["status"] != handoutYours {
		t.Fatalf("never claimed: %v", rev)
	}
}

// Through the connector a run whose name has a reviewer start's ID is
// handed nothing once that name claimed a task in the repository: approve_pr
// would refuse it (#1041). A failed lookup fails closed.
func TestConnectorHandOutChecksAStartName(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	app.AgentClaimed = func(_ context.Context, _, agent string) (bool, error) {
		return agent == "octo/reviewer-s-00000000a1", nil
	}
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", true, ans); got != nil {
		t.Fatalf("a start name that claimed a task was handed %+v", got)
	}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, errors.New("down") }
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", true, ans); got != nil {
		t.Fatalf("the lookup failed, but handed %+v", got)
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", true, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("a start name that never claimed: %+v", got)
	}
}

// A reviewer run's can_merge, asked again while its head waits, doesn't
// ask GitHub for the key maker's write access each time (#1173): the
// binding is remembered for handOutBindingTTL, per key. A refusal isn't
// remembered, and apiApprove still asks fresh.
func TestHandOutBindingRemembered(t *testing.T) {
	t.Parallel()

	srv, app, _, _ := reviewerSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	set := withPermission(t, app, "write")
	var reads atomic.Int32
	base, _ := url.Parse(app.GitHub.BaseURL)
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.Transport = app.GitHub.HTTP.Transport
	counter := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/permission") {
			reads.Add(1)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(counter.Close)
	app.GitHub = &github.Client{BaseURL: counter.URL, HTTP: githubtest.HTTP(counter)}
	now := time.Now()
	app.Now = func() time.Time { return now }
	tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, now))
	other, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, now))
	bind := func(tok string) bool {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/can-merge", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		r = r.WithContext(context.WithValue(r.Context(), scopeKey{}, "acme/app"))
		_, ok := app.handOutBinding(&noReply{}, r, "acme/app")
		return ok
	}

	if !bind(tok) || !bind(tok) || reads.Load() != 1 {
		t.Fatalf("GitHub asked %d times for two hand-out checks, want 1", reads.Load())
	}
	if !bind(other) || reads.Load() != 2 {
		t.Fatalf("another key: %d reads, want its own", reads.Load())
	}
	// Write access lost: the remembered answer lasts handOutBindingTTL at
	// most, and the refusal is read again each time.
	set("read")
	now = now.Add(handOutBindingTTL)
	if bind(tok) || bind(tok) || reads.Load() != 4 {
		t.Fatalf("after the TTL: %d reads, want the refusal read fresh each time", reads.Load())
	}
	// An approval never counts on a remembered answer.
	set("write")
	bind(tok)
	set("read")
	before := reads.Load()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/approve", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r = r.WithContext(context.WithValue(r.Context(), scopeKey{}, "acme/app"))
	if _, ok := app.tokenBinding(&noReply{}, r, "acme/app"); ok || reads.Load() != before+1 {
		t.Fatalf("approve's check: %v, %d reads; want refused, asked fresh", ok, reads.Load()-before)
	}
	// A revoked key stops at once, though its yes is still remembered.
	set("write")
	kept, kc, _ := app.Tokens.MakeBy("acme/app", "octo", 1, now)
	if err := app.Issued.Add(kc, now); err != nil {
		t.Fatal(err)
	}
	ask := func() int {
		t.Helper()
		code, _ := post(t, srv.URL+"/api/v1/can-merge", kept, `{"repo":"acme/app","pr":42,"agent":"reviewer-s-00000000a1"}`)
		return code
	}
	if !bind(kept) || ask() != http.StatusOK {
		t.Fatal("the key before it was revoked: want its yes remembered and can-merge answered")
	}
	if _, err := app.Issued.Cancel(kc.Nonce, "octo", now); err != nil {
		t.Fatal(err)
	}
	if code := ask(); code != http.StatusUnauthorized {
		t.Fatalf("revoked key, its yes still remembered: %d; want 401 at once", code)
	}
}

// #1493 item 10: an agent paused on the Agents page (by name, or through
// the launcher of its start) is handed no head to review, as next_task
// hands it no task; settings that can't be read hand out nothing (fail
// closed).
func TestHandOutNotToPausedAgent(t *testing.T) {
	app, _ := handoutApp(t)
	app.Settings = &settings.Store{Base: app.Config}
	ctx := context.Background()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.PauseAgent("octo/reviewer", "octo", app.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(8, "bbb111")); got != nil {
		t.Fatalf("paused reviewer start: %+v", got)
	}
	if got := handOutAs(ctx, app, "octo/reviewer", true, waitingAnswer(8, "bbb111")); got != nil {
		t.Fatalf("paused connector reviewer: %+v", got)
	}
	if live := handouts(app); len(live) != 0 {
		t.Fatalf("hand-outs: %+v", live)
	}
	// Another reviewer start, not paused, still gets it.
	if got := handOutAs(ctx, app, "octo/other-s-00000000a2", false, waitingAnswer(8, "bbb111")); got == nil || got.Status != handoutYours {
		t.Fatalf("free reviewer: %+v", got)
	}
	// Settings still loading: nothing is handed out.
	app.SettingsReady = func() bool { return false }
	if got := handOutAs(ctx, app, "octo/third-s-00000000a2", false, waitingAnswer(9, "ccc")); got != nil {
		t.Fatalf("settings loading: %+v", got)
	}
}

// The real flow of #1901: a reviewer start signed in through the connector
// as the builders' account is handed nothing by can_merge, and that is
// recorded, so its launcher is named. A run that is refused through the
// connector but handed the head with its key (the key approves, the
// connector does the rest) isn't, and a refusal while another run holds
// the head isn't recorded.
func TestHandOutRecordsAccountRefusal(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: []launcher.Start{
		{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-same", Role: launcher.RoleReviewer, At: now.Add(-10 * time.Minute), CalledIn: now.Add(-9 * time.Minute), MCPID: 1},
		{ID: "s-00000000a2", Repo: "acme/app", LauncherID: "l-key", Role: launcher.RoleReviewer, At: now.Add(-10 * time.Minute), CalledIn: now.Add(-9 * time.Minute), MCPID: 1, Holder: "worker-of-s-00000000a2"},
		{ID: "s-00000000a3", Repo: "acme/app", LauncherID: "l-late", Role: launcher.RoleReviewer, At: now.Add(-10 * time.Minute), CalledIn: now.Add(-9 * time.Minute), MCPID: 1},
		{ID: "s-00000000a4", Repo: "acme/app", LauncherID: "l-both", Role: launcher.RoleReviewer, At: now.Add(-10 * time.Minute), CalledIn: now.Add(-9 * time.Minute), MCPID: 1, Holder: "worker-of-s-00000000a4"},
		{ID: "s-00000000a5", Repo: "acme/app", LauncherID: "l-borrow", Role: launcher.RoleReviewer, At: now.Add(-10 * time.Minute), CalledIn: now.Add(-9 * time.Minute), MCPID: 1},
	}}
	// The dispatcher made the starts for #8 and #10 with their hand-outs,
	// before the runs called in (dispatch.Runner's takeHandout).
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 8, Head: "bbb111", StartID: "s-00000000a1", At: now.Add(-10 * time.Minute)}))
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 10, Head: "ddd111", StartID: "s-00000000a4", At: now.Add(-10 * time.Minute)}))
	// The builders' account (1) claimed a task through the connector.
	app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder", Task: "#5", MakerID: 1})
	conn := connectorCtx("octo", 1)
	refusals := func() int { // stats only: not among the newest events
		n := 0
		for _, e := range app.Events.KeptLonger("acme/app") {
			if e.Kind == events.ApproveRefused {
				n++
			}
		}
		return n
	}

	if got := app.handOut(conn, "octo/reviewer-s-00000000a1", true, waitingAnswer(8, "bbb111")); got != nil {
		t.Fatalf("the builders' account was handed %+v", got)
	}
	// Noted: asked again, it reads no events and records nothing (#2015).
	if !app.refusedNotes().seen("acme/app", approveRefusedKey("acme/app", "s-00000000a1", 8), *now) {
		t.Fatal("the refusal isn't noted")
	}
	app.handOut(conn, "octo/reviewer-s-00000000a1", true, waitingAnswer(8, "bbb111"))
	if n := refusals(); n != 1 {
		t.Fatalf("%d refusals recorded, want 1", n)
	}
	// A refusal noted with no event behind it (#14's) is never looked up:
	// reading the events would record one (#2015).
	app.refusedNotes().note("acme/app", approveRefusedKey("acme/app", "s-00000000a1", 14), *now)
	app.handOut(conn, "octo/reviewer-s-00000000a1", true, waitingAnswer(14, "ggg111"))
	if n := refusals(); n != 1 {
		t.Fatalf("%d refusals recorded once noted, want 1", n)
	}
	// Another account that claimed tasks asks under the run's public name,
	// on a pull request not noted yet: it is refused, but records nothing
	// for the run (#2015).
	app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "eve/builder", Task: "#6", MakerID: 3})
	if got := app.handOut(connectorCtx("eve", 3), "eve/reviewer-s-00000000a1", true, waitingAnswer(15, "hhh111")); got != nil {
		t.Fatalf("another account that claimed tasks was handed %+v", got)
	}
	if n := refusals(); n != 1 {
		t.Fatalf("%d refusals recorded for another account, want 1", n)
	}
	// Through the connector, then with its key (the API).
	if got := app.handOut(conn, "octo/reviewer-s-00000000a2", true, waitingAnswer(9, "ccc111")); got != nil {
		t.Fatalf("the builders' account was handed %+v", got)
	}
	if got := handOutWithStartKey(app, "reviewer-s-00000000a2", waitingAnswer(9, "ccc111")); got == nil || got.Status != handoutYours {
		t.Fatalf("with the key: %+v", got)
	}
	// Another run holds #9's head: refused, but not recorded.
	if app.handOut(conn, "octo/reviewer-s-00000000a3", true, waitingAnswer(9, "ccc111")); refusals() != 2 {
		t.Fatalf("%d refusals recorded, want 2", refusals())
	}

	// #10's start asks through the connector, then with its key: its
	// dispatcher hand-out is its own, so nothing new is handed out.
	app.handOut(conn, "octo/reviewer-s-00000000a4", true, waitingAnswer(10, "ddd111"))
	if got := handOutWithStartKey(app, "reviewer-s-00000000a4", waitingAnswer(10, "ddd111")); got == nil || got.Status != handoutYours {
		t.Fatalf("with the key: %+v", got)
	}

	// #12's run is refused; then another account (that never claimed a
	// task) asks under the run's public name: it is handed nothing, as
	// approve_pr would refuse it (#2115). Under its own name, without a
	// start ID, it is handed nothing either (#3439), so it clears no hold
	// (#2015).
	app.handOut(conn, "octo/reviewer-s-00000000a5", true, waitingAnswer(12, "fff111"))
	if got := app.handOut(connectorCtx("mallory", 2), "mallory/reviewer-s-00000000a5", true, waitingAnswer(13, "aaa222")); got != nil {
		t.Fatalf("another account under the run's name was handed %+v", got)
	}
	if got := app.handOut(connectorCtx("mallory", 2), "mallory/reviewer", true, waitingAnswer(13, "aaa222")); got != nil {
		t.Fatalf("another account under a name without a start ID was handed %+v", got)
	}

	ls := []launcher.Launcher{
		{ID: "l-borrow", Repo: "acme/app", Role: launcher.RoleReviewer},
		{ID: "l-same", Repo: "acme/app", Role: launcher.RoleReviewer},
		{ID: "l-key", Repo: "acme/app", Role: launcher.RoleReviewer},
		{ID: "l-late", Repo: "acme/app", Role: launcher.RoleReviewer},
		{ID: "l-both", Repo: "acme/app", Role: launcher.RoleReviewer},
	}
	starts, _ := app.Launch.Store.RecentStarts(context.Background(), "acme/app", time.Time{})
	// The dispatcher's hand-outs clear nothing: without a reviewer key,
	// both launchers whose runs were refused are named.
	if got := app.ReviewersCantApprove(context.Background(), "acme/app", ls, starts); len(got) != 3 || got["l-same"] == "" || got["l-both"] == "" || got["l-borrow"] == "" {
		t.Fatalf("named %v, want l-same, l-both and l-borrow", got)
	}
	// A run that asks through the connector and approves with its key
	// needs a reviewer key: once the repository has one, none is named.
	key := agenttoken.Claims{Nonce: "nonce-rev", Repo: "acme/app", Role: agenttoken.RoleReviewer, Issued: now.Add(-time.Hour).Unix(), Expires: now.Add(time.Hour).Unix()}
	if err := app.Issued.Add(key, *now); err != nil {
		t.Fatal(err)
	}
	if got := app.ReviewersCantApprove(context.Background(), "acme/app", ls, starts); len(got) != 0 {
		t.Fatalf("named %v with a reviewer key", got)
	}
}

// #1952: a connector sign-in with no account ID is handed nothing, as
// approve_pr would refuse its approval (errNoAccount), and neither is
// another session of an account that already approved the head, whose
// approval would count with that one as one reviewer (same_reviewer).
// Another account's session is still handed it, and so is the account's
// session on another head.
func TestConnectorHandOutByAccount(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ans := waitingAnswer(8, "bbb111")
	for name, ctx := range map[string]context.Context{
		"no sign-in":    context.Background(),
		"no account ID": context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo"}),
		"a negative ID": context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: -1}),
	} {
		if got := app.handOut(ctx, "octo/reviewer", true, ans); got != nil {
			t.Errorf("%s: handed %+v", name, got)
		}
		if got := app.handOut(ctx, "octo/reviewer-s-00000000a1", true, ans); got != nil {
			t.Errorf("%s, a reviewer start: handed %+v", name, got)
		}
	}

	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 8, SHA: "bbb111", Agent: "octo/first", MakerID: 1, Base: "main"})
	if got := handOutAs(context.Background(), app, "octo/second", true, ans); got != nil {
		t.Fatalf("the account that approved was handed %+v", got)
	}
	if got := handOutAs(context.Background(), app, "octo/second-s-00000000a1", true, ans); got != nil {
		t.Fatalf("the account that approved, as a reviewer start, was handed %+v", got)
	}
	if got := handOutAs(context.Background(), app, "other/reviewer-s-00000000a2", true, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("another account: %+v", got)
	}
	if got := handOutAs(context.Background(), app, "octo/second-s-00000000a1", true, waitingAnswer(10, "ddd111")); got == nil || got.Status != handoutYours {
		t.Fatalf("another head: %+v", got)
	}
}

// #2115: through the connector, a name ending with the ID of another
// account's reviewer start is handed nothing, as approve_pr would refuse
// it; its own start's name is still handed the head. A start whose owner
// can't be read hands nothing (fail closed).
func TestConnectorHandOutRefusesAnotherAccountsStartName(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	db := newStartsDB(
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", Role: launcher.RoleReviewer, PR: 8, At: now.Add(-10 * time.Minute), MCPLogin: "rev", MCPID: 7},
		launcher.Start{ID: "s-00000000d1", Repo: "acme/app", Role: launcher.RoleReviewer, PR: 8, At: now.Add(-10 * time.Minute), MCPLogin: "mallory", MCPID: 9},
		launcher.Start{ID: "s-00000000e1", Repo: "acme/app", LauncherID: "l-gone", Role: launcher.RoleReviewer, PR: 8, At: now.Add(-10 * time.Minute)})
	app.Launch.Store = db
	ans := waitingAnswer(8, "bbb111")
	if got := handOutAs(connectorCtx("mallory", 9), app, "mallory/reviewer-s-00000000c1", true, ans); got != nil {
		t.Fatalf("another account's start name was handed %+v", got)
	}
	if got := handOutAs(connectorCtx("mallory", 9), app, "mallory/reviewer-s-00000000e1", true, ans); got != nil {
		t.Fatalf("a start whose owner can't be told was handed %+v", got)
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
	if got := handOutAs(connectorCtx("mallory", 9), app, "mallory/reviewer-s-00000000d1", true, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("its own start's name: %+v", got)
	}
}

// #2145: through the API, an access key whose name ends with the ID of
// another account's reviewer start is handed nothing, as approve refuses
// it; the key of the start's own account, and a start key for its own
// start, are handed the head. A start whose owner can't be read hands
// nothing (fail closed).
func TestKeyHandOutRefusesAnotherAccountsStartName(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	db := newStartsDB(
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, PR: 8, At: now.Add(-10 * time.Minute), MCPLogin: "rev", MCPID: accountIDOf("rev"), Holder: "worker-of-s-00000000c1"},
		launcher.Start{ID: "s-00000000e1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, PR: 9, At: now.Add(-10 * time.Minute)})
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Roles: []launcher.Role{launcher.RoleReviewer}}
	unread, _ := handoutApp(t)
	unread.Launch.Store = launchersUnread{db}
	if got := handOutWithKey(unread, "rev", "reviewer-s-00000000e1", waitingAnswer(9, "ccc111")); got != nil {
		t.Fatalf("a start whose owner can't be read was handed %+v", got)
	}
	app.Launch.Store = db
	ans := waitingAnswer(8, "bbb111")
	if got := handOutWithKey(app, "mallory", "reviewer-s-00000000c1", ans); got != nil {
		t.Fatalf("another account's start name was handed %+v", got)
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events, want none", n)
	}
	if got := handOutWithKey(app, "rev", "reviewer-s-00000000c1", ans); got == nil || got.Status != handoutYours {
		t.Fatalf("the start's own account's key: %+v", got)
	}
	if got := handOutWithStartKey(app, "reviewer-s-00000000c1", ans); got == nil || got.Status != handoutYours {
		t.Fatalf("the start key for its own start: %+v", got)
	}
}

// #2948: the hand-out's account refusal is recorded for a reviewer start
// of a launcher without runs_as (no account kept with the start) when the
// refused account took the start through start_info, and not for another
// account under the run's public name.
func TestNoteAccountRefusedBoundStart(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	st := launcher.Start{ID: "s-00000c0001", Repo: "acme/app", LauncherID: "l-none", Role: launcher.RoleReviewer, At: app.Now().Add(-time.Minute),
		BoundTo: "account:1"}
	refusals := func() int {
		n := 0
		for _, e := range app.Events.KeptLonger("acme/app") {
			if e.Kind == events.ApproveRefused {
				n++
			}
		}
		return n
	}
	app.noteAccountRefused(connectorCtx("mallory", 9), waitingAnswer(7, "abc"), "mallory/reviewer-s-00000c0001", st)
	if n := refusals(); n != 0 {
		t.Fatalf("another account's refusal recorded: %d", n)
	}
	app.noteAccountRefused(connectorCtx("octo", 1), waitingAnswer(7, "abc"), "octo/reviewer-s-00000c0001", st)
	if n := refusals(); n != 1 {
		t.Fatalf("%d refusals recorded for the account that took the start, want 1", n)
	}
}
