package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/settings"
)

// A claim given back because its run stopped calling in (#62) shows on the
// board's history with the reason, and its run is told so in words.
func TestStalledClaimShowsReasonAndTellsTheRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	s := &Server{Events: &events.Log{}, Now: func() time.Time { return now }}
	s.ClaimEvent(lease.StalledKind, lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#3"})
	r := s.Events.Recent("acme/app", 1)
	if len(r) != 1 || r[0].Kind != events.ClaimReleased {
		t.Fatalf("event %+v, want claim_released", r)
	}
	if got := eventText(r[0]); !strings.Contains(got, "given back: the run stopped calling in") {
		t.Errorf("history says %q", got)
	}
	if got := stopSentence(lease.EndStalled, "#3"); !strings.Contains(got, "stopped calling Mergepace") || !strings.Contains(got, "end this run") {
		t.Errorf("the run is told %q", got)
	}
}

// A claim given back because its computer went quiet says that in the
// history, and to its run.
func TestQuietComputersClaimSaysSo(t *testing.T) {
	t.Parallel()
	s := &Server{Events: &events.Log{}, Now: func() time.Time { return time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC) }}
	s.ClaimEvent(lease.ComputerQuietKind, lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#3"})
	r := s.Events.Recent("acme/app", 1)
	if len(r) != 1 || r[0].Kind != events.ClaimReleased {
		t.Fatalf("event %+v, want claim_released", r)
	}
	if got := eventText(r[0]); !strings.HasSuffix(got, "given back: its computer went quiet") {
		t.Errorf("history says %q", got)
	}
	if got := stopSentence(lease.EndComputerQuiet, "#3"); !strings.Contains(got, "computer went quiet") || !strings.Contains(got, "end this run") {
		t.Errorf("the run is told %q", got)
	}
}

// A repository that gives a claim back after a quiet time shorter than the
// claim (#62) tells its agents to renew at least every half of it; by
// default the renew line is unchanged.
func TestClaimInstructionsFollowTheQuietTime(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	claim := func(task string) string {
		t.Helper()
		code, out := post(t, srv.URL+"/api/v1/claim", "tok", `{"repo":"acme/app","agent":"b-`+task[1:]+`","task":"`+task+`","paths":["`+task[1:]+`.go"]}`)
		text, _ := out["instructions"].(string)
		if code != http.StatusOK || out["status"] != "assigned" {
			t.Fatalf("claim %s: %d %v", task, code, out)
		}
		return text
	}
	st := settings.From("acme/app", app.Settings.Base)
	st.ClaimMinutes = 120
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if text := claim("#5"); !strings.HasSuffix(text, renewText(120)) {
		t.Fatalf("default: %q; want %q", text, renewText(120))
	}
	st.QuietMinutes = 30
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	want := "Your claim lasts 120 minutes, but is given back after 30 minutes without a call from you: renew it at least every 15 minutes while you work."
	if text := claim("#6"); !strings.HasSuffix(text, want) {
		t.Fatalf("quiet 30: %q; want %q", text, want)
	}
	if got := quietRenewText(120, 120); got != renewText(120) {
		t.Errorf("quiet as long as the claim: %q", got)
	}
}
