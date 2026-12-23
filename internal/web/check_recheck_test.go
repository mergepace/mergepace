package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// seedPosted records a result this copy posted on acme/app#42 (head
// abc123), as postCheck does.
func seedPosted(app *Server, status, settings string) {
	q := app.queue()
	q.mu.Lock()
	q.last[checkKey("acme/app", 42)] = postedCheck{repo: "acme/app", pr: 42, head: "abc123", key: "abc123|completed|" + status, status: status, settings: settings, at: app.Now()}
	q.mu.Unlock()
}

// prQueued reports whether acme/app#42 waits in the check queue.
func prQueued(app *Server) bool {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.due[checkKey("acme/app", 42)]
	return ok
}

// After a change, a "may merge" result is first changed to "in progress"
// with one write and nothing read, then the open pull requests are queued
// for the check again; the next check posts its result again.
func TestRecheckHoldsMayMergeFirst(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	var reads atomic.Int32
	inner, tr := app.GitHub.BaseURL, app.GitHub.HTTP.Transport // trusts the fake's certificate
	spy := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/check-runs") && r.Method == http.MethodGet {
			reads.Add(1)
		}
		u, _ := url.Parse(inner + r.URL.RequestURI())
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, u.String(), r.Body)
		req.Header = r.Header
		resp, err := tr.RoundTrip(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(spy.Close)
	app.GitHub.BaseURL = spy.URL
	seedPosted(app, "success", "")
	if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(posted) != 1 || posted[0] != "POST in_progress  Waiting: rules changed, checking again" {
		t.Fatalf("held: %v; want one new in_progress run", posted)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("%d check run reads before the hold, want none", n)
	}
	waitUntil(t, "the open pull request queued again", func() bool { return prQueued(app) })
	// What was held is what was posted: the next check posts its result.
	q := app.queue()
	q.mu.Lock()
	l := q.last[checkKey("acme/app", 42)]
	q.mu.Unlock()
	if l.status != "in_progress" {
		t.Errorf("recorded as posted: %q, want in_progress", l.status)
	}
	// Held once: a second recheck posts nothing more.
	if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	n := len(h.posted)
	h.mu.Unlock()
	if n != 1 {
		t.Errorf("held again: %d posts, want 1", n)
	}
}

// Only "may merge" results are held: waiting and failing ones can't let a
// merge through.
func TestRecheckHoldsOnlyMayMerge(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "failure", "neutral"} {
		app, h := checkSite(t, "", "")
		seedPosted(app, status, "")
		if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		posted := len(h.posted)
		h.mu.Unlock()
		if posted != 0 {
			t.Errorf("%s: %d holds posted, want none", status, posted)
		}
	}
}

// One copy at a time lists and queues a repository's pull requests: while
// another holds its lock, this copy only holds its results (and queues
// the pull request it held) and the recheck stays queued.
func TestRecheckOneCopyQueues(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	var asked atomic.Int32
	app.LockRechecks(func(context.Context, string) (func(), bool, error) {
		asked.Add(1)
		return nil, false, nil
	})
	seedPosted(app, "success", "")
	// The recheck stays queued: that copy's listing may have begun before
	// this change.
	if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); !errors.Is(err, errRecheckBusy) {
		t.Fatalf("while another copy holds the lock: %v, want errRecheckBusy", err)
	}
	h.mu.Lock()
	posted := len(h.posted)
	h.mu.Unlock()
	if posted != 1 || asked.Load() != 1 {
		t.Fatalf("held %d, lock asked %d; want this copy's result held and the lock asked once", posted, asked.Load())
	}
	q := app.queue()
	q.mu.Lock()
	listing := q.listing["acme/app"]
	q.mu.Unlock()
	if listing {
		t.Error("listed while another copy holds the lock")
	}
	if !prQueued(app) {
		t.Error("the pull request held isn't queued")
	}
}

// While the code host refuses Mergepace's check (offFor), nothing is
// posted and the recheck stays queued (an error), to be done later.
func TestRecheckWaitsWhileChecksOff(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	seedPosted(app, "success", "")
	q := app.queue()
	q.mu.Lock()
	q.off["acme/app"] = app.Now()
	q.mu.Unlock()
	if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); !errors.Is(err, errChecksOff) {
		t.Fatalf("while off: %v, want errChecksOff", err)
	}
	h.mu.Lock()
	posted := len(h.posted)
	h.mu.Unlock()
	if posted != 0 {
		t.Errorf("%d posted while off, want none", posted)
	}
	q.mu.Lock()
	still := q.last[checkKey("acme/app", 42)].status
	q.mu.Unlock()
	if still != "success" {
		t.Errorf("recorded %q, want success until the hold is posted", still)
	}
}

// A hold the code host doesn't take waits the check's backoff and tries
// again.
func TestRecheckHoldBacksOff(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	var tries atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		io.WriteString(w, `{"id":8}`)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	app.RetryBase = time.Millisecond
	seedPosted(app, "success", "")
	held, err := app.holdPosted(context.Background(), "acme/app")
	if err != nil || len(held) != 1 {
		t.Fatalf("held %d, %v; want 1 after a retry", held, err)
	}
	if n := tries.Load(); n < 2 {
		t.Errorf("%d tries, want another after the backoff", n)
	}
}

// Each copy holds and rechecks its own "may merge" results decided on
// settings older than those in force now (a change saved on another
// copy), and leaves those decided on the current ones.
func TestRecheckStaleVersion(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	ctx := context.Background()
	lv, err := app.readLevels(ctx, "acme/app", app.readRepoID(ctx, "acme/app"))
	if err != nil || lv == nil {
		t.Fatalf("levels: %v", err)
	}
	seedPosted(app, "success", lv.key)
	app.recheckStale(ctx)
	h.mu.Lock()
	posted := len(h.posted)
	h.mu.Unlock()
	if posted != 0 || prQueued(app) {
		t.Fatalf("current settings: %d posted, queued %v; want nothing", posted, prQueued(app))
	}
	seedPosted(app, "success", "an older chain")
	app.recheckStale(ctx)
	h.mu.Lock()
	got := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(got) != 1 || got[0] != "POST in_progress  Waiting: rules changed, checking again" || !prQueued(app) {
		t.Fatalf("older settings: posted %v, queued %v; want held and queued", got, prQueued(app))
	}
}

// A queued recheck covers a repository, or each installed repository of
// its organization.
func TestRecheckScope(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	got, err := app.RecheckScope(context.Background(), levels.Recheck{Kind: levels.Repo, Name: "acme/app"})
	if err != nil || len(got) != 1 || got[0] != "acme/app" {
		t.Errorf("repository: %v, %v", got, err)
	}
	if got, _ := app.RecheckScope(context.Background(), levels.Recheck{Kind: levels.Repo, Name: ""}); len(got) != 0 {
		t.Errorf("repository with no name: %v, want none", got)
	}
}
