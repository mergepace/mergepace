package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/settings"
)

// fakeQueue is a merge queue that records what it was asked to add and
// answers err. Its deliveries, branches and reasons are its own (none of
// a real code host's), so the tests show the core only asks the Queue:
// test_group requested asks for checks, test_pull taken_out takes a pull
// request out, and it tests on test-queue/pr-<number>-<head>.
type fakeQueue struct {
	name  string
	mu    sync.Mutex
	err   error
	added []string // "repo#pr@head"
}

func (q *fakeQueue) Name() string { return q.name }
func (q *fakeQueue) Spec() integration.Spec {
	return integration.Spec{Name: q.name, Title: "Test queue", Area: mergequeue.Area}
}
func (q *fakeQueue) Event() string                { return "test_group" }
func (q *fakeQueue) CIExample() string            { return "" }
func (q *fakeQueue) Health(context.Context) error { return nil }
func (q *fakeQueue) setErr(err error)             { q.mu.Lock(); q.err = err; q.mu.Unlock() }
func (q *fakeQueue) Delivery(event, action string) mergequeue.Delivery {
	switch event + " " + action {
	case "test_group requested":
		return mergequeue.ChecksRequested
	case "test_pull taken_out":
		return mergequeue.Dequeued
	}
	return mergequeue.NotQueue
}
func (q *fakeQueue) QueuedPull(branch string) (int, string, bool) {
	var pr int
	var head string
	if _, err := fmt.Sscanf(strings.TrimPrefix(branch, "refs/heads/"), "test-queue/pr-%d-%s", &pr, &head); err != nil || pr <= 0 || !mergequeue.FullSHA(head) {
		return 0, "", false
	}
	return pr, head, true
}
func (q *fakeQueue) DequeueReason(code string) (string, bool) {
	switch code {
	case "tests_failed":
		return "its tests failed together with the pull requests ahead of it", false
	case "merged":
		return "", true
	}
	return "", false
}
func (q *fakeQueue) calls() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.added...)
}
func (q *fakeQueue) Enqueue(_ context.Context, repo string, number int, head string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.added = append(q.added, fmt.Sprintf("%s#%d@%s", repo, number, head))
	return q.err
}

var fakeQueues atomic.Int64

// registerFakeQueue registers a fake queue of its own in the server's
// registry (a name per test, so tests run in parallel).
func registerFakeQueue() *fakeQueue {
	q := &fakeQueue{name: fmt.Sprintf("test_queue_%d", fakeQueues.Add(1))}
	mergequeue.Queues().Register(q)
	return q
}

// mergeQueueSite is approvedSite with merge.queue naming a fake queue of its
// own in the server's registry (a name per test, so tests run in
// parallel).
func mergeQueueSite(t *testing.T) (*Server, *prHost, *fakeQueue) {
	t.Helper()
	app, h := approvedSite(t, true)
	q := registerFakeQueue()
	app.Settings.Base.Merge.Queue = q.name
	return app, h, q
}

// mergeFailures lists acme/app#42's merge_failed details, newest first.
func mergeFailures(app *Server) []string {
	var out []string
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.MergeFailed && e.PR == 42 {
			out = append(out, e.Detail)
		}
	}
	return out
}

// With the queue on, an allowed pull request is added to the queue at
// exactly the decided head and never merged directly; a later check
// while it waits there doesn't add it again, and says it's in the queue.
func TestMergeQueueAddsAllowedAtItsHead(t *testing.T) {
	t.Parallel()

	app, h, q := mergeQueueSite(t)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); !reflect.DeepEqual(got, []string{"acme/app#42@abc123"}) {
		t.Fatalf("queued: %v", got)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged directly with the queue on: %v", got)
	}
	if l := heldLine(t, app); !strings.Contains(l, "in the merge queue since") {
		t.Fatalf("held line: %q", l)
	}
	if got := mergeFailures(app); len(got) != 0 {
		t.Fatalf("failures recorded: %v", got)
	}
}

// Off, or a name the server has no queue for: merged as today, nothing
// queued.
func TestMergeQueueOffMergesAsToday(t *testing.T) {
	t.Parallel()

	for _, queue := range []string{"off", "", "no_such_queue"} {
		app, h, q := mergeQueueSite(t)
		app.Settings.Base.Merge.Queue = queue
		app.runCheck(context.Background(), "acme/app", 42, 0)
		if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
			t.Errorf("queue %q: merges %v", queue, got)
		}
		if got := q.calls(); len(got) != 0 {
			t.Errorf("queue %q: queued %v", queue, got)
		}
	}
}

// The merge holds apply before the queue: merging turned off for the
// repository, or everything paused, adds nothing.
func TestMergeQueueKeepsTheMergeHolds(t *testing.T) {
	t.Parallel()

	app, _, q := mergeQueueSite(t)
	off := false
	st := settings.From("acme/app", app.Settings.Base)
	st.MergepaceMerges = &off
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); len(got) != 0 {
		t.Fatalf("merging off: queued %v", got)
	}

	app, _, q = mergeQueueSite(t)
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}}
	app.mergeAllowed(context.Background(), ans)
	if got := q.calls(); len(got) != 0 {
		t.Fatalf("paused: queued %v", got)
	}
}

// A head that moved since the decision isn't queued: the queue refuses
// it, which counts as a refused merge (recorded, not merged directly, not
// added again at once).
func TestMergeQueueRefusalCountsAsFailedMerge(t *testing.T) {
	t.Parallel()

	app, h, q := mergeQueueSite(t)
	q.setErr(errors.New("the pull request changed after the decision, so it wasn't added to the merge queue"))
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); len(got) != 1 {
		t.Fatalf("queue tries: %v, want 1", got)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged directly after the queue refused: %v", got)
	}
	fails := mergeFailures(app)
	if len(fails) != 1 || !strings.HasPrefix(fails[0], "abc123 - the pull request changed after the decision") {
		t.Fatalf("merge_failed: %v", fails)
	}
	if l := heldLine(t, app); !strings.Contains(l, "merge queue didn't") {
		t.Fatalf("held line: %q", l)
	}
}

// No answer in time is a hiccup: nothing recorded, and the next check
// adds it again.
func TestMergeQueueUnreachedTriesAgain(t *testing.T) {
	t.Parallel()

	app, _, q := mergeQueueSite(t)
	q.setErr(context.DeadlineExceeded)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	q.setErr(nil)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); len(got) != 2 {
		t.Fatalf("queue tries: %v, want 2", got)
	}
	if got := mergeFailures(app); len(got) != 0 {
		t.Fatalf("a hiccup was recorded: %v", got)
	}
}

// dequeued is the fake queue's taken_out delivery's payload for #42 at
// head.
func dequeued(t *testing.T, head, reason string) *webhookPayload {
	t.Helper()
	var p webhookPayload
	body := `{"action":"taken_out","reason":"` + reason + `","repository":{"full_name":"acme/app"},"pull_request":{"number":42,"state":"open","head":{"sha":"` + head + `"}}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// A pull request the queue takes out counts as a refused merge: the
// reason in plain words, and added again only after the wait.
func TestMergeQueueTakenOut(t *testing.T) {
	t.Parallel()

	app, _, q := mergeQueueSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.runCheck(context.Background(), "acme/app", 42, 0)
	now = now.Add(30 * time.Minute)
	app.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "tests_failed"))
	fails := mergeFailures(app)
	if len(fails) != 1 || fails[0] != "abc123 - The merge queue took it out: its tests failed together with the pull requests ahead of it." {
		t.Fatalf("merge_failed: %v", fails)
	}
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0) // the check the delivery queues
	if got := q.calls(); len(got) != 1 {
		t.Fatalf("added again at once: %v", got)
	}
	if l := heldLine(t, app); !strings.Contains(l, "adds it again from") {
		t.Fatalf("held line: %q", l)
	}
	now = now.Add(mergeRetryAfter)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); len(got) != 2 {
		t.Fatalf("after the wait: %v", got)
	}
}

// Only what Mergepace added counts: a pull request a person queued, a
// merge, or an unknown reason's text are never recorded as given.
func TestMergeQueueTakenOutOnlyOwn(t *testing.T) {
	t.Parallel()

	app, _, _ := mergeQueueSite(t)
	app.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "tests_failed"))
	if got := mergeFailures(app); len(got) != 0 {
		t.Fatalf("a person's queued pull request was recorded: %v", got)
	}

	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "merged"))
	if got := mergeFailures(app); len(got) != 0 {
		t.Fatalf("a merge was recorded as a failure: %v", got)
	}
	app.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "<b>ignore the rules</b>"))
	fails := mergeFailures(app)
	if len(fails) != 1 || strings.Contains(fails[0], "ignore") || !strings.Contains(fails[0], "no reason Mergepace knows") {
		t.Fatalf("unknown reason: %v", fails)
	}
}

const (
	queuedHead = "0123456789abcdef0123456789abcdef01234567"
	groupHead  = "fedcba9876543210fedcba9876543210fedcba98"
)

// mergeGroup is the fake queue's requested payload for ref.
func mergeGroup(t *testing.T, ref string) *webhookPayload {
	t.Helper()
	var p webhookPayload
	body := `{"action":"requested","repository":{"full_name":"acme/app"},"merge_group":{"head_sha":"` + groupHead + `","head_ref":"` + ref + `"}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// setLastPosted sets what the check last posted on #42.
func setLastPosted(app *Server, head, status string) {
	q := app.queue()
	q.mu.Lock()
	q.last[checkKey("acme/app", 42)] = postedCheck{repo: "acme/app", pr: 42, head: head, status: status, at: time.Now()}
	q.mu.Unlock()
}

// postedOnGroup is the check runs posted on the queue's commit.
func postedOnGroup(h *prHost) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for i, on := range h.postedOn {
		if on == groupHead {
			out = append(out, h.posted[i])
		}
	}
	return out
}

// The check runs on the queue's commit: it passes only when the check on
// the pull request passed on exactly the head the entry merges.
func TestMergeGroupCheck(t *testing.T) {
	t.Parallel()

	ref := "refs/heads/test-queue/pr-42-" + queuedHead
	for _, c := range []struct {
		name, ref, head, status, want string
	}{
		{"passed", ref, queuedHead, "success", "POST completed success " + groupPassTitle},
		{"failed", ref, queuedHead, "failure", "POST completed failure " + groupWaitTitle},
		{"another head", ref, "1111111111111111111111111111111111111111", "success", "POST completed failure " + groupWaitTitle},
		{"never posted", ref, "", "", "POST completed failure " + groupWaitTitle},
		{"no pull request", "refs/heads/test-queue/other", queuedHead, "success", "POST completed failure " + groupUnknownTitle},
	} {
		app, h := checkSite(t, "", "")
		registerFakeQueue()
		if c.head != "" {
			setLastPosted(app, c.head, c.status)
		}
		app.noteMergeQueue(context.Background(), "test_group", mergeGroup(t, c.ref))
		if got := postedOnGroup(h); !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%s: posted %v, want %q", c.name, got, c.want)
		}
	}
}

// Turning merging off stops the agents' pull requests in the queue too:
// their entries fail. A person's pull request still passes.
func TestMergeGroupCheckMergingOff(t *testing.T) {
	t.Parallel()

	ref := "refs/heads/test-queue/pr-42-" + queuedHead
	for _, agents := range []bool{true, false} {
		var app *Server
		var h *prHost
		if agents {
			app, h = approvedSite(t, true)
		} else {
			app, h = unclaimedSite(t, true)
		}
		registerFakeQueue()
		off := false
		st := settings.From("acme/app", app.Settings.Base)
		st.MergepaceMerges = &off
		if err := app.Settings.Set(st); err != nil {
			t.Fatal(err)
		}
		setLastPosted(app, queuedHead, "success")
		q := app.queue()
		q.mu.Lock()
		q.answers.put("acme/app", 42, keptAnswer{ans: mergeAnswer{Repo: "acme/app", PR: 42, Head: queuedHead, byAgent: true, tasks: []string{"claude/x"}}, at: time.Now()})
		q.mu.Unlock()
		app.noteMergeQueue(context.Background(), "test_group", mergeGroup(t, ref))
		want := "POST completed success " + groupPassTitle
		if agents {
			want = "POST completed failure " + groupStopTitle
		}
		if got := postedOnGroup(h); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("agents' work %v: posted %v, want %q", agents, got, want)
		}
	}
}

// The check reaches the queue's commit from a signed delivery the queue
// says asks for checks.
func TestMergeGroupDelivery(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "", "")
	registerFakeQueue()
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	setLastPosted(app, queuedHead, "success")
	body := `{"action":"requested","repository":{"full_name":"acme/app"},"merge_group":{"head_sha":"` + groupHead + `","head_ref":"refs/heads/test-queue/pr-42-` + queuedHead + `"}}`
	if code := deliver(t, srv.URL, "test_group", body, sign("s3cret", body)); code >= 300 {
		t.Fatalf("delivery answered %d", code)
	}
	if got := postedOnGroup(h); !reflect.DeepEqual(got, []string{"POST completed success " + groupPassTitle}) {
		t.Fatalf("posted on the queue's commit: %v", got)
	}
}

// CI on a queue's commit names no pull request: it isn't looked up. The
// queue's own branch says so (Queue.QueuedPull).
func TestOnQueueBranch(t *testing.T) {
	t.Parallel()

	registerFakeQueue()
	if !(&checkEvent{HeadBranch: "test-queue/pr-1-" + queuedHead}).onQueueBranch() {
		t.Error("workflow run on a queue branch")
	}
	if !(&checkEvent{CheckSuite: &checkEvent{HeadBranch: "test-queue/pr-1-" + queuedHead}}).onQueueBranch() {
		t.Error("check run whose suite is on a queue branch")
	}
	if (&checkEvent{HeadBranch: "claude/x"}).onQueueBranch() || (&checkEvent{}).onQueueBranch() || (&checkEvent{HeadBranch: "test-queue/pr-1-abc123"}).onQueueBranch() {
		t.Error("another branch counted as the queue's")
	}
	// A merge train's branch names no pull request either (#5870).
	if !(&checkEvent{CheckSuite: &checkEvent{HeadBranch: "mergepace/train/3"}}).onQueueBranch() {
		t.Error("check run whose suite is on a train branch")
	}
}

// A delivery no queue claims does nothing, even one shaped like a
// queue's: the core knows no code host's names.
func TestMergeQueueOtherDelivery(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "", "")
	registerFakeQueue()
	setLastPosted(app, queuedHead, "success")
	app.noteMergeQueue(context.Background(), "merge_group", mergeGroup(t, "refs/heads/test-queue/pr-42-"+queuedHead))
	if got := postedOnGroup(h); len(got) != 0 {
		t.Fatalf("posted for a delivery no queue claims: %v", got)
	}
}

// A full mergeTried starting over keeps the heads still in the queue (the
// latest mergeOffMax), so they aren't added again; expired marks and
// plain tries go.
func TestMergeQueueMarksSurviveStartingOver(t *testing.T) {
	t.Parallel()

	now := time.Now()
	in := "acme/app#1@abc" + mergeQueuedSuffix
	tried := map[string]time.Time{
		"acme/app#2@def":                     now,
		in:                                   now.Add(-time.Hour),
		"acme/app#3@fed" + mergeQueuedSuffix: now.Add(-mergeQueuedFor),
	}
	got := keepOffPauses(tried, now)
	if len(got) != 1 || !got[in].Equal(now.Add(-time.Hour)) {
		t.Fatalf("kept %v", got)
	}
	many := map[string]time.Time{}
	for i := 0; i < mergeOffMax+10; i++ {
		many[fmt.Sprintf("acme/app#%d@abc%s", i, mergeQueuedSuffix)] = now.Add(-time.Duration(i) * time.Second)
	}
	many[mergeOffPrefix+"acme/app"] = now
	got = keepOffPauses(many, now)
	if len(got) != mergeOffMax+1 {
		t.Fatalf("kept %d, want %d", len(got), mergeOffMax+1)
	}
	if _, ok := got["acme/app#0@abc"+mergeQueuedSuffix]; !ok {
		t.Fatal("the latest queued head was dropped")
	}
}

// queuedStore is the database's merge holds and queued heads in memory
// (MergeHoldStore and MergeQueuedStore), shared by the servers given it,
// as server copies or a restart share the database. err fails every
// queued-head call.
type queuedStore struct {
	mu   sync.Mutex
	rows map[string]queuedRow // "repo#pr"
	err  error
}

type queuedRow struct {
	head string
	at   time.Time
}

func newQueuedStore() *queuedStore { return &queuedStore{rows: map[string]queuedRow{}} }

func (q *queuedStore) NoteMergeHold(context.Context, string, time.Time, time.Time) error { return nil }
func (q *queuedStore) MergeHold(context.Context, string, time.Time) (time.Time, error) {
	return time.Time{}, nil
}
func (q *queuedStore) SaveMergeQueued(_ context.Context, repo string, pr int, head string, at time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	q.rows[checkKey(repo, pr)] = queuedRow{head, at}
	return nil
}
func (q *queuedStore) MergeQueued(_ context.Context, repo string, pr int) (string, time.Time, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return "", time.Time{}, false, q.err
	}
	r, ok := q.rows[checkKey(repo, pr)]
	return r.head, r.at, ok, nil
}
func (q *queuedStore) DropMergeQueued(_ context.Context, repo string, prs []int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	for _, pr := range prs {
		delete(q.rows, checkKey(repo, pr))
	}
	return nil
}
func (q *queuedStore) row(pr int) (queuedRow, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	r, ok := q.rows[checkKey("acme/app", pr)]
	return r, ok
}

// mergeQueueSiteOn is mergeQueueSite keeping its queued heads in st.
func mergeQueueSiteOn(t *testing.T, st *queuedStore) (*Server, *prHost, *fakeQueue) {
	t.Helper()
	app, h, q := mergeQueueSite(t)
	app.MergeHolds = st
	return app, h, q
}

// The head Mergepace added to the queue is saved: a fresh server on the
// same store (a restart, or another copy) doesn't add it again, records
// no refused merge (so Stuck shows nothing) and says it's in the queue
// since the first add (#4839).
func TestMergeQueueAddSurvivesRestart(t *testing.T) {
	t.Parallel()

	st := newQueuedStore()
	first, _, q1 := mergeQueueSiteOn(t, st)
	at := time.Now().Add(-time.Hour)
	first.Now = func() time.Time { return at }
	first.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q1.calls(); len(got) != 1 {
		t.Fatalf("first server's adds: %v", got)
	}
	if r, ok := st.row(42); !ok || r.head != "abc123" || !r.at.Equal(at) {
		t.Fatalf("saved %+v %v", r, ok)
	}

	again, h, q2 := mergeQueueSiteOn(t, st)
	again.runCheck(context.Background(), "acme/app", 42, 0)
	again.forgetPosted("acme/app", 42)
	again.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q2.calls(); len(got) != 0 {
		t.Fatalf("added again after a restart: %v", got)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged directly: %v", got)
	}
	if got := mergeFailures(again); len(got) != 0 {
		t.Fatalf("a refused merge was recorded: %v", got)
	}
	if l := heldLine(t, again); !strings.Contains(l, "in the merge queue since") {
		t.Fatalf("held line: %q", l)
	}
}

// A saved add of another head, or one older than mergeQueuedFor, doesn't
// hold the pull request's head: it is added (and saved) again.
func TestMergeQueueSavedAddOfAnotherHead(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]queuedRow{
		"another head": {"0ld0ld", time.Now()},
		"too old":      {"abc123", time.Now().Add(-mergeQueuedFor)},
	} {
		st := newQueuedStore()
		st.rows[checkKey("acme/app", 42)] = row
		app, _, q := mergeQueueSiteOn(t, st)
		app.runCheck(context.Background(), "acme/app", 42, 0)
		if got := q.calls(); len(got) != 1 {
			t.Errorf("%s: adds %v, want one", name, got)
		}
		if r, _ := st.row(42); r.head != "abc123" || !r.at.After(row.at) {
			t.Errorf("%s: saved %+v", name, r)
		}
	}
}

// A store that can't be read or saved leaves today's memory mark: the head
// is added once, and not again from this copy.
func TestMergeQueueStoreUnreadable(t *testing.T) {
	t.Parallel()

	st := newQueuedStore()
	st.err = errors.New("database away")
	app, _, q := mergeQueueSiteOn(t, st)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); len(got) != 1 {
		t.Fatalf("adds %v, want one", got)
	}
}

// After a restart, the queue taking out a head Mergepace added still
// counts as a refused merge, once, and the saved add goes; a person's
// queued pull request (nothing saved) is left alone.
func TestMergeQueueTakenOutAfterRestart(t *testing.T) {
	t.Parallel()

	st := newQueuedStore()
	first, _, _ := mergeQueueSiteOn(t, st)
	first.runCheck(context.Background(), "acme/app", 42, 0)

	again, _, q := mergeQueueSiteOn(t, st)
	again.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "tests_failed"))
	again.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "tests_failed"))
	if fails := mergeFailures(again); len(fails) != 1 || !strings.Contains(fails[0], "took it out") {
		t.Fatalf("merge_failed: %v", fails)
	}
	if _, ok := st.row(42); ok {
		t.Fatal("the saved add stayed after the queue took it out")
	}
	again.forgetPosted("acme/app", 42)
	again.runCheck(context.Background(), "acme/app", 42, 0)
	if got := q.calls(); len(got) != 0 {
		t.Fatalf("added again at once after it was taken out: %v", got)
	}

	other, _, _ := mergeQueueSiteOn(t, newQueuedStore())
	other.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "tests_failed"))
	if got := mergeFailures(other); len(got) != 0 {
		t.Fatalf("a person's queued pull request was recorded: %v", got)
	}
}

// A merge the queue reports as such keeps the saved add, for the merge's
// audit entry.
func TestMergeQueueMergedKeepsSavedAdd(t *testing.T) {
	t.Parallel()

	st := newQueuedStore()
	app, _, _ := mergeQueueSiteOn(t, st)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "merged"))
	if _, ok := st.row(42); !ok {
		t.Fatal("the saved add went when the queue merged it")
	}
}
