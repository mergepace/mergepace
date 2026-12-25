package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

var failedAt = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// A pull request's failed run gives its first 3 test names, from tests read
// before its job was kept and after it, with how many failed in all; a run
// whose jobs had no tests read gives its jobs' names, cut to a safe length;
// another pull request's and another repository's runs are left out (#26).
func TestFailedRuns(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	// Tests read for job 11 before its delivery came; job 12's after.
	if err := db.SaveFailedTests(ctx, "acme/app", 11, []string{"TestA", "TestB"}, true, failedAt); err != nil {
		t.Fatal(err)
	}
	for _, j := range []events.FailedJob{
		{ID: 11, RunID: 100, Attempt: 1, SHA: "ABC", Name: "unit"},
		{ID: 12, RunID: 100, Attempt: 1, SHA: "abc", Name: "web"},
		{ID: 21, RunID: 200, Attempt: 2, SHA: "def", Name: "lint\x1b[31m\u202e " + strings.Repeat("x", 200)},
		{ID: 22, RunID: 200, Attempt: 2, SHA: "def", Name: "vet"},
		{ID: 31, RunID: 300, Attempt: 1, SHA: "fff", Name: "other's"},
	} {
		if err := db.SaveFailedJob(ctx, "Acme/App", j, failedAt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveFailedTests(ctx, "acme/app", 12, []string{"TestC", "TestD", "TestE"}, true, failedAt); err != nil {
		t.Fatal(err)
	}
	// A job saved again (a redelivery) keeps the tests it had.
	if err := db.SaveFailedJob(ctx, "acme/app", events.FailedJob{ID: 12, RunID: 100, Attempt: 1, Name: "web"}, failedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveFailedRun(ctx, "acme/app", 100, 1, "abc", "CI", []int{7, 8}, failedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveFailedRun(ctx, "acme/app", 200, 2, "def", "CI", []int{7}, failedAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveFailedRun(ctx, "acme/other", 300, 1, "fff", "CI", []int{7}, failedAt); err != nil {
		t.Fatal(err)
	}
	got, err := db.FailedRuns(ctx, "ACME/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("runs: %+v", got)
	}
	jobs, tests := got[0], got[1] // newest first
	if !tests.At.Equal(failedAt) || tests.Run != "CI" || tests.SHA != "abc" || tests.PR != 7 || tests.Jobs ||
		!slices.Equal(tests.Names, []string{"TestA", "TestB", "TestC"}) || tests.Count != 5 {
		t.Errorf("tests: %+v", tests)
	}
	if !jobs.Jobs || jobs.Count != 2 || len(jobs.Names) != 2 || jobs.Names[1] != "vet" {
		t.Fatalf("jobs: %+v", jobs)
	}
	if n := jobs.Names[0]; len(n) > events.FailedNameMax || !strings.HasPrefix(n, "lint[31m xxx") {
		t.Errorf("a job's name isn't cut to a safe length: %q (%d bytes)", n, len(n))
	}
	if got, err := db.FailedRuns(ctx, "acme/app", 9); err != nil || len(got) != 0 {
		t.Errorf("another pull request's: %+v, %v", got, err)
	}
}

// Failed names older than the event log's length go as a new one is saved.
func TestFailedNamesKeptAsEvents(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if err := db.SaveFailedJob(ctx, "acme/app", events.FailedJob{ID: 1, RunID: 10, Attempt: 1, Name: "old"}, failedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveFailedRun(ctx, "acme/app", 10, 1, "a", "CI", []int{7}, failedAt); err != nil {
		t.Fatal(err)
	}
	later := failedAt.Add(KeepEvents + time.Hour)
	if err := db.SaveFailedJob(ctx, "acme/app", events.FailedJob{ID: 2, RunID: 20, Attempt: 1, Name: "new"}, later); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveFailedRun(ctx, "acme/app", 20, 1, "b", "CI", []int{7}, later); err != nil {
		t.Fatal(err)
	}
	got, err := db.FailedRuns(ctx, "acme/app", 7)
	if err != nil || len(got) != 1 || got[0].Names[0] != "new" {
		t.Fatalf("runs: %+v, %v", got, err)
	}
}

// "Delete this organization's data" takes its repositories' failed names
// and leaves another organization's (#26).
func TestDeleteOrgFailedNames(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i, repo := range []string{"Acme/app", "acme-two/app"} {
		id := int64(i + 1)
		if err := db.SaveFailedJob(ctx, repo, events.FailedJob{ID: id, RunID: id, Attempt: 1, Name: "unit"}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveFailedRun(ctx, repo, id, 1, "abc", "CI", []int{7}, now); err != nil {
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
	for repo, want := range map[string]int{"acme/app": 0, "acme-two/app": 1} {
		got, err := db.FailedRuns(ctx, repo, 7)
		if err != nil || len(got) != want {
			t.Errorf("%s: %+v, %v; want %d", repo, got, err, want)
		}
	}
}
