package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// When what Mergepace recorded of earlier deletions can't be read, the
// owner is told to try again (503), and nothing is asked (#2059).
func TestDeleteOrgDataRecordedUnread(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1, readErr: errors.New("database down")}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	ownerHost(t, app, h, http.StatusOK, 1)
	req := ownerRequest(srv, c)
	if id, err := app.mayDeleteOrg(req(http.MethodGet, ""), "octo/app", true); id != 0 || !errors.Is(err, errOwnerUnchecked) {
		t.Fatalf("may delete: %v, %v; want errOwnerUnchecked", id, err)
	}
	if v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app"); v == nil || v.Refused != ownerUncheckedText || v.Uninstall {
		t.Fatalf("view: %+v", v)
	}
	if code, page := pressOrgDelete(app, req); code != http.StatusServiceUnavailable || !strings.Contains(page, "Mergepace couldn&#39;t check this account with GitHub. Try again in a minute.") {
		t.Errorf("pressed: %d\n%s", code, page)
	}
	if len(od.asked) != 0 {
		t.Errorf("deleting was asked for: %+v", od.asked)
	}
}

// Batches run one at a time per server copy, until none is due.
func TestRunOrgDeletesUntilNoneDue(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{
		"a": {Org: "a", Total: 2},
		"b": {Org: "b", Total: 1, Due: time.Now().Add(time.Hour)},
	}}
	app.runOrgDeletes(context.Background(), od)
	if d := od.rows["a"]; d.Finished.IsZero() || d.Done != 2 {
		t.Errorf("a: %+v", d)
	}
	if d := od.rows["b"]; !d.Started.IsZero() {
		t.Errorf("b started before it was due: %+v", d)
	}
}

// #1906: before a deletion after an uninstall starts, GitHub is asked
// again whether the App reaches the repositories it was removed from: it
// does (the "created" delivery was lost), the deletion is called off; a
// read that fails leaves it waiting; it reaches none, the deletion runs.
func TestRunOrgDeletesChecksUninstallFirst(t *testing.T) {
	t.Parallel()
	var answer atomic.Int32 // the status GitHub answers for acme/app
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := int(answer.Load()); code != http.StatusOK {
			http.Error(w, `{"message":"no"}`, code)
			return
		}
		io.WriteString(w, `{"id":5,"full_name":"acme/app"}`)
	}))
	defer gh.Close()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now,
		GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}}
	waiting := func() *fakeOrgDeletes {
		return &fakeOrgDeletes{rows: map[string]store.OrgDelete{"acme": {
			Org: "acme", Reason: store.OrgDeleteUninstalled, Total: 1, Repos: []string{"acme/app"},
			Due: time.Now().Add(-time.Minute),
		}}}
	}

	// Installed again, but its delivery was lost: kept.
	answer.Store(http.StatusOK)
	od := waiting()
	app.runOrgDeletes(context.Background(), od)
	if _, still := od.rows["acme"]; still || len(od.installed) != 1 {
		t.Errorf("reached again: rows %+v, installed %v", od.rows, od.installed)
	}

	// GitHub can't be read: it waits.
	answer.Store(http.StatusUnprocessableEntity)
	od = waiting()
	app.runOrgDeletes(context.Background(), od)
	if d := od.rows["acme"]; !d.Started.IsZero() || len(od.checked) != 0 {
		t.Errorf("started without a confirmed check: %+v", d)
	}

	// Still uninstalled: it runs (on another copy: this one waits a while
	// after the failed check above).
	answer.Store(http.StatusNotFound)
	od = waiting()
	(&Server{Log: app.Log, Now: time.Now, GitHub: app.GitHub}).runOrgDeletes(context.Background(), od)
	if d := od.rows["acme"]; d.Finished.IsZero() {
		t.Errorf("confirmed uninstalled, not deleted: %+v", d)
	}

	// No code host to ask: it waits.
	od = waiting()
	(&Server{Log: app.Log, Now: time.Now}).runOrgDeletes(context.Background(), od)
	if d := od.rows["acme"]; !d.Started.IsZero() {
		t.Errorf("started with no code host to ask: %+v", d)
	}
}

// #2008: with no page views and no webhook deliveries, the runner the
// server starts every few minutes (DeleteOrgsDue) deletes the data of an
// organization whose app was uninstalled everywhere once 30 days have
// passed, and not before; installed again within the 30 days, everything
// is kept. Two server copies running it at once delete it once.
func TestDeleteOrgsDueAfterUninstall(t *testing.T) {
	t.Parallel()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound) // the app reaches no repository
	}))
	defer gh.Close()
	start := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	copyOf := func(od *fakeOrgDeletes) *Server {
		return &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: now,
			GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)},
			Launch: launchDeps{Store: orgDeleteLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, od}}}
	}
	uninstalled := func() *fakeOrgDeletes {
		od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
		if err := od.OrgUninstalled(context.Background(), "acme", "github.com", "7", []string{"acme/app"}, start); err != nil {
			t.Fatal(err)
		}
		d := od.rows["acme"]
		d.Total = 3
		od.rows["acme"] = d
		return od
	}
	ctx := context.Background()

	od := uninstalled()
	a, b := copyOf(od), copyOf(od)
	clock.Store(start.Add(store.OrgDeleteWait - time.Minute).UnixNano())
	a.DeleteOrgsDue(ctx)
	if d := od.rows["acme"]; !d.Started.IsZero() {
		t.Fatalf("deleted before 30 days: %+v", d)
	}
	clock.Store(start.Add(store.OrgDeleteWait + time.Minute).UnixNano())
	var wg sync.WaitGroup
	for _, s := range []*Server{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); s.DeleteOrgsDue(ctx) }()
	}
	wg.Wait()
	if d := od.rows["acme"]; d.Finished.IsZero() || d.Done != 3 {
		t.Fatalf("not deleted, or deleted twice, after 30 days: %+v", d)
	}

	// Installed again within the 30 days: kept.
	od = uninstalled()
	a = copyOf(od)
	clock.Store(start.Add(10 * 24 * time.Hour).UnixNano())
	if _, err := od.OrgInstalled(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	clock.Store(start.Add(store.OrgDeleteWait + time.Hour).UnixNano())
	a.DeleteOrgsDue(ctx)
	if d, ok := od.rows["acme"]; ok {
		t.Fatalf("installed again, still deleted: %+v", d)
	}

	// While a run is going on this copy, another start does nothing.
	od = uninstalled()
	a = copyOf(od)
	a.orgDeleter().running.Store(true)
	a.DeleteOrgsDue(ctx)
	if d := od.rows["acme"]; !d.Started.IsZero() {
		t.Fatalf("a second run started on the same copy: %+v", d)
	}
}

// #2027: while a deletion is due but hasn't started, waits to confirm the
// app is still uninstalled, or is still counting, the page says so
// without a "0 of 0"; the count shows once there is a total.
func TestDeleteOrgDataProgressWords(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	ownerHost(t, app, h, http.StatusOK, 1)
	req := ownerRequest(srv, c)
	app.orgDeleter().running.Store(true) // no batch runs meanwhile
	now := app.Now()
	host := app.GitHub.Host()
	for _, tc := range []struct {
		name     string
		d        store.OrgDelete
		want     string
		unwanted string
	}{
		{"due, not started", store.OrgDelete{Reason: store.OrgDeleteAsked, Due: now.Add(-time.Minute)}, "Deleting…</p>", "of 0"},
		{"after an uninstall, not confirmed", store.OrgDelete{Reason: store.OrgDeleteUninstalled, Due: now.Add(-time.Minute)}, "Waiting to confirm the app is uninstalled from octo…", "Deleting…"},
		{"after an uninstall, confirmed", store.OrgDelete{Reason: store.OrgDeleteUninstalled, Due: now.Add(-time.Minute)}, "Deleting…</p>", "Waiting"},
		{"counting", store.OrgDelete{Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 2, Total: 2, Counting: true}, "Deleting…</p>", "2 of 2"},
		{"counted", store.OrgDelete{Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 2, Total: 9}, "Deleting… (2 of 9)", "Waiting"},
	} {
		d := tc.d
		d.Org, d.Host, d.OwnerID = "octo", host, "1"
		od.mu.Lock()
		od.rows["octo"] = d
		od.checked = nil
		if strings.HasSuffix(tc.name, ", confirmed") {
			od.checked = map[string]time.Time{"octo": now}
		}
		od.mu.Unlock()
		v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
		if v == nil || !v.Deleting {
			t.Fatalf("%s: view %+v", tc.name, v)
		}
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "acme/app", &leaveView{Org: v, Left: app.stopLeft("acme/app")}, ""))
		if page := rec.Body.String(); !strings.Contains(page, tc.want) || strings.Contains(page, tc.unwanted) {
			t.Errorf("%s: want %q, not %q\n%s", tc.name, tc.want, tc.unwanted, page)
		}
	}
}

// #2027: when the button can't start the deletion, the reason shows in its
// card, next to the button, not at the top of the page.
func TestDeleteOrgDataErrorNextToTheButton(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1, askErr: errors.New("database down")}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	ownerHost(t, app, h, http.StatusOK, 1)
	recordOwner(app, od, "1")
	req := ownerRequest(srv, c)
	code, page := pressOrgDelete(app, req)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("pressed: %d\n%s", code, page)
	}
	card := strings.Index(page, `id="org-delete-title"`)
	msg := strings.Index(page, "Mergepace couldn&#39;t start deleting just now.")
	button := strings.Index(page, `name="delete" value="org"`)
	if card < 0 || msg < card || button < msg {
		t.Errorf("the error isn't in the card, before the button (card %d, error %d, button %d):\n%s", card, msg, button, page)
	}
}

// #2027: an organization whose batch fails waits; the other due
// deletions go on in the same run.
func TestRunOrgDeletesPastAFailure(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	od := &fakeOrgDeletes{failing: "a", rows: map[string]store.OrgDelete{
		"a": {Org: "a", Total: 1},
		"b": {Org: "b", Total: 2},
	}}
	app.runOrgDeletes(context.Background(), od)
	if d := od.rows["b"]; d.Finished.IsZero() {
		t.Errorf("b waited behind a failing organization: %+v", d)
	}
	if od.failed != 1 || !od.rows["a"].Finished.IsZero() {
		t.Errorf("a: %d failures, %+v", od.failed, od.rows["a"])
	}
}

// #2184, #2247: a deletion whose last batch failed says, under its
// progress, that it tries again on its own; one that went through since
// doesn't. It is read from the deletion (the database), so every server
// copy says the same.
func TestDeleteOrgDataRetryingWords(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	ownerHost(t, app, h, http.StatusOK, 1)
	req := ownerRequest(srv, c)
	app.orgDeleter().running.Store(true) // no batch runs meanwhile
	now := app.Now()
	od.rows["octo"] = store.OrgDelete{Org: "octo", Host: app.GitHub.Host(), OwnerID: "1", Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 2, Total: 9}
	const hint = "The last batch didn't go through. Mergepace tries again on its own: nothing to do."
	page := func() string {
		v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "acme/app", &leaveView{Org: v, Left: app.stopLeft("acme/app")}, ""))
		return rec.Body.String()
	}
	if p := page(); strings.Contains(p, hint) {
		t.Fatalf("retrying with no failed batch:\n%s", p)
	}
	set := func(fails int) {
		od.mu.Lock()
		d := od.rows["octo"]
		d.Fails, d.Failed = fails, fails > 0
		od.rows["octo"] = d
		od.mu.Unlock()
	}
	set(1)
	if p := page(); !strings.Contains(p, "Deleting… (2 of 9)") || !strings.Contains(p, hint) {
		t.Fatalf("after a failed batch:\n%s", p)
	}
	set(0)
	if p := page(); strings.Contains(p, hint) {
		t.Fatalf("after a batch went through:\n%s", p)
	}
}

// #2368: a deletion under way without its code host ends each run
// waiting for it, which isn't a failure that goes away on its own: the
// page says what to do (press the button again here, on a server that
// knows its code host; else ask whoever runs it), not "nothing to do".
func TestDeleteOrgDataWaitsForHostWords(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	// The owner's ID recorded at take-on: the deletion, without its code
	// host, records none that counts.
	app.Launch.Store = ownerLaunchers{orgDeleteLaunchers{fl, od}, &fakeRepoOwners{owners: map[string]store.RepoOwners{"octo": {IDs: []int64{1}}}}}
	ownerHost(t, app, h, http.StatusOK, 1)
	req := ownerRequest(srv, c)
	app.orgDeleter().running.Store(true) // no batch runs meanwhile
	now := app.Now()
	// Its last batch waited for its code host (Fails, not Failed): not a
	// failure, so the page doesn't say a batch didn't go through (#2437).
	od.rows["octo"] = store.OrgDelete{Org: "octo", OwnerID: "1", Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 2, Fails: 1, RetryAfter: now.Add(time.Minute)}
	const retry = "Mergepace tries again on its own"
	v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
	if v == nil || !v.Deleting || !v.NoHost || !v.CanFillHost || v.Retrying {
		t.Fatalf("view: %+v", v)
	}
	rec := httptest.NewRecorder()
	renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, ""))
	p := rec.Body.String()
	if strings.Contains(p, retry) || strings.Contains(p, "didn't go through") {
		t.Errorf("says a batch failed:\n%s", p)
	}
	inOrder(t, p, "Deleting…", "without knowing its GitHub server, so its projects and its repositories' settings wait. Press <strong>Delete this account's data</strong> below to delete them too.",
		`name="delete" value="org"`, "Delete this account's data</button>")

	// A real failure is said next to it (#2437), without "nothing to do":
	// the button above is still the next step.
	od.rows["octo"] = store.OrgDelete{Org: "octo", OwnerID: "1", Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 2, Fails: 1, Failed: true, RetryAfter: now.Add(time.Minute)}
	if fv := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app"); fv == nil || !fv.NoHost || !fv.Retrying {
		t.Fatalf("failed view: %+v", fv)
	} else {
		rec = httptest.NewRecorder()
		renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "octo/app", &leaveView{Org: fv}, ""))
		p = rec.Body.String()
		inOrder(t, p, "Deleting…", "so its projects and its repositories' settings wait.",
			"The last batch didn't go through. Mergepace tries again on its own.", `name="delete" value="org"`)
		if strings.Contains(p, "nothing to do") {
			t.Errorf("a failure without the code host says nothing to do:\n%s", p)
		}
	}

	// Pressing it gives the deletion this server's code host.
	app.orgDeleter().running.Store(false)
	rec = httptest.NewRecorder()
	app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
	app.orgDeleter().wg.Wait()
	od.mu.Lock()
	asked := slices.Clone(od.asked)
	od.mu.Unlock()
	if rec.Code != http.StatusSeeOther || len(asked) != 1 || asked[0].Host != app.GitHub.Host() {
		t.Errorf("pressed: %d, asked %+v", rec.Code, asked)
	}

	// A server that doesn't know its code host can't give it: ask whoever
	// runs it, with no button.
	v.CanFillHost = false
	rec = httptest.NewRecorder()
	renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, ""))
	if p := rec.Body.String(); strings.Contains(p, retry) || !strings.Contains(p, "ask whoever runs this server.") || strings.Contains(p, `name="delete" value="org"`) {
		t.Errorf("can't fill the code host:\n%s", p)
	}

	// Whoever runs the server is told what to do, not to ask themselves
	// (#2430).
	app.ServerAdmins = []string{"octo"}
	v.CanFillHost, v.ServerAdmin = false, false
	rec = httptest.NewRecorder()
	renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, ""))
	if p := rec.Body.String(); strings.Contains(p, "ask whoever runs this server") ||
		!strings.Contains(p, "This server isn't connected to GitHub: they stay until it is, then press <strong>Delete this account's data</strong> again.") ||
		strings.Contains(p, `name="delete" value="org"`) {
		t.Errorf("server admin, can't fill the code host:\n%s", p)
	}
}

// #2184: a check with the code host that failed isn't asked again at every
// run: its organization waits (longer after each failure in a row), and the
// next ones are checked meanwhile, so 20 that keep failing don't hold the
// others up. Once the wait is over, it is asked again.
func TestCheckOrgUninstallsBacksOff(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	asked := map[string]int{}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path]++
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/repos/bad") {
			http.Error(w, `{"message":"no"}`, http.StatusUnprocessableEntity)
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer gh.Close()
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: now,
		GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}}
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	for i := range orgUninstallChecks {
		org := fmt.Sprintf("bad%02d", i)
		od.rows[org] = store.OrgDelete{Org: org, Reason: store.OrgDeleteUninstalled, Repos: []string{org + "/app"}, Due: start.Add(-time.Hour)}
	}
	od.rows["good"] = store.OrgDelete{Org: "good", Reason: store.OrgDeleteUninstalled, Repos: []string{"good/app"}, Due: start.Add(-time.Minute)}
	badAsked := func() int {
		mu.Lock()
		defer mu.Unlock()
		return asked["/repos/bad00/app"]
	}
	ctx := context.Background()

	app.checkOrgUninstalls(ctx, od)
	if badAsked() != 1 || !od.checked["good"].IsZero() {
		t.Fatalf("first run: bad00 asked %d times, good checked %v", badAsked(), od.checked["good"])
	}
	clock.Store(start.Add(time.Minute).UnixNano())
	app.checkOrgUninstalls(ctx, od)
	if badAsked() != 1 {
		t.Errorf("asked again at once after failing: %d", badAsked())
	}
	if od.checked["good"].IsZero() {
		t.Error("held up behind the failing ones")
	}
	clock.Store(start.Add(orgCheckRetry + time.Minute).UnixNano())
	app.checkOrgUninstalls(ctx, od)
	if badAsked() != 2 {
		t.Errorf("not asked again once the wait was over: %d", badAsked())
	}
	// Failed twice in a row: it waits twice as long.
	clock.Store(start.Add(2*orgCheckRetry + 2*time.Minute).UnixNano())
	app.checkOrgUninstalls(ctx, od)
	if badAsked() != 2 {
		t.Errorf("asked again before the longer wait was over: %d", badAsked())
	}
}

// #2184: a run started from a page or a delivery ends once the server
// starts shutting down, and none starts after.
func TestKickOrgDeletesStopsAtShutdown(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	db := &blockingOrgDeletes{fakeOrgDeletes: &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}, in: make(chan struct{}, 1)}
	app.Launch.Store = blockingLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, db}
	app.kickOrgDeletes()
	<-db.in // the batch is under way
	app.StopWaits()
	done := make(chan struct{})
	go func() { app.orgDeleter().wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the run went on after shutdown began")
	}
	app.kickOrgDeletes()
	if app.orgDeleter().running.Load() {
		t.Fatal("a run started after shutdown began")
	}
}

// #2328: the "Members: read" refusal's other paths. A refusal while the
// installation says "Members: read" is accepted has another cause: no hint,
// no button. The installation's own page (its URL) is the hint's link when
// it has one. A page view uses the kept refusal without asking GitHub again,
// and an installation delivery for the organization (as when its owners
// accept the permission) drops it, so the next view asks at once.
func TestDeleteOrgDataNoMembersReadPaths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		install string // the body of /repos/acme/app/installation
		hint    bool
		link    string // the hint's link, by its ending
	}{
		{"accepted: another cause", `{"id":7,"permissions":{"members":"read"},"html_url":"https://github.com/organizations/acme/settings/installations/7"}`, false, ""},
		{"not accepted: the installation's page", `{"id":7,"permissions":{"issues":"write"},"html_url":"https://github.com/organizations/acme/settings/installations/7"}`, true, "/organizations/acme/settings/installations/7"},
		{"no page from GitHub: the organization's installations", `{"id":7,"permissions":{"issues":"write"}}`, true, "/organizations/acme/settings/installations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, _, fl, _ := stopSite(t)
			od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
			app.Launch.Store = ownerLaunchers{orgDeleteLaunchers{fl, od}, &fakeRepoOwners{owners: map[string]store.RepoOwners{"acme": {IDs: []int64{50}}}}}
			var roleAsked atomic.Int32
			gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/acme/app":
					io.WriteString(w, `{"id":9,"full_name":"acme/app","owner":{"login":"acme","id":50}}`)
				case "/repos/acme/app/collaborators/octo/permission":
					io.WriteString(w, `{"permission":"admin","user":{"login":"octo","id":1}}`)
				case "/orgs/acme/memberships/octo":
					roleAsked.Add(1)
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
				case "/repos/acme/app/installation":
					io.WriteString(w, tc.install)
				default:
					h.serve(w, r)
				}
			}))
			t.Cleanup(gh.Close)
			app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
			key := testAppKey(t)
			app.App = ghapp.New(99, key, gh.URL)
			app.App.HTTP = githubtest.HTTP(gh)
			req := ownerRequest(srv, c)
			v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "acme/app")
			switch {
			case !tc.hint:
				if v != nil {
					t.Fatalf("view: %+v, want none (no hint, no button)", v)
				}
			case v == nil || v.Refused != noMembersReadText("acme") || !strings.HasSuffix(v.MembersURL, tc.link):
				t.Fatalf("view: %+v, want the hint linking to …%s", v, tc.link)
			}
			// The next view uses the kept refusal: GitHub isn't asked again.
			app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "acme/app")
			if n := roleAsked.Load(); n != 1 {
				t.Fatalf("the organization was asked %d times over two views, want 1 (the kept refusal)", n)
			}
			// An installation delivery for acme drops the kept refusal.
			var p webhookPayload
			if err := json.Unmarshal([]byte(`{"action":"new_permissions_accepted","installation":{"id":7,"account":{"login":"Acme","id":50}}}`), &p); err != nil {
				t.Fatal(err)
			}
			app.forgetInstallation(&p)
			app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "acme/app")
			if n := roleAsked.Load(); n != 2 {
				t.Fatalf("after the installation delivery the organization was asked %d times in all, want 2", n)
			}
			// The button is refused the same way.
			rec := httptest.NewRecorder()
			app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "acme/app")
			app.orgDeleter().wg.Wait()
			od.mu.Lock()
			asked := len(od.asked)
			od.mu.Unlock()
			if rec.Code == http.StatusSeeOther || asked != 0 {
				t.Fatalf("pressed: %d, asked %d", rec.Code, asked)
			}
		})
	}
}

// #2247: page views of a repository admin of an organization reuse the
// organization's answer for permTTL, kept with the permission answers; the
// button asks afresh, and so does a view once the answer is too old.
func TestOrgRoleKeptForViews(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = ownerLaunchers{orgDeleteLaunchers{fl, od}, &fakeRepoOwners{owners: map[string]store.RepoOwners{"acme": {IDs: []int64{50}}}}}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	app.Now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	var roleAsked atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/app":
			io.WriteString(w, `{"id":9,"full_name":"acme/app","owner":{"login":"acme","id":50}}`)
		case "/repos/acme/app/collaborators/octo/permission":
			io.WriteString(w, `{"permission":"admin","user":{"login":"octo","id":1}}`)
		case "/orgs/acme/memberships/octo":
			roleAsked.Add(1)
			io.WriteString(w, `{"state":"active","role":"admin","user":{"login":"octo","id":1}}`)
		default:
			h.serve(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	req := ownerRequest(srv, c)
	view := func() {
		t.Helper()
		if v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "acme/app"); v == nil || v.Refused != "" {
			t.Fatalf("view: %+v", v)
		}
	}
	view()
	view()
	if n := roleAsked.Load(); n != 1 {
		t.Fatalf("two views asked the organization %d times, want 1", n)
	}
	if id, err := app.mayDeleteOrg(req(http.MethodPost, "delete=org"), "acme/app", true); id != 50 || err != nil {
		t.Fatalf("button: %d, %v", id, err)
	}
	if n := roleAsked.Load(); n != 2 {
		t.Fatalf("the button asked the organization %d times in all, want 2 (asked afresh)", n)
	}
	clock.Store(start.Add(permTTL + time.Second).UnixNano())
	view()
	if n := roleAsked.Load(); n != 3 {
		t.Fatalf("a view after permTTL asked %d times in all, want 3", n)
	}
}

// #2260: a deletion that waits for its code host isn't a failed batch:
// however many wait, the other due deletions go on in the same run.
// Its fake answers WaitsForHost as the store does now:
// TestRunOrgDeletesPastWaitingForHostStore checks that against the store.
func TestRunOrgDeletesPastWaitingForHost(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	od := &fakeOrgDeletes{waiting: []string{"w1", "w2", "w3", "w4"}, rows: map[string]store.OrgDelete{
		"w1": {Org: "w1", Total: 1},
		"w2": {Org: "w2", Total: 1},
		"w3": {Org: "w3", Total: 1},
		"w4": {Org: "w4", Total: 1},
		"b":  {Org: "b", Total: 2},
	}}
	app.runOrgDeletes(context.Background(), od)
	if od.waited != orgDeleteFailsInARow+1 {
		t.Errorf("%d waited, want %d", od.waited, orgDeleteFailsInARow+1)
	}
	if d := od.rows["b"]; d.Finished.IsZero() {
		t.Errorf("b waited behind organizations waiting for their code host: %+v", d)
	}
}

// #2368: the same against the database's own batches (store.DB), so it
// fails without #2345: before it, a deletion that had to wait for its code
// host ended its last batch with an error, a failed batch to the runner.
// Now that batch answers WaitsForHost: no batch fails, the deletion waits
// and the next one goes on to its end. Parallel: its own server has a
// 1 ns pause, so the run takes milliseconds. Needs
// MERGEPACE_TEST_DATABASE_URL (CI sets it); skipped without it.
func TestRunOrgDeletesPastWaitingForHostStore(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	ctx := context.Background()
	at := time.Now().Add(-time.Hour)
	// w is due first, with no code host; then b, with one.
	if _, err := db.AskOrgDelete(ctx, store.OrgDelete{Org: "w", By: "admin"}, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, store.OrgDelete{Org: "b", Host: "github.com", OwnerID: "7", By: "admin"}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	app := &Server{Log: slog.New(slog.NewTextHandler(&logs, nil)), Now: time.Now}
	app.orgDeleter().pause = time.Nanosecond
	// Only a guard against a hang: the run ends by itself in milliseconds,
	// but on a busy runner under -race the database takes many seconds
	// (main went red when 15 seconds cut it off before b was finished).
	rctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	app.runOrgDeletes(rctx, db)
	if strings.Contains(logs.String(), "a batch failed") {
		t.Errorf("waiting for the code host counted as a failed batch:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "wait until it is removed from /admin on a server connected to its code host") {
		t.Errorf("no batch ended waiting for its code host:\n%s", logs.String())
	}
	if d, found, err := db.OrgDeleteOf(ctx, "b"); err != nil || !found || d.Finished.IsZero() {
		t.Errorf("b: %+v, %v, %v; want finished", d, found, err)
	}
	if d, _, err := db.OrgDeleteOf(ctx, "w"); err != nil || !d.Finished.IsZero() || d.RetryAfter.IsZero() {
		t.Errorf("w: %+v, %v; want waiting for its code host", d, err)
	}
}

// #2260: the runner gives each batch longer than the store's own limit
// (one shared value), so the store's ends first and counts as the
// batch's failure.
func TestRunOrgDeletesGivesBatchesTheStoresTime(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	od := &deadlineOrgDeletes{fakeOrgDeletes: &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}}
	app.runOrgDeletes(context.Background(), od)
	if od.gave <= store.OrgDeleteBatchTime || od.gave > store.OrgDeleteBatchTime+orgDeleteBatchMargin {
		t.Errorf("a batch was given %v, want just over %v", od.gave, store.OrgDeleteBatchTime)
	}
}
