package github

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// checksHost answers the check-runs and combined-status reads with the
// given conclusions (a run per conclusion; "" is a run still in progress)
// and combined state (none when state is "").
func checksHost(t *testing.T, conclusions []string, state string) *Client {
	t.Helper()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			var runs []string
			for i, c := range conclusions {
				status := "completed"
				if c == "" {
					status = "in_progress"
				}
				runs = append(runs, fmt.Sprintf(`{"name":"ci-%d","status":%q,"conclusion":%q,"app":{"id":1}}`, i, status, c))
			}
			fmt.Fprintf(w, `{"total_count":%d,"check_runs":[%s]}`, len(runs), strings.Join(runs, ","))
		case strings.HasSuffix(r.URL.Path, "/status"):
			if state == "" {
				fmt.Fprint(w, `{"state":"pending","total_count":0}`)
				return
			}
			fmt.Fprintf(w, `{"state":%q,"total_count":1}`, state)
		default:
			http.NotFound(w, r)
		}
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

func TestEarlyFailures(t *testing.T) {
	var calls atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			fmt.Fprint(w, `{"workflow_runs":[
				{"id":3,"status":"completed","conclusion":"failure","created_at":"2026-11-06T09:00:00Z"},
				{"id":2,"status":"completed","conclusion":"failure","created_at":"2026-11-06T08:00:00Z"},
				{"id":1,"status":"completed","conclusion":"failure","created_at":"2026-11-06T07:00:00Z"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/3/jobs"), strings.HasSuffix(r.URL.Path, "/runs/2/jobs"):
			fmt.Fprint(w, `{"jobs":[{"conclusion":"failure","steps":[]}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/1/jobs"):
			fmt.Fprint(w, `{"jobs":[{"conclusion":"failure","steps":[{"started_at":"2026-11-06T07:01:00Z"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	n, since, err := c.EarlyFailures(context.Background(), "early", "one", "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	if n != 2 || !since.Equal(want) {
		t.Fatalf("got %d since %v, want 2 since %v", n, since, want)
	}

	// The per-repository budget bounds the reads.
	for i := 0; i < earlyRepoReads; i++ {
		c.kept().early.allow(srv.URL+" early/two", time.Now())
	}
	before := calls.Load()
	if n, _, err := c.EarlyFailures(context.Background(), "early", "two", "abc"); err != nil || n != 0 || calls.Load() != before {
		t.Fatalf("over budget: n=%d err=%v calls=%d, want no reads", n, err, calls.Load()-before)
	}
}

// The answer is kept per head: asking again, even more often than the
// budget allows, gives the same answer with no new reads.
func TestEarlyFailuresAnswerIsKept(t *testing.T) {
	var calls atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			fmt.Fprint(w, `{"workflow_runs":[{"id":3,"status":"completed","conclusion":"failure","created_at":"2026-11-06T09:00:00Z"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/3/jobs"):
			fmt.Fprint(w, `{"jobs":[{"conclusion":"failure","steps":[]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	n, since, err := c.EarlyFailures(context.Background(), "kept", "one", "abc")
	if err != nil || n != 1 {
		t.Fatalf("first: n=%d err=%v", n, err)
	}
	before := calls.Load()
	for i := 0; i < earlyRepoReads*2; i++ {
		n2, since2, err := c.EarlyFailures(context.Background(), "kept", "one", "abc")
		if err != nil || n2 != n || !since2.Equal(since) {
			t.Fatalf("ask %d: n=%d since=%v err=%v, want %d %v", i, n2, since2, err, n, since)
		}
	}
	if calls.Load() != before {
		t.Fatalf("%d new reads, want none", calls.Load()-before)
	}

	// Once the kept answer is old and the budget is used up, the old
	// answer still stands (not 0).
	repo := srv.URL + " kept/one"
	base := time.Now()
	c.Now = func() time.Time { return base.Add(2 * earlyCacheTTL) }
	for i := 0; i < earlyRepoReads; i++ {
		c.kept().early.allow(repo, c.now())
	}
	if n2, _, _ := c.EarlyFailures(context.Background(), "kept", "one", "abc"); n2 != n || calls.Load() != before {
		t.Fatalf("over budget: n=%d reads=%d, want %d and none", n2, calls.Load()-before, n)
	}
}

// #873: a host that keeps erroring is read once per minute for a head, not
// on every call; a later good answer replaces the error.
func TestEarlyFailuresErrorIsKept(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	down.Store(true)
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if down.Load() {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[]}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	if _, _, err := c.EarlyFailures(context.Background(), "erring", "one", "abc"); err == nil {
		t.Fatal("no error from a failing host")
	}
	before := calls.Load()
	for i := 0; i < 5; i++ {
		if _, _, err := c.EarlyFailures(context.Background(), "erring", "one", "abc"); err == nil {
			t.Fatalf("ask %d: the kept error is lost", i)
		}
	}
	if calls.Load() != before {
		t.Fatalf("%d reads within the minute, want none", calls.Load()-before)
	}
	// A minute later it is read again.
	key := srv.URL + " erring/one@abc"
	base := time.Now()
	c.Now = func() time.Time { return base.Add(earlyErrTTL) }
	down.Store(false)
	if n, _, err := c.EarlyFailures(context.Background(), "erring", "one", "abc"); err != nil || n != 0 || calls.Load() == before {
		t.Fatalf("after a minute: n=%d err=%v reads=%d, want a new read", n, err, calls.Load()-before)
	}
	early := &c.kept().early
	early.mu.Lock()
	_, kept := early.fails[key]
	early.mu.Unlock()
	if kept {
		t.Error("the error is still kept after a good answer")
	}
}

// #873: callers asking about one head at once share one read.
func TestEarlyFailuresOneReadAtOnce(t *testing.T) {
	t.Parallel()
	// In a synctest bubble with an in-process fake: synctest.Wait returns
	// once all 8 callers are waiting, on the read or on its answer.
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		c := &Client{BaseURL: "https://github.invalid", HTTP: inProcessClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			<-release
			fmt.Fprint(w, `{"workflow_runs":[]}`)
		}))}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := c.EarlyFailures(context.Background(), "shared", "one", "abc"); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		if n := calls.Load(); n != 1 {
			t.Fatalf("%d reads while 8 callers wait, want 1", n)
		}
		close(release)
		wg.Wait()
		if n := calls.Load(); n != 1 {
			t.Fatalf("%d reads for 8 callers at once, want 1", n)
		}
	})
}

// #910: HeadRuns' runs are Active when any of the head's newest runs is
// queued, in progress or waiting for a deployment approval (a re-run keeps
// its place, so not only the first counts), not when all finished or
// Actions can't be read (off, or not given to the app: no runs, no error);
// other errors are given back.
func TestHeadRunsActive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
		err    bool
	}{
		{"none", 200, `{"workflow_runs":[]}`, false, false},
		{"all finished", 200, `{"workflow_runs":[{"status":"completed"},{"status":"completed"}]}`, false, false},
		{"re-run queued", 200, `{"workflow_runs":[{"status":"completed"},{"status":"queued"}]}`, true, false},
		{"in progress", 200, `{"workflow_runs":[{"status":"in_progress"}]}`, true, false},
		{"waiting for approval", 200, `{"workflow_runs":[{"status":"waiting"}]}`, true, false},
		{"actions off", 404, `{"message":"Not Found"}`, false, false},
		{"not given to the app", 403, `{"message":"Resource not accessible by integration"}`, false, false},
		{"rate limited", 403, `{"message":"API rate limit exceeded"}`, false, true},
		{"server error", 500, `{}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/o/r/actions/runs" || r.URL.Query().Get("head_sha") != "abc" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			runs, err := c.HeadRuns(context.Background(), "o", "r", "abc")
			if got := runs.Active(); (err != nil) != tc.err || got != tc.want {
				t.Fatalf("got %v, %v; want %v (error %v)", got, err, tc.want, tc.err)
			}
		})
	}
}

// #970: once the answer is old, a failed read and the error kept after it
// give that old answer, not the error, so a head's early failures don't
// vanish while the host errors.
func TestEarlyFailuresOldAnswerBeatsError(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case down.Load():
			http.Error(w, "boom", http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			fmt.Fprint(w, `{"workflow_runs":[{"id":3,"status":"completed","conclusion":"failure","created_at":"2026-11-06T09:00:00Z"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/3/jobs"):
			fmt.Fprint(w, `{"jobs":[{"conclusion":"failure","steps":[]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	c.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	if n, _, err := c.EarlyFailures(context.Background(), "stale", "one", "abc"); err != nil || n != 1 {
		t.Fatalf("first: n=%d err=%v", n, err)
	}
	mu.Lock()
	now = now.Add(earlyCacheTTL)
	mu.Unlock()
	down.Store(true)
	before := calls.Load()
	if n, _, err := c.EarlyFailures(context.Background(), "stale", "one", "abc"); err != nil || n != 1 || calls.Load() == before {
		t.Fatalf("failed read: n=%d err=%v reads=%d, want the old answer after a read", n, err, calls.Load()-before)
	}
	before = calls.Load()
	if n, _, err := c.EarlyFailures(context.Background(), "stale", "one", "abc"); err != nil || n != 1 || calls.Load() != before {
		t.Fatalf("kept error: n=%d err=%v reads=%d, want the old answer and no read", n, err, calls.Load()-before)
	}
}

// #970: a caller that missed the cache just before a read stored its
// answer (or kept its error) takes that instead of reading again.
func TestEarlyBeginChecksAgain(t *testing.T) {
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	var e earlyState
	e.store("a", earlyAnswer{n: 1, at: now})
	e.fail("b", fmt.Errorf("boom"), now)
	for _, key := range []string{"a", "b"} {
		wait, done := e.begin(key, now)
		if done != nil {
			t.Fatalf("%s: begin made the caller read again", key)
		}
		select {
		case <-wait:
		default:
			t.Fatalf("%s: begin gave a channel that isn't closed", key)
		}
	}
	// Once old, the caller reads.
	if _, done := e.begin("a", now.Add(earlyCacheTTL)); done == nil {
		t.Fatal("an old answer kept the caller from reading")
	} else {
		done()
	}
}

// #970: with earlyCacheMax errors kept and none old, the oldest goes.
func TestEarlyFailDropsOldest(t *testing.T) {
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	var e earlyState
	for i := 0; i < earlyCacheMax; i++ {
		e.fail(fmt.Sprint(i), fmt.Errorf("boom"), now.Add(time.Duration(i)*time.Millisecond))
	}
	e.fail("new", fmt.Errorf("boom"), now.Add(time.Second))
	if len(e.fails) != earlyCacheMax {
		t.Fatalf("%d kept, want %d", len(e.fails), earlyCacheMax)
	}
	if _, ok := e.fails["0"]; ok {
		t.Error("the oldest error is still kept")
	}
	for _, k := range []string{"1", fmt.Sprint(earlyCacheMax - 1), "new"} {
		if _, ok := e.fails[k]; !ok {
			t.Errorf("%s was dropped, want kept", k)
		}
	}
}

// A waiter whose read fails while an old answer is kept gets that answer, not
// the error, and the failure is kept for the next caller.
func TestEarlyFailuresWaiterReadFailsKeepsOldAnswer(t *testing.T) {
	t.Parallel()
	// In a synctest bubble with an in-process fake: synctest.Wait returns
	// once the waiter waits for the reader's answer, and retries wait on fake
	// time.
	synctest.Test(t, func(t *testing.T) {
		var down atomic.Bool
		started, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case down.Load():
				once.Do(func() { close(started) })
				<-release
				http.Error(w, "boom", http.StatusBadGateway)
			case strings.HasSuffix(r.URL.Path, "/actions/runs"):
				fmt.Fprint(w, `{"workflow_runs":[{"id":3,"status":"completed","conclusion":"failure","created_at":"2026-11-06T09:00:00Z"}]}`)
			case strings.HasSuffix(r.URL.Path, "/runs/3/jobs"):
				fmt.Fprint(w, `{"jobs":[{"conclusion":"failure","steps":[]}]}`)
			default:
				http.NotFound(w, r)
			}
		})
		now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
		var mu sync.Mutex
		c := &Client{BaseURL: "https://github.invalid", HTTP: inProcessClient(h)}
		c.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
		if n, _, err := c.EarlyFailures(context.Background(), "waiter", "one", "abc"); err != nil || n != 1 {
			t.Fatalf("first: n=%d err=%v", n, err)
		}
		mu.Lock()
		now = now.Add(2 * earlyCacheTTL) // old, but under earlyOldMax
		mu.Unlock()
		down.Store(true)
		type res struct {
			n   int
			err error
		}
		out := make(chan res, 2)
		ask := func() {
			n, _, err := c.EarlyFailures(context.Background(), "waiter", "one", "abc")
			out <- res{n, err}
		}
		go ask() // the reader
		<-started
		go ask() // a waiter for that read
		synctest.Wait()
		close(release)
		for i := 0; i < 2; i++ {
			if r := <-out; r.err != nil || r.n != 1 {
				t.Fatalf("caller %d: n=%d err=%v, want the old answer", i, r.n, r.err)
			}
		}
	})
}

// An old answer stops standing in for failed reads after earlyOldMax.
func TestEarlyFailuresOldAnswerHasAgeLimit(t *testing.T) {
	var down atomic.Bool
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down.Load():
			http.Error(w, "boom", http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			fmt.Fprint(w, `{"workflow_runs":[{"id":3,"status":"completed","conclusion":"failure","created_at":"2026-11-06T09:00:00Z"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/3/jobs"):
			fmt.Fprint(w, `{"jobs":[{"conclusion":"failure","steps":[]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	c.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	if n, _, err := c.EarlyFailures(context.Background(), "aged", "one", "abc"); err != nil || n != 1 {
		t.Fatalf("first: n=%d err=%v", n, err)
	}
	mu.Lock()
	now = now.Add(earlyOldMax)
	mu.Unlock()
	down.Store(true)
	if _, _, err := c.EarlyFailures(context.Background(), "aged", "one", "abc"); err == nil {
		t.Fatal("an answer older than earlyOldMax still stood in for a failed read")
	}
}

// #2233: kept answers belong to one Client. Two Clients at the same base
// URL (test servers given the same address in turn) never see each other's
// answers; one Client, as the server makes and hands to every caller,
// keeps one answer for all of them.
func TestKeptAnswersPerClient(t *testing.T) {
	t.Parallel()
	host := func(check string, reads *atomic.Int32) *httptest.Server {
		return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			switch r.URL.Path {
			case "/repos/o/r/rules/branches/main":
				fmt.Fprintf(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":%q}]}}]`, check)
			case "/repos/o/r/branches/main":
				fmt.Fprint(w, `{"protected":false}`)
			default:
				http.NotFound(w, r)
			}
		}))
	}
	var readsA, readsB atomic.Int32
	a, b := host("from-a", &readsA), host("from-b", &readsB)
	defer a.Close()
	defer b.Close()
	// Both Clients name a's address; the second one's requests reach b,
	// as when b is given the address a had.
	tr := githubtest.HTTP(b).Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, b.Listener.Addr().String())
	}
	toB := &http.Client{Transport: tr}
	ca := &Client{BaseURL: a.URL, HTTP: githubtest.HTTP(a)}
	cb := &Client{BaseURL: a.URL, HTTP: toB}
	ctx := context.Background()
	for i := 0; i < 3; i++ { // callers sharing the one Client
		got, err := ca.requiredCheckApps(ctx, "o", "r", "main")
		if err != nil || len(got) != 1 || got["from-a"] == nil {
			t.Fatalf("a, call %d: %v, %v", i, got, err)
		}
	}
	if n := readsA.Load(); n != 2 {
		t.Fatalf("a read %d times for 3 calls; want 2 (one answer kept)", n)
	}
	got, err := cb.requiredCheckApps(ctx, "o", "r", "main")
	if err != nil || len(got) != 1 || got["from-b"] == nil {
		t.Fatalf("b: %v, %v; want b's own answer, not a's kept one", got, err)
	}
	if first, again, other := ca.kept(), ca.kept(), cb.kept(); first == other || first != again {
		t.Fatal("two Clients share kept answers, or one Client has two")
	}
}
