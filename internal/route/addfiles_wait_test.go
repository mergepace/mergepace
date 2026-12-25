package route

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// memWaits is PRWaitStore in memory, shared by routers as the database is
// by server copies; fail makes every call fail.
type memWaits struct {
	mu    sync.Mutex
	rows  []PRWait
	fail  bool
	ended int
	// failEndReservations makes only EndTaskReservations fail.
	failEndReservations bool
}

func (m *memWaits) SaveTaskWait(_ context.Context, repo, task string, pr int, file string, at time.Time, _ time.Duration, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("database down")
	}
	for i, w := range m.rows {
		if strings.EqualFold(w.Task, task) && w.PR == pr {
			m.rows[i].ReservedAt = time.Time{} // a wait again
			return nil
		}
	}
	m.rows = append(m.rows, PRWait{Task: strings.ToLower(task), PR: pr, File: file, SavedAt: at})
	return nil
}

func (m *memWaits) TaskWaits(context.Context, string, int) ([]PRWait, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("database down")
	}
	return slices.Clone(m.rows), nil
}

func (m *memWaits) EndTaskWaits(_ context.Context, _ string, pr int, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("database down")
	}
	for i, w := range m.rows {
		if w.PR == pr && w.SavedAt.Before(before) && w.ReservedAt.IsZero() {
			m.ended++
			m.rows[i].ReservedAt = before
		}
	}
	// A wait without a file reserves nothing: deleted.
	m.rows = slices.DeleteFunc(m.rows, func(w PRWait) bool { return !w.ReservedAt.IsZero() && w.File == "" })
	return nil
}

func (m *memWaits) EndTaskReservations(_ context.Context, _ string, task string, files []string, through time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail || m.failEndReservations {
		return errors.New("database down")
	}
	m.rows = slices.DeleteFunc(m.rows, func(w PRWait) bool {
		return strings.EqualFold(w.Task, task) && slices.Contains(files, w.File) && !w.ReservedAt.IsZero() && !w.ReservedAt.After(through)
	})
	return nil
}

func (m *memWaits) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

// waitRouter is newRouter on baseFake (#10 clashes with open PR #7,
// which changes backend/api/users.go) with waits kept in w and a clock
// the test moves.
func waitRouter(t *testing.T, f *fake, w *memWaits, at *time.Time) *Router {
	t.Helper()
	r := newRouter(t, f)
	r.PRWaits = w
	r.Now = func() time.Time { return *at }
	return r
}

// When add_files refuses a file an open pull request holds, the task
// waits for that pull request by itself (#3522): the answer says so,
// next_task and claim_task skip the task (on any copy, after a restart
// too), the queue doesn't count it as free, and the pull request's close
// ends the wait.
func TestAddFilesWaitsForPullRequest(t *testing.T) {
	t.Parallel()
	ctx := WithHolder(context.Background(), "account:1")
	at := now
	f := baseFake()
	w := &memWaits{}
	r := waitRouter(t, f, w, &at)
	mine, err := r.Claim(ctx, "acme/app", "octo/b1", "#11", []string{"web/src/settings/a.ts"})
	if err != nil || mine.Status != Assigned {
		t.Fatalf("claim: %+v %v", mine, err)
	}
	res, err := r.AddFiles(ctx, mine.Lease.ID, []string{"backend/api/users.go", "web/src/x.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Conflict || !slices.Equal(res.WaitsFor, []int{7}) || len(res.Added) != 0 || !slices.Equal(res.Paths, []string{"web/src/settings/a.ts"}) {
		t.Fatalf("add_files: %+v, want a conflict waiting for #7, nothing added", res)
	}
	if !strings.Contains(res.Reason, "This task now waits for #7. Release the claim") || strings.Contains(res.Reason, "After:") || strings.Contains(res.Reason, "Added") {
		t.Errorf("reason %q", res.Reason)
	}
	if w.count() != 1 || w.rows[0].Task != "#11" || w.rows[0].PR != 7 || w.rows[0].File != "backend/api/users.go" {
		t.Fatalf("saved %+v", w.rows)
	}
	if err := r.Leases.Release(mine.Lease.ID); err != nil {
		t.Fatal(err)
	}
	at = at.Add(5 * time.Minute) // past the release's grace
	r.Invalidate("acme/app")

	// next_task skips #11 for #7 (and #10 clashes with #7): #12.
	got := next(t, r, "octo/b2")
	if got.Status != Assigned || got.Task.Ref != "#12" {
		t.Fatalf("next: %+v, want #12", got)
	}
	var skip *Skip
	for i, s := range got.Skipped {
		if s.Task == "#11" {
			skip = &got.Skipped[i]
		}
	}
	if skip == nil || skip.With != "PR #7" || skip.Kind != SkipFiles || !slices.Equal(skip.Blockers, []string{"#7"}) ||
		!slices.Equal(skip.Conflicts, []string{"backend/api/users.go"}) {
		t.Fatalf("skipped %+v, want #11 held by PR #7", got.Skipped)
	}
	// claim_task refuses it the same way, as a file an open pull request
	// holds (so a refused start is recorded as such).
	cl, err := r.Claim(ctx, "acme/app", "octo/b3", "#11", []string{"web/src/settings/a.ts"})
	if err != nil || cl.Status != Conflict || !strings.Contains(cl.Reason, "waits for #7") {
		t.Fatalf("claim: %+v %v, want a conflict waiting for #7", cl, err)
	}
	if c, ok := startClaimOf(cl); !ok || c.HeldBy != 7 || c.File != "backend/api/users.go" {
		t.Errorf("start record %+v %v, want held by #7", c, ok)
	}
	// The queue doesn't count it as free.
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, qt := range q.Tasks {
		if qt.Ref == "#11" && qt.WaitsFor != "PR #7" {
			t.Errorf("queue: #11 waits for %q, want PR #7", qt.WaitsFor)
		}
	}
	if q.Ready != 0 {
		t.Errorf("queue ready %d, want 0 (#11 waits, #10 clashes, #12 is held)", q.Ready)
	}

	// A restart (a new router on the same database) still skips it.
	r2 := waitRouter(t, f, w, &at)
	if cl, _ := r2.Claim(ctx, "acme/app", "octo/b4", "#11", []string{"web/src/settings/a.ts"}); cl.Status != Conflict {
		t.Fatalf("after a restart: %+v, want a conflict", cl)
	}

	// #7 merges or closes: the event's read no longer lists it, the wait
	// ends and the task goes out again.
	f.mu.Lock()
	f.open = nil
	f.mu.Unlock()
	at = at.Add(time.Minute)
	r2.Invalidate("acme/app")
	if cl, err := r2.Claim(ctx, "acme/app", "octo/b4", "#11", []string{"web/src/settings/a.ts"}); err != nil || cl.Status != Assigned ||
		!slices.Equal(cl.Lease.Paths, []string{"web/src/settings/a.ts", "backend/api/users.go"}) {
		t.Fatalf("after #7 closed: %+v %v, want assigned with the file it waited for", cl, err)
	}
	if w.count() != 0 {
		t.Errorf("waits left after #7 closed: %+v", w.rows)
	}
}

// A file another claim holds (no pull request) is refused as before and
// saves no wait; without a database, or when saving fails, the answer is
// today's and nothing waits.
func TestAddFilesWaitOnlyForPullRequests(t *testing.T) {
	t.Parallel()
	one := WithHolder(context.Background(), "account:1")
	two := WithHolder(context.Background(), "account:2")
	at := now
	w := &memWaits{}
	r := waitRouter(t, baseFake(), w, &at)
	mine, _ := r.Claim(one, "acme/app", "octo/b1", "#11", []string{"web/src/settings/a.ts"})
	theirs, _ := r.Claim(two, "acme/app", "octo/b2", "#12", []string{"docs/a.md"})
	if mine.Status != Assigned || theirs.Status != Assigned {
		t.Fatalf("claims: %+v %+v", mine, theirs)
	}
	res, err := r.AddFiles(one, mine.Lease.ID, []string{"docs/a.md"})
	if err != nil || res.Status != Conflict || len(res.WaitsFor) != 0 || !strings.Contains(res.Reason, "After: #N") {
		t.Fatalf("claim clash: %+v %v, want today's conflict", res, err)
	}
	if w.count() != 0 {
		t.Fatalf("a claim's clash saved a wait: %+v", w.rows)
	}
	// Saving fails: today's answer, nothing saved.
	w.fail = true
	res, err = r.AddFiles(one, mine.Lease.ID, []string{"backend/api/users.go"})
	if err != nil || res.Status != Conflict || len(res.WaitsFor) != 0 || !strings.Contains(res.Reason, "After: #N") {
		t.Fatalf("save failed: %+v %v, want today's conflict", res, err)
	}
	// No store at all: the same.
	r.PRWaits = nil
	res, err = r.AddFiles(one, mine.Lease.ID, []string{"backend/api/users.go"})
	if err != nil || len(res.WaitsFor) != 0 || !strings.Contains(res.Reason, "After: #N") {
		t.Fatalf("no store: %+v %v", res, err)
	}
}

// A wait ends only when the open pull requests list that no longer has its
// pull request was read well after the wait was saved: one saved after the
// list (another copy, a pull request newer than the list) still holds.
func TestPRWaitsEndOnlyOnANewerList(t *testing.T) {
	t.Parallel()
	listed := now
	w := &memWaits{rows: []PRWait{
		{Task: "#1", PR: 8, SavedAt: listed.Add(-10 * time.Second)}, // within the skew: kept
		{Task: "#2", PR: 9, SavedAt: listed.Add(-time.Hour)},        // ended
	}}
	r := newRouter(t, baseFake())
	r.PRWaits = w
	snap := &snapshot{}
	snap.partAt[partPulls] = listed
	got := r.prWaits(context.Background(), "acme/app", snap)
	if _, ok := got["#1"]; !ok || len(got) != 1 {
		t.Fatalf("waits %+v, want #1 only", got)
	}
	if w.count() != 1 || w.rows[0].PR != 8 || w.ended != 1 {
		t.Fatalf("left %+v (ended %d), want #8's wait", w.rows, w.ended)
	}
	// Waits that can't be read hold nothing, as before they were kept.
	w.fail = true
	if got := r.prWaits(context.Background(), "acme/app", snap); len(got) != 0 {
		t.Fatalf("unreadable waits: %+v", got)
	}
}

// A wait for the task's own pull request never holds its own claim (a fix
// round on it).
func TestClaimIgnoresWaitForOwnPull(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.PRWaits = &memWaits{rows: []PRWait{{Task: "#11", PR: 7, SavedAt: now}}}
	snap := &snapshot{}
	snap.partAt[partPulls] = now
	waits := r.prWaits(context.Background(), "acme/app", snap)
	if _, waits := claimPRWait("#11", nil, waits, map[int]string{7: "b"}); waits {
		t.Fatal("waits for its own pull request")
	}
	if _, waits := claimPRWait("#11", nil, waits, nil); !waits {
		t.Fatal("doesn't wait for another pull request")
	}
}

// A merge or close a webhook carried ends the waits for that pull request
// at once, even one saved seconds after the last full list; a wait for a
// pull request still open stays, and one saved after the event stays.
func TestPRWaitsEndOnTheMergeEvent(t *testing.T) {
	t.Parallel()
	listed := now
	merged := listed.Add(20 * time.Second)
	w := &memWaits{rows: []PRWait{
		{Task: "#1", PR: 8, SavedAt: listed.Add(5 * time.Second)}, // merged since: ends
		{Task: "#2", PR: 9, SavedAt: listed.Add(5 * time.Second)}, // still open: stays
		{Task: "#3", PR: 8, SavedAt: merged.Add(time.Second)},     // saved after the event: stays
	}}
	r := newRouter(t, baseFake())
	r.PRWaits = w
	snap := &snapshot{open: neutral([]github.PullRequest{{Number: 9, State: "open"}}), endedPulls: map[int]time.Time{8: merged}}
	snap.partAt[partPulls] = listed
	got := r.prWaits(context.Background(), "acme/app", snap)
	if _, ok := got["#1"]; ok {
		t.Errorf("#1 still waits for a merged pull request: %+v", got)
	}
	if _, ok := got["#2"]; !ok {
		t.Errorf("#2 stopped waiting for an open pull request: %+v", got)
	}
	if _, ok := got["#3"]; !ok {
		t.Errorf("#3 (saved after the event) stopped waiting: %+v", got)
	}
	if w.ended != 1 {
		t.Errorf("ended %d waits, want 1", w.ended)
	}
}

// carryEnded notes a carried close, keeps the earlier time, and forgets a
// pull request that was reopened.
func TestCarryEnded(t *testing.T) {
	t.Parallel()
	t0, t1 := now, now.Add(time.Minute)
	closed := func(n int, at time.Time) pendPull {
		return pendPull{pr: github.PullRequest{Number: n, State: "closed", UpdatedAt: at}.Neutral()}
	}
	reopened := pendPull{pr: github.PullRequest{Number: 4, State: "open", UpdatedAt: t1}.Neutral()}
	got := carryEnded(map[int]time.Time{3: t0, 4: t0}, []pendPull{closed(3, t1), closed(5, t1), reopened}, t1)
	if len(got) != 2 || !got[3].Equal(t0) || !got[5].Equal(t1) {
		t.Fatalf("ended %+v, want #3 at the earlier time and #5", got)
	}
}

// The decision made on a pull request's merge event frees a task waiting
// for it, though the wait was saved seconds after the last full list; a
// wait for a pull request still open stays.
func TestPRWaitEndsInTheDecisionOnTheMergeEvent(t *testing.T) {
	t.Parallel()
	r, cf, advance := partsRouter(t)
	cf.fake.files[8] = []string{"web/a.go"}
	advance(10 * time.Second) // the waits are saved after the list was read
	saved := r.now()
	w := &memWaits{rows: []PRWait{
		{Task: "#11", PR: 7, SavedAt: saved},
		{Task: "#12", PR: 8, SavedAt: saved},
	}}
	r.PRWaits = w
	opened := pull(8, "bbb", now)
	r.Changed("acme/app", Change{Pull: neutralOf(opened)})
	s := decide(t, r)
	got := r.prWaits(context.Background(), "acme/app", s)
	if len(got) != 2 {
		t.Fatalf("both pull requests are open: waits %+v", got)
	}

	advance(time.Second)
	closed := pull(7, "aaa", r.now())
	closed.State = "closed"
	r.Changed("acme/app", Change{Pull: neutralOf(closed), Merged: true})
	s = decide(t, r)
	got = r.prWaits(context.Background(), "acme/app", s)
	if _, ok := got["#11"]; ok || len(got) != 1 {
		t.Fatalf("after #7 merged: waits %+v, want #12's only", got)
	}
	if w.count() != 1 || w.rows[0].PR != 8 {
		t.Fatalf("left %+v, want #8's wait", w.rows)
	}
}

// reservedRouter is waitRouter after #7 closed, with backend/api/users.go
// reserved for #11 since at (its wait for #7 ended): #10 lists
// backend/api/**, #12 has no Paths line and never waited.
func reservedRouter(t *testing.T, w *memWaits, at *time.Time) (*Router, *fake) {
	t.Helper()
	f := baseFake()
	f.open, f.files = nil, nil
	w.rows = append(w.rows, PRWait{Task: "#11", PR: 7, File: "backend/api/users.go", SavedAt: at.Add(-time.Hour), ReservedAt: *at})
	return waitRouter(t, f, w, at), f
}

func skipOf(res Result, task string) *Skip {
	for i, s := range res.Skipped {
		if s.Task == task {
			return &res.Skipped[i]
		}
	}
	return nil
}

const reservedWith = "waits for #11, which waited for this file first"

// A task whose wait ended keeps the file it waited for (#4977): another
// task listing it is skipped as a file clash (next_task, claim_task,
// add_files, the queue's count) on any server copy, the waiting task goes
// out with the file in its claim, and then the reservation is gone.
func TestEndedWaitReservesFile(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, f := reservedRouter(t, w, &at)
	ctx := WithHolder(context.Background(), "account:1")

	// claim_task for #10, which lists the reserved file: refused.
	cl, err := r.Claim(ctx, "acme/app", "octo/b1", "#10", []string{"backend/api/**"})
	if err != nil || cl.Status != Conflict {
		t.Fatalf("claim #10: %+v %v, want a conflict", cl, err)
	}
	if s := skipOf(cl, "#10"); s == nil || s.With != reservedWith || s.Kind != SkipFiles || !slices.Equal(s.Blockers, []string{"#11"}) {
		t.Fatalf("claim #10 skipped %+v", cl.Skipped)
	}
	// The queue counts #10 under the files #11 waits for, not as free.
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, qt := range q.Tasks {
		if qt.Ref == "#10" && qt.WaitsFor != reservedWith {
			t.Errorf("queue: #10 waits for %q", qt.WaitsFor)
		}
	}
	if len(q.FileWaits) != 1 || q.FileWaits[0].Holder != "#11" {
		t.Errorf("queue file waits %+v, want #10 under #11", q.FileWaits)
	}

	// Another server copy (same claims, same database): next_task hands out
	// #11 (#10 is skipped), its claim has the file, the reservation ends.
	r2 := waitRouter(t, f, w, &at)
	r2.Leases = r.Leases
	got := next(t, r2, "octo/b2")
	if got.Status != Assigned || got.Task.Ref != "#11" {
		t.Fatalf("next: %+v, want #11", got)
	}
	// #11 holds the reservation, so it goes before #10 (#4978): #10 isn't
	// even looked at.
	if skipOf(got, "#10") != nil {
		t.Fatalf("next skipped %+v, want #11 first with no skip", got.Skipped)
	}
	if !slices.Contains(got.Lease.Paths, "backend/api/users.go") || !slices.Contains(got.Task.Paths, "backend/api/users.go") ||
		!slices.Contains(got.Lease.Paths, "web/src/settings/**") {
		t.Fatalf("claim paths %v / task paths %v, want the Paths and the reserved file", got.Lease.Paths, got.Task.Paths)
	}
	if w.count() != 0 {
		t.Fatalf("reservation left after the claim: %+v", w.rows)
	}
	// #10 now clashes with #11's claim, as with any claim; #12, which never
	// waited, goes out.
	got = next(t, r, "octo/b3")
	if got.Status != Assigned || got.Task.Ref != "#12" {
		t.Fatalf("next after: %+v, want #12", got)
	}
	if s := skipOf(got, "#10"); s == nil || !strings.Contains(s.With, "on #11") {
		t.Fatalf("#10 skipped %+v, want #11's claim", got.Skipped)
	}
}

// add_files for another task is refused a reserved file (no wait is saved
// for it), and the reserved task's own add_files isn't.
func TestAddFilesRefusesReservedFile(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, _ := reservedRouter(t, w, &at)
	ctx := WithHolder(context.Background(), "account:1")
	cl, err := r.Claim(ctx, "acme/app", "octo/b1", "#12", []string{"docs/a.md"})
	if err != nil || cl.Status != Assigned {
		t.Fatalf("claim #12: %+v %v", cl, err)
	}
	res, err := r.AddFiles(ctx, cl.Lease.ID, []string{"backend/api/users.go"})
	if err != nil || res.Status != Conflict || len(res.Added) != 0 || len(res.WaitsFor) != 0 {
		t.Fatalf("add_files: %+v %v, want a conflict and no wait", res, err)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0].With != reservedWith {
		t.Fatalf("conflicts %+v", res.Conflicts)
	}
	if w.count() != 1 {
		t.Fatalf("rows %+v, want the reservation only", w.rows)
	}
}

// A reservation ends by itself after prWaitKeep, still holds while its
// task isn't in the list read now, and nothing is reserved when the rows
// can't be read; a reserved task that can't start (here: waiting for another open pull
// request) keeps its reservation but holds no file (#5479).
func TestReservationEnds(t *testing.T) {
	t.Parallel()
	ctx := WithHolder(context.Background(), "account:1")
	t.Run("old", func(t *testing.T) {
		t.Parallel()
		at := now
		w := &memWaits{}
		r, _ := reservedRouter(t, w, &at)
		at = at.Add(prWaitKeep)
		if cl, err := r.Claim(ctx, "acme/app", "octo/b1", "#10", []string{"backend/api/**"}); err != nil || cl.Status != Assigned {
			t.Fatalf("claim #10 after prWaitKeep: %+v %v", cl, err)
		}
	})
	t.Run("task not listed", func(t *testing.T) {
		t.Parallel()
		// #11 isn't in the list read now (a question on it, say) but its
		// issue is open: the file stays kept for it, the strict answer.
		at := now
		w := &memWaits{}
		r, _ := closedReserved(t, w, &at, "open")
		got := next(t, r, "octo/b1")
		if got.Status != Assigned || got.Task.Ref != "#12" {
			t.Fatalf("next with #11 not listed: %+v, want #12", got)
		}
		if s := skipOf(got, "#10"); s == nil || s.With != reservedWith {
			t.Fatalf("#10 skipped %+v", got.Skipped)
		}
	})
	t.Run("unread", func(t *testing.T) {
		t.Parallel()
		at := now
		w := &memWaits{}
		r, _ := reservedRouter(t, w, &at)
		w.fail = true
		if got := next(t, r, "octo/b1"); got.Status != Assigned || got.Task.Ref != "#10" {
			t.Fatalf("next with the rows unread: %+v, want #10", got)
		}
	})
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		at := now
		w := &memWaits{}
		r, f := reservedRouter(t, w, &at)
		f.open = []github.PullRequest{{Number: 8}}
		f.files = map[int][]string{8: {"web/src/i18n/en.ts"}}
		w.rows = append(w.rows, PRWait{Task: "#11", PR: 8, File: "web/src/i18n/en.ts", SavedAt: at.Add(time.Minute)})
		// #11 can't start (#8 holds its other file), so its reservation
		// holds nothing (#5479): #10 goes, and the reservation is kept.
		got := next(t, r, "octo/b1")
		if got.Status != Assigned || got.Task.Ref != "#10" || skipOf(got, "#10") != nil {
			t.Fatalf("next: %+v, want #10 (#11 waits for #8 and holds nothing)", got)
		}
		if w.count() != 2 {
			t.Fatalf("rows %+v, want the wait and the reservation", w.rows)
		}
	})
}

// The decision on the merge event turns a wait with a file into a
// reservation at once; a wait without a file just ends.
func TestPRWaitEndBecomesReservation(t *testing.T) {
	t.Parallel()
	listed := now
	w := &memWaits{rows: []PRWait{
		{Task: "#11", PR: 9, File: "a.go", SavedAt: listed.Add(-time.Hour)},
		{Task: "#12", PR: 9, SavedAt: listed.Add(-time.Hour)},
	}}
	r := newRouter(t, baseFake())
	r.PRWaits = w
	snap := &snapshot{}
	snap.partAt[partPulls] = listed
	ws := r.readWaits(context.Background(), "acme/app", snap)
	if len(ws.waits) != 0 || !slices.Equal(ws.reserved["#11"], []string{"a.go"}) || len(ws.reserved) != 1 {
		t.Fatalf("state %+v, want a.go reserved for #11", ws)
	}
	if w.count() != 1 || w.rows[0].ReservedAt.IsZero() {
		t.Fatalf("rows %+v, want #11's reservation", w.rows)
	}
	// Ending fails: the file isn't reserved yet (the next decision ends it).
	w2 := &memWaits{rows: []PRWait{{Task: "#11", PR: 9, File: "a.go", SavedAt: listed.Add(-time.Hour)}}}
	r.PRWaits = failEnd{w2}
	if ws := r.readWaits(context.Background(), "acme/app", snap); len(ws.reserved) != 0 {
		t.Fatalf("reserved %+v though the end failed", ws.reserved)
	}
}

// failEnd is memWaits whose EndTaskWaits fails.
type failEnd struct{ *memWaits }

func (failEnd) EndTaskWaits(context.Context, string, int, time.Time) error {
	return errors.New("database down")
}

// A fix round on a task whose own pull request is open is never held by a
// file reserved for another task (that task may be waiting for it), while
// new work on the same files still is.
func TestFixRoundNotHeldByReservation(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, f := reservedRouter(t, w, &at)
	f.open = []github.PullRequest{samePull(8, "feat/10-api", "claude[bot]", 10)}
	f.files = map[int][]string{8: {"backend/api/users.go"}}
	ctx := WithHolder(context.Background(), "account:1")
	cl, err := r.Claim(ctx, "acme/app", "octo/b1", "#10", []string{"backend/api/users.go"})
	if err != nil || cl.Status != Assigned {
		t.Fatalf("fix round on #10: %+v %v, want assigned", cl, err)
	}
	if w.count() != 1 {
		t.Fatalf("rows %+v, want #11's reservation kept", w.rows)
	}
}

// closedReserved is a router where #11's wait for #7 ended (backend/api/
// users.go is reserved for it) and #11's issue is no longer a ready task:
// the git host says state, or can't say when it is "".
func closedReserved(t *testing.T, w *memWaits, at *time.Time, state string) (*Router, *stateFake) {
	t.Helper()
	f := baseFake()
	f.open, f.files = nil, nil
	f.issues = without(f.issues, 11)
	w.rows = append(w.rows, PRWait{Task: "#11", PR: 7, File: "backend/api/users.go", SavedAt: at.Add(-time.Hour), ReservedAt: *at})
	sf := &stateFake{fake: f, states: map[int]string{}}
	if state != "" {
		sf.states[11] = state
	}
	r := waitRouter(t, f, w, at)
	r.Src = sf // the same host, which can also read one issue's state
	return r, sf
}

// A reserved task whose issue is closed before it is handed out gives its
// file back at the next read (#4992): the reservation is deleted (saved, so
// another server copy agrees) and the task that needs the file goes out,
// not after 30 days. An issue that is still open, or that can't be read,
// keeps it.
func TestReservationEndsWhenTheTaskIsClosed(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, sf := closedReserved(t, w, &at, "closed")
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" {
		t.Fatalf("next: %+v, want #10", got)
	}
	if s := skipOf(got, "#10"); s != nil {
		t.Fatalf("#10 skipped: %+v", s)
	}
	if w.count() != 0 {
		t.Fatalf("the reservation of a closed task is left: %+v", w.rows)
	}
	if sf.reads != 1 {
		t.Fatalf("%d reads of the closed issue, want 1", sf.reads)
	}

	for name, state := range map[string]string{"still open": "open", "can't be read": ""} {
		w := &memWaits{}
		r, _ := closedReserved(t, w, &at, state)
		got := next(t, r, "octo/b1")
		if s := skipOf(got, "#10"); s == nil || s.With != reservedWith {
			t.Fatalf("%s: next skipped %+v, want #10 for #11", name, got.Skipped)
		}
		if w.count() != 1 {
			t.Fatalf("%s: reservation rows %+v, want it kept", name, w.rows)
		}
	}

	// A database that can't delete it keeps it for this read; the next
	// read ends it.
	w = &memWaits{}
	r, _ = closedReserved(t, w, &at, "closed")
	w.failEndReservations = true
	if got := next(t, r, "octo/b1"); skipOf(got, "#10") == nil {
		t.Fatalf("a delete that failed: next %+v, want #10 held", got)
	}
	w.mu.Lock()
	w.failEndReservations = false
	w.mu.Unlock()
	if got := next(t, r, "octo/b2"); got.Status != Assigned || got.Task.Ref != "#10" || w.count() != 0 {
		t.Fatalf("next read: %+v rows %+v, want #10 and no reservation", got, w.rows)
	}
}

// notReady serves the ready list without the hidden issues (they have lost
// their task label) while the list of every open issue still has them, and
// counts that list's reads; allErr fails it.
type notReady struct {
	*fake
	hidden map[int]bool
	allErr error
	mu2    sync.Mutex
	all    int
}

func (n *notReady) OpenIssues(ctx context.Context, o, name, label string) ([]github.Issue, error) {
	all, err := n.fake.OpenIssues(ctx, o, name, label)
	if label != "" {
		var out []github.Issue
		for _, is := range all {
			if !n.hidden[is.Number] {
				out = append(out, is)
			}
		}
		return out, err
	}
	n.mu2.Lock()
	defer n.mu2.Unlock()
	n.all++
	if n.allErr != nil {
		return nil, n.allErr
	}
	return all, err
}

func (n *notReady) allReads() int {
	n.mu2.Lock()
	defer n.mu2.Unlock()
	return n.all
}

// idleReserved is reservedRouter where #11 is no longer in the ready list
// and its issue says body.
func idleReserved(t *testing.T, w *memWaits, at *time.Time, body string) (*Router, *notReady) {
	t.Helper()
	f := baseFake()
	f.open, f.files = nil, nil
	for i := range f.issues {
		if f.issues[i].Number == 11 {
			f.issues[i].Body = body
		}
	}
	w.rows = append(w.rows, PRWait{Task: "#11", PR: 7, File: "backend/api/users.go", SavedAt: at.Add(-time.Hour), ReservedAt: *at})
	nr := &notReady{fake: f, hidden: map[int]bool{11: true}}
	r := waitRouter(t, f, w, at)
	r.Src = nr
	return r, nr
}

// A reservation for a task that isn't ready ends once the task's issue
// no longer lists the file (#5112); one that still lists it stays, and
// the read is one list a decision, none while it is fresh.
func TestIdleReservationEndsWhenFileLeavesPaths(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, _ := idleReserved(t, w, &at, "Paths: web/src/settings/**")
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" || skipOf(got, "#10") != nil {
		t.Fatalf("next: %+v, want #10 handed out", got)
	}
	if w.count() != 0 {
		t.Fatalf("rows %+v, want the reservation ended", w.rows)
	}

	w = &memWaits{}
	r, nr := idleReserved(t, w, &at, "Paths: backend/api/**")
	got = next(t, r, "octo/b1")
	if s := skipOf(got, "#10"); s == nil || s.With != reservedWith {
		t.Fatalf("#10 skipped %+v, want held for #11", got.Skipped)
	}
	if w.count() != 1 {
		t.Fatalf("rows %+v, want the reservation kept", w.rows)
	}
	// What the issues said is kept: asking again reads nothing, until the
	// task list's cache time passes.
	before := nr.allReads()
	if c := r.reservedTexts(context.Background(), "acme/app", []int{11}); !c[11].found {
		t.Fatalf("texts %+v, want #11's", c)
	}
	if n := nr.allReads(); n != before {
		t.Fatalf("%d reads of the open issues, want %d: the texts are fresh", n, before)
	}
	at = at.Add(2 * r.taskTTL())
	r.reservedTexts(context.Background(), "acme/app", []int{11})
	if n := nr.allReads(); n != before+1 {
		t.Fatalf("%d reads of the open issues, want %d: the texts are old", n, before+1)
	}
}

// A reservation never holds a file against a task the reserved task comes
// after: they would wait for each other (#5112).
func TestReservationNeverBlocksTheTaskItComesAfter(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, _ := idleReserved(t, w, &at, "Paths: backend/api/users.go\nAfter: #10")
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" || skipOf(got, "#10") != nil {
		t.Fatalf("next: %+v, want #10 handed out", got)
	}
	if w.count() != 1 {
		t.Fatalf("rows %+v, want the reservation kept for #11", w.rows)
	}
	// A task #11 doesn't come after is still held.
	r, _ = idleReserved(t, &memWaits{}, &at, "Paths: backend/api/users.go\nAfter: #12")
	if got := next(t, r, "octo/b1"); skipOf(got, "#10") == nil {
		t.Fatalf("next: %+v, want #10 held", got)
	}
}

// A ready task's After: line exempts too.
func TestReadyReservationNeverBlocksTheTaskItComesAfter(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, f := reservedRouter(t, w, &at)
	for i := range f.issues {
		if f.issues[i].Number == 11 {
			f.issues[i].Body += "\nAfter: #10\n"
		}
	}
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" {
		t.Fatalf("next: %+v, want #10 handed out", got)
	}
}

// A reservation for a task that isn't ready ends after reservedIdleKeep; a
// ready task's lasts (#5112).
func TestIdleReservationEndsAfterADay(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, _ := idleReserved(t, w, &at, "Paths: backend/api/users.go")
	at = at.Add(reservedIdleKeep - time.Minute)
	if got := next(t, r, "octo/b1"); skipOf(got, "#10") == nil || w.count() != 1 {
		t.Fatalf("before a day: %+v rows %+v, want #10 held", got.Skipped, w.rows)
	}
	at = at.Add(2 * time.Minute)
	got := next(t, r, "octo/b2")
	if got.Status != Assigned || got.Task.Ref != "#10" || w.count() != 0 {
		t.Fatalf("after a day: %+v rows %+v, want #10 handed out and no reservation", got, w.rows)
	}

}

// A ready task's reservation for a file its Paths don't list is kept for
// reservedReadyKeep, then ends (#5834): nobody took it, and it must not
// keep free tasks back for hours.
func TestReadyReservationEndsAfterAnHour(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, _ := reservedRouter(t, w, &at)
	at = at.Add(reservedReadyKeep - time.Minute)
	r.dropStaleReservations(context.Background(), "acme/app", map[string][]string{"#11": {"backend/api/users.go"}}, map[string]time.Time{"#11": now})
	if w.count() != 1 {
		t.Fatalf("rows %+v, want the reservation kept before an hour", w.rows)
	}
	at = at.Add(2 * time.Minute)
	r.dropStaleReservations(context.Background(), "acme/app", map[string][]string{"#11": {"backend/api/users.go"}}, map[string]time.Time{"#11": now})
	if w.count() != 0 {
		t.Fatalf("rows %+v, want the reservation ended after an hour", w.rows)
	}
}

// The state of #5834: a file reserved for a ready task whose Paths don't
// list it held the free tasks that list it back for hours, and the queue
// counted none as free, so no builder was started. Once the hour is up
// the free task counts as ready.
func TestStaleReadyReservationNoLongerHoldsFreeTasks(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, _ := reservedRouter(t, w, &at)
	ctx := context.Background()
	held, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	at = at.Add(reservedReadyKeep + time.Minute)
	r.mu.Lock()
	r.tasks = nil
	r.mu.Unlock()
	freed, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if w.count() != 0 || freed.Ready < held.Ready || freed.Ready == 0 {
		t.Fatalf("ready %d (was %d), rows %+v: want the reservation ended and tasks free", freed.Ready, held.Ready, w.rows)
	}
	for _, q := range freed.Tasks {
		if strings.Contains(q.WaitsFor, "first") {
			t.Fatalf("%+v still waits for a reservation", q)
		}
	}
}

// Issues that can't be read keep the reservation (fail closed).
func TestIdleReservationKeptWhenUnreadable(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, nr := idleReserved(t, w, &at, "Paths: web/src/settings/**")
	nr.allErr = errors.New("host down")
	if got := next(t, r, "octo/b1"); skipOf(got, "#10") == nil || w.count() != 1 {
		t.Fatalf("issues unread: %+v rows %+v, want #10 held", got.Skipped, w.rows)
	}
	// A Paths line that can't be read in full keeps it too.
	w = &memWaits{}
	r, _ = idleReserved(t, w, &at, "Paths: ../../etc/passwd")
	if got := next(t, r, "octo/b1"); skipOf(got, "#10") == nil || w.count() != 1 {
		t.Fatalf("Paths unread: %+v rows %+v, want #10 held", got.Skipped, w.rows)
	}
}

// A task that holds a reservation is handed out first (#4978), whatever
// the usual order; among several, the one reserved longest.
func TestReservedTaskGoesFirst(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	f := baseFake()
	f.open, f.files = nil, nil
	// #10 is first in the usual order; #12 holds a reservation.
	w.rows = append(w.rows, PRWait{Task: "#12", PR: 7, File: "docs/guide.md", SavedAt: at.Add(-3 * time.Hour), ReservedAt: at.Add(-10 * time.Minute)})
	r := waitRouter(t, f, w, &at)
	// The queue lists it first too, so a builder start is for its tier.
	if q, err := r.Queue(context.Background(), "acme/app"); err != nil || len(q.Tasks) == 0 || q.Tasks[0].Ref != "#12" {
		t.Fatalf("queue: %+v %v, want #12 first", q.Tasks, err)
	}
	if got := next(t, r, "octo/b1"); got.Status != Assigned || got.Task.Ref != "#12" {
		t.Fatalf("next: %+v, want #12 (it holds a reservation)", got)
	}

	// Two reservations: #12's is older than #11's, so #12 goes first.
	w2 := &memWaits{}
	w2.rows = append(w2.rows,
		PRWait{Task: "#11", PR: 7, File: "web/src/other.ts", SavedAt: at.Add(-3 * time.Hour), ReservedAt: at.Add(-10 * time.Minute)},
		PRWait{Task: "#12", PR: 8, File: "docs/guide.md", SavedAt: at.Add(-4 * time.Hour), ReservedAt: at.Add(-20 * time.Minute)})
	r2 := waitRouter(t, baseFakeNoPulls(), w2, &at)
	if got := next(t, r2, "octo/b2"); got.Status != Assigned || got.Task.Ref != "#12" {
		t.Fatalf("next with two reservations: %+v, want #12 (reserved longest)", got)
	}
}

// Without a reservation the usual order stays.
func TestNoReservationKeepsOrder(t *testing.T) {
	t.Parallel()
	at := now
	f := baseFakeNoPulls()
	r := waitRouter(t, f, &memWaits{}, &at)
	if got := next(t, r, "octo/b1"); got.Status != Assigned || got.Task.Ref != "#10" {
		t.Fatalf("next: %+v, want #10", got)
	}
}

func baseFakeNoPulls() *fake {
	f := baseFake()
	f.open, f.files = nil, nil
	return f
}

// A reservation holds a file only while its task could start now (#5479).
// The 30 Nov 07:41 case: #11's reservation of backend/api/users.go isn't
// held by any pull request, but #11 can't start (an open pull request
// holds its other file), so #10 is handed out; once that pull request is
// gone #11 holds the file again.
func TestReservationOfTaskHeldByPullHoldsNothing(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, f := reservedRouter(t, w, &at)
	f.open = []github.PullRequest{{Number: 8}}
	f.files = map[int][]string{8: {"web/src/settings/page.ts"}}
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" {
		t.Fatalf("next: %+v, want #10", got)
	}
	if w.count() != 1 {
		t.Fatalf("rows %+v, want the reservation kept", w.rows)
	}
	// Free again: #11 can start, so it holds the file and goes first.
	r, f = reservedRouter(t, &memWaits{rows: slices.Clone(w.rows)}, &at)
	f.open, f.files = nil, nil
	got = next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#11" {
		t.Fatalf("next after the pull request: %+v, want #11", got)
	}
}

// The 30 Nov 16:41 loop: #10 and #11 each hold a file the other needs and
// each waits (After:) for the other or for a third task; with nobody able to
// start, the free task #12 must still go out, and the task they wait for is
// never held back by a chain.
func TestReservationsOfWaitingTasksNeverLoop(t *testing.T) {
	t.Parallel()
	at := now
	w := &memWaits{}
	r, f := reservedRouter(t, w, &at)
	// #11 waits for #12 (open, ready); #10 lists the reserved file.
	for i := range f.issues {
		if f.issues[i].Number == 11 {
			f.issues[i].Body += "\nAfter: #12\n"
		}
	}
	got := next(t, r, "octo/b1")
	if got.Status != Assigned || got.Task.Ref != "#10" || skipOf(got, "#10") != nil {
		t.Fatalf("next: %+v, want #10 not held by a reservation of #11, which waits for #12", got)
	}
}

// The files a linked issue lists count when files are added, whether it
// writes a "Paths:" line or a "## Paths" heading with a list under it; a
// "Paths:" line wins over a heading, and a line that can't be read is
// still reported.
func TestIssueFilePathsReadsAHeadingList(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		want       []string
		unread     bool
	}{
		{"line", "Do it\n\nPaths: a/b.go, c/d.go\n", []string{"a/b.go", "c/d.go"}, false},
		{"heading", "Do it\n\n## Paths\n\n- a/b.go\n- `c/d.go` (new)\n\n## Done when\n- x\n", []string{"a/b.go", "c/d.go"}, false},
		{"line wins", "## Paths\n- x/y.go\n\nPaths: a/b.go\n", []string{"a/b.go"}, false},
		{"none", "Do it\n", nil, false},
		{"unreadable", "Paths: and their _test.go files, a/b.go\n", nil, true},
	} {
		got, unread := issueFilePaths(c.body)
		if !slices.Equal(got, c.want) || (unread != "") != c.unread {
			t.Errorf("%s: paths %q unread %q, want %q (unread %v)", c.name, got, unread, c.want, c.unread)
		}
	}
}
