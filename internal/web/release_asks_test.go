package web

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
)

// askHost records what Mergepace wrote for a push-only run.
type askHost struct {
	mu       sync.Mutex
	body     string
	comments []string
	labels   []string
	refuse   error
	at       time.Time // the issue's updated_at
}

func (h *askHost) CommentIssue(_ context.Context, _, _ string, n int, body string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refuse != nil {
		return h.refuse
	}
	h.comments = append(h.comments, body)
	return nil
}

func (h *askHost) AddIssueLabel(_ context.Context, _, _ string, _ int, label string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.labels = append(h.labels, label)
	return nil
}

func (h *askHost) IssueText(context.Context, string, string, int) (string, time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.body, h.at, nil
}

func (h *askHost) SetIssueBody(_ context.Context, _, _ string, _ int, body string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refuse != nil {
		return h.refuse
	}
	h.body, h.at = body, time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)
	return nil
}

// claimTask5 takes acme/app's task #5 as builder-1 and gives its claim ID.
func claimTask5(t *testing.T, url string) string {
	t.Helper()
	code, out := post(t, url+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	if code != http.StatusOK || out["status"] != "assigned" {
		t.Fatalf("next: %d %v", code, out)
	}
	return out["lease"].(map[string]any)["id"].(string)
}

// A push-only run's question and After: line (#6510): with
// handoff.open_pull_request on, Mergepace writes them on the task's issue
// as the run gives its claim back; off, or a write that fails, keeps the
// claim; a bad question or after is refused before anything is written.
func TestReleaseAsksMergepaceToWrite(t *testing.T) {
	t.Parallel()
	host := &askHost{body: "Do the thing.\nPaths: a.go\n"}
	var srvURL string
	var app *Server
	// Each scenario on a fresh server, so the task isn't held as just
	// given back.
	fresh := func() string {
		at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
		s, a := handoffOpenServer(t, &pullHost{t: t}, &triedHandoffs{}, true, &at)
		srvURL, app = s.URL, a
		app.RunAskHost = host
		return claimTask5(t, srvURL)
	}
	release := func(id, extra string) (int, map[string]any) {
		return post(t, srvURL+"/api/v1/release", "secret", `{"lease_id":"`+id+`"`+extra+`}`)
	}

	id := fresh()
	for _, bad := range []string{`,"question":"two\nlines"`, `,"after":"31"`, `,"question":"q","after":"#31"`, `,"question":"q","pushed_branch":"x"`} {
		if code, out := release(id, bad); code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %v", bad, code, out)
		}
	}
	if code, out := release(id, `,"question":"Should the page be public?"`); code != http.StatusOK || !strings.Contains(out["reason"].(string), "wrote it") {
		t.Fatalf("question: %d %v", code, out)
	}
	if len(host.comments) != 1 || !strings.HasPrefix(host.comments[0], "Question: `Should the page be public?`\n\n") || len(host.labels) != 1 || host.labels[0] == "" {
		t.Fatalf("comments %q labels %q", host.comments, host.labels)
	}

	id = fresh()
	if code, out := release(id, `,"after":"#5"`); code != http.StatusUnprocessableEntity {
		t.Fatalf("after itself: %d %v", code, out)
	}
	if code, out := release(id, `,"after":"#31"`); code != http.StatusOK {
		t.Fatalf("after: %d %v", code, out)
	}
	if !strings.HasSuffix(host.body, "\n\nAfter: #31\n") {
		t.Fatalf("body %q", host.body)
	}

	// A write that fails keeps the claim.
	id = fresh()
	host.refuse = context.DeadlineExceeded
	if code, _ := release(id, `,"question":"q?"`); code != http.StatusServiceUnavailable {
		t.Fatalf("failed write: %d", code)
	}
	if _, held, _ := app.Router.Leases.Lookup(id, app.Now()); !held {
		t.Fatal("the claim ended though the write failed")
	}
}

// Off, Mergepace writes nothing and the claim is kept.
func TestReleaseAsksNeedTheSetting(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	srv, app := handoffOpenServer(t, &pullHost{t: t, forbid: true}, &triedHandoffs{}, false, &at)
	host := &askHost{}
	app.RunAskHost = host
	id := claimTask5(t, srv.URL)
	if code, out := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`","question":"q?"}`); code != http.StatusUnprocessableEntity ||
		!strings.Contains(out["error"].(string), "handoff.open_pull_request") {
		t.Fatalf("%d %v", code, out)
	}
	if len(host.comments) != 0 {
		t.Fatalf("wrote %q", host.comments)
	}
	if _, held, _ := app.Router.Leases.Lookup(id, app.Now()); !held {
		t.Fatal("the claim ended")
	}
}

// A push-only run's fix for a broken main (#6510): from the branch named
// for its claim, Mergepace opens the fix's pull request before the claim
// ends; any other branch is refused and the claim kept.
func TestReleaseFixMainOpensItsPullRequest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	host := &pullHost{t: t}
	srv, app := handoffOpenServer(t, host, &triedHandoffs{}, true, &at)
	l, err := app.Router.Leases.Grant("acme/app", "builder-1", route.FixMainRef, nil, time.Hour, app.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := app.Router.FixBranch("acme/app", l.ID)
	if want == "" {
		t.Fatal("no branch named for the fix-main claim")
	}
	release := func(branch string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+l.ID+`","pushed_branch":"`+branch+`"}`)
	}
	if code, out := release("agent/some-other-branch"); code != http.StatusUnprocessableEntity || !strings.Contains(out["error"].(string), want) {
		t.Fatalf("other branch: %d %v", code, out)
	}
	if len(host.opened()) != 0 {
		t.Fatal("opened a pull request from another branch")
	}
	if code, out := release(want); code != http.StatusOK || out["pushed_branch"] != want {
		t.Fatalf("fix branch: %d %v", code, out)
	}
	got := host.opened()
	if len(got) != 1 || got[0]["head"] != want || got[0]["title"] != fixMainPullTitle {
		t.Fatalf("opened %+v", got)
	}
}

// A run's question and name render as code: no mention, link, image or
// reference goes out under the App's name.
func TestRunQuestionIsCode(t *testing.T) {
	got := runQuestion("ping @org/all [x](http://evil.test) ![i](http://evil.test/i.png) Fixes #9 `tick`", "needs-answer")
	if !strings.HasPrefix(got, "Question: `ping @org/all [x](http://evil.test) ![i](http://evil.test/i.png) Fixes #9 'tick'`\n\n") ||
		!strings.Contains(got, "**Next:** answer here, then remove the `needs-answer` label.") {
		t.Fatalf("comment %q", got)
	}
}

// Mergepace's After: line keeps an approved task approved (its own edit
// adds only that line, and the App's webhook for it holds nothing), but
// never approves a text that was held or never approved.
func TestAfterLineKeepsTheApproval(t *testing.T) {
	t.Parallel()
	old := "Do the thing.\nPaths: a.go\n"
	texts := &acceptTexts{rows: map[string]route.TaskText{"#5": {Approved: route.TextKey(old), ApprovedBy: "octo"}}}
	app := &Server{Router: &route.Router{TaskTexts: texts}, Now: time.Now, appLogin: func(context.Context) string { return "mp-app[bot]" }}
	host := &askHost{body: old}
	if err := app.addAfterLine(context.Background(), host, "acme/app", "acme", "app", 5, "#31"); err != nil {
		t.Fatal(err)
	}
	if got := texts.rows["#5"]; got.Approved != route.TextKey(host.body) || got.ApprovedBy != "octo" ||
		!got.ApprovedHostAt.Equal(time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("saved %+v", got)
	}
	ctx := context.Background()
	if !app.ownApprovedEdit(ctx, "acme/app", "MP-App[bot]", 5, host.body) {
		t.Fatal("the App's own approved edit would be held")
	}
	if app.ownApprovedEdit(ctx, "acme/app", "mallory", 5, host.body) || app.ownApprovedEdit(ctx, "acme/app", "mp-app[bot]", 5, host.body+"more") {
		t.Fatal("another login's edit, or another text, skips the hold")
	}
	// Held: the new text isn't approved.
	texts.rows["#5"] = route.TaskText{Approved: route.TextKey(old), Held: true}
	host.body = old
	if err := app.addAfterLine(ctx, host, "acme/app", "acme", "app", 5, "#31"); err != nil {
		t.Fatal(err)
	}
	if got := texts.rows["#5"]; got.Approved != route.TextKey(old) || !got.Held {
		t.Fatalf("a held text was approved: %+v", got)
	}
}
