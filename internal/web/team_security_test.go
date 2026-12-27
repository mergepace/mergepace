package web

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/team"
)

// While the security reviewer is on, "What this repository needs" says so
// when no agent starts it, and the cost shows its starts; quiet when off.
func TestSecurityMissing(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	if got := securityMissing("acme/app", cfg, nil); len(got) != 0 {
		t.Fatalf("security off: %+v", got)
	}
	cfg.Security = config.SecurityRiskyMerges
	got := securityMissing("acme/app", cfg, nil)
	if len(got) != 1 || !strings.HasPrefix(got[0].Text, "Security check after merging") {
		t.Fatalf("on with no agent: %+v", got)
	}
	sec := launcher.Launcher{ID: "s", Repo: "acme/app", Kind: "claude_code", Role: launcher.RoleSecurity, RunsAs: "octo"}
	if got := securityMissing("acme/app", cfg, []launcher.Launcher{sec}); len(got) != 0 {
		t.Fatalf("an agent: %+v", got)
	}
	if got := teamCost(team.FullTeam, cfg); !slices.Contains(got, "Security check after merging: one start after a merge that touched risky files, at most 1 at a time.") {
		t.Fatalf("the cost doesn't show the security reviewer: %v", got)
	}
	cfg.Security = config.SecurityWeekly
	if got := teamCost(team.FullTeam, cfg); !slices.Contains(got, "Security check after merging: up to 1 start a week.") {
		t.Fatalf("the cost doesn't show weekly: %v", got)
	}
}

// The security reviewer's facts come from the saved starts and the kept
// merge events; a start record that can't be read, or no database, starts
// none (fail closed).
func TestSecurityFacts(t *testing.T) {
	t.Parallel()
	const repo = "acme/app"
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	started := now.Add(-3 * 24 * time.Hour)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	db.starts = []launcher.Start{
		{Repo: repo, ID: "s-sec", Role: launcher.RoleSecurity, Rule: string(dispatch.RuleSecurity), At: started, Result: launcher.ResultSent},
		{Repo: repo, ID: "s-qa", Role: launcher.RoleQA, Rule: string(dispatch.RuleQA), At: now.Add(-time.Hour), Result: launcher.ResultSent},
	}
	app := &Server{Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	app.Launch.Store = db
	evs := []events.Event{
		{Repo: repo, Kind: events.PRMerged, At: now.Add(-2 * time.Hour)},
		{Repo: repo, Kind: events.RiskyMerged, At: now.Add(-30 * time.Minute)},
		{Repo: repo, Kind: events.RiskyMerged, At: now.Add(-20 * 24 * time.Hour)}, // older than the lookback
	}
	var f dispatch.RepoFacts
	app.securityFacts(context.Background(), repo, &f, evs)
	if f.SecurityUnread || !f.SecurityLast.Equal(started) || !f.SecurityRiskyAt.Equal(now.Add(-30*time.Minute)) || !f.SecurityMergedAt.Equal(now.Add(-2*time.Hour)) {
		t.Fatalf("facts %+v", f)
	}
	var none dispatch.RepoFacts
	(&Server{Now: func() time.Time { return now }}).securityFacts(context.Background(), repo, &none, evs)
	if !none.SecurityUnread {
		t.Fatal("no database: the facts must count as unread")
	}
}
