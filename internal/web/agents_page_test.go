package web

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
)

// The Agents page (#276): the shared header with the Agents tab current,
// "Your agents" with Pause and Resume, "Add an agent", and "Access keys".
func TestAgentsPageStates(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	const repo = "acme/app"
	page := func() string {
		t.Helper()
		code, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
		if code != http.StatusOK {
			t.Fatalf("agents page: %d", code)
		}
		return body
	}
	has := func(body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("page lacks %q", w)
			}
		}
	}
	lacks := func(body string, bad ...string) {
		t.Helper()
		for _, w := range bad {
			if strings.Contains(body, w) {
				t.Errorf("page has %q", w)
			}
		}
	}

	// Nothing yet: the header with its current tab, the empty states, no old page.
	b := page()
	has(b, `<a href="/r/acme/app/agents" aria-current="page">Agents</a>`, "Connect your first agent", "Nothing is connected yet.", "Add an agent", "Access keys",
		"No keys yet. Agents that sign in (Claude Code, Cursor, Codex) don't need one.", `value="laptop-1"`, "What is it for?", "Make the key")
	lacks(b, "A key leaked?", "Pausing agents needs write access", "New key", `href="#new-key"`)

	// Agents: a working one with Pause, a paused one with Resume.
	now := time.Now()
	for _, n := range []string{"octo/builder", "octo/paused"} {
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: n, Via: agents.ViaKey, FirstSeen: now, LastSeen: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.setAgentPause(repo, "octo/paused", "octo", true); err != nil {
		t.Fatal(err)
	}
	// Paused agents fill when their fold opens (#6055): ask for it open.
	_, b = getTeam(t, http.DefaultClient, site+"/r/acme/app/agents?open=paused-agents")
	has(b, `aria-label="Pause octo/builder"`, `aria-label="Resume octo/paused"`, `action="/r/acme/app/agents/pause"`, `action="/r/acme/app/agents/resume"`,
		"Waiting for work", ">Paused<")
	lacks(b, "None has asked for work yet", "Connect your first agent")

	// Making a key: the answer shows it once; a reload neither shows it nor makes another.
	req, _ := http.NewRequest(http.MethodPost, site+"/connect/tokens", strings.NewReader(url.Values{"repo": {repo}, "name": {"GitHub Actions launcher"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	made, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Request.URL.Path != "/r/acme/app/agents" || strings.Contains(resp.Request.URL.String(), agenttoken.Prefix) {
		t.Fatalf("the answer isn't the Agents page, or its address holds the key: %s", resp.Request.URL)
	}
	has(string(made), "Shown once: copy it now. It works on acme/app for 90 days.", agenttoken.Prefix, `aria-label="Copy the new key"`,
		"GitHub Actions launcher", `Cancel this key<span class="sr-only"> GitHub Actions launcher</span>`, "not used yet", "A key leaked?",
		"Cancel every key for acme/app? Agents using them stop until you make new ones.", `value="laptop-1"`)
	lacks(string(made), "No keys yet")
	for i := 0; i < 2; i++ {
		_, again := getTeam(t, c, site+"/r/acme/app/agents")
		lacks(again, agenttoken.Prefix, "Shown once")
		has(again, "GitHub Actions launcher", "Made ")
	}
	if n := len(app.Issued.Live(time.Now())); n != 1 {
		t.Fatalf("%d keys after a reload, want 1", n)
	}

	// Cancel this key asks first, with the key's name.
	has(page(), `<p>Cancel the key "GitHub Actions launcher"? GitHub Actions launcher stops getting tasks at once.`)
	nonce := app.Issued.Live(time.Now())[0].Nonce
	code, body := tokenForm(t, http.DefaultClient, site+"/connect/tokens/cancel", "", url.Values{"token": {nonce}})
	if code != http.StatusOK {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if n := len(app.Issued.Live(time.Now())); n != 0 {
		t.Fatalf("%d keys after cancelling the only one", n)
	}
	has(page(), "No keys yet.")
}

// Cancel every key here asks once more, then cancels only this repository's keys.
func TestAgentsPageCancelAll(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	for i := 0; i < 2; i++ {
		if code, _ := tokenForm(t, http.DefaultClient, site+"/connect/tokens", "", url.Values{"repo": {"acme/app"}, "name": {"k" + strconv.Itoa(i)}}); code != http.StatusOK {
			t.Fatalf("make: %d", code)
		}
	}
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	i := strings.Index(body, `action="/r/acme/app/agents/keys/cancel-all"`)
	if i < 0 || !strings.Contains(body[i:], "Cancel every key for acme/app? Agents using them stop until you make new ones.") ||
		!strings.Contains(body[:i], `<details class="ask-first">`) {
		t.Fatalf("Cancel every key here doesn't ask first:\n%s", body)
	}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/agents/keys/cancel-all", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(app.Issued.Live(time.Now())) != 0 {
		t.Fatalf("cancel all: %d, %d keys left", resp.StatusCode, len(app.Issued.Live(time.Now())))
	}
}

// People without write access see the agents and keys, with disabled
// buttons, the note, and no "New key" or key form.
func TestAgentsPageReadOnly(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	var out strings.Builder
	d := pageData{Repo: "acme/app", Tab: tabAgents, AgentsPage: &agentsPageView{Of: "builders"}, APIOn: true, TokensOn: true, KeyDefault: "laptop-1",
		AgentRows: []agentRow{{Name: "octo/builder", Status: "Working", Class: "ok", Detail: "working on #12"}},
		TokenList: []tokenRow{{Nonce: "n1", Repo: "acme/app", Name: "laptop-1", By: "octo", Made: time.Now(), Expires: time.Now().Add(time.Hour), CanCancel: false}}}
	for _, block := range []string{"yours", "add-steps", "keys"} {
		if err := app.pageTemplates("agents").ExecuteTemplate(&out, block, d); err != nil {
			t.Fatal(err)
		}
	}
	body := out.String()
	for _, want := range []string{"Pausing agents needs write access to the repository.", `aria-label="Pause octo/builder"`, " disabled>Pause<"} {
		if !strings.Contains(body, want) {
			t.Errorf("read-only page lacks %q", want)
		}
	}
	for _, bad := range []string{"New key", "Make the key", "What is it for?", "A key leaked?", "Cancel this key"} {
		if strings.Contains(body, bad) {
			t.Errorf("read-only page has %q", bad)
		}
	}
}

// Without MERGEPACE_TOKEN_KEY: the two shared-key notes, no New key.
func TestAgentsPageSharedKey(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	app.Tokens = nil
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	for _, want := range []string{"only agents that run commands can connect, using the server's shared key.", "This server uses one shared key for every repository, set by whoever runs it. Ask them for it."} {
		if !strings.Contains(body, want) {
			t.Errorf("shared-key page lacks %q", want)
		}
	}
	for _, bad := range []string{"New key", "Make the key"} {
		if strings.Contains(body, bad) {
			t.Errorf("shared-key page has %q", bad)
		}
	}
}

// Keys near their end or past it show on their agent as statuses.
func TestAgentKeyEndStatuses(t *testing.T) {
	t.Parallel()

	for left, want := range map[time.Duration]string{13*24*time.Hour + time.Hour: "Key ends in 14 days", 36 * time.Hour: "Key ends in 2 days", time.Hour: "Key ends in 1 day"} {
		if got := keyEndsText(left); got != want {
			t.Errorf("%v: %q, want %q", left, got, want)
		}
	}
	if statusRank("Key ends in 3 days") >= statusRank(statusQuiet) || statusRank(statusKeyEnded) != statusRank(statusKeyCancelled) {
		t.Error("key statuses don't sort before the others")
	}
	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC()
	add := func(name string, issued time.Time, d time.Duration) string {
		_, c, err := listed(t, app)(app.Tokens.MakeFor(agenttoken.Repo{Name: repo, Host: "github", ID: "1"}, "octo", 1, false, issued))
		if err != nil {
			t.Fatal(err)
		}
		c.Expires = issued.Add(d).Unix()
		if err := app.Issued.AddNamed(c, name, issued); err != nil {
			t.Fatal(err)
		}
		return c.Nonce
	}
	soon := add("soon", now.Add(-80*24*time.Hour), 90*24*time.Hour)
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/soon", Via: agents.ViaKey, KeyID: soon, FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	got, err := app.agentStatuses(repo, now)
	if err != nil || len(got) != 1 || got[0].Status != "Key ends in 10 days" {
		t.Fatalf("a key ending in 10 days: %+v %v", got, err)
	}
	got, _ = app.agentStatuses(repo, now.Add(11*24*time.Hour))
	if len(got) != 1 || got[0].Status != statusKeyEnded {
		t.Fatalf("a key that ended: %+v", got)
	}
}

// #3245: an agent whose key is gone gets no Pause (a new key is the way
// back), a launcher's row can be linked to, a paused agent's place is said,
// and the connector's "Tell your agent" line has Copy.
func TestAgentsPageRowsFollowUps(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	var out strings.Builder
	d := pageData{Repo: "acme/app", Tab: tabAgents, AgentsPage: &agentsPageView{Of: "builders"}, APIOn: true, TokensOn: true, CanWrite: true, ConnectorURL: "https://mp.example/mcp", Add: addAgentsData{Open: true},
		AgentRows: []agentRow{
			{Name: "octo/gone", Status: statusKeyCancelled, Class: "bad", Detail: "Its access key was cancelled"},
			{Name: "octo/ok", Status: "Working", Class: "ok", Detail: "working on #12"},
			{Name: "l-1a2b", IsLauncher: true, Status: "Connected", Class: "ok"},
		}}
	for _, block := range []string{"yours", "add-steps", "keys"} {
		if err := app.pageTemplates("agents").ExecuteTemplate(&out, block, d); err != nil {
			t.Fatal(err)
		}
	}
	body := out.String()
	for _, want := range []string{`aria-label="Pause octo/ok"`, "A paused agent finishes or gives back the task it has.",
		`id="tell-agent"`, `data-copy="tell-agent"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if !strings.Contains(body, `hx-get="/r/acme/app/panel/keys" hx-target="#panel" hx-swap="outerHTML">Make a new key</a>`) {
		t.Errorf("an agent with no key doesn't link to Access keys")
	}
	if strings.Contains(body, `aria-label="Pause octo/gone"`) {
		t.Errorf("an agent with no key still offers Pause")
	}
}
