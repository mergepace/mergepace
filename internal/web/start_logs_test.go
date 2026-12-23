package web

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// memStartLogs is a StartLogStore in memory (the database in production),
// with store.DB's rule that a head's first save stands.
type memStartLogs struct {
	*fakeLaunchers
	mu    sync.Mutex
	saved map[string][]store.StartLog
}

func (m *memStartLogs) SaveStartLogs(_ context.Context, repo, head string, logs []store.StartLog, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(repo + "@" + head)
	if _, ok := m.saved[key]; !ok {
		m.saved[key] = logs
	}
	return nil
}

func (m *memStartLogs) StartLogs(_ context.Context, repo, head string) ([]store.StartLog, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	logs, ok := m.saved[strings.ToLower(repo+"@"+head)]
	return logs, ok, nil
}

// startLogsHost is a dispatch host whose pull request #1 has failing CI on
// head, job "test" (attempt 77) with failing test TestA, and a log whose
// failed step printed a token and a private key. Its starts and logs are
// kept in memory.
func startLogsHost(t *testing.T, head string) (*dispatchHost, *memStartLogs) {
	t.Helper()
	h := newDispatchHost(t)
	h.people = true
	log := "2026-12-15T10:00:00.0000000Z ok   example.com/app/a\n" +
		"2026-12-15T10:00:00.0000000Z --- FAIL: TestA (0.01s)\n" +
		"2026-12-15T10:00:00.0000000Z     a_test.go:9: token ghp_abcdefghijklmnopqrstuvwxyz0123456789 refused\n" +
		"2026-12-15T10:00:00.0000000Z -----BEGIN RSA PRIVATE KEY-----\n" +
		"2026-12-15T10:00:00.0000000Z MIIEowIBAAKCAQEAsecretsecret\n" +
		"2026-12-15T10:00:00.0000000Z -----END RSA PRIVATE KEY-----\n" +
		"2026-12-15T10:00:01.0000000Z ##[error]Process completed with exit code 1.\n" +
		"2026-12-15T10:00:02.0000000Z Post job cleanup.\n"
	h.set(func() {
		h.pulls = append(h.pulls, agentPull(1, head, -time.Hour))
		h.bodies[1] = "Closes #101"
		h.extra["runs/"+head] = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
		h.extra["/repos/acme/app/commits/"+head+"/check-runs"] = `{"total_count":1,"check_runs":[{"id":77,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-01T11:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`
		h.extra["/repos/acme/app/check-runs/77/annotations"] = `[{"annotation_level":"failure","title":"TestA","message":"--- FAIL: TestA"}]`
		h.extra["/repos/acme/app/actions/jobs/77/logs"] = log
	})
	h.app.keepAnswer(answer(1, head, github.ChecksFailing, mergerule.ReviewerAgent, false))
	h.app.Router.Quarantine = &memFailedTests{}
	db := &memStartLogs{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, saved: map[string][]store.StartLog{}}
	h.app.Launch.Store = db
	return h, db
}

// #6640: the head a CI fixer would be started for has its failing jobs and
// tests named in the start text (no flaky test known, main green: before,
// nothing read them), and the end of each failing job's log read once and
// saved: a second dispatch run on the same head reads no log again, and
// start_info hands the saved lines to any start on that head, with secrets
// hidden.
func TestFixerGetsFailingJobsAndLogs(t *testing.T) {
	t.Parallel()

	const head = "abc123"
	const logPath = "/repos/acme/app/actions/jobs/77/logs"
	h, _ := startLogsHost(t, head)
	f := h.facts(t)
	if len(f.CIFailing) != 1 || len(f.CIFailing[0].Failed) != 1 || f.CIFailing[0].Failed[0].Name != "test" || strings.Join(f.CIFailing[0].Failed[0].Tests, ",") != "TestA" {
		t.Fatalf("failing %+v, want #1 with job test failing TestA", f.CIFailing)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 10, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}}})
	var reason string
	for _, s := range d.Starts {
		if s.Rule == dispatch.RuleCIFailing {
			reason = s.Reason
		}
	}
	if !strings.Contains(reason, "Failing: `test` (TestA)") {
		t.Fatalf("fixer's start text %q, want it to name job test and TestA; held %+v", reason, d.Held)
	}
	if n := h.read(logPath); n != 1 {
		t.Fatalf("the log was read %d times, want once", n)
	}
	h.facts(t)
	if n := h.read(logPath); n != 1 {
		t.Fatalf("a second run on the same head read the log again (%d reads)", n)
	}

	st := launcher.Start{Repo: "acme/app", ID: "s-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleCIFailing), PR: 1, Head: head}
	// A kept decision that names the failed job puts it in failing_logs,
	// logs or none (#328).
	h.app.queue().mu.Lock()
	h.app.queue().answers.put("acme/app", 1, keptAnswer{ans: mergeAnswer{Repo: "acme/app", PR: 1, Head: head, ciFailed: []github.FailedCheck{{Name: "test (rest)", URL: "https://git.example/job/1"}}}, at: time.Now()})
	h.app.queue().mu.Unlock()
	if got := h.app.startFailingLogs(context.Background(), st); got == nil || got.FailedJob != "test (rest)" || got.FailedURL != "https://git.example/job/1" {
		t.Fatalf("failing_logs %+v, want the failed job's name and link", got)
	}
	for range 2 { // a second start on the same head reads what was saved
		got := h.app.startFailingLogs(context.Background(), st)
		if got == nil || got.Note != failingLogsNote || len(got.Jobs) != 1 || got.Jobs[0].Job != "test" {
			t.Fatalf("failing_logs %+v, want job test's log", got)
		}
		text := strings.Join(got.Jobs[0].Lines, "\n")
		for _, want := range []string{"--- FAIL: TestA (0.01s)", "##[error]Process completed with exit code 1."} {
			if !strings.Contains(text, want) {
				t.Fatalf("lines %q miss %q", text, want)
			}
		}
		for _, secret := range []string{"ghp_", "MIIEow", "Post job cleanup", "2026-12-15T10"} {
			if strings.Contains(text, secret) {
				t.Fatalf("lines %q still hold %q", text, secret)
			}
		}
	}
	if n := h.read(logPath); n != 1 {
		t.Fatalf("start_info read the log (%d reads), want what was saved only", n)
	}
}

// #6640: with no failed-job data (no log, or nothing saved for the head),
// a ci_failing start's failing_logs says so; other starts get none.
func TestStartFailingLogsNone(t *testing.T) {
	t.Parallel()

	h, db := startLogsHost(t, "def456")
	h.set(func() { delete(h.extra, "/repos/acme/app/actions/jobs/77/logs") }) // the job has no log
	if f := h.facts(t); len(f.CIFailing) != 1 {
		t.Fatalf("failing %+v, want #1 still listed for a fixer", f.CIFailing)
	}
	if logs, found, _ := db.StartLogs(context.Background(), "acme/app", "def456"); !found || len(logs) != 0 {
		t.Fatalf("saved %+v (found %v), want an empty save: nothing to read again", logs, found)
	}
	st := launcher.Start{Repo: "acme/app", ID: "s-2", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleCIFailing), PR: 1, Head: "def456"}
	for _, head := range []string{"def456", "0123abcd"} {
		st.Head = head
		if got := h.app.startFailingLogs(context.Background(), st); got == nil || got.Note != noFailingLogsNote || len(got.Jobs) != 0 {
			t.Fatalf("head %s: failing_logs %+v, want the note that there are none", head, got)
		}
	}
	st.Rule = string(dispatch.RuleChanges)
	if got := h.app.startFailingLogs(context.Background(), st); got != nil {
		t.Fatalf("a changes start got failing_logs %+v", got)
	}
}

// #6640: each log line has what looks like a secret hidden, and every line
// of a private key's block, not only its first.
func TestHideLogSecrets(t *testing.T) {
	t.Parallel()

	got := hideLogSecrets([]string{
		"Authorization: Bearer abcdefghijklmnop",
		"export GITHUB_TOKEN=ghs_0123456789abcdefghij",
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		"b3BlbnNzaC1rZXktdjEAAAAA",
		"-----END OPENSSH PRIVATE KEY-----",
		"--- FAIL: TestPlain",
	})
	text := strings.Join(got, "\n")
	for _, secret := range []string{"abcdefghijklmnop", "ghs_0123", "b3BlbnNz", "OPENSSH"} {
		if strings.Contains(text, secret) {
			t.Fatalf("%q still holds %q", text, secret)
		}
	}
	if got[len(got)-1] != "--- FAIL: TestPlain" {
		t.Fatalf("a plain line changed: %q", got[len(got)-1])
	}
}
