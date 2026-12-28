package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// #157 through the API: an agent's first call is recorded (by stable name,
// with how it came in); with "Only known agents" on, a name not accepted
// gets no work from next_task or claim_task, and accepting it (every run
// of it) unblocks it.
func TestOnlyKnownAgentsAPI(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	api := strings.TrimSuffix(u, "/launchers")
	key := agentToken(t, app, "acme/app")
	ctx := context.Background()

	if code, body := call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"b1"}`); code != http.StatusOK || strings.Contains(body, WhyAgentNotKnown) {
		t.Fatalf("next with the setting off: %d %s", code, body)
	}
	a, ok, err := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "b1")
	if err != nil || !ok || a.Via != agents.ViaKey || a.FirstSeen.IsZero() || a.Accepted() {
		t.Fatalf("first call not recorded: %+v %v %v", a, ok, err)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"b1", "b2", "b2-s-7f3c01a9b2"} {
		for _, path := range []string{"/next", "/claim"} {
			code, body := call(t, "POST", api+path, key, `{"repo":"acme/app","agent":"`+agent+`","task":"fix-b","paths":["b.go"]}`)
			if code != http.StatusOK || !strings.Contains(body, `"status": "wait"`) || !strings.Contains(body, `"why": "`+WhyAgentNotKnown+`"`) ||
				!strings.Contains(body, agentNotKnownMsg) || strings.Contains(body, `"lease"`) {
				t.Fatalf("%s for %s not accepted: %d %s", path, agent, code, body)
			}
		}
	}
	if n, err := app.SeenAgents.Store.AcceptAgents(ctx, "acme/app", "b2", "octo", time.Now()); err != nil || n != 1 {
		t.Fatalf("accept: %d %v", n, err)
	}
	code, body := call(t, "POST", api+"/claim", key, `{"repo":"acme/app","agent":"b2-s-00000000b2","task":"fix-b","paths":["b.go"]}`)
	if code != http.StatusOK || strings.Contains(body, WhyAgentNotKnown) || !strings.Contains(body, `"assigned"`) {
		t.Fatalf("claim once accepted: %d %s", code, body)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "b1"); !held || res.Why != WhyAgentNotKnown {
		t.Fatalf("b1 still not accepted: %+v", res)
	}

	// Agents that can't be read hold every agent while the setting is on.
	app.SeenAgents = &agents.Book{Store: &brokenAgents{}}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "b2"); !held || res.Reason != agentsUnreadMsg {
		t.Fatalf("unreadable agents: %+v %v", res, held)
	}
	// With the setting off they hold nobody.
	app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = false })
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "b2"); held {
		t.Fatalf("held with the setting off: %+v", res)
	}
}

type brokenAgents struct{ agents.Memory }

func (*brokenAgents) AgentSeen(context.Context, string, string) (agents.Agent, bool, error) {
	return agents.Agent{}, false, errors.New("down")
}

func (*brokenAgents) AgentsSeen(context.Context, string) ([]agents.Agent, error) {
	return nil, errors.New("down")
}

// #157 on the repository page: a new agent shows for a day under "New
// agents" on the Stuck now card, not as stuck (#1399); admins (only) turn
// on "Only known agents", which accepts every agent already seen; a new
// one then waits in Stuck now with Accept, and Accept lets it work.
func TestAgentsSeenPage(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	ctx := context.Background()
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	post := func(path string, v url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/"+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
	live := func() string {
		t.Helper()
		_, b := get(t, c, srv.URL+"/r/acme/app/live")
		return b
	}
	seen := func(name, login string, connector bool, at time.Time) {
		t.Helper()
		if _, err := app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: name, Login: login, Connector: connector}, at); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	seen("old-builder", "", false, now.Add(-48*time.Hour))
	seen("octo/builder-c", "octo", true, now.Add(-time.Hour))

	set("write")
	b := live()
	// "New agents" is gone from Today: Team shows them.
	if strings.Contains(b, "New agents") || strings.Contains(b, "octo/builder-c") {
		t.Fatalf("Today lists new agents:\n%s", b)
	}
	if !strings.Contains(b, "What needs you next shows up here.") || strings.Contains(b, "New agent today") {
		t.Fatalf("a new agent shown as stuck:\n%s", b)
	}
	if strings.Contains(b, "old-builder") || strings.Contains(b, "/agents/accept") {
		t.Fatalf("an agent older than a day, or Accept with the setting off:\n%s", b)
	}
	if _, page := get(t, c, srv.URL+"/r/acme/app/today"); !strings.Contains(page, "Agents seen here (2)") || strings.Contains(page, "/agents/only-known") {
		t.Fatalf("list, or the switch shown to write access:\n%s", page)
	}

	if code, _ := post("only-known", url.Values{"on": {"1"}}); code != http.StatusForbidden || app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("write access turned it on: %d", code)
	}
	if n := len(kindEvents(app, events.SettingChanged)); n != 0 {
		t.Fatalf("a refused switch added %d setting events", n)
	}
	set("admin")
	if _, page := get(t, c, srv.URL+"/r/acme/app/today"); !strings.Contains(page, `action="/r/acme/app/agents/only-known"`) {
		t.Fatalf("no switch for an admin:\n%s", page)
	}
	// The answer is the switch itself, unfolded and in view, not Today's top.
	fold := "/r/acme/app?agents=open#agents-seen"
	if code, loc := post("only-known", url.Values{"on": {"1"}}); code != http.StatusSeeOther || loc != fold || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("admin turning it on: %d %q", code, loc)
	}
	if code, loc := post("only-known", url.Values{"on": {"1"}}); code != http.StatusSeeOther || loc != fold {
		t.Fatalf("pressed again: %d %q", code, loc)
	}
	// The fold says it is on, and where a new agent waits: the Needs you
	// section (#290).
	if _, page := get(t, c, srv.URL+"/r/acme/app/today?agents=open"); !strings.Contains(page, `id="agents-seen" open>`) || !strings.Contains(page, "<strong>Only known agents is on.</strong> A new agent gets no work until an admin accepts it under Needs you.") {
		t.Fatalf("the fold doesn't say it is on, or send admins to Needs you:\n%s", page)
	}
	// Turning it on is stricter: one event, no looser notice (#5085).
	if got := kindEvents(app, events.SettingChanged); len(got) != 1 || got[0].Agent != "octo" {
		t.Fatalf("setting events after on: %+v", got)
	} else if looser, text := events.ParseSettingChanged(got[0].Detail); looser || text != "Only known agents: off → on" {
		t.Fatalf("on event: looser %v, %q", looser, text)
	}
	for _, n := range []string{"old-builder", "octo/builder-c"} {
		if res, held := app.handoutHeldBy(context.Background(), "acme/app", n); held {
			t.Fatalf("%s, seen before, held: %+v", n, res)
		}
	}

	seen("builder-x", "", false, now)
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "builder-x-s-7f3c01a9b2"); !held || res.Why != WhyAgentNotKnown {
		t.Fatalf("a new agent got work: %+v", res)
	}
	b = live()
	stuckPart := b
	if !strings.Contains(stuckPart, "Agent not accepted yet") || !strings.Contains(stuckPart, "It gets no work until an admin accepts it") || !strings.Contains(stuckPart, "builder-x (first seen") ||
		!strings.Contains(stuckPart, `name="agent" value="builder-x"`) || strings.Contains(stuckPart, "What needs you next shows up here.") {
		t.Fatalf("no Accept for the waiting agent in Stuck now:\n%s", b)
	}
	if strings.Contains(b, "octo/builder-c") || strings.Contains(b, "New agents") {
		t.Fatalf("a new agent is listed on Today:\n%s", b)
	}
	set("write")
	if code, _ := post("accept", url.Values{"agent": {"builder-x"}}); code != http.StatusForbidden {
		t.Fatalf("write access accepted: %d", code)
	}
	if strings.Contains(live(), `name="agent" value="builder-x"`) {
		t.Fatal("Accept shown to write access")
	}
	set("admin")
	if code, _ := post("accept", url.Values{"agent": {"nobody"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("accepted a name never seen: %d", code)
	}
	// Turning the switch on accepted the two agents seen: one event; the
	// refused accepts above recorded none.
	if got := acceptedEvents(app); len(got) != 1 || got[0].Agent != "octo" || got[0].Detail != events.AgentsAcceptedDetail(2) {
		t.Fatalf("events after the switch and refused accepts: %+v", got)
	}
	if code, loc := post("accept", url.Values{"agent": {"builder-x"}}); code != http.StatusSeeOther || loc != "/r/acme/app" {
		t.Fatalf("admin accepting: %d %q", code, loc)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "builder-x"); held {
		t.Fatalf("accepted, still held: %+v", res)
	}
	got := acceptedEvents(app)
	if len(got) != 2 || got[1].Agent != "octo" || got[1].Detail != "builder-x" || got[1].Repo != "acme/app" {
		t.Fatalf("events after Accept: %+v", got)
	}
	if text := eventText(got[1]); text != "octo accepted agent builder-x" {
		t.Fatalf("activity text %q", text)
	}
	if text := eventText(got[0]); text != "octo accepted 2 agents" {
		t.Fatalf("activity text %q", text)
	}
	if a, _, _ := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "builder-x"); a.AcceptedBy != "octo" {
		t.Fatalf("accepted by %q", a.AcceptedBy)
	}
	if code, _ := post("only-known", url.Values{"on": {"0"}}); code != http.StatusOK || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("turning it off without the yes button must ask first: %d", code)
	}
	list, _ := app.SeenAgents.Store.AgentsSeen(ctx, "acme/app")
	key := looserKey(onlyKnownLooser(list))
	if code, loc := post("only-known", url.Values{"on": {"0"}, "confirm": {key}}); code != http.StatusSeeOther || loc != fold || app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("admin turning it off: %d %q", code, loc)
	}
	// Turning it off is looser: recorded as looser, like other looser changes.
	if got := kindEvents(app, events.SettingChanged); len(got) != 2 {
		t.Fatalf("setting events after off: %+v", got)
	} else if looser, text := events.ParseSettingChanged(got[1].Detail); !looser || text != "Only known agents: on → off" || got[1].Agent != "octo" {
		t.Fatalf("off event: %+v looser %v, %q", got[1], looser, text)
	}
}

// #275: a call with an access key records the key's ID (never the key), and
// once that key is cancelled the agent reads "Key cancelled".
func TestAgentSeenKeyID(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	now := time.Now()
	tok, c, err := app.Tokens.Make("acme/app", "octo", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if code, body := call(t, "POST", api+"/next", tok, `{"repo":"acme/app","agent":"k1"}`); code != http.StatusOK {
		t.Fatalf("next: %d %s", code, body)
	}
	a, ok, err := app.SeenAgents.Store.AgentSeen(context.Background(), "acme/app", "k1")
	if err != nil || !ok || a.KeyID != c.Nonce || strings.Contains(a.KeyID, tok) {
		t.Fatalf("key ID not recorded: %+v %v %v", a, ok, err)
	}
	if _, err := app.Issued.Cancel(c.Nonce, "octo", now); err != nil {
		t.Fatal(err)
	}
	got, err := app.agentStatuses("acme/app", app.Now())
	if err != nil || len(got) != 1 || got[0].Status != statusKeyCancelled {
		t.Fatalf("after cancelling its key: %+v %v", got, err)
	}
}

// The key an agent's call counts as using: an access key's own, a run's
// worker key, a worker key's own when it calls directly (#1523 item 6),
// none for a CI job's run.
func TestSeenKeyID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		c    agenttoken.Claims
		want string
	}{
		{agenttoken.Claims{Nonce: "n1"}, "n1"},
		{agenttoken.Claims{Nonce: "n2", Kind: agenttoken.KindStart, Parent: "w1"}, "w1"},
		{agenttoken.Claims{Nonce: "n3", Kind: agenttoken.KindStart, Parent: agenttoken.CIParentPrefix + "l1"}, ""},
		{agenttoken.Claims{Nonce: "n5", Kind: agenttoken.KindStart, Parent: agenttoken.LauncherParentPrefix + "l1"}, ""},
		{agenttoken.Claims{Nonce: "n4", Kind: agenttoken.KindWorker}, "n4"},
		{agenttoken.Claims{Kind: agenttoken.KindWorker}, ""},
	} {
		if got := seenKeyID(tc.c); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.c, got, tc.want)
		}
	}
}

// #1399 item 2: through the connector, next_task and claim_task hold a name
// not accepted while "Only known agents" is on; the name is kept as the
// login's (octo/b1), via the connector, and accepting it lets it work.
func TestOnlyKnownAgentsConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Settings = &settings.Store{Base: app.Config}
	ctx := context.Background()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	octo := context.WithValue(ctx, mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	for _, c := range []struct{ tool, args string }{
		{"next_task", `{"repo":"acme/app","agent":"b1"}`},
		{"claim_task", `{"repo":"acme/app","agent":"b1","task":"fix-a","paths":["a.go"]}`},
	} {
		out, err := tools[c.tool].Call(octo, json.RawMessage(c.args))
		if err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		if res := out.(withRepo); res.Why != WhyAgentNotKnown || res.Reason != agentNotKnownMsg || res.Task != nil || res.Lease != nil {
			t.Fatalf("%s for a name not accepted: %+v", c.tool, res)
		}
	}
	a, ok, err := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "octo/b1")
	if err != nil || !ok || a.Via != agents.ViaConnector || a.Login != "octo" || a.Accepted() {
		t.Fatalf("seen through the connector: %+v %v %v", a, ok, err)
	}
	if _, err := app.SeenAgents.Store.AcceptAgents(ctx, "acme/app", "octo/b1", "octo", time.Now()); err != nil {
		t.Fatal(err)
	}
	out, err := tools["claim_task"].Call(octo, json.RawMessage(`{"repo":"acme/app","agent":"b1","task":"fix-a","paths":["a.go"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if res := out.(withRepo); res.Why == WhyAgentNotKnown || res.Lease == nil {
		t.Fatalf("claim once accepted: %+v", res)
	}
}

// ctxAgents fails a read whose context has ended, as a database does.
type ctxAgents struct{ agents.Memory }

func (c *ctxAgents) AgentSeen(ctx context.Context, repo, name string) (agents.Agent, bool, error) {
	if err := ctx.Err(); err != nil {
		return agents.Agent{}, false, err
	}
	return c.Memory.AgentSeen(ctx, repo, name)
}

// #1399 item 1: the "Only known agents" read outlives a cancelled call: an
// accepted agent whose caller went away isn't told it's unreadable.
func TestKnownAgentHeldOutlivesCancel(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	st := &ctxAgents{}
	app.SeenAgents = &agents.Book{Store: st}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: "b1"}, time.Now())
	st.AcceptAgents(context.Background(), "acme/app", "b1", "octo", time.Now())
	app.Settings.Update("acme/app", func(s *settings.Settings) { s.OnlyKnownAgents = true })
	if res, held := app.handoutHeldBy(ctx, "acme/app", "b1"); held {
		t.Fatalf("accepted agent held after its call was cancelled: %+v", res)
	}
	if res, held := app.handoutHeldBy(ctx, "acme/app", "b2"); !held || res.Why != WhyAgentNotKnown {
		t.Fatalf("an agent not accepted: %+v %v", res, held)
	}
}

// #1399 item 4: GET /api/v1/status with agent= is a read: the name isn't
// kept as seen, so read-only callers can't push out names still waiting.
func TestStatusDoesNotRecordAgent(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	key := agentToken(t, app, "acme/app")
	if code, body := call(t, "GET", api+"/status?repo=acme/app&agent=reader", key, ""); code != http.StatusOK {
		t.Fatalf("status: %d %s", code, body)
	}
	if _, ok, err := app.SeenAgents.Store.AgentSeen(context.Background(), "acme/app", "reader"); ok || err != nil {
		t.Fatalf("a status read kept the name: %v %v", ok, err)
	}
}

// #1399 item 4, connector: repo_status with an agent name is a read too:
// the name isn't kept as seen, but it is still news for the agent's claim.
// A next_task with another name is kept, so the store does record names.
func TestConnectorStatusDoesNotRecordAgent(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	start := now.Add(-30 * time.Minute)
	mine, _ := app.Router.Leases.GrantBy("acme/app", "octo/reader", lease.AccountHolder(1), "#6", []string{"a.go"}, time.Hour, start)
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(nil) {
		tools[tl.Name] = tl
	}
	octo := context.WithValue(ctx, mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if _, err := tools["repo_status"].Call(octo, json.RawMessage(`{"repo":"acme/app","agent":"reader"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "octo/reader"); ok || err != nil {
		t.Fatalf("repo_status kept the name: %v %v", ok, err)
	}
	if got, _ := app.Router.Leases.Get(mine.ID, now); !got.LastSeen.Equal(now) {
		t.Fatalf("repo_status wasn't news for the claim: last seen %v", got.LastSeen)
	}
	if _, err := tools["next_task"].Call(octo, json.RawMessage(`{"repo":"acme/app","agent":"worker"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "octo/worker"); !ok || err != nil {
		t.Fatalf("next_task didn't keep the name: %v %v", ok, err)
	}
}

// lateAgents notes a new agent right after accepting every agent once, as
// an agent's first call between "accept all" and the settings save.
type lateAgents struct {
	agents.Memory
	once sync.Once
}

func (l *lateAgents) AcceptAgents(ctx context.Context, repo, name, who string, at time.Time) (int, error) {
	n, err := l.Memory.AcceptAgents(ctx, repo, name, who, at)
	if name == "" {
		l.once.Do(func() {
			l.Memory.NoteAgent(ctx, repo, agents.Sighting{Name: "late"}.Agent(time.Now()))
		})
	}
	return n, err
}

// #1399 item 5: turning "Only known agents" on also accepts an agent first
// seen between accepting everyone and the save, so it isn't held.
func TestOnlyKnownAcceptsAgentSeenMeanwhile(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	st := &lateAgents{}
	app.SeenAgents = &agents.Book{Store: st}
	app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: "early"}, time.Now().Add(-time.Hour))
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/only-known", strings.NewReader("on=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("turning it on: %d", resp.StatusCode)
	}
	for _, n := range []string{"early", "late"} {
		if res, held := app.handoutHeldBy(context.Background(), "acme/app", n); held {
			t.Fatalf("%s held: %+v", n, res)
		}
	}
	// One first seen after the switch waits.
	app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: "after"}, time.Now().Add(time.Second))
	if _, held := app.handoutHeldBy(context.Background(), "acme/app", "after"); !held {
		t.Fatal("an agent first seen after the switch got work")
	}
}

// postOnlyKnown sends the "Only known agents" switch as the signed-in
// admin and gives the status.
func postOnlyKnown(t *testing.T, srv *httptest.Server, c *http.Client, on string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/only-known", strings.NewReader("on="+on))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// #1523 item 2: asking to turn "Only known agents" on while it is already
// on (a stale page, a second submit) accepts nobody: an agent waiting
// still waits until an admin accepts it.
func TestOnlyKnownAlreadyOnAcceptsNobody(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	ctx := context.Background()
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "early"}, time.Now().Add(-time.Hour))
	if code := postOnlyKnown(t, srv, c, "1"); code != http.StatusSeeOther || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("turning it on: %d", code)
	}
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "waiting"}, time.Now().Add(time.Second))
	if code := postOnlyKnown(t, srv, c, "1"); code != http.StatusSeeOther || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("asking again: %d", code)
	}
	if _, held := app.handoutHeldBy(ctx, "acme/app", "waiting"); !held {
		t.Fatal("a second \"on\" accepted an agent waiting")
	}
	if _, held := app.handoutHeldBy(ctx, "acme/app", "early"); held {
		t.Fatal("an agent accepted when it was turned on is held")
	}
}

// #1523 item 2, with several server copies: when another copy turned
// "Only known agents" on seconds ago (this copy's memory still says off),
// "on" reads the saved row first and accepts nobody.
func TestOnlyKnownOnElsewhereAcceptsNobody(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	ctx := context.Background()
	elsewhere := settings.From("acme/app", app.Settings.Base)
	elsewhere.OnlyKnownAgents = true
	app.Settings.Fresh = func(repo string) { app.Settings.Adopt(repo, elsewhere, true) }
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "waiting"}, time.Now().Add(-time.Minute))
	if app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatal("memory already says on")
	}
	if code := postOnlyKnown(t, srv, c, "1"); code != http.StatusSeeOther || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("turning it on: %d", code)
	}
	if _, held := app.handoutHeldBy(ctx, "acme/app", "waiting"); !held {
		t.Fatal("\"on\" accepted an agent waiting although another copy had turned it on")
	}
}

// #1523 item 3: the cutoff for agents first seen while "Only known agents"
// was being turned on is taken before the save, so one first seen just
// after the save waits.
func TestOnlyKnownCutoffBeforeSave(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	// A clock a second on at each reading.
	var mu sync.Mutex
	t0, ticks := time.Now(), 0
	app.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		ticks++
		return t0.Add(time.Duration(ticks) * time.Second)
	}
	last := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return t0.Add(time.Duration(ticks) * time.Second)
	}
	ctx := context.Background()
	var once sync.Once
	prev := app.Settings.Changed
	app.Settings.Changed = func() {
		// First seen after the save, before the clock is read again.
		once.Do(func() {
			app.SeenAgents.Store.NoteAgent(ctx, "acme/app", agents.Sighting{Name: "after-save"}.Agent(last().Add(500*time.Millisecond)))
		})
		if prev != nil {
			prev()
		}
	}
	if code := postOnlyKnown(t, srv, c, "1"); code != http.StatusSeeOther || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("turning it on: %d", code)
	}
	if _, held := app.handoutHeldBy(ctx, "acme/app", "after-save"); !held {
		t.Fatal("an agent first seen after the save was accepted")
	}
}

// #1523 item 5: "see Agents seen here" in Stuck now links to the list,
// which that link shows unfolded.
func TestSeenMoreLinksToList(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	ctx := context.Background()
	for i := range stuck.MaxItems + 1 {
		app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: fmt.Sprintf("b%02d", i)}, time.Now())
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	link := `href="/r/acme/app?agents=open#agents-seen">See agents</a>`
	if _, b := get(t, c, srv.URL+"/r/acme/app/live"); !strings.Contains(b, link) {
		t.Fatalf("no link to the list:\n%s", b)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/today"); !strings.Contains(b, `<details class="card" id="agents-seen">`) {
		t.Fatalf("the list is unfolded by default:\n%s", b)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/today?agents=open"); !strings.Contains(b, `<details class="card" id="agents-seen" open>`) {
		t.Fatalf("the link doesn't unfold the list:\n%s", b)
	}
	// #1572 item 1: another parameter on the link still unfolds it.
	if _, b := get(t, c, srv.URL+"/r/acme/app/today?tab=x&agents=open"); !strings.Contains(b, `<details class="card" id="agents-seen" open>`) {
		t.Fatalf("an extra parameter keeps the list folded:\n%s", b)
	}
}

// #1399 items 6 and 12: Stuck now lists at most stuck.MaxItems agents
// waiting to be accepted, then "and N more"; "New agents" is no longer on Today.
func TestSeenListsCapped(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	ctx := context.Background()
	now := time.Now()
	for i := range stuck.MaxItems + 5 {
		app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: fmt.Sprintf("b%02d", i)}, now.Add(-time.Duration(i)*time.Second))
	}
	v := app.seenFor(ctx, "acme/app", settings.Settings{}, false)
	if len(v.Waiting) != 0 || len(v.New) != stuck.MaxItems || v.NewMore != 5 {
		t.Fatalf("setting off: %d waiting, %d new, %d more", len(v.Waiting), len(v.New), v.NewMore)
	}
	_, b := get(t, c, srv.URL+"/r/acme/app/live")
	if strings.Contains(b, "And 5 more: see") || strings.Contains(b, "New agents") || !strings.Contains(b, "What needs you next shows up here.") {
		t.Fatalf("new agents shown on Today:\n%s", b)
	}
	v = app.seenFor(ctx, "acme/app", settings.Settings{OnlyKnownAgents: true}, false)
	if len(v.Waiting) != stuck.MaxItems || v.WaitingMore != 5 || len(v.New) != 0 || v.NewMore != 0 || len(v.List) != stuck.MaxItems+5 {
		t.Fatalf("setting on: %d waiting, %d more, %d new", len(v.Waiting), v.WaitingMore, len(v.New))
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	_, b = get(t, c, srv.URL+"/r/acme/app/live")
	if n := strings.Count(b, ">Agent not accepted yet<"); n != stuck.MaxItems || !strings.Contains(b, "5 more agents not accepted yet") ||
		strings.Contains(b, "New agents (first call") {
		t.Fatalf("%d lines in Stuck now:\n%s", n, b)
	}
}

// #1399 item 8, #1523 item 1: a name ending in a start ID counts as started
// by Mergepace only when Mergepace made that start and it is the caller's:
// another login naming a real start ID (shown on the board) doesn't.
func TestAgentSeenStartMustBeReal(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000aa", Repo: "acme/app", Role: launcher.RoleBuilder, At: time.Now(), MCPLogin: "octo"})
	key := agentToken(t, app, "acme/app")
	evil, _, err := listed(t, app)(app.Tokens.Make("acme/app", "mallory", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ key, name, stable, via string }{
		{key, "real-s-00000000aa", "real", agents.ViaStart},
		{key, "fake-s-00000000ff", "fake", agents.ViaKey},
		{evil, "evil-s-00000000aa", "evil", agents.ViaKey},
		{sharedToken, "shared-s-00000000aa", "shared", agents.ViaKey},
	} {
		if code, body := call(t, "POST", api+"/next", c.key, `{"repo":"acme/app","agent":"`+c.name+`"}`); code != http.StatusOK {
			t.Fatalf("next for %s: %d %s", c.name, code, body)
		}
		a, ok, _ := app.SeenAgents.Store.AgentSeen(context.Background(), "acme/app", c.stable)
		if !ok || a.Via != c.via {
			t.Fatalf("%s: %+v, want via %s", c.name, a, c.via)
		}
	}
}

// #1523 item 1 and 4: whose start a name may claim. A start key names its
// own start only; a worker key the start offered to it; anyone else the
// starts owned by their account (called in as it, or its launcher's
// runs_as). A caller with no account, an unknown start and an owner that
// can't be read count as not started by Mergepace (fail closed).
func TestStartKnownMatchesCaller(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Now()
	db.saved["l1"] = launcher.Launcher{ID: "l1", Repo: "acme/app", RunsAs: "octo"}
	db.saved["l2"] = launcher.Launcher{ID: "l2", Repo: "acme/app"}
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l1", At: now},
		launcher.Start{ID: "s-00000000a2", Repo: "acme/app", LauncherID: "l2", Holder: "w1", At: now},
		launcher.Start{ID: "s-00000000a3", Repo: "acme/app", LauncherID: "l2", MCPLogin: "octo", MCPID: 1, At: now},
	)
	ctx := context.Background()
	octo := usageFrom{login: "octo"}
	startKey := agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000a1", Parent: "w9"}
	worker := func(nonce string) agenttoken.Claims {
		return agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: nonce}
	}
	for _, tc := range []struct {
		name   string
		id     string
		caller usageFrom
		c      agenttoken.Claims
		want   bool
	}{
		{"start key, its own start", "s-00000000a1", octo, startKey, true},
		{"start key, another start", "s-00000000a3", usageFrom{login: "octo", id: 1}, startKey, false},
		{"launcher runs as the caller", "s-00000000a1", octo, agenttoken.Claims{Nonce: "k1"}, true},
		{"launcher runs as someone else", "s-00000000a1", usageFrom{login: "mallory"}, agenttoken.Claims{Nonce: "k2"}, false},
		{"no account (server-wide key)", "s-00000000a1", usageFrom{}, agenttoken.Claims{}, false},
		{"worker key it was offered to", "s-00000000a2", usageFrom{login: "bob"}, worker("w1"), true},
		{"another worker key", "s-00000000a2", usageFrom{login: "bob"}, worker("w2"), false},
		{"called in as the caller", "s-00000000a3", usageFrom{login: "octo", id: 1, mcp: true}, agenttoken.Claims{}, true},
		{"called in as the login's old account", "s-00000000a3", usageFrom{login: "octo", id: 2, mcp: true}, agenttoken.Claims{}, false},
		{"no such start", "s-00000000ff", octo, agenttoken.Claims{}, false},
	} {
		if got := app.startKnown(ctx, "acme/app", tc.id, tc.caller, tc.c, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// The launcher can't be read: whose start it is isn't known.
	db.mu.Lock()
	db.down = true
	db.mu.Unlock()
	if app.startKnown(ctx, "acme/app", "s-00000000a1", octo, agenttoken.Claims{}, now) {
		t.Fatal("counted as the caller's start while its launcher can't be read")
	}
}

// #1841 item 8: a start a long run carries is known at any age when the
// store reads single starts (callInStart), not only within findStart's
// window, with the same owner and holder checks; a store that can't read
// one keeps the window.
func TestStartKnownLongRun(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	now := time.Now()
	old := now.Add(-usageStartAge - time.Hour)
	db := withLauncherL1(newStartsDB(
		launcher.Start{ID: "s-00000000b1", Repo: "acme/app", LauncherID: "l-1", MCPLogin: "octo", MCPID: 1, At: old},
		launcher.Start{ID: "s-00000000b2", Repo: "acme/app", LauncherID: "l-1", Holder: "w1", At: old},
	))
	app.Launch.Store = db
	ctx := context.Background()
	octo := usageFrom{login: "octo", id: 1, mcp: true}
	worker := agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "w1"}
	for _, tc := range []struct {
		name   string
		id     string
		caller usageFrom
		c      agenttoken.Claims
		want   bool
	}{
		{"called in as the caller", "s-00000000b1", octo, agenttoken.Claims{}, true},
		{"someone else", "s-00000000b1", usageFrom{login: "mallory", id: 5}, agenttoken.Claims{}, false},
		{"worker key it was offered to", "s-00000000b2", usageFrom{login: "bob"}, worker, true},
		{"another worker key", "s-00000000b2", usageFrom{login: "bob"}, agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "w2"}, false},
	} {
		if got := app.startKnown(ctx, "acme/app", tc.id, tc.caller, tc.c, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// Without single-start reads, the recent starts only.
	app.Launch.Store = db.fakeLaunchers
	if app.startKnown(ctx, "acme/app", "s-00000000b1", octo, agenttoken.Claims{}, now) {
		t.Fatal("an old start known through a store that reads only the recent ones")
	}
}

// #1841 item 5: an agent seen (startKnown) and an approval (startIsBinding)
// decide whose start it is by one rule (startIsRuns), so for the same
// caller they always agree.
func TestStartKnownAgreesWithStartIsBinding(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	now := time.Now()
	db := withLauncherL1(newStartsDB(
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-1", MCPLogin: "octo", MCPID: 1, At: now},
		launcher.Start{ID: "s-00000000c2", Repo: "acme/app", LauncherID: "l-1", Holder: "w1", At: now},
		launcher.Start{ID: "s-00000000c3", Repo: "acme/app", LauncherID: "l-1", MCPLogin: "octo", At: now}, // kept only a login
		// #2076: bound through start_info to the owner's connector
		// session, and to worker key w1.
		launcher.Start{ID: "s-00000000c4", Repo: "acme/app", LauncherID: "l-1", MCPLogin: "octo", MCPID: 1, BoundTo: lease.AccountHolder(1), At: now},
		launcher.Start{ID: "s-00000000c5", Repo: "acme/app", LauncherID: "l-1", Holder: "w1", MCPLogin: "octo", MCPID: 1, BoundTo: "token:w1", At: now},
	))
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer}
	app.Launch.Store = db
	ctx := context.Background()
	callers := []struct {
		name string
		c    agenttoken.Claims
		who  usageFrom
		b    binding
	}{
		{"start key", agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000c1"}, usageFrom{}, binding{start: "s-00000000c1"}},
		{"worker key", agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "w1"}, usageFrom{login: "bob"}, binding{nonce: "w1", worker: true, login: "bob"}},
		{"another worker key", agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "w2"}, usageFrom{login: "bob"}, binding{nonce: "w2", worker: true, login: "bob"}},
		{"the owner", agenttoken.Claims{}, usageFrom{login: "octo", id: 1, mcp: true}, binding{maker: 1, login: "octo", connector: true}},
		{"the owner's ID only", agenttoken.Claims{}, usageFrom{id: 1, mcp: true}, binding{maker: 1, connector: true}},
		{"the owner's access key", agenttoken.Claims{Nonce: "k1", ID: 1, By: "octo"}, usageFrom{login: "octo", id: 1}, binding{nonce: "k1", maker: 1, login: "octo"}},
		{"the owner's worker key", agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "w3", ID: 1, By: "octo"}, usageFrom{login: "octo", id: 1}, binding{nonce: "w3", maker: 1, worker: true, login: "octo"}},
		{"the login's new account", agenttoken.Claims{}, usageFrom{login: "octo", id: 2, mcp: true}, binding{maker: 2, login: "octo", connector: true}},
		{"no account", agenttoken.Claims{}, usageFrom{}, binding{}},
	}
	for _, id := range []string{"s-00000000c1", "s-00000000c2", "s-00000000c3", "s-00000000c4", "s-00000000c5"} {
		st, _, err := db.Start(ctx, "acme/app", id)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range callers {
			known := app.startKnown(ctx, "acme/app", id, c.who, c.c, now)
			bound := app.startIsBinding(ctx, "acme/app", st, c.b)
			if known != bound {
				t.Errorf("%s, %s: startKnown %v, startIsBinding %v", id, c.name, known, bound)
			}
		}
	}
	// #2076: a bound start is known only to the run that took it, not to
	// another key or session of the same account.
	for _, c := range []struct {
		id   string
		c    agenttoken.Claims
		who  usageFrom
		want bool
	}{
		{"s-00000000c4", agenttoken.Claims{}, usageFrom{login: "octo", id: 1, mcp: true}, true},
		{"s-00000000c4", agenttoken.Claims{Nonce: "k1", ID: 1, By: "octo"}, usageFrom{login: "octo", id: 1}, false},
		{"s-00000000c5", agenttoken.Claims{Kind: agenttoken.KindWorker, Nonce: "w1"}, usageFrom{login: "bob"}, true},
		{"s-00000000c5", agenttoken.Claims{}, usageFrom{login: "octo", id: 1, mcp: true}, false},
	} {
		if got := app.startKnown(ctx, "acme/app", c.id, c.who, c.c, now); got != c.want {
			t.Errorf("%s, %+v: startKnown %v, want %v", c.id, c.who, got, c.want)
		}
	}
}

// countingAgents counts reads of the whole list.
type countingAgents struct {
	agents.Memory
	mu    sync.Mutex
	reads int
}

func (c *countingAgents) AgentsSeen(ctx context.Context, repo string) ([]agents.Agent, error) {
	c.mu.Lock()
	c.reads++
	c.mu.Unlock()
	return c.Memory.AgentsSeen(ctx, repo)
}

// #1399 item 9: the live part, asked every 10 s by every viewer, reads the
// agents seen once for all of them; Accept shows at once.
func TestAgentsSeenPageReadsOnce(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	st := &countingAgents{}
	app.SeenAgents = &agents.Book{Store: st}
	app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: "b1"}, time.Now())
	for range 3 {
		get(t, c, srv.URL+"/r/acme/app/live")
	}
	if st.reads != 1 {
		t.Fatalf("%d reads for 3 page loads, want 1", st.reads)
	}
}

// #1399 item 10: can_merge hands no head to review to a name not accepted
// while "Only known agents" is on, through the API and the connector; once
// accepted it is handed the head.
func TestCanMergeReviewerOnlyKnown(t *testing.T) {
	t.Parallel()

	srv, app, _, connector := reviewerSite(t)
	key := reviewerKey(t, app)
	viaAPI := func() map[string]any {
		_, out := post(t, srv.URL+"/api/v1/can-merge", key, `{"repo":"acme/app","pr":42,"agent":"reviewer-s-00000000a1"}`)
		return out
	}
	viaConnector := func() map[string]any { return connector("reviewer-s-00000000a1") }
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	asks := map[string]func() map[string]any{"api": viaAPI, "connector": viaConnector}
	for name, ask := range asks {
		if out := ask(); out["review"] != nil {
			t.Fatalf("%s handed a head while not accepted: %v", name, out)
		}
	}
	// Agents that can't be read hand out nothing either.
	saved := app.SeenAgents
	app.SeenAgents = &agents.Book{Store: &brokenAgents{}}
	for name, ask := range asks {
		if out := ask(); out["review"] != nil {
			t.Fatalf("%s handed a head while agents can't be read: %v", name, out)
		}
	}
	app.SeenAgents = saved
	for _, n := range []string{"reviewer", "octo/reviewer"} {
		if _, err := app.SeenAgents.Store.AcceptAgents(context.Background(), "acme/app", n, "octo", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for name, ask := range asks {
		if rev, _ := ask()["review"].(map[string]any); rev == nil || rev["status"] != "yours" {
			t.Fatalf("%s once accepted: %v", name, rev)
		}
	}
	// #1523 item 4: settings that can't be read hand out nothing either,
	// even to an accepted agent (fail closed).
	app.SettingsReady = func() bool { return false }
	defer func() { app.SettingsReady = nil }()
	if !app.reviewerNotKnown(context.Background(), "acme/app", "reviewer-s-00000000a1") {
		t.Fatal("not held while the settings can't be read")
	}
	for name, ask := range asks {
		if out := ask(); out["review"] != nil {
			t.Fatalf("%s handed a head while the settings can't be read: %v", name, out)
		}
	}
}

// #3247: Agents seen here tags an agent that gets no new tasks because it,
// or the access key its latest call used, is paused on the Agents page.
func TestAgentsSeenShowsPaused(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	ctx := context.Background()
	now := time.Now()
	for _, sg := range []agents.Sighting{
		{Name: "octo/builder-a", Login: "octo", Connector: true},
		{Name: "keyed", KeyID: "k-1"},
		{Name: "free", KeyID: "k-2"},
	} {
		if _, err := app.SeenAgents.Note(ctx, "acme/app", sg, now); err != nil {
			t.Fatal(err)
		}
	}
	st := settings.Settings{PausedAgents: []settings.AgentPause{
		{Name: "octo/builder-a", By: "octo", Since: now},
		{Name: "other", By: "octo", Since: now, Key: "k-1"},
	}}
	v := app.seenFor(ctx, "acme/app", st, false)
	got := map[string]bool{}
	for _, a := range v.List {
		got[a.Name] = a.Paused
	}
	if want := map[string]bool{"octo/builder-a": true, "keyed": true, "free": false}; !maps.Equal(got, want) {
		t.Fatalf("paused = %v, want %v", got, want)
	}

	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) { s.PausedAgents = st.PausedAgents }); err != nil {
		t.Fatal(err)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/today")
	row := func(name string) string {
		_, rest, ok := strings.Cut(page, `<span class="who">`+name+`</span>`)
		if !ok {
			t.Fatalf("no row for %s:\n%s", name, page)
		}
		line, _, _ := strings.Cut(rest, "</li>")
		return line
	}
	for name, want := range map[string]bool{"octo/builder-a": true, "keyed": true, "free": false} {
		if has := strings.Contains(row(name), `<span class="tag">Paused</span>`); has != want {
			t.Errorf("%s: Paused tag %v, want %v: %s", name, has, want, row(name))
		}
	}
}

// With script (#2983): Accept answers with the live cards only (the agent's
// row in Stuck now is gone, the agents-seen card comes out of band), a
// refusal is said above the cards (200, nothing changes); without script it
// redirects as before (TestAgentsSeenPage).
func TestAcceptAnswersTheLiveCards(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: "builder-x"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	accept := func(name string) string {
		t.Helper()
		code, hdr, body := postHX(t, c, srv.URL, "/r/acme/app/agents/accept", url.Values{"agent": {name}})
		if code != http.StatusOK || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("answer %d, Cache-Control %q:\n%s", code, hdr.Get("Cache-Control"), body)
		}
		if strings.Contains(body, "<html") || strings.Contains(body, `class="tabs"`) || !strings.Contains(body, `id="waiting-title"`) {
			t.Fatalf("not the live cards alone:\n%s", body)
		}
		return body
	}

	set("write")
	body := accept("builder-x")
	if !strings.Contains(body, "Only the admins of acme/app can accept agents") || !strings.Contains(body, `class="error card error-card"`) {
		t.Fatalf("a refusal isn't said above the cards:\n%s", body)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "builder-x"); !held {
		t.Fatalf("write access accepted: %+v", res)
	}

	set("admin")
	body = accept("nobody")
	if !strings.Contains(body, "hasn&#39;t seen an agent named nobody") {
		t.Fatalf("a name never seen:\n%s", body)
	}
	if !strings.Contains(body, `name="agent" value="builder-x"`) {
		t.Fatalf("the waiting agent's row is gone after a refusal:\n%s", body)
	}
	body = accept("builder-x")
	if strings.Contains(body, `name="agent" value="builder-x"`) || strings.Contains(body, "Agent not accepted yet") || strings.Contains(body, "error-card") {
		t.Fatalf("Accept still offered after accepting:\n%s", body)
	}
	if !strings.Contains(body, `id="agents-seen"`) || !strings.Contains(body, `hx-swap-oob="true"`) || strings.Contains(body, "not accepted yet</span>") {
		t.Fatalf("the agents-seen card isn't swapped out of band, up to date:\n%s", body)
	}
	if res, held := app.handoutHeldBy(context.Background(), "acme/app", "builder-x"); held {
		t.Fatalf("accepted, still held: %+v", res)
	}
}

// #2966: an admin forgets an agent under Older; it leaves the agents seen,
// and a later call by the same name shows as new. Write access alone gets
// no button and a refused request.
func TestForgetOlderAgent(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	ctx := context.Background()
	old := time.Now().Add(-10 * 24 * time.Hour)
	if _, err := app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "builder-old"}, old); err != nil {
		t.Fatal(err)
	}
	const button = `action="/r/acme/app/agents/forget"`

	set("write")
	if _, body := getTeam(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(body, "Not seen for a while") || strings.Contains(body, button) {
		t.Fatalf("write access: Older row missing, or Forget offered:\n%s", body)
	}
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/agents/forget", url.Values{"agent": {"builder-old"}})
	if code != http.StatusOK || !strings.Contains(body, "Only the admins of acme/app can forget an agent") {
		t.Fatalf("write access forgot it: %d\n%s", code, body)
	}
	if _, ok, _ := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "builder-old"); !ok {
		t.Fatal("a refused request forgot the agent")
	}
	if n := len(kindEvents(app, events.AgentForgotten)); n != 0 {
		t.Fatalf("a refused forget added %d events", n)
	}

	set("admin")
	// The Older fold fills when opened (#6055): its row comes with the part.
	if _, body := getHX(t, c, srv.URL+"/r/acme/app/panel/builders"); !strings.Contains(body, button) {
		t.Fatalf("admin: no Forget on the Older row:\n%s", body)
	}
	code, _, body = postHX(t, c, srv.URL, "/r/acme/app/agents/forget", url.Values{"agent": {"builder-old"}})
	if code != http.StatusOK || !strings.Contains(body, agentForgotten) {
		t.Fatalf("forget: %d\n%s", code, body)
	}
	if _, ok, _ := app.SeenAgents.Store.AgentSeen(ctx, "acme/app", "builder-old"); ok {
		t.Fatal("still kept")
	}
	if got := kindEvents(app, events.AgentForgotten); len(got) != 1 || got[0].Agent != "octo" || got[0].Detail != "builder-old" {
		t.Fatalf("forget events: %+v", got)
	}
	if _, body := getTeam(t, c, srv.URL+"/r/acme/app/agents"); strings.Contains(body, "builder-old") {
		t.Fatalf("still listed:\n%s", body)
	}

	// Calling in again, within the minute a Book skips repeat writes, adds
	// it as new.
	first, err := app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "builder-old"}, old)
	if err != nil || !first {
		t.Fatalf("a forgotten agent calling in again: first %v, %v", first, err)
	}
}

// acceptedEvents are the AgentAccepted events kept for acme/app, oldest first.
func acceptedEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.AgentAccepted {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b events.Event) int { return a.At.Compare(b.At) })
	return out
}

// An agent's name is words on the line, never markup, and a write-access
// caller's refused Accept records nothing.
func TestAgentAcceptedTextIsPlain(t *testing.T) {
	t.Parallel()
	e := events.Event{Kind: events.AgentAccepted, Agent: "octo", Detail: events.AgentAcceptedDetail("<b>x</b>")}
	if got := eventText(e); got != "octo accepted agent <b>x</b>" {
		t.Fatalf("text %q", got)
	}
	if name, n := events.ParseAgentAccepted(events.AgentsAcceptedDetail(3)); name != "" || n != 3 {
		t.Fatalf("parsed %q %d", name, n)
	}
}

// postOnlyKnownBody is postOnlyKnown with a confirm value; it gives the
// status and the page.
func postOnlyKnownBody(t *testing.T, srv *httptest.Server, c *http.Client, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/only-known", strings.NewReader(v.Encode()))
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

// #845: turning "Only known agents" off asks first with the "Looser:"
// lines (how many wait, up to three names); the yes button saves, Keep (a plain
// link) changes nothing, and a page made before another agent started to
// wait asks again with the list as it is now.
func TestOnlyKnownOffAsksFirst(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	ctx := context.Background()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "w-b"}, time.Now())
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "w-a"}, time.Now())

	code, page := postOnlyKnownBody(t, srv, c, url.Values{"on": {"0"}})
	if code != http.StatusOK || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("first press: %d, on still %v", code, app.Settings.For("acme/app").OnlyKnownAgents)
	}
	for _, want := range []string{"Looser: a new agent gets work without being accepted.", "2 agents waiting to be accepted get work at once (w-a, w-b).", "Let them work", "Keep it on"} {
		if !strings.Contains(page, want) {
			t.Fatalf("question lacks %q:\n%s", want, page)
		}
	}
	list, _ := app.SeenAgents.Store.AgentsSeen(ctx, "acme/app")
	oldKey := looserKey(onlyKnownLooser(list))

	// Another agent starts to wait after the page was made: asks again.
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "w-c"}, time.Now())
	app.SeenAgents.Forget("acme/app")
	code, page = postOnlyKnownBody(t, srv, c, url.Values{"on": {"0"}, "confirm": {oldKey}})
	if code != http.StatusOK || !app.Settings.For("acme/app").OnlyKnownAgents || !strings.Contains(page, "3 agents waiting") {
		t.Fatalf("stale the yes button: %d %v", code, app.Settings.For("acme/app").OnlyKnownAgents)
	}
	list, _ = app.SeenAgents.Store.AgentsSeen(ctx, "acme/app")
	if code, _ := postOnlyKnownBody(t, srv, c, url.Values{"on": {"0"}, "confirm": {looserKey(onlyKnownLooser(list))}}); code != http.StatusSeeOther || app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("the yes button: %d, on %v", code, app.Settings.For("acme/app").OnlyKnownAgents)
	}
	// Turning it on stays one press.
	if code, _ := postOnlyKnownBody(t, srv, c, url.Values{"on": {"1"}}); code != http.StatusSeeOther || !app.Settings.For("acme/app").OnlyKnownAgents {
		t.Fatalf("turning it on: %d", code)
	}
}

func TestOnlyKnownLooserLines(t *testing.T) {
	t.Parallel()

	got := onlyKnownLooser([]agents.Agent{{Name: "d"}, {Name: "c"}, {Name: "b"}, {Name: "a"}})
	if len(got) != 2 || got[1] != "Looser: 4 agents waiting to be accepted get work at once (a, b, c and 1 more)." {
		t.Fatalf("%q", got)
	}
	if got := onlyKnownLooser(nil); len(got) != 1 {
		t.Fatalf("%q", got)
	}
}
