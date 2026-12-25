package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// postHX posts v to path as htmx does (HX-Request), from the site's own
// page: the answer's status, headers and body.
func postHX(t *testing.T, c *http.Client, site, path string, v url.Values) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// onlyRow fails unless body is one Agents row (and not the page).
func onlyRow(t *testing.T, code int, h http.Header, body string, want ...string) {
	t.Helper()
	if code != http.StatusOK || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("answer %d, Cache-Control %q:\n%s", code, h.Get("Cache-Control"), body)
	}
	if !strings.HasPrefix(body, `<div class="agent-slot"`) || strings.Count(body, `class="agent-row"`) != 1 || strings.Contains(body, "<h1") || strings.Contains(body, "<html") {
		t.Fatalf("not one row:\n%s", body)
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("row lacks %q:\n%s", w, body)
		}
	}
}

// #2979: Pause and Resume on an agent's row answer an htmx post with that
// row only, problems included; without script the post still redirects.
func TestAgentPauseRowHX(t *testing.T) {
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
	now := app.Now()
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: "octo/builder-a", Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	agent := url.Values{"agent": {"octo/builder-a"}}

	set("read")
	code, hd, body := postHX(t, c, srv.URL, "/r/acme/app/agents/pause", agent)
	onlyRow(t, code, hd, body, "Only people with write access to acme/app can pause or resume its agents.", `role="alert"`)
	if len(app.Settings.For("acme/app").PausedAgents) != 0 {
		t.Fatal("read access paused")
	}
	set("write")
	code, hd, body = postHX(t, c, srv.URL, "/r/acme/app/agents/pause", agent)
	onlyRow(t, code, hd, body, "Paused", `aria-label="Resume octo/builder-a"`)
	if strings.Contains(body, `role="alert"`) || len(app.Settings.For("acme/app").PausedAgents) != 1 {
		t.Fatalf("pause: %+v\n%s", app.Settings.For("acme/app").PausedAgents, body)
	}
	code, hd, body = postHX(t, c, srv.URL, "/r/acme/app/agents/resume", agent)
	onlyRow(t, code, hd, body, `aria-label="Pause octo/builder-a"`)
	if len(app.Settings.For("acme/app").PausedAgents) != 0 {
		t.Fatal("resume left the pause")
	}
	// Without script: post, then redirect, as before.
	if code, _ := postPage(t, c, srv.URL, "/r/acme/app/agents/pause", agent); code != http.StatusSeeOther {
		t.Fatalf("no script: %d", code)
	}
	// Another site's post gets no row.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/resume", strings.NewReader(agent.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("HX-Request", "true")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("another site: %v %v", resp, err)
	}
}

// #3149: resuming a paused older name of a launcher's runs folds it into
// the row of the current run, so the htmx answer is that row, which now
// lists it ("Also ran as").
func TestAgentResumeFoldedNameRowHX(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	const repo = "acme/app"
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l-a": {ID: "l-a", Repo: repo, Kind: "made", Role: launcher.RoleBuilder},
	}}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{"octo/builder-a": "l-a", "octo/builder-standard": "l-a"}}
	now := app.Now()
	for _, a := range []agents.Agent{
		{Name: "octo/builder-a", Via: agents.ViaStart, LastSeen: now.Add(-time.Minute)},
		{Name: "octo/builder-standard", Via: agents.ViaStart, LastSeen: now.Add(-3 * time.Hour)},
	} {
		a.FirstSeen = now.Add(-5 * time.Hour)
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.setAgentPause(repo, "octo/builder-standard", "octo", true); err != nil {
		t.Fatal(err)
	}
	code, hd, body := postHX(t, c, srv.URL, "/r/acme/app/agents/resume", url.Values{"agent": {"octo/builder-standard"}})
	onlyRow(t, code, hd, body, `aria-label="Pause octo/builder-a"`, "Also ran as: octo/builder-standard")
	if p := app.Settings.For(repo).AgentPaused("octo/builder-standard"); p != nil {
		t.Fatalf("resume left the pause: %+v", p)
	}
}

// #2979: a launcher row's Pause and Resume answer an htmx post with that
// row only; an admin's refusal is said in the row; without script the post
// redirects as before.
func TestAgentsLauncherRowHX(t *testing.T) {
	t.Parallel()
	site, _, _, browser, set := runsAsSite(t)
	const pause, resume = "/r/acme/app/agents/launcher-pause", "/r/acme/app/agents/launcher-resume"
	l3 := url.Values{"launcher": {"l-3"}}

	set("write")
	code, hd, body := postHX(t, browser, site.URL, pause, l3)
	onlyRow(t, code, hd, body, "Only the admins of acme/app can pause its connections.", `role="alert"`)
	set("admin")
	code, hd, body = postHX(t, browser, site.URL, pause, l3)
	onlyRow(t, code, hd, body, `aria-label="Resume l-3"`, `hx-post="/r/acme/app/agents/launcher-resume"`, launcherPausedNotice)
	code, hd, body = postHX(t, browser, site.URL, resume, l3)
	onlyRow(t, code, hd, body, `aria-label="Pause l-3"`, launcherResumedNotice)
	if code, _ := postPage(t, browser, site.URL, pause, l3); code != http.StatusSeeOther {
		t.Fatalf("no script: %d", code)
	}
}

// statsTrap is a stats store that counts reads of the Report's days; any
// other read panics (nothing is behind it).
type statsTrap struct {
	UsageStore
	StatsStore
	reads atomic.Int32
}

func (s *statsTrap) StatsDays(context.Context, []string, time.Time, time.Time) ([]store.StatsDay, error) {
	s.reads.Add(1)
	return nil, nil
}

// #844: Pause and Resume answer with the agent's row alone: no read of the
// Report's numbers, so the press isn't slow. The row stays where it is,
// saying Paused with Resume, and Resume puts it back the same way.
func TestAgentPauseRowReadsOnlyRow(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	trap := &statsTrap{UsageStore: app.Usage}
	app.Usage = trap
	now := app.Now()
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: "octo/builder-a", Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	agent := url.Values{"agent": {"octo/builder-a"}}
	code, hd, body := postHX(t, c, srv.URL, "/r/acme/app/agents/pause", agent)
	onlyRow(t, code, hd, body, "Paused", `aria-label="Resume octo/builder-a"`)
	code, hd, body = postHX(t, c, srv.URL, "/r/acme/app/agents/resume", agent)
	onlyRow(t, code, hd, body, `aria-label="Pause octo/builder-a"`)
	if n := trap.reads.Load(); n != 0 {
		t.Fatalf("the answer read the Report's numbers %d times", n)
	}
}
