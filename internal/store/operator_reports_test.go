package store

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/testdb"
)

func reportBy(id int64, login, owner string) operator.ReportFacts {
	return operator.ReportFacts{PersonID: id, Login: login, Owner: owner, Route: "/repo/{owner}/{name}", Version: "v1.2.3", Names: []string{"acme/app", " #4 ", ""}}
}

func saveReport(t *testing.T, db *DB, r operator.ReportFacts, now time.Time) int64 {
	t.Helper()
	id, err := db.SaveReport(context.Background(), r, "the page said nothing", "a list of my pull requests", now)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Each report is its own case, also while another of the same owner is
// open, and comes back as saved (#860).
func TestReportEachItsOwnCase(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	first := saveReport(t, db, reportBy(1, "octo", "Acme"), opNow)
	second := saveReport(t, db, reportBy(1, "octo", "acme"), opNow.Add(time.Minute))
	if first == second {
		t.Fatalf("both reports are case %d", first)
	}
	for _, id := range []int64{first, second} {
		c, ok, err := db.OperatorCaseOf(ctx, id)
		if err != nil || !ok || !c.Open() || c.Source != operator.Report || c.Owner != "acme" || c.Cause == "" {
			t.Fatalf("case %d: %+v %v %v", id, c, ok, err)
		}
	}
	a, _, _ := db.OperatorCaseOf(ctx, first)
	b, _, _ := db.OperatorCaseOf(ctx, second)
	if a.Cause == b.Cause {
		t.Errorf("both causes are %q", a.Cause)
	}
	r, ok, err := db.ReportOfCase(ctx, first)
	if err != nil || !ok {
		t.Fatalf("report: %v %v", ok, err)
	}
	if r.PersonID != 1 || r.Login != "octo" || r.Owner != "acme" || r.Route != "/repo/{owner}/{name}" || r.Version != "v1.2.3" ||
		strings.Join(r.Names, ",") != "acme/app,#4" || r.Happened != "the page said nothing" || r.Expected != "a list of my pull requests" ||
		!r.Sent.Equal(opNow) || !r.Open() || r.Turn != operator.OursTurn || len(r.Messages) != 0 {
		t.Errorf("report %+v", r)
	}
	// A page of no workspace, and text Mergepace refuses.
	if _, err := db.SaveReport(ctx, reportBy(1, "octo", ""), "x", "y", opNow); err != nil {
		t.Errorf("no workspace: %v", err)
	}
	if _, err := db.SaveReport(ctx, reportBy(1, "octo", "acme"), " ", "y", opNow); !errors.Is(err, operator.ErrNoHappened) {
		t.Errorf("nothing happened: %v", err)
	}
	if _, err := db.SaveReport(ctx, reportBy(0, "octo", "acme"), "x", "y", opNow); !errors.Is(err, ErrReportWho) {
		t.Errorf("nobody: %v", err)
	}
}

// A person reads and answers only their own reports: someone else's looks
// exactly like one that doesn't exist (#860).
func TestReportOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	mine := []int64{saveReport(t, db, reportBy(1, "octo", "acme"), opNow), saveReport(t, db, reportBy(1, "octo", "acme"), opNow)}
	theirs := saveReport(t, db, reportBy(2, "hubot", "acme"), opNow)
	missing := theirs + 1000

	list, err := db.ReportsOf(ctx, 1, 0, 0)
	if err != nil || len(list) != 2 || list[0].Case != mine[1] || list[1].Case != mine[0] {
		t.Fatalf("octo's reports: %+v %v", list, err)
	}
	if older, _ := db.ReportsOf(ctx, 1, mine[1], 1); len(older) != 1 || older[0].Case != mine[0] {
		t.Errorf("before %d: %+v", mine[1], older)
	}
	if r, ok, err := db.ReportFor(ctx, 1, mine[0]); err != nil || !ok || r.Case != mine[0] {
		t.Errorf("own report: %+v %v %v", r, ok, err)
	}
	for _, id := range []int64{theirs, missing} {
		if r, ok, err := db.ReportFor(ctx, 1, id); err != nil || ok || r.Case != 0 {
			t.Errorf("report %d: %+v %v %v", id, r, ok, err)
		}
		if _, err := db.AddReportMessage(ctx, NewReportMessage{Case: id, Person: 1, Text: "hello", At: opNow}); !errors.Is(err, ErrNoReport) {
			t.Errorf("answer on %d: %v", id, err)
		}
		if _, err := db.SolveReport(ctx, 1, id, opNow); !errors.Is(err, ErrNoReport) {
			t.Errorf("solve %d: %v", id, err)
		}
	}
	if r, _, _ := db.ReportOfCase(ctx, theirs); !r.Open() || len(r.Messages) != 0 {
		t.Errorf("hubot's report changed: %+v", r)
	}
	// A case that is no report has no report either.
	errCase, _, _ := db.SawServerError(ctx, "k", "t", "v1", opNow)
	if _, ok, err := db.ReportOfCase(ctx, errCase); ok || err != nil {
		t.Errorf("error case as a report: %v %v", ok, err)
	}
	if _, err := db.AddReportMessage(ctx, NewReportMessage{Case: errCase, FromTeam: true, By: "op", Text: "hi", At: opNow}); !errors.Is(err, ErrNoReport) {
		t.Errorf("answer on an error case: %v", err)
	}
}

// At most 5 reports a day per person and 20 of their messages a day on one
// report, also through two server copies; the refusal says when they can
// send again (#860).
func TestReportDayLimits(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	copies := []*DB{openTest(t, url), openTest(t, url)}
	ctx := context.Background()
	var wg sync.WaitGroup
	ids := make([]int64, 8)
	errs := make([]error, len(ids))
	for i := range ids {
		wg.Go(func() {
			ids[i], errs[i] = copies[i%2].SaveReport(ctx, reportBy(1, "octo", "acme"), "x", "y", opNow)
		})
	}
	wg.Wait()
	saved, refused := 0, 0
	for _, err := range errs {
		var tm *operator.TooMany
		switch {
		case err == nil:
			saved++
		case errors.As(err, &tm) && !tm.Message && tm.Again.Equal(opNow.Add(operator.SendDay)):
			refused++
		default:
			t.Errorf("send: %v", err)
		}
	}
	if saved != operator.ReportsADay || refused != len(ids)-operator.ReportsADay {
		t.Fatalf("saved %d, refused %d", saved, refused)
	}
	// Someone else still can; and a day after, octo can again.
	if _, err := copies[0].SaveReport(ctx, reportBy(2, "hubot", "acme"), "x", "y", opNow); err != nil {
		t.Errorf("hubot: %v", err)
	}
	var id int64
	for _, i := range ids {
		id = max(id, i)
	}
	later := opNow.Add(operator.SendDay + time.Second)
	if _, err := copies[1].SaveReport(ctx, reportBy(1, "octo", "acme"), "x", "y", later); err != nil {
		t.Errorf("a day after: %v", err)
	}

	// 20 messages of theirs on one report; the team's don't count.
	errs = make([]error, operator.MessagesADay+4)
	for i := range errs {
		wg.Go(func() {
			at := opNow.Add(time.Duration(i) * time.Minute)
			_, errs[i] = copies[i%2].AddReportMessage(ctx, NewReportMessage{Case: id, Person: 1, Text: "more", At: at})
		})
	}
	wg.Wait()
	refused = 0
	for _, err := range errs {
		var tm *operator.TooMany
		if errors.As(err, &tm) && tm.Message {
			refused++
		} else if err != nil {
			t.Errorf("message: %v", err)
		}
	}
	if refused != 4 {
		t.Fatalf("refused %d messages, want 4", refused)
	}
	if _, err := copies[0].AddReportMessage(ctx, NewReportMessage{Case: id, FromTeam: true, By: "op", Text: "on it", At: opNow}); err != nil {
		t.Errorf("the team's answer: %v", err)
	}
	r, _, _ := copies[0].ReportFor(ctx, 1, id)
	if len(r.Messages) != operator.MessagesADay+1 {
		t.Errorf("%d messages saved", len(r.Messages))
	}
}

// An answer on a closed report opens it again; "It's solved" closes it with
// that reason. The turn follows the last message (#860).
func TestReportSolveAndReopen(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	id := saveReport(t, db, reportBy(1, "octo", "acme"), opNow)
	if _, err := db.AddReportMessage(ctx, NewReportMessage{Case: id, FromTeam: true, By: "op", Text: "Which page?", At: opNow.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := db.ReportFor(ctx, 1, id); r.Turn != operator.TheirsTurn || len(r.Messages) != 1 || r.Messages[0].By != "op" || !r.Messages[0].FromTeam {
		t.Errorf("after the team's answer: %+v", r)
	}
	if ok, err := db.SolveReport(ctx, 1, id, opNow.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("solve: %v %v", ok, err)
	}
	if ok, err := db.SolveReport(ctx, 1, id, opNow.Add(3*time.Minute)); err != nil || ok {
		t.Errorf("solve again: %v %v", ok, err)
	}
	r, _, _ := db.ReportFor(ctx, 1, id)
	c, _, _ := db.OperatorCaseOf(ctx, id)
	if r.Open() || r.ClosedWhy != operator.SolvedWhy || c.ClosedBy != "octo" || !c.Closed.Equal(opNow.Add(2*time.Minute)) {
		t.Errorf("solved: %+v %+v", r, c)
	}
	if _, err := db.AddReportMessage(ctx, NewReportMessage{Case: id, Person: 1, Text: "It broke again", At: opNow.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r, _, _ = db.ReportFor(ctx, 1, id)
	if !r.Open() || r.ClosedWhy != "" || r.Turn != operator.OursTurn || len(r.Messages) != 2 || r.Messages[1].Text != "It broke again" || r.Messages[1].By != "octo" {
		t.Errorf("after their answer: %+v", r)
	}
}

// Reports and their messages go with the owner's data, with the sender's
// account, and 180 days after they closed (#860).
func TestReportsDeleted(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	count := func(table string) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	withMessage := func(r operator.ReportFacts, now time.Time) int64 {
		id := saveReport(t, db, r, now)
		if _, err := db.AddReportMessage(ctx, NewReportMessage{Case: id, FromTeam: true, By: "op", Text: "hi", At: now}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	acme := withMessage(reportBy(1, "octo", "acme"), opNow)
	octoElsewhere := withMessage(reportBy(1, "octo", ""), opNow)
	hubot := withMessage(reportBy(2, "hubot", "other"), opNow)
	old := withMessage(reportBy(3, "mona", "other"), opNow.Add(-operator.SendDay))

	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, opNow); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, opNow)
	if _, ok, _ := db.ReportOfCase(ctx, acme); ok {
		t.Error("acme's report is still there")
	}
	if _, ok, _ := db.ReportOfCase(ctx, octoElsewhere); !ok {
		t.Error("octo's report of no workspace went with acme's data")
	}
	if _, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.ReportOfCase(ctx, octoElsewhere); ok {
		t.Error("octo's report is still there after the account went")
	}
	if _, ok, _ := db.OperatorCaseOf(ctx, octoElsewhere); ok {
		t.Error("octo's report's case is still there")
	}
	// The team member who answered deletes their account: their answers
	// stay, without their name.
	if _, err := db.DeleteAccount(ctx, Account{ID: 9, Login: "op"}); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := db.ReportOfCase(ctx, hubot); len(r.Messages) != 1 || r.Messages[0].By != DeletedAccount {
		t.Errorf("hubot's report after op went: %+v", r.Messages)
	}

	db.CloseOperatorCase(ctx, old, "op", "", opNow.Add(-KeepOperatorCases-time.Hour))
	if _, err := db.CleanOperatorCases(ctx, opNow); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.ReportOfCase(ctx, old); ok {
		t.Error("a report closed 180 days ago is still there")
	}
	if n, m := count("operator_reports"), count("operator_report_messages"); n != 1 || m != 1 {
		t.Errorf("left: %d reports, %d messages; want hubot's only", n, m)
	}
}

// No text of a report is ever in the server's log, nor in an error
// (#860). It swaps the default loggers, so it doesn't run in parallel.
func TestReportTextNeverLogged(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	w := &lockedWriter{mu: &mu, w: &buf}
	oldSlog, oldLog := slog.Default(), log.Writer()
	slog.SetDefault(slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug})))
	log.SetOutput(w)
	t.Cleanup(func() { slog.SetDefault(oldSlog); log.SetOutput(oldLog) })

	db := testDB(t)
	ctx := context.Background()
	const secret = "private-words-of-a-report"
	var errs []error
	note := func(_ any, err error) { errs = append(errs, err) }
	id, err := db.SaveReport(ctx, reportBy(1, "octo", "acme"), secret+" happened", secret+" expected", opNow)
	if err != nil {
		t.Fatal(err)
	}
	note(db.SaveReport(ctx, reportBy(1, "octo", "acme"), secret+strings.Repeat("x", operator.TextMax), "y", opNow))
	note(db.AddReportMessage(ctx, NewReportMessage{Case: id, Person: 1, Text: secret, At: opNow}))
	note(db.AddReportMessage(ctx, NewReportMessage{Case: id, Person: 2, Text: secret, At: opNow}))
	note(db.AddReportMessage(ctx, NewReportMessage{Case: id, Person: 1, Text: secret + strings.Repeat("x", operator.TextMax), At: opNow}))
	for range operator.MessagesADay {
		note(db.AddReportMessage(ctx, NewReportMessage{Case: id, Person: 1, Text: secret, At: opNow}))
	}
	note(db.SolveReport(ctx, 1, id, opNow))
	_, _, err = db.ReportFor(ctx, 1, id)
	errs = append(errs, err)
	note(db.ReportsOf(ctx, 1, 0, 0))
	// A call that fails in the database says nothing of the text either.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	note(db.SaveReport(cancelled, reportBy(1, "octo", "acme"), secret, secret, opNow))
	note(db.AddReportMessage(cancelled, NewReportMessage{Case: id, Person: 1, Text: secret, At: opNow}))

	refused := 0
	for _, err := range errs {
		if err != nil {
			refused++
			if strings.Contains(err.Error(), "private-words") {
				t.Errorf("error quotes the report: %v", err)
			}
		}
	}
	if refused < 4 {
		t.Errorf("only %d calls refused: the test lost its refusals", refused)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(buf.String(), "private-words") {
		t.Errorf("the log has a report's text:\n%s", buf.String())
	}
}
