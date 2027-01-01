package setupcheck

import (
	"context"
	evlog "github.com/mergepace/mergepace/internal/events"
	"strings"
	"testing"
	"time"
)

func TestFactsFromSettingsAndEvents(t *testing.T) {
	log := &evlog.Log{}
	log.Add(evlog.Event{At: runAt.Add(-3 * time.Minute), Repo: "acme/a", Kind: evlog.PROpened, PR: 1, Agent: "octo"})
	log.Add(evlog.Event{At: runAt.Add(-2 * time.Minute), Repo: "acme/a", Kind: evlog.ClaimGranted, Agent: "octo/builder-1", Task: "#4"})
	log.Add(evlog.Event{At: runAt.Add(-time.Minute), Repo: "acme/a", Kind: evlog.ClaimExpired, Agent: "octo/builder-9", Task: "#5"})
	log.Add(evlog.Event{At: runAt.Add(-5 * time.Minute), Repo: "acme/a", Kind: evlog.ModeChanged, Agent: "starter", Detail: "full watch_only"})
	log.Add(evlog.Event{At: runAt.Add(-4 * time.Minute), Repo: "acme/a", Kind: evlog.ModeChanged, Agent: "octo", Detail: "watch_only full"})
	ev := LogEvents{Log: log, StartedBy: "starter"}
	if got := ev.StartedAt("acme/a"); !got.Equal(runAt.Add(-5 * time.Minute)) {
		t.Fatalf("StartedAt %v", got)
	}
	if got := ev.LastEvent("acme/a"); !got.Equal(runAt.Add(-3 * time.Minute)) {
		t.Fatalf("LastEvent %v", got)
	}
	if a, at := ev.LastAgent("ACME/A"); a != "octo/builder-1" || !at.Equal(runAt.Add(-2*time.Minute)) {
		t.Fatalf("LastAgent %q %v", a, at)
	}
	if a, at := ev.LastAgent("acme/none"); a != "" || !at.IsZero() {
		t.Fatalf("LastAgent with no events: %q %v", a, at)
	}

	h := &fakeHost{repos: []string{"acme/a"}}
	r := &Runner{Host: h, Events: ev, Usage: fakeUsage{usageRuns(20, 20, 20, false)}, Settings: fakeSettings{}, Now: func() time.Time { return runAt }}
	rows, err := r.Refresh(context.Background(), "acme/a")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.State != Done {
			t.Errorf("%s: %s %q", row.Key, row.State, row.Detail)
		}
	}
	if got := rows[6].Detail; !strings.Contains(got, "octo/builder-1") || !strings.Contains(got, "2 minutes ago") {
		t.Errorf("agent row %q", got)
	}
	if got := rows[1].Detail; !strings.Contains(got, `"Mergepace"`) {
		t.Errorf("check row %q should name the check", got)
	}
}

// #343: the open security alerts count is kept on the alerts row of the
// latest result, after a round and after Refresh, and read back from it
// (AlertsOf) on another server copy too: the one copy of the count.
func TestAlertsCountKeptInTheLatestRows(t *testing.T) {
	t.Parallel()
	h := &fakeHost{repos: []string{"acme/a", "acme/off"}, open: map[string]int{"acme/a": 3}, off: map[string]bool{"acme/off": true}}
	now := runAt
	db := &fakeSaved{m: map[string]Result{}}
	r := &Runner{Host: h, Settings: fakeSettings{}, Saved: db, Now: func() time.Time { return now }}
	alerts := func(r *Runner, repo string) (AlertsState, int) {
		t.Helper()
		rows, _, ok := r.Latest(repo)
		if !ok {
			t.Fatalf("%s not checked", repo)
		}
		return AlertsOf(rows)
	}
	if st, n := AlertsOf(nil); st != AlertsNotKnown || n != 0 {
		t.Fatalf("before any check: %v %d", st, n)
	}
	runRounds(t, r, 2)
	if st, n := alerts(r, "acme/a"); st != AlertsOn || n != 3 {
		t.Fatalf("after a round: %v %d, want on with 3", st, n)
	}
	if st, _ := alerts(r, "acme/off"); st != AlertsOff {
		t.Fatalf("alerts off: %v", st)
	}
	h.mu.Lock()
	h.open["acme/a"] = AlertsCountMax
	h.mu.Unlock()
	now = now.Add(time.Minute)
	if _, err := r.Refresh(context.Background(), "acme/a"); err != nil {
		t.Fatal(err)
	}
	if st, n := alerts(r, "acme/a"); st != AlertsOn || n != AlertsCountMax {
		t.Fatalf("after Refresh: %v %d, want on with %d", st, n, AlertsCountMax)
	}
	// Another copy that ran nothing reads the same count from Saved.
	other := &Runner{Host: &fakeHost{}, Saved: db, Now: func() time.Time { return now }}
	if st, n := alerts(other, "acme/a"); st != AlertsOn || n != AlertsCountMax {
		t.Fatalf("another copy: %v %d", st, n)
	}
}

// AlertsOf: a row that couldn't be read, or a problem, is never a count.
func TestAlertsOfUnknownRow(t *testing.T) {
	t.Parallel()
	for _, st := range []State{Unknown, Problem, ""} {
		if got, n := AlertsOf([]Row{{Key: KeyAlerts, State: st, Count: 5}}); got != AlertsNotKnown || n != 0 {
			t.Errorf("state %q: %v %d", st, got, n)
		}
	}
	if got, n := AlertsOf([]Row{{Key: KeyTests, State: Done, Count: 5}}); got != AlertsNotKnown || n != 0 {
		t.Errorf("another row: %v %d", got, n)
	}
}

type fakeUsage struct{ u UsageFacts }

func (f fakeUsage) UsageRuns(string) UsageFacts { return f.u }

// Without the usage input the row is unknown; with it, the row reads what
// the input gives for that repository.
func TestUsageInputFillsTheRow(t *testing.T) {
	t.Parallel()
	h := &fakeHost{repos: []string{"acme/a"}}
	r := &Runner{Host: h, Settings: fakeSettings{}, Now: func() time.Time { return runAt }}
	rows, err := r.Refresh(context.Background(), "acme/a")
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[7]; got.Key != KeyUsageReport || got.State != Unknown {
		t.Fatalf("without the input: %+v, want unknown", got)
	}
	r = &Runner{Host: h, Settings: fakeSettings{}, Usage: fakeUsage{usageRuns(20, 12, 0, false)}, Now: func() time.Time { return runAt }}
	rows, err = r.Refresh(context.Background(), "acme/a")
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[7]; got.State != Problem || got.Problem != "usage_missing" || !strings.Contains(got.Detail, "8 of 20") {
		t.Fatalf("with the input: %+v, want the 8 of 20 problem", got)
	}
}

func TestRunnerAsksDeployWorkflowOncePerCheck(t *testing.T) {
	t.Parallel()
	calls := 0
	r := &Runner{Host: &fakeHost{repos: []string{"acme/a"}}, Now: func() time.Time { return runAt },
		DeployWorkflow: func(context.Context, string) (string, Check) { calls++; return "missing.yml", No }}
	rows, err := r.Refresh(context.Background(), "acme/a")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("asked %d times, want 1", calls)
	}
	found := false
	for _, row := range rows {
		if row.Key == KeyDeployWorkflow && row.State == Problem {
			found = true
		}
	}
	if !found {
		t.Error("no deploy workflow problem row")
	}
}
