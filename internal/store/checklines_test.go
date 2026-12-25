package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/stats"
)

var checkMerged = time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC)

// checkDays saves 29 days of repo's numbers around live's day: the wait for
// the reviewer agent is before on the 14 days before and after on the 14
// after, with one merge a day by an agent (and one by an account, which the
// Report leaves out).
func checkDays(t *testing.T, db *DB, repo string, live time.Time, before, after int64) {
	t.Helper()
	d0 := live.UTC().Truncate(24 * time.Hour)
	var rows []StatsDay
	for i := -learn.CheckDays; i <= learn.CheckDays; i++ {
		day := d0.AddDate(0, 0, i)
		wait := before
		if i > 0 {
			wait = after
		}
		rows = append(rows,
			StatsDay{Repo: repo, Day: day, Parts: map[string]StatsDayPart{stats.PartReviewAgent: {Seconds: wait, Starts: 1}}, ComputedAt: day},
			StatsDay{Repo: repo, Day: day, Agent: "builder", Merged: 1, ComputedAt: day},
			StatsDay{Repo: repo, Day: day, Agent: "someone", Account: true, Merged: 5, ComputedAt: day})
	}
	if err := db.SaveStats(context.Background(), repo, StatsRows{Days: rows}); err != nil {
		t.Fatal(err)
	}
}

// A Check line, its issue's merged pull request and 29 days of numbers give
// the improver start after the answer is due one answer, and the one after
// it none; a line whose issue has no merge, or another repository's, gives
// nothing (#915).
func TestCheckAnswers(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	repo := "acme/app"
	for issue, c := range map[int]learn.Check{
		7: {Number: learn.NumberReviewerWait, Down: true},
		8: {Number: learn.NumberMerged},
		9: {Number: learn.NumberTaskTime, Down: true}, // never merged
	} {
		if err := db.SaveCheckLine(ctx, "Acme/App", issue, c, checkMerged); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveCheckLine(ctx, "acme/other", 7, learn.Check{Number: learn.NumberMerged}, checkMerged); err != nil {
		t.Fatal(err)
	}
	if err := db.AddEvents(ctx, []events.Event{
		{At: checkMerged, Repo: "Acme/App", Kind: events.PRMerged, PR: 70, Task: "#7"},
		{At: checkMerged.Add(48 * time.Hour), Repo: repo, Kind: events.PRMerged, PR: 71, Task: "#7"}, // a later one: the first counts
		{At: checkMerged, Repo: repo, Kind: events.PRMerged, PR: 80, Task: "#8"},
		{At: checkMerged.AddDate(0, 0, -3), Repo: repo, Kind: events.MergeFailed, PR: 5},
		{At: checkMerged.AddDate(0, 0, -3).Add(time.Hour), Repo: repo, Kind: events.MergeFailed, PR: 5},
	}, checkMerged); err != nil {
		t.Fatal(err)
	}
	checkDays(t, db, repo, checkMerged, 100, 60)

	due := learn.CheckDue(checkMerged)
	prev, now := due.Add(-6*time.Hour), due.Add(time.Hour)
	got, err := db.CheckAnswers(ctx, repo, prev, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("answers: %+v", got)
	}
	wait, merged := got[0], got[1]
	if wait.Ref != "#7" || wait.Answer != learn.CheckBetter || wait.Before != 100 || wait.After != 60 || wait.BeforeDays != 14 || wait.AfterDays != 14 {
		t.Fatalf("reviewer wait: %+v", wait)
	}
	// Only the agents' merges count, as on the Report: one a day.
	if merged.Ref != "#8" || merged.Answer != learn.CheckNoChange || merged.Before != 1 || merged.After != 1 {
		t.Fatalf("merged: %+v", merged)
	}
	if w := learn.CheckWords(wait); w == "" {
		t.Fatal("no words")
	}

	// The next improver start gets none: each answer is given once.
	if got, err := db.CheckAnswers(ctx, repo, now, now.Add(6*time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("again: %+v %v", got, err)
	}
	// Nor did the one before it was due.
	if got, err := db.CheckAnswers(ctx, repo, prev.Add(-6*time.Hour), prev); err != nil || len(got) != 0 {
		t.Fatalf("early: %+v %v", got, err)
	}
}

// Live is the first deploy after the merge, where Mergepace saw one: the
// answer comes 14 days after that, not after the merge.
func TestCheckAnswersAfterDeploy(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	repo := "acme/app"
	deployed := checkMerged.Add(3 * 24 * time.Hour)
	if err := db.SaveCheckLine(ctx, repo, 7, learn.Check{Number: learn.NumberRefused, Down: true}, checkMerged); err != nil {
		t.Fatal(err)
	}
	if err := db.AddEvents(ctx, []events.Event{
		{At: checkMerged.Add(-time.Hour), Repo: repo, Kind: events.Deployed, Detail: "aaaaaaaaaaaa"}, // before the merge
		{At: checkMerged, Repo: repo, Kind: events.PRMerged, PR: 70, Task: "#7"},
		{At: deployed, Repo: repo, Kind: events.Deployed, Detail: "bbbbbbbbbbbb"},
		{At: deployed.Add(time.Hour), Repo: repo, Kind: events.Deployed, Detail: "cccccccccccc"},
		{At: deployed.AddDate(0, 0, -2), Repo: repo, Kind: events.MergeFailed, PR: 5},
		{At: deployed.AddDate(0, 0, -2).Add(time.Hour), Repo: repo, Kind: events.MergeFailed, PR: 6},
	}, checkMerged); err != nil {
		t.Fatal(err)
	}
	checkDays(t, db, repo, deployed, 1, 1)

	if got, err := db.CheckAnswers(ctx, repo, learn.CheckDue(checkMerged).Add(-time.Hour), learn.CheckDue(checkMerged)); err != nil || len(got) != 0 {
		t.Fatalf("due from the merge: %+v %v", got, err)
	}
	due := learn.CheckDue(deployed)
	got, err := db.CheckAnswers(ctx, repo, due.Add(-time.Hour), due)
	if err != nil || len(got) != 1 {
		t.Fatalf("due from the deploy: %+v %v", got, err)
	}
	// Two refused merges on one day before, none on the others: 2/14.
	if r := got[0]; r.Number != learn.NumberRefused || r.BeforeDays != 14 || r.Before != 2.0/14 || r.After != 0 || r.Answer != learn.CheckBetter {
		t.Fatalf("refused: %+v", r)
	}
}

// A line dropped is no longer answered; a line saved again replaces the
// one before; a line that names no number of the Report isn't saved; and
// the oldest past the limit go.
func TestCheckLinesSaveAndForget(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	repo := "acme/app"
	if err := db.SaveCheckLine(ctx, repo, 7, learn.Check{Number: "lines of code"}, checkMerged); err == nil {
		t.Fatal("an unknown number was saved")
	}
	if err := db.SaveCheckLine(ctx, repo, 7, learn.Check{Number: learn.NumberMerged}, checkMerged); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveCheckLine(ctx, repo, 7, learn.Check{Number: learn.NumberReviewerWait, Down: true}, checkMerged.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.AddEvents(ctx, []events.Event{{At: checkMerged, Repo: repo, Kind: events.PRMerged, PR: 70, Task: "#7"}}, checkMerged); err != nil {
		t.Fatal(err)
	}
	checkDays(t, db, repo, checkMerged, 100, 60)
	due := learn.CheckDue(checkMerged)
	got, err := db.CheckAnswers(ctx, repo, due.Add(-time.Hour), due)
	if err != nil || len(got) != 1 || got[0].Number != learn.NumberReviewerWait || !got[0].Down {
		t.Fatalf("replaced: %+v %v", got, err)
	}
	if err := db.ForgetCheckLine(ctx, "ACME/app", 7); err != nil {
		t.Fatal(err)
	}
	if got, err := db.CheckAnswers(ctx, repo, due.Add(-time.Hour), due); err != nil || len(got) != 0 {
		t.Fatalf("forgotten: %+v %v", got, err)
	}

	for i := 1; i <= checkLinesKeep+2; i++ {
		if err := db.SaveCheckLine(ctx, repo, 1000+i, learn.Check{Number: learn.NumberMerged}, checkMerged.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var oldest int
	if err := db.pool.QueryRow(ctx, `SELECT count(*), min(issue) FROM check_lines WHERE repo = $1`, repo).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != checkLinesKeep || oldest != 1003 {
		t.Fatalf("kept %d lines from #%d", n, oldest)
	}
}
