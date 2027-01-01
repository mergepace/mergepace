package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/usage"
)

// An interrupted task is kept per repository and task (any case) with the
// start, the account, why and when its work was last saved, read the same
// by any copy (so a restart sees it), counted in a row while its head stays
// the same, ended only when saved at or before the end, and bounded by age
// and count on each save (#1467).
func TestInterruptedTasks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	keep := 24 * time.Hour
	read := func() []interrupted.Stop {
		t.Helper()
		got, err := db.InterruptedTasks(ctx, "acme/app", 10)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, bad := range []interrupted.Stop{{At: t0}, {Task: "#1"}} {
		if _, err := db.SaveInterrupted(ctx, "acme/app", bad, keep, 10); err == nil {
			t.Fatalf("saved %+v", bad)
		}
	}
	save := func(s interrupted.Stop) interrupted.Stop {
		t.Helper()
		got, err := db.SaveInterrupted(ctx, "Acme/App", s, keep, 10)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := interrupted.Stop{Task: "#7", Start: "s-1", Account: "octo", Agent: "octo/builder-s-1", Why: interrupted.WhyQuiet,
		Head: "abc", SavedAt: t0.Add(-5 * time.Minute), Paths: []string{"a.go", "b.go"}, At: t0}
	if got := save(first); got.InARow != 1 {
		t.Fatalf("first stop: %d in a row; want 1", got.InARow)
	}
	got := read()
	want := first
	want.InARow = 1
	if len(got) != 1 || got[0].Task != "#7" || got[0].Start != "s-1" || got[0].Account != "octo" || got[0].Agent != want.Agent ||
		got[0].Why != want.Why || got[0].Head != "abc" || !got[0].SavedAt.Equal(want.SavedAt) || !got[0].At.Equal(t0) ||
		!slices.Equal(got[0].Paths, want.Paths) || got[0].InARow != 1 {
		t.Fatalf("read %+v; want %+v", got, want)
	}
	// Nothing new pushed: the count goes on; a new head starts it over.
	if s := save(interrupted.Stop{Task: "#7", Head: "abc", At: t0.Add(time.Minute)}); s.InARow != 2 {
		t.Fatalf("same head: %d in a row; want 2", s.InARow)
	}
	if s := save(interrupted.Stop{Task: "#7", Head: "abc", At: t0.Add(2 * time.Minute)}); s.InARow != 3 || !s.SetAside() {
		t.Fatalf("same head again: %d in a row; want 3 (set aside)", s.InARow)
	}
	if s := save(interrupted.Stop{Task: "#7", Head: "def", At: t0.Add(3 * time.Minute)}); s.InARow != 1 {
		t.Fatalf("new head: %d in a row; want 1", s.InARow)
	}
	// No work saved: read back as the zero time.
	if got := read(); len(got) != 1 || !got[0].SavedAt.IsZero() || got[0].Paths == nil {
		t.Fatalf("read %+v; want no saved time and no files", got)
	}
	// Ended only through its own time.
	if err := db.EndInterrupted(ctx, "acme/APP", "#7", t0); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 1 {
		t.Fatal("ended a stop saved after through")
	}
	if err := db.EndInterrupted(ctx, "acme/app", "#7", t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 0 {
		t.Fatal("the stop is still kept after its end")
	}
	// Bounded by count and by age on each save.
	for i, task := range []string{"#1", "#2", "#3"} {
		if _, err := db.SaveInterrupted(ctx, "acme/app", interrupted.Stop{Task: task, At: t0.Add(time.Duration(i) * time.Minute)}, keep, 2); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); len(got) != 2 || got[0].Task != "#3" || got[1].Task != "#2" {
		t.Fatalf("read %+v; want #3, #2", got)
	}
	save(interrupted.Stop{Task: "#4", At: t0.Add(keep + time.Hour)})
	if got := read(); len(got) != 1 || got[0].Task != "#4" {
		t.Fatalf("read %+v; want only #4", got)
	}
}

// A run's final report that ended plan_limit is a stop for credits of the
// account it signed in as, with its plan windows' latest reset; another
// end, a snapshot, an ignored report, no start or no account isn't (#1468).
func TestCreditStops(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	add := func(id, start, login, kind, end string, plan []usage.PlanWindow, received time.Time) int64 {
		t.Helper()
		r := usage.Report{Repo: "acme/app", ReportID: id, StartID: start, Kind: kind, End: end, Plan: plan, Tokens: usage.Tokens{Read: num(1)}}
		n, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: received, Login: login})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	pct := 100.0
	add("a", "s-1", "Octo", "final", "plan_limit", []usage.PlanWindow{
		{Window: "5h", UsedPercent: &pct, ResetsAt: "2026-12-27T08:00:00Z"},
		{Window: "7d", ResetsAt: "2026-12-29T00:00:00Z"},
	}, at)
	add("b", "s-2", "octo", "final", "plan_limit", nil, at.Add(time.Minute))
	add("c", "s-3", "octo", "final", "done", nil, at)
	add("d", "", "octo", "final", "plan_limit", nil, at)
	add("e", "s-4", "", "final", "plan_limit", nil, at)
	add("f", "s-5", "octo", "final", "plan_limit", nil, at.Add(-2*time.Hour))
	ignored := add("g", "s-6", "octo", "final", "plan_limit", nil, at)
	if _, err := db.IgnoreUsageReport(ctx, "acme/app", ignored, "octo", at, nil); err != nil {
		t.Fatal(err)
	}
	got, err := db.CreditStops(ctx, "Acme/App", at.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("stops: %+v", got)
	}
	if got[0].Start != "s-2" || got[0].Account != "octo" || !got[0].ResetsAt.IsZero() || got[0].Repo != "acme/app" {
		t.Errorf("newest stop: %+v", got[0])
	}
	if got[1].Start != "s-1" || !got[1].ResetsAt.Equal(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)) || !got[1].Since.Equal(at) {
		t.Errorf("stop with a plan: %+v", got[1])
	}
}

// The reset the report itself names counts, not the plan windows' (#1472).
func TestCreditStopsTakeTheReportsOwnReset(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	r := usage.Report{Repo: "acme/app", ReportID: "a", StartID: "s-1", Kind: "final", End: usage.EndPlanLimit, ResetsAt: "2026-12-27T08:00:00Z",
		Plan: []usage.PlanWindow{{Window: "7d", ResetsAt: "2026-12-29T00:00:00Z"}}, Tokens: usage.Tokens{Read: num(1)}}
	if _, _, err := db.AddUsageReport(context.Background(), r, UsageMeta{ReceivedAt: at, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	got, err := db.CreditStops(context.Background(), "acme/app", at)
	if err != nil || len(got) != 1 || !got[0].ResetsAt.Equal(at.Add(2*time.Hour)) {
		t.Errorf("stops %+v, %v; want one that resets at 08:00", got, err)
	}
}

// One hold per account, kept the same by every copy: a second stop keeps
// the tries and takes the later reset, a try is taken once, freeing is
// once, the platform's answers are cleaned and bounded, a stop after the
// free holds again, and a hold freed long ago is deleted (#1468).
func TestAccountHolds(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	if _, err := db.HoldAccount(ctx, interrupted.AccountHold{Repo: "acme/app", Since: t0}); err == nil {
		t.Fatal("held no account")
	}
	h, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "Octo", Repo: "Acme/App", Start: "s-1", Since: t0})
	if err != nil || h.Account != "octo" || h.Repo != "acme/app" {
		t.Fatalf("hold: %+v, %v", h, err)
	}
	octo := interrupted.AccountKey{Account: "octo"}
	if ok, err := db.TakeAccountTry(ctx, interrupted.AccountKey{Account: "OCTO"}, t0, time.Time{}, t0.Add(30*time.Minute)); err != nil || !ok {
		t.Fatalf("try: %v, %v", ok, err)
	}
	if ok, _ := db.TakeAccountTry(ctx, octo, t0, time.Time{}, t0.Add(30*time.Minute)); ok {
		t.Fatal("the same try was taken twice")
	}
	// A try whose start wasn't made is given back: none made, and due again.
	if ok, err := db.TakeAccountTry(ctx, octo, t0, t0.Add(30*time.Minute), time.Time{}); err != nil || !ok {
		t.Fatalf("give back: %v, %v", ok, err)
	}
	if list, err := db.AccountHolds(ctx, []string{"octo"}, nil); err != nil || len(list) != 1 || !list[0].TriedAt.IsZero() {
		t.Fatalf("after giving back: %+v, %v", list, err)
	}
	if ok, err := db.TakeAccountTry(ctx, octo, t0, time.Time{}, t0.Add(30*time.Minute)); err != nil || !ok {
		t.Fatalf("try again: %v, %v", ok, err)
	}
	resets := t0.Add(5 * time.Hour)
	h, err = db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Repo: "acme/web", Start: "s-2", Since: t0.Add(time.Minute), ResetsAt: resets})
	if err != nil || !h.Since.Equal(t0) || !h.TriedAt.Equal(t0.Add(30*time.Minute)) || !h.ResetsAt.Equal(resets) || h.Repo != "acme/app" {
		t.Fatalf("second stop: %+v, %v", h, err)
	}
	token := strings.Repeat("x", 40)
	for i := range interrupted.MaxAnswers + 2 {
		a := interrupted.Answer{At: t0.Add(time.Duration(i) * time.Minute), Start: "s-9", Result: "failed", Detail: "Answered 402. " + token}
		if err := db.NoteAccountAnswer(ctx, octo, t0, a); err != nil {
			t.Fatal(err)
		}
	}
	list, err := db.AccountHolds(ctx, []string{"OCTO", "nobody", ""}, nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("holds: %+v, %v", list, err)
	}
	got := list[0]
	if len(got.Answers) != interrupted.MaxAnswers || !got.Answers[len(got.Answers)-1].At.Equal(t0.Add(time.Duration(interrupted.MaxAnswers+1)*time.Minute)) {
		t.Fatalf("answers: %+v", got.Answers)
	}
	if strings.Contains(got.Answers[0].Detail, token) || got.Answers[0].Detail != "Answered 402. …" {
		t.Fatalf("answer kept as %q", got.Answers[0].Detail)
	}
	freed := t0.Add(6 * time.Hour)
	if ok, err := db.FreeAccount(ctx, octo, t0, freed); err != nil || !ok {
		t.Fatalf("free: %v, %v", ok, err)
	}
	if ok, _ := db.FreeAccount(ctx, octo, t0, freed.Add(time.Minute)); ok {
		t.Fatal("freed twice")
	}
	// A stop from before the free changes nothing; a newer one holds again.
	if h, _ = db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Repo: "acme/web", Since: t0.Add(2 * time.Minute)}); !h.FreedAt.Equal(freed) {
		t.Fatalf("an old stop held again: %+v", h)
	}
	if h, _ = db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Repo: "acme/web", Start: "s-3", Since: freed.Add(time.Hour)}); h.Freed() || !h.TriedAt.IsZero() || h.Repo != "acme/web" || len(h.Answers) != 0 {
		t.Fatalf("a new stop: %+v", h)
	}
	// Another account's stop much later deletes holds freed long before.
	if _, err := db.FreeAccount(ctx, octo, freed.Add(time.Hour), freed.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "other", Repo: "acme/app", Since: freed.Add(30 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.AccountHolds(ctx, []string{"octo", "other"}, nil); len(list) != 1 || list[0].Account != "other" {
		t.Fatalf("after the keep: %+v", list)
	}
}

// #1736: a stop's report may name the provider that refused; CreditStops
// gives it, with the launcher of the stopped start, and leaves out a name
// not of the fixed form (only ever compared, never shown).
func TestCreditStopsGiveTheProviderAndTheLauncher(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	if _, err := db.pool.Exec(ctx, `INSERT INTO launcher_starts (repo, id, launcher_id, role, at, called_in, mcp_login, result)
		VALUES ('acme/app', 's-1', 'l-one', 'builder', $1, $1, 'octo', 'sent')`, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{"acme", ""} {
		r := usage.Report{Repo: "acme/app", ReportID: fmt.Sprint("r", i), StartID: fmt.Sprint("s-", i+1), Kind: "final", End: usage.EndPlanLimit,
			Provider: p, Tokens: usage.Tokens{Read: num(1)}}
		if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: at.Add(time.Duration(i) * time.Minute), Login: "octo"}); err != nil {
			t.Fatal(err)
		}
	}
	// A provider not of the fixed form, saved some other way, names none.
	if _, err := db.pool.Exec(ctx, `UPDATE usage_reports SET provider = 'Not A Name' WHERE report_id = 'r1'`); err != nil {
		t.Fatal(err)
	}
	got, err := db.CreditStops(ctx, "acme/app", at)
	if err != nil || len(got) != 2 {
		t.Fatalf("stops %+v, %v", got, err)
	}
	if got[1].Provider != "acme" || !slices.Equal(got[1].Launchers, []string{"l-one"}) {
		t.Errorf("named stop: %+v", got[1])
	}
	if got[0].Provider != "" || len(got[0].Launchers) != 0 {
		t.Errorf("stop of no kept start, with no valid name: %+v", got[0])
	}
	reports, err := db.UsageReports(ctx, "acme/app", at, at.Add(time.Hour))
	if err != nil || len(reports) != 2 || reports[0].Provider != "acme" {
		t.Fatalf("reports read back: %+v, %v", reports, err)
	}
}

// #1736: holds of one login are kept per provider and per connection: each
// is taken, freed and noted apart, and a provider not of the fixed form is
// refused.
func TestAccountHoldsPerProvider(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	if _, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Provider: "Not A Name", Repo: "acme/app", Since: t0}); err == nil {
		t.Fatal("held a provider not of the fixed form")
	}
	acme := interrupted.AccountKey{Account: "octo", Provider: "acme"}
	one := interrupted.AccountKey{Account: "octo", Connection: "l-many"}
	a, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "Octo", Provider: "ACME", Repo: "acme/app", Start: "s-1", Since: t0, Launchers: []string{"l-one"}})
	if err != nil || a.Key() != acme || !slices.Equal(a.Launchers, []string{"l-one"}) {
		t.Fatalf("acme hold: %+v, %v", a, err)
	}
	if c, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Connection: "l-many", Repo: "acme/app", Start: "s-2", Since: t0, Launchers: []string{"l-many"}}); err != nil || c.Key() != one {
		t.Fatalf("connection hold: %+v, %v", c, err)
	}
	// A second stop of acme keeps its launcher on acme's hold only.
	if a, err = db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Provider: "acme", Repo: "acme/app", Start: "s-3", Since: t0.Add(time.Minute), Launchers: []string{"l-two"}}); err != nil ||
		!slices.Equal(a.Launchers, []string{"l-one", "l-two"}) || !a.Since.Equal(t0) {
		t.Fatalf("second acme stop: %+v, %v", a, err)
	}
	if ok, err := db.TakeAccountTry(ctx, acme, t0, time.Time{}, t0.Add(30*time.Minute)); err != nil || !ok {
		t.Fatalf("acme try: %v, %v", ok, err)
	}
	if ok, err := db.FreeAccount(ctx, acme, t0, t0.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("free acme: %v, %v", ok, err)
	}
	if err := db.NoteAccountLaunchers(ctx, one, t0, []string{"l-x"}); err != nil {
		t.Fatal(err)
	}
	list, err := db.AccountHolds(ctx, []string{"octo"}, nil)
	if err != nil || len(list) != 2 {
		t.Fatalf("holds: %+v, %v", list, err)
	}
	for _, h := range list {
		switch h.Key() {
		case acme:
			if !h.Freed() || h.TriedAt.IsZero() {
				t.Errorf("acme: %+v", h)
			}
		case one:
			if h.Freed() || !h.TriedAt.IsZero() || !slices.Equal(h.Launchers, []string{"l-many", "l-x"}) {
				t.Errorf("connection: %+v", h)
			}
		default:
			t.Errorf("hold of %+v", h.Key())
		}
	}
}

// #1736: a hold saved before holds were kept per provider keeps holding
// every connection of its login: the migration gives it no provider and no
// connection, and it is taken, freed and read as before.
func TestAccountHoldSavedBeforeKeepsItsLogin(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	// As a server before the migration wrote it: no provider, no connection.
	if _, err := db.pool.Exec(ctx, `INSERT INTO account_holds (account, repo, start_id, since) VALUES ('octo', 'acme/app', 's-1', $1)`, t0); err != nil {
		t.Fatal(err)
	}
	list, err := db.AccountHolds(ctx, []string{"octo"}, nil)
	if err != nil || len(list) != 1 || list[0].Key() != (interrupted.AccountKey{Account: "octo"}) {
		t.Fatalf("old hold: %+v, %v", list, err)
	}
	if !list[0].Covers("l-any", "octo", "acme") || !list[0].Covers("l-other", "octo", "") {
		t.Error("the old hold no longer holds every connection of its login")
	}
	// A new stop of one provider is a hold of its own, and the old one stays.
	if _, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Provider: "acme", Repo: "acme/app", Since: t0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.FreeAccount(ctx, interrupted.AccountKey{Account: "octo"}, t0, t0.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("free the old hold: %v, %v", ok, err)
	}
	if list, _ := db.AccountHolds(ctx, []string{"octo"}, nil); len(list) != 2 {
		t.Fatalf("holds: %+v", list)
	}
}

// saveHold is the hold a run's last save makes for start of connection
// l-many, whose provider can't be told (#1763).
func saveHold(start string, at time.Time) interrupted.AccountHold {
	return interrupted.AccountHold{Account: "octo", Connection: "l-many", Repo: "acme/app", Start: start, Since: at, Launchers: []string{"l-many"}}
}

// reportHold is the stop of start's final report, which names provider acme.
func reportHold(start string, at time.Time) interrupted.AccountHold {
	return interrupted.AccountHold{Account: "octo", Provider: "acme", Repo: "acme/app", Start: start, Since: at, Launchers: []string{"l-many"}}
}

// #1763: the report that names the provider takes in the hold of one
// connection the same start's last save made, with its time, try and
// launchers; the save after a report makes none; another start's hold is
// left alone.
func TestAccountHoldWidensTheSavesHold(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	one := interrupted.AccountKey{Account: "octo", Connection: "l-many"}
	acme := interrupted.AccountKey{Account: "octo", Provider: "acme"}
	if _, err := db.HoldAccount(ctx, saveHold("s-1", t0)); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.TakeAccountTry(ctx, one, t0, time.Time{}, t0.Add(30*time.Minute)); err != nil || !ok {
		t.Fatalf("try: %v, %v", ok, err)
	}
	if err := db.NoteAccountAnswer(ctx, one, t0, interrupted.Answer{At: t0.Add(30 * time.Minute), Result: "failed", Detail: "Answered 402."}); err != nil {
		t.Fatal(err)
	}
	r := reportHold("s-1", t0.Add(10*time.Minute))
	r.ResetsAt = t0.Add(5 * time.Hour)
	h, err := db.HoldAccount(ctx, r)
	if err != nil || h.Key() != acme {
		t.Fatalf("report: %+v, %v", h, err)
	}
	list, err := db.AccountHolds(ctx, []string{"octo"}, nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("holds: %+v, %v", list, err)
	}
	got := list[0]
	if got.Key() != acme || !got.Since.Equal(t0) || !got.ResetsAt.Equal(r.ResetsAt) || !got.TriedAt.Equal(t0.Add(30*time.Minute)) ||
		len(got.Answers) != 1 || !slices.Equal(got.Launchers, []string{"l-many"}) || got.Freed() {
		t.Fatalf("hold kept: %+v", got)
	}
	// The hold is found by its new time: a try, and a free, of it work.
	if ok, err := db.FreeAccount(ctx, acme, t0, t0.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("free: %v, %v", ok, err)
	}
	// A save after the report makes no second hold, even once freed.
	if h, err := db.HoldAccount(ctx, saveHold("s-1", t0.Add(11*time.Minute))); err != nil || h.Key() != acme {
		t.Fatalf("a save after the report: %+v, %v", h, err)
	}
	// The report read again brings no freed hold back.
	if h, err := db.HoldAccount(ctx, r); err != nil || !h.Freed() {
		t.Fatalf("the report again: %+v, %v", h, err)
	}
	// Another start's report leaves a connection's hold alone.
	if _, err := db.HoldAccount(ctx, saveHold("s-2", t0.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.HoldAccount(ctx, reportHold("s-3", t0.Add(3*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.AccountHolds(ctx, []string{"octo"}, nil); len(list) != 2 {
		t.Fatalf("holds of two starts: %+v", list)
	}
}

// #1763: two server copies keeping the same start's save and report at
// once, in either order, leave one hold: the provider's, with the
// connection's launcher; and with the provider's hold of another start
// there already, both are merged into it (the save found by the report
// saved before it).
func TestAccountHoldWidensOnceAcrossCopies(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	acme := interrupted.AccountKey{Account: "octo", Provider: "acme"}
	for i := range 6 {
		at := t0.Add(time.Duration(i) * 24 * time.Hour)
		start := fmt.Sprint("s-", i)
		if i%2 == 1 { // the provider's hold of another start, still held
			if _, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Provider: "acme", Repo: "acme/web", Start: "s-old", Since: at.Add(-time.Minute), Launchers: []string{"l-one"}}); err != nil {
				t.Fatal(err)
			}
		}
		r := usage.Report{Repo: "acme/app", ReportID: "r" + start, StartID: start, Kind: "final", End: usage.EndPlanLimit,
			Provider: "acme", Tokens: usage.Tokens{Read: num(1)}}
		if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: at.Add(time.Minute), Login: "octo"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for _, s := range []interrupted.AccountHold{saveHold(start, at), reportHold(start, at.Add(time.Minute)), saveHold(start, at), reportHold(start, at.Add(time.Minute))} {
			wg.Go(func() {
				_, err := db.HoldAccount(ctx, s)
				errs <- err
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		list, err := db.AccountHolds(ctx, []string{"octo"}, nil)
		if err != nil || len(list) != 1 || list[0].Key() != acme || list[0].Freed() || !slices.Contains(list[0].Launchers, "l-many") {
			t.Fatalf("round %d: holds %+v, %v", i, list, err)
		}
		if i%2 == 1 && !slices.Contains(list[0].Launchers, "l-one") {
			t.Fatalf("round %d: the provider's hold lost its launcher: %+v", i, list[0])
		}
		if ok, err := db.FreeAccount(ctx, acme, list[0].Since, at.Add(time.Hour)); err != nil || !ok {
			t.Fatalf("round %d: free: %v, %v", i, ok, err)
		}
	}
}

// #1763: a widening that fails halfway changes nothing: the connection's
// hold is kept as it was, so it is never free in between.
func TestAccountHoldWidenFailingHalfwayKeepsTheHold(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	if _, err := db.HoldAccount(ctx, saveHold("s-1", t0)); err != nil {
		t.Fatal(err)
	}
	// The connection's row can't be deleted: the write fails after the
	// provider's hold is written.
	if _, err := db.pool.Exec(ctx, `CREATE FUNCTION refuse_delete() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'refused'; END $$;
		CREATE TRIGGER refuse_delete BEFORE DELETE ON account_holds FOR EACH ROW WHEN (OLD.connection <> '') EXECUTE FUNCTION refuse_delete()`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.HoldAccount(ctx, reportHold("s-1", t0.Add(time.Minute))); err == nil {
		t.Fatal("the widening didn't fail")
	}
	list, err := db.AccountHolds(ctx, []string{"octo"}, nil)
	if err != nil || len(list) != 1 || list[0].Key() != (interrupted.AccountKey{Account: "octo", Connection: "l-many"}) || list[0].Freed() ||
		!list[0].Covers("l-many", "octo", "") {
		t.Fatalf("holds after the failure: %+v, %v", list, err)
	}
}

// #1763: a report merged into its provider's hold of another start, and
// the same start's last save read after it, still make one hold: the save
// takes the provider its start's report named.
func TestASaveAfterAMergedReportMakesNoHold(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	if _, err := db.HoldAccount(ctx, interrupted.AccountHold{Account: "octo", Provider: "acme", Repo: "acme/web", Start: "s-old", Since: t0}); err != nil {
		t.Fatal(err)
	}
	r := usage.Report{Repo: "acme/app", ReportID: "r1", StartID: "s-1", Kind: "final", End: usage.EndPlanLimit, Provider: "acme", Tokens: usage.Tokens{Read: num(1)}}
	if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: t0.Add(time.Hour), Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.HoldAccount(ctx, reportHold("s-1", t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	h, err := db.HoldAccount(ctx, saveHold("s-1", t0.Add(2*time.Hour)))
	if err != nil || h.Key() != (interrupted.AccountKey{Account: "octo", Provider: "acme"}) {
		t.Fatalf("save: %+v, %v", h, err)
	}
	if list, _ := db.AccountHolds(ctx, []string{"octo"}, nil); len(list) != 1 || !list[0].Covers("l-many", "octo", "") {
		t.Fatalf("holds: %+v", list)
	}
}
