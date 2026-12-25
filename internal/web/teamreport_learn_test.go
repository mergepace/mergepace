package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/learn"
)

// checkDB is a team database that also answers Check lines, and records the
// period it was asked for.
type checkDB struct {
	*teamDB
	list  []learn.CheckResult
	fail  bool
	since time.Time
	now   time.Time
}

func (d *checkDB) CheckAnswers(_ context.Context, _ string, since, now time.Time) ([]learn.CheckResult, error) {
	d.since, d.now = since, now
	if d.fail {
		return nil, errors.New("down")
	}
	return d.list, nil
}

// An improver start gets the answers to Check lines as facts: the numbers
// and "looks better", never that the pull request caused it.
func TestTeamReportChecks(t *testing.T) {
	t.Parallel()
	_, app, _, _ := startInfoApp(t)
	now := time.Now()
	db := &checkDB{teamDB: &teamDB{}, list: []learn.CheckResult{
		{Ref: "#7", Number: learn.NumberReviewerWait, Down: true, Answer: learn.CheckBetter, Before: 100, After: 60, BeforeDays: 14, AfterDays: 14, ChangePct: -40},
		{Ref: "#8", Number: learn.NumberMerged, Answer: learn.CheckNoChange, Before: 5, After: 5, BeforeDays: 14, AfterDays: 3},
	}}
	app.Usage = db
	prev := now.Add(-6 * time.Hour)
	start := launcher.Start{ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RoleImprover, At: now.Add(-time.Minute), Result: launcher.ResultSent}
	rd := app.teamReportFor(context.Background(), "acme/app", prev, true, start.ID)
	if len(rd.Checks) != 2 || rd.Checks[0].Issue != "#7" || rd.Checks[0].Answer != learn.CheckBetter || rd.Checks[0].Should != "go down" || rd.Checks[0].After != 60 || rd.Checks[1].Should != "go up" {
		t.Fatalf("checks: %+v", rd.Checks)
	}
	if !db.since.Equal(prev) {
		t.Fatalf("asked since %v, want the previous start %v", db.since, prev)
	}
	if w := rd.Checks[0].Words; !strings.Contains(w, "looks better") || !strings.Contains(w, "not proof") {
		t.Fatalf("words: %q", w)
	}
	if slicesHas(rd.Unread, teamPartChecks) {
		t.Fatalf("unread: %v", rd.Unread)
	}

	// Unreadable: no check is made up, and the report says it couldn't read them.
	db.fail = true
	rd = app.teamReportFor(context.Background(), "acme/app", prev, true, start.ID)
	if len(rd.Checks) != 0 || !slicesHas(rd.Unread, teamPartChecks) {
		t.Fatalf("down: %+v %v", rd.Checks, rd.Unread)
	}

	// A store that can't answer them at all: unread too, never "no answers".
	app.Usage = db.teamDB
	rd = app.teamReportFor(context.Background(), "acme/app", prev, true, start.ID)
	if len(rd.Checks) != 0 || !slicesHas(rd.Unread, teamPartChecks) {
		t.Fatalf("no reader: %+v %v", rd.Checks, rd.Unread)
	}
}

func TestTeamReportChecksBoundedAndOmitted(t *testing.T) {
	t.Parallel()
	f := teamFactsAt(time.Now())
	if rep := buildTeamReport(f); rep.Checks != nil {
		t.Fatalf("no answers: %+v", rep.Checks)
	}
	for i := 0; i < teamListCap+5; i++ {
		f.Checks = append(f.Checks, learn.CheckResult{Ref: "#1", Number: learn.NumberMerged, Answer: learn.CheckNoChange})
	}
	if rep := buildTeamReport(f); len(rep.Checks) != teamListCap {
		t.Fatalf("checks not capped: %d", len(rep.Checks))
	}
}
