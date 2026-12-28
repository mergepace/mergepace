package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/principles"
)

// testFilesSite is heldSite (octo signed in with permission perm) keeping
// its patterns in db, with **/*.spec.js waiting for an admin.
func testFilesSite(t *testing.T, perm string) (*Server, *memPatterns, func(path string, v url.Values) (int, string), func() string) {
	t.Helper()
	srv, app, c, _ := heldSite(t, perm)
	db := &memPatterns{rows: map[string]principles.Patterns{"acme/app": {
		Code: []string{"**/*.js"}, Tests: []string{"**/*.test.js"}, Waiting: []string{"**/*.spec.js"}}}}
	app.KeepPrinciplePatterns(db)
	press := func(path string, v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, path, v)
		return code, html.UnescapeString(body)
	}
	live := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	return app, db, press, live
}

func (m *memPatterns) row(repo string) principles.Patterns {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rows[repo]
}

// A new test pattern shows in Needs you as a "Looser:" item (#3677): an
// admin's Accept puts it in force, records who and when, and adds a
// looser SettingChanged event; once answered it is gone, and answering it
// again changes nothing.
func TestTestFilesAccept(t *testing.T) {
	t.Parallel()
	app, db, press, live := testFilesSite(t, "admin")
	body := live()
	if !strings.Contains(body, `<span class="path">**/*.spec.js</span>`) ||
		!strings.Contains(body, `action="/r/acme/app/test-files/accept"`) || !strings.Contains(body, `action="/r/acme/app/test-files/ignore"`) {
		t.Fatalf("Needs you doesn't show the waiting test files with Accept and Ignore:\n%s", body)
	}
	code, body := press("/r/acme/app/test-files/accept", url.Values{"test": {"**/*.spec.js"}})
	if code != http.StatusOK || strings.Contains(body, "Accept or ignore new test files") {
		t.Fatalf("accept = %d, want the item gone:\n%s", code, body)
	}
	p := db.row("acme/app")
	if !slices.Equal(p.Tests, []string{"**/*.test.js", "**/*.spec.js"}) || len(p.Waiting) != 0 ||
		len(p.Decided) != 1 || !p.Decided[0].Accepted || p.Decided[0].By != "octo" || p.Decided[0].At.IsZero() {
		t.Fatalf("saved %+v, want **/*.spec.js in force, accepted by octo", p)
	}
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 1 || evs[0].Agent != "octo" {
		t.Fatalf("events %+v, want one setting change by octo", evs)
	}
	if looser, text := events.ParseSettingChanged(evs[0].Detail); !looser || !strings.Contains(text, "**/*.spec.js") {
		t.Errorf("event %q looser %v, want a looser change naming the pattern", text, looser)
	}
	// Answered already (another admin, another copy): nothing changes.
	code, body = press("/r/acme/app/test-files/ignore", url.Values{"test": {"**/*.spec.js"}})
	if code != http.StatusOK || !strings.Contains(body, testFilesGone) {
		t.Fatalf("second answer = %d, want it refused as gone:\n%s", code, body)
	}
	if q := db.row("acme/app"); len(q.Decided) != 1 || !slices.Contains(q.Tests, "**/*.spec.js") {
		t.Errorf("second answer changed %+v", q)
	}
}

// Ignore keeps the waiting pattern out of force and isn't asked again, and
// adds no setting change (no decision changes).
func TestTestFilesIgnore(t *testing.T) {
	t.Parallel()
	app, db, press, live := testFilesSite(t, "admin")
	if code, body := press("/r/acme/app/test-files/ignore", url.Values{"test": {"**/*.spec.js"}}); code != http.StatusOK || strings.Contains(body, "Accept or ignore new test files") {
		t.Fatalf("ignore = %d:\n%s", code, body)
	}
	p := db.row("acme/app")
	if slices.Contains(p.Tests, "**/*.spec.js") || len(p.Waiting) != 0 || len(p.Decided) != 1 || p.Decided[0].Accepted || p.Decided[0].By != "octo" {
		t.Fatalf("saved %+v, want **/*.spec.js ignored by octo, not in force", p)
	}
	if evs := kindEvents(app, events.SettingChanged); len(evs) != 0 {
		t.Errorf("ignore added %+v", evs)
	}
	// Found again later: not asked about again.
	next, _ := p.Merge([]principles.Pair{{Code: "**/*.js", Test: "**/*.spec.js"}}, true)
	if len(next.Waiting) != 0 {
		t.Errorf("an ignored pattern waits again: %+v", next)
	}
	if body := live(); strings.Contains(body, "Accept or ignore new test files") {
		t.Errorf("Needs you still shows it:\n%s", body)
	}
}

// Only an admin may answer (fail closed): someone with write access sees
// the item without the buttons, and a press of theirs, or an agent's
// call, changes nothing. A database that can't be saved to changes
// nothing either, and says to try again.
func TestTestFilesRefused(t *testing.T) {
	t.Parallel()
	app, db, press, live := testFilesSite(t, "write")
	body := live()
	if !strings.Contains(body, "Accept or ignore new test files") || strings.Contains(body, "/test-files/accept") || !strings.Contains(body, "An admin can accept them.") {
		t.Fatalf("a writer's Needs you:\n%s", body)
	}
	if code, body := press("/r/acme/app/test-files/accept", url.Values{"test": {"**/*.spec.js"}}); code != http.StatusOK || !strings.Contains(body, testFilesRefused) {
		t.Fatalf("writer's accept = %d:\n%s", code, body)
	}
	if p := db.row("acme/app"); len(p.Decided) != 0 || slices.Contains(p.Tests, "**/*.spec.js") {
		t.Fatalf("a writer's press changed %+v", p)
	}
	req := httptest.NewRequest(http.MethodPost, "/r/acme/app/test-files/accept", strings.NewReader("test=**/*.spec.js"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer agent-key")
	req.SetPathValue("owner", "acme")
	req.SetPathValue("name", "app")
	w := httptest.NewRecorder()
	app.decideTestFiles(w, req)
	if w.Code < 400 || len(db.row("acme/app").Decided) != 0 {
		t.Fatalf("an agent's call = %d %q, want refused", w.Code, w.Body.String())
	}

	_, adb, apress, _ := testFilesSite(t, "admin")
	adb.setFail(true)
	if code, body := apress("/r/acme/app/test-files/accept", url.Values{"test": {"**/*.spec.js"}}); code != http.StatusOK || !strings.Contains(body, testFilesSaveProblem) {
		t.Fatalf("accept with the database away = %d:\n%s", code, body)
	}
	adb.setFail(false)
	if p := adb.row("acme/app"); len(p.Decided) != 0 || !slices.Equal(p.Waiting, []string{"**/*.spec.js"}) {
		t.Fatalf("accept with the database away changed %+v", p)
	}
}

// All repositories lists the waiting test files under Needs you, linking
// to Today's Needs you where Accept is.
func TestOrgListsWaitingTestFiles(t *testing.T) {
	t.Parallel()
	app, _, _, _ := testFilesSite(t, "write")
	waitsFor(t, app, "#50") // the queue is now cached
	_, needs, _ := app.orgSnapshotRow(context.Background(), "acme/app", orgRow{})
	for _, n := range needs {
		if n.Text == "acme/app: Looser: new test files found: **/*.spec.js. Accept to count them as tests." && n.Link == "/r/acme/app#waiting" {
			return
		}
	}
	t.Fatalf("no line for the waiting test files in %+v", needs)
}
