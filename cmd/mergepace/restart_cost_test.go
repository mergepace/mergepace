package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"hash/fnv"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/web"
)

// #3699: what a restart costs the git host. A server copy runs against a
// counting fake host with sample repositories, tasks (one waiting on a
// closed prerequisite), open pull requests and finished CI runs, and
// settles; a second copy then starts on the same database, and its first 5
// minutes (a fake clock) must cost under restartBudget counted calls beyond
// what the first copy's own steady rate costs over the same minutes.
//
// It starts the pieces the restart work (#3691) changed, as main wires them
// (useDatabase, the answers and call counts kept in the database): the Setup
// checks, the router's reads (tasks, After: lookups, open pull requests,
// finished runs) and the dispatcher's start. The merge-check sweep and the
// owned-key sweep are left out: they wait a random time on real timers
// (web.SweepOpenPulls, web.SweepOwnedKeys), so a fake clock can't reach
// them from here, and their own tests (internal/web) cover that they read
// nothing at start.
const restartBudget = 50

// restartRepos and the numbers in each: the sample the test measures.
const (
	restartRepoCount = 6
	restartTasks     = 5 // open tasks, one with an After: on a closed issue
	restartPulls     = 4 // open pull requests, each with finished CI runs
)

// hostCounts is a fake git host that counts every request by method and
// path (without the query). Unknown paths answer 404 and are counted too.
type hostCounts struct {
	mu     sync.Mutex
	seen   map[string]int
	total  int // charged calls
	free   int // answered 304 to a stored ETag: not charged
	sample *githubtest.Sample
}

func (h *hostCounts) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.total
}

func (h *hostCounts) snapshot() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]int{}
	for k, n := range h.seen {
		out[k] = n
	}
	return out
}

func (h *hostCounts) since(old map[string]int) string {
	var out []string
	for k, n := range h.snapshot() {
		if d := n - old[k]; d > 0 {
			out = append(out, fmt.Sprintf("%4d %s", d, k))
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return strings.Join(out, "\n")
}

// ServeHTTP answers like the git host does for a read: with an ETag, and
// with 304 when the request carries the one it is on. A 304 is still a
// counted call.
func (h *hostCounts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.note(r, false)
		h.sample.ServeHTTP(w, r)
		return
	}
	rec := httptest.NewRecorder()
	h.sample.ServeHTTP(rec, r)
	body := rec.Body.Bytes()
	if rec.Code == http.StatusOK {
		sum := fnv.New64a()
		sum.Write(body)
		etag := fmt.Sprintf(`"%x"`, sum.Sum64())
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			h.note(r, true)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	h.note(r, false)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rec.Code)
	w.Write(body)
}

// note counts a request. A 304 answer to an ETag Mergepace sent is read but
// not charged: the git host doesn't count it against the hourly limit
// (GitHub's rule), so only the others are the cost.
func (h *hostCounts) note(r *http.Request, notModified bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = map[string]int{}
	}
	if notModified {
		h.free++
		return
	}
	h.seen[r.Method+" "+r.URL.Path]++
	h.total++
}

var restartKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// fakeClock is the test's clock, moved by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// serverCopy is one server copy's pieces, wired as main does.
type serverCopy struct {
	app     *web.Server
	gh      *github.Client
	router  *route.Router
	setup   *setupcheck.Runner
	answers *github.StoredAnswers
	p       *persister
	parked  chan struct{} // one send each time Setup's Run waits for its next round
}

func newServerCopy(t *testing.T, host *hostCounts, ts *httptest.Server, dbURL string, clock *fakeClock) *serverCopy {
	t.Helper()
	parts := buildTestServer(t, ts, dbURL, clock)
	parked := make(chan struct{}, 4)
	ownWriters(parts.Router)
	c := &serverCopy{app: parts.App, gh: parts.GH, router: parts.Router, setup: parts.Setup, answers: parts.Answers, p: parts.Persister, parked: parked}
	// A round runs when the test releases it, at once at start.
	c.setup.Start = func(time.Duration) time.Duration { return 0 }
	// The next round is a round away: Run stops here, with its first round done.
	c.setup.After = func(time.Duration) <-chan time.Time { parked <- struct{}{}; return nil }
	return c
}

// buildTestServer builds one server copy as main does (buildServer) against
// the fake host ts and the database at dbURL, on the fake clock. Nothing is
// started: the test drives the pieces.
func buildTestServer(t *testing.T, ts *httptest.Server, dbURL string, clock *fakeClock) *serverParts {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	key, err := restartKey()
	if err != nil {
		t.Fatal(err)
	}
	gh := &github.Client{BaseURL: ts.URL, HTTP: githubtest.HTTP(ts), Log: quiet, Now: clock.Now}
	ghApp := ghapp.New(99, key, ts.URL)
	ghApp.Now = clock.Now
	ghApp.HTTP = githubtest.HTTP(ts)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	parts, err := buildServer(ctx, serverInputs{Cfg: config.Default(), DatabaseURL: dbURL, Now: clock.Now, GH: gh, App: ghApp, Log: quiet,
		Getenv: func(string) string { return "" }, Background: duework.Requests})
	if err != nil {
		t.Fatal(err)
	}
	if parts.Persister != nil {
		t.Cleanup(parts.Persister.close)
	}
	return parts
}

// ownWriters gives rt's GitHub task source a write-access cache of its own:
// the answers are kept per host (#3848), and every copy here talks to one
// fake host from one process, where real copies each start empty.
func ownWriters(rt *route.Router) {
	writers := &route.WriterCache{}
	for i, s := range rt.TaskSources {
		switch s := s.(type) {
		case route.GitHubIssues:
			s.Writers = writers
			rt.TaskSources[i] = s
		case *route.Builtin:
			for j, o := range s.Others {
				if g, ok := o.(route.GitHubIssues); ok {
					g.Writers = writers
					s.Others[j] = g
				}
			}
		}
	}
}

// setupRound runs Setup's Run until its first round is done (it then waits
// for the next, a round away on the fake clock) and stops it.
func (c *serverCopy) setupRound(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.setup.Run(ctx) }()
	<-c.parked
	cancel()
	<-done
	// The round's checks may have started router reads that are still
	// running: they belong to this copy's count, not to whichever copy the
	// test looks at next.
	c.router.WaitReads()
	c.settle(t)
}

// settle waits for the copy's background work (page jobs, due work, kicks,
// the check queue) to end, so no call it makes lands in the count of the
// copy the test counts next (#6560).
func (c *serverCopy) settle(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.app.WaitBackground(ctx); err != nil {
		t.Fatalf("background work didn't finish: %v", err)
	}
	c.router.WaitReads()
}

// work is what a copy does in a few fake minutes: Setup checks its
// repositories, and the router reads each repository's tasks and open
// pull requests, as the dispatcher and a page would.
func (c *serverCopy) work(t *testing.T, repos []string) {
	t.Helper()
	ctx := context.Background()
	for _, repo := range repos {
		if _, err := c.router.Status(ctx, repo); err != nil {
			t.Fatalf("status of %s: %v", repo, err)
		}
		if _, err := c.router.OpenPulls(ctx, repo); err != nil {
			t.Fatalf("open pulls of %s: %v", repo, err)
		}
		if _, err := c.router.Next(ctx, repo, "builder-a"); err != nil {
			t.Fatalf("next task in %s: %v", repo, err)
		}
	}
	c.router.WaitReads()
	c.settle(t)
}

func (c *serverCopy) save(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := c.router.FlushSaved(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.answers.Save(ctx); err != nil {
		t.Fatal(err)
	}
}

// A restart's first 5 minutes cost the git host under restartBudget calls
// beyond the normal rate; the same start on an empty database costs more
// than that, so the count is measuring something.
func TestRestartCostsFewGitHostCalls(t *testing.T) {
	t.Parallel()
	url := emptyDatabase(t)
	clock := &fakeClock{t: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)}
	host := &hostCounts{sample: &githubtest.Sample{Now: clock.Now, Tasks: restartTasks, Pulls: restartPulls}}
	for i := 1; i <= restartRepoCount; i++ {
		host.sample.Repos = append(host.sample.Repos, fmt.Sprintf("acme/app%d", i))
	}
	ts := githubtest.NewServer(t, host)
	t.Cleanup(ts.Close)

	first := newServerCopy(t, host, ts, url, clock)
	first.setupRound(t)
	first.work(t, host.sample.Repos)
	first.save(t)

	// A deploy: the first copy goes on at its own rate while a second one
	// starts on the same database, and a third, the control, on an empty
	// one. Each copy's calls are counted on their own by taking the copies
	// one after the other.
	second := newServerCopy(t, host, ts, url, clock)
	cold := newServerCopy(t, host, ts, emptyDatabase(t), clock)
	var steady, restart, control int
	steadyAsked := map[string]int{} // the first copy's calls by address, over its looks
	steadyBy := func(do func()) func() {
		return func() {
			before := host.snapshot()
			do()
			for k, n := range host.snapshot() {
				if d := n - before[k]; d > 0 {
					steadyAsked[k] += d
				}
			}
		}
	}
	counted := func(total *int, do func()) {
		before := host.count()
		do()
		*total += host.count() - before
	}
	// The new copies start while the first one is still reading: its answers
	// are younger than the router's minute, which is what a deploy does
	// (the old revision runs until the new one is ready).
	clock.Advance(20 * time.Second)
	mark := host.snapshot()
	counted(&restart, func() { second.setupRound(t) })
	counted(&control, func() { cold.setupRound(t) })
	for minute := 0; minute < 5; minute++ {
		counted(&steady, steadyBy(func() { first.work(t, host.sample.Repos) }))
		counted(&restart, func() { second.work(t, host.sample.Repos) })
		counted(&control, func() { cold.work(t, host.sample.Repos) })
		clock.Advance(time.Minute)
	}
	t.Logf("first 5 minutes of a copy: steady rate %d calls, restart on the same database %d, start on an empty database %d (%d repositories)",
		steady, restart, control, restartRepoCount)
	// A running copy keeps each login's write access between looks (#3848):
	// within 5 minutes its looks ask none again.
	for k, n := range steadyAsked {
		if strings.HasSuffix(k, "/permission") {
			t.Errorf("the running copy asked %s %d times over its looks; want its kept answer reused", k, n)
		}
	}
	// Main's statuses and check runs are read again only when main moves, an
	// event about it arrives or 10 minutes pass (#3854): over 5 minutes of
	// looks with none of those, each repository's are read once at most
	// (before: once per look, about 12 calls a minute for 6 repositories).
	for k, n := range steadyAsked {
		if (strings.HasSuffix(k, "/status") || strings.HasSuffix(k, "/check-runs")) && strings.Contains(k, "/commits/") && n > 1 {
			t.Errorf("the running copy asked %s %d times over its looks; want its kept answer reused", k, n)
		}
	}
	if extra := restart - steady; extra >= restartBudget {
		t.Errorf("a restart cost %d calls beyond the normal rate (%d, restart %d); want under %d. What the second copy asked in its first look, by address:\n%s",
			extra, steady, restart, restartBudget, host.since(mark))
	}
	if extra := control - steady; extra < restartBudget {
		t.Errorf("a start on an empty database cost only %d calls beyond the normal rate; the test counts too little to show a restart is cheap", extra)
	}
}

func emptyDatabase(t *testing.T) string {
	return testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
}
