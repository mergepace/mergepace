package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// memHookWork is WebhookWorkStore in memory, for tests without a
// database: one row per repository and key, as webhook_work keeps them.
type memHookWork struct {
	mu   sync.Mutex
	rows map[[2]string]store.WebhookWork
}

func newMemHookWork() *memHookWork { return &memHookWork{rows: map[[2]string]store.WebhookWork{}} }

func (m *memHookWork) SaveWebhookWork(_ context.Context, w store.WebhookWork, most int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Repo = strings.ToLower(w.Repo)
	k := [2]string{w.Repo, w.Key}
	w.Version = m.rows[k].Version + 1
	m.rows[k] = w
	var dropped int64
	for most > 0 {
		var mine []store.WebhookWork
		for _, r := range m.rows {
			if r.Repo == w.Repo {
				mine = append(mine, r)
			}
		}
		if len(mine) <= most {
			break
		}
		oldest := slices.MinFunc(mine, func(a, b store.WebhookWork) int { return a.Added.Compare(b.Added) })
		delete(m.rows, [2]string{oldest.Repo, oldest.Key})
		dropped++
	}
	return dropped, nil
}

func (m *memHookWork) DueWebhookWork(_ context.Context, now time.Time, n int) ([]store.WebhookWork, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.WebhookWork
	for _, r := range m.rows {
		if !r.Due.After(now) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b store.WebhookWork) int { return a.Due.Compare(b.Due) })
	return out[:min(n, len(out))], nil
}

func (m *memHookWork) DoneWebhookWork(_ context.Context, repo, key string, version int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := [2]string{strings.ToLower(repo), key}
	if r, ok := m.rows[k]; ok && (version == 0 || r.Version == version) {
		delete(m.rows, k)
		return true, nil
	}
	return false, nil
}

func (m *memHookWork) NextWebhookWork(context.Context) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var next time.Time
	for _, r := range m.rows {
		if next.IsZero() || r.Due.Before(next) {
			next = r.Due
		}
	}
	return next, !next.IsZero(), nil
}

func (m *memHookWork) DropOldWebhookWork(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for k, r := range m.rows {
		if r.Added.Before(before) {
			delete(m.rows, k)
			n++
		}
	}
	return n, nil
}

// list is the saved rows, by key.
func (m *memHookWork) list() []store.WebhookWork {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.WebhookWork
	for _, r := range m.rows {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b store.WebhookWork) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// dueHookServer is a server in requests mode whose webhook work is kept
// in memory, with a clock that moves only when the test moves it, and a
// due-work scheduler on that clock.
type dueHookServer struct {
	*Server
	work  *memHookWork
	now   *atomic.Int64
	kicks *atomic.Int32
}

func newDueHookServer(t *testing.T, background duework.Mode) *dueHookServer {
	t.Helper()
	leases, _ := lease.Open("")
	var now atomic.Int64
	now.Store(tickNow.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	s := &Server{
		Router:        &route.Router{Src: &mainHost{merged: map[string]int{}}, Leases: leases, Config: config.Default()},
		Events:        &events.Log{},
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:           clock,
		WebhookSecret: "s3cret",
		Background:    background,
		jobs:          map[string]*job{},
	}
	var kicks atomic.Int32
	s.Launch.KickIfLaunchers = func(string) { kicks.Add(1) }
	d, err := duework.New(newMemDueWork(), duework.Options{Holder: "test-copy", Now: clock, Log: s.Log})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UseDueWork(d); err != nil {
		t.Fatal(err)
	}
	work := newMemHookWork()
	if err := s.UseWebhookWork(work); err != nil {
		t.Fatal(err)
	}
	return &dueHookServer{Server: s, work: work, now: &now, kicks: &kicks}
}

// setBudget sets how long a delivery's work may start inside it.
func (d *dueHookServer) setBudget(b time.Duration) {
	d.Server.per.hookSetup.peek().budget = b
}

// tick runs the due work as the signed tick does.
func (d *dueHookServer) tick(t *testing.T) duework.Report {
	t.Helper()
	rep, err := d.runDue(context.Background(), "test tick", tickBudget)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// replyWriter is a ResponseWriter that notes how many events the log held
// when the reply's status was written.
type replyWriter struct {
	*httptest.ResponseRecorder
	events func() int
	atCode int
}

func (w *replyWriter) WriteHeader(code int) {
	if w.atCode < 0 {
		w.atCode = w.events()
	}
	w.ResponseRecorder.WriteHeader(code)
}

func (w *replyWriter) Write(p []byte) (int, error) {
	if w.atCode < 0 {
		w.atCode = w.events()
	}
	return w.ResponseRecorder.Write(p)
}

// deliverCheck sends a signed check_run delivery (another CI's, on the
// default branch) for sha with conclusion, and returns its reply and how
// many events the log held when it was written.
func (d *dueHookServer) deliverCheck(t *testing.T, id int64, sha, conclusion, sig string) (*replyWriter, int) {
	t.Helper()
	body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
		`"check_run":{"id":` + jsonInt(id) + `,"name":"build","head_sha":"` + sha + `","conclusion":"` + conclusion + `",` +
		`"app":{"id":7,"slug":"buildkite"},"check_suite":{"head_branch":"main","head_sha":"` + sha + `"}}}`
	if sig == "" {
		sig = sign("s3cret", body)
	}
	r := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", "check_run")
	r.Header.Set("X-GitHub-Delivery", "d-due-"+jsonInt(id))
	r.Header.Set("X-Hub-Signature-256", sig)
	w := &replyWriter{ResponseRecorder: httptest.NewRecorder(), events: func() int { return len(d.mainKinds()) }, atCode: -1}
	d.webhook(w, r)
	return w, w.atCode
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }

// mainKinds is the main_red / main_green events recorded, newest first.
func (d *dueHookServer) mainKinds() []string {
	var out []string
	for _, e := range d.Events.Recent("acme/app", 20) {
		if e.Kind == events.MainRed || e.Kind == events.MainGreen {
			out = append(out, e.Kind)
		}
	}
	return out
}

// #4907: in requests mode, with a clock that moves only when the test
// moves it, a check-run delivery's work is done before its reply; work
// over the budget is saved and done by the next tick; a newer delivery
// replaces the one waiting; and a follow-up runs once it is due.
func TestWebhookWorkInRequestsMode(t *testing.T) {
	t.Parallel()
	d := newDueHookServer(t, duework.Requests)
	d.mainHeads().note("acme/app", "aaa1111")
	d.mainHeads().note("acme/app", "bbb2222")

	// Inside the budget: done before the reply, nothing saved.
	w, atReply := d.deliverCheck(t, 1, "aaa1111", "failure", "")
	if w.Code >= 300 {
		t.Fatalf("delivery answered %d: %s", w.Code, w.Body)
	}
	if got := d.mainKinds(); !slices.Equal(got, []string{events.MainRed}) || atReply != 1 {
		t.Fatalf("after the delivery: events %v, %d when the reply was written; want main_red before the reply", got, atReply)
	}
	if rows := d.work.list(); len(rows) != 0 {
		t.Fatalf("work done inside the request was saved: %+v", rows)
	}

	// Over the budget: saved, not done; a newer delivery about the same
	// commit and check replaces the one waiting.
	d.setBudget(0)
	d.deliverCheck(t, 2, "bbb2222", "failure", "")
	d.deliverCheck(t, 3, "bbb2222", "success", "")
	if got := d.mainKinds(); len(got) != 1 {
		t.Fatalf("work over the budget was done in the request: events %v", got)
	}
	rows := d.work.list()
	if len(rows) != 1 || rows[0].Kind != "main" || rows[0].Version != 2 || !strings.Contains(string(rows[0].Facts), `"conclusion":"success"`) {
		t.Fatalf("saved: %+v; want one main row, replaced by the newer delivery", rows)
	}
	for _, r := range rows {
		if strings.Contains(string(r.Facts), "check_suite") || strings.Contains(string(r.Facts), "buildkite") {
			t.Errorf("saved more than the facts the work reads: %s", r.Facts)
		}
	}
	// The next tick does it, once.
	rep := d.tick(t)
	if got := d.mainKinds(); !slices.Equal(got, []string{events.MainGreen, events.MainRed}) {
		t.Fatalf("after the tick: events %v; want main_green (the newer delivery) after main_red", got)
	}
	if rows := d.work.list(); len(rows) != 0 {
		t.Fatalf("done work stayed saved: %+v", rows)
	}
	if !slices.ContainsFunc(rep.Ran, func(r duework.Ran) bool { return r.Job == webhookJobName && r.Err == nil }) {
		t.Fatalf("the tick didn't run the webhook work job: %+v", rep)
	}

	// A follow-up is saved due later, and runs only once it is due.
	d.kickAfter(context.Background(), "acme/app", time.Minute)
	if rows := d.work.list(); len(rows) != 1 || rows[0].Kind != "kick" || !rows[0].Due.Equal(tickNow.Add(time.Minute)) {
		t.Fatalf("follow-up saved as %+v; want one kick due in a minute", rows)
	}
	d.tick(t)
	if n := d.kicks.Load(); n != 0 {
		t.Fatalf("the follow-up ran %d times before it was due", n)
	}
	d.now.Add(int64(time.Minute))
	d.tick(t)
	if n := d.kicks.Load(); n != 1 {
		t.Fatalf("the follow-up ran %d times once due, want 1", n)
	}
	if rows := d.work.list(); len(rows) != 0 {
		t.Fatalf("a follow-up that ran stayed saved: %+v", rows)
	}
}

// A delivery whose signature doesn't hold, in requests mode, is refused as
// before: nothing runs and nothing is saved.
func TestWebhookWorkBadSignature(t *testing.T) {
	t.Parallel()
	d := newDueHookServer(t, duework.Requests)
	d.mainHeads().note("acme/app", "aaa1111")
	d.setBudget(0)
	for _, sig := range []string{"sha256=" + strings.Repeat("0", 64), sign("other-secret", "{}")} {
		if w, _ := d.deliverCheck(t, 1, "aaa1111", "failure", sig); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: answered %d, want 401", sig, w.Code)
		}
	}
	d.tick(t)
	if got, rows := d.mainKinds(), d.work.list(); len(got) != 0 || len(rows) != 0 {
		t.Fatalf("an unsigned delivery did work %v or saved %+v", got, rows)
	}
}

// In always mode nothing is saved, even with a store: the work runs apart
// from the delivery, as before.
func TestWebhookWorkAlwaysModeSavesNothing(t *testing.T) {
	t.Parallel()
	d := newDueHookServer(t, duework.Always)
	d.mainHeads().note("acme/app", "aaa1111")
	d.setBudget(0)
	d.deliverCheck(t, 1, "aaa1111", "failure", "")
	d.mainFollowing().Wait()
	if got := d.mainKinds(); !slices.Equal(got, []string{events.MainRed}) {
		t.Fatalf("events %v, want main_red", got)
	}
	if rows := d.work.list(); len(rows) != 0 {
		t.Fatalf("saved in always mode: %+v", rows)
	}
}

// Saved work that can't be read (a kind this version doesn't know, facts
// that don't fit) is dropped, not run or kept.
func TestWebhookWorkUnreadableDropped(t *testing.T) {
	t.Parallel()
	d := newDueHookServer(t, duework.Requests)
	ctx := context.Background()
	for _, w := range []store.WebhookWork{
		{Repo: "acme/app", Key: "gone|1", Kind: "gone", Facts: json.RawMessage(`{"repo":"acme/app","facts":{}}`)},
		{Repo: "acme/app", Key: "kick|2", Kind: "kick", Facts: json.RawMessage(`{"repo":"acme/other","facts":{}}`)},
		{Repo: "acme/app", Key: "kick|3", Kind: "kick", Facts: json.RawMessage(`{"facts":{}}`)},
	} {
		w.Due, w.Added = tickNow, tickNow
		if _, err := d.work.SaveWebhookWork(ctx, w, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Due.Wake(ctx, webhookJobName, ""); err != nil {
		t.Fatal(err)
	}
	d.tick(t)
	if n := d.kicks.Load(); n != 0 {
		t.Errorf("unreadable work ran %d times", n)
	}
	if rows := d.work.list(); len(rows) != 0 {
		t.Errorf("unreadable work was kept: %+v", rows)
	}
}
