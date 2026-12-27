package web

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// GET /api/v1/status follows the same scope rules as /api/v1/leases.
func TestAPIStatusScope(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.APIToken = "shared"
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	held, _ := app.Router.Leases.Grant("acme/app", "a1", "#5", []string{"api/x.go"}, time.Hour, time.Now())

	// A key made for one repository: repo may be left out; another is refused.
	for _, q := range []string{"", "?repo=acme/app"} {
		code, body := call(t, "GET", srv.URL+"/api/v1/status"+q, tok, "")
		if code != http.StatusOK || !strings.Contains(body, `"repo": "acme/app"`) || strings.Contains(body, held.ID) {
			t.Fatalf("own repository %q: %d %s", q, code, body)
		}
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/status?repo=other/x", tok, ""); code != http.StatusForbidden {
		t.Fatalf("another repository: %d, want 403", code)
	}
	// The server-wide access key works on any repository, but must name it.
	if code, _ := call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app", "shared", ""); code != http.StatusOK {
		t.Fatalf("server-wide access key: %d", code)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/status", "shared", ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("server-wide access key without repo: %d, want 422", code)
	}
	// Not an owner/name, and not readable on the git host.
	if code, _ := call(t, "GET", srv.URL+"/api/v1/status?repo=nope", "shared", ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad name: %d, want 422", code)
	}
	if code, body := call(t, "GET", srv.URL+"/api/v1/status?repo=unknown/repo", "shared", ""); code != http.StatusBadGateway || !strings.Contains(body, "Check that Mergepace has access") {
		t.Fatalf("unknown repository: %d %s", code, body)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", code)
	}
}

// Any API call naming the claim's agent is news (#78): it moves LastSeen
// and the claim lasts the claim length from then. Only the token that made
// the claim counts.
func TestAPICallsAreNews(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	gh := fakeHost(t)
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: func() time.Time { return now }}
	app.Now = func() time.Time { return now }
	app.APIToken = "secret"
	srv := serveApp(t, app)

	start := now.Add(-40 * time.Minute)
	shared, _ := store.GrantBy("acme/app", "builder-1", "shared", "#9", []string{"x/**"}, time.Hour, start)
	keyed, _ := store.GrantBy("acme/app", "builder-1", "token:other", "#8", []string{"y/**"}, time.Hour, start)
	if code, body := call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app&agent=builder-1", "secret", ""); code != 200 {
		t.Fatalf("status: %d %s", code, body)
	}
	got, _ := store.Get(shared.ID, now)
	if !got.LastSeen.Equal(now) || got.Expires.Sub(got.LastSeen) != routerTTL(t, app.Router, "acme/app") {
		t.Fatalf("after status: %+v, want seen now and lasting the claim length", got)
	}
	if got, _ := store.Get(keyed.ID, now); !got.LastSeen.Equal(start) {
		t.Fatalf("another key's claim moved to %v", got.LastSeen)
	}
	// A name the key may not use (an owner before "/", with the shared
	// token that has none) isn't news, as the other entry points refuse it
	// (#969); the status is answered all the same.
	foreign, _ := store.GrantBy("acme/app", "someone/b1", "shared", "#6", []string{"w/**"}, time.Hour, start)
	if code, body := call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app&agent=someone/b1", "secret", ""); code != 200 {
		t.Fatalf("status naming another owner's agent: %d %s", code, body)
	}
	if got, _ := store.Get(foreign.ID, now); !got.LastSeen.Equal(start) {
		t.Fatalf("status naming another owner's agent moved its claim to %v", got.LastSeen)
	}

	// A POST naming the agent counts too (here next).
	store2, _ := lease.Open("")
	app.Router.Leases = store2
	other, _ := store2.GrantBy("acme/app", "builder-2", "shared", "#7", []string{"z/**"}, time.Hour, start)
	post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-2"}`)
	if got, _ := store2.Get(other.ID, now); !got.LastSeen.Equal(now) {
		t.Fatalf("after next: LastSeen %v, want now", got.LastSeen)
	}
}

// #1523 item 4: a claim made through the API is extended by a status call
// naming its agent (seenNews): seen at the status call, lasting the claim
// length from then.
func TestStatusNewsExtendsAPIClaim(t *testing.T) {
	t.Parallel()

	gh := fakeHost(t)
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	clock := time.Now()
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	app.Now = now
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: now}
	app.APIToken = "secret"
	srv := serveApp(t, app)

	code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-1","task":"fix-a","paths":["a.go"]}`)
	if code != http.StatusOK || out["status"] != "assigned" {
		t.Fatalf("claim: %d %v", code, out)
	}
	id := out["lease"].(map[string]any)["id"].(string)
	before, ok := store.Get(id, now())
	if !ok {
		t.Fatal("the claim isn't kept")
	}
	mu.Lock()
	clock = clock.Add(40 * time.Minute)
	mu.Unlock()
	if code, body := call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app&agent=builder-1", "secret", ""); code != http.StatusOK {
		t.Fatalf("status: %d %s", code, body)
	}
	got, _ := store.Get(id, now())
	if !got.LastSeen.Equal(now()) || !got.Expires.Equal(now().Add(routerTTL(t, app.Router, "acme/app"))) || !got.Expires.After(before.Expires) {
		t.Fatalf("after status: seen %v, expires %v; want seen %v and lasting the claim length from then (was %v)", got.LastSeen, got.Expires, now(), before.Expires)
	}
}

// For a replaced repository the task text is the default one, and so is
// the claim: the router reads its settings for the current ID too
// (routerConfig in cmd/mergepace), so the agent is told the defaults apply
// and the renew time of the claim actually made.
func TestAPIReplacedRepoRenewTextFollowsTheClaim(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	routeByRepoID(app)
	st := settings.From("acme/app", app.Settings.Base)
	st.ClaimMinutes, st.Instructions, st.Host, st.RepoID = 30, "Old text for {task}.", app.GitHub.Host(), "42"
	h.set("acme/app", "42") // saved by the repository that had the name before
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	def := app.Settings.Base.Leases.TTLMinutes
	if def == 30 {
		t.Fatal("the test needs a saved claim length other than the default")
	}
	h.set("acme/app", "43")
	code, out := post(t, srv.URL+"/api/v1/claim", "tok", `{"repo":"acme/app","agent":"b1","task":"#5","paths":["a.go"]}`)
	text, _ := out["instructions"].(string)
	if code != http.StatusOK || out["status"] != "assigned" {
		t.Fatalf("claim: %d %v", code, out)
	}
	if !strings.HasPrefix(text, replacedNote(settings.ErrReplaced)) || strings.Contains(text, "Old text") {
		t.Fatalf("replaced: %q; want the replaced note and the default task text", text)
	}
	if want := renewText(def); !strings.HasSuffix(text, want) {
		t.Fatalf("renew text %q; want the default claim actually made (%q)", text, want)
	}
	// A renewed claim: from its renewal, not its grant.
	now := time.Now()
	l := lease.Lease{Granted: now.Add(-time.Hour), Renewed: now, Expires: now.Add(30 * time.Minute)}
	if got := claimMinutes(l, 120); got != 30 {
		t.Fatalf("renewed claim: %d minutes, want 30", got)
	}
	if got := claimMinutes(lease.Lease{}, 120); got != 120 {
		t.Fatalf("no times: %d minutes, want the fallback", got)
	}
}

// renew_claim answers stop with the reason (#2752) when the claim ended a
// moment ago while its run worked (its task closed, its pull request
// merged, another session took it over) or its pull request was closed
// (the claim stays, marked): not renewed, and no GitHub call. An ordinary
// renewal is as before, and another key's ended claim still looks missing.
// release_claim on an ended claim says there's nothing to give back.
func TestRenewStops(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	leases := app.Router.Leases
	now := time.Now()
	grant := func(agent, holder, task string) lease.Lease {
		t.Helper()
		l, err := leases.GrantBy("acme/app", agent, holder, task, []string{task + "/**"}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	renew := func(id string) (int, map[string]any) {
		t.Helper()
		return post(t, srv.URL+"/api/v1/renew", "tok", `{"lease_id":"`+id+`"}`)
	}
	h.mu.Lock()
	before := h.total
	h.mu.Unlock()

	ordinary := grant("b0", "shared", "#1")
	if code, out := renew(ordinary.ID); code != http.StatusOK || out["renewed"] != true || out["stop"] != nil {
		t.Fatalf("ordinary renew: %d %v", code, out)
	}

	closed, merged, marked, old := grant("b1", "shared", "#2"), grant("b2", "shared", "feat/3"), grant("b3", "shared", "feat/4"), grant("builder-a-s-1111", "shared", "#5")
	if _, err := leases.ReleaseTaskAs("acme/app", "#2", "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.ReleaseTaskEnded("acme/app", "feat/3", "done", lease.EndPRMerged); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.MarkEnded("acme/app", "feat/4", lease.EndPRClosed); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.TakeOverBy([]string{old.ID}, "acme/app", "builder-a-s-2222", "shared", "#5", nil, time.Hour, 0, now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		l           lease.Lease
		stop, words string
	}{
		{closed, lease.EndTaskClosed, "Task #2 is closed or finished"},
		{merged, lease.EndPRMerged, "The pull request for feat/3 was merged"},
		{marked, lease.EndPRClosed, "The pull request for feat/4 was closed without merging"},
		{old, lease.EndTakenOver, "Another session took over #5"},
	} {
		code, out := renew(c.l.ID)
		if code != http.StatusOK || out["renewed"] != false || out["why"] != "stop" || out["stop"] != c.stop || out["task"] != c.l.Task ||
			!strings.Contains(fmt.Sprint(out["reason"]), c.words) || !strings.Contains(fmt.Sprint(out["reason"]), "release_claim") {
			t.Errorf("%s: %d %v, want stop %s", c.l.Task, code, out, c.stop)
		}
	}
	// The marked claim keeps its files but isn't renewed.
	if got, ok := leases.Get(marked.ID, now); !ok || !got.Expires.Equal(marked.Expires) {
		t.Errorf("the marked claim: %+v (ok %v), want it kept as it was", got, ok)
	}
	h.mu.Lock()
	if h.total != before {
		t.Errorf("renewing asked GitHub %d times, want none", h.total-before)
	}
	h.mu.Unlock()

	// Another key's ended claim looks missing, as before.
	theirs := grant("b6", "token:someone", "#6")
	if _, err := leases.ReleaseTaskAs("acme/app", "#6", "done"); err != nil {
		t.Fatal(err)
	}
	if code, out := renew(theirs.ID); code != http.StatusNotFound || out["stop"] != nil {
		t.Errorf("another key's ended claim: %d %v", code, out)
	}
	if code, _ := renew("nope"); code != http.StatusNotFound {
		t.Errorf("no such claim: %d", code)
	}
	// Giving back an ended claim: nothing to give back, and why.
	code, out := post(t, srv.URL+"/api/v1/release", "tok", `{"lease_id":"`+closed.ID+`"}`)
	if code != http.StatusOK || out["status"] != "released" || out["stop"] != lease.EndTaskClosed || !strings.Contains(fmt.Sprint(out["reason"]), "already ended") {
		t.Errorf("release of an ended claim: %d %v", code, out)
	}
	if code, _ := post(t, srv.URL+"/api/v1/release", "tok", `{"lease_id":"`+theirs.ID+`"}`); code != http.StatusNotFound {
		t.Errorf("release of another key's ended claim: %d", code)
	}
}
