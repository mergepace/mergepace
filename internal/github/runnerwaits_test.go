package github

import (
	"encoding/json"
	"testing"
	"time"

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
	if wait, ok := pace.MedianWait(appendWaits(nil, jobs), now); !ok || wait != 20*time.Minute {
		t.Errorf("median wait %v, %v; want 20 minutes", wait, ok)
	}
}
