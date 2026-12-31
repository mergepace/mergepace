package route

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/store"
)

// memSnapshots is SnapshotStore in memory, merging like the database: a
// save replaces only an older read, a drop always applies (with its skew)
// and refuses saves of reads made at or before it.
type memSnapshots struct {
	mu   sync.Mutex
	rows map[string]store.SnapshotPart // "repo\x00part"
	down bool
}

func (m *memSnapshots) SnapshotParts(_ context.Context, repo string, since time.Time) ([]store.SnapshotPart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errors.New("database down")
	}
	var out []store.SnapshotPart
	for _, p := range m.rows {
		if p.Repo == strings.ToLower(repo) && p.Data != nil && p.ReadAt.After(since) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *memSnapshots) WriteSnapshotParts(_ context.Context, parts []store.SnapshotPart, _ time.Duration, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errors.New("database down")
	}
	if m.rows == nil {
		m.rows = map[string]store.SnapshotPart{}
	}
	for _, p := range parts {
		k := p.Repo + "\x00" + p.Part
		old, ok := m.rows[k]
		if p.Data == nil {
			p.ReadAt = p.ReadAt.Add(5 * time.Second)
			if ok && old.ReadAt.After(p.ReadAt) {
				p.ReadAt = old.ReadAt
			}
			m.rows[k] = p
			continue
		}
		if !ok || p.ReadAt.After(old.ReadAt) {
			m.rows[k] = p
		}
	}
	return nil
}

func (m *memSnapshots) row(repo, part string) (store.SnapshotPart, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.rows[repo+"\x00"+part]
	return p, ok
}

func (m *memSnapshots) put(p store.SnapshotPart) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]store.SnapshotPart{}
	}
	m.rows[p.Repo+"\x00"+p.Part] = p
}

// countHost counts each snapshot part's reads from the git host.
type countHost struct {
	*fake
	mu                                     sync.Mutex
	info, pulls, recent, queue, main, file int
}

func (c *countHost) add(n *int) {
	c.mu.Lock()
	*n++
	c.mu.Unlock()
}

func (c *countHost) DefaultBranch(ctx context.Context, o, n string) (string, error) {
	c.add(&c.info)
	return c.fake.DefaultBranch(ctx, o, n)
}
func (c *countHost) OpenPulls(ctx context.Context, o, n string) ([]github.PullRequest, error) {
	c.add(&c.pulls)
	return c.fake.OpenPulls(ctx, o, n)
}

func (f *countHost) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}
func (c *countHost) PullsActiveSince(ctx context.Context, o, n string, t time.Time) ([]github.PullRequest, error) {
	c.add(&c.recent)
	return c.fake.PullsActiveSince(ctx, o, n, t)
}

func (f *countHost) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}
func (c *countHost) QueuedRuns(ctx context.Context, o, n string) (int, error) {
	c.add(&c.queue)
	return c.fake.QueuedRuns(ctx, o, n)
}
func (c *countHost) PullFiles(ctx context.Context, o, n string, num int) ([]string, error) {
	c.add(&c.file)
	return c.fake.PullFiles(ctx, o, n, num)
}
func (c *countHost) CIRuns(ctx context.Context, o, n, b string, most int) ([]codehost.Run, error) {
	runs, err := c.fake.CIRuns(ctx, o, n, b, most)
	c.add(&c.main)
	return runs, err
}

// reads is info, pulls, recent, queue, main and file reads so far, then
// zeroes them.
func (c *countHost) reads() [6]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := [6]int{c.info, c.pulls, c.recent, c.queue, c.main, c.file}
	c.info, c.pulls, c.recent, c.queue, c.main, c.file = 0, 0, 0, 0, 0, 0
	return out
}

func savedFake() *fake {
	f := baseFake()
	f.open = []github.PullRequest{{Number: 7, State: "open", Head: struct {
		Ref  string       `json:"ref"`
		SHA  string       `json:"sha"`
		Repo *github.Repo `json:"repo"`
	}{Ref: "feat/7", SHA: "abc7"}}}
	f.queued = 3
	f.runs = []codehost.Run{{ID: "1", Name: "ci", Status: codehost.RunFinished, Result: codehost.RunPassed, Created: now.Add(-time.Hour)}}
	return f
}

// savedRouter is a router on host and st (nil: none) on a clock the test
// moves, at start plus at.
func savedRouter(t *testing.T, host *countHost, st SnapshotStore, clock *time.Time, mu *sync.Mutex) *Router {
	t.Helper()
	r := newRouter(t, host.fake)
	r.Src = host
	if st != nil {
		r.Saved = st
	}
	r.SaveDelay = -1 // the test writes with FlushSaved
	r.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return *clock
	}
	r.Leases.Now = r.Now
	return r
}

// sameBoard reports whether a and b show the same snapshot.
func sameBoard(a, b Status) bool {
	return reflect.DeepEqual(a.InFlight, b.InFlight) && a.CIQueue == b.CIQueue && a.MergeHours == b.MergeHours &&
		a.MainRed == b.MainRed && a.AgentPulls == b.AgentPulls && a.DefaultBranch == b.DefaultBranch
}

func freshStatus(t *testing.T, r *Router) Status {
	t.Helper()
	st, err := r.Status(Fresh(context.Background()), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A second router on the same database (a new server copy, or a restart)
// reads no part younger than CacheFor from the git host, the open pull
// requests' files included, and reads each older part once (#3698).
func TestSavedSnapshotSkipsYoungParts(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	move := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	st := &memSnapshots{}
	host := &countHost{fake: savedFake()}
	a := savedRouter(t, host, st, &clock, &mu)
	first := freshStatus(t, a)
	if got := host.reads(); got != [6]int{1, 1, 1, 1, 1, 1} {
		t.Fatalf("first copy's reads %v, want each part once", got)
	}
	// 40 s later a webhook says main's runs changed: the first copy reads
	// them again, saved at that time.
	move(40 * time.Second)
	a.Changed("acme/app", Change{Main: true})
	if _, err := a.Next(context.Background(), "acme/app", "octo/builder-1"); err != nil {
		t.Fatal(err)
	}
	if got := host.reads(); got[4] != 1 || got[1] != 0 {
		t.Fatalf("after the main webhook, reads %v: want main's runs once, nothing else of the snapshot", got)
	}
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}

	// A new copy 10 s later: every part is younger than CacheFor.
	move(10 * time.Second)
	b := savedRouter(t, host, st, &clock, &mu)
	got := freshStatus(t, b)
	if n := host.reads(); n != [6]int{} {
		t.Fatalf("new copy's reads %v, want none: every saved part is younger than CacheFor", n)
	}
	if !sameBoard(got, first) || got.CIQueue != 3 {
		t.Fatalf("new copy's board %+v, want the saved one %+v", got, first)
	}
	if pulls, _ := b.OpenPulls(Fresh(context.Background()), "acme/app"); len(pulls) != 1 || pulls[0].Number != 7 || pulls[0].HeadSHA != "abc7" {
		t.Fatalf("new copy's open pull requests %+v", pulls)
	}

	// A third copy 20 s after that: the parts read at start are 70 s old
	// (past CacheFor), main's 30 s. Each old part is read once.
	move(20 * time.Second)
	c := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, c)
	freshStatus(t, c)
	if n := host.reads(); n != [6]int{1, 1, 1, 1, 0, 0} {
		t.Fatalf("third copy's reads %v, want info, pulls, recent and queue once; main and the files (same head) not", n)
	}
}

// A webhook after start drops the parts it changes from memory and from
// the database, so the next copy reads them again; the others it keeps.
func TestSavedSnapshotWebhookDropsPart(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	host := &countHost{fake: savedFake()}
	a := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, a)
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, ok := st.row("acme/app", "pulls"); !ok || p.Data == nil {
		t.Fatal("the open pull requests weren't saved")
	}
	host.reads()
	a.Changed("acme/app", Change{Pulls: true, Queue: true})
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"pulls", "queue"} {
		if p, ok := st.row("acme/app", part); !ok || p.Data != nil {
			t.Fatalf("%s after the webhook: %+v, want dropped", part, p)
		}
	}
	if p, ok := st.row("acme/app", "info"); !ok || p.Data == nil {
		t.Fatal("a part the webhook didn't change was dropped")
	}
	// In memory too: the next decision reads them again.
	if _, err := a.Next(context.Background(), "acme/app", "octo/builder-1"); err != nil {
		t.Fatal(err)
	}
	if n := host.reads(); n[1] != 1 || n[3] != 1 || n[0] != 0 {
		t.Fatalf("decision after the webhook read %v, want pulls and queue once, info not", n)
	}

	// An Invalidate (a released claim, a saved setting) drops every part.
	a.Invalidate("acme/app")
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, part := range partNames {
		if p, ok := st.row("acme/app", part); !ok || p.Data != nil {
			t.Fatalf("%s after Invalidate: %+v, want dropped", part, p)
		}
	}
	b := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, b)
	if n := host.reads(); [5]int(n[:5]) != [5]int{1, 1, 1, 1, 1} {
		t.Fatalf("new copy after the drops read %v, want every part once", n)
	}
}

// A read that was in flight when a webhook changed its part isn't saved:
// the next copy reads the part again.
func TestSavedSnapshotReadDuringWebhookNotSaved(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	host := &countHost{fake: savedFake()}
	a := savedRouter(t, host, st, &clock, &mu)
	host.fake.during = func() { a.Changed("acme/app", Change{Pulls: true}) }
	freshStatus(t, a)
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, ok := st.row("acme/app", "pulls"); ok && p.Data != nil {
		t.Fatalf("a read the webhook overtook was saved: %+v", p)
	}
	if p, ok := st.row("acme/app", "queue"); !ok || p.Data == nil {
		t.Fatal("the other parts weren't saved")
	}
}

// A part saved by a newer version (another version number, or fields this
// one doesn't know) is ignored and read again; the others are used.
func TestSavedSnapshotNewerVersionReadAgain(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		`{"v":1,"queue":3,"later":true}`,
		`{"v":2,"queue":3}`,
		`not json`,
		`{"v":1,"queue":3}{}`,
	} {
		var mu sync.Mutex
		clock := now
		st := &memSnapshots{}
		host := &countHost{fake: savedFake()}
		a := savedRouter(t, host, st, &clock, &mu)
		freshStatus(t, a)
		if err := a.FlushSaved(context.Background()); err != nil {
			t.Fatal(err)
		}
		st.put(store.SnapshotPart{Repo: "acme/app", Part: "queue", ReadAt: now, Data: []byte(data)})
		st.put(store.SnapshotPart{Repo: "acme/app", Part: "later-part", ReadAt: now, Data: []byte(`{"v":1}`)})
		host.reads()
		b := savedRouter(t, host, st, &clock, &mu)
		freshStatus(t, b)
		if n := host.reads(); n != [6]int{0, 0, 0, 1, 0, 0} {
			t.Errorf("saved queue %s: reads %v, want the queue alone, once", data, n)
		}
	}
	// Recent and main saved for another default branch than the saved one
	// aren't used: they are read again.
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	host := &countHost{fake: savedFake()}
	a := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, a)
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.put(store.SnapshotPart{Repo: "acme/app", Part: "info", ReadAt: now, Data: []byte(`{"v":1,"branch":"develop"}`)})
	host.reads()
	b := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, b)
	if n := host.reads(); n != [6]int{0, 0, 1, 0, 1, 0} {
		t.Errorf("recent and main saved for another branch: reads %v, want recent and main again, nothing else", n)
	}
}

// With the database down the router works as without one: every part is
// read from the git host, the board is the same, and decisions are made.
func TestSavedSnapshotDatabaseDown(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{down: true}
	host := &countHost{fake: savedFake()}
	without := savedRouter(t, &countHost{fake: savedFake()}, nil, &clock, &mu)
	want := freshStatus(t, without)
	r := savedRouter(t, host, st, &clock, &mu)
	got := freshStatus(t, r)
	if n := host.reads(); n != [6]int{1, 1, 1, 1, 1, 1} {
		t.Fatalf("database down: reads %v, want every part once", n)
	}
	if !sameBoard(got, want) {
		t.Fatalf("database down: board %+v, want %+v", got, want)
	}
	if err := r.FlushSaved(context.Background()); err == nil {
		t.Fatal("a write to a database that is down reported no error")
	}
	res, err := r.Next(context.Background(), "acme/app", "octo/builder-1")
	if err != nil || res.Task == nil {
		t.Fatalf("database down: Next = %+v, %v; want a task", res, err)
	}
	// The parts that weren't written wait as drops, written once the
	// database is back, so a copy never starts from what this one read
	// before.
	st.mu.Lock()
	st.down = false
	st.mu.Unlock()
	if err := r.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, ok := st.row("acme/app", "pulls"); !ok || p.Data != nil {
		t.Fatalf("after the database came back: %+v, want a drop", p)
	}
}

// Decisions on a new copy decide on the saved parts exactly as on parts
// read in memory at the same time: an open pull request's files still
// hold the task that needs them, and after a webhook the changed part is
// read fresh before the decision.
func TestSavedSnapshotDecisionsStayStrict(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	host := &countHost{fake: savedFake()}
	a := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, a)
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	host.reads()
	b := savedRouter(t, host, st, &clock, &mu)
	res, err := b.Next(context.Background(), "acme/app", "octo/builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task == nil || res.Task.Ref == "#10" {
		t.Fatalf("Next on the saved parts = %+v: #10's files are held by #7", res)
	}
	if n := host.reads(); n[1] != 0 || n[5] != 0 {
		t.Fatalf("Next on young saved parts read %v, want no pulls or files", n)
	}
	host.reads()
	// #7 closed: the webhook makes the next decision list them again,
	// and #10 is free.
	host.fake.mu.Lock()
	host.fake.open = nil
	host.fake.mu.Unlock()
	b.Changed("acme/app", Change{Pulls: true})
	res, err = b.Claim(context.Background(), "acme/app", "octo/builder-2", "#10", nil)
	if err != nil || res.Lease == nil {
		t.Fatalf("Claim of #10 after #7 closed = %+v, %v", res, err)
	}
	if n := host.reads(); n[1] != 1 {
		t.Fatalf("Claim after the webhook read the open pull requests %d times, want 1", n[1])
	}
}

// Runs saved before they had neutral words read as before, and are written in
// the same form, so server copies of either version read each other's.
func TestSavedRunsKeepTheirForm(t *testing.T) {
	t.Parallel()
	const old = `[{"id":7,"name":"ci","head_branch":"main","head_sha":"aaa","event":"push","path":".github/workflows/ci.yml","status":"completed","conclusion":"failure","created_at":"2026-12-01T10:00:00Z","html_url":"https://ci.example/7","run_attempt":2,"run_started_at":"2026-12-01T10:01:00Z","updated_at":"2026-12-01T10:05:00Z"},` +
		`{"id":8,"status":"completed","conclusion":"timed_out","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z","kind":"check"},` +
		`{"id":9,"status":"completed","conclusion":"startup_failure","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z","kind":"status"},` +
		`{"id":10,"status":"completed","conclusion":"success","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z"},` +
		`{"id":11,"status":"completed","conclusion":"cancelled","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z"},` +
		`{"id":12,"status":"completed","conclusion":"neutral","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z"},` +
		`{"id":13,"status":"in_progress","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z"},` +
		`{"id":14,"created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:05:00Z"}]`
	var saved []savedRun
	if err := json.Unmarshal([]byte(old), &saved); err != nil {
		t.Fatal(err)
	}
	runs := savedRuns(saved)
	var failing []string
	for _, r := range runs {
		if r.Failing() {
			failing = append(failing, r.ID)
		}
	}
	if !slices.Equal(failing, []string{"7", "8", "9"}) || runs[5].Result == codehost.RunPassed || runs[7].Status != "" {
		t.Fatalf("failing %v, runs %+v", failing, runs)
	}
	if again, err := json.Marshal(toSavedRuns(runs)); err != nil || string(again) != old {
		t.Fatalf("saved again (%v):\n got %s\nwant %s", err, again, old)
	}
	if text := savedRuns(toSavedRuns([]codehost.Run{{ID: "{a-b}"}})); text[0].ID != "{a-b}" {
		t.Fatalf("an ID that isn't a number came back as %q", text[0].ID)
	}
}

// Pull requests saved before they had neutral words read as before: whose
// they are, and whether they come from a fork, which an unknown one does.
func TestSavedPullsReadTheirOldForm(t *testing.T) {
	t.Parallel()
	const own, fork = `{"id":1,"full_name":"Acme/App","private":true,"created_at":"2026-01-01T10:00:00Z"}`, `{"id":2,"full_name":"octo/app"}`
	for _, c := range []struct {
		name, saved       string
		person, otherRepo bool
		state             codehost.ChangeState
	}{
		{"a person's", `{"number":5,"state":"open","login":"octo","user_type":"User","head_repo":` + own + `,"base_repo":{"full_name":"acme/app"},"created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:00:00Z"}`, true, false, codehost.ChangeOpen},
		{"a bot's", `{"number":5,"state":"open","login":"ci[bot]","user_type":"Bot","head_repo":` + own + `,"base_repo":` + own + `}`, false, false, codehost.ChangeOpen},
		{"an unknown account", `{"number":5,"state":"open","login":"octo","head_repo":` + own + `,"base_repo":` + own + `}`, false, false, codehost.ChangeOpen},
		{"a fork's", `{"number":5,"state":"open","login":"octo","user_type":"User","head_repo":` + fork + `,"base_repo":` + own + `}`, true, true, codehost.ChangeOpen},
		{"a deleted fork's", `{"number":5,"state":"closed","login":"octo","user_type":"User","base_repo":` + own + `}`, true, true, codehost.ChangeClosed},
		{"nothing known", `{"number":5,"state":"open"}`, false, true, codehost.ChangeOpen},
		{"merged", `{"number":5,"state":"closed","merged_at":"2026-12-01T10:00:00Z","merge_commit_sha":"abc","login":"octo","user_type":"User","head_repo":` + own + `,"base_repo":` + own + `}`, true, false, codehost.ChangeMerged},
	} {
		var s savedPull
		if err := json.Unmarshal([]byte(c.saved), &s); err != nil {
			t.Fatal(err)
		}
		got := s.pull()
		if got.AuthorIsBot == c.person || got.FromFork != c.otherRepo || got.State != c.state {
			t.Errorf("%s: %+v", c.name, got)
		}
		if again := toSavedPull(got).pull(); !reflect.DeepEqual(again, got) {
			t.Errorf("%s saved again: %+v, want %+v", c.name, again, got)
		}
	}
}

// Every field of a pull request and a run comes back as it was saved, so
// what a new copy shows and decides on is what was read. A field added to
// codehost.Change or codehost.Run fails here until it is saved too.
func TestSavedSnapshotRoundTrip(t *testing.T) {
	t.Parallel()
	var p codehost.Change
	fillAll(t, reflect.ValueOf(&p).Elem())
	p.State, p.Ref, p.AuthorID, p.WebURL = codehost.ChangeMerged, "#"+strconv.Itoa(p.Number), p.AuthorLogin, "" // told by the others, or not kept
	if got := toSavedPull(p).pull(); !reflect.DeepEqual(got, p) {
		t.Fatalf("pull request after saving:\n got %+v\nwant %+v", got, p)
	}
	var run codehost.Run
	fillAll(t, reflect.ValueOf(&run).Elem())
	run.Kind, run.Status, run.Result, run.Failure = codehost.KindCheck, codehost.RunFinished, codehost.RunFailed, codehost.FailureTimedOut
	if got := savedRuns(toSavedRuns([]codehost.Run{run})); !reflect.DeepEqual(got, []codehost.Run{run}) {
		t.Fatalf("run after saving:\n got %+v\nwant %+v", got, run)
	}
	snap := &snapshot{branch: "main", open: []codehost.Change{p}, failing: []codehost.Run{run}, lost: []codehost.Run{run},
		merged: []mergedCloses{{pr: 4, closes: []int{5}, at: now}}, greenAt: now, redFrom: now.Add(time.Minute), mainKnown: true, mainUntested: true, mainFixRunning: true}
	snap.signals.MainRed, snap.signals.CIQueue, snap.signals.MergeHours = true, 4, 1.5
	for part := range nParts {
		data, err := encodePart(snap, part)
		if err != nil {
			t.Fatal(err)
		}
		s, err := decodePart(data)
		if err != nil {
			t.Fatalf("%s: %v", partNames[part], err)
		}
		if part == partRecent && (len(s.Merged) != 1 || !s.Merged[0].At.Equal(now)) {
			t.Fatalf("recent part: %+v, want the merge time kept", s.Merged)
		}
		if part == partRecent && (len(s.Merged) != 1 || !s.Merged[0].At.Equal(now)) {
			t.Fatalf("recent part: %+v, want the merge time kept", s.Merged)
		}
		if part == partMain && (s.Main == nil || !s.Main.Known || !s.Main.Untested) {
			t.Fatalf("main part: %+v, want that no tests have run kept", s.Main)
		}
		if part == partPulls && (len(s.Pulls) != 1 || !reflect.DeepEqual(s.Pulls[0].pull(), p)) {
			t.Fatalf("pulls part: %+v", s.Pulls)
		}
	}
}

// The board says when no test has run on main and when its runs couldn't be
// read, and a new copy that starts from the saved parts says the same (#1646).
func TestStatusSaysWhenMainIsNotKnown(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	untested := savedFake()
	untested.runs = nil
	host := &countHost{fake: untested}
	a := savedRouter(t, host, st, &clock, &mu)
	first := freshStatus(t, a)
	if err := a.FlushSaved(t.Context()); err != nil {
		t.Fatal(err)
	}
	host.reads()
	again := freshStatus(t, savedRouter(t, host, st, &clock, &mu))
	if n := host.reads(); n[4] != 0 {
		t.Fatalf("the new copy read main's runs %d times, want the saved part", n[4])
	}
	for name, got := range map[string]Status{"read": first, "from the saved part": again} {
		if !got.MainUntested || got.MainUnread || got.MainRed {
			t.Errorf("no runs on main, %s: untested %v, unread %v, red %v", name, got.MainUntested, got.MainUnread, got.MainRed)
		}
	}
	if got := freshStatus(t, newRouter(t, savedFake())); got.MainUntested || got.MainUnread {
		t.Errorf("main has runs: untested %v, unread %v", got.MainUntested, got.MainUnread)
	}
	unread := newRouter(t, baseFake())
	unread.Src = &runsFailFirst{fake: baseFake()}
	if got := freshStatus(t, unread); !got.MainUnread || got.MainUntested {
		t.Errorf("main's runs can't be read: unread %v, untested %v", got.MainUnread, got.MainUntested)
	}
}

// fillAll sets every field reachable from v to a value that isn't zero.
func fillAll(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64:
		v.SetInt(2)
	case reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillAll(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillAll(t, v.Index(0))
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(now))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillAll(t, v.Field(i))
			}
		}
	default:
		t.Fatalf("fillAll: no value for %s", v.Type())
	}
}

// Without FlushSaved, saves and drops are written in the background, in
// order: the drop after the save it follows.
func TestSavedSnapshotWrittenInBackground(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		clock := now
		st := &memSnapshots{}
		host := &countHost{fake: savedFake()}
		a := savedRouter(t, host, st, &clock, &mu)
		a.SaveDelay = time.Millisecond
		wait := func(what string, ok func(store.SnapshotPart, bool) bool) {
			t.Helper()
			for range 10000 {
				if ok(st.row("acme/app", "pulls")) {
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatalf("%s: never written", what)
		}
		freshStatus(t, a)
		wait("the save", func(p store.SnapshotPart, ok bool) bool { return ok && p.Data != nil })
		a.Changed("acme/app", Change{Pulls: true})
		wait("the drop", func(p store.SnapshotPart, ok bool) bool { return ok && p.Data == nil })
	})
}

// After a failed write the drops are written again by themselves once the
// database answers, with no other part queued; repeated failures back off
// on one timer (#3788).
func TestSavedSnapshotRetriesAfterFailedWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		clock := now
		st := &memSnapshots{down: true}
		host := &countHost{fake: savedFake()}
		a := savedRouter(t, host, st, &clock, &mu)
		a.SaveDelay = time.Millisecond
		freshStatus(t, a)
		wait := func(what string, ok func() bool) {
			t.Helper()
			for range 20000 {
				if ok() {
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatalf("%s: never happened", what)
		}
		timers := func() (fails int, in time.Duration, armed bool) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.saved.fails, a.saved.retryIn, a.saved.timer != nil
		}
		// Failures keep coming back, each wait longer than the one before.
		var last time.Duration
		wait("a second retry", func() bool {
			f, in, _ := timers()
			if in > last {
				last = in
			}
			return f >= 3 && last >= 4*time.Millisecond
		})
		if _, _, armed := timers(); !armed {
			// Between a timer firing and its retry: let it settle, then check.
			wait("one timer armed", func() bool { _, _, ok := timers(); return ok })
		}
		st.mu.Lock()
		st.down = false
		st.mu.Unlock()
		wait("the drop", func() bool {
			p, ok := st.row("acme/app", "pulls")
			return ok && p.Data == nil
		})
		wait("failures reset", func() bool { f, _, _ := timers(); return f == 0 })
	})
}

// restartedClaims saves a first copy's snapshot with pull request #7 open
// (branch feat/7), gives branch feat/7 a claim, and returns a new copy
// started two minutes later (the saved parts are past CacheFor, so its
// first read of the open list is from the git host) that shares the claims
// (they live in the database) with the first.
func restartedClaims(t *testing.T, host *countHost) (b *Router, claim lease.Lease) {
	t.Helper()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	a := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, a)
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	claim, err := a.Leases.Grant("acme/app", "octo/builder-1", "feat/7", []string{"api/**"}, 2*time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	clock = clock.Add(2 * time.Minute)
	mu.Unlock()
	b = savedRouter(t, host, st, &clock, &mu)
	b.Leases = a.Leases
	b.Leases.Now = b.Now
	return b, claim
}

// A claim whose pull request closed without merging while no copy ran is
// marked pr_closed at start, when the first read of the open list (the one
// a new copy makes anyway) no longer shows it: its agent stops, the claim
// stays as the webhook leaves it (a reopen can renew it), and no read is
// made per claim (#4202).
func TestSavedSnapshotMarksClaimOfClosedPull(t *testing.T) {
	t.Parallel()
	host := &countHost{fake: savedFake()}
	b, claim := restartedClaims(t, host)
	host.fake.mu.Lock()
	host.fake.open = nil // closed while no copy ran
	host.fake.mu.Unlock()
	host.reads()
	freshStatus(t, b)
	if n := host.reads(); n[1] != 1 {
		t.Fatalf("open list read %d times, want once (no read per claim)", n[1])
	}
	if _, ok := b.Leases.Get(claim.ID, b.Now()); !ok {
		t.Fatal("the claim of a pull request closed without merging was released, want it kept")
	}
	ends, err := b.Leases.ReadEnds("acme/app", b.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(ends) != 1 || ends[0].Reason != lease.EndPRClosed {
		t.Fatalf("end records %+v, want one pr_closed so its agent stops", ends)
	}
}

// A claim whose pull request merged while no copy ran is released with
// pr_merged.
func TestSavedSnapshotReleasesClaimOfMergedPull(t *testing.T) {
	t.Parallel()
	host := &countHost{fake: savedFake()}
	b, claim := restartedClaims(t, host)
	m := now.Add(-time.Minute)
	host.fake.mu.Lock()
	host.fake.open = nil
	host.fake.recent = []github.PullRequest{{Number: 7, CreatedAt: m.Add(-time.Hour), MergedAt: &m}}
	host.fake.mu.Unlock()
	freshStatus(t, b)
	if _, ok := b.Leases.Get(claim.ID, b.Now()); ok {
		t.Fatal("the claim of the merged pull request is still held")
	}
	ends, err := b.Leases.ReadEnds("acme/app", b.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(ends) != 1 || ends[0].Reason != lease.EndPRMerged {
		t.Fatalf("end records %+v, want one pr_merged", ends)
	}
}

// A claim whose pull request is still open at start is kept.
func TestSavedSnapshotKeepsClaimOfOpenPull(t *testing.T) {
	t.Parallel()
	host := &countHost{fake: savedFake()}
	b, claim := restartedClaims(t, host)
	freshStatus(t, b)
	if _, ok := b.Leases.Get(claim.ID, b.Now()); !ok {
		t.Fatal("the claim of a pull request that is still open was released")
	}
}

// An open list that may have been cut off proves nothing: no claim is
// released on it.
func TestSavedSnapshotCutOffListReleasesNothing(t *testing.T) {
	t.Parallel()
	host := &countHost{fake: savedFake()}
	b, claim := restartedClaims(t, host)
	var open []github.PullRequest
	for i := 100; i < 100+maxCachedPulls; i++ {
		open = append(open, samePull(i, "other/"+strconv.Itoa(i), "x"))
	}
	host.fake.mu.Lock()
	host.fake.open = open
	host.fake.mu.Unlock()
	freshStatus(t, b)
	if _, ok := b.Leases.Get(claim.ID, b.Now()); !ok {
		t.Fatal("a claim was released on a list that may be cut off")
	}
}

// Main saved as red stays red for a new copy that can't read main's runs
// yet (fail closed): the fix-main task goes out, no ordinary one.
func TestSavedSnapshotRedMainStaysRedWhenUnread(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	f := savedFake()
	f.runs = redRuns()
	host := &countHost{fake: f}
	a := savedRouter(t, host, st, &clock, &mu)
	freshStatus(t, a)
	if err := a.FlushSaved(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := &runsFailFirst{fake: f} // the runs can't be read after the restart
	b := savedRouter(t, &countHost{fake: f}, st, &clock, &mu)
	b.Src = h
	res, err := b.Next(context.Background(), "acme/app", "octo/builder-2")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task == nil || res.Task.Ref != FixMainRef {
		t.Fatalf("saved red main, runs unreadable: %+v, want the fix-main task", res)
	}
}

// In requests mode (SaveNow) nothing waits for a timer: the save is in the
// store when the read that made it returns, a drop when the change that
// made it returns, and a write that failed is made again by the next
// change (#4906).
func TestSavedSnapshotWrittenAtOnceInRequestsMode(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	clock := now
	st := &memSnapshots{}
	host := &countHost{fake: savedFake()}
	a := savedRouter(t, host, st, &clock, &mu)
	a.SaveDelay = 0 // the default delay would be a timer in always mode
	a.SaveNow = true
	freshStatus(t, a)
	if p, ok := st.row("acme/app", "pulls"); !ok || p.Data == nil {
		t.Fatalf("after the read, the saved pulls are %+v %v, want a save", p, ok)
	}
	a.Changed("acme/app", Change{Pulls: true})
	if p, ok := st.row("acme/app", "pulls"); !ok || p.Data != nil {
		t.Fatalf("after the change, the saved pulls are %+v %v, want a drop", p, ok)
	}
	a.mu.Lock()
	armed := a.saved.timer != nil
	a.mu.Unlock()
	if armed {
		t.Fatal("a timer is armed in requests mode")
	}
	// A failed write waits, with no timer, and the next change writes it.
	freshStatus(t, a)
	st.mu.Lock()
	st.down = true
	st.mu.Unlock()
	a.Changed("acme/app", Change{Pulls: true})
	a.mu.Lock()
	waiting, armed := len(a.saved.pend), a.saved.timer != nil
	a.mu.Unlock()
	if waiting == 0 || armed {
		t.Fatalf("after a failed write: %d waiting, timer armed %v; want some waiting and no timer", waiting, armed)
	}
	st.mu.Lock()
	st.down = false
	st.mu.Unlock()
	a.Invalidate("other/repo")
	if p, ok := st.row("acme/app", "pulls"); !ok || p.Data != nil {
		t.Fatalf("after the next change, the saved pulls are %+v %v, want the drop written", p, ok)
	}
}
