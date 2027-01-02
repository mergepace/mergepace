package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/testdb"
)

// overlaps blocks a pass that shares a folder with dirs.
func overlaps(dirs ...string) func(FreshPass) bool {
	return func(f FreshPass) bool {
		return f.All || slices.ContainsFunc(f.Dirs, func(d string) bool { return slices.Contains(dirs, d) })
	}
}

// #3807: a pass is kept per repository (any case) and pull request; another
// pull request it blocks isn't let through until it expires or its pull
// request merged; one taken again keeps its place.
func TestFreshPasses(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	take := func(repo string, pr int, at time.Time, gone []int, dirs ...string) (int, bool) {
		t.Helper()
		other, ok, err := db.TakeFreshPass(ctx, repo, FreshPass{PR: pr, Dirs: dirs, At: at}, at.Add(-10*time.Minute), at.Add(-24*time.Hour), gone, overlaps(dirs...))
		if err != nil {
			t.Fatal(err)
		}
		return other.PR, ok
	}
	if _, _, err := db.TakeFreshPass(ctx, "", FreshPass{PR: 1}, t0, t0, nil, overlaps()); err == nil {
		t.Fatal("a pass naming no repository was taken")
	}
	if o, ok := take("Acme/App", 41, t0, nil, "internal/web"); !ok || o != 0 {
		t.Fatalf("first: %d %v", o, ok)
	}
	if o, ok := take("acme/app", 43, t0.Add(time.Minute), nil, "internal/web", "docs"); ok || o != 41 {
		t.Fatalf("second in the same folder: %d %v, want blocked by 41", o, ok)
	}
	if _, ok := take("acme/app", 44, t0.Add(time.Minute), nil, "internal/route"); !ok {
		t.Fatal("another folder was blocked")
	}
	if _, ok := take("acme/other", 43, t0.Add(time.Minute), nil, "internal/web"); !ok {
		t.Fatal("another repository was blocked")
	}
	if _, ok := take("acme/app", 41, t0.Add(2*time.Minute), nil, "internal/web"); !ok {
		t.Fatal("taken again, the first lost its place")
	}
	// #41 merged: it blocks nothing any more.
	if _, ok := take("acme/app", 43, t0.Add(3*time.Minute), []int{41}, "internal/web"); !ok {
		t.Fatal("blocked by a merged pull request")
	}
	// Expired after ten minutes.
	if o, ok := take("acme/app", 45, t0.Add(12*time.Minute), nil, "internal/web"); ok || o != 43 {
		t.Fatalf("within #43's pass: %d %v", o, ok)
	}
	if _, ok := take("acme/app", 45, t0.Add(13*time.Minute+time.Second), nil, "internal/web"); !ok {
		t.Fatal("blocked by an expired pass")
	}
}

// #1804: a pull request closed, pushed to or no longer allowed ends its
// pass at once; a pass taken after that moment is kept, and the pull
// requests held for something other than a moved base come back to be
// checked again.
func TestFreshPassDropped(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	take := func(pr int, at time.Time, dirs ...string) (int, bool) {
		t.Helper()
		other, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: pr, Dirs: dirs, At: at}, at.Add(-10*time.Minute), at.Add(-24*time.Hour), nil, overlaps(dirs...))
		if err != nil {
			t.Fatal(err)
		}
		return other.PR, ok
	}
	hold := func(pr int, moved bool, at time.Time) {
		t.Helper()
		if _, err := db.NoteFreshHold(ctx, "acme/app", FreshHold{PR: pr, Head: "h", Held: true, Moved: moved, Title: "Waiting"}, at, at.Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.DropFreshPass(ctx, "", 41, t0); err == nil {
		t.Fatal("a pass naming no repository was ended")
	}
	if ended, waiting, err := db.DropFreshPass(ctx, "acme/app", 41, t0); err != nil || ended || waiting != nil {
		t.Fatalf("no pass to end: %v %v %v", ended, waiting, err)
	}
	if _, ok := take(41, t0, "internal/web"); !ok {
		t.Fatal("first")
	}
	if o, ok := take(43, t0.Add(time.Second), "internal/web"); ok || o != 41 {
		t.Fatalf("second: %d %v", o, ok)
	}
	hold(43, false, t0.Add(time.Second))
	hold(44, true, t0.Add(time.Second)) // waits for its own branch update
	hold(46, false, t0.Add(time.Second))
	// A moment before the pass: it stays.
	if ended, _, err := db.DropFreshPass(ctx, "Acme/App", 41, t0.Add(-time.Second)); err != nil || ended {
		t.Fatalf("a pass taken after the event ended: %v %v", ended, err)
	}
	if o, ok := take(43, t0.Add(2*time.Second), "internal/web"); ok || o != 41 {
		t.Fatalf("still held: %d %v", o, ok)
	}
	ended, waiting, err := db.DropFreshPass(ctx, "Acme/App", 41, t0.Add(3*time.Second))
	if err != nil || !ended || !slices.Equal(waiting, []int{43, 46}) {
		t.Fatalf("ended: %v, waiting %v %v, want [43 46]", ended, waiting, err)
	}
	// Ended once: asked again, nobody is checked again.
	if ended, waiting, err := db.DropFreshPass(ctx, "acme/app", 41, t0.Add(4*time.Second)); err != nil || ended || waiting != nil {
		t.Fatalf("ended twice: %v %v %v", ended, waiting, err)
	}
	if _, ok := take(43, t0.Add(4*time.Second), "internal/web"); !ok {
		t.Fatal("still held by an ended pass")
	}
	// #41 comes back (reopened, or its new commit allowed): #43 goes first.
	if o, ok := take(41, t0.Add(5*time.Second), "internal/web"); ok || o != 43 {
		t.Fatalf("back after the end: %d %v, want blocked by 43", o, ok)
	}
}

// Two copies taking passes for two pull requests in one folder at once:
// exactly one is let through.
func TestFreshPassesAtOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	for round := range 5 {
		repo := fmt.Sprintf("acme/app%d", round)
		var wg sync.WaitGroup
		var mu sync.Mutex
		through := 0
		for pr := 1; pr <= 4; pr++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, ok, err := db.TakeFreshPass(ctx, repo, FreshPass{PR: pr, Dirs: []string{"web"}, At: t0}, t0.Add(-time.Minute), t0.Add(-time.Hour), nil, overlaps("web"))
				if err != nil {
					t.Error(err)
				}
				if ok {
					mu.Lock()
					through++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if through != 1 {
			t.Fatalf("round %d: %d let through, want 1", round, through)
		}
	}
}

// A hold keeps its since while the same head stays held with the same
// title; a note clears it; FreshHold reads what any copy saved.
func TestFreshHolds(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	note := func(h FreshHold, now time.Time) time.Time {
		t.Helper()
		since, err := db.NoteFreshHold(ctx, "Acme/App", h, now, now.Add(-24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return since
	}
	if _, ok, err := db.FreshHold(ctx, "acme/app", 42); err != nil || ok {
		t.Fatalf("nothing saved yet: %v %v", ok, err)
	}
	if _, err := db.NoteFreshHold(ctx, "acme/app", FreshHold{PR: 42}, t0, t0); err == nil {
		t.Fatal("a hold naming no head was saved")
	}
	held := FreshHold{PR: 42, Head: "h1", Held: true, Moved: true, Title: "Waiting: main moved", Why: "why", Needs: "needs"}
	if s := note(held, t0); !s.Equal(t0) {
		t.Fatalf("since %v, want %v", s, t0)
	}
	if s := note(held, t0.Add(time.Minute)); !s.Equal(t0) {
		t.Fatalf("held again: since %v, want %v", s, t0)
	}
	got, ok, err := db.FreshHold(ctx, "ACME/app", 42)
	want := held
	want.Since = t0
	if err != nil || !ok || got.Since.Compare(t0) != 0 {
		t.Fatalf("read: %+v %v %v", got, ok, err)
	}
	got.Since = want.Since
	if got != want {
		t.Fatalf("read %+v, want %+v", got, want)
	}
	other := held
	other.Title = "Waiting: #41 merges first"
	if s := note(other, t0.Add(2*time.Minute)); !s.Equal(t0.Add(2 * time.Minute)) {
		t.Fatalf("another title: since %v", s)
	}
	note(FreshHold{PR: 42, Head: "h2"}, t0.Add(3*time.Minute))
	if got, ok, _ := db.FreshHold(ctx, "acme/app", 42); !ok || got.Held || got.Head != "h2" || got.Title != "" || got.Moved {
		t.Fatalf("a note: %+v %v", got, ok)
	}
	// A day later the row is gone, deleted by the next write.
	note(FreshHold{PR: 43, Head: "x"}, t0.Add(25*time.Hour))
	if _, ok, _ := db.FreshHold(ctx, "acme/app", 42); ok {
		t.Fatal("a row older than a day is kept")
	}
}

// At most MaxFreshPerRepo rows per repository: a new one replaces a note;
// a pass replaces a hold when there's no note, never a pass.
func TestFreshRowsBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO fresh_passes (repo_key, pr, head, held, noted_at)
		SELECT 'acme/app', g, 'h', true, $1 FROM generate_series(1, $2) g`, t0, MaxFreshPerRepo-1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NoteFreshHold(ctx, "acme/app", FreshHold{PR: 1000, Head: "n"}, t0, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Full: a pass replaces the note.
	if _, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: 1001, Dirs: []string{"web"}, At: t0}, t0.Add(-time.Minute), t0.Add(-time.Hour), nil, overlaps("web")); err != nil || !ok {
		t.Fatalf("pass: %v %v", ok, err)
	}
	if _, ok, _ := db.FreshHold(ctx, "acme/app", 1000); ok {
		t.Fatal("the note was kept past the bound")
	}
	// Full of passes and holds: a hold isn't saved, nothing is dropped.
	if _, err := db.NoteFreshHold(ctx, "acme/app", FreshHold{PR: 1002, Head: "h", Held: true, Title: "t"}, t0, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM fresh_passes WHERE repo_key = 'acme/app'`).Scan(&n); err != nil || n != MaxFreshPerRepo {
		t.Fatalf("rows %d %v, want %d", n, err, MaxFreshPerRepo)
	}
	if _, ok, _ := db.FreshHold(ctx, "acme/app", 1001); ok {
		t.Fatal("a pass reads as a hold")
	}
	// Full of holds and one pass: a pass replaces the oldest hold, and is
	// saved.
	if _, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: 1003, Dirs: []string{"api"}, At: t0}, t0.Add(-time.Minute), t0.Add(-time.Hour), nil, overlaps("api")); err != nil || !ok {
		t.Fatalf("pass when full: %v %v", ok, err)
	}
	if o, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: 1005, Dirs: []string{"api"}, At: t0}, t0.Add(-time.Minute), t0.Add(-time.Hour), nil, overlaps("api")); err != nil || ok || o.PR != 1003 {
		t.Fatalf("blocked by the pass saved when full: %+v %v %v", o, ok, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM fresh_passes WHERE repo_key = 'acme/app'`).Scan(&n); err != nil || n != MaxFreshPerRepo {
		t.Fatalf("rows %d %v, want %d", n, err, MaxFreshPerRepo)
	}
	if o, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: 1004, Dirs: []string{"web"}, At: t0}, t0.Add(-time.Minute), t0.Add(-time.Hour), nil, overlaps("web")); err != nil || ok || o.PR != 1001 {
		t.Fatalf("blocked by the saved pass: %+v %v %v", o, ok, err)
	}
}

// #4511: a repository full of passes that still count lets no pull
// request through unsaved: the next one is refused (ErrFreshFull) and
// nothing is dropped; once the passes expire it is let through and saved.
func TestFreshPassFullWaits(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO fresh_passes (repo_key, pr, passed_at, dirs, noted_at)
		SELECT 'acme/app', g, $1, ARRAY['d' || g], $1 FROM generate_series(1, $2) g`, t0, MaxFreshPerRepo); err != nil {
		t.Fatal(err)
	}
	take := func(pr int, at time.Time) (bool, error) {
		_, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: pr, Dirs: []string{"web"}, At: at}, at.Add(-10*time.Minute), at.Add(-24*time.Hour), nil, overlaps("web"))
		return ok, err
	}
	if ok, err := take(1000, t0.Add(time.Minute)); ok || !errors.Is(err, ErrFreshFull) {
		t.Fatalf("full of passes: let through %v, err %v; want ErrFreshFull", ok, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM fresh_passes WHERE repo_key = 'acme/app' AND passed_at IS NOT NULL`).Scan(&n); err != nil || n != MaxFreshPerRepo {
		t.Fatalf("passes %d %v, want %d kept", n, err, MaxFreshPerRepo)
	}
	// A pull request that already has a pass is taken again.
	if ok, err := take(7, t0.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("taken again when full: %v %v", ok, err)
	}
	// Expired: room is made, and the pass is saved.
	if ok, err := take(1000, t0.Add(11*time.Minute)); err != nil || !ok {
		t.Fatalf("after the passes expired: %v %v", ok, err)
	}
	if o, ok, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: 1001, Dirs: []string{"web"}, At: t0.Add(12 * time.Minute)}, t0.Add(2*time.Minute), t0.Add(-24*time.Hour), nil, overlaps("web")); err != nil || ok || o.PR != 1000 {
		t.Fatalf("not blocked by the saved pass: %+v %v %v", o, ok, err)
	}
}

// #4511: a write in one repository deletes only that repository's old
// rows; another repository's are left alone.
func TestFreshCleanupOneRepository(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	if _, err := db.NoteFreshHold(ctx, "acme/other", FreshHold{PR: 7, Head: "h"}, t0, t0.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NoteFreshHold(ctx, "acme/app", FreshHold{PR: 8, Head: "h"}, t0, t0.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(25 * time.Hour)
	if _, err := db.NoteFreshHold(ctx, "acme/app", FreshHold{PR: 9, Head: "h"}, later, later.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.TakeFreshPass(ctx, "acme/app", FreshPass{PR: 10, At: later}, later.Add(-10*time.Minute), later.Add(-24*time.Hour), nil, overlaps()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.FreshHold(ctx, "acme/app", 8); ok {
		t.Error("this repository's old row is kept")
	}
	if _, ok, _ := db.FreshHold(ctx, "acme/other", 7); !ok {
		t.Error("another repository's row was deleted")
	}
}

// #5117: a repository's "next to merge" slot is saved per repository (any
// case), read back by another connection (a restart or another copy),
// freed when pick says so, and never kept without a pull request.
func TestNextToMerge(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	if _, _, err := db.TakeNextToMerge(ctx, "", func(NextToMerge, bool) (NextToMerge, bool) { return NextToMerge{PR: 1}, true }); err == nil {
		t.Fatal("a slot naming no repository was saved")
	}
	if _, ok, err := db.NextToMerge(ctx, "acme/app"); err != nil || ok {
		t.Fatalf("nothing saved yet: %v %v", ok, err)
	}
	give := NextToMerge{PR: 41, Head: "h41", Since: t0, Progress: t0.Add(-time.Minute)}
	got, ok, err := db.TakeNextToMerge(ctx, "Acme/App", func(cur NextToMerge, held bool) (NextToMerge, bool) {
		if held {
			t.Errorf("an empty slot was held by %+v", cur)
		}
		return give, true
	})
	want := NextToMerge{PR: 41, Head: "h41", Since: t0, Progress: t0} // progress never before since
	if err != nil || !ok || got != want {
		t.Fatalf("taken: %+v %v %v, want %+v", got, ok, err, want)
	}
	// Read back on another connection, as after a restart.
	again := openTest(t, url)
	if got, ok, err := again.NextToMerge(ctx, "acme/app"); err != nil || !ok || !got.Since.Equal(t0) || got.PR != 41 || got.Head != "h41" {
		t.Fatalf("after a restart: %+v %v %v", got, ok, err)
	}
	if _, ok, _ := again.NextToMerge(ctx, "acme/other"); ok {
		t.Fatal("another repository has a slot")
	}
	// The saved one is what pick sees; a pick without a pull request is refused
	// and keeps the saved one.
	if _, _, err := again.TakeNextToMerge(ctx, "acme/app", func(cur NextToMerge, held bool) (NextToMerge, bool) {
		if !held || cur.PR != 41 {
			t.Errorf("pick saw %+v %v, want #41", cur, held)
		}
		return NextToMerge{}, true
	}); err == nil {
		t.Fatal("a slot with no pull request was saved")
	}
	if got, ok, _ := db.NextToMerge(ctx, "acme/app"); !ok || got.PR != 41 {
		t.Fatalf("a refused pick changed the slot: %+v %v", got, ok)
	}
	// Freed: nothing is saved.
	if _, ok, err := db.TakeNextToMerge(ctx, "acme/app", func(NextToMerge, bool) (NextToMerge, bool) { return NextToMerge{PR: 43}, false }); err != nil || ok {
		t.Fatalf("freed: %v %v", ok, err)
	}
	if got, ok, err := again.NextToMerge(ctx, "acme/app"); err != nil || ok {
		t.Fatalf("freed slot read back: %+v %v %v", got, ok, err)
	}
}

// Two copies working one repository's slot out at once: each sees the
// other's answer, so only one pull request ever takes it.
func TestNextToMergeAtOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	var mu sync.Mutex
	took := map[int]bool{}
	for pr := 1; pr <= 4; pr++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, _, err := db.TakeNextToMerge(ctx, "acme/app", func(cur NextToMerge, held bool) (NextToMerge, bool) {
				if held {
					return cur, true
				}
				return NextToMerge{PR: pr, Since: t0, Progress: t0}, true
			})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			took[got.PR] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(took) != 1 {
		t.Fatalf("holders %v, want one", took)
	}
}
