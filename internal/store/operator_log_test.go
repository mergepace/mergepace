package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/operator"
)

// A workspace's lines come newest first in bounded pages, only its own and
// only what an operator did; a line about a report, or about a case that
// is gone, is marked so its page words it without the report (#865).
func TestWorkspaceActs(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	stuck := syncStuck(t, db, "acme/app", []operator.Found{stuckAt("ci_stuck", "#4", opNow.Add(-5*time.Hour))}, []string{"ci_stuck"}, opNow)
	report := saveReport(t, db, reportBy(1, "octo", "acme"), opNow)
	log := func(min int, by, owner, what string, c int64) int64 {
		t.Helper()
		id, err := db.LogOperatorAct(ctx, OperatorAct{At: opNow.Add(time.Duration(min) * time.Minute), By: by, Owner: owner, What: what, Why: what + " why", Case: c})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	log(1, "op", "acme", "Asked Mergepace to unstick it", 0)
	log(2, "op", "acme", "Closed a case", stuck[0])
	log(3, "op", "acme", "Answered a report", report)
	log(4, "op", "acme", "Closed a case", 999999) // its case is gone
	log(5, "", "acme", "The answer's email didn't go", report)
	log(6, "op", "other", "Paused the workspace", 0)
	log(7, "op", "", "Signed someone out everywhere", 0)

	acts, err := db.WorkspaceActs(ctx, " ACME ", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range acts {
		mark := ""
		if a.Report {
			mark = " (report)"
		}
		got = append(got, a.What+mark)
	}
	want := []string{"Closed a case (report)", "Answered a report (report)", "Closed a case", "Asked Mergepace to unstick it"}
	if len(got) != len(want) {
		t.Fatalf("acme's lines: %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d: %q, want %q", i, got[i], want[i])
		}
	}
	if acts[3].Why != "Asked Mergepace to unstick it why" || !acts[3].At.Equal(opNow.Add(time.Minute)) {
		t.Errorf("oldest line: %+v", acts[3])
	}
	// The next page starts below the last line shown.
	page, err := db.WorkspaceActs(ctx, "acme", acts[1].ID, 1)
	if err != nil || len(page) != 1 || page[0].ID != acts[2].ID {
		t.Errorf("page below %d: %+v %v", acts[1].ID, page, err)
	}
	if none, err := db.WorkspaceActs(ctx, "", 0, 0); err != nil || len(none) != 0 {
		t.Errorf("the server's lines: %+v %v", none, err)
	}
}

// A page holds at most WorkspaceActsMax lines, whatever limit asks.
func TestWorkspaceActsBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i := range WorkspaceActsMax + 2 {
		if _, err := db.LogOperatorAct(ctx, OperatorAct{At: opNow.Add(time.Duration(i) * time.Second), By: "op", Owner: "acme", What: "Wrote a notice"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{0, WorkspaceActsMax + 10} {
		acts, err := db.WorkspaceActs(ctx, "acme", 0, limit)
		if err != nil || len(acts) != WorkspaceActsMax {
			t.Errorf("limit %d: %d lines, %v", limit, len(acts), err)
		}
	}
}

// A page of one workspace's log is read from the operator_log_owner_id
// index, newest first, never by sorting all its lines; even the plan made
// for any owner and any page (a generic plan) does (#1099).
func TestWorkspaceActsReadFromTheIndex(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// The test's log is empty, so without these a scan of all its lines,
	// then a sort, would look as cheap. A sort stays allowed: the plan
	// mustn't need one.
	for _, q := range []string{`SET LOCAL enable_seqscan = off`, `SET LOCAL enable_bitmapscan = off`, `SET LOCAL plan_cache_mode = force_generic_plan`,
		`PREPARE workspace_acts (text, bigint, int, text) AS ` + workspaceActsSQL} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, `EXPLAIN EXECUTE workspace_acts ('acme', 0, 50, 'report')`)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "operator_log_owner_id") || strings.Contains(plan, "Sort") {
		t.Errorf("plan doesn't read the index in order:\n%s", plan)
	}
}
