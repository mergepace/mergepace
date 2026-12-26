package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// readsStarted is how many reads of the cards were started (the full read
// behind an answer).
func readsStarted(app *Server) int {
	app.live.Mu.Lock()
	defer app.live.Mu.Unlock()
	return app.live.Reads
}

// Accepting an agent answers at once while every read of GitHub is held:
// the agent's Accept row is gone, and the full read runs behind the answer.
func TestAcceptAgentAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: "builder-x"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	seedCards(app, liveData{Repo: "acme/app"})
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/agents/accept", url.Values{"agent": {"builder-x"}})
	if code != http.StatusOK || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if strings.Contains(body, `name="agent" value="builder-x"`) || strings.Contains(body, "not accepted yet</span>") {
		t.Fatalf("Accept still offered:\n%s", body)
	}
	if readsStarted(app) == 0 {
		t.Fatal("no read started behind the answer")
	}
}

// "CI is fixed" answers at once: the ci_not_started row is gone from the
// answer and from the kept cards, the other rows stay.
func TestCIFixedAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	items := []stuck.Item{
		{Kind: stuck.CINotStarted, Since: time.Now().Add(-time.Hour), Why: "CI has not started on 2 runs in a row."},
		{Kind: stuck.MergeConflict, Ref: "PR #7", Since: time.Now().Add(-time.Hour), Why: "PR #7 conflicts with main."},
	}
	seedCards(app, liveData{Repo: "acme/app", Waiting: 2, Stuck: stuckLines(changeLinks{}, "acme/app", items)})
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/ci-fixed", nil)
	if code != http.StatusOK || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if strings.Contains(body, "CI has not started") || !strings.Contains(body, "PR #7 conflicts with main.") {
		t.Fatalf("CI row still there, or the other row gone:\n%s", body)
	}
	if got := cardsOf(app, "acme/app"); len(got.Stuck) != 1 || got.Stuck[0].Kind != stuck.MergeConflict || got.Waiting != 1 {
		t.Fatalf("kept cards: %+v", got)
	}
	if readsStarted(app) == 0 {
		t.Fatal("no read started behind the answer")
	}
}

// Removing the question label drops that task's settled row and no other.
// The press itself reads the issue's comments and writes the label, so the
// change is checked on the cards it makes.
func TestLabelRemovedCards(t *testing.T) {
	t.Parallel()

	items := []stuck.Item{
		{Kind: stuck.QuestionSettled, Ref: "#12", Why: "No open question left on #12."},
		{Kind: stuck.QuestionSettled, Ref: "#13", Why: "No open question left on #13."},
		{Kind: stuck.NeedsAnswer, Ref: "#12", Why: "asked"},
	}
	d := liveData{Repo: "acme/app", Waiting: 3, Stuck: stuckLines(changeLinks{}, "acme/app", items)}
	labelRemovedCards("#12")(&d)
	if len(d.Stuck) != 2 || d.Stuck[0].Ref != "#13" || d.Stuck[1].Kind != stuck.NeedsAnswer || d.Waiting != 2 {
		t.Fatalf("cards: %+v", d)
	}
}

// Use these answers at once: the suggestion is gone from the answer's
// cards and from the kept ones, the other tasks keep theirs.
func TestUseTheseAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, c, book := suggestSite(t, "write", true)
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil { // the router's own snapshot, as after any visit
		t.Fatal(err)
	}
	q := []route.Queued{{Task: route.Task{Ref: "#55", Title: "Fix the page"}}, {Task: route.Task{Ref: "#58", Title: "Other"}}}
	files := []string{"web/page.go", "web/page_test.go"}
	seedCards(app, liveData{Repo: "acme/app", Queue: q, Suggested: [][]string{files, {"x.go"}}})
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app"+useFilesPath, url.Values{"task": {"#55"}, "file": files})
	if code != http.StatusOK || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if strings.Contains(body, `name="task" value="#55"`) {
		t.Fatalf("#55 still offers Use these:\n%s", body)
	}
	if got := cardsOf(app, "acme/app"); got.Suggested[0] != nil || len(got.Suggested[1]) != 1 {
		t.Fatalf("kept suggestions: %v", got.Suggested)
	}
	if got := book.saved(); got["#55"] != "web/page.go, web/page_test.go by octo" {
		t.Fatalf("saved %v", got)
	}
	if readsStarted(app) == 0 {
		t.Fatal("no read started behind the answer")
	}
}

// Accepting a waiting test pattern answers at once: the Needs you item is
// gone from the answer while every read is held, and the pattern is saved.
func TestAcceptTestFilesAnswersAtOnce(t *testing.T) {
	t.Parallel()

	app, db, press, _ := testFilesSite(t, "admin")
	seedCards(app, liveData{Repo: "acme/app"})
	blockReads(t, app)
	code, body := press("/r/acme/app/test-files/accept", url.Values{"test": {"**/*.spec.js"}})
	if code != http.StatusOK || strings.Contains(body, "New test files found") || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if p := db.row("acme/app"); len(p.Waiting) != 0 || len(p.Tests) != 2 {
		t.Fatalf("saved %+v", p)
	}
	if readsStarted(app) == 0 {
		t.Fatal("no read started behind the answer")
	}
}
