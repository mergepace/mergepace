package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/route"
)

// liveSite serves the repository page against a fake git host whose reads
// of the paths fail answers with 404 (fakeHost answers the rest), and
// counts the reads of the repository itself.
func liveSite(t *testing.T, fail map[string]bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	srv, reads, _ := liveSiteApp(t, fail)
	return srv, reads
}

// liveSiteApp is liveSite with its server too.
func liveSiteApp(t *testing.T, fail map[string]bool) (*httptest.Server, *atomic.Int32, *Server) {
	t.Helper()
	ok := fakeHost(t)
	t.Cleanup(ok.Close)
	repoReads := &atomic.Int32{}
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app" {
			repoReads.Add(1)
		}
		if fail[r.URL.Path] {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		r2, _ := http.NewRequest(r.Method, ok.URL+r.URL.RequestURI(), nil)
		resp, err := ok.Client().Do(r2)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(host.Close)
	client := &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	return srv, repoReads, app
}

// tryAgain is the page's "will try again" line, as the page writes it.
var tryAgain = html.EscapeString("Couldn't read this repository from GitHub just now. It will try again in a few seconds.")

func TestLiveKeepsTryingWhenAnotherReadIsRefused(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/repos/acme/app/issues", "/repos/acme/app/pulls"} {
		srv, repoReads := liveSite(t, map[string]bool{path: true})
		code, body := get(t, srv.Client(), srv.URL+"/r/acme/app/live")
		if code == 286 || strings.Contains(body, "can&#39;t read") {
			t.Errorf("%s refused: page stopped (%d): %s", path, code, body)
		}
		if !strings.Contains(body, tryAgain) {
			t.Errorf("%s refused: page doesn't say it will try again: %s", path, body)
		}
		if repoReads.Load() < 1 {
			t.Errorf("%s refused: the repository itself was never read", path)
		}
	}
}

func TestLiveStopsWhenTheRepositoryCantBeRead(t *testing.T) {
	t.Parallel()

	srv, _ := liveSite(t, map[string]bool{"/repos/acme/app": true})
	code, body := get(t, srv.Client(), srv.URL+"/r/acme/app/live")
	if code != 286 || !strings.Contains(body, "can&#39;t read acme/app") {
		t.Fatalf("got %d: %s", code, body)
	}
	if strings.Contains(body, tryAgain) {
		t.Fatalf("says it will try again after stopping: %s", body)
	}
}

func TestLiveWorksWhenEverythingReads(t *testing.T) {
	t.Parallel()

	srv, _ := liveSite(t, nil)
	code, body := get(t, srv.Client(), srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || strings.Contains(body, tryAgain) || strings.Contains(body, "can&#39;t read") {
		t.Fatalf("got %d: %s", code, body)
	}
}

// With the connector off, the OAuth server's metadata addresses say so
// (before any sign-in or password) instead of leading to the sign-in page.
func TestConnectorOffOnOAuthMetadata(t *testing.T) {
	t.Parallel()

	gh := fakeHost(t)
	defer gh.Close()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.UIToken = "pw" // pages need the password; these addresses must not
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	c := noFollow()
	for _, p := range []string{
		"/.well-known/oauth-authorization-server",
		"/.well-known/oauth-authorization-server/mcp",
		"/.well-known/openid-configuration",
		"/.well-known/openid-configuration/mcp",
	} {
		code, body := get(t, c, srv.URL+p)
		if code != http.StatusNotFound || strings.TrimSpace(body) != mcpOff {
			t.Errorf("%s: got %d %q, want 404 %q", p, code, body, mcpOff)
		}
	}
}

func TestUnreadableRepositoryShowsOnePage(t *testing.T) {
	t.Parallel()

	srv, _, app := liveSiteApp(t, map[string]bool{"/repos/acme/app": true})
	// The first load reads the repository in the background (#3373); the
	// pages after it show what that read found.
	get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	waitHostRead(app, "acme/app")
	for _, path := range []string{"", "/rules", "/team", "/report"} {
		code, body := get(t, srv.Client(), srv.URL+"/r/acme/app"+path)
		if code != http.StatusNotFound {
			t.Errorf("%q: got %d", path, code)
		}
		if n := strings.Count(body, "can't read acme/app"); n != 1 {
			t.Errorf("%q: the error shows %d times, want 1", path, n)
		}
		for _, bad := range []string{`aria-label="Repository"`, `id="live"`, `hx-get="/r/acme/app/live"`, `hx-get="/r/acme/app/report`} {
			if strings.Contains(body, bad) {
				t.Errorf("%q: page still has %s", path, bad)
			}
		}
		if !strings.Contains(body, "All repositories") || !strings.Contains(body, "wrong") {
			t.Errorf("%q: missing links or reasons: %s", path, body)
		}
	}
}

func TestSlowHostKeepsTabsWithOneBanner(t *testing.T) {
	t.Parallel()

	var down atomic.Bool
	ok := fakeHost(t)
	t.Cleanup(ok.Close)
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		r2, _ := http.NewRequest(r.Method, ok.URL+r.URL.RequestURI(), nil)
		resp, err := ok.Client().Do(r2)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(host.Close)
	client := &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	// The clock is read by background reads too: kept atomic.
	var now atomic.Int64
	now.Store(time.Date(2026, 11, 6, 14, 2, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	app.Now = clock
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: clock}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)

	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	if strings.Contains(body, "answering") {
		t.Fatalf("banner while GitHub answers: %s", body)
	}
	waitHostRead(app, "acme/app")
	down.Store(true)
	now.Add(int64(12 * time.Minute))
	// The load after the read kept goes stale starts the next read in the
	// background (#3373); the pages after it show what that read found.
	get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	waitHostRead(app, "acme/app")
	for _, path := range []string{"", "/rules", "/team"} {
		code, body := get(t, srv.Client(), srv.URL+"/r/acme/app"+path)
		if code != http.StatusOK {
			t.Errorf("%q: got %d", path, code)
		}
		if n := strings.Count(body, "GitHub isn&#39;t answering. Numbers are from "+
			`<time datetime="2026-11-06T14:02:00Z" data-time-only>14:02 UTC</time> (12 minutes ago).`); n != 1 {
			t.Errorf("%q: banner shows %d times: %s", path, n, body)
		}
		if !strings.Contains(body, `aria-label="Repository"`) {
			t.Errorf("%q: tabs are gone", path)
		}
	}
}

// When GitHub's API limit is used up, the page says so once, with the
// reset time and how old the numbers are; not "isn't answering", and not
// "Couldn't read this repository" on top of it. No read is made while the
// limit is in force (#572).
func TestRateLimitBanner(t *testing.T) {
	t.Parallel()

	var limited atomic.Bool
	var reads atomic.Int32
	// The clock is read by background reads too: kept atomic.
	var now atomic.Int64
	now.Store(time.Date(2026, 11, 6, 12, 41, 0, 0, time.UTC).UnixNano())
	reset := time.Date(2026, 11, 6, 13, 0, 0, 0, time.UTC)
	ok := fakeHost(t)
	t.Cleanup(ok.Close)
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if limited.Load() {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			return
		}
		r2, _ := http.NewRequest(r.Method, ok.URL+r.URL.RequestURI(), nil)
		resp, err := ok.Client().Do(r2)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(host.Close)
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	client := &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host), Now: clock, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RepoToken: func(context.Context, string, string) (string, error) { return "", nil }} // as the GitHub App
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Now = clock
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: clock}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)

	get(t, srv.Client(), srv.URL+"/r/acme/app/today") // a good read at 12:41
	// The page starts the read of the cards in the background: let it end
	// before the limit comes, or it ends after, stamped as fresh, without
	// having seen the limit.
	app.live.WG.Wait()
	waitHostRead(app, "acme/app") // the page's own read of the repository, in the background too
	limited.Store(true)
	now.Store(time.Date(2026, 11, 6, 12, 52, 0, 0, time.UTC).UnixNano())
	// The times show in the viewer's time zone (#1264).
	want := html.EscapeString("GitHub's API limit for this installation is used up until ") +
		`<time datetime="2026-11-06T13:00:00Z" data-time-only>13:00 UTC</time> (in 8 min). Numbers are from ` +
		`<time datetime="2026-11-06T12:41:00Z" data-time-only>12:41 UTC</time> (11 minutes ago) and update after the reset; agents keep the tasks they hold.` +
		` <a href="/docs/troubleshooting#limit-holds-work">What to do</a>`
	// The 11-minute-old cards come back at once, with a read running behind
	// them (#4692); once it is in, the cards say the limit.
	get(t, srv.Client(), srv.URL+"/r/acme/app/live")
	app.live.WG.Wait()
	_, live := get(t, srv.Client(), srv.URL+"/r/acme/app/live")
	if strings.Count(live, want) != 1 {
		t.Errorf("live part doesn't say the limit once: %s", live)
	}
	// The swaps elsewhere are the status line (#2928), which holds the
	// note, and Right now, which doesn't.
	if strings.Count(live, "hx-swap-oob") != 2 || !strings.Contains(live, `<div id="status-live" hx-swap-oob="true">`) || !strings.Contains(live, `<div id="right-now" class="today-now" hx-swap-oob="true">`) {
		t.Errorf("live part swaps something besides the status line: %s", live)
	}
	// The note is the Overview's only (#3182): the live part carries it
	// below the answer; the page head on every tab doesn't.
	for _, path := range []string{"", "/rules", "/team"} {
		code, body := get(t, srv.Client(), srv.URL+"/r/acme/app"+path)
		if code != http.StatusOK || path == "" && (strings.Count(body, want) > 1 || !strings.Contains(body, `hx-get="/r/acme/app/live"`)) {
			t.Errorf("%q (%d): the Overview doesn't load the note once, with its answer: %s", path, code, body)
		}
		if path != "" && strings.Contains(body, "API limit") {
			t.Errorf("%q: the API-limit note shows off the Overview: %s", path, body)
		}
		for _, bad := range []string{"answering", "Couldn&#39;t read this repository", "can&#39;t read"} {
			if strings.Contains(body, bad) || strings.Contains(live, bad) {
				t.Errorf("%q: says %q on top of the limit", path, bad)
			}
		}
	}
	before := reads.Load()
	for i := 0; i < 5; i++ {
		get(t, srv.Client(), srv.URL+"/r/acme/app/live")
		get(t, srv.Client(), srv.URL+"/r/acme/app/today")
	}
	if n := reads.Load() - before; n != 0 {
		t.Errorf("%d reads of GitHub while the limit is used up, want none", n)
	}
	// After the reset the banner goes and reads resume.
	limited.Store(false)
	now.Store(reset.Add(time.Minute).UnixNano())
	if _, body := get(t, srv.Client(), srv.URL+"/r/acme/app/today"); strings.Contains(body, "API limit") {
		t.Errorf("banner after the reset: %s", body)
	}
}

// The connector and the API answer a used-up limit with it and its reset
// time, never a server error, and can_merge with "not yet" (#572).
func TestLimitAnswers(t *testing.T) {
	t.Parallel()

	until := time.Now().Add(8*time.Minute + 30*time.Second)
	limit := &github.RateLimitError{Scope: "installation", Key: "acme", Until: until}
	wrapped := fmt.Errorf("deciding: %w", &route.HostError{Err: limit})
	want := "GitHub's API limit for this installation is used up until " + until.UTC().Format("15:04") + " UTC (in 9 min)."

	var ue *mcp.UserError
	if err := routeFail(wrapped); !errors.As(err, &ue) || !strings.HasPrefix(ue.Msg, want) {
		t.Errorf("connector: got %v", err)
	}
	if msg := mergeFail(wrapped); !strings.HasPrefix(msg, want) {
		t.Errorf("can_merge: got %q", msg)
	}
	rec := httptest.NewRecorder()
	routeErr(rec, wrapped)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("API: %d %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	// Any tool answers with the sentence, whatever error it came in.
	s := &Server{Now: time.Now}
	tools := []mcp.Tool{{Name: "x", Call: func(context.Context, json.RawMessage) (any, error) { return nil, wrapped }}}
	wrap := s.wrapLimits(tools)
	if _, err := wrap[0].Call(context.Background(), nil); !errors.As(err, &ue) || !strings.HasPrefix(ue.Msg, want) {
		t.Errorf("tool: got %v", err)
	}
}
