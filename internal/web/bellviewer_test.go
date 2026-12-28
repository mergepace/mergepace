package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// #5856: the bell counts the items only this viewer sees (the finished
// token-key rotation, GitHub calls running low), so it shows the same
// number as Today › Needs you.
func TestViewerItems(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 12, 5, 17, 0, 0, 0, time.UTC)
	now := reset.Add(-20 * time.Minute)
	use := github.HourUse{Calls: map[string]int{"page": 3600}, Limit: 5000, Remaining: 1400, Reset: reset}
	r := httptest.NewRequest("GET", "/", nil)
	repos := []string{"acme/app", "acme/web"}
	ctx := context.Background()

	s := &Server{Router: &route.Router{Src: useSource{use: use}}, Now: func() time.Time { return now }}
	if n := needslist.New(viewerItems(ctx, s, r, repos)).Count(); n != 1 {
		t.Fatalf("calls low on one installation: %d, want 1 (the same text counts once)", n)
	}
	s.RotationLeft = func() string { return "MERGEPACE_TOKEN_KEY_OLD" }
	if n := needslist.New(viewerItems(ctx, s, r, repos)).Count(); n != 2 {
		t.Fatalf("with a finished rotation: %d, want 2", n)
	}
	s.RotationLeft = func() string { return "" }
	s.Router = &route.Router{Src: useSource{use: github.HourUse{Limit: 5000, Remaining: 4000, Reset: reset}}}
	if n := needslist.New(viewerItems(ctx, s, r, repos)).Count(); n != 0 {
		t.Fatalf("nothing to show: %d, want 0", n)
	}
}

// limitSite is a signed-in admin of acme/app while GitHub calls run low, on
// a clock the test moves.
func limitSite(t *testing.T) (*httptest.Server, *Server, *http.Client, *atomic.Int64) {
	t.Helper()
	srv, app, c, _ := notifySite(t)
	withMyRepos(t, app)
	permSwitch(t, app, "admin")
	at := &atomic.Int64{}
	at.Store(time.Now().UnixNano())
	app.Now = func() time.Time { return time.Unix(0, at.Load()) }
	app.Router.Src = useSource{Source: app.Router.Src, use: github.HourUse{Limit: 5000, Remaining: 1000, Reset: time.Now().Add(50 * time.Minute)}}
	app.firstLabels.noteDone("acme/app")
	return srv, app, c, at
}

// The last answer about who is an admin decides GitHub calls running low
// until a newer one comes: Today, the pill and the page that lists
// everything agree after the few minutes a kept answer is fresh, with no
// call to the code host and nothing in the log.
func TestLimitItemOutlivesTheFreshAnswer(t *testing.T) {
	t.Parallel()
	srv, app, c, at := limitSite(t)
	get(t, c, srv.URL+"/r/acme/app/live")
	settleBackground(t, app)
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	if !strings.Contains(today, "See what uses the GitHub calls: they run low") {
		t.Fatalf("Today doesn't show the item:\n%s", between(today, `id="waiting-title"`, `<div id="junction"`))
	}
	settleBackground(t, app)
	at.Add(int64(permTTL + time.Minute))
	app.needLinesStale("acme/app")

	var calls atomic.Int64
	var log bytes.Buffer
	base, was := app.GitHub.HTTP.Transport, app.Log
	app.GitHub.HTTP.Transport, app.Log = countingTransport{base, &calls}, slog.New(slog.NewTextHandler(&log, nil))
	list := needsList(context.Background(), app, asSignedIn(t, srv, c), []string{"acme/app"}, nil)
	app.GitHub.HTTP.Transport, app.Log = base, was
	if n := calls.Load(); n != 0 || strings.Contains(log.String(), "access check") {
		t.Errorf("counting made %d calls to the code host and logged %q", n, log.String())
	}
	_, page := get(t, c, srv.URL+"/needs")
	_, today = get(t, c, srv.URL+"/r/acme/app/today")
	for where, body := range map[string]string{"the page": between(page, `id="notes-title"`, `id="email-me"`), "Today": today} {
		if !strings.Contains(body, "See what uses the GitHub calls: they run low") {
			t.Errorf("%s leaves the item out", where)
		}
	}
	if n := list.Count(); n == 0 || pillOf(t, page) != n || firstNumber(notesHeading, page) != n || pillOf(t, today) != n {
		t.Errorf("the list has %d; the page's pill says %d and its heading %d, Today's pill %d", n, pillOf(t, page), firstNumber(notesHeading, page), pillOf(t, today))
	}
}

// Someone Mergepace has no answer about isn't told, and a newer answer that
// they aren't an admin ends it.
func TestLimitItemNeedsAnAdminAnswer(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := limitSite(t)
	r := asSignedIn(t, srv, c)
	count := func() int { return len(viewerItems(withKeptHost(context.Background()), app, r, []string{"acme/app"})) }
	if n := count(); n != 0 {
		t.Errorf("with no answer yet: %d items, want none", n)
	}
	put := func(perm string) {
		app.permMu.Lock()
		app.permsCache().Put(permKey("octo", 1, "acme/app", false), permEntry{perm: perm, at: app.Now().Add(-2 * permTTL), repo: "acme/app"})
		app.permMu.Unlock()
	}
	for perm, want := range map[string]int{"admin": 1, "write": 0, "none": 0} {
		if put(perm); count() != want {
			t.Errorf("last known as %q: %d items, want %d", perm, count(), want)
		}
	}
}
