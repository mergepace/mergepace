package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

func TestTryLockRepo(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	// A second server copy: its own pool on the same database.
	other, err := Open(ctx, db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	lock, ok, err := db.TryRepoLock(ctx, "acme/app")
	if err != nil || !ok || !lock.Held() {
		t.Fatalf("first lock: %v, %v", ok, err)
	}
	// A second holder is refused, in this copy and in the other one, for
	// any case of the name.
	if _, ok, err := db.TryRepoLock(ctx, "Acme/App"); err != nil || ok {
		t.Fatalf("second holder in the same copy: %v, %v", ok, err)
	}
	if _, ok, err := other.TryRepoLock(ctx, "acme/app"); err != nil || ok {
		t.Fatalf("second holder in another copy: %v, %v", ok, err)
	}
	// Another repository isn't blocked.
	lockOther, ok, err := other.TryRepoLock(ctx, "acme/other")
	if err != nil || !ok {
		t.Fatalf("another repository: %v, %v", ok, err)
	}
	lockOther.Unlock()

	// Locks don't use the pool's connections: with more repositories
	// locked than the pool has connections, the runs' queries still work.
	var held []*RepoLock
	for i := 0; i < 6; i++ {
		u, ok, err := db.TryRepoLock(ctx, fmt.Sprintf("acme/repo-%d", i))
		if err != nil || !ok {
			t.Fatalf("lock %d: %v, %v", i, ok, err)
		}
		held = append(held, u)
	}
	qctx, cancel := context.WithTimeout(ctx, waitSafety)
	if _, err := db.RecentStarts(qctx, "acme/app", time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("query while locks are held: %v", err)
	}
	cancel()
	for _, u := range held {
		u.Unlock()
	}

	// Unlocking frees it for everyone; a second unlock does nothing.
	lock.Unlock()
	lock.Unlock()
	if lock.Held() {
		t.Fatal("a lock let go still says it is held")
	}
	unlock2, ok, err := other.TryRepoLock(ctx, "ACME/app")
	if err != nil || !ok {
		t.Fatalf("lock after unlock, other copy: %v, %v", ok, err)
	}
	if _, ok, _ := db.TryRepoLock(ctx, "acme/app"); ok {
		t.Fatal("the first copy took the lock the other copy holds")
	}
	unlock2.Unlock()
	unlock3, ok, err := db.TryRepoLock(ctx, "acme/app")
	if err != nil || !ok {
		t.Fatalf("lock after the other copy let go: %v, %v", ok, err)
	}
	unlock3.Unlock()
}

func TestRepoLockKey(t *testing.T) {
	t.Parallel()

	if RepoLockKey("Acme/App") != RepoLockKey("acme/app") {
		t.Fatal("the key depends on the name's case")
	}
	if RepoLockKey("acme/app") == RepoLockKey("acme/other") {
		t.Fatal("two repositories share a key")
	}
}

// SetStartRetryAt saves a 429's try-again time with the start, and every
// read of the start carries it (#5014).
func TestSetStartRetryAt(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s := launcher.Start{ID: "s-0000000001", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleReviewer,
		Rule: "review", At: now, Result: launcher.ResultPending}
	if err := db.AddStart(ctx, s); err != nil {
		t.Fatal(err)
	}
	read := func() launcher.Start {
		t.Helper()
		got, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
		if err != nil || len(got) != 1 {
			t.Fatalf("read: %+v, %v", got, err)
		}
		return got[0]
	}
	if got := read(); !got.RetryAt.IsZero() {
		t.Fatalf("a new start has a try-again time: %v", got.RetryAt)
	}
	until := now.Add(10 * time.Minute)
	if err := db.SetStartRetryAt(ctx, "Acme/App", s.ID, until); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.RetryAt.Equal(until) {
		t.Fatalf("saved %v, read back %v", until, got.RetryAt)
	}
	// The outcome saved after it keeps it.
	if _, err := db.SetStartOutcome(ctx, "acme/app", s.ID, launcher.ResultLimited, "", "429"); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.RetryAt.Equal(until) || got.Result != launcher.ResultLimited {
		t.Fatalf("after the outcome: %+v", got)
	}
	if err := db.SetStartRetryAt(ctx, "acme/app", s.ID, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.RetryAt.IsZero() {
		t.Fatalf("cleared, read back %v", got.RetryAt)
	}
	// Another repository's start of the same ID isn't changed.
	if err := db.SetStartRetryAt(ctx, "acme/other", s.ID, until); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.RetryAt.IsZero() {
		t.Fatalf("another repository's save changed it: %v", got.RetryAt)
	}
}

func TestSetStartOutcome(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s := launcher.Start{ID: "s-0000000001", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder,
		Rule: "new_work", At: now, Result: launcher.ResultPending}
	if err := db.AddStart(ctx, s); err != nil {
		t.Fatal(err)
	}
	// A new start has no run ID or detail.
	if runID, detail, ok, err := db.StartOutcome(ctx, "acme/app", s.ID); err != nil || !ok || runID != "" || detail != "" {
		t.Fatalf("new start: %q, %q, %v, %v", runID, detail, ok, err)
	}
	ok, err := db.SetStartOutcome(ctx, "Acme/App", s.ID, launcher.ResultSent, "session_01abc", "started\nfine")
	if err != nil || !ok {
		t.Fatalf("set outcome: %v, %v", ok, err)
	}
	runID, detail, ok, err := db.StartOutcome(ctx, "acme/app", s.ID)
	if err != nil || !ok || runID != "session_01abc" || detail != "started fine" {
		t.Fatalf("read back: %q, %q, %v, %v", runID, detail, ok, err)
	}
	got, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
	if err != nil || len(got) != 1 || got[0].Result != launcher.ResultSent {
		t.Fatalf("result: %+v, %v", got, err)
	}
	// A long detail is cut.
	if _, err := db.SetStartOutcome(ctx, "acme/app", s.ID, launcher.ResultFailed, "", strings.Repeat("x", 1000)); err != nil {
		t.Fatal(err)
	}
	if _, detail, _, _ := db.StartOutcome(ctx, "acme/app", s.ID); len(detail) != launcher.MaxReason {
		t.Fatalf("long detail kept %d bytes, want %d", len(detail), launcher.MaxReason)
	}

	// Refused: an unknown result.
	if _, err := db.SetStartOutcome(ctx, "acme/app", s.ID, "done", "", ""); err == nil {
		t.Error("saved an unknown result")
	}
	// A run ID with a line break or too long isn't kept, but the result
	// and detail are saved without it: the start doesn't stay pending.
	for i, bad := range []string{"a\nb", strings.Repeat("r", maxRunID+1)} {
		p := launcher.Start{ID: fmt.Sprintf("s-00000001%02d", i), Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder,
			Rule: "new_work", At: now, Result: launcher.ResultPending}
		if err := db.AddStart(ctx, p); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.SetStartOutcome(ctx, "acme/app", p.ID, launcher.ResultSent, bad, "Started."); err != nil || !ok {
			t.Fatalf("run ID %q: %v, %v, want saved without it", bad, ok, err)
		}
		runID, detail, _, _ := db.StartOutcome(ctx, "acme/app", p.ID)
		got, _ := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
		result := launcher.Result("")
		for _, g := range got {
			if g.ID == p.ID {
				result = g.Result
			}
		}
		if runID != "" || detail != "Started." || result != launcher.ResultSent {
			t.Fatalf("run ID %q: saved %q, %q, %s; want no run ID, the detail and sent", bad, runID, detail, result)
		}
	}
	// No such start: nothing updated.
	if ok, err := db.SetStartOutcome(ctx, "acme/app", "s-ffffffffff", launcher.ResultSent, "", ""); err != nil || ok {
		t.Fatalf("unknown start: %v, %v", ok, err)
	}
	if ok, err := db.SetStartOutcome(ctx, "acme/other", s.ID, launcher.ResultSent, "", ""); err != nil || ok {
		t.Fatalf("another repository's start: %v, %v", ok, err)
	}
	if _, _, ok, err := db.StartOutcome(ctx, "acme/app", "s-ffffffffff"); err != nil || ok {
		t.Fatalf("outcome of an unknown start: %v, %v", ok, err)
	}
}

func TestLauncherRepos(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	a := testLauncher(t, "l-aaaaaaaaaaaa", "Acme/App")
	a2 := testLauncher(t, "l-aaaaaaaaaaa2", "acme/app") // same repository, another case
	a2.Created = a.Created.Add(time.Minute)
	b := testLauncher(t, "l-bbbbbbbbbbbb", "acme/beta")
	paused := testLauncher(t, "l-cccccccccccc", "acme/paused")
	paused.Paused = true
	broken := testLauncher(t, "l-dddddddddddd", "acme/broken")
	broken.Broken = "3 starts in a row never called in"
	a2.RunsAs = "octo"
	for _, l := range []launcher.Launcher{a, a2, b, paused, broken} {
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.LauncherRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "Acme/App,acme/beta" {
		t.Fatalf("repositories with launchers: %v", got)
	}

	ls, err := db.RepoLaunchers(ctx, "ACME/APP")
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) != 2 || ls[0].ID != a.ID || ls[1].ID != a2.ID || len(ls[0].Sealed) == 0 || ls[0].Role != launcher.RoleBuilder ||
		ls[1].RunsAs != "octo" || ls[0].RunsAs != "" {
		t.Fatalf("acme/app's launchers: %v", ls)
	}
	if ls, _ := db.RepoLaunchers(ctx, "acme/none"); len(ls) != 0 {
		t.Fatalf("a repository without launchers: %v", ls)
	}
}

// fakeLockDB is a DB whose dispatcher locks use fake connections: each new
// one is appended to conns. dialHang makes connecting wait until it is
// closed or the context ends.
func fakeLockDB(t *testing.T, timeout time.Duration) (*DB, *[]*pgConn, *chan struct{}) {
	t.Helper()
	old := lockTimeout
	lockTimeout = timeout
	db := &DB{}
	var mu sync.Mutex
	var conns []*pgConn
	pg := &fakePG{owner: map[int64]*pgConn{}}
	var dialHang chan struct{}
	db.repoLocks.Store(&repoLocks{held: map[int64]bool{}, connect: func(ctx context.Context) (lockConn, error) {
		mu.Lock()
		hang := dialHang
		mu.Unlock()
		if hang != nil {
			select {
			case <-hang:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		c := &pgConn{pg: pg}
		mu.Lock()
		conns = append(conns, c)
		mu.Unlock()
		return c, nil
	}})
	t.Cleanup(func() {
		lockTimeout = old
	})
	return db, &conns, &dialHang
}

// #373: cancelling one repository's lock call while it runs doesn't close
// the shared connection, so another repository's lock is still held.
func TestSessionLockCancelKeepsOtherLocks(t *testing.T) {
	db, conns, _ := fakeLockDB(t, 5*time.Second)
	a, ok, err := db.trySessionLock(context.Background(), RepoLockKey("acme/a"))
	if err != nil || !ok {
		t.Fatalf("lock a: %v, %v", ok, err)
	}
	conn := (*conns)[0]
	hang := make(chan struct{})
	waiting := make(chan struct{}, 1)
	conn.pg.mu.Lock()
	conn.waiting = waiting
	conn.pg.mu.Unlock()
	conn.setHang(hang)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := db.trySessionLock(ctx, RepoLockKey("acme/b"))
		done <- err
	}()
	<-waiting // b's lock query is waiting
	cancel()
	close(hang)
	if err := <-done; err != nil {
		t.Fatalf("lock b after its context was cancelled mid-way: %v", err)
	}
	if conn.IsClosed() || !a.Held() {
		t.Fatal("cancelling b's lock call closed the connection and dropped a's lock")
	}
	a.Unlock()
}

// #373: a hung database can't hold the lock's mutex forever: every call
// gives up after lockTimeout, and the next one works again. A lock lost
// with its connection says so (Held), and letting go of it does nothing.
func TestSessionLockHungDatabase(t *testing.T) {
	db, conns, dialHang := fakeLockDB(t, 50*time.Millisecond)
	ctx := context.Background()
	a, ok, err := db.trySessionLock(ctx, RepoLockKey("acme/a"))
	if err != nil || !ok {
		t.Fatalf("lock a: %v, %v", ok, err)
	}
	conn := (*conns)[0]
	conn.setHang(make(chan struct{})) // never answers
	start := time.Now()
	if _, ok, err := db.trySessionLock(ctx, RepoLockKey("acme/b")); err == nil || ok {
		t.Fatalf("lock b on a hung database: %v, %v, want an error", ok, err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the lock call took %v on a hung database", took)
	}
	// The timed-out query closed the connection: a's lock is gone.
	if a.Held() {
		t.Fatal("a's lock says it is held after its connection closed")
	}
	// Unlocking on a hung database returns in time too.
	start = time.Now()
	a.Unlock()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("unlock took %v", took)
	}
	// A new connection works.
	c, ok, err := db.trySessionLock(ctx, RepoLockKey("acme/c"))
	if err != nil || !ok || !c.Held() || len(*conns) != 2 {
		t.Fatalf("lock c on a new connection: %v, %v (%d connections)", ok, err, len(*conns))
	}
	// An unlock that hangs gives up in time; the connection is closed.
	(*conns)[1].setHang(make(chan struct{}))
	start = time.Now()
	c.Unlock()
	if took := time.Since(start); took > 2*time.Second || c.Held() {
		t.Fatalf("hung unlock took %v, held %v", took, c.Held())
	}
	// Connecting that hangs gives up in time.
	*dialHang = make(chan struct{})
	start = time.Now()
	if _, ok, err := db.trySessionLock(ctx, RepoLockKey("acme/d")); err == nil || ok {
		t.Fatalf("lock while connecting hangs: %v, %v, want an error", ok, err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("connecting took %v", took)
	}
}

func TestHeadStarts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-3 * 24 * time.Hour)
	for _, s := range []launcher.Start{
		{ID: "s-0000000001", Rule: "review", Head: "aaa", PR: 1, At: old, Role: launcher.RoleReviewer},
		{ID: "s-0000000002", Rule: "merge", Head: "bbb", PR: 2, At: old},
		{ID: "s-0000000003", Rule: "review", Head: "ccc", PR: 3, At: old, Role: launcher.RoleReviewer},                        // another head
		{ID: "s-0000000004", Rule: "new_work", Head: "aaa", Task: "#4", At: old},                                              // another rule
		{ID: "s-0000000005", Rule: "ci_failing", Head: "aaa", PR: 1, Task: "#4", At: old},                                     // a fix for red CI on aaa
		{ID: "s-0000000006", Rule: "planner", Head: "#9", Task: "#9", At: old, Role: launcher.RolePlanner},                    // a planner start, keyed by its issue ref
		{ID: "s-0000000007", Rule: "review_kind", Kind: "Database", Head: "aaa", PR: 1, At: old, Role: launcher.RoleReviewer}, // a kind's reviewer (#1233)
	} {
		s.Repo, s.LauncherID, s.Result = "acme/app", "l-aaaaaaaaaaaa", launcher.ResultSent
		if s.Role == "" {
			s.Role = launcher.RoleBuilder
		}
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.HeadStarts(ctx, "ACME/app", []string{"aaa", "bbb", "aaa", ""})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, s := range got {
		ids = append(ids, s.ID)
	}
	slices.Sort(ids)
	if strings.Join(ids, ",") != "s-0000000001,s-0000000002,s-0000000005,s-0000000007" {
		t.Fatalf("head starts: %v, want the review, kind review and CI-failing starts for aaa and the merge start for bbb", ids)
	}
	// A planner start is found by its issue's ref, however old it is.
	if got, err := db.HeadStarts(ctx, "acme/app", []string{"#9"}); err != nil || len(got) != 1 || got[0].ID != "s-0000000006" {
		t.Fatalf("planner starts for #9: %+v, %v", got, err)
	}
	if got, err := db.HeadStarts(ctx, "acme/app", nil); err != nil || len(got) != 0 {
		t.Fatalf("no heads: %v, %v", got, err)
	}
	// Each start is read whole, its run's end included (#2055).
	ended := now.Add(-time.Minute)
	if ok, err := db.MarkStartEnded(ctx, "acme/app", "s-0000000001", ended); err != nil || !ok {
		t.Fatalf("mark ended: %v, %v", ok, err)
	}
	got, err = db.HeadStarts(ctx, "acme/app", []string{"aaa"})
	if err != nil || len(got) != 3 {
		t.Fatalf("head starts for aaa: %+v, %v", got, err)
	}
	for _, s := range got {
		if (s.ID == "s-0000000001") != s.Ended.Equal(ended) || (s.ID != "s-0000000001" && !s.Ended.IsZero()) {
			t.Errorf("%s: ended %v", s.ID, s.Ended)
		}
		if (s.ID == "s-0000000007") != (s.Kind == "Database") {
			t.Errorf("%s: kind %q", s.ID, s.Kind)
		}
	}
	// The starts are found by head through an index of their own, not by
	// reading every start of the repository (#1587).
	var def string
	if err := db.pool.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE tablename = 'launcher_starts' AND indexname = 'launcher_starts_repo_head'`).Scan(&def); err != nil {
		t.Fatalf("the launcher_starts head index is missing: %v", err)
	}
	if !strings.Contains(def, "(lower(repo), head)") {
		t.Fatalf("index: %s", def)
	}
}

// #2338: RepoLaunchersByID reads only launchers not paused, under any
// name, at most maxRepoLaunchers: paused ones never fill the list and hide
// one still running, and pausing what it gives and reading again reaches
// them all.
func TestRepoLaunchersByIDNotPaused(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Second)
	n := 0
	save := func(repo, id string, paused bool) {
		t.Helper()
		l := testLauncher(t, fmt.Sprintf("l-%012d", n), repo)
		l.Created = start.Add(time.Duration(n) * time.Second)
		l.Host, l.RepoID, l.Paused = "github.com", id, paused
		n++
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxRepoLaunchers { // the oldest: paused, enough to fill the cap
		save([]string{"acme/app", "acme/old"}[i%2], "42", true)
	}
	for i := range maxRepoLaunchers + 1 { // still running, under several names
		save([]string{"acme/app", "acme/old", "other/app"}[i%3], "42", false)
	}
	save("acme/web", "9", false) // another repository

	seen := map[string]bool{}
	for pass := 0; ; pass++ {
		if pass > 2 {
			t.Fatal("reading again never ran out of launchers not paused")
		}
		ls, err := db.RepoLaunchersByID(ctx, "github.com", "42")
		if err != nil {
			t.Fatal(err)
		}
		if len(ls) > maxRepoLaunchers {
			t.Fatalf("%d launchers read, want at most %d", len(ls), maxRepoLaunchers)
		}
		if len(ls) == 0 {
			break
		}
		for _, l := range ls {
			if l.Paused || l.RepoID != "42" || seen[l.ID] {
				t.Fatalf("pass %d read %+v", pass, l)
			}
			seen[l.ID] = true
			if ok, err := db.SetLauncherPaused(ctx, l.Repo, l.ID, true); err != nil || !ok {
				t.Fatalf("pausing %s: %v, %v", l.ID, ok, err)
			}
		}
	}
	if len(seen) != maxRepoLaunchers+1 {
		t.Fatalf("%d launchers not paused found, want %d", len(seen), maxRepoLaunchers+1)
	}
}

// CountStarts counts in the database what the day's budget counts, past the
// 1,000 RecentStarts answers with: not test starts, not the failed starts of
// the launchers named as waiting, not older ones.
func TestCountStarts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	add := func(i int, launcherID, rule string, at time.Time, result launcher.Result) {
		t.Helper()
		s := launcher.Start{ID: fmt.Sprintf("s-%010d", i), Repo: "acme/app", LauncherID: launcherID, Role: launcher.RoleBuilder,
			Rule: rule, At: at, Result: result}
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for ; n < maxRecentStarts+50; n++ {
		add(n, "l-aaaaaaaaaaaa", "new_work", now.Add(-time.Minute), launcher.ResultSent)
	}
	add(n, "l-aaaaaaaaaaaa", "test", now.Add(-time.Minute), launcher.ResultSent) // a test start
	add(n+1, "l-waitingworker", "new_work", now.Add(-time.Minute), launcher.ResultFailed)
	add(n+2, "l-aaaaaaaaaaaa", "new_work", now.Add(-time.Minute), launcher.ResultFailed) // failed, not waiting: counts
	add(n+3, "l-aaaaaaaaaaaa", "new_work", now.Add(-48*time.Hour), launcher.ResultSent)  // too old
	got, err := db.CountStarts(ctx, "Acme/App", now.Add(-24*time.Hour), []string{"l-waitingworker"})
	if want := maxRecentStarts + 50 + 1; err != nil || got != want {
		t.Fatalf("counted %d, %v; want %d", got, err, want)
	}
	if got, err := db.CountStarts(ctx, "acme/app", now.Add(-24*time.Hour), nil); err != nil || got != maxRecentStarts+50+2 {
		t.Fatalf("with no waiting launchers: %d, %v", got, err)
	}
}
