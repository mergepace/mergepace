package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
)

// withMultiRoleOcto saves launcher l-1 in acme/app, with several roles and
// run as octo (account 1), in a fresh launcher store for app.
func withMultiRoleOcto(app *Server) {
	db := newStartsDB()
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo", RunsAsID: 1}
	app.Launch.Store = db
}

// #5719: on a connector that runs a launcher with several roles, a call
// with no start ID is a person's own chat when its agent name is person:
// with write access (asked of GitHub each time) it takes tasks and
// reports checks as octo/person; without it, or when the access can't be
// read, it is refused with the next step (fail closed). It never
// approves, and another name without a start ID is refused as before. A
// label after person- changes none of this (#1674).
func TestHandGuidedPersonOnMultiRoleConnector(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	withMultiRoleOcto(app)
	octo := connectorCtx("octo", 1)
	const next = "Ask someone with write access, or start a run from Agents."
	type check struct {
		name  string
		ctx   context.Context
		agent string
		perm  string // octo's permission; "outage" fails the read
		want  string // "" allowed, else part of the refusal
	}
	for _, c := range []check{
		{"write access", octo, "octo/person", "write", ""},
		{"maintain access", octo, "octo/person", "maintain", ""},
		{"admin access, name in capitals", octo, "octo/Person", "admin", ""},
		{"read access", octo, "octo/person", "read", "octo has no write access to acme/app, so this chat can't work here as person. " + next},
		{"no access", octo, "octo/person", "none", next},
		{"access can't be read", octo, "octo/person", "outage", "couldn't check octo's access to acme/app with GitHub"},
		{"session's account unknown", connectorCtx("octo-old", 1), "octo/person", "write", next},
		{"another name", octo, "octo/b1", "write", "several roles"},
		{"another name says how to work by hand", octo, "octo/b1", "write", "use the agent name person instead"},
		{"another name names a label too", octo, "octo/b1", "write", "(person-task-1)"},
		{"a label", octo, "octo/person-task-1", "write", ""},
		{"a label, read access", octo, "octo/person-task-1", "read", next},
		{"a label, access can't be read", octo, "octo/person-task-1", "outage", "couldn't check octo's access to acme/app with GitHub"},
		{"no label after the hyphen", octo, "octo/person-", "write", "several roles"},
		{"a name that starts like person", octo, "octo/personal", "write", "several roles"},
		{"a label with an unknown start's ID", octo, "octo/person-task-1-s-7f3c01a9b2", "write", "several roles"},
	} {
		h.mu.Lock()
		h.octo = c.perm
		h.mu.Unlock()
		login := strings.SplitN(c.agent, "/", 2)[0]
		take, err := app.roleRefusal(c.ctx, "acme/app", c.agent, "", login, useTake)
		if err != nil {
			t.Fatalf("%s: take: %v", c.name, err)
		}
		report, err := app.reportRoleRefusal(c.ctx, "acme/app", c.agent, "", login)
		if err != nil {
			t.Fatalf("%s: report: %v", c.name, err)
		}
		for what, msg := range map[string]string{"take tasks": take, "report checks": report} {
			if c.want == "" && msg != "" {
				t.Errorf("%s: %s refused: %q", c.name, what, msg)
			}
			if c.want != "" && !strings.Contains(msg, c.want) {
				t.Errorf("%s: %s: %q, want refused with %q", c.name, what, msg, c.want)
			}
		}
		// A hand-guided session never approves, with any access.
		if msg, err := app.roleRefusal(c.ctx, "acme/app", c.agent, "", login, useApprove); err != nil || !strings.Contains(msg, "approve pull requests only with its start's ID") {
			t.Errorf("%s: approve: %q %v, want refused", c.name, msg, err)
		}
	}

	// The access is asked of GitHub on each call, not remembered: write
	// access taken away refuses the next call.
	h.mu.Lock()
	h.octo, h.lookups = "write", nil
	h.mu.Unlock()
	if msg, _ := app.roleRefusal(octo, "acme/app", "octo/person", "", "octo", useTake); msg != "" {
		t.Fatalf("with write access: %q", msg)
	}
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	if msg, _ := app.roleRefusal(octo, "acme/app", "octo/person", "", "octo", useTake); !strings.Contains(msg, next) {
		t.Fatalf("after write access is taken away: %q, want refused", msg)
	}
	h.mu.Lock()
	looked := len(h.lookups)
	h.mu.Unlock()
	if looked != 2 {
		t.Errorf("octo's access read %d times for 2 calls, want 2", looked)
	}
}

// #5719: through the connector, a person's own chat on a connector that
// runs a launcher with several roles claims as octo/person, keeps and adds
// to its claim, and is listed in repo_status's running as hand-guided; its
// approve_pr is refused. A connector without write access can't claim.
func TestHandGuidedPersonClaimsThroughTheConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	withMultiRoleOcto(app)
	octo := connectorCtx("octo", 1)
	call := mcpToolsOf(app)
	if _, err := call(octo, "claim_task", `{"repo":"acme/app","agent":"person","task":"#5","paths":["a/x.go"]}`); err != nil {
		t.Fatalf("claim_task: %v", err)
	}
	l, ok := app.Router.Leases.Find("acme/app", "octo/person", "#5", app.Now())
	if !ok {
		t.Fatal("claim_task granted octo/person no claim")
	}
	if _, err := call(octo, "add_files", `{"lease_id":"`+l.ID+`","paths":["b/c.go"]}`); err != nil {
		t.Fatalf("add_files: %v", err)
	}
	if _, err := call(octo, "renew_claim", `{"lease_id":"`+l.ID+`"}`); err != nil {
		t.Fatalf("renew_claim: %v", err)
	}
	if _, err := call(octo, "approve_pr", `{"repo":"acme/app","agent":"person","pr":7,"head":"abc1234"}`); err == nil || !strings.Contains(err.Error(), "several roles") {
		t.Fatalf("approve_pr: %v, want refused", err)
	}
	st, err := call(octo, "repo_status", `{"repo":"acme/app"}`)
	if err != nil {
		t.Fatalf("repo_status: %v", err)
	}
	b, _ := json.Marshal(st)
	var got struct {
		Running []route.RunningAgent `json:"running"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Running) != 1 || got.Running[0].Name != "octo/person" || !got.Running[0].HandGuided {
		t.Fatalf("running: %+v, want octo/person, hand-guided", got.Running)
	}
	if _, err := call(octo, "release_claim", `{"lease_id":"`+l.ID+`"}`); err != nil {
		t.Fatalf("release_claim: %v", err)
	}

	_, ro := connectorApp(t, "read")
	withMultiRoleOcto(ro)
	if _, err := mcpToolsOf(ro)(octo, "claim_task", `{"repo":"acme/app","agent":"person","task":"#5","paths":["a/x.go"]}`); err == nil {
		t.Fatal("claim_task without write access: granted, want refused")
	}
}

// #5719: Team says a person's own hand-guided session is one.
func TestHandGuidedViaWords(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	for name, want := range map[string]string{
		"octo/person":        "Hand-guided · through the connector",
		"octo/person-task-1": "Hand-guided · through the connector",
		"octo/b1":            "Through the connector",
	} {
		if got := app.viaWords(agents.Agent{Name: name, Via: agents.ViaConnector}, nil); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// #1674: through the connector, a second chat that calls itself person
// while a first one works is told a free name, and works under it; both
// are listed as hand-guided, and neither can approve.
func TestSecondChatGetsItsOwnName(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	withMultiRoleOcto(app)
	octo := connectorCtx("octo", 1)
	call := mcpToolsOf(app)
	claim := func(agent, task, paths string) string {
		t.Helper()
		out, err := call(octo, "claim_task", `{"repo":"acme/app","agent":"`+agent+`","task":"`+task+`","paths":["`+paths+`"]}`)
		if err != nil {
			t.Fatalf("claim_task as %s: %v", agent, err)
		}
		b, _ := json.Marshal(out)
		return string(b)
	}
	if got := claim("person", "#5", "a/x.go"); !strings.Contains(got, `"status":"assigned"`) {
		t.Fatalf("first chat: %s", got)
	}
	got := claim("person", "#6", "b/x.go")
	_, rest, ok := strings.Cut(got, "call again with the agent name ")
	if !ok || !strings.Contains(got, `"status":"wait"`) || strings.Contains(got, `"lease"`) {
		t.Fatalf("second chat as person: %s, want no claim and a free name", got)
	}
	free, _, _ := strings.Cut(rest, ".")
	for _, name := range []string{free, "person-task-1"} {
		if got := claim(name, "do-"+name, name+"/**"); !strings.Contains(got, `"status":"assigned"`) {
			t.Fatalf("as %s: %s", name, got)
		}
		if _, err := call(octo, "approve_pr", `{"repo":"acme/app","agent":"`+name+`","pr":7,"head":"abc1234"}`); err == nil || !strings.Contains(err.Error(), "several roles") {
			t.Fatalf("approve_pr as %s: %v, want refused", name, err)
		}
	}
	running := route.RunningAgents(app.Router.Leases.Active("acme/app", app.Now()), nil, app.Now())
	if len(running) != 3 {
		t.Fatalf("running: %+v, want three chats", running)
	}
	for _, a := range running {
		if !a.HandGuided {
			t.Errorf("%s isn't marked hand-guided", a.Name)
		}
	}
}
