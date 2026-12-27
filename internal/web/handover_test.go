package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// The old launcher's own secret: it must never reach a page, an answer
// or a log.
const oldSecret = "tok-OLD-5314"

// handoverSite is routineSite (octo, an admin, signed in) with two
// routine launchers on acme/app: l-old, added by rando, who no longer has
// write access (the fake answers 404), and l-ok, added by lead, who
// writes. l-old serves only reviewers at the strong size, so its roles
// differ from what Your team would give a new routine.
func handoverSite(t *testing.T) (*handoverEnv, launcher.Launcher) {
	t.Helper()
	srv, app, h, c, db, fake := routineSite(t)
	old := launcher.Launcher{ID: "l-old", Repo: "acme/app", Kind: "routine", Role: launcher.RoleReviewer, Tier: "strong",
		URL: "https://hooks.example.com/routines/trig_old/fire", CreatedBy: "rando", CreatedByID: 77, RunsAs: "rando", RunsAsID: 77}
	old.Sealed = app.Launch.Sealer.Seal(old.ID, oldSecret)
	db.saved[old.ID] = old
	db.saved["l-ok"] = launcher.Launcher{ID: "l-ok", Repo: "acme/app", Kind: "routine", Role: launcher.RoleBuilder,
		URL: "https://hooks.example.com/routines/trig_ok/fire", CreatedBy: "lead", CreatedByID: 9,
		Sealed: app.Launch.Sealer.Seal("l-ok", "tok-ok")}
	return &handoverEnv{site: srv.URL, app: app, host: h, c: c, db: db, fake: fake}, old
}

type handoverEnv struct {
	site string
	app  *Server
	host *prHost
	c    *http.Client
	db   *fakeLaunchers
	fake *launcher.Fake
}

// launcherRowOf is launcher id's row on a Agents page.
func launcherRowOf(t *testing.T, page, id string) string {
	t.Helper()
	i := strings.Index(page, `<div class="agent-row" id="launcher-`+id+`">`)
	if i < 0 {
		t.Fatalf("no row for %s:\n%s", id, page)
	}
	row := page[i:]
	if end := strings.Index(row, "\n  </div>"); end > 0 {
		row = row[:end]
	}
	return row
}

// #5314: a launcher stopped because its adder lost write access says so
// on its Team row, with one button, Set up again, for the repository's
// admins only (others are told to ask one); a working launcher keeps Test
// and gets no Set up again. Nothing of the old secret is on the page.
func TestSetUpAgainRow(t *testing.T) {
	t.Parallel()

	e, _ := handoverSite(t)
	_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents")
	row := launcherRowOf(t, page, "l-old")
	has(t, row, "Stopped: rando, who added it, no longer has write access to acme/app",
		`href="/r/acme/app/agents?again=l-old"`, ">Set up again</a>")
	if strings.Contains(row, ">Test</button>") {
		t.Errorf("the stopped row still offers Test:\n%s", row)
	}
	ok := launcherRowOf(t, page, "l-ok")
	if strings.Contains(ok, "Set up again") || !strings.Contains(ok, ">Test</button>") {
		t.Errorf("a working launcher's row:\n%s", ok)
	}
	if strings.Contains(page, oldSecret) {
		t.Fatal("the old secret is on the page")
	}

	for _, perm := range []string{"write", "read"} {
		e.host.mu.Lock()
		e.host.octo = perm
		e.host.mu.Unlock()
		forgetPerms(e.app)
		_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents")
		if strings.Contains(page, "again=l-old") || strings.Contains(page, ">Set up again</a>") {
			t.Errorf("%s access sees Set up again", perm)
		}
		if perm == "write" {
			has(t, launcherRowOf(t, page, "l-old"), "Ask a repository admin to set it up again.")
		}
	}
}

// #5314: Set up again opens the launcher kind's add form filled in with
// everything the launcher has but its secret; Save adds the new launcher
// under the admin (by login and account ID, running as them, serving the
// old one's roles at its size), removes the old one with its sealed
// secret, and records one audit entry. The new launcher passes the
// adder check, so it starts agents on the next run.
func TestSetUpAgainSaves(t *testing.T) {
	t.Parallel()

	e, old := handoverSite(t)
	_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents?again=l-old")
	has(t, page, `name="replaces" value="l-old"`, `id="routine-again"`, `value="`+old.URL+`"`,
		`<option value="strong" selected>`, `name="token" type="password"`, "Starts: reviewers")
	if strings.Contains(page, oldSecret) {
		t.Fatal("the old secret is on the form")
	}

	const token = "tok-NEW-5314"
	code, loc, body := postRoutine(t, e.c, e.site, "", url.Values{"url": {old.URL}, "token": {token}, "tier": {"strong"}, "replaces": {"l-old"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/agents?open=connections&saved=tested" {
		t.Fatalf("save: %d %q\n%s", code, loc, body)
	}
	if _, ok := e.db.saved["l-old"]; ok || len(e.db.saved) != 2 {
		t.Fatalf("the old launcher is still there: %d launchers", len(e.db.saved))
	}
	var now launcher.Launcher
	for id, l := range e.db.saved {
		if id != "l-ok" {
			now = l
		}
	}
	if now.Kind != "routine" || now.URL != old.URL || now.Tier != "strong" || strings.Join(roleNames(now), ",") != "reviewer" ||
		now.CreatedBy != "octo" || now.CreatedByID != 1 || now.RunsAs != "octo" || now.Secret != "" {
		t.Fatalf("new launcher %+v", now)
	}
	if got, err := e.app.Launch.Sealer.Open(now.ID, now.Sealed); err != nil || got != token {
		t.Fatalf("the new launcher's secret opens to %q, %v", got, err)
	}
	ev := launcherEvents(e.app)
	if len(ev) != 1 || ev[0].Kind != events.LauncherAdded || ev[0].Agent != "octo" || ev[0].Launcher != now.ID {
		t.Fatalf("events %+v, want one entry", ev)
	}
	if got, want := eventText(ev[0]), "Set up again: a reviewer launcher, added by octo, replaces the one rando added"; got != want {
		t.Errorf("entry %q, want %q", got, want)
	}
	if gone := e.app.AddersGone(context.Background(), "acme/app", []launcher.Launcher{now}); len(gone) != 0 {
		t.Fatalf("the new launcher is stopped too: %v", gone)
	}
	_, page = get(t, e.c, e.site+onTeam(loc))
	for _, leak := range []string{oldSecret, token} {
		if strings.Contains(page, leak) || strings.Contains(body, leak) {
			t.Fatalf("%q is on the page", leak)
		}
	}
}

// #5314: Set up again replaces only a launcher stopped for its adder's
// access, of the form's kind, and only for an admin: anything else is
// refused with nothing added or removed (fail closed).
func TestSetUpAgainRefusals(t *testing.T) {
	t.Parallel()

	e, old := handoverSite(t)
	// The form for a working launcher, or one that isn't there: the
	// page says why, with no form filled in.
	for _, id := range []string{"l-ok", "l-none"} {
		_, page := getTeam(t, e.c, e.site+"/r/acme/app/agents?again="+id)
		if strings.Contains(page, `name="replaces"`) {
			t.Errorf("%s: the form is filled in", id)
		}
		if id == "l-ok" {
			has(t, page, "isn&#39;t stopped for its adder&#39;s access")
		}
	}
	v := func(replaces string) url.Values {
		return url.Values{"url": {old.URL}, "token": {"tok-x"}, "replaces": {replaces}}
	}
	if code, _, body := postRoutine(t, e.c, e.site, "", v("l-ok")); code != http.StatusConflict || !strings.Contains(body, "isn&#39;t stopped") {
		t.Fatalf("a working launcher: %d\n%s", code, body)
	}
	if code, _, _ := postRoutine(t, e.c, e.site, "", v("l-none")); code != http.StatusNotFound {
		t.Fatalf("no such launcher: %d", code)
	}
	// Another kind's form.
	e.app.Launch.Kinds.Register(webhookFake{&launcher.Fake{KindName: "hook"}})
	code, _, body := postAgentsForm(t, e.c, e.site, "/r/acme/app/agents/launcher-new", "", url.Values{"kind": {"hook"}, "url": {"https://agents.example.com/x"}, "replaces": {"l-old"}})
	if code != http.StatusConflict || !strings.Contains(body, "another kind of connection") {
		t.Fatalf("another kind: %d\n%s", code, body)
	}
	// Not an admin.
	e.host.mu.Lock()
	e.host.octo = "write"
	e.host.mu.Unlock()
	forgetPerms(e.app)
	if _, page := getTeam(t, e.c, e.site+"/r/acme/app/agents?again=l-old"); strings.Contains(page, `name="replaces"`) {
		t.Error("a writer gets the form")
	}
	if code, _, _ := postRoutine(t, e.c, e.site, "", v("l-old")); code != http.StatusForbidden {
		t.Fatalf("a writer: %d", code)
	}
	if len(e.db.saved) != 2 || e.db.saved["l-old"].ID == "" || len(launcherEvents(e.app)) != 0 || len(e.fake.Calls()) != 0 {
		t.Fatalf("refusals changed something: %d launchers, %d events", len(e.db.saved), len(launcherEvents(e.app)))
	}
}

// noDelete is a launcher store whose removals fail.
type noDelete struct{ *fakeLaunchers }

func (noDelete) DeleteLauncher(context.Context, string, string) (bool, error) {
	return false, errors.New("database down")
}

// #5314: when the old launcher can't be removed, the new one is kept, the
// page says what to press, and the old one stays stopped.
func TestSetUpAgainKeepsOldWhenRemoveFails(t *testing.T) {
	t.Parallel()

	e, old := handoverSite(t)
	e.app.Launch.Store = noDelete{e.db}
	code, loc, body := postRoutine(t, e.c, e.site, "", url.Values{"url": {old.URL}, "token": {"tok-NEW"}, "tier": {"strong"}, "replaces": {"l-old"}})
	if code != http.StatusSeeOther || !strings.Contains(loc, keptOldQuery+"=1") {
		t.Fatalf("save: %d %q\n%s", code, loc, body)
	}
	if len(e.db.saved) != 3 || e.db.saved["l-old"].ID == "" {
		t.Fatalf("%d launchers, want the new one added and the old one kept", len(e.db.saved))
	}
	_, page := get(t, e.c, e.site+onTeam(loc))
	has(t, page, "The new connection works. Couldn&#39;t remove the old one: press Remove on it.")
	has(t, launcherRowOf(t, page, "l-old"), "Stopped: rando")
	if ev := launcherEvents(e.app); len(ev) != 1 {
		t.Fatalf("events %+v, want one entry", ev)
	}
}

// #5314: POST /api/v1/launchers/{id}/set-up-again takes only the
// server-wide access key, as adding a launcher does, replaces only a
// stopped launcher, and never answers with a secret it was given.
func TestSetUpAgainAPI(t *testing.T) {
	t.Parallel()

	e, old := handoverSite(t)
	u := e.site + "/api/v1/launchers/l-old/set-up-again"
	if code, _ := call(t, "POST", u, "", `{"repo":"acme/app","secret":"tok-API"}`); code != http.StatusUnauthorized {
		t.Fatalf("no key: %d", code)
	}
	if code, _ := call(t, "POST", e.site+"/api/v1/launchers/l-ok/set-up-again", "tok", `{"repo":"acme/app","secret":"tok-API"}`); code != http.StatusConflict {
		t.Fatalf("a working launcher: %d", code)
	}
	if code, _ := call(t, "POST", u, "tok", `{"repo":"acme/app","secret":"tok-API","kind":"other"}`); code != http.StatusBadRequest {
		t.Fatalf("a field it doesn't take: %d", code)
	}
	if code, _ := call(t, "GET", u, "tok", ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", code)
	}
	if len(e.db.saved) != 2 || len(launcherEvents(e.app)) != 0 {
		t.Fatal("a refusal changed something")
	}

	code, body := call(t, "POST", u, "tok", `{"repo":"acme/app","secret":"tok-API"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var a setUpAgainAnswer
	decodeJSON(t, body, &a)
	if a.Replaced != "l-old" || a.Problem != "" || a.Kind != "routine" || a.Tier != "strong" || strings.Join(a.Roles, ",") != "reviewer" || a.CreatedBy != launcherBy {
		t.Fatalf("answer %+v", a)
	}
	for _, leak := range []string{"tok-API", oldSecret} {
		if strings.Contains(body, leak) {
			t.Fatalf("the answer has %q", leak)
		}
	}
	if _, ok := e.db.saved["l-old"]; ok {
		t.Fatal("the old launcher is still there")
	}
	if got, err := e.app.Launch.Sealer.Open(a.ID, e.db.saved[a.ID].Sealed); err != nil || got != "tok-API" || e.db.saved[a.ID].URL != old.URL {
		t.Fatalf("new launcher %+v: %q, %v", e.db.saved[a.ID], got, err)
	}
	if ev := launcherEvents(e.app); len(ev) != 1 || !strings.HasPrefix(eventText(ev[0]), "Set up again: a reviewer launcher") {
		t.Fatalf("events %+v", ev)
	}
	// It's gone now: nothing to set up again.
	if code, _ := call(t, "POST", u, "tok", `{"repo":"acme/app","secret":"tok-API"}`); code != http.StatusNotFound {
		t.Fatalf("again: %d", code)
	}
}

// #5519: two set-up-again API calls at once leave one new launcher; the
// second gets the page's answer for a launcher already set up again.
func TestSetUpAgainAPITwiceAtOnce(t *testing.T) {
	t.Parallel()

	e, _ := handoverSite(t)
	e.app.Launch.Store = newRacingLaunchers(e.db, 2)
	u := e.site + "/api/v1/launchers/l-old/set-up-again"
	codes, bodies := make([]int, 2), make([]string, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], bodies[i] = call(t, "POST", u, "tok", `{"repo":"acme/app","secret":"tok-API"}`)
		}()
	}
	wg.Wait()
	var ok, refused int
	for i, c := range codes {
		switch c {
		case http.StatusCreated:
			ok++
		case http.StatusConflict:
			refused++
			has(t, bodies[i], setUpAgainRaced)
		default:
			t.Fatalf("answer %d: %d\n%s", i, c, bodies[i])
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("answers %v, want one created and one refused", codes)
	}
	if _, there := e.db.saved["l-old"]; there || len(e.db.saved) != 2 {
		t.Fatalf("%d launchers, want l-ok and one new one", len(e.db.saved))
	}
}
