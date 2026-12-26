package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeErrorStore is the saved errors, and the task webhook's store as far
// as the pages need it.
type fakeErrorStore struct {
	TaskHookStore
	kinds   []store.AppErrorKind
	watches []apperrors.Watch
	err     error
}

func (f fakeErrorStore) AppErrorKinds(context.Context, string, int) ([]store.AppErrorKind, error) {
	return f.kinds, f.err
}

func (f fakeErrorStore) AppErrorWatchesAll(context.Context, string) ([]apperrors.Watch, error) {
	return f.watches, f.err
}

var errPageNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// errorKindFor is a saved kind whose task's ref is ref.
func errorKindFor(text string) (store.AppErrorKind, string) {
	r := apperrors.Report{Type: "TypeError", File: "app/cart.js", Function: "total"}
	return store.AppErrorKind{Key: r.Key(), Type: r.Type, File: r.File, Function: r.Function, Text: text, Versions: []string{"v7"},
		Seen: 12, FirstSeen: errPageNow.Add(-72 * time.Hour), LastSeen: errPageNow.Add(-time.Hour)}, apperrors.RefPrefix + r.Key()[:apperrors.KindRefLen]
}

// #575: an error task's page says when the error was first seen, how often,
// in which version, the helper's notes as a suggestion, why it waits and the
// result after the deploy. The error's text shows quoted, as plain text with
// no link made from it.
func TestTaskPageShowsTheError(t *testing.T) {
	t.Parallel()
	kind, ref := errorKindFor(`bad <a href="https://evil.example/x">click</a>`)
	own := newFakeOwnTasks()
	text := "An error.\n\nSuggested by `the helper`, from names in the code only. A suggestion, not a fact:\n> Title: Empty cart\n> Likely cause: The total reads a missing list.\n" +
		"\nWaits for `err-other`: the helper thinks they share a cause.\n"
	if _, err := own.PutOwnTask(context.Background(), store.OwnTask{Repo: "acme/app", Ref: ref, Title: "Fix the error", DoneWhen: text, By: apperrors.AskBy}, store.OwnTaskPut{}, errPageNow); err != nil {
		t.Fatal(err)
	}
	w := newWebTest(t, withServer(func(s *Server) {
		s.Now = func() time.Time { return errPageNow }
		s.TaskHooks = fakeErrorStore{kinds: []store.AppErrorKind{kind}, watches: []apperrors.Watch{{Ref: ref, Kinds: []string{ref}, State: apperrors.Fixed, Since: errPageNow.Add(-time.Hour), Fixes: 1}}}
		leases, _ := lease.Open("")
		s.Router = &route.Router{Src: s.GitHub, Leases: leases, Config: config.Default(), Now: time.Now, TaskSources: []route.TaskSource{&route.Builtin{Store: own}}}
		s.Why = fakeWhy{evs: []events.Event{{At: errPageNow.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: ref}}}
	}))
	code, body := whyPage(t, http.DefaultClient, w.Srv.URL, "/r/acme/app/task/"+ref)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	inOrder(t, body, "The error", "Fixed. Not seen in the 48 hours since the deploy.", "It waits for err-other", "First seen:</span> 3 days ago",
		"How often:</span> 12 times", "In version:</span> v7", "Suggested by the helper", "Title: Empty cart", "outside text")
	// whyPage unescapes the page: read the raw one to see what a browser gets.
	resp, err := http.Get(w.Srv.URL + "/r/acme/app/task/" + ref)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), "<a href=\"https://evil") || !strings.Contains(string(raw), "bad &lt;a href=&#34;https://evil.example/x&#34;&gt;click&lt;/a&gt;") {
		t.Fatalf("the error's text isn't quoted as plain text:\n%s", raw)
	}
}

// An error task whose errors can't be read shows no error part, and a task
// that isn't from an error never does.
func TestTaskPageWithoutErrors(t *testing.T) {
	t.Parallel()
	_, ref := errorKindFor("x")
	w := newWebTest(t, withServer(func(s *Server) {
		s.TaskHooks = fakeErrorStore{err: errors.New("down")}
		s.Why = fakeWhy{evs: []events.Event{{At: errPageNow, Repo: "acme/app", Kind: events.ClaimGranted, Task: ref}, {At: errPageNow, Repo: "acme/app", Kind: events.ClaimGranted, Task: "#41"}}}
	}))
	for _, task := range []string{ref, "%2341"} {
		if _, body := whyPage(t, http.DefaultClient, w.Srv.URL, "/r/acme/app/task/"+task); strings.Contains(body, "task-error") {
			t.Errorf("%s shows an error part", task)
		}
	}
}

// startFake is the task webhook's store with an error task that waits for
// another's fix: Waiting says so until StartNow ends the wait, once.
type startFake struct {
	fakeErrorStore
	mu      sync.Mutex
	waiting bool
	started int
}

func (f *startFake) Waiting(context.Context, string, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waiting, nil
}

func (f *startFake) StartNow(context.Context, string, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.waiting {
		return false, nil
	}
	f.waiting = false
	f.started++
	return true, nil
}

func (f *startFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

// startNowSite is a signed-in site (octo, with perm) whose error task waits
// for err-other; the task's text says so, as the maker writes it.
func startNowSite(t *testing.T, perm string) (*httptest.Server, *http.Client, *startFake, string) {
	t.Helper()
	srv, app, _, _, browser := acceptSite(t, perm, "Do it.\nPaths: a/**")
	kind, ref := errorKindFor("boom")
	own := newFakeOwnTasks()
	text := "An error.\n\nWaits for `err-other`: the helper thinks they share a cause.\n"
	if _, err := own.PutOwnTask(context.Background(), store.OwnTask{Repo: "acme/app", Ref: ref, Title: "Fix the error", DoneWhen: text, By: apperrors.AskBy}, store.OwnTaskPut{}, errPageNow); err != nil {
		t.Fatal(err)
	}
	f := &startFake{fakeErrorStore: fakeErrorStore{kinds: []store.AppErrorKind{kind}}, waiting: true}
	app.TaskHooks = f
	app.Router.TaskSources = []route.TaskSource{&route.Builtin{Store: own}}
	return srv, browser, f, ref
}

func pressStart(t *testing.T, c *http.Client, site, ref, origin string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/task/"+ref, strings.NewReader(url.Values{"start": {"1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// A task that waits for another's fix shows which one and Start now; a
// press by someone with write access ends the wait, and a second press does
// nothing.
func TestTaskPageStartNow(t *testing.T) {
	t.Parallel()
	srv, browser, f, ref := startNowSite(t, "write")
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/"+ref)
	if code != http.StatusOK || !strings.Contains(body, "It waits for err-other") || !strings.Contains(body, ">Start now</button>") {
		t.Fatalf("page: %d\n%s", code, body)
	}
	code, body = pressStart(t, browser, srv.URL, ref, srv.URL)
	if code != http.StatusOK || !strings.Contains(body, "Started: Mergepace hands "+ref+" out now.") || strings.Contains(body, ">Start now</button>") || strings.Contains(body, "It waits for err-other") || f.count() != 1 {
		t.Fatalf("press: %d, started %d\n%s", code, f.count(), body)
	}
	code, body = pressStart(t, browser, srv.URL, ref, srv.URL)
	if code != http.StatusOK || !strings.Contains(body, "isn't waiting any more") || f.count() != 1 {
		t.Fatalf("second press: %d, started %d\n%s", code, f.count(), body)
	}
}

// Without write access there is no button and a press changes nothing; a
// forged or access-key press is refused.
func TestTaskPageStartNowRefused(t *testing.T) {
	t.Parallel()
	srv, browser, f, ref := startNowSite(t, "read")
	if _, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/"+ref); strings.Contains(body, "Start now") || !strings.Contains(body, "It waits for err-other") {
		t.Fatalf("a reader sees the button, or the line is gone:\n%s", body)
	}
	if code, body := pressStart(t, browser, srv.URL, ref, srv.URL); code != http.StatusForbidden || !strings.Contains(body, "Only people with write access") || f.count() != 0 {
		t.Fatalf("reader's press: %d, started %d\n%s", code, f.count(), body)
	}
	srv, browser, f, ref = startNowSite(t, "write")
	if code, _ := pressStart(t, browser, srv.URL, ref, "https://evil.example"); code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("forged press: %d, started %d", code, f.count())
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/task/"+ref, strings.NewReader("start=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer mp_x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode < 400 || f.count() != 0 {
		t.Fatalf("press with an access key: %v %v, started %d", resp, err, f.count())
	}
	resp.Body.Close()
}
