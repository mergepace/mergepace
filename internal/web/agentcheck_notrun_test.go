package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// notRunMem is agentChecksMem that can mark a check "not run here" as the
// database does (store.DB.MarkAgentCheckNotRun).
type notRunMem struct{ *agentChecksMem }

func (m notRunMem) MarkAgentCheckNotRun(_ context.Context, repo string, pr int, head, name, by, reason string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	rows := m.rows[agentChecksKey(repo, pr, head)]
	for i, c := range rows {
		if c.Name != name {
			continue
		}
		if c.Skipped {
			return store.ErrAgentCheckSkipped
		}
		rows[i].NotRun = &store.NotRunMark{By: by, At: at, Reason: reason, WasPassed: c.Passed}
		rows[i].Passed, rows[i].Skipped = false, true
		return nil
	}
	return store.ErrNoAgentCheck
}

// markNotRun posts "Mark as not run here" as the Rules page's form does,
// with bearer as a token when set, and answers the status and body.
func markNotRun(t *testing.T, c *http.Client, site, bearer string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/rules/agent-checks/not-run", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// openPRsSection is the Rules page's "What this means for your open pull
// requests".
func openPRsSection(t *testing.T, page string) string {
	t.Helper()
	return sectionWithID(t, page, "open-prs")
}

// sectionWithID is page from the element with id up to the end of its
// </section>.
func sectionWithID(t *testing.T, page, id string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="`+id+`"`)
	sec, _, closed := strings.Cut(rest, "</section>")
	if !ok || !closed {
		t.Fatalf("no section %q:\n%s", id, page)
	}
	return `id="` + id + `"` + sec
}

// #6308: someone who may change the setup marks an agent's failed check
// "not run here" from the Rules page's row: only on the latest commit,
// only with a reason, never as passed. The check then counts as an
// agent's own skipped does (once CI passes), and the audit line shows on
// the row and in can_merge. A person who may not change the setup sees no
// button and is refused, as is a token.
func TestMarkAgentCheckNotRunFromRules(t *testing.T) {
	t.Parallel()
	srv, app, h, browser := signedInMergeSite(t)
	mem := notRunMem{&agentChecksMem{}}
	app.AgentChecks = mem
	useRules(t, app, mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}, AgentChecks: true})
	if err := mem.ReportAgentChecks(context.Background(), "acme/app", 42, "abc123", "octo/builder-a",
		[]store.AgentCheck{{Name: "vet", Passed: true}, {Name: "tests", Summary: "docker: not found"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	tests := func() store.AgentCheck {
		t.Helper()
		got, _ := mem.AgentChecks(context.Background(), "acme/app", 42, "abc123")
		for _, c := range got {
			if c.Name == "tests" {
				return c
			}
		}
		t.Fatal("tests is gone")
		return store.AgentCheck{}
	}
	unchanged := func(what string) {
		t.Helper()
		if c := tests(); c.Skipped || c.NotRun != nil {
			t.Fatalf("%s changed the check: %+v", what, c)
		}
	}
	setPerm := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	form := func(head, reason string) url.Values {
		return url.Values{"pr": {"42"}, "head": {head}, "check": {"tests"}, "reason": {reason}}
	}
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false {
		t.Fatalf("a failed check let it merge: %v", out)
	}

	// Write access isn't enough: no button, and a post is refused.
	setPerm("write")
	app.forgetMerge("acme/app")
	settleBackground(t, app) // the page's reads of the last view finish first
	_, page := get(t, browser, srv.URL+"/r/acme/app/rules")
	if sec := openPRsSection(t, page); !strings.Contains(sec, "<code>tests</code>: failed") || strings.Contains(sec, "Mark as not run here") {
		t.Fatalf("someone who may not change the setup:\n%s", sec)
	}
	if code, _ := markNotRun(t, browser, srv.URL, "", form("abc123", "no Docker")); code != http.StatusForbidden {
		t.Fatalf("write access marked: %d", code)
	}
	unchanged("write access")

	setPerm("admin")
	if code, _ := markNotRun(t, browser, srv.URL, "tok", form("abc123", "no Docker")); code != http.StatusForbidden {
		t.Fatalf("a token marked: %d", code)
	}
	unchanged("a token")
	// On the pull request's own page, while the check holds it: an admin can
	// mark it. Others only read it.
	onPage := func() string {
		t.Helper()
		app.forgetMerge("acme/app")
		canMerge(t, srv.URL, 42)
		return html.UnescapeString(sectionWithID(t, pageOK(t, browser, srv.URL+"/r/acme/app/pr/42"), "agent-checks"))
	}
	get(t, browser, srv.URL+"/r/acme/app/agents") // the answer about access is kept
	if sec := onPage(); !strings.Contains(sec, "tests:</span> failed") || !strings.Contains(sec, "Mark as not run here") {
		t.Fatalf("an admin can't mark the check on its page:\n%s", sec)
	}
	setPerm("write")
	get(t, browser, srv.URL+"/r/acme/app/agents")
	if sec := onPage(); strings.Contains(sec, "Mark as not run here") {
		t.Fatalf("somebody who may not change the setup is offered it:\n%s", sec)
	}
	setPerm("admin")
	app.forgetMerge("acme/app")
	settleBackground(t, app)
	_, page = get(t, browser, srv.URL+"/r/acme/app/rules")
	sec := openPRsSection(t, page)
	if strings.Count(sec, "<summary>Mark as not run here</summary>") != 2 || !strings.Contains(sec, `name="head" value="abc123"`) {
		t.Fatalf("an admin sees no button on each check:\n%s", sec)
	}
	for _, c := range []struct {
		name string
		v    url.Values
		want int
	}{
		{"no reason", form("abc123", "  "), http.StatusUnprocessableEntity},
		{"reason on two lines", form("abc123", "no\nDocker"), http.StatusUnprocessableEntity},
		{"an older commit", form("0dd0dd", "no Docker"), http.StatusConflict},
		{"no such check", url.Values{"pr": {"42"}, "head": {"abc123"}, "check": {"lint"}, "reason": {"x"}}, http.StatusConflict},
	} {
		if code, body := markNotRun(t, browser, srv.URL, "", c.v); code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.want)
		}
		unchanged(c.name)
	}

	// Marked, with a "passed" sent along: never passed, only not run here.
	v := form("abc123", "no Docker in the builder's session")
	v.Set("result", "passed")
	if code, body := markNotRun(t, browser, srv.URL, "", v); code != http.StatusSeeOther {
		t.Fatalf("mark: %d %s", code, body)
	}
	if c := tests(); c.Passed || !c.Skipped || c.NotRun == nil || c.NotRun.By != "octo" || c.NotRun.Reason != "no Docker in the builder's session" || c.Summary != "docker: not found" {
		t.Fatalf("marked: %+v %+v", c, c.NotRun)
	}
	const audit = "failed → not run here by octo: no Docker in the builder&#39;s session"
	_, out := canMerge(t, srv.URL, 42)
	if out["allowed"] != true || !strings.Contains(str(out["why"]), "`tests` (marked by `octo`) not run here") {
		t.Fatalf("not run here with CI green: %v", out)
	}
	found := false
	for _, c := range out["agent_checks"].([]any) {
		if m, _ := c.(map[string]any); m["name"] == "tests" {
			found = true
			if m["result"] != "skipped" || m["note"] != "failed → not run here by octo: no Docker in the builder's session" {
				t.Errorf("can_merge's tests: %v", m)
			}
		}
	}
	if !found {
		t.Fatalf("agent_checks: %v", out["agent_checks"])
	}
	// The mark queued a check and the can_merge call above read the pull
	// request: let both finish and drop the answer they left, as before
	// each earlier view, so the page is built from the saved mark.
	settleBackground(t, app)
	app.forgetMerge("acme/app")
	settleBackground(t, app)
	_, page = get(t, browser, srv.URL+"/r/acme/app/rules")
	if sec := openPRsSection(t, page); !strings.Contains(sec, audit) || strings.Count(sec, "<summary>Mark as not run here</summary>") != 1 {
		t.Fatalf("the row after the mark:\n%s", sec)
	}
	// Marking it again changes nothing.
	if code, _ := markNotRun(t, browser, srv.URL, "", form("abc123", "again")); code != http.StatusConflict || tests().NotRun.Reason != "no Docker in the builder's session" {
		t.Fatalf("marked twice: %d %+v", code, tests().NotRun)
	}

	// Like an agent's own skipped, it waits for CI on the same commit.
	h.mu.Lock()
	h.ci = "failure"
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false {
		t.Fatalf("not run here with CI red: %v", out)
	}
	// A new push: the next commit's checks are its own, the mark isn't
	// carried (the latest commit's are read only, store.AgentChecks).
	if got, _ := mem.AgentChecks(context.Background(), "acme/app", 42, "def456"); len(got) != 0 {
		t.Fatalf("a new commit has checks: %v", got)
	}
	// With script, marking answers with the checks alone, in their place.
	v = form("abc123", "ran elsewhere")
	v.Set("check", "vet")
	resp, b := hxBodyPost(t, browser, srv.URL, "/r/acme/app/rules/agent-checks/not-run", "agent-checks", v)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(b), `<section class="mp-section" id="agent-checks"`) ||
		!strings.Contains(b, "passed → not run here by octo: ran elsewhere") || strings.Contains(b, "Mark as not run here") {
		t.Fatalf("marked in place: %d\n%s", resp.StatusCode, b)
	}
}

// #6308: the audit line says what the agent reported and who marked it;
// "someone" when nobody signed in (sign-in off), and none when nobody
// marked it.
func TestNotRunNote(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		check store.AgentCheck
		want  string
	}{
		{store.AgentCheck{Name: "tests"}, ""},
		{store.AgentCheck{Name: "tests", Skipped: true, NotRun: &store.NotRunMark{By: "octo", Reason: "no Docker"}}, "failed → not run here by octo: no Docker"},
		{store.AgentCheck{Name: "tests", Skipped: true, NotRun: &store.NotRunMark{WasPassed: true, Reason: "ran elsewhere"}}, "passed → not run here by someone: ran elsewhere"},
	} {
		if got := notRunNote(c.check); got != c.want {
			t.Errorf("%+v: %q, want %q", c.check, got, c.want)
		}
	}
}
