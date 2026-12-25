package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// roleReads signals each read of a person's role on a repository.
type roleReads struct {
	next  http.RoundTripper
	asked chan struct{}
}

func (h *roleReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/permission") {
		h.asked <- struct{}{}
	}
	return h.next.RoundTrip(r)
}

// goneSite is a signed-in site whose person opened acme/app's Today and was
// away since for away. Page waits end only with their read, so a read that
// waits for another one to end never starts while that one is held.
func goneSite(t *testing.T, away time.Duration) (url string, app *Server, c *http.Client, roles chan struct{}) {
	t.Helper()
	srv, app, _, c := signedInMergeSite(t)
	h := &roleReads{next: app.GitHub.HTTP.Transport, asked: make(chan struct{}, 20)}
	app.GitHub.HTTP = &http.Client{Transport: h}
	var ahead atomic.Int64
	app.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	app.setListRepos((&heldList{release: closedChan(), repos: []string{"acme/app"}}).list)
	url = srv.URL + "/r/acme/app/today"
	for range 2 { // keeps the list, the person's access and their role
		if code, _ := get(t, c, url); code != http.StatusOK {
			t.Fatalf("warming: %d", code)
		}
		settleBackground(t, app)
	}
	for len(h.asked) > 0 {
		<-h.asked
	}
	app.frameAfterFn = func(time.Duration) <-chan time.Time { return nil }
	ahead.Store(int64(away))
	return url, app, c, h.asked
}

// starts fails the test when what never starts (a failure, not a measured
// time).
func starts(t *testing.T, what string, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Errorf("%s didn't start while the other read was held", what)
	}
}

// Back after more than permTTL, the person's role is read while the page
// still waits for their list, not after it.
func TestRoleIsReadWhileThePageWaitsForTheList(t *testing.T) {
	t.Parallel()
	url, app, c, roles := goneSite(t, permTTL+time.Minute)
	held := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}}
	app.setListRepos(held.list)
	code := make(chan int, 1)
	go func() {
		resp, err := c.Get(url)
		if err != nil {
			code <- 0
			return
		}
		resp.Body.Close()
		code <- resp.StatusCode
	}()
	starts(t, "the read of the role", roles)
	close(held.release)
	if got := <-code; got != http.StatusOK {
		t.Errorf("the page answered %d", got)
	}
	settleBackground(t, app)
	if n := len(roles); n != 0 {
		t.Errorf("the role was read %d more times, want once for the page", n)
	}
}

// Back after more than accessSeenFor, the list is read while the person's
// access is checked; the role isn't, until the check says yes.
func TestListIsReadWhileAccessIsChecked(t *testing.T) {
	t.Parallel()
	for _, may := range []bool{true, false} {
		url, app, c, roles := goneSite(t, accessSeenFor+time.Minute)
		held := &heldList{release: closedChan(), repos: []string{"acme/app"}, entered: make(chan struct{}, 1)}
		app.setListRepos(held.list)
		answer := make(chan struct{})
		app.canSeeFn = func(context.Context, *http.Request, string) (bool, error) {
			<-answer
			return may, nil
		}
		code := make(chan int, 1)
		go func() {
			resp, err := c.Get(url)
			if err != nil {
				code <- 0
				return
			}
			resp.Body.Close()
			code <- resp.StatusCode
		}()
		starts(t, "the read of the list", held.entered)
		if len(roles) != 0 {
			t.Error("the role was read before the person's access was known")
		}
		close(answer)
		want, reads := http.StatusOK, 1
		if !may {
			want, reads = http.StatusNotFound, 0
		}
		if got := <-code; got != want {
			t.Errorf("may open %v: answered %d, want %d", may, got, want)
		}
		settleBackground(t, app)
		if n := len(roles); n != reads {
			t.Errorf("may open %v: the role was read %d times, want %d", may, n, reads)
		}
	}
}

// Setup, whose access is always checked live, reads the person's list beside
// that check too, and their role once it says yes (#1045).
func TestSetupReadsAhead(t *testing.T) {
	t.Parallel()
	for _, may := range []bool{true, false} {
		url, app, c, roles := goneSite(t, accessSeenFor+time.Minute)
		held := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}, entered: make(chan struct{}, 1)}
		app.setListRepos(held.list)
		answer := make(chan struct{})
		app.canSeeFn = func(context.Context, *http.Request, string) (bool, error) {
			<-answer
			return may, nil
		}
		code := make(chan int, 1)
		go func() {
			resp, err := c.Get(strings.TrimSuffix(url, "today") + "setup")
			if err != nil {
				code <- 0
				return
			}
			resp.Body.Close()
			code <- resp.StatusCode
		}()
		starts(t, "the read of the list", held.entered)
		if len(roles) != 0 {
			t.Error("the role was read before the person's access was known")
		}
		close(answer)
		want := http.StatusNotFound
		if may {
			want = http.StatusOK
			starts(t, "the read of the role", roles)
		}
		close(held.release)
		if got := <-code; got != want {
			t.Errorf("may open %v: answered %d, want %d", may, got, want)
		}
		settleBackground(t, app)
		if !may && len(roles) != 0 {
			t.Error("the role was read for a repository the person may not open")
		}
	}
}

// memberReads signals each read of a person's role at an organization.
type memberReads struct {
	next  http.RoundTripper
	asked chan struct{}
}

func (h *memberReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/memberships/") {
		h.asked <- struct{}{}
	}
	return h.next.RoundTrip(r)
}

// Team's list of people needs the person's role at the organization and
// their repositories: the role is read while the list still is.
func TestOrganizationRoleIsReadWhileTheListIs(t *testing.T) {
	t.Parallel()
	l := newLevelPageSite(t)
	h := &memberReads{next: l.app.GitHub.HTTP.Transport, asked: make(chan struct{}, 20)}
	l.app.GitHub.HTTP = &http.Client{Transport: h}
	held := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}}
	l.app.setListRepos(held.list)
	l.app.frameAfterFn = func(time.Duration) <-chan time.Time { return nil }
	r := l.signedIn(httptest.NewRequest(http.MethodGet, "/r/acme/app/team", nil))
	people := teamPeopleAhead(l.app, r, "acme/app")
	starts(t, "the read of the role at the organization", h.asked)
	close(held.release)
	people()
	settleBackground(t, l.app)
	if n := len(h.asked); n != 0 {
		t.Errorf("the role was read %d more times", n)
	}
}

// The Needs you count in every page's bar reads nothing from the code host,
// a file list that is due again included.
func TestNeedsCountReadsNoFileList(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	host := &pickerFake{head: "c1", paths: []string{"go.mod"}}
	app.pickerHost = host
	now := time.Now()
	app.Now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := app.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	app.foundNow(ctx, "acme/app") // known, then due again
	now = now.Add(codehost.HeadTTL + time.Minute)
	host.mu.Lock()
	before := host.heads
	host.mu.Unlock()
	app.needsNow(ctx, httptest.NewRequest(http.MethodGet, "/", nil), []string{"acme/app"})
	settleBackground(t, app)
	host.mu.Lock()
	defer host.mu.Unlock()
	if before == 0 || host.heads != before {
		t.Errorf("the default branch was read %d times, then %d", before, host.heads)
	}
}
