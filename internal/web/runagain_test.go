package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// fakeSuites is a route.Source that also lists check suites and asks for
// them to run again, keeping what was asked.
type fakeSuites struct {
	route.Source
	mu     sync.Mutex
	suites []github.PendingSuite
	err    error // what RerequestCheckSuite answers
	asked  []int64
}

func (f *fakeSuites) PendingSuites(ctx context.Context, owner, name, sha string) ([]github.PendingSuite, error) {
	return f.suites, nil
}

func (f *fakeSuites) RerequestCheckSuite(ctx context.Context, owner, name string, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.asked = append(f.asked, id)
	return nil
}

func (f *fakeSuites) askedIDs() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.asked...)
}

func runAgainSite(t *testing.T, perm string) (string, *Server, *http.Client, *fakeSuites) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, `[]`, config.Default().Ideas)
	f := &fakeSuites{Source: app.Router.Src, suites: []github.PendingSuite{
		{ID: 31, App: "cf-pages", AppName: "Cloudflare Pages"},
		{ID: 32, App: "other", AppName: "Another app"},
	}}
	app.Router.Src = f
	app.noteCI("acme/app", 9, "h9", cleanupMark{kind: otherAppPending, app: "Cloudflare Pages", since: time.Now().Add(-time.Hour), read: time.Now()})
	return srv.URL, app, c, f
}

// The row shows Run again only for the hung other-app item, only to a
// viewer who may press it.
func TestRunAgainRowOnlyForTheHungCheck(t *testing.T) {
	t.Parallel()
	hung := stuckLine{Item: stuck.Item{Kind: stuck.CIStopped, Ref: "PR #9", Why: "A check from X hasn't finished.", RunAgain: true}, URL: "https://git.example/acme/app/pull/9"}
	failed := stuckLine{Item: stuck.Item{Kind: stuck.CIStopped, Ref: "PR #8", Why: "A check from X failed.", OtherApp: "X"}, URL: "https://git.example/acme/app/pull/8"}
	d := liveData{Repo: "acme/app", CanRunAgain: true, Stuck: []stuckLine{hung, failed}}
	r := d.stuckRow(0, hung)
	if r.Action == nil || r.Action.Label != "Run again" || !strings.HasSuffix(r.Action.Post, "/pulls/run-again") || len(r.Also) == 0 {
		t.Fatalf("hung item's row: %+v", r.Action)
	}
	if got := d.stuckRow(1, failed); got.Action == nil || got.Action.Label == "Run again" {
		t.Fatalf("a failed check's row offers Run again: %+v", got.Action)
	}
	d.CanRunAgain = false
	if got := d.stuckRow(0, hung); got.Action == nil || got.Action.Label == "Run again" {
		t.Fatalf("a viewer who may not press sees it: %+v", got.Action)
	}
	d.CanRunAgain = true
	hung.Note = "Asked."
	if got := d.stuckRow(0, hung); got.Action != nil && got.Action.Label == "Run again" {
		t.Fatalf("a pressed row still has the button")
	}
}

func TestRunAgainAsksOnceAndOnlyForThatApp(t *testing.T) {
	t.Parallel()
	site, _, c, f := runAgainSite(t, "write")
	const path = "/r/acme/app/pulls/run-again"
	form := url.Values{"pr": {"9"}}
	if code, _, msg := postAgentsForm(t, c, site, path, "", form); code != http.StatusSeeOther {
		t.Fatalf("press: %d %q", code, msg)
	}
	if got := f.askedIDs(); len(got) != 1 || got[0] != 31 {
		t.Fatalf("asked %v, want only Cloudflare Pages' suite 31", got)
	}
	// A second press within a minute changes nothing.
	if code, _, _ := postAgentsForm(t, c, site, path, "", form); code != http.StatusSeeOther {
		t.Fatalf("second press: %d", code)
	}
	if got := f.askedIDs(); len(got) != 1 {
		t.Fatalf("second press asked again: %v", got)
	}
}

// What a press did stays on the row after Today is read again, for as long
// as a second press would do nothing new; then the button is back.
func TestRunAgainStaysPressed(t *testing.T) {
	t.Parallel()
	site, app, c, _ := runAgainSite(t, "write")
	hung := stuckLine{Item: stuck.Item{Kind: stuck.CIStopped, Ref: "PR #9", Why: "A check hasn't finished.", RunAgain: true}, URL: "https://git.example/acme/app/pull/9"}
	seed := func() {
		seedLive(app, "acme/app", true, time.Now(), liveData{Repo: "acme/app", Stuck: []stuckLine{hung}}, false)
	}
	seed()
	const button = `/pulls/run-again"`
	if _, body := get(t, c, site+"/r/acme/app/live"); !strings.Contains(body, button) {
		t.Fatalf("no button before the press:\n%s", body)
	}
	if code, _, msg := postAgentsForm(t, c, site, "/r/acme/app/pulls/run-again", "", url.Values{"pr": {"9"}}); code != http.StatusSeeOther {
		t.Fatalf("press: %d %q", code, msg)
	}
	app.WaitLiveReads()
	seed()
	if _, body := get(t, c, site+"/r/acme/app/live"); strings.Contains(body, button) || !strings.Contains(body, runAgainNote("Cloudflare Pages")) {
		t.Errorf("the next refresh forgot the press:\n%s", body)
	}
	app.runAgains.forget(checkKey("acme/app", 9) + "@h9")
	if _, body := get(t, c, site+"/r/acme/app/live"); !strings.Contains(body, button) {
		t.Errorf("the button isn't back once a press counts again:\n%s", body)
	}
}

func TestRunAgainRefusals(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/pulls/run-again"
	form := url.Values{"pr": {"9"}}
	t.Run("read access", func(t *testing.T) {
		t.Parallel()
		site, _, c, f := runAgainSite(t, "read")
		if code, _, _ := postAgentsForm(t, c, site, path, "", form); code != http.StatusForbidden || len(f.askedIDs()) != 0 {
			t.Fatalf("read access pressed it: %d, asked %v", code, f.askedIDs())
		}
	})
	t.Run("access key", func(t *testing.T) {
		t.Parallel()
		site, _, c, f := runAgainSite(t, "write")
		if code, _, _ := postAgentsForm(t, c, site, path, "some-key", form); code != http.StatusForbidden || len(f.askedIDs()) != 0 {
			t.Fatalf("a key pressed it: %d", code)
		}
	})
	t.Run("another site", func(t *testing.T) {
		t.Parallel()
		site, _, c, f := runAgainSite(t, "write")
		req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 || len(f.askedIDs()) != 0 {
			t.Fatalf("a cross-site press: %d, asked %v", resp.StatusCode, f.askedIDs())
		}
	})
	t.Run("no longer waiting", func(t *testing.T) {
		t.Parallel()
		site, _, c, f := runAgainSite(t, "write")
		if code, _, msg := postAgentsForm(t, c, site, path, "", url.Values{"pr": {"10"}}); code != http.StatusConflict || !strings.Contains(msg, "doesn't wait") || len(f.askedIDs()) != 0 {
			t.Fatalf("#10: %d %q", code, msg)
		}
	})
	t.Run("github refuses", func(t *testing.T) {
		t.Parallel()
		site, _, c, f := runAgainSite(t, "write")
		f.err = &github.Error{Status: http.StatusForbidden}
		code, _, msg := postAgentsForm(t, c, site, path, "", form)
		if code != http.StatusForbidden || !strings.Contains(msg, "GitHub didn't let Mergepace run it again") || !strings.Contains(msg, "Checks tab") {
			t.Fatalf("refused: %d %q", code, msg)
		}
		// Not remembered as asked: a later press may try again.
		f.err = nil
		if code, _, _ := postAgentsForm(t, c, site, path, "", form); code != http.StatusSeeOther || len(f.askedIDs()) != 1 {
			t.Fatalf("after a refusal: %d, asked %v", code, f.askedIDs())
		}
	})
	t.Run("github unreachable", func(t *testing.T) {
		t.Parallel()
		site, _, c, f := runAgainSite(t, "write")
		f.err = errors.New("down")
		code, _, msg := postAgentsForm(t, c, site, path, "", form)
		if code != http.StatusBadGateway || !strings.Contains(msg, "Try again in a minute") {
			t.Fatalf("unreachable: %d %q", code, msg)
		}
	})
}
