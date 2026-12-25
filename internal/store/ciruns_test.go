package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

// #3500: runs and jobs are kept per host and repository (any case),
// read newest first; a late copy never replaces a newer one; only each
// repository's newest are kept; events note when they last arrived.
func TestCIRuns(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	b := CIBounds{Runs: 3, Jobs: 3}
	saveRuns := func(repo string, event bool, at time.Time, runs ...CIRun) {
		t.Helper()
		if err := db.SaveCIRuns(ctx, "github.com", repo, runs, event, at, b); err != nil {
			t.Fatal(err)
		}
	}
	saveJobs := func(repo string, event bool, at time.Time, jobs ...CIJob) {
		t.Helper()
		if err := db.SaveCIJobs(ctx, "github.com", repo, jobs, event, at, b); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id int64, attempt int, status string, created, updated time.Time) CIRun {
		return CIRun{ID: id, Attempt: attempt, Name: "ci", Branch: "main", SHA: "abc1234", Event: "push", Status: status, Created: created, Updated: updated}
	}

	// Nothing kept: no runs, no events.
	if runs, err := db.CIRuns(ctx, "github.com", "acme/app", 10); err != nil || len(runs) != 0 {
		t.Fatalf("runs before any = %v, %v", runs, err)
	}
	if r, j, err := db.CIEvents(ctx, "github.com", "acme/app"); err != nil || !r.IsZero() || !j.IsZero() {
		t.Fatalf("events before any = %v %v %v", r, j, err)
	}

	started := t0.Add(time.Minute)
	saveRuns("Acme/App", true, t0.Add(time.Minute), CIRun{ID: 1, Attempt: 1, Name: "ci", Status: "in_progress", Created: t0, Started: started, Updated: t0.Add(time.Minute), URL: "https://example.test/r/1"})
	saveRuns("acme/app", false, t0, run(2, 1, "queued", t0.Add(2*time.Minute), t0.Add(2*time.Minute)))
	runs, err := db.CIRuns(ctx, "GitHub.com", "ACME/app", 10)
	if err != nil || len(runs) != 2 || runs[0].ID != 2 || runs[1].ID != 1 || !runs[1].Started.Equal(started) || runs[1].URL != "https://example.test/r/1" || !runs[0].Started.IsZero() {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	// Another host's repository of the same name is apart.
	if other, _ := db.CIRuns(ctx, "ghe.example.test", "acme/app", 10); len(other) != 0 {
		t.Fatalf("other host's runs = %+v", other)
	}
	// Only the run event noted the time; a backstop read doesn't.
	if r, j, _ := db.CIEvents(ctx, "github.com", "acme/app"); !r.Equal(t0.Add(time.Minute)) || !j.IsZero() {
		t.Fatalf("events = %v %v", r, j)
	}

	// A late copy (updated earlier) doesn't undo the finished run; a newer
	// one, or a later attempt, replaces it.
	done := run(1, 1, "completed", t0, t0.Add(5*time.Minute))
	done.Conclusion = "failure"
	saveRuns("acme/app", true, t0.Add(30*time.Second), done)
	saveRuns("acme/app", true, t0.Add(20*time.Second), run(1, 1, "in_progress", t0, t0.Add(3*time.Minute)))
	runs, _ = db.CIRuns(ctx, "github.com", "acme/app", 10)
	if runs[1].Status != "completed" || runs[1].Conclusion != "failure" {
		t.Fatalf("late copy replaced the run: %+v", runs[1])
	}
	// The event time never goes back.
	if r, _, _ := db.CIEvents(ctx, "github.com", "acme/app"); !r.Equal(t0.Add(time.Minute)) {
		t.Fatalf("event time went back: %v", r)
	}
	saveRuns("acme/app", true, t0.Add(6*time.Minute), run(1, 2, "queued", t0, t0.Add(time.Minute)))
	runs, _ = db.CIRuns(ctx, "github.com", "acme/app", 10)
	if runs[1].Attempt != 2 || runs[1].Status != "queued" || runs[1].Conclusion != "" {
		t.Fatalf("re-run not kept: %+v", runs[1])
	}

	// Only the newest b.Runs are kept, by creation.
	saveRuns("acme/app", false, t0, run(3, 1, "queued", t0.Add(3*time.Minute), t0), run(4, 1, "queued", t0.Add(4*time.Minute), t0))
	runs, _ = db.CIRuns(ctx, "github.com", "acme/app", 10)
	if len(runs) != 3 || runs[0].ID != 4 || runs[2].ID != 2 {
		t.Fatalf("kept runs = %+v", runs)
	}
	if runs, _ := db.CIRuns(ctx, "github.com", "acme/app", 1); len(runs) != 1 || runs[0].ID != 4 {
		t.Fatalf("newest 1 = %+v", runs)
	}

	// Jobs: a late queued copy doesn't undo a started or finished job.
	saveJobs("acme/app", true, t0.Add(7*time.Minute),
		CIJob{ID: 10, RunID: 4, Attempt: 1, Status: "completed", Conclusion: "success", Created: t0.Add(4 * time.Minute), Started: t0.Add(5 * time.Minute), Completed: t0.Add(6 * time.Minute)})
	saveJobs("acme/app", true, t0.Add(7*time.Minute),
		CIJob{ID: 10, RunID: 4, Attempt: 1, Status: "queued", Created: t0.Add(4 * time.Minute)},
		CIJob{ID: 11, RunID: 4, Attempt: 1, Status: "queued", Created: t0.Add(5 * time.Minute), Labels: []string{"linux", "big"}})
	jobs, err := db.CIJobs(ctx, "github.com", "ACME/APP", []int64{4})
	if err != nil || len(jobs) != 2 || jobs[0].ID != 10 || jobs[0].Status != "completed" || !jobs[0].Started.Equal(t0.Add(5*time.Minute)) || jobs[1].Status != "queued" || !jobs[1].Started.IsZero() {
		t.Fatalf("jobs = %+v, %v", jobs, err)
	}
	saveJobs("acme/app", false, t0, CIJob{ID: 11, RunID: 4, Attempt: 1, Status: "in_progress", Created: t0.Add(5 * time.Minute), Started: t0.Add(8 * time.Minute)})
	jobs, _ = db.CIJobs(ctx, "github.com", "acme/app", []int64{4})
	// The labels are kept, also when a later copy comes without them.
	if jobs[1].Status != "in_progress" || !jobs[1].Started.Equal(t0.Add(8*time.Minute)) || !slices.Equal(jobs[1].Labels, []string{"linux", "big"}) {
		t.Fatalf("started job = %+v", jobs[1])
	}
	if _, j, _ := db.CIEvents(ctx, "github.com", "acme/app"); !j.Equal(t0.Add(7 * time.Minute)) {
		t.Fatalf("jobs event = %v", j)
	}
	// Only the newest b.Jobs jobs are kept.
	saveJobs("acme/app", false, t0,
		CIJob{ID: 12, RunID: 3, Attempt: 1, Status: "queued", Created: t0.Add(6 * time.Minute)},
		CIJob{ID: 13, RunID: 3, Attempt: 1, Status: "queued", Created: t0.Add(7 * time.Minute)})
	jobs, _ = db.CIJobs(ctx, "github.com", "acme/app", []int64{3, 4})
	if len(jobs) != 3 || jobs[0].ID != 11 {
		t.Fatalf("kept jobs = %+v", jobs)
	}
	if jobs, err := db.CIJobs(ctx, "github.com", "acme/app", nil); err != nil || len(jobs) != 0 {
		t.Fatalf("no runs asked = %+v, %v", jobs, err)
	}
}

// #3895: the last push to each repository branch is kept, one row per
// branch (a later push replaces it, an earlier one never does), read by
// host and repository in any case, and dropped once a run for its head
// is kept or DropCIPush drops that head.
func TestCIPushes(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	push := func(repo, branch, sha string, at time.Time) {
		t.Helper()
		if err := db.SaveCIPush(ctx, "github.com", repo, branch, sha, at); err != nil {
			t.Fatal(err)
		}
	}
	want := func(repo, branch, sha string, at time.Time) {
		t.Helper()
		got, gotAt, err := db.CIPush(ctx, "GitHub.com", repo, branch)
		if err != nil || got != sha || !gotAt.Equal(at) {
			t.Fatalf("push of %s %s = %q %v %v; want %q %v", repo, branch, got, gotAt, err, sha, at)
		}
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM ci_pushes`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	want("acme/app", "main", "", time.Time{})
	push("Acme/App", "main", "AAA1", t0)
	want("acme/app", "main", "aaa1", t0)
	push("acme/app", "main", "bbb2", t0.Add(time.Minute))
	push("acme/app", "main", "old0", t0) // earlier: doesn't replace
	want("acme/app", "main", "bbb2", t0.Add(time.Minute))
	push("acme/app", "dev", "ccc3", t0)
	push("acme/web", "main", "ddd4", t0)
	if n := rows(); n != 3 {
		t.Fatalf("%d rows, want one per repository branch (3)", n)
	}
	// Another host's repository of the same name is apart; empty values
	// are ignored.
	if sha, _, _ := db.CIPush(ctx, "ghe.example.test", "acme/app", "main"); sha != "" {
		t.Fatalf("other host's push = %q", sha)
	}
	push("acme/app", "", "eee5", t0)
	push("acme/app", "main", "", t0.Add(time.Hour))
	if n := rows(); n != 3 {
		t.Fatalf("%d rows after empty pushes, want 3", n)
	}

	// Runs that aren't the push's: another branch, a pull request's run
	// on the same head, another repository. The push stays.
	b := CIBounds{Runs: 10, Jobs: 10}
	run := func(id int64, branch, sha, event string) CIRun {
		return CIRun{ID: id, Attempt: 1, Branch: branch, SHA: sha, Event: event, Status: "queued", Created: t0, Updated: t0}
	}
	if err := db.SaveCIRuns(ctx, "github.com", "acme/app", []CIRun{run(1, "dev", "bbb2", "push"), run(2, "main", "bbb2", "pull_request")}, true, t0, b); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveCIRuns(ctx, "github.com", "acme/web", []CIRun{run(3, "main", "bbb2", "push")}, true, t0, b); err != nil {
		t.Fatal(err)
	}
	want("acme/app", "main", "bbb2", t0.Add(time.Minute))
	// The push's run is kept: the push is dropped, the others stay.
	if err := db.SaveCIRuns(ctx, "github.com", "Acme/App", []CIRun{run(4, "main", "BBB2", "push")}, true, t0, b); err != nil {
		t.Fatal(err)
	}
	want("acme/app", "main", "", time.Time{})
	want("acme/app", "dev", "ccc3", t0)
	// DropCIPush drops only the head it names.
	if err := db.DropCIPush(ctx, "github.com", "acme/app", "dev", "other"); err != nil {
		t.Fatal(err)
	}
	want("acme/app", "dev", "ccc3", t0)
	if err := db.DropCIPush(ctx, "github.com", "ACME/app", "dev", "CCC3"); err != nil {
		t.Fatal(err)
	}
	want("acme/app", "dev", "", time.Time{})
	if n := rows(); n != 1 {
		t.Fatalf("%d rows, want acme/web's only", n)
	}
}

func TestCIPullPaths(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	run := func(id int64, path, branch, event string) CIRun {
		return CIRun{ID: id, Name: path, Path: path, Branch: branch, Event: event, Status: "completed", Conclusion: "success", Created: t0, Updated: t0}
	}
	b := CIBounds{Runs: 50, Jobs: 50}
	runs := []CIRun{
		run(1, ".github/workflows/ci.yml", "feat/x", "pull_request"),
		run(2, ".github/workflows/ci.yml", "feat/y", "pull_request"),
		run(3, ".github/workflows/train.yml", "mergepace/train/1", "push"),
		run(4, ".github/workflows/deploy.yml", "main", "push"),
		run(5, "", "feat/z", "pull_request"),
	}
	if err := db.SaveCIRuns(ctx, "github.com", "acme/app", runs, false, t0, b); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveCIRuns(ctx, "github.com", "acme/other", []CIRun{run(9, "other.yml", "main", "pull_request")}, false, t0, b); err != nil {
		t.Fatal(err)
	}
	got, err := db.CIPullPaths(ctx, "GitHub.com", "Acme/App")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".github/workflows/ci.yml", ".github/workflows/train.yml"}; !slices.Equal(got, want) {
		t.Fatalf("pull paths = %v, want %v (not the deploy on main, an empty path or another repository)", got, want)
	}
	if none, err := db.CIPullPaths(ctx, "github.com", "acme/none"); err != nil || len(none) != 0 {
		t.Fatalf("none kept = %v, %v", none, err)
	}
}
