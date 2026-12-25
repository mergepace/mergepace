package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/pace"
)

func TestRunsBetweenQueriesEachDay(t *testing.T) {
	from := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	to := from.Add(48 * time.Hour)
	var days []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		day := r.URL.Query().Get("created")
		days = append(days, day)
		created := day + "T13:00:00Z"
		fmt.Fprintf(w, `{"workflow_runs":[{"id":1,"name":"ci","created_at":%q,"updated_at":%q}]}`, created, created)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	runs, err := c.RunsBetween(context.Background(), "o", "r", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 3 {
		t.Fatalf("queried days %v, want 3", days)
	}
	// 29th 13:00 and 30th 13:00 are inside; 31st 13:00 is after 'to' (31st 12:00).
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
}

func TestRunDecodesHTMLURL(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"workflow_runs":[{"id":1,"name":"ci","html_url":"https://git.example/o/r/actions/runs/1","created_at":"2026-10-29T13:00:00Z"}]}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	runs, err := c.RunsBetween(context.Background(), "o", "r", time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC), time.Date(2026, 10, 29, 20, 0, 0, 0, time.UTC))
	if err != nil || len(runs) != 1 || runs[0].HTMLURL != "https://git.example/o/r/actions/runs/1" {
		t.Fatalf("got %+v, %v; want the run with its html_url", runs, err)
	}
}

// The run from #852: every test step passed, then the runner was lost
// while "Post Run actions/setup-go" was running.
const lostRunnerJobs = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[
	{"name":"Set up job","status":"completed","conclusion":"success"},
	{"name":"Format","status":"completed","conclusion":"success"},
	{"name":"Vet","status":"completed","conclusion":"success"},
	{"name":"Test","status":"completed","conclusion":"success"},
	{"name":"Build","status":"completed","conclusion":"success"},
	{"name":"Post Run actions/setup-go","status":"in_progress","conclusion":null},
	{"name":"Complete job","status":"queued","conclusion":null}]}]}`

func TestRunnerLost(t *testing.T) {
	cases := []struct {
		name, body string
		status     int
		want       bool
		wantErr    bool
	}{
		{name: "lost runner, test steps green", body: lostRunnerJobs, want: true},
		{name: "a step failed", body: `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[
			{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"failure"},{"status":"in_progress"}]}]}`},
		{name: "a step was cancelled", body: `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[
			{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"cancelled"},{"status":"in_progress"}]}]}`},
		{name: "timed out while running (a hung test)", body: `{"total_count":1,"jobs":[{"status":"completed","conclusion":"timed_out","steps":[
			{"status":"completed","conclusion":"success"},{"status":"in_progress"}]}]}`},
		{name: "failed with nothing running", body: `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[
			{"status":"completed","conclusion":"success"}]}]}`},
		{name: "no step ran", body: `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"status":"queued"}]}]}`},
		{name: "another job failed", body: `{"total_count":2,"jobs":[
			{"status":"completed","conclusion":"failure","steps":[{"status":"completed","conclusion":"success"},{"status":"in_progress"}]},
			{"status":"completed","conclusion":"failure","steps":[{"status":"completed","conclusion":"failure"}]}]}`},
		{name: "other jobs passed or skipped", want: true, body: `{"total_count":3,"jobs":[
			{"status":"completed","conclusion":"failure","steps":[{"status":"completed","conclusion":"success"},{"status":"in_progress"}]},
			{"status":"completed","conclusion":"success","steps":[]},
			{"status":"completed","conclusion":"skipped","steps":[]}]}`},
		{name: "no jobs", body: `{"total_count":0,"jobs":[]}`},
		{name: "more jobs than one page", body: strings.Replace(lostRunnerJobs, `"total_count":1`, `"total_count":101`, 1)},
		{name: "steps can't be read", status: http.StatusNotFound, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				if tc.status != 0 {
					http.Error(w, `{"message":"Not Found"}`, tc.status)
					return
				}
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			got, err := c.RunnerLost(context.Background(), "o", "r", 42371149847, 2)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("got %v, %v; want %v (error %v)", got, err, tc.want, tc.wantErr)
			}
			if path != "/repos/o/r/actions/runs/42371149847/attempts/2/jobs" {
				t.Fatalf("read %s, want the attempt's jobs", path)
			}
		})
	}
}

func TestRunnerWaits(t *testing.T) {
	t.Parallel()
	var runsQuery string
	var jobPaths []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/actions/runs":
			runsQuery = r.URL.Query().Get("created")
			fmt.Fprint(w, `{"workflow_runs":[{"id":1,"created_at":"2026-11-17T12:00:00Z"},{"id":2,"created_at":"2026-11-17T12:00:00Z"}]}`)
		case "/repos/o/r/actions/runs/1/jobs":
			jobPaths = append(jobPaths, r.URL.Path)
			fmt.Fprint(w, `{"jobs":[
				{"status":"completed","created_at":"2026-11-17T12:00:00Z","started_at":"2026-11-17T12:03:00Z"},
				{"status":"queued","created_at":"2026-11-17T12:05:00Z","started_at":"2026-11-17T12:05:00Z"},
				{"status":"waiting","created_at":"2026-11-17T12:05:00Z","started_at":null}]}`)
		case "/repos/o/r/actions/runs/2/jobs":
			jobPaths = append(jobPaths, r.URL.Path)
			fmt.Fprint(w, `{"jobs":[{"status":"in_progress","created_at":"2026-11-17T12:06:00Z","started_at":"2026-11-17T12:06:10Z"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	since := time.Date(2026, 11, 17, 11, 45, 0, 0, time.UTC)
	got, err := c.RunnerWaits(context.Background(), "o", "r", since)
	if err != nil {
		t.Fatal(err)
	}
	// Two hours back in all: older runs may still wait.
	if runsQuery != ">=2026-11-17T10:15:00Z" {
		t.Errorf("runs asked for created=%q", runsQuery)
	}
	if len(got) != 3 {
		t.Fatalf("got %d jobs, want 3 (the waiting job isn't waiting for a runner): %+v", len(got), got)
	}
	if !got[0].Started.Equal(time.Date(2026, 11, 17, 12, 3, 0, 0, time.UTC)) {
		t.Errorf("first job started %v", got[0].Started)
	}
	if !got[1].Started.IsZero() {
		t.Errorf("a queued job must have no start, got %v", got[1].Started)
	}
}

func TestRunnerWaitsErrors(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/actions/runs" {
			fmt.Fprint(w, `{"workflow_runs":[{"id":1,"created_at":"2026-11-17T12:00:00Z"}]}`)
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	if got, err := c.RunnerWaits(context.Background(), "o", "r", time.Date(2026, 11, 17, 11, 45, 0, 0, time.UTC)); err == nil {
		t.Fatalf("jobs that can't be read must be an error, got %v", got)
	}
}

// memFeed is a RunFeed in memory, as the database keeps it: newest first,
// a newer copy replaces an older one, events note their time.
type memFeed struct {
	mu             sync.Mutex
	runs           map[int64]Run
	jobs           map[int64]CIJob
	runsAt, jobsAt time.Time
	fail           bool
}

func (f *memFeed) SaveRuns(_ context.Context, _ string, runs []Run, event bool, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("down")
	}
	if f.runs == nil {
		f.runs = map[int64]Run{}
	}
	for _, r := range runs {
		if old, ok := f.runs[r.ID]; ok && (r.RunAttempt < old.RunAttempt || r.RunAttempt == old.RunAttempt && r.UpdatedAt.Before(old.UpdatedAt)) {
			continue
		}
		f.runs[r.ID] = r
	}
	if event && at.After(f.runsAt) {
		f.runsAt = at
	}
	return nil
}

func (f *memFeed) SaveJobs(_ context.Context, _ string, jobs []CIJob, event bool, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("down")
	}
	if f.jobs == nil {
		f.jobs = map[int64]CIJob{}
	}
	rank := map[string]int{"in_progress": 1, "completed": 2}
	for _, j := range jobs {
		if old, ok := f.jobs[j.ID]; ok && rank[j.Status] < rank[old.Status] {
			continue
		}
		f.jobs[j.ID] = j
	}
	if event && at.After(f.jobsAt) {
		f.jobsAt = at
	}
	return nil
}

func (f *memFeed) Runs(context.Context, string) ([]Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("down")
	}
	var out []Run
	for _, r := range f.runs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Run) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})
	return out, nil
}

func (f *memFeed) Jobs(_ context.Context, _ string, ids []int64) ([]CIJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("down")
	}
	var out []CIJob
	for _, j := range f.jobs {
		if slices.Contains(ids, j.RunID) {
			out = append(out, j)
		}
	}
	slices.SortFunc(out, func(a, b CIJob) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *memFeed) LastEvents(context.Context, string) (time.Time, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return time.Time{}, time.Time{}, errors.New("down")
	}
	return f.runsAt, f.jobsAt, nil
}

// ciHost serves runs and jobs as GitHub lists them, from what it is
// given, counting the calls.
type ciHost struct {
	mu    sync.Mutex
	runs  []Run   // newest first
	jobs  []CIJob // in order
	calls int
}

func (h *ciHost) set(runs []Run, jobs []CIJob) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs, h.jobs = runs, jobs
}

func (h *ciHost) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

func (h *ciHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	if r.URL.Path == "/repos/o/r/actions/runs" {
		var out []Run
		for _, run := range h.runs {
			if b := r.URL.Query().Get("branch"); b != "" && (run.HeadBranch != b || run.Event != "push") {
				continue
			}
			if c := strings.TrimPrefix(r.URL.Query().Get("created"), ">="); c != "" {
				if since, _ := time.Parse(time.RFC3339, c); run.CreatedAt.Before(since) {
					continue
				}
			}
			out = append(out, run)
		}
		json.NewEncoder(w).Encode(map[string]any{"workflow_runs": out})
		return
	}
	var id, attempt int64
	if _, err := fmt.Sscanf(r.URL.Path, "/repos/o/r/actions/runs/%d/attempts/%d/jobs", &id, &attempt); err == nil {
		var out []CIJob
		for _, j := range h.jobs {
			if j.RunID == id && int64(j.RunAttempt) == attempt {
				out = append(out, j)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(out), "jobs": out})
		return
	}
	http.NotFound(w, r)
}

// #3500: with workflow run and workflow job events arriving, the runner
// wait comes from the runs and jobs kept from them, the same as GitHub's
// lists give, with no call; without events GitHub is read at most once
// every EventsFresh (the backstop), and its answer fills the feed.
func TestRunnerWaitsFromEvents(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	at := func(m int) *time.Time { v := t0.Add(time.Duration(m) * time.Minute); return &v }
	run := func(id int64, attempt, m int) Run {
		return Run{ID: id, RunAttempt: attempt, Name: "ci", HeadBranch: "main", Event: "push", Status: "in_progress", CreatedAt: *at(m), UpdatedAt: *at(m)}
	}
	host := &ciHost{}
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	advance := func(d time.Duration) { now.Add(int64(d)) }
	feed := &memFeed{}
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clock}
	c.KeepRuns(feed)
	plain := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)} // today's reads
	ctx := context.Background()
	since := func() time.Time { return clock().Add(-30 * time.Minute) }

	// Before any event: GitHub is read (runs, then each run's jobs), and
	// the answer fills the feed.
	host.set([]Run{run(1, 1, -5)}, []CIJob{{ID: 10, RunID: 1, RunAttempt: 1, Status: "in_progress", CreatedAt: *at(-5), StartedAt: at(-4)}})
	got, err := c.RunnerWaits(ctx, "o", "r", since())
	if err != nil || len(got) != 1 || !got[0].Started.Equal(*at(-4)) {
		t.Fatalf("first read = %+v, %v", got, err)
	}
	if host.count() != 2 || len(feed.runs) != 1 || len(feed.jobs) != 1 {
		t.Fatalf("calls %d, feed %d runs %d jobs; want 2 calls and the answer kept", host.count(), len(feed.runs), len(feed.jobs))
	}
	// No events: within EventsFresh the kept answer is reused, after it
	// GitHub is read once again.
	advance(6 * time.Minute)
	if _, err := c.RunnerWaits(ctx, "o", "r", since()); err != nil || host.count() != 2 {
		t.Fatalf("no events within %v: calls %d, %v; want no new call", EventsFresh, host.count(), err)
	}
	advance(5 * time.Minute)
	if _, err := c.RunnerWaits(ctx, "o", "r", since()); err != nil || host.count() != 4 {
		t.Fatalf("no events after %v: calls %d, %v; want one read again", EventsFresh, host.count(), err)
	}

	// Events: a re-run of run 1 and a new run 2, their jobs queued,
	// started and finished, some delivered late. GitHub has the same.
	advance(time.Minute)
	r1 := run(1, 2, -12)
	r1.UpdatedAt = *at(11)
	r2 := run(2, 1, 9)
	jobs := []CIJob{
		{ID: 20, RunID: 1, RunAttempt: 2, Status: "completed", Conclusion: "success", CreatedAt: *at(8), StartedAt: at(10), CompletedAt: at(11)},
		{ID: 21, RunID: 1, RunAttempt: 2, Status: "queued", CreatedAt: *at(8), StartedAt: at(8)},
		{ID: 30, RunID: 2, RunAttempt: 1, Status: "in_progress", CreatedAt: *at(9), StartedAt: at(11)},
		{ID: 31, RunID: 2, RunAttempt: 1, Status: "waiting", CreatedAt: *at(9)},
	}
	host.set([]Run{r2, r1}, append([]CIJob{{ID: 10, RunID: 1, RunAttempt: 1, Status: "completed", CreatedAt: *at(-5), StartedAt: at(-4)}}, jobs...))
	for _, r := range []Run{r1, r2} {
		if err := c.NoteRunEvent(ctx, "o", "r", r); err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range []CIJob{jobs[0], {ID: 20, RunID: 1, RunAttempt: 2, Status: "queued", CreatedAt: *at(8)}, jobs[1], jobs[2], jobs[3]} {
		if err := c.NoteJobEvent(ctx, "o", "r", j); err != nil {
			t.Fatal(err)
		}
	}
	calls := host.count()
	want, err := plain.RunnerWaits(ctx, "o", "r", since())
	if err != nil {
		t.Fatal(err)
	}
	calls = host.count() - calls
	// Past EventsFresh since the last read, so only the events can
	// answer: no call.
	advance(9*time.Minute + 30*time.Second)
	before := host.count()
	got, err = c.RunnerWaits(ctx, "o", "r", since().Add(-10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if host.count() != before {
		t.Fatalf("with events arriving: %d calls, want none", host.count()-before)
	}
	key := func(w []pace.JobWait) []string {
		var out []string
		for _, x := range w {
			out = append(out, x.Created.Format(time.RFC3339)+" "+x.Started.Format(time.RFC3339))
		}
		slices.Sort(out)
		return out
	}
	if !reflect.DeepEqual(key(got), key(want)) || len(want) != 3 || calls != 3 {
		t.Fatalf("from events = %v, GitHub's reads (%d calls) = %v", key(got), calls, key(want))
	}

	// Job events stop for EventsFresh (run events still arrive): GitHub
	// is read again.
	advance(EventsFresh)
	if err := c.NoteRunEvent(ctx, "o", "r", r2); err != nil {
		t.Fatal(err)
	}
	before = host.count()
	if _, err := c.RunnerWaits(ctx, "o", "r", since()); err != nil || host.count() == before {
		t.Fatalf("job events stopped: calls %d, %v; want GitHub read", host.count()-before, err)
	}
}

// #3500: main's runs come from the runs kept from workflow run events
// while they arrive; GitHub is read when they stop, when the last read
// is an hour old, when the feed can't be read, and when the kept runs
// may be missing older ones.
func TestBranchRunsFromEvents(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	run := func(id int64, branch, event string, m int) Run {
		at := t0.Add(time.Duration(m) * time.Minute)
		return Run{ID: id, RunAttempt: 1, Name: "ci", HeadBranch: branch, Event: event, Status: "completed", Conclusion: "success", CreatedAt: at, UpdatedAt: at}
	}
	host := &ciHost{}
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	advance := func(d time.Duration) { now.Add(int64(d)) }
	feed := &memFeed{}
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clock}
	c.KeepRuns(feed)
	ctx := context.Background()
	ids := func(runs []Run) []int64 {
		var out []int64
		for _, r := range runs {
			out = append(out, r.ID)
		}
		return out
	}
	read := func(want ...int64) {
		t.Helper()
		got, err := c.BranchRuns(ctx, "o", "r", "main", 2)
		if err != nil || !reflect.DeepEqual(ids(got), want) {
			t.Fatalf("BranchRuns = %v, %v; want %v", ids(got), err, want)
		}
	}
	host.set([]Run{run(2, "main", "push", -2), run(1, "main", "push", -5)}, nil)

	// An event before any read doesn't answer: the feed may lack older
	// runs, so GitHub is read and fills it.
	if err := c.NoteRunEvent(ctx, "o", "r", run(2, "main", "push", -2)); err != nil {
		t.Fatal(err)
	}
	read(2, 1)
	if host.count() != 1 {
		t.Fatalf("calls = %d, want 1", host.count())
	}
	// Events arrive: a new run on main, a pull request's run and another
	// branch's: read from the feed, newest first, no call.
	advance(time.Minute)
	for _, r := range []Run{run(3, "main", "push", 1), run(4, "main", "pull_request", 1), run(5, "other", "push", 1)} {
		if err := c.NoteRunEvent(ctx, "o", "r", r); err != nil {
			t.Fatal(err)
		}
	}
	read(3, 2)
	if host.count() != 1 {
		t.Fatalf("with events arriving: calls = %d, want 1", host.count())
	}
	// A late copy of run 3 (still running) doesn't undo its finish.
	late := run(3, "main", "push", 1)
	late.Status, late.Conclusion, late.UpdatedAt = "in_progress", "", t0
	_ = c.NoteRunEvent(ctx, "o", "r", late)
	if got, _ := c.BranchRuns(ctx, "o", "r", "main", 1); len(got) != 1 || got[0].Status != "completed" {
		t.Fatalf("late copy = %+v", got)
	}

	// Events stop for EventsFresh: GitHub is read (the backstop).
	host.set([]Run{run(3, "main", "push", 1), run(2, "main", "push", -2)}, nil)
	advance(EventsFresh)
	read(3, 2)
	if host.count() != 2 {
		t.Fatalf("events stopped: calls = %d, want 2", host.count())
	}
	// Events again, but the last read is an hour old: read once more.
	advance(feedFillEvery - time.Minute)
	_ = c.NoteRunEvent(ctx, "o", "r", run(3, "main", "push", 1))
	read(3, 2) // the fill is 59 minutes old: the feed answers
	if host.count() != 2 {
		t.Fatalf("fill 59 minutes old: calls = %d, want 2", host.count())
	}
	advance(time.Minute)
	read(3, 2)
	if host.count() != 3 {
		t.Fatalf("fill an hour old: calls = %d, want 3", host.count())
	}
	// The feed can't be read: GitHub is.
	feed.mu.Lock()
	feed.fail = true
	feed.mu.Unlock()
	read(3, 2)
	if host.count() != 4 {
		t.Fatalf("feed down: calls = %d, want 4", host.count())
	}
	feed.mu.Lock()
	feed.fail = false
	feed.mu.Unlock()
	// Fewer of the branch's runs than asked while the feed is at its cap:
	// older ones may have been dropped, so GitHub is read.
	_ = c.NoteRunEvent(ctx, "o", "r", run(3, "main", "push", 1))
	read(3, 2) // fills again (the failed read didn't)
	before := host.count()
	feed.mu.Lock()
	for i := int64(0); i < FeedRunsKept; i++ {
		feed.runs[1000+i] = run(1000+i, "other", "push", 2)
	}
	delete(feed.runs, 1)
	delete(feed.runs, 2)
	feed.mu.Unlock()
	read(3, 2)
	if host.count() != before+1 {
		t.Fatalf("feed at its cap: calls = %d, want %d", host.count(), before+1)
	}
}

// #3500: a run on main still going that has shown nothing (no change, no
// job event) for EventsFresh may have ended in a delivery that never came,
// so GitHub is read (fail closed); a recent job event keeps it live. A
// delivery that can't be kept makes the next read ask GitHub too.
func TestBranchRunsQuietRunReadsGitHub(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	host := &ciHost{}
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	advance := func(d time.Duration) { now.Add(int64(d)) }
	feed := &memFeed{}
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clock}
	c.KeepRuns(feed)
	ctx := context.Background()
	going := Run{ID: 1, RunAttempt: 1, Name: "ci", HeadBranch: "main", Event: "push", Status: "in_progress", CreatedAt: t0, UpdatedAt: t0}
	failed := going
	failed.Status, failed.Conclusion, failed.UpdatedAt = "completed", "failure", t0.Add(20*time.Minute)
	host.set([]Run{going}, nil)
	branch := func() Run {
		t.Helper()
		got, err := c.BranchRuns(ctx, "o", "r", "main", 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("BranchRuns = %+v, %v", got, err)
		}
		return got[0]
	}
	branch() // fills
	// A job of the run started 8 minutes in: the run is live at 15.
	advance(8 * time.Minute)
	started := clock()
	_ = c.NoteJobEvent(ctx, "o", "r", CIJob{ID: 10, RunID: 1, RunAttempt: 1, Status: "in_progress", CreatedAt: t0, StartedAt: &started})
	_ = c.NoteRunEvent(ctx, "o", "r", going)
	advance(7 * time.Minute)
	if r := branch(); r.Status != "in_progress" || host.count() != 1 {
		t.Fatalf("live run: %+v, calls %d; want from the feed", r, host.count())
	}
	// Nothing more for EventsFresh (the end was never delivered): GitHub
	// is read, and tells it failed.
	host.set([]Run{failed}, nil)
	advance(4 * time.Minute)
	_ = c.NoteRunEvent(ctx, "o", "r", Run{ID: 2, RunAttempt: 1, HeadBranch: "fix", Event: "pull_request", Status: "queued", CreatedAt: clock(), UpdatedAt: clock()})
	if r := branch(); r.Conclusion != "failure" || host.count() != 2 {
		t.Fatalf("quiet run: %+v, calls %d; want GitHub's answer", r, host.count())
	}
	// Kept now: the feed answers again.
	if r := branch(); r.Conclusion != "failure" || host.count() != 2 {
		t.Fatalf("after the read: %+v, calls %d", r, host.count())
	}
	// A delivery that can't be kept: GitHub is read next.
	feed.mu.Lock()
	feed.fail = true
	feed.mu.Unlock()
	if err := c.NoteRunEvent(ctx, "o", "r", failed); err == nil {
		t.Fatal("no error keeping a run with the feed down")
	}
	feed.mu.Lock()
	feed.fail = false
	feed.mu.Unlock()
	branch()
	if host.count() != 3 {
		t.Fatalf("after a delivery not kept: calls %d, want 3", host.count())
	}
}

// #3885: a push to the default branch whose workflow run delivery never
// came. Until EventsFresh has passed the kept runs answer (the run may not
// be requested yet); then, with no run kept for the push's head, GitHub is
// read once, and its answer kept. A push whose run arrives in time, or one
// that starts no run, costs no more reads after that.
func TestBranchRunsPushWithoutRunReadsGitHub(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	run := func(id int64, branch, sha string, m int) Run {
		at := t0.Add(time.Duration(m) * time.Minute)
		return Run{ID: id, RunAttempt: 1, Name: "ci", HeadBranch: branch, HeadSHA: sha, Event: "push", Status: "completed", Conclusion: "success", CreatedAt: at, UpdatedAt: at}
	}
	host := &ciHost{}
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clock}
	c.KeepRuns(&memFeed{})
	ctx := context.Background()
	other := int64(100)
	// Events keep arriving (another branch's runs), so the feed is fresh
	// throughout: only the push decides.
	advance := func(d time.Duration) {
		t.Helper()
		now.Add(int64(d))
		other++
		if err := c.NoteRunEvent(ctx, "o", "r", run(other, "other", "x", int(clock().Sub(t0)/time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	read := func(calls int, want ...string) {
		t.Helper()
		got, err := c.BranchRuns(ctx, "o", "r", "main", 2)
		var shas []string
		for _, r := range got {
			shas = append(shas, r.HeadSHA)
		}
		if err != nil || !reflect.DeepEqual(shas, want) || host.count() != calls {
			t.Fatalf("BranchRuns = %v, %v with %d calls; want %v with %d", shas, err, host.count(), want, calls)
		}
	}
	host.set([]Run{run(1, "main", "a", -5)}, nil)
	advance(0)
	read(1, "a") // fills the feed

	// A push of b to main; its run's deliveries never come.
	c.NotePush("o", "r", "main", "b")
	host.set([]Run{run(2, "main", "b", 1), run(1, "main", "a", -5)}, nil)
	advance(EventsFresh - time.Minute)
	read(1, "a") // not yet EventsFresh: the kept runs answer
	advance(time.Minute)
	read(2, "b", "a") // no run for b kept: GitHub is read and fills the feed
	advance(time.Minute)
	read(2, "b", "a") // b's run is kept now: no more reads

	// A push of c whose run arrives: no read.
	c.NotePush("o", "r", "main", "c")
	if err := c.NoteRunEvent(ctx, "o", "r", run(3, "main", "c", 13)); err != nil {
		t.Fatal(err)
	}
	advance(EventsFresh)
	read(2, "c", "b")

	// A push of d that starts no run: GitHub is read once, then no more.
	c.NotePush("o", "r", "main", "d")
	host.set([]Run{run(3, "main", "c", 13), run(2, "main", "b", 1)}, nil)
	advance(EventsFresh)
	read(3, "c", "b")
	advance(time.Minute)
	read(3, "c", "b")

	// A push to another branch, or another repository, changes nothing
	// for main.
	c.NotePush("o", "r", "other", "e")
	c.NotePush("o", "s", "main", "f")
	advance(EventsFresh)
	read(3, "c", "b")

	// Only a pull request's run on the pushed commit is kept: that isn't
	// the push's run, so GitHub is read.
	c.NotePush("o", "r", "main", "g")
	pr := run(99, "feature", "g", 50)
	pr.Event = "pull_request"
	if err := c.NoteRunEvent(ctx, "o", "r", pr); err != nil {
		t.Fatal(err)
	}
	advance(EventsFresh)
	read(4, "c", "b")
}

// #3885: a run or job kept from a stale delivery (a redelivery) doesn't
// make the feed look fresh; a fresh one still does.
func TestStaleEventsDontLookFresh(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	feed := &memFeed{}
	c := &Client{Now: func() time.Time { return t0 }}
	c.KeepRuns(feed)
	ctx := context.Background()
	if err := c.NoteStaleRunEvent(ctx, "o", "r", Run{ID: 1, RunAttempt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := c.NoteStaleJobEvent(ctx, "o", "r", CIJob{ID: 10, RunID: 1, RunAttempt: 1}); err != nil {
		t.Fatal(err)
	}
	runsAt, jobsAt, _ := feed.LastEvents(ctx, "o/r")
	if len(feed.runs) != 1 || len(feed.jobs) != 1 || !runsAt.IsZero() || !jobsAt.IsZero() {
		t.Fatalf("stale: kept %d runs, %d jobs, events at %v, %v; want both kept, no event time", len(feed.runs), len(feed.jobs), runsAt, jobsAt)
	}
	_ = c.NoteRunEvent(ctx, "o", "r", Run{ID: 2, RunAttempt: 1})
	_ = c.NoteJobEvent(ctx, "o", "r", CIJob{ID: 11, RunID: 2, RunAttempt: 1})
	if runsAt, jobsAt, _ = feed.LastEvents(ctx, "o/r"); !runsAt.Equal(t0) || !jobsAt.Equal(t0) {
		t.Fatalf("fresh: events at %v, %v; want %v", runsAt, jobsAt, t0)
	}
}

// pushFeed is a memFeed that is a PushFeed whose pushes can't be kept or
// read (down), as a database that is unreachable for them.
type pushFeed struct {
	*memFeed
	saves, reads atomic.Int32
}

func (f *pushFeed) SavePush(context.Context, string, string, string, time.Time) error {
	f.saves.Add(1)
	return errors.New("down")
}

func (f *pushFeed) Push(context.Context, string, string) (string, time.Time, error) {
	f.reads.Add(1)
	return "", time.Time{}, errors.New("down")
}

func (f *pushFeed) DropPush(context.Context, string, string, string) error { return errors.New("down") }

// #3895: when the PushFeed can't keep or read a push, this copy's own note
// still makes main's runs read from GitHub once, as without a database.
func TestBranchRunsPushFeedDownUsesOwnNote(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	run := func(id int64, branch, sha string, at time.Time) Run {
		return Run{ID: id, RunAttempt: 1, Name: "ci", HeadBranch: branch, HeadSHA: sha, Event: "push", Status: "completed", Conclusion: "success", CreatedAt: at, UpdatedAt: at}
	}
	host := &ciHost{}
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clock}
	feed := &pushFeed{memFeed: &memFeed{}}
	c.KeepRuns(feed)
	ctx := context.Background()
	other := int64(100)
	advance := func(d time.Duration) {
		t.Helper()
		now.Add(int64(d))
		other++
		if err := c.NoteRunEvent(ctx, "o", "r", run(other, "other", "x", clock())); err != nil {
			t.Fatal(err)
		}
	}
	read := func(calls int, want ...string) {
		t.Helper()
		got, err := c.BranchRuns(ctx, "o", "r", "main", 2)
		var shas []string
		for _, r := range got {
			shas = append(shas, r.HeadSHA)
		}
		if err != nil || !reflect.DeepEqual(shas, want) || host.count() != calls {
			t.Fatalf("BranchRuns = %v, %v with %d calls; want %v with %d", shas, err, host.count(), want, calls)
		}
	}
	host.set([]Run{run(1, "main", "a", t0.Add(-time.Hour))}, nil)
	advance(0)
	read(1, "a")

	c.NotePush("o", "r", "main", "b")
	if feed.saves.Load() != 1 {
		t.Fatalf("SavePush called %d times, want 1", feed.saves.Load())
	}
	host.set([]Run{run(2, "main", "b", clock()), run(1, "main", "a", t0.Add(-time.Hour))}, nil)
	advance(EventsFresh)
	read(2, "b", "a")
	advance(time.Minute)
	read(2, "b", "a")
	if feed.reads.Load() == 0 {
		t.Fatal("the PushFeed was never read")
	}
}

func TestFullFillTableDropsOnlyOldest(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	run := Run{ID: 1, RunAttempt: 1, Name: "ci", HeadBranch: "main", HeadSHA: "a", Event: "push", Status: "completed", Conclusion: "success", CreatedAt: t0, UpdatedAt: t0}
	host := &ciHost{}
	host.set([]Run{run}, nil)
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	var now atomic.Int64
	now.Store(t0.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clock}
	c.KeepRuns(&memFeed{})
	ctx := context.Background()
	fill := func(i int) {
		now.Add(int64(time.Millisecond))
		c.fillFeed(ctx, "branch\nmain", "x", fmt.Sprintf("r%d", i), nil, nil)
	}
	for i := 0; i < maxFeedFills-1; i++ {
		fill(i)
	}
	// o/r is filled last but one: the newest but one of a nearly full table.
	if _, err := c.BranchRuns(ctx, "o", "r", "main", 2); err != nil || host.count() != 1 {
		t.Fatalf("first read: %v, %d calls; want 1", err, host.count())
	}
	for i := maxFeedFills; i < maxFeedFills+100; i++ { // crosses the cap
		fill(i)
	}
	c.feedMu.Lock()
	n := len(c.fills)
	_, oldest := c.fills[fillKey("branch\nmain", "x", "r0")]
	c.feedMu.Unlock()
	if n > maxFeedFills || n < maxFeedFills/2 || oldest {
		t.Fatalf("table has %d entries, oldest kept %v; want a bounded table that dropped the oldest", n, oldest)
	}
	now.Add(int64(time.Second))
	// Events keep arriving for o/r, so its kept runs answer while its fill is noted.
	if err := c.NoteRunEvent(ctx, "o", "r", run); err != nil {
		t.Fatal(err)
	}
	if _, err := c.BranchRuns(ctx, "o", "r", "main", 2); err != nil || host.count() != 1 {
		t.Fatalf("after the table filled: %v, %d calls; want still 1", err, host.count())
	}
}

func TestOneRepositoryCannotPushOutOthers(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	c := &Client{Now: func() time.Time { return time.Unix(0, now.Add(int64(time.Second))).UTC() }}
	c.fills = map[string]time.Time{}
	other := fillKey("branch\nmain", "o", "other")
	c.fills[other] = c.Now()
	for i := 0; i < 3*maxFeedFillsPerRepo; i++ {
		k := fillKey(fmt.Sprintf("commit\n%d", i), "o", "busy")
		makeRoom(c.fills, k, func(t time.Time) time.Time { return t })
		c.fills[k] = c.Now()
	}
	busy := 0
	for k := range c.fills {
		if strings.HasSuffix(k, "\no/busy") {
			busy++
		}
	}
	if _, ok := c.fills[other]; !ok || busy != maxFeedFillsPerRepo {
		t.Fatalf("other kept %v, busy has %d; want kept and %d", ok, busy, maxFeedFillsPerRepo)
	}
}

func TestFullPushTableDropsOnlyOldest(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	c := &Client{Now: func() time.Time { return time.Unix(0, now.Add(int64(time.Second))).UTC() }}
	for i := 0; i < maxFeedFills+50; i++ {
		c.NotePush("o", fmt.Sprintf("r%d", i), "main", "sha")
	}
	last := fillKey("push\nmain", "o", fmt.Sprintf("r%d", maxFeedFills+49))
	first := fillKey("push\nmain", "o", "r0")
	if len(c.pushes) > maxFeedFills || len(c.pushes) < maxFeedFills/2 {
		t.Fatalf("%d notes; want bounded by %d and not emptied", len(c.pushes), maxFeedFills)
	}
	if _, ok := c.pushes[last]; !ok {
		t.Fatal("newest push note was dropped")
	}
	if _, ok := c.pushes[first]; ok {
		t.Fatal("oldest push note was kept")
	}
}

// deadlineFeed is a memFeed that notes how long a write of it may take.
type deadlineFeed struct {
	*memFeed
	limit atomic.Int64
}

func (f *deadlineFeed) SaveRuns(ctx context.Context, repo string, runs []Run, event bool, at time.Time) error {
	if d, ok := ctx.Deadline(); ok {
		f.limit.Store(int64(time.Until(d)))
	}
	return f.memFeed.SaveRuns(ctx, repo, runs, event, at)
}

// FeedWait sets how long one write of the RunFeed may take; zero keeps 2 seconds.
func TestFeedWaitSetsRunFeedDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		wait     time.Duration
		min, max time.Duration
	}{
		{"default", 0, time.Second, 2 * time.Second},
		{"set", time.Minute, 30 * time.Second, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			c := &Client{FeedWait: tc.wait, Now: func() time.Time { return now }}
			feed := &deadlineFeed{memFeed: &memFeed{}}
			c.KeepRuns(feed)
			ctx := context.Background()
			if err := c.NoteRunEvent(ctx, "o", "r", Run{ID: 1, HeadBranch: "x", UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			got := time.Duration(feed.limit.Load())
			if got <= tc.min || got > tc.max {
				t.Fatalf("feed read limit = %v, want in (%v, %v]", got, tc.min, tc.max)
			}
		})
	}
}
