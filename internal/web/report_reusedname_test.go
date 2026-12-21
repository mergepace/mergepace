package web

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/replay"
)

func reusedNameServer(now time.Time, jobs map[string]*job) (*Server, *[]*job) {
	var started []*job
	s := &Server{jobs: jobs, Now: func() time.Time { return now }, MaxRunning: 5, RepoIDs: &github.RepoIDs{}}
	s.runReport = func(j *job) { started = append(started, j) }
	return s, &started
}

// A new repository that took an old repository's name (a new ID) starts
// with no saved Report: the old one's numbers are never shown (#104).
func TestReportOfReusedNameIsNotTheOldRepositorys(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	old := &job{ID: "old", Repo: "acme/app", Days: 3, rid: "1", Started: now.Add(-time.Minute), Done: true,
		Report: &replay.Report{PullsMerged: 400, From: now.Add(-72 * time.Hour), To: now.Add(-time.Minute)}}
	s, started := reusedNameServer(now, map[string]*job{"old": old})
	s.RepoIDs.Set("acme/app", "2") // the new repository

	c, ok, _ := s.latestOrStart("acme/app", 3, true)
	if c.Report != nil && c.Report.PullsMerged == 400 {
		t.Fatalf("the old repository's report was shown: %+v", c.Report)
	}
	if !ok || c.Done || len(*started) != 1 || (*started)[0].rid != "2" {
		t.Fatalf("want one new read for ID 2 shown as reading, got ok=%v done=%v started=%d", ok, c.Done, len(*started))
	}

	// The same repository (same ID) keeps its report.
	s2, started2 := reusedNameServer(now, map[string]*job{"old": old})
	s2.RepoIDs.Set("acme/app", "1")
	c, _, _ = s2.latestOrStart("acme/app", 3, true)
	if c.Report == nil || c.Report.PullsMerged != 400 || len(*started2) != 0 {
		t.Fatalf("the repository's own report should show without a read: %+v, %d reads", c.Report, len(*started2))
	}
}

// A report that ended before its period began is never shown as current:
// it is read again.
func TestOutdatedReportIsReadAgain(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	weeks := now.Add(-5 * 7 * 24 * time.Hour)
	j := &job{ID: "a", Repo: "acme/app", Days: 3, Started: now.Add(-time.Minute), Done: true,
		Report: &replay.Report{PullsMerged: 400, From: weeks.Add(-72 * time.Hour), To: weeks}}
	s, started := reusedNameServer(now, map[string]*job{"a": j})

	c, _, _ := s.latestOrStart("acme/app", 3, true)
	if c.Report != nil && c.Report.PullsMerged == 400 {
		t.Fatalf("an outdated report was shown as current")
	}
	if len(*started) != 1 {
		t.Fatalf("want one new read, got %d", len(*started))
	}
}

// The shared row is kept under the name and ID, so another repository with
// the name doesn't find it.
func TestSharedRepoKeyHoldsTheID(t *testing.T) {
	t.Parallel()

	if got := sharedRepoKey("acme/app", ""); got != "acme/app" {
		t.Fatalf("no ID: %q", got)
	}
	repo, rid := splitSharedRepoKey(sharedRepoKey("acme/app", "42"))
	if repo != "acme/app" || rid != "42" {
		t.Fatalf("split: %q %q", repo, rid)
	}
}
