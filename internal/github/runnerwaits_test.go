package github

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/pace"
)

// A job that never needed a machine says nothing about the wait for one: the
// code host lists it as started the moment it was created. Counted as "no
// wait", a few of them hid 40-minute queues from the pace.
func TestWaitsLeaveOutJobsThatNeededNoMachine(t *testing.T) {
	t.Parallel()
	const at, later = `"2026-11-17T12:00:00Z"`, `"2026-11-17T12:14:00Z"`
	for _, c := range []struct {
		name, job string
		counts    bool
	}{
		{"skipped", `{"status":"completed","conclusion":"skipped","created_at":` + at + `,"started_at":` + at + `}`, false},
		{"cancelled before a machine took it", `{"status":"completed","conclusion":"cancelled","created_at":` + at + `,"started_at":` + at + `}`, false},
		{"cancelled while it ran", `{"status":"completed","conclusion":"cancelled","created_at":` + at + `,"started_at":` + later + `}`, true},
		{"passed with no wait", `{"status":"completed","conclusion":"success","created_at":` + at + `,"started_at":` + at + `}`, true},
		{"failed", `{"status":"completed","conclusion":"failure","created_at":` + at + `,"started_at":` + later + `}`, true},
		{"still queued", `{"status":"queued","created_at":` + at + `,"started_at":` + at + `}`, true},
	} {
		var j CIJob
		if err := json.Unmarshal([]byte(c.job), &j); err != nil {
			t.Fatal(err)
		}
		if got := len(appendWaits(nil, []CIJob{j})) == 1; got != c.counts {
			t.Errorf("%s: counted %v, want %v", c.name, got, c.counts)
		}
	}
}

// The case seen on a busy repository: more skipped jobs than queued ones.
func TestSkippedJobsDontHideAQueue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 20, 0, 0, time.UTC)
	queued, skipped := now.Add(-20*time.Minute), now.Add(-15*time.Minute)
	jobs := []CIJob{{Status: "queued", CreatedAt: queued}, {Status: "queued", CreatedAt: queued}}
	for range 3 {
		jobs = append(jobs, CIJob{Status: "completed", Conclusion: "skipped", CreatedAt: skipped, StartedAt: &skipped})
	}
	if wait, ok := pace.RunnerWaitOf(appendWaits(nil, jobs), now); !ok || wait != 20*time.Minute {
		t.Errorf("median wait %v, %v; want 20 minutes", wait, ok)
	}
}

// Jobs that need the same labels, in any order or case, wait in one line.
func TestWaitsNameTheRunnerKind(t *testing.T) {
	t.Parallel()
	var j CIJob
	if err := json.Unmarshal([]byte(`{"status":"queued","created_at":"2026-11-17T12:00:00Z","labels":["self-hosted","Linux"]}`), &j); err != nil {
		t.Fatal(err)
	}
	same := CIJob{Status: "queued", CreatedAt: j.CreatedAt, Labels: []string{"linux", "self-hosted"}}
	got := appendWaits(nil, []CIJob{j, same, {Status: "queued", CreatedAt: j.CreatedAt}})
	if got[0].Kind != "linux,self-hosted" || got[1].Kind != got[0].Kind || got[2].Kind != "" {
		t.Errorf("kinds %q, %q, %q", got[0].Kind, got[1].Kind, got[2].Kind)
	}
	if j.Labels[0] != "self-hosted" {
		t.Errorf("the job's own labels changed: %q", j.Labels)
	}
}

// A run older than the window whose jobs still wait is read too, from the
// kept runs: they are the longest waits. A finished one that old isn't, nor
// one older than pace.RunnerQueuedWindow.
func TestOldRunsThatStillWaitCount(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	feed := &memFeed{}
	c := &Client{Now: func() time.Time { return now }}
	c.KeepRuns(feed)
	ctx := context.Background()
	var all []Run
	add := func(id int64, ago time.Duration, status string) {
		all = append(all, Run{ID: id, RunAttempt: 1, Status: status, CreatedAt: now.Add(-ago)})
		if err := feed.SaveJobs(ctx, "o/r", []CIJob{{ID: id, RunID: id, RunAttempt: 1, Status: "queued", CreatedAt: now.Add(-ago)}}, true, now); err != nil {
			t.Fatal(err)
		}
	}
	add(1, 5*time.Minute, "in_progress")
	add(2, 50*time.Minute, "queued")
	add(3, 50*time.Minute, "completed")
	add(4, 3*time.Hour, "queued")
	got, ok := c.feedWaits(ctx, "o", "r", all, now.Add(-pace.RunnerWaitWindow))
	if !ok || len(got) != 2 || !got[1].Created.Equal(now.Add(-50*time.Minute)) {
		t.Fatalf("waits %+v, %v; want those of runs 1 and 2", got, ok)
	}
}

// Without job events GitHub is read: the same old runs count, and a finished
// one costs no call.
func TestOldRunsThatStillWaitAreReadWithoutEvents(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	host := &ciHost{}
	srv := githubtest.NewServer(t, host)
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: func() time.Time { return now }}
	run := func(id int64, ago time.Duration, status string) Run {
		return Run{ID: id, RunAttempt: 1, Status: status, CreatedAt: now.Add(-ago)}
	}
	job := func(id int64, ago time.Duration) CIJob {
		return CIJob{ID: id, RunID: id, RunAttempt: 1, Status: "queued", CreatedAt: now.Add(-ago)}
	}
	host.set([]Run{run(1, 5*time.Minute, "in_progress"), run(2, 50*time.Minute, "queued"), run(3, 50*time.Minute, "completed")},
		[]CIJob{job(1, 5*time.Minute), job(2, 50*time.Minute), job(3, 50*time.Minute)})
	got, err := c.RunnerWaits(context.Background(), "o", "r", now.Add(-pace.RunnerWaitWindow))
	if err != nil || len(got) != 2 || !got[1].Created.Equal(now.Add(-50*time.Minute)) {
		t.Fatalf("waits %+v, %v; want those of runs 1 and 2", got, err)
	}
	if host.count() != 3 {
		t.Errorf("%d calls, want 3: the runs, and the jobs of two", host.count())
	}
}
