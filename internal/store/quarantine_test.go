package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/testdb"
)

// The quarantine list is kept per repository (any case), capped, keeps a
// listed test's issue when it is flaky again, and ends a test when asked
// (#3940).
func TestQuarantineList(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	add := func(test string, most int) bool {
		t.Helper()
		ok, err := db.AddQuarantined(ctx, QuarantinedTest{Repo: "Acme/App", Test: test, Job: "test", SHA: "abc", AddedAt: t0}, most)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	names := func() []string {
		t.Helper()
		list, err := db.Quarantined(ctx, "acme/app", 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, q := range list {
			out = append(out, q.Test)
		}
		return out
	}
	if _, err := db.AddQuarantined(ctx, QuarantinedTest{Repo: "acme/app"}, 2); err == nil {
		t.Fatal("added a test with no name")
	}
	if !add("TestA", 2) || !add("TestB", 2) {
		t.Fatal("a list under its cap refused a test")
	}
	if add("TestC", 2) {
		t.Fatal("a full list took a third test")
	}
	if err := db.SetQuarantineIssue(ctx, "acme/app", "TestA", 41); err != nil {
		t.Fatal(err)
	}
	if !add("TestA", 2) {
		t.Fatal("a listed test was refused on a full list")
	}
	list, err := db.Quarantined(ctx, "ACME/app", 10)
	if err != nil || len(list) != 2 || list[0].Test != "TestA" || list[0].Issue != 41 || list[0].Repo != "acme/app" || list[0].Job != "test" || !list[0].AddedAt.Equal(t0) {
		t.Fatalf("list = %+v, %v; want TestA (issue 41 kept) and TestB", list, err)
	}
	if other, _ := db.Quarantined(ctx, "acme/web", 10); len(other) != 0 {
		t.Fatalf("another repository's list = %+v", other)
	}
	if err := db.Unquarantine(ctx, "acme/APP", "TestA"); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"TestB"}) {
		t.Fatalf("after ending TestA: %v", got)
	}
	if !add("TestC", 2) {
		t.Fatal("a freed place wasn't taken")
	}
}

// The tests a failed job attempt named are kept by the attempt's ID, read
// back by any copy, and bounded by age.
func TestQuarantineFailedTests(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	if _, _, found, err := db.FailedTests(ctx, "acme/app", 7); err != nil || found {
		t.Fatalf("before any save: found %v, %v", found, err)
	}
	if err := db.SaveFailedTests(ctx, "acme/app", 0, nil, false, t0); err == nil {
		t.Fatal("saved a read with no attempt")
	}
	if err := db.SaveFailedTests(ctx, "Acme/App", 7, []string{"TestA", "TestB"}, true, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveFailedTests(ctx, "acme/app", 8, nil, false, t0); err != nil {
		t.Fatal(err)
	}
	tests, named, found, err := db.FailedTests(ctx, "acme/APP", 7)
	if err != nil || !found || !named || !slices.Equal(tests, []string{"TestA", "TestB"}) {
		t.Fatalf("attempt 7 = %v %v %v %v", tests, named, found, err)
	}
	if tests, named, found, _ := db.FailedTests(ctx, "acme/app", 8); !found || named || len(tests) != 0 {
		t.Fatalf("attempt 8 (no tests named) = %v %v %v", tests, named, found)
	}
	// A save a week later drops the old reads.
	if err := db.SaveFailedTests(ctx, "acme/app", 9, []string{"TestC"}, true, t0.Add(quarantineReadsKeep)); err != nil {
		t.Fatal(err)
	}
	if _, _, found, _ := db.FailedTests(ctx, "acme/app", 7); found {
		t.Fatal("a read older than a week was kept")
	}
}

// QuarantineFailures counts, per listed test, the failed attempts read in
// the period: a test never named counts 0, an unlisted one is left out, and
// a test named twice in one attempt counts once.
func TestQuarantineFailures(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"TestA", "TestB"} {
		if _, err := db.AddQuarantined(ctx, QuarantinedTest{Repo: "acme/app", Test: name, AddedAt: t0}, 5); err != nil {
			t.Fatal(err)
		}
	}
	save := func(id int64, at time.Time, tests ...string) {
		t.Helper()
		if err := db.SaveFailedTests(ctx, "Acme/App", id, tests, true, at); err != nil {
			t.Fatal(err)
		}
	}
	save(1, t0.Add(-48*time.Hour), "TestA", "TestA", "Other")
	save(2, t0.Add(-time.Hour), "TestA")
	save(3, t0.Add(-time.Hour), "Other")
	got, list, err := db.QuarantineFailures(ctx, "acme/app", t0.Add(-72*time.Hour), t0)
	if err != nil || len(list) != 2 || len(got) != 2 || got["TestA"] != 2 || got["TestB"] != 0 {
		t.Fatalf("3 days = %v %v %v", got, list, err)
	}
	got, _, _ = db.QuarantineFailures(ctx, "acme/app", t0.Add(-24*time.Hour), t0)
	if got["TestA"] != 1 {
		t.Fatalf("1 day = %v, want TestA 1", got)
	}
}

// #331: a quarantined test's job runs on main are counted once per run, a
// failure starts the count again and saves when it was, and what was
// saved is read back the same after a restart (another connection).
func TestNoteQuarantineJob(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	for _, q := range []QuarantinedTest{
		{Repo: "acme/app", Test: "TestA", Job: "test", AddedAt: t0},
		{Repo: "acme/app", Test: "TestB", Job: "lint", AddedAt: t0},
		{Repo: "acme/web", Test: "TestA", Job: "test", AddedAt: t0},
	} {
		if _, err := db.AddQuarantined(ctx, q, 5); err != nil {
			t.Fatal(err)
		}
	}
	note := func(run int64, passed bool, at time.Time) []QuarantinedTest {
		t.Helper()
		got, err := db.NoteQuarantineJob(ctx, "Acme/App", "test", run, passed, at)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if _, err := db.NoteQuarantineJob(ctx, "acme/app", "test", 0, true, t0); err == nil {
		t.Fatal("noted a run with no ID")
	}
	if got := note(10, true, t0); len(got) != 1 || got[0].Test != "TestA" || got[0].QuietRuns != 1 || !got[0].LastRed.IsZero() || !got[0].QuietSince().Equal(t0) {
		t.Fatalf("first pass: %+v", got)
	}
	if got := note(10, true, t0); len(got) != 0 {
		t.Fatalf("the same run again counted: %+v", got)
	}
	if got := note(12, true, t0); len(got) != 1 || got[0].QuietRuns != 2 {
		t.Fatalf("second pass: %+v", got)
	}
	red := t0.Add(time.Hour)
	if got := note(11, false, red); len(got) != 1 || got[0].QuietRuns != 0 || !got[0].LastRed.Equal(red) || !got[0].QuietSince().Equal(red) {
		t.Fatalf("a late failure: %+v", got)
	}
	// An older failure delivered late never moves the last failure back.
	if got := note(9, false, t0); len(got) != 1 || !got[0].LastRed.Equal(red) {
		t.Fatalf("an older failure: %+v", got)
	}
	if got := note(13, true, red); len(got) != 1 || got[0].QuietRuns != 1 {
		t.Fatalf("a pass after the failure: %+v", got)
	}
	// After a restart: the same saved facts.
	again := openTest(t, url)
	list, err := again.Quarantined(ctx, "acme/app", 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("after a restart: %+v, %v", list, err)
	}
	for _, q := range list {
		switch q.Test {
		case "TestA":
			if !q.LastRed.Equal(red) || q.QuietRuns != 1 {
				t.Errorf("TestA after a restart: %+v", q)
			}
		case "TestB":
			if !q.LastRed.IsZero() || q.QuietRuns != 0 {
				t.Errorf("another job's test changed: %+v", q)
			}
		}
	}
	if other, _ := again.Quarantined(ctx, "acme/web", 10); len(other) != 1 || other[0].QuietRuns != 0 {
		t.Errorf("another repository's test changed: %+v", other)
	}
}
