package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// soonServer serves h as the Team page's handler, wrapped in soon. The wait
// is over at once for the frame's own request (askedLate) or for a person's
// load (not askedLate); the other waits until the build ends.
func soonServer(t *testing.T, askedLate bool, h http.HandlerFunc) (*Server, *httptest.Server) {
	t.Helper()
	w := newWebTest(t)
	now := make(chan time.Time)
	close(now)
	w.App.rulesFlights.soons.late = func(asked bool) <-chan time.Time {
		if asked == askedLate {
			return now
		}
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /r/{owner}/{name}/team", w.App.soon(h))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return w.App, srv
}

// ask gets the page as the frame's own request does, or as a person (asked
// false), with cookie.
func askSoon(t *testing.T, srv *httptest.Server, cookie string, asked bool) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/team", nil)
	req.Header.Set("Cookie", cookie)
	if asked {
		req.Header.Set(soonHeader, "1")
	}
	c := noFollow()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b := make([]byte, 1<<20)
	n := 0
	for {
		k, err := resp.Body.Read(b[n:])
		n += k
		if err != nil {
			break
		}
	}
	return resp.StatusCode, string(b[:n])
}

// A page whose reads don't end shows its frame, with nothing but the
// address's own repository name; the frame's request then gets the page,
// built once. Someone else's request never gets it.
func TestSlowPageShowsItsFrame(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	var built atomic.Int32
	_, srv := soonServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		built.Add(1)
		<-release
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("the page for " + r.Header.Get("Cookie"))) //nolint:errcheck
	})
	code, frame := askSoon(t, srv, "me", false)
	t.Cleanup(free) // a failed check must not leave the build waiting
	if code != http.StatusOK || !strings.Contains(frame, `data-page-soon="/r/acme/app/team"`) || !strings.Contains(frame, "Reading…") || strings.Contains(frame, "the page for") {
		t.Fatalf("no frame: %d\n%s", code, frame)
	}
	if _, again := askSoon(t, srv, "me", false); !strings.Contains(again, "data-page-soon") {
		t.Fatalf("a reload got no frame:\n%s", again)
	}
	if _, other := askSoon(t, srv, "someone else", false); !strings.Contains(other, "data-page-soon") {
		t.Fatalf("another person got no frame:\n%s", other)
	}
	free()
	if code, page := askSoon(t, srv, "me", true); code != http.StatusTeapot || page != "the page for me" {
		t.Errorf("the frame's request got %d %q", code, page)
	}
	if code, page := askSoon(t, srv, "someone else", true); code != http.StatusTeapot || page != "the page for someone else" {
		t.Errorf("the other person's request got %d %q", code, page)
	}
	// Counted once both pages are there: a frame can answer before its
	// build has begun.
	if n := built.Load(); n != 2 {
		t.Errorf("%d builds for two people, one of whom reloaded; want 2", n)
	}
}

// While the build runs on, the frame's request answers "not yet" and the
// frame asks again; a page that panics says so instead of never ending.
func TestSlowPageStillBuildingAndBroken(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	app, srv := soonServer(t, true, func(http.ResponseWriter, *http.Request) { <-release; panic("broken") })
	if code, _ := askSoon(t, srv, "me", true); code != http.StatusAccepted {
		t.Errorf("still building: %d, want 202", code)
	}
	close(release)
	app.waitBackground()
	if code, body := askSoon(t, srv, "me", true); code != http.StatusInternalServerError || !strings.Contains(body, "Reload it") {
		t.Errorf("a broken page: %d %q", code, body)
	}
}

// Parts, posts and htmx requests are answered as before, never with a frame.
func TestSoonLeavesPartsAlone(t *testing.T) {
	t.Parallel()
	app, _ := soonServer(t, false, nil)
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/r/acme/app/team", nil),
		httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/r/acme/app/team", nil)
			r.Header.Set("HX-Request", "true")
			r.Pattern = "GET /r/{owner}/{name}/team"
			return r
		}(),
	} {
		w := httptest.NewRecorder()
		same := false
		app.soon(func(got http.ResponseWriter, _ *http.Request) { same = got == http.ResponseWriter(w) })(w, r)
		if !same {
			t.Errorf("%s %s went through a build", r.Method, r.URL)
		}
	}
}
