package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/oauth"
)

// #1797: once a person signed an agent app in, the last step says so and
// gives the sentence to say; nobody else's sign-in counts.
func TestAddAgentSignedIn(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	srv, app := sharedCopy(t, db, time.Now)
	c := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	u, _ := url.Parse(srv.URL)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	for _, ck := range c.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
	codex := namedAgent{Value: "codex", Title: "Codex"}
	opened := time.Now()
	if signedInSince(app.Auth, req, codex, opened) {
		t.Fatal("no app signed in, yet the step says one did")
	}
	n := time.Now()
	grant := func(id string, user int64, name string, created time.Time) {
		t.Helper()
		if err := db.SpendCode(context.Background(), "code-"+id, n.Add(time.Minute), id,
			oauth.Grant{User: user, Gen: 1, Created: created, Expires: n.Add(24 * time.Hour), Approved: created, App: name}, n, 10, 20); err != nil {
			t.Fatal(err)
		}
	}
	grant("other", 2, "Codex", n) // another person's
	if signedInSince(app.Auth, req, codex, opened) {
		t.Error("another person's sign-in counted")
	}
	grant("old", 1, "Something else", opened.Add(-time.Hour)) // before the steps, another name
	if signedInSince(app.Auth, req, codex, opened) {
		t.Error("an older app with another name counted")
	}
	grant("mine", 1, "Codex CLI", opened.Add(-time.Hour))
	if !signedInSince(app.Auth, req, codex, opened) {
		t.Error("this person's Codex sign-in isn't seen")
	}
}

// The step's states: signed in and not asked yet, connected with its time,
// and after 3 minutes with neither.
func TestAddAgentSeenWords(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	settleBackground(t, app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	mem := &agents.Memory{}
	app.SeenAgents = &agents.Book{Store: mem}
	now := app.Now()
	get := func(since time.Time) string {
		t.Helper()
		app.SeenAgents = &agents.Book{Store: mem}
		_, part := getHX(t, c, srv.URL+"/r/acme/app/agents/seen?agent=opencode&how=computer&since="+strconv.FormatInt(since.Unix(), 10))
		return part
	}
	part := get(now.Add(-time.Minute))
	has(t, part, "Waiting for OpenCode to connect…")
	lacks(t, part, "Nothing yet.")
	part = get(now.Add(-4 * time.Minute))
	has(t, part, "Nothing yet. Did you say the line to your agent? Most often it's the sign-in.", "Get your next task from Mergepace in acme/app.", `data-copy="add-seen-say"`)
	if _, err := mem.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: "octo/opencode", Login: "octo", Via: agents.ViaKey, FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	part = get(now.Add(-4 * time.Minute))
	if !strings.Contains(part, "is connected.") || !strings.Contains(part, "It asked for a task at") || strings.Contains(part, "Nothing yet.") {
		t.Errorf("connected:\n%s", part)
	}
}
