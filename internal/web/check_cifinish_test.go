package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// noRunNotes is github.NoRunNotes in memory, for one repository.
type noRunNotes struct {
	mu   sync.Mutex
	apps map[int64]github.NoRunApp
}

func (n *noRunNotes) NoRunApps(context.Context, string) ([]github.NoRunApp, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []github.NoRunApp
	for _, a := range n.apps {
		out = append(out, a)
	}
	return out, nil
}

func (n *noRunNotes) NoteNoRunApps(_ context.Context, _ string, apps []github.NoRunApp) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.apps == nil {
		n.apps = map[int64]github.NoRunApp{}
	}
	for _, a := range apps {
		n.apps[a.ID] = a
	}
	return nil
}

func (n *noRunNotes) ClearNoRunApps(_ context.Context, _ string, ids []int64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range ids {
		delete(n.apps, id)
	}
	return nil
}

func (n *noRunNotes) has(id int64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.apps[id]
	return ok
}

// emptySuiteSite is mergeSite whose head (green CI, one check run) also
// has a check suite from the app "Cloudflare Pages" (ID 7), queued with no
// check runs, made at the time suiteMade gives; the GitHub client and the
// server share clock. summary gives the last posted check's summary.
func emptySuiteSite(t *testing.T, clock func() time.Time, suiteMade func() time.Time) (*Server, *prHost, *noRunNotes, func() string) {
	t.Helper()
	_, app, h := mergeSite(t)
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.NoStartupChecks = true
	app.Now = clock
	var mu sync.Mutex
	var summary string
	wrap := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/abc123/check-suites"):
			fmt.Fprintf(w, `{"total_count":1,"check_suites":[{"status":"queued","created_at":%q,"latest_check_runs_count":0,"app":{"id":7,"slug":"cloudflare-pages","name":"Cloudflare Pages"}}]}`,
				suiteMade().Format(time.RFC3339))
			return
		case r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/check-runs"):
			body, _ := io.ReadAll(r.Body)
			var run struct{ Output struct{ Summary string } }
			json.Unmarshal(body, &run)
			mu.Lock()
			summary = run.Output.Summary
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		h.serve(w, r)
	}))
	t.Cleanup(wrap.Close)
	app.GitHub.BaseURL, app.GitHub.HTTP, app.GitHub.Now = wrap.URL, githubtest.HTTP(wrap), clock
	notes := &noRunNotes{}
	app.GitHub.KeepNoRunApps(notes)
	return app, h, notes, func() string { mu.Lock(); defer mu.Unlock(); return summary }
}

// #169: a head whose CI checks all finished, where only an app's empty
// check suite is left (the app builds nothing on this push), turns green
// exactly when that suite stops counting: the check is queued for then,
// with no event and no retry. That app is then noted, so on the next
// commit the check is green at once, and its summary names the app not
// waited for.
func TestMergeCheckTurnsGreenWhenTheEmptySuiteStopsCounting(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 19, 16, 18, 29, 0, time.UTC)
	now := t0.Add(5 * time.Minute) // CI finished; the empty suite is 5 minutes old
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	set := func(at time.Time) { mu.Lock(); now = at; mu.Unlock() }
	made := t0
	app, h, notes, summary := emptySuiteSite(t, clock, func() time.Time { mu.Lock(); defer mu.Unlock(); return made })
	h.statuses = `{"state":"success","total_count":0}`
	last := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.posted) == 0 {
			return ""
		}
		return h.posted[len(h.posted)-1]
	}

	// While it counts, the check names the app it waits for (#270).
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || !strings.HasSuffix(last(), "Waiting up to 10 min for Cloudflare Pages to start (no checks from it yet)") {
		t.Fatalf("with the empty suite counting: posted %q", last())
	}
	end := t0.Add(10 * time.Minute)
	if got := app.takeReady(end.Add(-time.Second)); len(got) != 0 {
		t.Fatalf("taken %+v before the empty suite stops counting", got)
	}
	set(end)
	got := app.takeReady(end)
	if len(got) != 1 || got[0].pr != 42 {
		t.Fatalf("taken %+v when the empty suite stops counting, want #42", got)
	}
	app.checkWorker(context.Background(), got[0])
	if strings.Contains(last(), "Waiting for CI") {
		t.Fatalf("after the wait ended: posted %q, want CI green", last())
	}
	if !notes.has(7) {
		t.Fatal("the app whose suite stayed empty wasn't noted")
	}
	if strings.Contains(summary(), "Not waited for") {
		t.Fatalf("summary names an app not waited for on the first commit: %q", summary())
	}

	// The next commit: the app's new empty suite isn't waited for.
	mu.Lock()
	made = now.Add(time.Minute)
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	h.mu.Lock()
	h.posted = nil
	h.mu.Unlock()
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if p := last(); p == "" || strings.Contains(p, "Waiting for CI") {
		t.Fatalf("a noted app's empty suite: posted %q, want CI green at once", p)
	}
	if s := summary(); !strings.Contains(s, "**Not waited for:** Cloudflare Pages") {
		t.Fatalf("summary %q doesn't name the app not waited for", s)
	}
}

// In requests mode the queue's job is woken for when the empty suite stops
// counting (Scheduler.WakeAt), and a check queued sooner keeps its time.
func TestSuiteWaitWakesTheQueueJob(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 19, 16, 18, 29, 0, time.UTC)
	now := t0.Add(3 * time.Minute)
	app, h, _, _ := emptySuiteSite(t, func() time.Time { return now }, func() time.Time { return t0 })
	h.statuses = `{"state":"success","total_count":0}`
	app.Background = duework.Requests
	mem := newMemDueWork()
	far := now.Add(time.Hour)
	mem.pairs[[2]string{checkQueueJob, ""}] = &store.DuePair{Job: checkQueueJob, Next: far}
	d, err := duework.New(mem, duework.Options{Holder: "test-copy", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range app.CheckJobs(func(context.Context) ([]string, error) { return nil, nil }) {
		if j.Name == checkQueueJob {
			if err := d.Register(j); err != nil {
				t.Fatal(err)
			}
		}
	}
	app.Due = d
	app.runCheck(context.Background(), "acme/app", 42, 0)
	end := t0.Add(10 * time.Minute)
	mem.mu.Lock()
	next := mem.pairs[[2]string{checkQueueJob, ""}].Next
	mem.mu.Unlock()
	if !next.Equal(end) {
		t.Fatalf("the queue job is due at %v, want %v (when the empty suite stops counting)", next, end)
	}
	q := app.queue()
	q.mu.Lock()
	j := q.due[checkKey("acme/app", 42)]
	q.mu.Unlock()
	if !j.at.Equal(end) {
		t.Fatalf("the check is queued for %v, want %v", j.at, end)
	}

	// A check queued sooner (an event) keeps its time.
	soon := now.Add(time.Second)
	q.mu.Lock()
	q.due[checkKey("acme/app", 42)] = checkJob{repo: "acme/app", pr: 42, at: soon, first: now}
	q.mu.Unlock()
	app.suiteWaitWake(context.Background(), "acme/app", 42, "abc123")
	q.mu.Lock()
	j = q.due[checkKey("acme/app", 42)]
	q.mu.Unlock()
	if !j.at.Equal(soon) {
		t.Fatalf("a sooner check moved to %v, want %v", j.at, soon)
	}
}
