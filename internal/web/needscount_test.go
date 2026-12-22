package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/stuck"
)

var pillCount = regexp.MustCompile(`id="bell"[^>]*>(\d+) needs? you<`)

// pillOf is the number on a page's "N need you" pill, 0 when it is hidden.
func pillOf(t *testing.T, page string) int {
	t.Helper()
	m := pillCount.FindStringSubmatch(page)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// stuckNeedsSite is a signed-in person with two repositories, one of which, acme/app,
// has stuck work and one "Looser:" change: what only Today used to count.
func stuckNeedsSite(t *testing.T, stuckItems int) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	srv, app, c, st := notifySite(t)
	app.mu.Lock()
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "acme/web"}, nil }
	app.mu.Unlock()
	if _, err := st.AddItems(context.Background(), []notify.Item{{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser,
		Text: "Looser: change 1", Key: "settings_looser:acme/app:s:1", At: time.Now().Add(-time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	app.firstLabels.noteDone("acme/app") // past the first run, so / is All repositories
	get(t, c, srv.URL+"/r/acme/app/live")
	seedStuck(app, stuckItems)
	return srv, app, c
}

// seedStuck gives acme/app's kept cards n stuck items.
func seedStuck(app *Server, n int) {
	d := cardsOf(app, "acme/app")
	var items []stuck.Item
	for i := range n {
		items = append(items, stuck.Item{Kind: stuck.FlakyTest, Ref: "#" + strconv.Itoa(70+i), Since: time.Now().Add(-time.Hour), Why: "A test fails at random."})
	}
	d.Stuck = stuckLines("", "acme/app", items)
	seedCards(app, d)
	app.needLinesStale("acme/app")
}

// Today's list, the pill on every page, All repositories' row and answer and
// the repository menu say one number for a repository.
func TestNeedsYouIsOneCountEverywhere(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	list := between(today, `id="waiting-title"`, `id="week-title"`)
	want := strings.Count(list, `<li class="ui-row"`)
	if want < 4 {
		t.Fatalf("Today lists %d things, want the 3 stuck ones and the looser change at least:\n%s", want, list)
	}
	if n := pillOf(t, today); n != want {
		t.Errorf("Today's pill says %d, its list has %d", n, want)
	}
	get(t, c, srv.URL+"/") // the menu labels only repositories All repositories has a row for
	if l := app.menuLabels(signedRequest(t, c, srv), []string{"acme/app"})["acme/app"]; l.Text != strconv.Itoa(want)+" need you" {
		t.Errorf("the repository menu says %q, want %d", l.Text, want)
	}
	// Each page works it out from the kept cards, not from what Today left.
	for _, path := range []string{"/r/acme/app/tasks", "/r/acme/app/rules", "/settings", "/"} {
		app.needLinesStale("acme/app")
		_, body := get(t, c, srv.URL+path)
		if n := pillOf(t, body); n != want {
			t.Errorf("%s: the pill says %d, Today's list has %d", path, n, want)
		}
		if path == "/" {
			if !strings.Contains(body, plural(want, "thing", "things")+".") {
				t.Errorf("All repositories doesn't say %d things:\n%s", want, between(body, `status-card`, `id="repositories"`))
			}
		}
	}
}

// signedRequest is a request with c's sign-in to srv.
func signedRequest(t *testing.T, c *http.Client, srv *httptest.Server) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, srv.URL+"/", nil)
	for _, k := range c.Jar.Cookies(r.URL) {
		r.AddCookie(k)
	}
	return r
}

// Something solved leaves the count at the next event, not after a wait.
func TestNeedsYouCountFollowsEvents(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	_, before := get(t, c, srv.URL+"/settings")
	d := cardsOf(app, "acme/app")
	d.Stuck = d.Stuck[:1]
	seedCards(app, d)
	if _, kept := get(t, c, srv.URL+"/settings"); pillOf(t, kept) != pillOf(t, before) {
		t.Errorf("without an event the kept count is reused: %d then %d", pillOf(t, before), pillOf(t, kept))
	}
	app.eventChanged(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 7})
	settleBackground(t, app)
	seedCards(app, d) // the read the event started ends with the same cards
	if _, after := get(t, c, srv.URL+"/settings"); pillOf(t, after) != pillOf(t, before)-2 {
		t.Errorf("after the event the pill says %d, want %d", pillOf(t, after), pillOf(t, before)-2)
	}
}

// countingTransport counts the calls that leave for the code host.
type countingTransport struct {
	base http.RoundTripper
	n    *atomic.Int64
}

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.base.RoundTrip(r)
}

// Counting reads nothing from the code host, also with no access answer
// kept: buttons and items for admins only are then left out.
func TestNeedLinesNeverCallTheHost(t *testing.T) {
	t.Parallel()
	_, app, _ := stuckNeedsSite(t, 2)
	settleBackground(t, app)
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	var calls atomic.Int64
	app.GitHub.HTTP.Transport = countingTransport{app.GitHub.HTTP.Transport, &calls}
	lines, ok := app.needLines(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/app")
	if !ok || len(lines) < 2 {
		t.Fatalf("lines %+v, %v; want the stuck ones", lines, ok)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("counting made %d calls to the code host, want none", n)
	}
	// A repository with no cards kept has none to count, and starts no read.
	if _, ok := app.needLines(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/other"); ok || calls.Load() != 0 {
		t.Errorf("no cards: ok %v after %d calls", ok, calls.Load())
	}
}

// GitHub calls running low is one thing for the person, however many
// repositories of the installation say it.
func TestNeedLinesMarkTheSharedLimit(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", APILimit: &apiLimitNeed{Text: "GitHub calls: 4,600 of 5,000", Href: "/x"}}
	lines := needLinesOf(d)
	if len(lines) != 1 || !lines[0].shared {
		t.Errorf("lines %+v, want one shared", lines)
	}
	if d.APILimit == nil {
		t.Error("counting changed the page's data")
	}
}
