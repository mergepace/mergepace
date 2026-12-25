package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
)

// memAttached is a launcher store that keeps attached files in memory.
type memAttached struct {
	*fakeLaunchers
	mu    sync.Mutex
	saved map[string]attachments.Saved // repo + " " + task
	fail  bool
}

func newMemAttached(saved ...attachments.Saved) *memAttached {
	m := &memAttached{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, saved: map[string]attachments.Saved{}}
	for _, s := range saved {
		m.saved["acme/app "+s.Task] = s
	}
	return m
}

func (m *memAttached) SaveAttached(_ context.Context, repo string, s attachments.Saved) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("the database is down")
	}
	m.saved[repo+" "+s.Task] = s
	return nil
}

func (m *memAttached) Attached(_ context.Context, repo, task string) (attachments.Saved, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return attachments.Saved{}, false, errors.New("the database is down")
	}
	s, ok := m.saved[repo+" "+task]
	return s, ok, nil
}

func (m *memAttached) AttachedSince(_ context.Context, repo string, since time.Time) ([]attachments.Saved, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("the database is down")
	}
	var out []attachments.Saved
	for k, s := range m.saved {
		if strings.HasPrefix(k, repo+" ") && !s.At.Before(since) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (m *memAttached) get(task string) (attachments.Saved, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.saved["acme/app "+task]
	return s, ok
}

// attachedIssues serves issues #901 to #903 with files in their text, the
// rest as fakeHost; useAttachedIssues points app's router at it.
func useAttachedIssues(t *testing.T, app *Server) {
	t.Helper()
	var many strings.Builder
	for i := range 12 {
		fmt.Fprintf(&many, "![shot%c.png](https://github.com/user-attachments/assets/%d) ", 'a'+i, i)
	}
	issues, _ := json.Marshal([]map[string]any{
		{"number": 901, "title": "Login breaks", "html_url": "https://github.com/acme/app/issues/901", "author_association": "NONE", "user": map[string]any{"login": "otto"},
			"body": "Paths: web/login.go\n![login.png](https://github.com/user-attachments/assets/1) [spec.docx](https://github.com/user-attachments/files/2/spec.docx) https://example.com/x.png"},
		{"number": 902, "title": "Many", "html_url": "https://github.com/acme/app/issues/902", "author_association": "MEMBER", "body": "Paths: docs/a.md\n" + many.String()},
		{"number": 903, "title": "None", "html_url": "https://github.com/acme/app/issues/903", "author_association": "MEMBER", "body": "Paths: docs/b.md"},
	})
	rest := countingHost(t, nil)
	t.Cleanup(rest.Close)
	proxy := githubtest.Proxy(rest)
	routes := githubtest.Routes{
		"/repos/acme/app/issues":                       string(issues),
		"/repos/acme/app/issues/901/events":            `[{"event":"labeled","label":{"name":"agent-ready"},"actor":{"login":"mia"}}]`,
		"/repos/acme/app/collaborators/mia/permission": `{"permission":"write"}`,
	}
	for _, n := range []string{"901", "902", "903"} {
		routes["/repos/acme/app/issues/"+n] = `{"number":` + n + `,"state":"open","labels":[{"name":"agent-ready"}]}`
	}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := routes[r.URL.Path]; ok {
			routes.ServeHTTP(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	settleBackground(t, app)
	app.Router.Src = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.Router.TaskSources = nil
	app.Router.Invalidate("acme/app")
}

// next_task and claim_task tell the agent the names and types of a task's
// files, at most 10, inside the task's text (outside text), with "Mergepace
// can't show these yet", and save the facts for the task page and Stats.
func TestAPIHandoutTellsAttachedFiles(t *testing.T) {
	t.Parallel()
	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	useAttachedIssues(t, app)
	st := newMemAttached()
	app.Launch.Store = st

	code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-1","task":"#901","paths":["web/login.go"]}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("claim #901: %d %v", code, out)
	}
	tt, _ := out["task_text"].(string)
	line := "Attached files: login.png (picture), spec.docx (Word file). Mergepace can't show these yet"
	start, end := strings.Index(tt, "--- task text from github ---"), strings.Index(tt, "--- end of task text ---")
	if i := strings.Index(tt, line); i < 0 || i < start || i > end {
		t.Fatalf("task_text doesn't name the files inside the task's text: %q", tt)
	}
	if strings.Contains(tt, "x.png (") {
		t.Errorf("another link counts as a file: %q", tt)
	}
	if b, _ := json.Marshal(out["task"]); strings.Contains(string(b), "spec.docx") {
		t.Errorf("the files are told outside the task's text: %s", b)
	}
	if s, ok := st.get("#901"); !ok || s.Author != attachments.NotWriter || len(s.Files) != 2 || s.At.IsZero() {
		t.Errorf("saved %+v %v, want #901's two files from someone who can't write", s, ok)
	}

	// next_task, with many files: at most 10 names.
	code, out = post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-2"}`)
	if code != 200 || out["status"] != "assigned" || out["task"].(map[string]any)["ref"] != "#902" {
		t.Fatalf("next: %d %v", code, out)
	}
	tt, _ = out["task_text"].(string)
	if !strings.Contains(tt, "shotj.png (picture) and 2 more. Mergepace can't show these yet") || strings.Contains(tt, "shotk.png (") {
		t.Errorf("next's task_text, want 10 names and 2 more: %q", tt)
	}
	if s, ok := st.get("#902"); !ok || len(s.Files) != 12 || s.Author != attachments.Writer {
		t.Errorf("saved %+v %v, want all 12 files from a writer", s, ok)
	}

	// A task with no file says nothing about files, and is kept to count.
	_, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-3","task":"#903","paths":["docs/b.md"]}`)
	if tt, _ := out["task_text"].(string); tt == "" || strings.Contains(tt, "Attached files") {
		t.Errorf("a task with no file: %q", tt)
	}
	if s, ok := st.get("#903"); !ok || s.Count() != 0 {
		t.Errorf("a task with no file isn't kept: %+v %v", s, ok)
	}
	// A failed save doesn't stop the hand-out.
	st.mu.Lock()
	st.fail = true
	st.mu.Unlock()
	if code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-4","task":"fix-it","paths":["x/y.go"]}`); code != 200 || out["status"] != "assigned" {
		t.Errorf("claim with the database down: %d %v", code, out)
	}
}

// The same over MCP: next_task and claim_task name the files and save them.
func TestConnectorHandoutTellsAttachedFiles(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "write")
	useAttachedIssues(t, app)
	st := newMemAttached()
	app.Launch.Store = st
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tool := range app.mcpTools(httptest.NewRequest("POST", "/mcp", nil)) {
		tools[tool.Name] = tool
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(args)
		out, err := tools[name].Call(octo, b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		j, _ := json.Marshal(out)
		var m map[string]any
		json.Unmarshal(j, &m)
		return m
	}
	got := call("claim_task", map[string]any{"repo": "acme/app", "agent": "b1", "task": "#901", "paths": []any{"web/login.go"}})
	if tt, _ := got["task_text"].(string); got["status"] != "assigned" || !strings.Contains(tt, "Attached files: login.png (picture), spec.docx (Word file). Mergepace can't show these yet") {
		t.Fatalf("claim_task: %v", got)
	}
	got = call("next_task", map[string]any{"repo": "acme/app", "agent": "b2"})
	if tt, _ := got["task_text"].(string); got["status"] != "assigned" || !strings.Contains(tt, "and 2 more. Mergepace can't show these yet") {
		t.Fatalf("next_task: %v", got)
	}
	if _, ok := st.get("#901"); !ok {
		t.Error("claim_task saved nothing")
	}
	if _, ok := st.get("#902"); !ok {
		t.Error("next_task saved nothing")
	}
}

// Only a task whose source finds its files is kept, and a renewal isn't
// a new hand-out.
func TestSaveAttachedOnlyNewHandouts(t *testing.T) {
	t.Parallel()
	st := newMemAttached()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	res := route.Result{Status: route.Assigned, Task: &route.Task{Ref: "LIN-1"}, Lease: &lease.Lease{}}
	saveAttached(context.Background(), st, log, "acme/app", res, now)
	if _, ok := st.get("LIN-1"); ok {
		t.Error("kept a task whose source doesn't find files")
	}
	res.Task = &route.Task{Ref: "#4", AttachedBy: attachments.Writer}
	res.Lease = &lease.Lease{Renewed: now}
	saveAttached(context.Background(), st, log, "acme/app", res, now)
	if _, ok := st.get("#4"); ok {
		t.Error("kept a renewal")
	}
	res.Lease = &lease.Lease{}
	res.Status = route.Wait
	saveAttached(context.Background(), st, log, "acme/app", res, now)
	if _, ok := st.get("#4"); ok {
		t.Error("kept a wait")
	}
	res.Status = route.Assigned
	saveAttached(context.Background(), st, log, "acme/app", res, now)
	if s, ok := st.get("#4"); !ok || !s.At.Equal(now) {
		t.Errorf("a new hand-out: %+v %v", s, ok)
	}
}
