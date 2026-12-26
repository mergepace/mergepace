package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// blockReads holds every read of the fake GitHub until the test ends,
// except the check of who may press, so a test can tell an answer that
// waited for a read from one that didn't. It returns how many reads were held.
func blockReads(t *testing.T, app *Server) *atomic.Int32 {
	t.Helper()
	c, ok := app.Router.Src.(*github.Client)
	if !ok {
		t.Fatalf("router source is %T", app.Router.Src)
	}
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	held := &atomic.Int32{}
	hc := *c.HTTP
	base := hc.Transport
	hc.Transport = budgetRoundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/collaborators/") {
			return base.RoundTrip(r) // who may press stays answered
		}
		held.Add(1)
		select {
		case <-gate:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return base.RoundTrip(r)
	})
	c.HTTP = &hc
	return held
}

// seedCards keeps d as repo's cards, read just now.
func seedCards(app *Server, d liveData) {
	c := &app.live
	c.Mu.Lock()
	defer c.Mu.Unlock()
	sl := c.SlotLocked(d.Repo)
	sl.D, sl.Has, sl.At, sl.Used = d, true, time.Now(), time.Now()
}

// cardsOf is the cards kept for repo.
func cardsOf(app *Server, repo string) liveData {
	c := &app.live
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return c.SlotLocked(repo).D
}

// Allow answers with the cards changed while every read of GitHub is held
// (#4691): the task's row is gone from the answer and from the kept cards,
// the others stay, and the full read runs behind it.
func TestAllowAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, c, book := heldSite(t, "write")
	seedCards(app, liveData{Repo: "acme/app", Waiting: 1, Held: []heldRow{
		{Ref: "#50", Title: "CI tweak", Why: heldWhyFiles},
		{Ref: "#51", Title: "No paths", Why: heldWhyNoPaths},
	}})
	app.AllowTask = book.allow
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil { // the router's own snapshot, as after any visit
		t.Fatal(err)
	}
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#50"}})
	if code != http.StatusOK || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if strings.Contains(body, `name="task" value="#50"`) || !strings.Contains(body, `name="task" value="#51"`) {
		t.Fatalf("#50 still waiting, or #51 gone:\n%s", body)
	}
	if got := cardsOf(app, "acme/app"); len(got.Held) != 1 || got.Held[0].Ref != "#51" || got.Waiting != 1 {
		t.Fatalf("kept cards: %+v", got)
	}
	app.live.Mu.Lock()
	reads := app.live.Reads
	app.live.Mu.Unlock()
	if reads == 0 {
		t.Fatal("no read started behind the answer")
	}
}

// Hand it out again answers at once too: the set-aside row is gone while
// reads are held, and the next page of the cards agrees.
func TestHandOutAgainAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, c, _ := roundsSite(t, "write")
	why := "#50 had 3 review rounds (the last on #812), so it is set aside."
	items := []stuck.Item{{Kind: stuck.Held, Ref: "acme/app", Since: time.Now().Add(-time.Hour), Why: why}}
	seedCards(app, liveData{Repo: "acme/app", Waiting: 1, Stuck: stuckLines(changeLinks{}, "acme/app", items)})
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/tasks/hand-out-again", url.Values{"task": {"#50"}})
	if code != http.StatusOK || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if strings.Contains(body, `name="task" value="#50"`) {
		t.Fatalf("#50 still set aside in the answer:\n%s", body)
	}
	if got := cardsOf(app, "acme/app"); len(got.Stuck) != 0 || got.Waiting != 0 {
		t.Fatalf("kept cards: %+v", got)
	}
}

// Pause answers at once while every read of GitHub is held: the answer is
// the paused card.
func TestPauseAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/pause", url.Values{"until": {"1h"}})
	if code != http.StatusOK || strings.Contains(body, "error-card") {
		t.Fatalf("answer %d:\n%s", code, body)
	}
	if p := app.Settings.For("acme/app").Paused; p == nil {
		t.Fatal("not paused")
	}
	if !strings.Contains(body, "octo paused everything") && !strings.Contains(body, "Paused by octo") {
		t.Fatalf("the answer doesn't show the pause:\n%s", body)
	}
}

// Resume merging answers at once while every read of GitHub is held: it
// sends the page back to Today, and the stop is ended.
func TestResumeMergingAnswersAtOnce(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Since: time.Now().Add(-time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	app.readRepoID(context.Background(), "acme/app") // the ID is kept, as on a server that has run a while
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	_, h, body := postHX(t, c, srv.URL, "/r/acme/app/settings/merge", url.Values{"action": {"resume_merging"}, "from": {"today"}})
	if loc := h.Get("HX-Redirect"); !strings.HasPrefix(loc, "/r/acme/app?resumed=") {
		t.Fatalf("no redirect to Today: %q\n%s", loc, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MergeStop.On() {
		t.Fatalf("stop still on: %+v", st.MergeStop)
	}
}
