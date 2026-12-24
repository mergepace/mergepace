package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/testdb"
)

// #569: repeats of an error add to its kind, never a row each; the day's
// count, the versions (the newest MaxVersions), the newest text and the
// first and last times are kept; another repository's kinds are its own.
func TestSaveAppErrors(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	cart := apperrors.Report{Type: "TypeError", File: "app/cart.js", Function: "total", Text: "first", Count: 1, At: t0}
	if _, _, err := db.SaveAppErrors(ctx, "acme", []apperrors.Report{cart}, t0); err == nil {
		t.Fatal("errors naming no repository were saved")
	}
	if _, _, err := db.SaveAppErrors(ctx, "acme/app", []apperrors.Report{{Count: 1, At: t0}}, t0); err == nil {
		t.Fatal("an error with no type was saved")
	}
	var batch []apperrors.Report
	for i := range apperrors.MaxVersions + 5 {
		r := cart
		r.Version, r.Count, r.Text, r.At = fmt.Sprintf("v%d", i), 2, fmt.Sprintf("text %d", i), t0.Add(time.Duration(i)*time.Minute)
		batch = append(batch, r)
	}
	// One older than the rest: it counts, and keeps neither its text nor
	// the last time.
	old := cart
	old.At, old.Text, old.Fatal = t0.Add(-25*time.Hour), "older", true
	batch = append(batch, old)
	kept, full, err := db.SaveAppErrors(ctx, "Acme/App", batch, t0)
	if err != nil || kept != len(batch) || full != 0 {
		t.Fatalf("save: kept %d, full %d, %v", kept, full, err)
	}
	if _, _, err := db.SaveAppErrors(ctx, "acme/other", []apperrors.Report{cart}, t0); err != nil {
		t.Fatal(err)
	}
	kinds, err := db.AppErrorKinds(ctx, "ACME/app", 10)
	if err != nil || len(kinds) != 1 {
		t.Fatalf("kinds: %v %+v", err, kinds)
	}
	k := kinds[0]
	last := apperrors.MaxVersions + 4
	if k.Key != cart.Key() || k.Repo != "acme/app" || k.Type != "TypeError" || k.File != "app/cart.js" || k.Function != "total" ||
		k.Seen != int64(2*(apperrors.MaxVersions+5)+1) || !k.Fatal || k.Text != fmt.Sprintf("text %d", last) ||
		!k.FirstSeen.Equal(old.At) || !k.LastSeen.Equal(t0.Add(time.Duration(last)*time.Minute)) {
		t.Fatalf("kind: %+v", k)
	}
	if len(k.Versions) != apperrors.MaxVersions || k.Versions[0] != "v5" || k.Versions[len(k.Versions)-1] != fmt.Sprintf("v%d", last) {
		t.Fatalf("versions: %v", k.Versions)
	}
	days, err := db.AppErrorDays(ctx, "acme/app", cart.Key(), t0.Add(-48*time.Hour))
	if err != nil || len(days) != 2 || days["2026-12-23"] != 1 || days["2026-12-24"] != int64(2*(apperrors.MaxVersions+5)) {
		t.Fatalf("days: %v %v", err, days)
	}
	if other, _ := db.AppErrorKinds(ctx, "acme/other", 10); len(other) != 1 || other[0].Seen != 1 {
		t.Fatalf("other repository: %+v", other)
	}
}

// #569: two server copies that get the same new error at once count it
// once each and make one kind.
func TestSaveAppErrorsTwoCopies(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	copies := []*DB{openTest(t, url), openTest(t, url)}
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	r := apperrors.Report{Type: "PanicError", Function: "main", Count: 1, At: now}
	var wg sync.WaitGroup
	errs := make([]error, 2*len(copies))
	for i := range errs {
		wg.Go(func() {
			_, _, errs[i] = copies[i%2].SaveAppErrors(ctx, "acme/app", []apperrors.Report{r}, now)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	kinds, err := copies[1].AppErrorKinds(ctx, "acme/app", 10)
	if err != nil || len(kinds) != 1 || kinds[0].Seen != int64(len(errs)) {
		t.Fatalf("kinds: %v %+v", err, kinds)
	}
}

// #569: a repository keeps at most MaxKinds kinds: an error of a new kind
// past it isn't counted, one of a kind already kept still is.
func TestSaveAppErrorsBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO app_error_kinds (repo, kind, type, file, function, grp, text, fatal, versions, url, seen, people, first_seen, last_seen)
		SELECT 'acme/app', 'k' || i, 'E', '', '', '', '', false, '{}', '', 1, 0, $1, $1 FROM generate_series(1, $2) AS i`, now, apperrors.MaxKinds-1); err != nil {
		t.Fatal(err)
	}
	a := apperrors.Report{Type: "A", Count: 1, At: now}
	b := apperrors.Report{Type: "B", Count: 1, At: now}
	kept, full, err := db.SaveAppErrors(ctx, "acme/app", []apperrors.Report{a, b, a}, now)
	if err != nil || kept+full != 3 || full < 1 {
		t.Fatalf("at the limit: kept %d, full %d, %v", kept, full, err)
	}
	kinds, err := db.AppErrorKinds(ctx, "acme/app", apperrors.MaxKinds+10)
	if err != nil || len(kinds) != apperrors.MaxKinds {
		t.Fatalf("kinds: %v, %d", err, len(kinds))
	}
	// The kind that got in still counts; the other one still doesn't.
	kept, full, err = db.SaveAppErrors(ctx, "acme/app", []apperrors.Report{a, b}, now)
	if err != nil || kept != 1 || full != 1 {
		t.Fatalf("again: kept %d, full %d, %v", kept, full, err)
	}
	// Another repository has its own room.
	if kept, full, err := db.SaveAppErrors(ctx, "acme/web", []apperrors.Report{a, b}, now); err != nil || kept != 2 || full != 0 {
		t.Fatalf("other repository: kept %d, full %d, %v", kept, full, err)
	}
}

// #569: the text goes 30 days after the kind was last seen, the rest after
// 400 days, days included.
func TestDeleteOldAppErrors(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for _, r := range []apperrors.Report{
		{Type: "Fresh", Text: "fresh text", At: now.Add(-apperrors.TextFor + time.Hour)},
		{Type: "Quiet", Text: "quiet text", At: now.Add(-apperrors.TextFor - time.Hour)},
		{Type: "Gone", Text: "gone text", At: now.Add(-apperrors.KeepFor - time.Hour)},
	} {
		r.Count = 1
		if _, _, err := db.SaveAppErrors(ctx, "acme/app", []apperrors.Report{r}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DeleteOldAppErrors(ctx, now); err != nil {
		t.Fatal(err)
	}
	kinds, err := db.AppErrorKinds(ctx, "acme/app", 10)
	if err != nil || len(kinds) != 2 {
		t.Fatalf("kinds: %v %+v", err, kinds)
	}
	texts := map[string]string{}
	for _, k := range kinds {
		texts[k.Type] = k.Text
	}
	if texts["Fresh"] != "fresh text" || texts["Quiet"] != "" {
		t.Fatalf("texts: %v", texts)
	}
	var days int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM app_error_days WHERE repo = 'acme/app'`).Scan(&days); err != nil || days != 2 {
		t.Fatalf("days: %d, %v", days, err)
	}
}

// #569: deleting an organization's data deletes its errors, and leaves
// another organization's alone.
func TestDeleteOrgAppErrors(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if _, _, err := db.SaveAppErrors(ctx, repo, []apperrors.Report{{Type: "E", Text: "secret-ish text", Count: 1, At: now}}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	for _, table := range []string{"app_error_kinds", "app_error_days"} {
		var repos []string
		rows, err := db.pool.Query(ctx, `SELECT repo FROM `+table+` ORDER BY repo`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				t.Fatal(err)
			}
			repos = append(repos, r)
		}
		rows.Close()
		if strings.Join(repos, ",") != "acme-two/app" {
			t.Errorf("%s after deleting acme's data: %v", table, repos)
		}
	}
}

// #569: the requests counted are kept per connection, with the task
// webhook's limit, which answers apperrors.ErrBusy.
func TestFirstAppErrorRequest(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	if _, err := db.FirstAppErrorRequest(ctx, "acme/app", "sha256=aa", now, now.Add(-time.Hour)); err == nil {
		t.Fatal("a request with no connection was kept")
	}
	first, err := db.FirstAppErrorRequest(ctx, "c-1", "sha256=AA", now, now.Add(-time.Hour))
	if err != nil || !first {
		t.Fatalf("first: %v %v", first, err)
	}
	if again, err := db.FirstAppErrorRequest(ctx, "c-1", "sha256=aa", now, now.Add(-time.Hour)); err != nil || again {
		t.Fatalf("again: %v %v", again, err)
	}
	if other, err := db.FirstAppErrorRequest(ctx, "c-2", "sha256=aa", now, now.Add(-time.Hour)); err != nil || !other {
		t.Fatalf("another connection: %v %v", other, err)
	}
	if err := db.ForgetAppErrorRequest(ctx, "c-1", "sha256=AA"); err != nil {
		t.Fatal(err)
	}
	if first, err := db.FirstAppErrorRequest(ctx, "c-1", "sha256=aa", now, now.Add(-time.Hour)); err != nil || !first {
		t.Fatalf("after forgetting: %v %v", first, err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO task_hook_seen (repo_key, sig, seen_at) SELECT 'c-3', 's' || i, $1 FROM generate_series(1, $2) AS i`, now, TaskHookSeenMax); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FirstAppErrorRequest(ctx, "c-3", "sha256=bb", now, now.Add(-time.Hour)); !errors.Is(err, apperrors.ErrBusy) {
		t.Fatalf("past the limit: %v", err)
	}
}

// #573: a merged error task's watch is saved: the same fix told twice
// counts once, a new fix counts and starts again, a move happens only from
// the state it names (one server copy acts), and the kinds' versions come
// from the saved errors.
func TestErrorWatches(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	cart := apperrors.Report{Type: "TypeError", File: "app/cart.js", Function: "total", Count: 1, At: t0, Version: "v1"}
	v2 := cart
	v2.Version, v2.At = "v2", t0.Add(time.Minute)
	if _, _, err := db.SaveAppErrors(ctx, "acme/app", []apperrors.Report{cart, v2}, t0); err != nil {
		t.Fatal(err)
	}
	ref := apperrors.RefPrefix + cart.Key()[:apperrors.KindRefLen]
	vs, err := db.ErrorVersions(ctx, "Acme/App", []string{ref, "err-none"})
	if err != nil || strings.Join(vs, ",") != "v1,v2" {
		t.Fatalf("versions: %q %v", vs, err)
	}
	if _, err := db.StartErrorWatch(ctx, "acme/app", apperrors.Watch{Ref: ref}); err == nil {
		t.Fatal("a watch with no commit was saved")
	}
	w := apperrors.Watch{Ref: ref, By: apperrors.FixBy, Kinds: []string{ref}, Commit: "abc", MergedAt: t0, Old: vs,
		State: apperrors.Watching, Since: t0}
	for range 2 {
		if n, err := db.StartErrorWatch(ctx, "Acme/App", w); err != nil || n != 1 {
			t.Fatalf("first fix: %d %v", n, err)
		}
	}
	got, err := db.ErrorWatches(ctx, "acme/app")
	if err != nil || len(got) != 1 || got[0].Fixes != 1 || got[0].Commit != "abc" || !got[0].MergedAt.Equal(t0) ||
		!got[0].DeployedAt.IsZero() || strings.Join(got[0].Old, ",") != "v1,v2" || got[0].By != apperrors.FixBy {
		t.Fatalf("watches: %+v %v", got, err)
	}
	moved := got[0]
	moved.DeployedAt, moved.State, moved.Since, moved.Version = t0.Add(time.Hour), apperrors.Reopened, t0.Add(2*time.Hour), "v3"
	if ok, err := db.MoveErrorWatch(ctx, "acme/app", moved, apperrors.Watching); err != nil || !ok {
		t.Fatalf("move: %v %v", ok, err)
	}
	if ok, err := db.MoveErrorWatch(ctx, "acme/app", moved, apperrors.Watching); err != nil || ok {
		t.Fatalf("a second copy moved it too: %v %v", ok, err)
	}
	if got, err := db.ErrorWatches(ctx, "acme/app"); err != nil || len(got) != 0 {
		t.Fatalf("a reopened watch is still listed: %+v %v", got, err)
	}
	w.Commit, w.MergedAt = "def", t0.Add(3*time.Hour)
	if n, err := db.StartErrorWatch(ctx, "acme/app", w); err != nil || n != 2 {
		t.Fatalf("second fix: %d %v", n, err)
	}
	got, err = db.ErrorWatches(ctx, "acme/app")
	if err != nil || len(got) != 1 || got[0].Fixes != 2 || got[0].Version != "" || !got[0].DeployedAt.IsZero() {
		t.Fatalf("after the second fix: %+v %v", got, err)
	}
	old := got[0]
	old.Commit, old.State = "abc", apperrors.Fixed
	if ok, err := db.MoveErrorWatch(ctx, "acme/app", old, apperrors.Watching); err != nil || ok {
		t.Fatalf("an earlier fix's move changed the new watch: %v %v", ok, err)
	}
	if got, err := db.ErrorWatches(ctx, "acme/other"); err != nil || len(got) != 0 {
		t.Fatalf("another repository: %+v %v", got, err)
	}
	// A task waiting for another's fix: its watch is no fix of its own,
	// however often that fix merges, and its own fix is its first.
	waiting := apperrors.Watch{Ref: "err-waiting", By: apperrors.FixBy, Kinds: []string{"err-waiting"}, Commit: "abc",
		MergedAt: t0, WaitsFor: ref, State: apperrors.Watching, Since: t0}
	for i, commit := range []string{"abc", "abd"} {
		waiting.Commit = commit
		if n, err := db.StartErrorWatch(ctx, "acme/app", waiting); err != nil || n != 0 {
			t.Fatalf("wait %d: %d fixes %v", i, n, err)
		}
	}
	waiting.Commit, waiting.WaitsFor = "own", ""
	if n, err := db.StartErrorWatch(ctx, "acme/app", waiting); err != nil || n != 1 {
		t.Fatalf("its own fix: %d %v", n, err)
	}
}

// #574: the days of every kind seen in the last days come in one read, for
// a repository list or a whole organization; another organization's, and
// older days, are not in it.
func TestAppErrorKindDays(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	crash := apperrors.Report{Type: "Crash", File: "a.js", Fatal: true, Count: 1, At: t0}
	slow := apperrors.Report{Type: "Slow", File: "b.js", Count: 2, At: t0.AddDate(0, 0, -1)}
	old := apperrors.Report{Type: "Old", File: "c.js", Count: 1, At: t0.AddDate(0, 0, -30)}
	for repo, rs := range map[string][]apperrors.Report{
		"acme/app":   {crash, slow, old},
		"acme/other": {crash},
		"acme2/app":  {crash},
	} {
		if _, _, err := db.SaveAppErrors(ctx, repo, rs, t0); err != nil {
			t.Fatal(err)
		}
	}
	since := t0.AddDate(0, 0, -6)
	kinds, ok, err := db.AppErrorKindDays(ctx, "acme", nil, since)
	if err != nil || !ok || len(kinds) != 3 {
		t.Fatalf("organization: %v %v %+v", err, ok, kinds)
	}
	if n := apperrors.WouldMake(kinds, t0); n != 2 { // acme/app's crash and acme/other's crash; slow was seen twice
		t.Errorf("would make %d, want 2", n)
	}
	kinds, ok, err = db.AppErrorKindDays(ctx, "acme", []string{"ACME/app"}, since)
	if err != nil || !ok || len(kinds) != 2 {
		t.Fatalf("one repository: %v %v %+v", err, ok, kinds)
	}
	if n := apperrors.WouldMake(kinds, t0); n != 1 {
		t.Errorf("would make %d, want 1", n)
	}
	if kinds, _, err := db.AppErrorKindDays(ctx, "acme", []string{}, since); err != nil || len(kinds) != 0 {
		t.Errorf("no repositories: %v %+v", err, kinds)
	}
}
