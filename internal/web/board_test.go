package web

import (
	"context"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

func TestClosingRefs(t *testing.T) {
	t.Parallel()

	got := closingRefs("Fixes #5, closes: #7 and resolved #5.\nSee #9; acme/app#4; fixes acme/app#3")
	if want := []string{"#5", "#7"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func boardServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	gh := fakeHost(t)
	t.Cleanup(gh.Close)
	return boardServerOn(t, gh)
}

// boardServerOn is boardServer with its git host at gh.
func boardServerOn(t *testing.T, gh *httptest.Server) (*Server, *httptest.Server) {
	t.Helper()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	return app, srv
}

func TestMergedPullRequestReleasesClaims(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	app.Router.Leases.Grant("acme/app", "a1", "#5", []string{"web/**"}, time.Hour, now)
	app.Router.Leases.Grant("acme/app", "a2", "claude/feature", []string{"api/**"}, time.Hour, now)
	app.Router.Leases.Grant("acme/app", "a3", "#8", []string{"docs/"}, time.Hour, now)

	at := `"` + now.UTC().Format(time.RFC3339) + `"`
	// Not merged, from a fork, or merged into another branch: nothing is released.
	for name, body := range map[string]string{
		"unmerged":   `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"closed_at":` + at + `,"body":"Fixes #5","merged":false,"base":{"ref":"main"},"head":{"ref":"claude/feature","repo":{"full_name":"acme/app"}}}}`,
		"fork":       `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"closed_at":` + at + `,"body":"Fixes #8","merged":true,"base":{"ref":"release"},"head":{"ref":"claude/feature","repo":{"full_name":"someone/app"}}}}`,
		"title only": `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"closed_at":` + at + `,"title":"Fixes #8","body":"","merged":true,"base":{"ref":"main"},"head":{"ref":"other","repo":null}}}`,
	} {
		deliver(t, srv.URL, "pull_request", body, sign("s3cret", body))
		if n := len(app.Router.Leases.AllActive(now)); n != 3 {
			t.Fatalf("%s pull request released claims: %d left, want 3", name, n)
		}
	}

	body := `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"closed_at":` + at + `,"title":"Settings screen","body":"Fixes #5","merged":true,"base":{"ref":"main"},"head":{"ref":"claude/feature","repo":{"full_name":"Acme/App"}}}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	// Only the head branch's claim: the issues it closes come as their own events.
	left := app.Router.Leases.AllActive(now)
	if len(left) != 2 || left[0].Task == "claude/feature" || left[1].Task == "claude/feature" {
		t.Fatalf("leases left: %+v, want #5 and #8", left)
	}
	for _, n := range []string{"5", "8"} {
		body = `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":` + n + `,"updated_at":` + at + `}}`
		deliver(t, srv.URL, "issues", body, sign("s3cret", body))
	}
	if left := app.Router.Leases.AllActive(now); len(left) != 0 {
		t.Fatalf("leases left after the issue closed: %+v", left)
	}
	// An opened pull request releases nothing.
	app.Router.Leases.Grant("acme/app", "a1", "#5", nil, time.Hour, now)
	body = `{"action":"opened","repository":{"full_name":"acme/app"},"pull_request":{"number":13,"title":"x","body":"Fixes #5","head":{"ref":"b"}}}`
	deliver(t, srv.URL, "pull_request", body, sign("s3cret", body))
	if len(app.Router.Leases.AllActive(now)) != 1 {
		t.Fatal("an opened pull request released a claim")
	}
}

func TestRepoPage(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	c := noFollow()
	code, body := get(t, c, srv.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, `hx-get="/r/acme/app/live"`) {
		t.Fatalf("page: %d\n%s", code, body)
	}
	if code, body := get(t, c, srv.URL+"/r/acme/app/live"); code != http.StatusOK || !strings.Contains(body, "No agent is working here") ||
		!strings.Contains(body, `href="/r/acme/app/agents"`) {
		t.Fatalf("nobody working: %d\n%s", code, body)
	}
	app.Router.Next(context.Background(), "acme/app", "builder-1")
	app.forgetLive()
	code, body = get(t, c, srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || !strings.Contains(body, "builder-1") || !strings.Contains(body, "https://github.com/acme/app/issues/") {
		t.Fatalf("with a claim: %d %s", code, body)
	}
	jobs := func() int { app.mu.Lock(); defer app.mu.Unlock(); return len(app.jobs) }
	history := func(site string) int {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/report/part?days=3", nil)
		req.Header.Set("HX-Request", "true")
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// A plain link (or another site) never starts reading.
	get(t, c, srv.URL+"/r/acme/app/report/part?days=3")
	history("cross-site")
	if n := jobs(); n != 0 {
		t.Fatalf("%d replays started from a link or another site, want 0", n)
	}
	// The page starts one, once, even when loaded several times at once.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); history("same-origin") }()
	}
	wg.Wait()
	history("")
	if n := jobs(); n != 1 {
		t.Fatalf("%d replays started, want 1", n)
	}
	// /open takes a name or a GitHub link.
	for in, want := range map[string]int{"acme/app": http.StatusSeeOther, "https://github.com/acme/app.git": http.StatusSeeOther, "not a repo": http.StatusUnprocessableEntity} {
		resp, _ := c.Get(srv.URL + "/open?repo=" + url.QueryEscape(in))
		resp.Body.Close()
		if resp.StatusCode != want || (want == http.StatusSeeOther && resp.Header.Get("Location") != "/r/acme/app") {
			t.Errorf("/open %q: %d %s", in, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// Old addresses lead here.
	for from, to := range map[string]string{"/board?repo=acme/app": "/r/acme/app", "/board": "/", "/agents": "/", "/agents?repo=acme/app": "/r/acme/app/agents"} {
		resp, _ := c.Get(srv.URL + from)
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != to {
			t.Errorf("%s: %d %s, want %s", from, resp.StatusCode, resp.Header.Get("Location"), to)
		}
	}
	if code, _ := get(t, c, srv.URL+"/r/acme/app%20x/today"); code != http.StatusNotFound {
		t.Fatalf("bad name: %d", code)
	}
}
