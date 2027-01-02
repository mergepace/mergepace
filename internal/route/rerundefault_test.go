package route

import (
	"context"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
)

// The default is on only with every fact known and allowing it: left to
// the default, not kept off by the repository's file or an older off,
// agents may take tasks, and the code host lets Mergepace write to CI.
func TestRerunDefaultOn(t *testing.T) {
	t.Parallel()
	all := RerunDefault{Left: true, TakesTasks: true, CIWrite: true}
	if !all.On() {
		t.Fatal("every fact allows it, and it is off")
	}
	for name, f := range map[string]func(*RerunDefault){
		"somebody chose it":      func(d *RerunDefault) { d.Left = false },
		"the file keeps it off":  func(d *RerunDefault) { d.FileOff = true },
		"turned off before":      func(d *RerunDefault) { d.OffBefore = true },
		"watch only, or unread":  func(d *RerunDefault) { d.TakesTasks = false },
		"no CI write permission": func(d *RerunDefault) { d.CIWrite = false },
	} {
		d := all
		f(&d)
		if d.On() {
			t.Errorf("%s: on by default", name)
		}
	}
}

// defaultAsks records what RerunByDefault was asked, answering on.
type defaultAsks struct {
	mu   sync.Mutex
	asks []string
	on   bool
}

func (d *defaultAsks) hook(_ context.Context, _, key string, act bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	w := "read"
	if act {
		w = "act"
	}
	d.asks = append(d.asks, key+" "+w)
	return d.on
}

func (d *defaultAsks) got() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.asks...)
}

// A stopped run is re-run once where ci.rerun_stopped_on_pulls is on only by
// Mergepace's default: the re-run asks as one about to write, a page's read
// only reads.
func TestRerunStoppedPullByDefault(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, false)
	d := &defaultAsks{on: true}
	r.RerunByDefault = d.hook
	if !r.RerunStoppedOnFor(context.Background(), "acme/app", nil) {
		t.Fatal("a page reads it as off")
	}
	res, asked, err := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes)
	if err != nil || !asked || res != codehost.RerunStarted || f.count() != 1 {
		t.Fatalf("res %q asked %v err %v calls %d, want one started re-run", res, asked, err, f.count())
	}
	if got := d.got(); len(got) != 2 || got[0] != config.RerunStoppedOnPullsKey+" read" || got[1] != config.RerunStoppedOnPullsKey+" act" {
		t.Fatalf("asked %v", got)
	}
	// Once per run, as when a person turned it on.
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || f.count() != 1 {
		t.Fatalf("asked again: %v, calls %d", asked, f.count())
	}
}

// Where somebody chose the setting (false in the server's file, a level or
// the page), the default is never asked and nothing is re-run; a default
// that is off (not told yet, no permission, watch only) re-runs nothing.
func TestRerunStoppedPullDefaultOffMakesNoCall(t *testing.T) {
	t.Parallel()
	r, f := stoppedPull(t, false)
	d := &defaultAsks{on: true}
	r.RerunByDefault = d.hook
	r.Config.CI.RerunStoppedOnPullsSet = true
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || f.count() != 0 || len(d.got()) != 0 {
		t.Fatalf("chosen off: asked %v, calls %d, default asked %v", asked, f.count(), d.got())
	}
	r, f = stoppedPull(t, false)
	r.RerunByDefault = (&defaultAsks{}).hook
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || f.count() != 0 {
		t.Fatalf("default off: asked %v, calls %d", asked, f.count())
	}
	// Without the hook, the default is off.
	r, f = stoppedPull(t, false)
	if _, asked, _ := r.RerunStoppedPull(context.Background(), "acme/app", stoppedRun("cancelled", 1), 5, nil, yes); asked || f.count() != 0 {
		t.Fatalf("no hook: asked %v, calls %d", asked, f.count())
	}
}

// A flaky report re-runs the failed jobs where
// ci.rerun_reported_flaky_on_pulls is on only by default; chosen off, it
// doesn't.
func TestRerunReportedFlakyByDefault(t *testing.T) {
	t.Parallel()
	r, f := flakyRouter(t, false, flakyRun(1, "failure", 1))
	d := &defaultAsks{on: true}
	r.RerunByDefault = d.hook
	if got, err := r.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, nil, yes); err != nil || got != FlakyRerunStarted || len(f.ids()) != 1 {
		t.Fatalf("got %q err %v ids %v, want one started re-run", got, err, f.ids())
	}
	if got := d.got(); len(got) != 1 || got[0] != config.RerunReportedFlakyOnPullsKey+" act" {
		t.Fatalf("asked %v", got)
	}
	r, f = flakyRouter(t, false, flakyRun(1, "failure", 1))
	r.RerunByDefault = d.hook
	r.Config.CI.RerunReportedFlakyOnPullsSet = true
	if got, _ := r.RerunReportedFlaky(context.Background(), "acme/app", 5, rerunSHA, nil, yes); got != FlakyRerunOff || len(f.ids()) != 0 {
		t.Fatalf("chosen off: got %q ids %v", got, f.ids())
	}
}

// ci.rerun_failed_on_main by default: the re-run asks as one about to
// write, and Setup's row (RerunOnFor) counts only a person's on, so no row
// asks for the permission because of the default. A lock that holds it off
// leaves nothing to the default.
func TestRerunOnMainByDefault(t *testing.T) {
	t.Parallel()
	r, _ := stoppedPull(t, false)
	d := &defaultAsks{on: true}
	r.RerunByDefault = d.hook
	if !r.rerunOn(context.Background(), "acme/app") {
		t.Fatal("off where it is on by default")
	}
	if r.RerunOnFor(context.Background(), "acme/app") {
		t.Fatal("Setup's row counts the default")
	}
	if got := d.got(); len(got) != 1 || got[0] != config.RerunFailedOnMainKey+" act" {
		t.Fatalf("asked %v", got)
	}
	r.Config.CI.RerunFailedOnMainHeldOff = true
	if r.rerunOn(context.Background(), "acme/app") {
		t.Fatal("on by default under a lock that holds it off")
	}
}
