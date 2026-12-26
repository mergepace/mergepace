package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// #1477 item 8: a launcher the offer adds just after Stop using listed the
// launchers is removed too.
func TestStopUsingRemovesLateCILauncher(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, _ := offerApp(t)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook"}
	app.Launch.Store = &addingLaunchers{offerLaunchers: db}
	st := app.stopLaunchers(ctx, "acme/app", "octo", 0)
	if !st.OK || db.count() != 0 || st.Text != "Removed 2 connections and their secrets." {
		t.Fatalf("stop: %+v, %d launchers left", st, db.count())
	}
}

// #1513 item 1: an expired offer's Setup row has one next action, opening
// the launcher file again (Agents, In my CI), and Don't add it; Add the
// launcher is gone, and pressing it anyway adds nothing.
func TestCIOfferExpiredOneAction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	o.Created = app.Now().Add(-ciOfferMaxAge - time.Minute)
	db.put(o)
	row, ok := app.ciOfferRow(ctx, "acme/app")
	if !ok || row.Problem != ciProblemExpired {
		t.Fatalf("row %+v %v", row, ok)
	}
	links := cardActions("https://github.com", "acme/app", "", row, setupCan{Edit: true})
	if len(links) != 2 || links[0].Text != "Open the file again" || links[0].Href != "/r/acme/app/agents?where=ci#ci-steps" ||
		links[1].Text != "Don't add it" || links[1].Action != "/r/acme/app/setup/"+setupDropLauncher {
		t.Fatalf("links %+v", links)
	}
	status, problem := app.setupCILauncher(ctx, "acme/app", "octo", 1, setupAddLauncher)
	if status != http.StatusUnprocessableEntity || !strings.Contains(problem, "open the file again") || db.count() != 0 {
		t.Fatalf("add an expired offer: %d %q, %d launchers", status, problem, db.count())
	}
	if _, ok := db.offer(); !ok {
		t.Fatal("the expired offer was dropped by Add")
	}
	// Any other reason keeps Add the launcher.
	o.Created, o.Failed = app.Now(), ciChanged(o.Workflow)
	db.put(o)
	row, _ = app.ciOfferRow(ctx, "acme/app")
	links = cardActions("https://github.com", "acme/app", "", row, setupCan{Edit: true})
	if len(links) != 2 || links[0].Text != "Add the launcher" || links[0].Action != "/r/acme/app/setup/"+setupAddLauncher {
		t.Fatalf("links %+v", links)
	}
}

// #1513 item 2: when a newer offer replaced an expired one while it was
// marked failed, the newer one is read: one view never shows the old
// offer's reason.
func TestCIOfferReplacedWhileExpiringReadsTheNewer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	newer := o
	newer.FileSHA = "newer"
	o.Created = app.Now().Add(-ciOfferMaxAge - time.Minute)
	db.put(o)
	db.newer = &newer
	got, ok, err := app.ciOfferOf(ctx, db, "acme/app")
	if err != nil || !ok || got.Failed != "" || got.FileSHA != "newer" {
		t.Fatalf("read %+v %v %v, want the newer offer, not failed", got, ok, err)
	}
	if app.ciOfferFailed("acme/app") {
		t.Fatal("badge counts the replaced offer")
	}
	if _, ok := app.ciOfferRow(ctx, "acme/app"); ok {
		t.Fatal("Setup shows a row for the newer offer")
	}
}

// #1513 item 5: an offer that failed for a reason that passes is checked
// again by itself, once per head, with every check made again; one that
// failed for any other reason waits for an admin.
func TestCIOfferPassingReasonTriesAgain(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, files, k, o := offerApp(t)
	k.files = map[string]bool{} // the kind can't check the file just then
	o.Failed = ciWhyUnchecked
	db.put(o)
	row, ok := app.ciOfferRow(ctx, "acme/app")
	if !ok || row.Problem != ciProblemPasses || !strings.Contains(row.Detail, "tries again by itself") {
		t.Fatalf("row %+v %v", row, ok)
	}
	// Tried again at h1: still failing, nothing added.
	if head := app.checkCIOffer(ctx, "acme/app"); head != "h1" || db.count() != 0 {
		t.Fatalf("first try: head %q, %d launchers", head, db.count())
	}
	if got, _ := db.offer(); got.Failed != ciWhyUnchecked {
		t.Fatalf("failed = %q", got.Failed)
	}
	app.ciChecks.done("acme/app", "h1")
	// Not again at the same head, even once it would pass.
	k.files = map[string]bool{"mergepace-launcher.yml": true}
	if head := app.checkCIOffer(ctx, "acme/app"); head != "h1" || db.count() != 0 {
		t.Fatalf("same head: head %q, %d launchers", head, db.count())
	}
	// A new head: tried again and added.
	files.set("h2", files.files)
	if head := app.checkCIOffer(ctx, "acme/app"); head != "h2" || db.count() != 1 {
		t.Fatalf("new head: head %q, %d launchers", head, db.count())
	}
	if _, ok := db.offer(); ok || app.ciOfferFailed("acme/app") {
		t.Fatal("offer or badge left after it was added")
	}

	// Every check is made again: a file changed since fails closed.
	app, db, files, _, o = offerApp(t)
	o.Failed = ciWhyCantSave
	db.put(o)
	files.files[workflowPath] = "changed\n"
	app.checkCIOffer(ctx, "acme/app")
	if got, _ := db.offer(); got.Failed != ciChanged(o.Workflow) || db.count() != 0 {
		t.Fatalf("changed file: %+v, %d launchers", got, db.count())
	}
	// That reason doesn't pass: not tried again, even at a new head.
	files.set("h2", map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", workflowPath: "the file Mergepace made\n"})
	if head := app.checkCIOffer(ctx, "acme/app"); head != "" || db.count() != 0 {
		t.Fatalf("not passing: head %q, %d launchers", head, db.count())
	}
}

// #1513 item 3: Stop using waits for a running check of the offer, which
// may add its launcher, before it looks again; and says to try again if it
// is still running after the time limit.
func TestStopUsingWaitsForTheOfferCheck(t *testing.T) {
	ctx := context.Background()
	app, db, _, _, _ := offerApp(t)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook"}
	if !app.ciChecks.start("acme/app", "") {
		t.Fatal("couldn't mark the check running")
	}
	release := make(chan struct{})
	go func() {
		<-release
		db.mu.Lock()
		db.saved["l-late"] = launcher.Launcher{ID: "l-late", Repo: "acme/app", Kind: launcher.KindStartEvent, URL: "mergepace-launcher.yml"}
		db.mu.Unlock()
		app.ciChecks.done("acme/app", "")
	}()
	app.Launch.Store = &releasing{offerLaunchers: db, release: release}
	st := app.stopLaunchers(ctx, "acme/app", "octo", 0)
	if !st.OK || db.count() != 0 || st.Text != "Removed 2 connections and their secrets." {
		t.Fatalf("stop: %+v, %d launchers left", st, db.count())
	}

	// Still running after the limit: not done, try again.
	old := stopWaitForCICheck
	stopWaitForCICheck = 10 * time.Millisecond
	t.Cleanup(func() { stopWaitForCICheck = old })
	app, _, _, _, _ = offerApp(t)
	app.ciChecks.start("acme/app", "")
	if st := app.stopLaunchers(ctx, "acme/app", "octo", 0); st.OK || !strings.Contains(st.Text, "Try again in a minute") {
		t.Fatalf("stop while a check runs: %+v", st)
	}
}

// #1524 item 3: a failure after an admin presses Add the launcher records
// the head, as the automatic retry does: the next look doesn't try the
// passing reason again at it. Item 2: the Setup view passes that head.
func TestSetupAddLauncherFailureRecordsHead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, k, o := offerApp(t)
	k.files = map[string]bool{} // the kind can't check the file just then
	o.Failed = ciWhyUnchecked
	db.put(o)
	if got := app.ciChecks.lastHead("acme/app"); got != "" {
		t.Fatalf("head before: %q", got)
	}
	status, problem := app.setupCILauncher(ctx, "acme/app", "octo", 1, setupAddLauncher)
	if status == 0 && problem == "" {
		t.Fatal("expected the add to fail")
	}
	if got, _ := db.offer(); got.Failed == "" {
		t.Fatalf("offer not kept failed: %+v", got)
	}
	if got := app.ciChecks.lastHead("acme/app"); got != "h1" {
		t.Fatalf("head after the failed add = %q, want h1", got)
	}
	// So a look at that head starts no check.
	if app.ciChecks.start("acme/app", app.ciChecks.lastHead("acme/app")) {
		t.Fatal("a check started again at the same head")
	}
}

// A later tier failing after an earlier one was added (the repository fills
// up) still kicks the dispatcher once, so it starts on the launcher that
// was added.
func TestCIOfferKicksWhenALaterTierFails(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	var kicks []string
	app.Launch.Kick = func(repo string) { kicks = append(kicks, repo) }
	o.Tiers = []string{"standard", "strong"}
	for i := range maxRepoLaunchers - 1 {
		id := "l-full" + strings.Repeat("x", i)
		db.saved[id] = launcher.Launcher{ID: id, Repo: "acme/app", Kind: "webhook"}
	}
	err := app.addCILaunchers(ctx, "acme/app", o, "octo", 1)
	if ciWhy(err) != ciWhyFull {
		t.Fatalf("add: %v; want the second tier refused (%q)", err, ciWhyFull)
	}
	if db.count() != maxRepoLaunchers {
		t.Fatalf("%d launchers; want the first tier's added (%d)", db.count(), maxRepoLaunchers)
	}
	if len(kicks) != 1 || kicks[0] != "acme/app" {
		t.Fatalf("kicked %v; want acme/app once", kicks)
	}
}

// #2616: the CI step's add, while the organization's data is being deleted,
// says so (a retry can't work), not "couldn't save"; and such an offer isn't
// checked again by itself.
func TestCIOfferSaysTheOrganizationIsBeingDeleted(t *testing.T) {
	t.Parallel()

	app, db, _, _, o := offerApp(t)
	app.Launch.Store = deletingLaunchers{db}
	err := app.addCILaunchers(context.Background(), "acme/app", o, "octo", 1)
	if why := ciWhy(err); why != ciWhyDeleting {
		t.Fatalf("add: %q; want %q", why, ciWhyDeleting)
	}
	if ciWhyPasses(ciWhyDeleting) {
		t.Fatal("a deleting organization's reason passes by itself; a retry can't work")
	}
	if db.count() != 0 {
		t.Fatalf("%d launchers added", db.count())
	}
}

// #2980: an htmx press on Open the file on GitHub sends the whole tab to
// the file (HX-Redirect), and one that stays answers with the "In my CI"
// card only, the problem in it: steps for an admin, none for anyone else.
// Without script it answers as before.
func TestCIFileOpenOverHTMX(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	setPerm := func(p string) {
		h.mu.Lock()
		h.perm, h.octo = p, p
		h.mu.Unlock()
		forgetPerms(app)
	}
	setPerm("admin")
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.PublicURL = "https://mp.example.com"
	app.RepoFiles = &mapFiles{head: "h1", files: map[string]string{}}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	db := &offerLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, offers: map[string]store.CIOffer{}}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	kinds := new(launcher.Registry)
	kinds.Register(&hostKind{Fake: launcher.Fake{KindName: launcher.KindStartEvent}, files: map[string]bool{"mergepace-launcher.yml": true}})
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = db, sealer, kinds

	// The page's button posts over htmx into its card.
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
	if !strings.Contains(b, `hx-post="/r/acme/app/agents/ci-file" hx-target="#ci-card"`) || !strings.Contains(b, `<div id="ci-card">`) {
		t.Fatal("the Open the file button doesn't post over htmx into its card")
	}
	press := func(form url.Values, hx bool) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/ci-file", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if hx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp, sb.String()
	}
	card := func(resp *http.Response, body string) {
		t.Helper()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(body, `<div id="ci-card">`) || strings.Contains(body, "<html") || strings.Contains(body, `id="keys-card"`) {
			t.Fatalf("not the card alone: %d no-store=%q %.200s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
		}
	}

	// It worked: on to the file, as without script, and the offer is kept.
	form := url.Values{"ci_agent": {"claude"}, "ci_role": {"builder"}, "ci_tier": {"strong"}}
	resp, body := press(form, true)
	to, _ := url.Parse(resp.Header.Get("HX-Redirect"))
	if resp.StatusCode != http.StatusOK || to == nil || !strings.HasSuffix(to.Path, "/acme/app/new/main") || resp.Header.Get("Location") != "" || body != "" {
		t.Fatalf("worked: %d HX-Redirect=%q Location=%q", resp.StatusCode, resp.Header.Get("HX-Redirect"), resp.Header.Get("Location"))
	}
	if o, ok := db.offer(); !ok || !slices.Equal(o.Roles, []string{"builder"}) || !slices.Equal(o.Tiers, []string{"strong"}) {
		t.Fatalf("offer %+v %v", o, ok)
	}

	// A choice that makes no file: the card says what to change, and keeps
	// the roles and tiers the page had.
	bad := url.Values{"ci_agent": {"no-such-agent"}, "ci_role": {"builder"}, "ci_tier": {"strong"}}
	resp, body = press(bad, true)
	card(resp, body)
	if !strings.Contains(body, "Pick an agent from the list.") || !strings.Contains(body, `id="ci-steps"`) {
		t.Fatalf("bad choice: %s", body)
	}
	// Without script it still goes back to the step.
	if resp, _ := press(bad, false); resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "#ci-steps") {
		t.Fatalf("bad choice without script: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// And it keeps the role and tier the page had, for the step to read.
	if resp, _ := press(bad, false); !strings.Contains(resp.Header.Get("Location"), "role=builder") || !strings.Contains(resp.Header.Get("Location"), "tier=strong") {
		t.Fatalf("bad choice without script lost the role and tier: %q", resp.Header.Get("Location"))
	}

	// Not an admin: the card says so and shows no steps, and nothing is
	// saved; without script, 403 as before.
	db.om.Lock()
	clear(db.offers)
	db.om.Unlock()
	setPerm("write")
	resp, body = press(form, true)
	card(resp, body)
	if !strings.Contains(body, "Adding a CI launcher needs admin access to acme/app") || strings.Contains(body, "ci-steps") || resp.Header.Get("HX-Redirect") != "" {
		t.Fatalf("not an admin: %s", body)
	}
	if o, ok := db.offer(); ok {
		t.Fatalf("offer saved for a non-admin: %+v", o)
	}
	if resp, _ := press(form, false); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("not an admin without script: %d", resp.StatusCode)
	}
}
