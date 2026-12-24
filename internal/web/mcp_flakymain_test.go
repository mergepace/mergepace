package web

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
)

// flakyMainHost is main's red state (brakeHost) on a commit whose failed
// first-attempt run can be listed and re-run; reruns counts the re-runs.
type flakyMainHost struct {
	brakeHost
	reruns atomic.Int32
}

func (h *flakyMainHost) CICommitRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return []codehost.Run{{ID: "9", Name: "ci", SHA: "bad0bad0bad0", Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 1}}, nil
}

func (h *flakyMainHost) RerunCI(context.Context, string, string) (codehost.RerunResult, error) {
	h.reruns.Add(1)
	return codehost.RerunStarted, nil
}

// flakyMainSetup is a server with main red on one commit and octo's fix-main
// claim; on turns ci.rerun_failed_on_main on.
func flakyMainSetup(t *testing.T, on bool) (*Server, *flakyMainHost, lease.Lease, context.Context) {
	t.Helper()
	app, _ := approvedSite(t, true)
	redMain(app)
	host := &flakyMainHost{brakeHost: app.Router.Src.(brakeHost)}
	app.Router.Src = host
	app.Router.RerunOn = func(context.Context, string) bool { return on } // the repository's own file
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/builder-1", lease.AccountHolder(1), route.FixMainRef, nil, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	return app, host, l, ctx
}

// #6445: a fix-main builder's report re-runs main's failed jobs once (the
// setting on), and ends the claim.
func TestReportFlakyMainRerunsOnceAndEndsTheClaim(t *testing.T) {
	t.Parallel()
	app, host, l, ctx := flakyMainSetup(t, true)
	got, err := app.reportFlakyMain(ctx, "acme/app", "octo/builder-1", l.ID, "TestRace")
	if err != nil {
		t.Fatal(err)
	}
	ans := got.(flakyMainAnswer)
	if ans.Status != "released" || ans.Rerun != string(route.FlakyRerunStarted) || host.reruns.Load() != 1 || !strings.Contains(ans.Message, "failed twice") {
		t.Fatalf("answer %+v with %d re-runs, want released, started once", ans, host.reruns.Load())
	}
	if _, ok, _ := app.Router.Leases.Lookup(l.ID, time.Now()); ok {
		t.Error("the fix-main claim is still held")
	}
	// The claim is gone: a second report finds nothing and re-runs nothing.
	if _, err := app.reportFlakyMain(ctx, "acme/app", "octo/builder-1", l.ID, "TestRace"); err == nil || host.reruns.Load() != 1 {
		t.Errorf("second report: err %v with %d re-runs, want a refusal and still one", err, host.reruns.Load())
	}
}

// Fail closed: with the setting off nothing is re-run, the claim still ends
// and the answer says what to do.
func TestReportFlakyMainOffRerunsNothing(t *testing.T) {
	t.Parallel()
	app, host, l, ctx := flakyMainSetup(t, false)
	got, err := app.reportFlakyMain(ctx, "acme/app", "octo/builder-1", l.ID, "TestRace")
	if err != nil {
		t.Fatal(err)
	}
	ans := got.(flakyMainAnswer)
	if ans.Rerun != string(route.FlakyRerunOff) || host.reruns.Load() != 0 || ans.Task != "off" || !strings.Contains(ans.Message, "ci.rerun_failed_on_main") {
		t.Fatalf("answer %+v with %d re-runs, want off and none", ans, host.reruns.Load())
	}
	if _, ok, _ := app.Router.Leases.Lookup(l.ID, time.Now()); ok {
		t.Error("the fix-main claim is still held")
	}
}

// Only the claim's own run, and only a fix-main claim, may report; nothing
// is re-run or ended otherwise.
func TestReportFlakyMainRefusesOtherClaims(t *testing.T) {
	t.Parallel()
	app, host, l, ctx := flakyMainSetup(t, true)
	other, _ := app.Router.Leases.GrantBy("acme/app", "octo/b2", lease.AccountHolder(1), "#8", []string{"a.go"}, time.Hour, time.Now())
	if _, err := app.reportFlakyMain(ctx, "acme/app", "octo/builder-1", other.ID, "TestRace"); err == nil {
		t.Error("a claim for another task was accepted")
	}
	stranger := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "eve", ID: 2})
	if _, err := app.reportFlakyMain(stranger, "acme/app", "eve/b", l.ID, "TestRace"); err == nil {
		t.Error("another person's report was accepted")
	}
	if _, err := app.reportFlakyMain(ctx, "acme/other", "octo/builder-1", l.ID, "TestRace"); err == nil {
		t.Error("a report for another repository was accepted")
	}
	if host.reruns.Load() != 0 {
		t.Errorf("%d re-runs, want none", host.reruns.Load())
	}
	if _, ok, _ := app.Router.Leases.Lookup(l.ID, time.Now()); !ok {
		t.Error("a refused report ended the claim")
	}
}

// With main green again nothing is re-run (the fix-main claim ends by
// itself then, so the report finds none).
func TestReportFlakyMainGreenRerunsNothing(t *testing.T) {
	t.Parallel()
	app, host, l, ctx := flakyMainSetup(t, true)
	greenMain(app)
	if _, err := app.reportFlakyMain(ctx, "acme/app", "octo/builder-1", l.ID, "TestRace"); err == nil || host.reruns.Load() != 0 {
		t.Fatalf("err %v with %d re-runs, want a refusal and none", err, host.reruns.Load())
	}
}
