package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

// #468: peek says whether the worker key's role has work; a start key's
// tier limits next_task; work/end ends a start key.
func TestWorkPeekTierAndEnd(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	now := app.Now()
	mk := func(role string) (string, agenttoken.Claims) {
		tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, role, "", 0, now)
		app.Issued.Add(c, now)
		return tok, c
	}
	builder, _ := mk("builder")
	reviewer, _ := mk("reviewer")
	peek := func(tok, tier string) map[string]any {
		st, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app","tier":"`+tier+`"}`)
		if st != http.StatusOK {
			t.Fatalf("peek: %d %v", st, out)
		}
		return out
	}
	if out := peek(builder, "standard"); out["work"] != false {
		t.Fatalf("quiet repository: %v", out)
	}
	h.set(func() {
		h.issues = []string{`{"number":7,"title":"Change logins","body":"Paths: internal/auth/login.go","html_url":"https://x/7"}`}
	})
	if out := peek(builder, "standard"); out["work"] != false {
		t.Fatalf("a strong task offered to a standard worker: %v", out)
	}
	if out := peek(builder, "strong"); out["work"] != true {
		t.Fatalf("a strong task not offered to a strong worker: %v", out)
	}
	// A standard start key's next_task doesn't hand out the strong task.
	_, out := post(t, srv.URL+"/api/v1/work/start-key", builder, `{"repo":"acme/app","tier":"standard"}`)
	sk := out["token"].(string)
	if st, out := post(t, srv.URL+"/api/v1/next", sk, `{"repo":"acme/app","agent":"w-1"}`); st != http.StatusOK || out["status"] == "assigned" {
		t.Fatalf("standard start key got the strong task: %d %v", st, out)
	}
	// Another worker key can't end it; its own can.
	post(t, srv.URL+"/api/v1/work/end", reviewer, `{"token":"`+sk+`"}`)
	if st, _ := post(t, srv.URL+"/api/v1/next", sk, `{"repo":"acme/app","agent":"w-1"}`); st != http.StatusOK {
		t.Fatalf("another worker ended the start key: %d", st)
	}
	post(t, srv.URL+"/api/v1/work/end", builder, `{"token":"`+sk+`"}`)
	if st, _ := post(t, srv.URL+"/api/v1/next", sk, `{"repo":"acme/app","agent":"w-1"}`); st != http.StatusUnauthorized {
		t.Fatalf("start key after work/end: %d", st)
	}
	// Reviewers: pull requests waiting for review.
	h.set(func() { h.pulls = []string{agentPull(1, "h1", -60*60*1e9)} })
	app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	if out := peek(reviewer, "standard"); out["work"] != true || len(out["prs"].([]any)) != 1 {
		t.Fatalf("reviewer peek: %v", out)
	}
	// A repository outside the key looks unknown.
	if st, _ := post(t, srv.URL+"/api/v1/work/peek", builder, `{"repo":"acme/other"}`); st != http.StatusNotFound {
		t.Fatalf("peek outside the key: %d", st)
	}
	// An access key can't peek.
	tok, c, _ := app.Tokens.Make("acme/app", "", now)
	app.Issued.Add(c, now)
	if st, _ := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app"}`); st != http.StatusForbidden {
		t.Fatalf("access key peeking: %d", st)
	}
}

// postNoFollow posts form v to path on site as a page form would, and
// answers the code, where it redirects and the body.
func postNoFollow(t *testing.T, c *http.Client, site, path string, v url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// #191: Allow on a held task is on the Work board, through the Allow
// handler, and comes back to the board; pressed on Today it still goes
// back to Today.
func TestWorkAllowFromTheBoard(t *testing.T) {
	t.Parallel()
	srv, app, c, book := heldSite(t, "write")
	app.AllowTask = book.allow
	q, err := app.Router.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	seedCards(app, liveData{Repo: "acme/app", Queue: q.Tasks})
	_, b := get(t, c, srv.URL+"/r/acme/app/tasks")
	at := strings.Index(b, `<form method="post" action="/r/acme/app/tasks/allow" class="ui-act"><input type="hidden" name="task" value="#50">`)
	if at < 0 || !strings.Contains(b[at:], `<input type="hidden" name="back" value="work">`) || !strings.Contains(b, "Waits for you to allow it") {
		t.Fatalf("no Allow on #50's card:\n%s", b)
	}
	code, loc, body := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#50"}, "back": {"work"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks" {
		t.Fatalf("allow from the board: %d %q\n%s", code, loc, body)
	}
	if w := waitsFor(t, app, "#50"); w == route.NeedsPersonWaits {
		t.Fatalf("#50 still held: %q", w)
	}
	if code, loc, _ := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#52"}}); code != http.StatusSeeOther || loc != "/r/acme/app" {
		t.Fatalf("allow from Today: %d %q", code, loc)
	}
	// Someone who may not allow sees no Allow on the board.
	srv2, app2, c2, _ := heldSite(t, "read")
	q2, _ := app2.Router.Queue(context.Background(), "acme/app")
	seedCards(app2, liveData{Repo: "acme/app", Queue: q2.Tasks})
	if _, b := get(t, c2, srv2.URL+"/r/acme/app/tasks"); strings.Contains(b, "tasks/allow") {
		t.Fatalf("Allow shown to a reader:\n%s", b)
	}
}

// #191: Hand out again on a task set aside is on the board, through its
// handler, and comes back to the board.
func TestWorkHandOutAgainFromTheBoard(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := roundsSite(t, "write")
	q, err := app.Router.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	seedCards(app, liveData{Repo: "acme/app", Queue: q.Tasks})
	_, b := get(t, c, srv.URL+"/r/acme/app/tasks")
	at := strings.Index(b, `<form method="post" action="/r/acme/app/tasks/hand-out-again" class="ui-act"><input type="hidden" name="task" value="#50">`)
	if at < 0 || !strings.Contains(b[at:], `name="back" value="work"`) || !strings.Contains(b, "Too many review rounds") {
		t.Fatalf("no Hand out again on #50's card:\n%s", b)
	}
	code, loc, body := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/hand-out-again", url.Values{"task": {"#50"}, "back": {"work"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks" {
		t.Fatalf("hand out again from the board: %d %q\n%s", code, loc, body)
	}
	if w := waitsFor(t, app, "#50"); w == route.ReviewRoundsWaits {
		t.Fatal("#50 still set aside")
	}
}
