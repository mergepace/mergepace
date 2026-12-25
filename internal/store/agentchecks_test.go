package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Agent checks are kept per repository (any case), pull request and head
// commit; reporting a check again replaces it, and each head reads only its
// own reports (#154).
func TestAgentChecks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	read := func(repo string, pr int, head string) []AgentCheck {
		t.Helper()
		got, err := db.AgentChecks(ctx, repo, pr, head)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read("acme/app", 7, "aaa"); len(got) != 0 {
		t.Fatalf("nothing reported yet: %v", got)
	}
	if err := db.ReportAgentChecks(ctx, "Acme/App", 7, "AAA", "octo/builder-a", []AgentCheck{
		{Name: "vet", Passed: true, Duration: 2 * time.Second},
		{Name: "tests", Passed: false, Summary: "2 failed"},
	}, t0); err != nil {
		t.Fatal(err)
	}
	got := read("acme/app", 7, "aaa")
	if len(got) != 2 || got[0].Name != "tests" || got[0].Passed || got[0].Summary != "2 failed" ||
		got[1].Name != "vet" || !got[1].Passed || got[1].Duration != 2*time.Second || got[1].Agent != "octo/builder-a" || !got[1].At.Equal(t0) {
		t.Fatalf("after the report: %+v", got)
	}
	// Another pull request, repository or commit has none.
	if g := read("acme/app", 8, "aaa"); len(g) != 0 {
		t.Fatalf("other pull request: %v", g)
	}
	if g := read("acme/other", 7, "aaa"); len(g) != 0 {
		t.Fatalf("other repository: %v", g)
	}
	// Reported again on the same commit: the new result replaces the old.
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "aaa", "octo/builder-b", []AgentCheck{{Name: "tests", Passed: true}}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if g := read("acme/app", 7, "aaa"); len(g) != 2 || !g[0].Passed || g[0].Agent != "octo/builder-b" {
		t.Fatalf("reported again: %+v", g)
	}
	// A new push: the new head reads only its own reports.
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "bbb", "octo/builder-b", []AgentCheck{{Name: "vet", Passed: true}}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if g := read("acme/app", 7, "bbb"); len(g) != 1 || g[0].Name != "vet" {
		t.Fatalf("new head: %+v", g)
	}
	// A late report on the old head (checked against it before the push,
	// saved after the new head's, so at a later time, as in production)
	// leaves the new head's reports alone.
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "aaa", "octo/builder-a", []AgentCheck{{Name: "tests", Passed: true}}, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if g := read("acme/app", 7, "bbb"); len(g) != 1 || g[0].Name != "vet" || !g[0].Passed {
		t.Fatalf("late report on the old head changed the new head's: %+v", g)
	}
	// A report without checks, or with too many, is refused.
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "bbb", "x", nil, t0); err == nil {
		t.Error("empty report saved")
	}
	many := make([]AgentCheck, MaxAgentChecks+1)
	for i := range many {
		many[i] = AgentCheck{Name: fmt.Sprintf("c%d", i), Passed: true}
	}
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "bbb", "x", many, t0); err == nil {
		t.Error("too many checks saved")
	}
}

// One head keeps at most MaxAgentChecks checks, the newest reports, so
// reports in many calls can't grow without end.
func TestAgentChecksBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	for i := range MaxAgentChecks + 5 {
		if err := db.ReportAgentChecks(ctx, "acme/app", 1, "aaa", "a", []AgentCheck{{Name: fmt.Sprintf("c%02d", i), Passed: true}}, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.AgentChecks(ctx, "acme/app", 1, "aaa")
	if err != nil || len(got) != MaxAgentChecks || got[0].Name != "c05" {
		t.Fatalf("kept %d (first %+v), %v; want the newest %d", len(got), got[0], err, MaxAgentChecks)
	}
}

// "Delete this account's data" takes its repositories' agent checks
// (and the agent names in them), and leaves other organizations' alone.
func TestDeleteOrgAgentChecks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"acme/app", "Acme/web", "acme-two/app"} {
		if err := db.ReportAgentChecks(ctx, repo, 1, "aaa", "octo/b", []AgentCheck{{Name: "tests", Passed: true}}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range orgDeleteBatchCap {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	for repo, want := range map[string]int{"acme/app": 0, "acme/web": 0, "acme-two/app": 1} {
		if got, err := db.AgentChecks(ctx, repo, 1, "aaa"); err != nil || len(got) != want {
			t.Errorf("%s: %d left, %v; want %d", repo, len(got), err, want)
		}
	}
}

// A check reported as not run here is kept as skipped, neither passed nor
// failed, and reporting it again with another result replaces that
// (#6096).
func TestAgentChecksSkipped(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "aaa", "octo/builder-a", []AgentCheck{
		{Name: "tests", Skipped: true, Summary: "no Docker here"},
		{Name: "vet", Passed: true},
		// Skipped wins over a Passed sent with it: never saved as passed.
		{Name: "lint", Passed: true, Skipped: true},
	}, t0); err != nil {
		t.Fatal(err)
	}
	got, err := db.AgentChecks(ctx, "acme/app", 7, "aaa")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "lint" || got[0].Passed || !got[0].Skipped ||
		got[1].Name != "tests" || got[1].Passed || !got[1].Skipped || got[1].Summary != "no Docker here" ||
		got[2].Name != "vet" || !got[2].Passed || got[2].Skipped {
		t.Fatalf("after the report: %+v", got)
	}
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "aaa", "octo/builder-a", []AgentCheck{{Name: "tests", Passed: true}}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err = db.AgentChecks(ctx, "acme/app", 7, "aaa")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1].Name != "tests" || !got[1].Passed || got[1].Skipped {
		t.Fatalf("reported again as passed: %+v", got)
	}
}

// A person marking a check "not run here" (#6308) makes it skipped on that
// head only, keeps who, when, why and what the agent reported, never makes
// it passed, survives being read again, and is cleared when the agent
// reports the check again on that head. A check already skipped, or none
// by that name on the head, changes nothing.
func TestMarkAgentCheckNotRun(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "aaa", "octo/builder-a", []AgentCheck{
		{Name: "tests", Summary: "docker: not found"},
		{Name: "vet", Passed: true},
		{Name: "lint", Skipped: true},
	}, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "bbb", "octo/builder-a", []AgentCheck{{Name: "tests"}}, t0); err != nil {
		t.Fatal(err)
	}
	read := func(head string) map[string]AgentCheck {
		t.Helper()
		got, err := db.AgentChecks(ctx, "acme/app", 7, head)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]AgentCheck{}
		for _, c := range got {
			m[c.Name] = c
		}
		return m
	}
	if err := db.MarkAgentCheckNotRun(ctx, "Acme/App", 7, "AAA", "tests", "octo", "no Docker in the builder's session", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := read("aaa")["tests"]
	if got.Passed || !got.Skipped || got.Summary != "docker: not found" || got.Agent != "octo/builder-a" || got.NotRun == nil ||
		got.NotRun.By != "octo" || got.NotRun.Reason != "no Docker in the builder's session" || got.NotRun.WasPassed || !got.NotRun.At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("marked: %+v %+v", got, got.NotRun)
	}
	if c := read("aaa")["vet"]; c.NotRun != nil || !c.Passed {
		t.Fatalf("another check changed: %+v", c)
	}
	// Only that head: the same check on another head is untouched.
	if c := read("bbb")["tests"]; c.Skipped || c.NotRun != nil {
		t.Fatalf("another head changed: %+v", c)
	}
	// A passed check marked keeps that it passed, and is not passed now.
	if err := db.MarkAgentCheckNotRun(ctx, "acme/app", 7, "aaa", "vet", "octo", "ran elsewhere", t0); err != nil {
		t.Fatal(err)
	}
	if c := read("aaa")["vet"]; c.Passed || !c.Skipped || c.NotRun == nil || !c.NotRun.WasPassed {
		t.Fatalf("passed check marked: %+v", c)
	}
	// Already skipped, or no such check: nothing changes.
	if err := db.MarkAgentCheckNotRun(ctx, "acme/app", 7, "aaa", "lint", "octo", "x", t0); !errors.Is(err, ErrAgentCheckSkipped) {
		t.Errorf("already skipped: %v", err)
	}
	if err := db.MarkAgentCheckNotRun(ctx, "acme/app", 7, "aaa", "tests", "octo", "again", t0); !errors.Is(err, ErrAgentCheckSkipped) {
		t.Errorf("marked twice: %v", err)
	}
	if read("aaa")["tests"].NotRun.Reason != "no Docker in the builder's session" {
		t.Error("a second mark replaced the first")
	}
	if err := db.MarkAgentCheckNotRun(ctx, "acme/app", 7, "ccc", "tests", "octo", "x", t0); !errors.Is(err, ErrNoAgentCheck) {
		t.Errorf("unreported head: %v", err)
	}
	if err := db.MarkAgentCheckNotRun(ctx, "acme/app", 7, "aaa", "tests", "octo", " ", t0); err == nil {
		t.Error("marked without a reason")
	}
	// The agent reporting it again on that head replaces the mark.
	if err := db.ReportAgentChecks(ctx, "acme/app", 7, "aaa", "octo/builder-b", []AgentCheck{{Name: "tests", Skipped: true}}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if c := read("aaa")["tests"]; !c.Skipped || c.NotRun != nil || c.Agent != "octo/builder-b" {
		t.Fatalf("reported again: %+v %+v", c, c.NotRun)
	}
}
