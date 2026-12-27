package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// pullSource is a route.Source that only lists open pull requests.
type pullSource struct {
	mu    sync.Mutex
	pulls []github.PullRequest
	err   error
}

// openPull is an open pull request listed with head sha, opened n minutes
// after a fixed time (so a higher n is newer).
func openPull(number int, sha string, n int) github.PullRequest {
	var p github.PullRequest
	p.Number, p.Title, p.State = number, "Change "+strconv.Itoa(number), "open"
	p.CreatedAt = time.Date(2026, 11, 1, 0, n, 0, 0, time.UTC)
	p.Head.SHA = sha
	return p
}

// rulesSite is mergeSite with the open pull requests listed by src and a
// clock the test moves; reads counts reads of pull request 42 itself.
func rulesSite(t *testing.T, src *pullSource) (*Server, *prHost, *testClock, *int, func(path string) string, func(v url.Values) string) {
	t.Helper()
	srv, app, h := mergeSite(t)
	now := &testClock{at: time.Now()}
	app.Now = now.Now
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: src, Leases: store, Config: app.Config, ConfigFor: byName(app.Settings), Now: time.Now}
	reads := 0
	h.onRead = func() { reads++ }
	c := noFollow()
	// Its own connections: another test's httptest server closing
	// http.DefaultTransport's idle ones never cuts a read here.
	c.Transport = srv.Client().Transport
	page := func(path string) string {
		t.Helper()
		code, body := get(t, c, srv.URL+path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d", path, code)
		}
		return section(t, body, "open-prs")
	}
	send := func(v url.Values) string {
		t.Helper()
		resp, body := sendMergeConfirmed(t, c, srv.URL, v)
		if resp.StatusCode != http.StatusOK && (v.Get("action") != "save" || resp.StatusCode != http.StatusSeeOther) {
			t.Fatalf("post: %d %s", resp.StatusCode, body)
		}
		return body
	}
	return app, h, now, &reads, page, send
}

// section is the page's <section id="id">.
func section(t *testing.T, body, id string) string {
	t.Helper()
	i := strings.Index(body, `<section class="card" id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no %s section:\n%s", id, body)
	}
	j := strings.Index(body[i:], "</section>")
	return body[i : i+j]
}

// prRow is the list's line for pull request n.
func prRow(t *testing.T, list string, n int) string {
	t.Helper()
	i := strings.Index(list, ">#"+strconv.Itoa(n)+"</a>")
	if i < 0 {
		t.Fatalf("no row for #%d:\n%s", n, list)
	}
	j := strings.Index(list[i:], "</li>")
	return list[i : i+j]
}

// With a problem in the rules shown, the list says only that, not why
// approvals aren't counted (#1099): saving wouldn't show those rows.
func TestRulesPageProblemHidesApprovalsHint(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	for _, problem := range []bool{false, true} {
		l := &rulesPRList{Rows: []rulesPR{{Number: 42, Title: "x", Unknown: true}}, Total: 1, Unread: 1, Resorted: true}
		if problem {
			l.uncheck()
		}
		var b strings.Builder
		if err := app.pageTemplates("rules").ExecuteTemplate(&b, "merge-form", pageData{Merge: &mergeForm{Repo: "acme/app", PRs: l}}); err != nil {
			t.Fatal(err)
		}
		hint := strings.Contains(b.String(), "Approvals count under the saved reviewer settings")
		if hint == problem || strings.Contains(b.String(), "have a problem") != problem {
			t.Errorf("problem %v: approvals hint shown %v\n%s", problem, hint, b.String())
		}
	}
}
