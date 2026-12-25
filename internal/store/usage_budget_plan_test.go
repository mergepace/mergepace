package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/usage"
)

func TestPlanReportsOwnAndSharedLevels(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	used := 97.0
	plan := []usage.PlanWindow{{Window: usage.FiveHourWindow, UsedPercent: &used, ResetsAt: at.Add(time.Hour).Format(time.RFC3339)}}
	for _, c := range []struct{ repo, id, start string }{
		{"acme/app", "r-1", "s-1"}, {"acme/other", "r-2", "s-2"}, {"zed/app", "r-3", "s-3"}, {"acme/app", "r-4", ""},
	} {
		r := usage.Report{Repo: c.repo, ReportID: c.id, StartID: c.start, Kind: "final", Plan: plan, Tokens: usage.Tokens{Read: num(1)}}
		if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: at}); err != nil {
			t.Fatalf("report %s: %v", c.id, err)
		}
	}
	names := func(list []UsageReport) []string {
		var out []string
		for _, u := range list {
			out = append(out, u.Report.ReportID)
		}
		return out
	}
	own, err := db.PlanReports(ctx, "acme/app", nil, at.Add(-time.Hour))
	if err != nil || strings.Join(names(own), ",") != "r-1" {
		t.Fatalf("own reports: %v, %v; want r-1 only (a report with no start ID holds nothing)", names(own), err)
	}
	org, err := db.PlanReports(ctx, "acme/app", []BudgetLevel{{Kind: BudgetOrg, Key: "github.com:1"}}, at.Add(-time.Hour))
	if err != nil || len(org) != 2 {
		t.Fatalf("with the organization: %v, %v; want acme's two", names(org), err)
	}
	if old, _ := db.PlanReports(ctx, "acme/app", nil, at.Add(time.Hour)); len(old) != 0 {
		t.Errorf("reports older than since were read: %v", names(old))
	}
}

// TestPlanReportsAfterRename: a plan report of a run started before its
// repository was renamed still holds it as its own (named as it is now),
// and holds its organization's and project's other repositories after the
// organization is renamed too.
func TestPlanReportsAfterRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addProjects(t, db, projectOne, "acme/app")
	addRepo(t, db, "acme/app", "7")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme')`); err != nil {
		t.Fatal(err)
	}
	if r := reserveIn(t, db, ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{repoBudgetOf("7", 10000)}, Now: at},
		ReserveItem{StartID: "s-d1", Kind: usage.ReserveTask, HighEnd: 300}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	used := 97.0
	plan := []usage.PlanWindow{{Window: usage.FiveHourWindow, UsedPercent: &used, ResetsAt: at.Add(time.Hour).Format(time.RFC3339)}}
	rep := usage.Report{Repo: "acme/app", ReportID: "r-p1", StartID: "s-d1", Kind: "final", Plan: plan, Tokens: usage.Tokens{Read: num(1)}}
	if _, _, err := db.AddUsageReport(ctx, rep, UsageMeta{ReceivedAt: at}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "7", "acme/web"); err != nil {
		t.Fatal(err)
	}
	own, err := db.PlanReports(ctx, "acme/web", nil, at.Add(-time.Hour))
	if err != nil || len(own) != 1 || own[0].Report.Repo != "acme/web" {
		t.Fatalf("own plan reports after the rename: %+v, %v; want r-p1 named acme/web", own, err)
	}
	// The organization is renamed too; another of its repositories.
	if _, err := db.pool.Exec(ctx, `UPDATE host_owners SET owner_login = 'acme-labs'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "7", "acme-labs/web"); err != nil {
		t.Fatal(err)
	}
	for _, l := range []BudgetLevel{{Kind: BudgetOrg, Key: "github.com:1"}} {
		got, err := db.PlanReports(ctx, "acme-labs/api", []BudgetLevel{l}, at.Add(-time.Hour))
		if err != nil || len(got) != 1 || got[0].Report.Repo != "acme/app" {
			t.Errorf("through the %s: %+v, %v; want r-p1, under its own name", l.Kind, got, err)
		}
	}
	// Another organization's repositories aren't held by it.
	if got, err := db.PlanReports(ctx, "zed/app", []BudgetLevel{{Kind: BudgetOrg, Key: "github.com:2"}}, at.Add(-time.Hour)); err != nil || len(got) != 0 {
		t.Errorf("another organization: %+v, %v; want none", got, err)
	}
}
