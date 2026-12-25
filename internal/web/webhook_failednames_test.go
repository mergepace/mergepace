package web

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// memFailedNames is a FailedNamesStore in memory (#26), on a launcher
// store with none saved.
type memFailedNames struct {
	*fakeLaunchers
	mu   sync.Mutex
	jobs []events.FailedJob
	runs []events.FailedRun // as SaveFailedRun was given them: Names empty
	read []events.FailedRun // what FailedRuns answers
	fail bool
}

func newMemFailedNames(read ...events.FailedRun) *memFailedNames {
	return &memFailedNames{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, read: read}
}

func (m *memFailedNames) SaveFailedJob(_ context.Context, repo string, j events.FailedJob, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if repo != "acme/app" {
		return errors.New("another repository")
	}
	m.jobs = append(m.jobs, j)
	return nil
}

func (m *memFailedNames) SaveFailedRun(_ context.Context, repo string, runID int64, attempt int, sha, name string, prs []int, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, pr := range prs {
		m.runs = append(m.runs, events.FailedRun{PR: pr, Run: name, SHA: sha, At: at, Count: int(runID)*10 + attempt})
	}
	return nil
}

func (m *memFailedNames) FailedRuns(_ context.Context, repo string, pr int) ([]events.FailedRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("database down")
	}
	var out []events.FailedRun
	for _, r := range m.read {
		if r.PR == pr {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memFailedNames) saved() ([]events.FailedJob, []events.FailedRun) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.jobs), slices.Clone(m.runs)
}

// A failed job's delivery saves its name for its commit, and a failed
// run's saves the run for each of its pull requests; a job or run that
// passed, was cancelled or hasn't finished saves nothing (#26).
func TestWebhookSavesFailedNames(t *testing.T) {
	t.Parallel()
	st := newMemFailedNames()
	w := newWebTest(t, withServer(func(s *Server) {
		s.WebhookSecret = "s3cret"
		s.Launch.Store = st
	}))
	job := func(id int, action, conclusion string) string {
		return `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_job":{"id":` + itoa(id) + `,"run_id":9,"run_attempt":2,"head_sha":"abc123","name":"unit tests","status":"completed","conclusion":"` + conclusion + `"}}`
	}
	run := func(id int, conclusion string) string {
		return `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":` + itoa(id) + `,"name":"CI","head_branch":"feat","event":"pull_request","head_sha":"abc123","conclusion":"` + conclusion + `","run_attempt":2,"pull_requests":[{"number":12}]}}`
	}
	deliverOK(t, w.Srv.URL, "workflow_job", job(1, "completed", "failure"))
	deliverOK(t, w.Srv.URL, "workflow_job", job(2, "completed", "success"))
	deliverOK(t, w.Srv.URL, "workflow_job", job(3, "completed", "cancelled"))
	deliverOK(t, w.Srv.URL, "workflow_job", job(4, "in_progress", ""))
	deliverOK(t, w.Srv.URL, "workflow_run", run(9, "failure"))
	deliverOK(t, w.Srv.URL, "workflow_run", run(10, "success"))
	deliverOK(t, w.Srv.URL, "workflow_run", run(11, "cancelled"))
	settleBackground(t, w.App)
	jobs, runs := st.saved()
	if want := []events.FailedJob{{ID: 1, RunID: 9, Attempt: 2, SHA: "abc123", Name: "unit tests"}}; !slices.Equal(jobs, want) {
		t.Errorf("jobs saved: %+v, want %+v", jobs, want)
	}
	if len(runs) != 1 || runs[0].PR != 12 || runs[0].Run != "CI" || runs[0].SHA != "abc123" || runs[0].Count != 92 {
		t.Errorf("runs saved: %+v", runs)
	}
}
