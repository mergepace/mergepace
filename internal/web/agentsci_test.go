package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// #1477 item 6: "Make the file" keeps what an Add link asked for (role
// and tier), and the waiting line names the roles of the saved offer, not
// those of the form being viewed.
func TestCIStepKeepsAddLinkAndSavedRoles(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm, h.octo = "admin", "admin"
	h.mu.Unlock()
	forgetPerms(app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.PublicURL = "https://mp.example.com"
	app.RepoFiles = &mapFiles{head: "h1", files: map[string]string{}}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	db := &offerLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, offers: map[string]store.CIOffer{}}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Store, app.Launch.Sealer = db, sealer

	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&role=reviewer&tier=strong&tier=nope")
	for _, w := range []string{`<input type="hidden" name="role" value="reviewer">`, `<input type="hidden" name="tier" value="strong">`} {
		if !strings.Contains(b, w) {
			t.Errorf("the Make the file form lacks %q", w)
		}
	}
	if strings.Contains(b, `name="tier" value="nope"`) {
		t.Error("an unknown tier was kept")
	}
	// Without an Add link, nothing extra.
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci"); strings.Contains(b, `type="hidden" name="role"`) {
		t.Error("a role kept without an Add link")
	}

	// A saved offer for reviewers only; the form being viewed would add
	// both roles.
	db.put(store.CIOffer{Repo: "acme/app", Workflow: "mergepace-launcher.yml", FileSHA: "x", Roles: []string{"reviewer"},
		Tiers: []string{"standard"}, Created: app.Now().UTC()})
	_, b = getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
	if !strings.Contains(b, "Mergepace adds the connection for you (reviewer).") {
		t.Errorf("the waiting line doesn't name the saved offer's roles:\n%s", b[strings.Index(b, "ci-steps"):])
	}
}

// #2337: the CI step's settings line edits .mergepace.yml on the code
// host's address.
func TestCIStepEditLinkOnEnterprise(t *testing.T) {
	t.Parallel()

	// The configured host answers nothing, so only its address counts.
	ghe := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(ghe.Close)
	s := &Server{Log: slog.New(slog.DiscardHandler), Now: time.Now, PublicURL: "https://mp.example.com",
		App:       ghapp.New(1, mcpAppKey(t), ghe.URL+"/api/v3"),
		RepoFiles: &mapFiles{head: "h1", files: map[string]string{".mergepace.yml": "merge:\n  preset: careful\n"}}}
	a := &addAgentsData{}
	s.ciFile(context.Background(), "acme/app", url.Values{"change": {"start-event"}, "why": {"retry"}}, a)
	if a.CI == nil || a.CI.LineLink != ghe.URL+"/acme/app/edit/main/.mergepace.yml" {
		t.Fatalf("settings line: %+v", a.CI)
	}
}

// ciWorkflowsHost is a code host whose installation has the permissions
// given (#3025), and the settings page where more are accepted.
func ciWorkflowsHost(t *testing.T, perms string) *Server {
	t.Helper()
	ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/app":
			w.Write([]byte(`{"permissions":{"actions":"write","workflows":"write"}}`))
		case "/api/v3/repos/acme/app/installation":
			w.Write([]byte(`{"id":7,"permissions":` + perms + `,"html_url":"https://ghe.example.com/settings/installations/7"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ghe.Close)
	return &Server{Log: slog.New(slog.DiscardHandler), Now: time.Now, PublicURL: "https://mp.example.com",
		App:       ghapp.New(1, mcpAppKey(t), ghe.URL+"/api/v3"),
		Setup:     &fakeSetup{ok: true, checked: setupChecked},
		RepoFiles: &mapFiles{head: "h1", files: map[string]string{}}}
}

// #3025: with the Workflows permission the file's button opens a pull
// request with the workflow file, and pressed again the one already open;
// the default branch is never written.
func TestCIWorkflowFileOpensThePullRequest(t *testing.T) {
	t.Parallel()

	s := ciWorkflowsHost(t, `{"actions":"write","workflows":"write"}`)
	f := newFakeChanges(map[string]string{})
	s.ChangeHost = f
	a := &addAgentsData{Agents: []agentChoice{{"claude", "Claude Code"}}}
	s.ciFile(context.Background(), "acme/app", url.Values{"ci_agent": {"claude"}}, a)
	v := a.CI
	if !v.CanPR || v.PRNote != "" || v.File == "" {
		t.Fatalf("view: %+v", v)
	}
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		s.ciFileOpened(w, httptest.NewRequest(http.MethodPost, "/", nil), "acme/app", url.Values{}, v)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "https://github.com/acme/app/pull/41" {
			t.Fatalf("press %d: %d %q", i, w.Code, w.Header().Get("Location"))
		}
	}
	if got := f.file("mergepace/ci-workflow", workflowPath); got != v.File {
		t.Fatalf("the pull request's file:\n%s", got)
	}
	if f.file("main", workflowPath) != "" {
		t.Error("the default branch was written")
	}
}

// Without the permission: the pre-filled editor link stays, with the one
// line saying how to have Mergepace open it instead.
func TestCIWorkflowFileWithoutPermissionKeepsTheLink(t *testing.T) {
	t.Parallel()

	s := ciWorkflowsHost(t, `{"actions":"write"}`)
	f := newFakeChanges(map[string]string{})
	s.ChangeHost = f
	a := &addAgentsData{Agents: []agentChoice{{"claude", "Claude Code"}}}
	s.ciFile(context.Background(), "acme/app", url.Values{"ci_agent": {"claude"}}, a)
	v := a.CI
	if v.CanPR || v.PRNote != "To open it for you, accept the Workflows permission." ||
		v.PRLink.Href != "https://ghe.example.com/settings/installations/7" || !strings.Contains(v.FileLink, "/acme/app/new/main") {
		t.Fatalf("view: %+v", v)
	}
	w := httptest.NewRecorder()
	s.ciFileOpened(w, httptest.NewRequest(http.MethodPost, "/", nil), "acme/app", url.Values{}, v)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != v.FileLink || len(f.written()) != 0 {
		t.Fatalf("press: %d %q, wrote %v", w.Code, w.Header().Get("Location"), f.written())
	}
}

// #1623: a later file's pull request is its own change, so it never
// replaces the first file's open pull request; the first keeps its name.
func TestCIWorkflowChangePerFile(t *testing.T) {
	t.Parallel()
	first, second := ciWorkflowChange("a\n", "mergepace-launcher.yml"), ciWorkflowChange("b\n", "mergepace-launcher-2.yml")
	if first.Name != "ci-workflow" || first.Files[0].Path != ".github/workflows/mergepace-launcher.yml" {
		t.Errorf("first change %q %q", first.Name, first.Files[0].Path)
	}
	if second.Name != "ci-workflow-2" || second.Files[0].Path != ".github/workflows/mergepace-launcher-2.yml" || !strings.Contains(second.Body, "mergepace-launcher-2.yml") {
		t.Errorf("second change %q %q", second.Name, second.Files[0].Path)
	}
}
