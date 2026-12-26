package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/notify"
)

// A page waits for the person's list of repositories once, however many of
// its parts ask for the list (the menu, the pill, the Needs you count):
// each used to wait frameWait again for the same slow read.
func TestPageWaitsForTheListOnce(t *testing.T) {
	t.Parallel()
	for _, page := range []string{"today", "tasks", "agents", "knowledge", "merging"} {
		t.Run(page, func(t *testing.T) {
			t.Parallel()
			srv, app, _, c := signedInMergeSite(t)
			app.Notify = notify.NewMemory() // the pill
			app.setListRepos((&heldList{release: closedChan(), repos: []string{"acme/app"}}).list)
			for range 2 { // keeps the list and the person's access
				if code, _ := get(t, c, srv.URL+"/r/acme/app/"+page); code != http.StatusOK {
					t.Fatalf("warming: %d", code)
				}
				settleBackground(t, app)
			}
			held := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}}
			app.setListRepos(held.list)
			var waits atomic.Int32
			app.frameAfterFn = func(d time.Duration) <-chan time.Time {
				if strings.Contains(string(debug.Stack()), ").repoListOf(") {
					waits.Add(1)
				}
				return firedAfter(d)
			}
			code, _ := get(t, c, srv.URL+"/r/acme/app/"+page)
			n := waits.Load()
			close(held.release)
			if code != http.StatusOK || n != 1 {
				t.Errorf("answered %d after %d waits for the list, want 1", code, n)
			}
		})
	}
}

// A read that ended is waited for again when the next one starts, and a page
// that has no list at all still waits for the read to end.
func TestListIsWaitedForAgainOnTheNextRead(t *testing.T) {
	t.Parallel()
	_, app, _, _ := signedInMergeSite(t)
	app.Auth = nil // one list for everyone: the App's
	first := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}}
	app.setListRepos(first.list)
	app.frameAfterFn = firedAfter
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if l := app.repoListOf(r, true); !l.reading {
		t.Fatalf("no list yet: %+v, want reading", l)
	}
	got := make(chan []string, 1)
	go func() { got <- app.myRepos(r) }()
	select {
	case l := <-got:
		t.Fatalf("a page with no list didn't wait: %v", l)
	default:
	}
	close(first.release)
	if l := <-got; len(l) != 1 {
		t.Fatalf("after the read: %v", l)
	}
	settleBackground(t, app)

	app.frameAfterFn = func(time.Duration) <-chan time.Time { return nil } // only the read ends the wait
	app.setListRepos((&heldList{release: closedChan(), repos: []string{"acme/app", "acme/new"}}).list)
	if l := app.myRepos(r); len(l) != 2 {
		t.Errorf("the next visit didn't wait for its own read: %v", l)
	}
}

// The App's name is asked for when the server starts, so the first page's
// header has its link without asking.
func TestAppNameIsReadAtStart(t *testing.T) {
	t.Parallel()
	_, app, _, _ := signedInMergeSite(t)
	host := githubtest.AppHost(t, "mergepace-x")
	app.App = ghapp.New(99, testAppKey(t), host.URL)
	RewarmPages(context.Background(), app)
	settleBackground(t, app)
	host.Close() // a page can't ask any more
	if got := app.App.Slug(context.Background()); got != "mergepace-x" {
		t.Errorf("the app's name is %q after the start, want it read already", got)
	}
}
