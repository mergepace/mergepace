package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// setupSuggestSite is Setup with a connection that serves the improver role and
// a recording StartSetup hook that answers with *answer.
type setupSuggestSite struct {
	url    string
	app    *Server
	db     *startsDB
	c      *http.Client
	set    func(perm string)
	calls  *[]string
	answer *dispatch.SetupResult
}

func newSetupSuggestSite(t *testing.T, roles ...launcher.Role) setupSuggestSite {
	t.Helper()
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	srv, app, h, c := setupSite(t, f)
	db := newStartsDB()
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: roles}
	app.Launch.Store = db
	var calls []string
	ans := &dispatch.SetupResult{Status: dispatch.SetupStarted, StartID: "s-1"}
	app.StartSetup = func(_ context.Context, repo string) (dispatch.SetupResult, error) {
		calls = append(calls, repo)
		return *ans, nil
	}
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	return setupSuggestSite{url: srv.URL, app: app, db: db, c: c, set: set, calls: &calls, answer: ans}
}

func (s setupSuggestSite) post(t *testing.T) (int, http.Header, string) {
	t.Helper()
	return postHX(t, s.c, s.url, "/r/acme/app/setup-suggest", nil)
}

const suggestButtonPath = `action="/r/acme/app/setup-suggest"`

// The button shows to a person who may change settings, only when a
// connection can take the improver role and the dispatcher can start it.
func TestSetupSuggestButtonShows(t *testing.T) {
	t.Parallel()
	s := newSetupSuggestSite(t, launcher.RoleBuilder, launcher.RoleImprover)
	s.set("admin")
	if _, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, suggestLabel) || !strings.Contains(body, suggestButtonPath) {
		t.Fatalf("no button:\n%s", body)
	}
	s.set("read")
	if _, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup"); strings.Contains(body, suggestLabel) {
		t.Fatal("a person who can't change settings sees the button")
	}
	s.set("admin")
	s.app.StartSetup = nil
	if _, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup"); strings.Contains(body, suggestLabel) {
		t.Fatal("button without a dispatcher")
	}
}

func TestSetupSuggestNoButtonWithoutImproverConnection(t *testing.T) {
	t.Parallel()
	s := newSetupSuggestSite(t, launcher.RoleBuilder)
	s.set("admin")
	if _, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup"); strings.Contains(body, suggestLabel) || strings.Contains(body, suggestWorking) {
		t.Fatalf("button without an improver connection:\n%s", body)
	}
	l := s.db.saved["l-1"]
	l.Roles = []launcher.Role{launcher.RoleImprover}
	l.Broken = "stopped"
	s.db.saved["l-1"] = l
	if _, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup"); strings.Contains(body, suggestLabel) {
		t.Fatal("button with a broken connection")
	}
}

// While a setup run works (its start is open), Setup says so and has no
// button; once it ended, the button is back. Read from the saved starts.
func TestSetupSuggestWhileRunning(t *testing.T) {
	t.Parallel()
	s := newSetupSuggestSite(t, launcher.RoleImprover)
	s.set("admin")
	st := launcher.Start{ID: "s-00000000c1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleImprover, Rule: "setup", At: s.app.Now().Add(-time.Minute), Result: launcher.ResultSent}
	s.db.starts = append(s.db.starts, st)
	_, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, suggestWorking) || strings.Contains(body, suggestButtonPath) {
		t.Fatalf("while running:\n%s", body)
	}
	s.db.starts[0].Ended = s.app.Now()
	if _, body := get(t, s.c, s.url+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, suggestLabel) {
		t.Fatal("no button after the run ended")
	}
}

// A press starts one run and goes back to Setup; every refusal says what
// to do next and a refused person starts nothing (fail closed).
func TestSetupSuggestPress(t *testing.T) {
	t.Parallel()
	s := newSetupSuggestSite(t, launcher.RoleImprover)

	s.set("write")
	if code, _, body := s.post(t); code != http.StatusForbidden || !strings.Contains(body, "Only the admins of acme/app") || len(*s.calls) != 0 {
		t.Fatalf("write access: %d %q, calls %v", code, body, *s.calls)
	}
	s.set("read")
	if code, _, _ := s.post(t); code != http.StatusForbidden || len(*s.calls) != 0 {
		t.Fatalf("read access: %d, calls %v", code, *s.calls)
	}

	s.set("admin")
	if code, hd, body := s.post(t); code != http.StatusSeeOther || !strings.HasPrefix(hd.Get("Location"), "/settings?repo=acme/app&open=setup") || len(*s.calls) != 1 || *s.calls == nil {
		t.Fatalf("admin press: %d %q %q, calls %v", code, hd.Get("Location"), body, *s.calls)
	}

	next := s.app.Now().Add(3 * time.Hour)
	for _, c := range []struct {
		res  dispatch.SetupResult
		code int
		want string
	}{
		{dispatch.SetupResult{Status: dispatch.SetupBudget, Next: next}, http.StatusTooManyRequests, "The next start is allowed at"},
		{dispatch.SetupResult{Status: dispatch.SetupBudget}, http.StatusTooManyRequests, "used up"},
		{dispatch.SetupResult{Status: dispatch.SetupNoConnection}, http.StatusConflict, "improver role"},
		{dispatch.SetupResult{Status: dispatch.SetupPaused, Detail: "Starts are paused."}, http.StatusConflict, "Starts are paused."},
		{dispatch.SetupResult{Status: dispatch.SetupBusy}, http.StatusServiceUnavailable, "in a minute"},
		{dispatch.SetupResult{Status: dispatch.SetupNotStarted, Detail: "It didn't go."}, http.StatusBadGateway, "It didn't go."},
	} {
		*s.answer = c.res
		if code, _, body := s.post(t); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %q, want %d with %q", c.res.Status, code, body, c.code, c.want)
		}
	}
	// A working run is not an error: back to Setup, which says it works.
	*s.answer = dispatch.SetupResult{Status: dispatch.SetupIsWorking}
	if code, _, _ := s.post(t); code != http.StatusSeeOther {
		t.Fatalf("working: %d", code)
	}
}

// Keys can't press it: only a person on the pages.
func TestSetupSuggestRefusesKeys(t *testing.T) {
	t.Parallel()
	s := newSetupSuggestSite(t, launcher.RoleImprover)
	s.set("admin")
	req, _ := http.NewRequest(http.MethodPost, s.url+"/r/acme/app/setup-suggest", nil)
	req.Header.Set("Origin", s.url)
	req.Header.Set("Authorization", "Bearer x")
	resp, err := s.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || len(*s.calls) != 0 {
		t.Fatalf("a key pressed it: %d, calls %v", resp.StatusCode, *s.calls)
	}
}
