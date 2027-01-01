package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/actions"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

func TestCIRolesAndTiers(t *testing.T) {
	t.Parallel()

	if got := ciRoles([]string{"reviewer", "x", "builder", "reviewer"}); !slices.Equal(got, []string{"builder", "reviewer"}) {
		t.Errorf("roles %v", got)
	}
	if got := ciRoles(nil); got != nil {
		t.Errorf("no roles: %v", got)
	}
	if got := ciTiers([]string{"nope"}); !slices.Equal(got, []string{"standard"}) {
		t.Errorf("tiers %v", got)
	}
}

// Where an offer couldn't be saved or checked (no way to read the
// repository's files or Setup checks, or the default branch couldn't be
// read), the CI step never says Mergepace adds the launcher: it says how
// to add it by hand, and the button keeps no offer.
func TestCIStepByHandWithoutOffers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		files route.RepoFiles
		setup bool
	}{
		{"no repository files", nil, true},
		{"no Setup checks", &mapFiles{head: "h1", files: map[string]string{}}, false},
		{"default branch unread", noBranchFiles{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, app, h, c := signedInMergeSite(t)
			h.mu.Lock()
			h.perm, h.octo = "admin", "admin"
			h.mu.Unlock()
			forgetPerms(app)
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			app.PublicURL = "https://mp.example.com"
			if tc.files != nil {
				app.RepoFiles = tc.files
			}
			if tc.setup {
				app.Setup = &fakeSetup{ok: true, checked: setupChecked}
			}
			db := &offerLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, offers: map[string]store.CIOffer{}}
			sealer, err := secret.NewSealer(testKey)
			if err != nil {
				t.Fatal(err)
			}
			app.Launch.Store, app.Launch.Sealer = db, sealer

			_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
			if strings.Contains(b, "Mergepace adds the connection for you") {
				t.Error("says Mergepace adds the launcher, but it can't here")
			}
			if !strings.Contains(b, "add the connection with the file&#39;s name") && !strings.Contains(b, "add the connection with the file's name") {
				t.Error("no way to add the launcher by hand")
			}

			form := url.Values{"ci_agent": {"claude"}, "ci_role": {"builder"}, "ci_tier": {"strong"}}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/ci-file", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if o, ok := db.offer(); ok {
				t.Errorf("offer kept: %+v", o)
			}
		})
	}
}

// #1929: a launcher added from Setup keeps the account ID of whoever
// pressed Add the launcher, the signed-in account's, never one taken from
// the offer by matching logins: another admin keeps their own ID, and the
// asker's login now held by another account doesn't get the asker's.
func TestSetupAddLauncherKeepsAccountID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, tc := range []struct {
		who   string
		whoID int64
	}{
		{"octo", 1},  // the asker
		{"hubot", 2}, // another admin
		{"octo", 2},  // the asker renamed; another account took the login
		{"octo", 0},  // no sign-in: nobody to keep
	} {
		app, db, _, _, o := offerApp(t)
		o.Failed = ciWhyUnchecked
		db.put(o)
		if status, problem := app.setupCILauncher(ctx, "acme/app", tc.who, tc.whoID, setupAddLauncher); status != 0 || problem != "" {
			t.Fatalf("%s: add: %d %q", tc.who, status, problem)
		}
		if db.count() != 1 {
			t.Fatalf("%s: %d launchers, want 1", tc.who, db.count())
		}
		for _, l := range db.saved {
			if l.CreatedBy != tc.who || l.CreatedByID != tc.whoID {
				t.Errorf("%s (%d): added by %q (%d)", tc.who, tc.whoID, l.CreatedBy, l.CreatedByID)
			}
		}
	}

	// Pressed on the Setup page: the signed-in admin (octo, account 1)
	// keeps their own ID, though another account asked.
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm, h.octo = "admin", "admin"
	h.mu.Unlock()
	forgetPerms(app)
	other, db, _, _, o := offerApp(t)
	app.RepoFiles, app.Setup = other.RepoFiles, other.Setup
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = other.Launch.Store, other.Launch.Sealer, other.Launch.Kinds
	o.Login, o.AccountID, o.Failed = "hubot", 2, ciWhyUnchecked
	db.put(o)
	if code, loc, body := press(t, c, srv.URL, setupAddLauncher); code != http.StatusSeeOther || loc != "/r/acme/app/setup?open=setup" {
		t.Fatalf("press: %d %q\n%s", code, loc, body)
	}
	if db.count() != 1 {
		t.Fatalf("pressed: %d launchers, want 1", db.count())
	}
	for _, l := range db.saved {
		if l.CreatedBy != "octo" || l.CreatedByID != 1 {
			t.Errorf("pressed: added by %q (%d), want octo (1)", l.CreatedBy, l.CreatedByID)
		}
	}
}

// #1477 item 1: a database error taking the offer or saving why it failed
// isn't a look at the head: the check tries again at the same head.
func TestCIOfferDatabaseErrorRetries(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	db.put(o)
	db.takeErr = errors.New("database down")
	if head := app.checkCIOffer(ctx, "acme/app"); head != "" || db.count() != 0 {
		t.Fatalf("take failed: head %q, %d launchers", head, db.count())
	}
	db.takeErr = nil
	if head := app.checkCIOffer(ctx, "acme/app"); head != "h1" || db.count() != 1 {
		t.Fatalf("after the database is back: head %q, %d launchers", head, db.count())
	}

	// The merged file differs, and why can't be saved: tried again.
	app, db, files, _, o := offerApp(t)
	db.put(o)
	files.files[workflowPath] = "changed\n"
	db.setErr = errors.New("database down")
	if head := app.checkCIOffer(ctx, "acme/app"); head != "" {
		t.Fatalf("saving why failed: head %q", head)
	}
	db.setErr = nil
	if head := app.checkCIOffer(ctx, "acme/app"); head != "h1" {
		t.Fatalf("saved why: head %q", head)
	}
	if got, _ := db.offer(); got.Failed != ciChanged(o.Workflow) {
		t.Fatalf("failed = %q", got.Failed)
	}
}

// #1477 item 2: Setup shows Mergepace's fixed reason for each kind of
// failure, never an error's text.
func TestCIOfferFixedReasons(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, k, o := offerApp(t)
	k.files = map[string]bool{} // the kind says, in its own words, the file isn't there
	db.put(o)
	app.checkCIOffer(ctx, "acme/app")
	got, _ := db.offer()
	if got.Failed != ciWhyUnchecked || db.count() != 0 {
		t.Fatalf("kind refused: failed %q, %d launchers", got.Failed, db.count())
	}
	if row, ok := app.ciOfferRow(ctx, "acme/app"); !ok || strings.Contains(row.Detail, "isn't on acme/app's default branch") {
		t.Fatalf("row %+v %v", row, ok)
	}
	// The Setup button gives the same fixed reason.
	status, problem := app.setupCILauncher(ctx, "acme/app", "octo", 1, setupAddLauncher)
	if status != http.StatusUnprocessableEntity || problem != ciWhyUnchecked {
		t.Fatalf("add: %d %q", status, problem)
	}
	if got, _ := db.offer(); got.Failed != ciWhyUnchecked {
		t.Fatalf("after the button: %q", got.Failed)
	}

	// The repository is full.
	k.files = map[string]bool{"mergepace-launcher.yml": true}
	for i := range maxRepoLaunchers {
		id := "l-full" + strings.Repeat("x", i)
		db.saved[id] = launcher.Launcher{ID: id, Repo: "acme/app", Kind: "webhook"}
	}
	if status, problem := app.setupCILauncher(ctx, "acme/app", "octo", 1, setupAddLauncher); status != http.StatusUnprocessableEntity || problem != ciWhyFull {
		t.Fatalf("full: %d %q", status, problem)
	}
	for _, w := range []error{&ciAddError{Why: ciWhyOff}, errors.New("anything else")} {
		if why := ciWhy(w); why != ciWhyOff && why != ciWhyCantSave {
			t.Errorf("ciWhy(%v) = %q", w, why)
		}
	}
}

// #1477 item 3: once the server reads repository IDs, an offer saved
// without one fails closed, with a reason.
func TestCIOfferWithoutRepoIDFailsClosed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	app.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "7", nil }}
	db.put(o) // RepoID ""
	app.checkCIOffer(ctx, "acme/app")
	if got, _ := db.offer(); got.Failed != ciWhyNoRepoID || db.count() != 0 {
		t.Fatalf("offer without an ID: %+v, %d launchers", got, db.count())
	}
	// With the ID it was asked for: added.
	ref, _ := app.repoRef(ctx, "acme/app")
	o.RepoHost, o.RepoID = ref.Host, ref.ID
	o.Created = o.Created.Add(time.Second)
	db.put(o)
	app.checkCIOffer(ctx, "acme/app")
	if db.count() != 1 {
		t.Fatalf("%d launchers with the ID", db.count())
	}
}

// #1477 item 4: an offer that waited more than 30 days isn't added; Setup
// says to open the file again.
func TestCIOfferExpires(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	o.Created = app.Now().Add(-ciOfferMaxAge - time.Minute)
	db.put(o)
	app.checkCIOffer(ctx, "acme/app")
	if got, _ := db.offer(); got.Failed != ciWhyExpired || db.count() != 0 {
		t.Fatalf("old offer: %+v, %d launchers", got, db.count())
	}
	row, ok := app.ciOfferRow(ctx, "acme/app")
	if !ok || !strings.Contains(row.Detail, "Asked more than 30 days ago: open the file again.") {
		t.Fatalf("row %+v %v", row, ok)
	}
	// Seen on a page view too, before any check.
	app, db, _, _, o = offerApp(t)
	o.Created = app.Now().Add(-ciOfferMaxAge - time.Minute)
	db.put(o)
	if lines := app.ciOfferState(ctx, "acme/app", "", false); len(lines) != 1 || !lines[0].Failed {
		t.Fatalf("lines %+v", lines)
	}
}

// An offer replaced by a newer one while it was being marked failed
// leaves the Setup badge alone (#1500 review).
func TestCIOfferReplacedWhileFailingKeepsBadge(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, _, _, o := offerApp(t)
	o.Created = app.Now().Add(-ciOfferMaxAge - time.Minute)
	db.put(o)
	db.replaced = true
	if head := app.checkCIOffer(ctx, "acme/app"); head != "" {
		t.Fatalf("head %q, want to look again", head)
	}
	if app.ciOfferFailed("acme/app") {
		t.Fatal("badge counts an offer that was replaced")
	}
	// A changed file found after the read: the same.
	app, db, files, _, o := offerApp(t)
	files.files[workflowPath] = "someone else's file\n"
	db.put(o)
	db.replaced = true
	if head := app.checkCIOffer(ctx, "acme/app"); head != "" {
		t.Fatalf("head %q, want to look again", head)
	}
	if app.ciOfferFailed("acme/app") {
		t.Fatal("badge counts an offer that was replaced")
	}
}

// #1477 item 5: the launcher's file of the same name already on the
// default branch (a different one) makes the offer wait until a push
// changes it, rather than failing at once.
func TestCIOfferWaitsForTheFileToChange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, files, _, o := offerApp(t)
	files.files[workflowPath] = "an older file\n"
	o.BaseSHA = app.ciBaseSHA(ctx, "acme/app", actions.FileName)
	if o.BaseSHA != fileSHA([]byte("an older file\n")) {
		t.Fatalf("base %q", o.BaseSHA)
	}
	db.put(o)
	if head := app.checkCIOffer(ctx, "acme/app"); head != "h1" {
		t.Fatalf("head %q", head)
	}
	if got, _ := db.offer(); got.Failed != "" || db.count() != 0 {
		t.Fatalf("the older file: %+v, %d launchers", got, db.count())
	}
	// The new file lands.
	files.set("h2", map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", workflowPath: "the file Mergepace made\n"})
	app.checkCIOffer(ctx, "acme/app")
	if db.count() != 1 {
		t.Fatalf("%d launchers once the new file landed", db.count())
	}
	// Changed into a third file: fails, as before.
	o.Created = o.Created.Add(time.Second)
	db.put(o)
	files.set("h3", map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", workflowPath: "someone else's\n"})
	app.checkCIOffer(ctx, "acme/app")
	if got, _ := db.offer(); got.Failed != ciChanged(o.Workflow) {
		t.Fatalf("a third file: %+v", got)
	}
}

// #1477 item 7: a failed offer counts in the Setup badge (from what this
// copy last saw: no database read for the badge) and in the status issue.
func TestCIOfferCountedInBadgeAndStatusIssue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, db, files, _, o := offerApp(t)
	before, _ := app.setupTab(ctx, "acme/app")
	files.files[workflowPath] = "changed\n"
	db.put(o)
	app.checkCIOffer(ctx, "acme/app")
	db.readErr = errors.New("no reads for the badge")
	if n, _ := app.setupTab(ctx, "acme/app"); n != before+1 {
		t.Fatalf("badge %d, want %d", n, before+1)
	}
	lines, ok := app.waitingLines(ctx, "acme/app")
	if !ok || !slices.ContainsFunc(lines, func(l waitingLine) bool { return l.Text == "Setup: Add the connection." }) {
		t.Fatalf("status issue lines %+v %v", lines, ok)
	}
	db.readErr = nil
	if status, _ := app.setupCILauncher(ctx, "acme/app", "octo", 1, setupDropLauncher); status != 0 {
		t.Fatalf("drop: %d", status)
	}
	if n, _ := app.setupTab(ctx, "acme/app"); n != before {
		t.Fatalf("badge after Don't add it: %d, want %d", n, before)
	}
	lines, _ = app.waitingLines(ctx, "acme/app")
	if slices.ContainsFunc(lines, func(l waitingLine) bool { return l.Text == "Setup: Add the connection." }) {
		t.Fatalf("status issue still has the row: %+v", lines)
	}
}

// #1622: a file made with a model, a changed key name and one task size,
// merged unchanged, adds the connection by itself, for that size.
func TestCIOfferWithModelAddedOnMerge(t *testing.T) {
	t.Parallel()

	srv, app, _, c, db, files := ciOfferSite(t)
	form := url.Values{"ci_agent": {"opencode"}, "ci_model": {"openrouter/acme/big"}, "ci_key": {"MY_ROUTER_KEY"},
		"ci_role": {"builder"}, "ci_tier": {"light"}}
	code, loc, body := postAgentsForm(t, c, srv.URL, "/r/acme/app/agents/ci-file", "", form)
	if code != http.StatusSeeOther {
		t.Fatalf("open: %d %s", code, body)
	}
	u, _ := url.Parse(loc)
	file := u.Query().Get("value")
	for _, w := range []string{`MERGEPACE_MODEL_ARGS: "--model=openrouter/acme/big"`, "MY_ROUTER_KEY: ${{ secrets.MY_ROUTER_KEY }}", `MERGEPACE_TIERS: "light"`} {
		if !strings.Contains(file, w) {
			t.Errorf("file lacks %q:\n%s", w, file)
		}
	}
	o, ok := db.offer()
	if !ok || o.FileSHA != fileSHA([]byte(file)) || !slices.Equal(o.Tiers, []string{"light"}) {
		t.Fatalf("offer %+v", o)
	}

	// The page offers the same file, so pressing again saves the same one.
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&role=builder&tier=light&ci_agent=opencode&ci_model=openrouter/acme/big&ci_key=MY_ROUTER_KEY")
	if !strings.Contains(b, `name="ci_model" value="openrouter/acme/big"`) || !strings.Contains(b, `name="ci_tier" value="light"`) {
		t.Errorf("the button doesn't send the model and size:\n%s", b)
	}

	files.set("h2", map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", workflowPath: file})
	app.checkCIOffer(context.Background(), "acme/app")
	got := db.snapshot()
	if len(got) != 1 || got[0].Kind != launcher.KindStartEvent || got[0].Role != launcher.RoleBuilder || got[0].Tier != "light" {
		t.Fatalf("launchers %+v", got)
	}
}

// ciOpen presses "Open the file on GitHub" on In my CI for role, and
// answers the file it opened and the file's name there.
func ciOpen(t *testing.T, c *http.Client, site, role string) (file, name string) {
	t.Helper()
	form := url.Values{"ci_agent": {"claude"}, "ci_role": {role}, "ci_tier": {"standard"}}
	code, loc, body := postAgentsForm(t, c, site, "/r/acme/app/agents/ci-file", "", form)
	if code != http.StatusSeeOther {
		t.Fatalf("open: %d %s", code, body)
	}
	u, _ := url.Parse(loc)
	return u.Query().Get("value"), strings.TrimPrefix(u.Query().Get("filename"), ".github/workflows/")
}

// #1623: with a CI agent already running mergepace-launcher.yml, adding
// another makes mergepace-launcher-2.yml, named by Mergepace, with its own
// offer, and leaves the first file's connection as it is. Pressing again on
// the same page keeps that name and replaces only its own offer.
func TestSecondCIAgentHasItsOwnFile(t *testing.T) {
	t.Parallel()

	srv, _, _, c, db, _ := ciOfferSite(t)
	first := launcher.Launcher{ID: "l-first", Repo: "acme/app", Kind: launcher.KindStartEvent, Role: launcher.RoleBuilder, URL: actions.FileName}
	db.mu.Lock()
	db.saved[first.ID] = first
	db.mu.Unlock()

	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
	for _, w := range []string{`name="ci_file" value="mergepace-launcher-2.yml"`, "with its own file, mergepace-launcher-2.yml.",
		"The files already in use (mergepace-launcher.yml) and their connections stay as they are.", "name: Mergepace launcher 2",
		"Or copy it into mergepace-launcher-2.yml in .github/workflows"} {
		if !strings.Contains(b, w) {
			t.Errorf("In my CI lacks %q", w)
		}
	}
	file, name := ciOpen(t, c, srv.URL, "reviewer")
	if name != "mergepace-launcher-2.yml" || !strings.Contains(file, "name: Mergepace launcher 2\n") {
		t.Fatalf("opened %s:\n%s", name, file)
	}
	o, ok := db.offerFor(name)
	if !ok || o.FileSHA != fileSHA([]byte(file)) || !slices.Equal(o.Roles, []string{"reviewer"}) {
		t.Fatalf("offer %+v %v", o, ok)
	}
	if _, ok := db.offer(); ok {
		t.Fatal("an offer for the first file, which a connection runs")
	}
	if !db.has(first.ID) || db.count() != 1 {
		t.Fatalf("the first file's connection changed: %d launchers", db.count())
	}
	// The same page pressed again: the same name, its own offer replaced.
	form := url.Values{"ci_agent": {"claude"}, "ci_file": {name}, "ci_role": {"builder"}, "ci_tier": {"standard"}}
	if code, loc, body := postAgentsForm(t, c, srv.URL, "/r/acme/app/agents/ci-file", "", form); code != http.StatusSeeOther || !strings.Contains(loc, "mergepace-launcher-2.yml") {
		t.Fatalf("again: %d %s %s", code, loc, body)
	}
	if o, _ := db.offerFor(name); !slices.Equal(o.Roles, []string{"builder"}) {
		t.Fatalf("offer after pressing again %+v", o)
	}
	if _, ok := db.offerFor("mergepace-launcher-3.yml"); ok {
		t.Fatal("pressing again made a third file")
	}
	// A name a connection runs is never taken again, whatever the form says.
	form.Set("ci_file", actions.FileName)
	postAgentsForm(t, c, srv.URL, "/r/acme/app/agents/ci-file", "", form)
	if _, ok := db.offer(); ok {
		t.Fatal("the first file's name was taken again")
	}
	if _, ok := db.offerFor("mergepace-launcher-3.yml"); !ok {
		t.Fatal("no new file for a name a connection runs")
	}
}

// #1623: two offers wait at the same time, and each adds its own
// connection when its own file merges, with the checks as strict as for
// the first: a file changed before it merged, or an asker who is no longer
// an admin, adds nothing for that file only.
func TestTwoCIOffersWaitAndLandApart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	srv, app, h, c, db, files := ciOfferSite(t)
	file1, name1 := ciOpen(t, c, srv.URL, "builder")
	file2, name2 := ciOpen(t, c, srv.URL, "reviewer")
	if name1 != actions.FileName || name2 != "mergepace-launcher-2.yml" {
		t.Fatalf("names %q %q", name1, name2)
	}
	if _, ok := db.offerFor(name1); !ok {
		t.Fatal("the first offer was replaced by the second")
	}
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci")
	if !strings.Contains(b, "mergepace-launcher.yml: when both changes are merged, Mergepace adds the connection for you (builder).") ||
		!strings.Contains(b, "mergepace-launcher-2.yml: when both changes are merged, Mergepace adds the connection for you (reviewer).") {
		t.Errorf("both offers aren't shown waiting:\n%s", b[strings.Index(b, "ci-card"):])
	}

	// Only the second file merges: only its connection is added.
	on := "launch:\n  start_event: true\n"
	files.set("h2", map[string]string{".mergepace.yml": on, workflowPathOf(name2): file2})
	app.checkCIOffer(ctx, "acme/app")
	got := db.snapshot()
	if len(got) != 1 || got[0].URL != name2 || got[0].Role != launcher.RoleReviewer {
		t.Fatalf("launchers %+v", got)
	}
	if o, ok := db.offerFor(name1); !ok || o.Failed != "" {
		t.Fatalf("the first offer after the second landed: %+v %v", o, ok)
	}
	if _, ok := db.offerFor(name2); ok {
		t.Fatal("the second offer was kept after it landed")
	}

	// The first file merges changed: it fails alone, and Setup names it.
	files.set("h3", map[string]string{".mergepace.yml": on, workflowPathOf(name2): file2, workflowPathOf(name1): file1 + "# changed\n"})
	app.checkCIOffer(ctx, "acme/app")
	if o, _ := db.offerFor(name1); o.Failed != ciChanged(name1) || db.count() != 1 {
		t.Fatalf("changed first file: %+v, %d launchers", o, db.count())
	}
	if row, ok := app.ciOfferRow(ctx, "acme/app"); !ok || !strings.Contains(row.Detail, name1) {
		t.Fatalf("Setup row %+v %v", row, ok)
	}

	// A third file, asked for by someone who is no longer an admin when it
	// merges: nothing is added for it.
	file3, name3 := ciOpen(t, c, srv.URL, "builder")
	if name3 != "mergepace-launcher-3.yml" {
		t.Fatalf("third name %q", name3)
	}
	h.mu.Lock()
	h.perm, h.octo = "write", "write"
	h.mu.Unlock()
	forgetPerms(app)
	files.set("h4", map[string]string{".mergepace.yml": on, workflowPathOf(name2): file2, workflowPathOf(name3): file3})
	app.checkCIOffer(ctx, "acme/app")
	if o, _ := db.offerFor(name3); o.Failed != ciWhyNotAdmin || db.count() != 1 {
		t.Fatalf("not an admin: %+v, %d launchers", o, db.count())
	}
}

// #1623: the file's name is never picked while the repository's
// connections can't be read (the new file could replace one in use).
func TestCIFileNameFailsClosed(t *testing.T) {
	t.Parallel()

	srv, _, _, c, db, _ := ciOfferSite(t)
	db.mu.Lock()
	db.down = true
	db.mu.Unlock()
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
	if !strings.Contains(b, "couldn&#39;t read this repository&#39;s connections, so it can&#39;t name the new file") || strings.Contains(b, "name: Mergepace launcher") {
		t.Errorf("a file was made without reading the connections:\n%s", b[strings.Index(b, "ci-card"):])
	}
}
