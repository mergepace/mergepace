package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
)

// The sweep over the code host queues the open agent pull requests of each
// repository (a person's and a fork's are left out), lists at most
// checkSweep repositories a round, the next ones the round after, and
// skips a repository whose listing fails.
func TestSweepOpenPullsQueuesAgentPulls(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	listed := map[string]int{}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls")
		mu.Lock()
		listed[repo]++
		mu.Unlock()
		if repo == "acme/down" {
			http.Error(w, `{"message":"boom"}`, http.StatusBadGateway)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			io.WriteString(w, `[]`)
			return
		}
		same := `"head":{"ref":"%s","repo":{"full_name":"` + repo + `"}},"base":{"ref":"main","repo":{"full_name":"` + repo + `"}}`
		io.WriteString(w, `[`+
			`{"number":1,"user":{"login":"octo"},`+fmt.Sprintf(same, "claude/x")+`},`+
			`{"number":2,"user":{"login":"octo"},`+fmt.Sprintf(same, "fix-typo")+`},`+
			`{"number":3,"user":{"login":"octo"},"head":{"ref":"claude/y","repo":{"full_name":"evil/app"}},"base":{"ref":"main","repo":{"full_name":"`+repo+`"}}}]`)
	}))
	defer gh.Close()
	key := testAppKey(t)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	app.App = ghapp.New(99, key, "http://unused.invalid")
	due := func() []string {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		var out []string
		for k := range q.due {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	next, queued := newRound(app).sweepOpenPulls(context.Background(), []string{"acme/app", "acme/down", "acme/web"}, 0, 0)
	if queued != 2 || next != 0 {
		t.Fatalf("queued %d, next %d; want 2, 0", queued, next)
	}
	if got := strings.Join(due(), ","); got != "acme/app#1,acme/web#1" {
		t.Fatalf("queued %s, want each repository's agent pull request only", got)
	}

	// More repositories than one round lists: the next round goes on
	// where this one stopped.
	repos := make([]string, checkSweep+5)
	for i := range repos {
		repos[i] = fmt.Sprintf("acme/r%03d", i)
	}
	mu.Lock()
	clear(listed)
	mu.Unlock()
	next, _ = newRound(app).sweepOpenPulls(context.Background(), repos, 0, 0)
	if next != checkSweep {
		t.Fatalf("next round starts at %d, want %d", next, checkSweep)
	}
	mu.Lock()
	n := len(listed)
	mu.Unlock()
	if n != checkSweep {
		t.Fatalf("one round listed %d repositories, want %d", n, checkSweep)
	}
}

// sweepFixture is a code host whose repositories have open[repo] agent
// pull requests, numbered from 1, each with head "s<number>" unless
// setHead("repo#number", head) changed it, and an app sweeping it.
func sweepFixture(t *testing.T, open map[string]int) (app *Server, taken func() []int, setHead func(key, head string)) {
	t.Helper()
	var mu sync.Mutex
	heads := map[string]string{}
	setHead = func(k, h string) {
		mu.Lock()
		defer mu.Unlock()
		heads[k] = h
	}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls")
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		mu.Lock()
		defer mu.Unlock()
		var items []string
		for n := (page-1)*100 + 1; n <= min(page*100, open[repo]); n++ {
			head := fmt.Sprintf("s%d", n)
			if h, ok := heads[fmt.Sprintf("%s#%d", repo, n)]; ok {
				head = h
			}
			items = append(items, fmt.Sprintf(`{"number":%d,"user":{"login":"octo"},"head":{"ref":"claude/x%d","sha":"%s","repo":{"full_name":"%s"}},"base":{"ref":"main","repo":{"full_name":"%s"}}}`, n, n, head, repo, repo))
		}
		io.WriteString(w, "["+strings.Join(items, ",")+"]")
	}))
	t.Cleanup(gh.Close)
	key := testAppKey(t)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	app.App = ghapp.New(99, key, "http://unused.invalid")
	// taken empties the queue and says which pull requests it held.
	taken = func() []int {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		var out []int
		for _, j := range q.due {
			out = append(out, j.pr)
		}
		clear(q.due)
		slices.Sort(out)
		return out
	}
	return app, taken, setHead
}

// A repository with more agent pull requests than a round queues keeps its
// place: the next rounds queue the rest, so none is left out for good.
func TestSweepOpenPullsKeepsItsPlace(t *testing.T) {
	t.Parallel()

	app, taken, _ := sweepFixture(t, map[string]int{"acme/big": checkSweep + 50})
	repos := []string{"acme/big"}
	if _, queued := newRound(app).sweepOpenPulls(context.Background(), repos, 0, 0); queued != checkSweep {
		t.Fatalf("round 1 queued %d, want %d", queued, checkSweep)
	}
	if got := taken(); got[0] != 1 || got[len(got)-1] != checkSweep {
		t.Fatalf("round 1 queued %d..%d, want 1..%d", got[0], got[len(got)-1], checkSweep)
	}
	newRound(app).sweepOpenPulls(context.Background(), repos, 0, 0)
	got := taken()
	if !slices.Contains(got, checkSweep+1) || !slices.Contains(got, checkSweep+50) {
		t.Fatalf("round 2 left out the rest: %d queued, from %v", len(got), got[len(got)-3:])
	}
	// Once fully queued, its place is forgotten.
	app2, taken2, _ := sweepFixture(t, map[string]int{"acme/a": 3})
	newRound(app2).sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken2(); len(got) != 3 {
		t.Fatalf("queued %v, want all three", got)
	}
	q := app2.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.sweepPos) != 0 {
		t.Fatalf("places kept: %v", q.sweepPos)
	}
}

// An agent pull request whose check keeps failing on the same head is
// queued less and less often; a new head, or a check no longer failing,
// queues it every round again.
func TestSweepOpenPullsBacksOffFailing(t *testing.T) {
	t.Parallel()

	app, taken, setHead := sweepFixture(t, map[string]int{"acme/a": 2})
	q := app.queue()
	fail := func(head string) {
		q.mu.Lock()
		q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, key: head + "|completed|failure|x", status: "failure", at: time.Now()}
		q.mu.Unlock()
	}
	fail("s1")
	var rounds []bool // whether #1 was queued, each round
	for range 12 {
		newRound(app).sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
		got := taken()
		if !slices.Contains(got, 2) {
			t.Fatalf("#2 (not failing) left out: %v", got)
		}
		rounds = append(rounds, slices.Contains(got, 1))
	}
	want := []bool{true, false, true, false, false, false, true, false, false, false, false, false}
	if !slices.Equal(rounds[:len(want)], want) {
		t.Fatalf("#1 queued %v, want %v", rounds, want)
	}
	// A new head: queued at once.
	setHead("acme/a#1", "s1b")
	newRound(app).sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken(); !slices.Contains(got, 1) {
		t.Fatalf("new head not queued: %v", got)
	}
	// Green again: every round, and nothing kept.
	q.mu.Lock()
	q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, key: "s1b|completed|success|x", status: "success", at: time.Now()}
	q.mu.Unlock()
	for range 2 {
		newRound(app).sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
		if got := taken(); !slices.Contains(got, 1) {
			t.Fatalf("green #1 not queued: %v", got)
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.sweepFails) != 0 {
		t.Fatalf("backoff kept: %v", q.sweepFails)
	}
}

// A failing pull request the round's cap cuts off isn't backed off for
// that round: its backoff moves on only when it is really queued.
func TestSweepBackoffOnlyWhenQueued(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 2})
	q := app.queue()
	q.mu.Lock()
	q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, key: "s1|completed|failure|x", status: "failure", at: time.Now()}
	q.mu.Unlock()
	prs := []github.PullRequest{{Number: 2}, {Number: 1}}
	prs[0].Head.SHA, prs[1].Head.SHA = "s2", "s1"
	backoff := func() sweepFail {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.sweepFails["acme/a"][1]
	}
	due, next := app.sweepDue("acme/a", neutral(prs))
	if done, cut := app.queueSwept("acme/a", due, 1, next); done != 1 || !cut {
		t.Fatalf("queued %d, cut %v", done, cut)
	}
	if f := backoff(); f.fails != 0 || f.wait != 0 {
		t.Fatalf("cut off but backed off: %+v", f)
	}
	due, next = app.sweepDue("acme/a", neutral(prs))
	if done, _ := app.queueSwept("acme/a", due, 2, next); done != 2 {
		t.Fatalf("queued %d, want both", done)
	}
	if f := backoff(); f.fails != 1 || f.wait != 1 || f.head != "s1" {
		t.Fatalf("queued but not backed off: %+v", f)
	}
}

// The open pull request sweep skips a pull request whose check was
// decided here on its listed head within half a round; one decided longer
// ago, or on another head, is queued.
func TestSweepSkipsJustDecided(t *testing.T) {
	t.Parallel()

	app, taken, _ := sweepFixture(t, map[string]int{"acme/a": 4})
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	q := app.queue()
	q.mu.Lock()
	for pr, c := range map[int]struct {
		head string
		ago  time.Duration
	}{1: {"s1", 2 * time.Minute}, 2: {"s2", 4 * time.Hour}, 3: {"old", 2 * time.Minute}} {
		at := now.Add(-c.ago)
		q.last[checkKey("acme/a", pr)] = postedCheck{repo: "acme/a", pr: pr, head: c.head, key: c.head + "|in_progress||x", status: "in_progress", at: at, decided: at}
	}
	q.mu.Unlock()
	newRound(app).sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken(); !slices.Equal(got, []int{2, 3, 4}) {
		t.Fatalf("queued %v, want [2 3 4] (#1 was just checked on its head; #2's check is older than the backstop)", got)
	}
	// Half a round is the server's CheckEvery when set. #1 was checked
	// since its last event, so it is queued again only after a new event.
	app.queueCheck("acme/a", 1)
	app.CheckEvery = time.Minute
	newRound(app).sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken(); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Fatalf("with a 1-minute round: queued %v, want all four", got)
	}
}

// A result decided again but not posted (unchanged) counts as just decided
// for the sweep.
func TestSweepSkipsUnchangedRecheck(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "", "")
	var mu sync.Mutex
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	move := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("not posted (wait %v)", wait)
	}
	move(5 * time.Minute)
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("second check: wait %v", wait)
	}
	h.mu.Lock()
	posts := len(h.posted)
	h.mu.Unlock()
	if posts != 1 {
		t.Fatalf("%d posts, want 1 (the result didn't change)", posts)
	}
	move(5 * time.Minute) // 10 minutes after the post, 5 after the last decision
	p := github.PullRequest{Number: 42}
	p.Head.SHA = "abc123"
	if due, _ := app.sweepDue("acme/app", neutral([]github.PullRequest{p})); len(due) != 0 {
		t.Fatal("queued a pull request decided 5 minutes ago on its head")
	}
	move(3 * time.Hour)
	if due, _ := app.sweepDue("acme/app", neutral([]github.PullRequest{p})); len(due) != 1 {
		t.Fatal("not queued 3 hours after its last decision")
	}
}
