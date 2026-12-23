package route

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// mainFlakyRouter is flakyRouter with ci.rerun_failed_on_main (not the
// pulls' setting) set to on.
func mainFlakyRouter(t *testing.T, on bool, runs ...codehost.Run) (*Router, *flakyRerunFake) {
	t.Helper()
	r, f := flakyRouter(t, false, runs...)
	r.Config.CI.RerunFailedOnMain = on
	return r, f
}

// Main's failed run is re-run once, only with ci.rerun_failed_on_main on,
// and held so no fixer starts meanwhile.
func TestRerunMainReportedFlakyRerunsOnce(t *testing.T) {
	t.Parallel()
	r, f := mainFlakyRouter(t, true, flakyRun(1, "failure", 1), flakyRun(2, "success", 1))
	got, err := r.RerunMainReportedFlaky(context.Background(), "acme/app", rerunSHA, yes)
	if err != nil || got != FlakyRerunStarted {
		t.Fatalf("got %q err %v, want started", got, err)
	}
	if ids := f.ids(); len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("re-ran %v, want run 1", ids)
	}
	if going := r.rerunsGoing("acme/app"); len(going) != 1 {
		t.Fatalf("held re-runs %v, want run 1 held so no fixer starts", going)
	}
}

// Fail closed: setting off (also when only the pulls' setting is on), no
// head, a source that can't re-run, or a refused re-run write nothing.
func TestRerunMainReportedFlakyWritesNothingWhenItMayNot(t *testing.T) {
	t.Parallel()
	r, f := flakyRouter(t, true, flakyRun(1, "failure", 1)) // pulls' setting only
	if got, _ := r.RerunMainReportedFlaky(context.Background(), "acme/app", rerunSHA, yes); got != FlakyRerunOff || len(f.ids()) != 0 {
		t.Fatalf("main's setting off: got %q with %d calls, want off and none", got, len(f.ids()))
	}
	r, f = mainFlakyRouter(t, true, flakyRun(1, "failure", 1))
	if got, _ := r.RerunMainReportedFlaky(context.Background(), "acme/app", " ", yes); got != FlakyRerunOff || len(f.ids()) != 0 {
		t.Fatalf("no head: got %q with %d calls, want off and none", got, len(f.ids()))
	}
	r, f = mainFlakyRouter(t, true, flakyRun(1, "failure", 1))
	f.runsErr = errors.New("down")
	if got, _ := r.RerunMainReportedFlaky(context.Background(), "acme/app", rerunSHA, yes); got != FlakyRerunUnread || len(f.ids()) != 0 {
		t.Fatalf("runs unread: got %q with %d calls, want unread and none", got, len(f.ids()))
	}
	r, f = mainFlakyRouter(t, true, flakyRun(1, "failure", 2))
	if got, _ := r.RerunMainReportedFlaky(context.Background(), "acme/app", rerunSHA, yes); got != FlakyRerunDone || len(f.ids()) != 0 || len(r.rerunsGoing("acme/app")) != 0 {
		t.Fatalf("already re-run: got %q with %d calls, want already_rerun and none held", got, len(f.ids()))
	}
	r, f = mainFlakyRouter(t, true, flakyRun(1, "failure", 1))
	f.result = codehost.RerunNotAllowed
	if got, _ := r.RerunMainReportedFlaky(context.Background(), "acme/app", rerunSHA, yes); got != FlakyRerunNotAllowed || len(r.rerunsGoing("acme/app")) != 0 {
		t.Fatalf("refused: got %q, want not_allowed with nothing held", got)
	}
}

// The repository's own file turns it on too.
func TestRerunMainReportedFlakyOwnFile(t *testing.T) {
	t.Parallel()
	r, f := mainFlakyRouter(t, false, flakyRun(1, "failure", 1))
	r.RerunOn = func(context.Context, string) bool { return true }
	if got, _ := r.RerunMainReportedFlaky(context.Background(), "acme/app", rerunSHA, yes); got != FlakyRerunStarted || len(f.ids()) != 1 {
		t.Fatalf("own file on: got %q with %d calls, want started and one", got, len(f.ids()))
	}
}

// A run that failed again on its second attempt says so in the task.
func TestFixMainBodySaysFailedTwice(t *testing.T) {
	t.Parallel()
	if body := fixMainBody("main", "", []codehost.Run{{ID: "1", Name: "ci", Attempt: 2}}); !strings.Contains(body, failedTwiceNote) {
		t.Errorf("second attempt: body lacks the note:\n%s", body)
	}
	for name, runs := range map[string][]codehost.Run{
		"first attempt": {{ID: "1", Name: "ci", Attempt: 1}},
		"a check":       {{ID: "1", Name: "ci", Kind: codehost.KindCheck, Attempt: 2}},
		"none listed":   nil,
	} {
		if body := fixMainBody("main", "", runs); strings.Contains(body, failedTwiceNote) {
			t.Errorf("%s: body has the note:\n%s", name, body)
		}
	}
}
