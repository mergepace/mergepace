package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

// arT0 is when #7 merged in the auto-revert tests.
var arT0 = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// arCommit is #7's merge commit, as main_red records it.
const arCommit = "abc123def456"

// revertHost is a code host with codehost.Reverter that records each
// revert it is asked for and opens #51, #52….
type revertHost struct {
	codehost.Host
	mu        sync.Mutex
	repoErr   error
	revertErr error
	calls     []revertCall
	merges    []string // the commits merged
}

type revertCall struct {
	RepoID, Title, Body string
	N                   int
}

func (h *revertHost) Info() codehost.Info {
	return codehost.Info{ID: "forge", Kind: "forge", Title: "Forge"}
}

func (h *revertHost) Repo(_ context.Context, path string) (codehost.Repo, error) {
	if h.repoErr != nil {
		return codehost.Repo{}, h.repoErr
	}
	return codehost.Repo{ID: "101", Path: path, DefaultBranch: "main"}, nil
}

func (h *revertHost) RevertChange(_ context.Context, repoID string, n int, title, body string) (codehost.Change, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, revertCall{RepoID: repoID, N: n, Title: title, Body: body})
	if h.revertErr != nil {
		return codehost.Change{}, h.revertErr
	}
	return codehost.Change{Number: 50 + len(h.calls)}, nil
}

func (h *revertHost) Merge(_ context.Context, _ string, _ int, sha string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.merges = append(h.merges, sha)
	return nil
}

func (h *revertHost) reverts() []revertCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]revertCall(nil), h.calls...)
}

// autoRevertApp is a server with merge.auto_revert set to on, the host h,
// #7 merged by Mergepace at arT0 under rule Docs, and main green before it.
func autoRevertApp(t *testing.T, on bool) (*Server, *revertHost) {
	t.Helper()
	cfg := config.Default()
	cfg.Merge.AutoRevert = &on
	app, err := New(nil, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h := &revertHost{}
	app.RevertHost = h
	app.Now = func() time.Time { return arT0.Add(10 * time.Minute) }
	app.Events.Add(events.Event{At: arT0.Add(-time.Hour), Repo: "acme/app", Kind: events.MainGreen, Detail: "000000000000"})
	addMergeRecord(app, 7, events.MergedByMergepace(), arT0)
	return app, h
}

func addMergeRecord(app *Server, pr int, by string, at time.Time) {
	app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.MergeRecorded, PR: pr,
		Detail: events.MergeDetail(events.Merge{Head: "abc1234", By: by, ApprovalsKnown: true, Rule: "Docs"})})
}

// addRed records main turning red on #7's merge commit (pr 0: not known).
func addRed(app *Server, pr int) events.Event {
	e := events.Event{At: arT0.Add(5 * time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: pr, Detail: arCommit}
	app.Events.Add(e)
	return e
}

// eventsOf is app's events of kind in acme/app, newest first.
func eventsOf(app *Server, kind string) []events.Event {
	var out []events.Event
	seen := map[events.Event]bool{}
	for _, list := range [][]events.Event{app.Events.KeptLonger("acme/app"), app.Events.Recent("acme/app", events.KeepPerRepo)} {
		for _, e := range list {
			if e.Kind == kind && !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// #5307: with merge.auto_revert on, main turning red on a merge Mergepace
// made opens one revert through the code host, with the design's body
// line and why Mergepace opened it; an auto_reverted audit event names it,
// and Undo this merge then links to it. The same event again opens none.
func TestAutoRevertOpensOneRevert(t *testing.T) {
	t.Parallel()
	app, h := autoRevertApp(t, true)
	red := addRed(app, 7)
	app.autoRevert(context.Background(), "acme/app", red)
	got := h.reverts()
	if len(got) != 1 {
		t.Fatalf("reverts %+v, want one", got)
	}
	want := "Undoes #7, which broke `main`: tests passed before it merged and failed after.\n\n" +
		"**Next:** merge this to get `main` working again, or close it if you fix it another way.\n\n" +
		"<details><summary>For engineers</summary>\n\n" +
		"Merged by Mergepace on Mon 30 Nov, 10:00 UTC under \"Docs\".\n" +
		"Setting: `merge.auto_revert`.\n\n</details>\n"
	if c := got[0]; c.RepoID != "101" || c.N != 7 || c.Title != "Revert #7" || c.Body != want {
		t.Fatalf("revert %+v\nwant body %q", c, want)
	}
	done := eventsOf(app, events.AutoReverted)
	if len(done) != 1 || done[0].PR != 7 || done[0].Detail != "51" || !events.IsAudit(done[0].Kind) {
		t.Fatalf("auto_reverted events %+v", done)
	}
	if v := app.undoFacts("acme/app", 7); v.Revert != 51 {
		t.Errorf("Undo this merge doesn't name the revert: %+v", v)
	}
	// A repeated webhook (the same main_red handled again).
	app.autoRevert(context.Background(), "acme/app", red)
	if n := len(h.reverts()); n != 1 {
		t.Fatalf("the same event opened %d reverts", n)
	}
	if s := eventsOf(app, events.AutoRevertSkipped); len(s) != 0 {
		t.Errorf("skipped events after a revert: %+v", s)
	}
}

// noReverter is a code host without codehost.Reverter.
type noReverter struct{ codehost.Host }

func (noReverter) Info() codehost.Info { return codehost.Info{Title: "Forge"} }

// failingAutoReverts is an AutoRevertStore that can't answer.
type failingAutoReverts struct{}

func (failingAutoReverts) TakeAutoRevert(context.Context, string, string, int, time.Time) (bool, error) {
	return false, errors.New("database down")
}

func (failingAutoReverts) SetAutoRevert(context.Context, string, string, int) error {
	return errors.New("database down")
}

func (failingAutoReverts) AutoRevertOf(context.Context, string, string) (int, int, error) {
	return 0, 0, errors.New("database down")
}

// #5307: no revert, and (while the setting is on) an auto_revert_skipped
// event saying why, whenever a fact says no or can't be read.
func TestAutoRevertRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		on   bool
		pr   int
		edit func(app *Server, h *revertHost)
		why  string // "" : no skipped event
	}{
		{name: "setting off", on: false, pr: 7},
		{name: "a person's merge", on: true, pr: 8, why: "Mergepace didn't merge #8",
			edit: func(app *Server, _ *revertHost) {
				addMergeRecord(app, 8, events.MergedByPerson(), arT0.Add(time.Minute))
			}},
		{name: "no record of the merge", on: true, pr: 9, why: "Mergepace didn't merge #9"},
		{name: "a person merged after it", on: true, pr: 7, why: "#8 merged after #7",
			edit: func(app *Server, _ *revertHost) {
				app.Events.Add(events.Event{At: arT0.Add(2 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 8, Detail: "person fix-docs"})
			}},
		{name: "not the newest Mergepace merge", on: true, pr: 7, why: "#8 merged after #7",
			edit: func(app *Server, _ *revertHost) {
				addMergeRecord(app, 8, events.MergedByMergepace(), arT0.Add(2*time.Minute))
			}},
		{name: "the commit before also failed", on: true, pr: 7, why: "already failing",
			edit: func(app *Server, _ *revertHost) {
				app.Events.Add(events.Event{At: arT0.Add(-time.Minute), Repo: "acme/app", Kind: events.MainRed, Detail: "fff000fff000"})
			}},
		{name: "the merge isn't known", on: true, pr: 0, why: "couldn't tell which pull request"},
		{name: "a host without a revert", on: true, pr: 7, why: "can't undo a merge",
			edit: func(app *Server, _ *revertHost) { app.RevertHost = noReverter{} }},
		{name: "the repository can't be read", on: true, pr: 7, why: "couldn't reach",
			edit: func(_ *Server, h *revertHost) { h.repoErr = errors.New("timeout") }},
		{name: "the saved reverts can't be read", on: true, pr: 7, why: "couldn't check whether #7 was undone before",
			edit: func(app *Server, _ *revertHost) { app.AutoReverts = failingAutoReverts{} }},
		{name: "undone by a person already", on: true, pr: 7,
			edit: func(app *Server, _ *revertHost) {
				app.Events.Add(events.Event{At: arT0.Add(time.Minute), Repo: "acme/app", Kind: events.MergeUndone, PR: 7, Detail: "50"})
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, h := autoRevertApp(t, c.on)
			if c.edit != nil {
				c.edit(app, h)
			}
			app.autoRevert(context.Background(), "acme/app", addRed(app, c.pr))
			if got := h.reverts(); len(got) != 0 {
				t.Fatalf("opened %+v", got)
			}
			if done := eventsOf(app, events.AutoReverted); len(done) != 0 {
				t.Fatalf("auto_reverted %+v", done)
			}
			skipped := eventsOf(app, events.AutoRevertSkipped)
			if c.why == "" {
				if len(skipped) != 0 {
					t.Fatalf("skipped events %+v, want none", skipped)
				}
				return
			}
			if len(skipped) != 1 || !strings.Contains(skipped[0].Detail, c.why) {
				t.Fatalf("skipped events %+v, want one saying %q", skipped, c.why)
			}
		})
	}
}

// Main passing again before the event is handled undoes nothing.
func TestAutoRevertMainGreenAgain(t *testing.T) {
	t.Parallel()
	app, h := autoRevertApp(t, true)
	red := addRed(app, 7)
	app.Events.Add(events.Event{At: arT0.Add(6 * time.Minute), Repo: "acme/app", Kind: events.MainGreen, Detail: "999999999999"})
	app.autoRevert(context.Background(), "acme/app", red)
	if got := h.reverts(); len(got) != 0 {
		t.Fatalf("opened %+v", got)
	}
	if s := eventsOf(app, events.AutoRevertSkipped); len(s) != 1 || !strings.Contains(s[0].Detail, "pass on main again") {
		t.Fatalf("skipped %+v", s)
	}
}

// A revert the code host didn't open is said, and never tried again by
// itself: the answer may have been lost after it opened.
func TestAutoRevertHostRefusesOnce(t *testing.T) {
	t.Parallel()
	app, h := autoRevertApp(t, true)
	h.revertErr = errors.New("forbidden")
	red := addRed(app, 7)
	app.autoRevert(context.Background(), "acme/app", red)
	app.autoRevert(context.Background(), "acme/app", red)
	if n := len(h.reverts()); n != 1 {
		t.Fatalf("asked %d times, want once", n)
	}
	if s := eventsOf(app, events.AutoRevertSkipped); len(s) != 1 || !strings.Contains(s[0].Detail, "didn't open the revert of #7") {
		t.Fatalf("skipped %+v", s)
	}
}

// Settings that can't be read open nothing and say so (fail closed).
func TestAutoRevertSettingsUnreadable(t *testing.T) {
	t.Parallel()
	app, ids := idApp(t, func(st *settings.Settings) { st.ClaimMinutes = 60 })
	h := &revertHost{}
	app.RevertHost = h
	addMergeRecord(app, 7, events.MergedByMergepace(), arT0)
	ids.set("acme/app", "")
	app.autoRevert(context.Background(), "acme/app", addRed(app, 7))
	if got := h.reverts(); len(got) != 0 {
		t.Fatalf("opened %+v", got)
	}
	if s := eventsOf(app, events.AutoRevertSkipped); len(s) != 1 || !strings.Contains(s[0].Detail, "couldn't read this repository's settings") {
		t.Fatalf("skipped %+v", s)
	}
}

// Two server copies on one database, each handling the same main_red,
// open one revert; a restart (a new copy with no events in memory) opens
// none either.
func TestAutoRevertOnceAcrossCopies(t *testing.T) {
	t.Parallel()
	url := sharedURL(t)
	h := &revertHost{}
	copyOn := func() *Server {
		app, _ := autoRevertApp(t, true)
		app.RevertHost = h
		app.AutoReverts = openShared(t, url)
		return app
	}
	a, b := copyOn(), copyOn()
	var wg sync.WaitGroup
	for _, app := range []*Server{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			app.autoRevert(context.Background(), "acme/app", addRed(app, 7))
		}()
	}
	wg.Wait()
	if n := len(h.reverts()); n != 1 {
		t.Fatalf("two copies opened %d reverts", n)
	}
	restarted := copyOn()
	restarted.autoRevert(context.Background(), "acme/app", addRed(restarted, 7))
	if n := len(h.reverts()); n != 1 {
		t.Fatalf("after a restart: %d reverts", n)
	}
}

// From the event itself: a failing check on main's head, delivered as a
// webhook, records main_red and opens the revert in the same delivery's
// work; the same delivery again opens no second one.
func TestAutoRevertFromWebhook(t *testing.T) {
	t.Parallel()
	d := newDueHookServer(t, duework.Requests)
	on := true
	d.Config.Merge.AutoRevert = &on
	h := &revertHost{}
	d.RevertHost = h
	d.Router.Src.(*mainHost).merged[arCommit] = 7
	d.mainHeads().note("acme/app", arCommit)
	d.Events.Add(events.Event{At: tickNow.Add(-time.Hour), Repo: "acme/app", Kind: events.MainGreen, Detail: "000000000000"})
	addMergeRecord(d.Server, 7, events.MergedByMergepace(), tickNow.Add(-10*time.Minute))
	if w, _ := d.deliverCheck(t, 1, arCommit, "failure", ""); w.Code >= 300 {
		t.Fatalf("delivery answered %d: %s", w.Code, w.Body)
	}
	if got := h.reverts(); len(got) != 1 || got[0].N != 7 {
		t.Fatalf("reverts %+v, want one of #7", got)
	}
	d.deliverCheck(t, 1, arCommit, "failure", "")
	d.deliverCheck(t, 2, arCommit, "failure", "")
	if n := len(h.reverts()); n != 1 {
		t.Fatalf("repeated deliveries opened %d reverts", n)
	}
}

// #5308: the revert autoRevert opens is recognised as the fix for main's
// break, from the saved revert or, without saved reverts, this copy's
// memory; the merge it undoes, another number and a person's revert are
// not.
func TestAutoRevertIsTheFixForMain(t *testing.T) {
	t.Parallel()
	for _, saved := range []bool{false, true} {
		app, _ := autoRevertApp(t, true)
		if saved {
			app.AutoReverts = &memAutoReverts{}
		}
		red := addRed(app, 7)
		if app.ownRevertFixesMain(context.Background(), "acme/app", 51) {
			t.Fatalf("saved %v: #51 recognised before it was opened", saved)
		}
		app.autoRevert(context.Background(), "acme/app", red)
		if !app.ownRevertFixesMain(context.Background(), "acme/app", 51) {
			t.Errorf("saved %v: the revert #51 isn't the fix for main", saved)
		}
		for _, pr := range []int{7, 52, 0} {
			if app.ownRevertFixesMain(context.Background(), "acme/app", pr) {
				t.Errorf("saved %v: #%d recognised", saved, pr)
			}
		}
		// Main passes again: the revert is no longer the fix of a break.
		app.Events.Add(events.Event{At: arT0.Add(8 * time.Minute), Repo: "acme/app", Kind: events.MainGreen, Detail: "fedcba987654"})
		if app.ownRevertFixesMain(context.Background(), "acme/app", 51) {
			t.Errorf("saved %v: recognised after main passed again", saved)
		}
	}
}

// ReportCheck takes the merge check (the tests that merge through this host
// don't look at it).
func (h *revertHost) ReportCheck(context.Context, string, string, codehost.Check) error { return nil }
