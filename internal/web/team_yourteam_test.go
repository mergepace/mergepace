package web

import (
	"bytes"
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/team"
)

var (
	teamVersionRE = regexp.MustCompile(`name="v" value="([0-9a-f]+)"`)
	teamConfirmRE = regexp.MustCompile(`name="confirm" value="([^"]*)"`)
)

// teamBlock is the "Who works here" card of a page: its forms hold the
// version and the confirmation to send back, not How much agents may do's.
func teamBlock(page string) string {
	i := strings.Index(page, `<section class="card" id="team"`)
	if i < 0 {
		return page
	}
	if j := strings.Index(page[i:], "</section>"); j >= 0 {
		return page[i : i+j]
	}
	return page[i:]
}

// The Agents screen: "Your team" with the recommended answer, the list
// before saving with its "Looser:" lines first, admin only, saved only
// with the version and lines it showed, launchers that serve several roles
// gaining the answer's roles, and on into "Add agents" for a role with no
// agent.
func TestYourTeamScreen(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	r := launcher.Launcher{ID: "routine-1", Repo: "acme/app", Kind: "webhook", URL: "https://hooks.example.com/x", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	r.Sealed = sealer.Seal(r.ID, "s3cret")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{r.ID: r}}
	app.Launch.Store, app.Launch.Sealer = db, sealer
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	page := func(q string) string { _, b := getTeam(t, c, srv.URL+"/r/acme/app/agents"+q); return b }
	post := func(v url.Values) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/team", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Location"), string(b)
	}
	form := func(body, answer string) url.Values {
		t.Helper()
		v, cf := teamVersionRE.FindStringSubmatch(teamBlock(body)), teamConfirmRE.FindAllStringSubmatch(teamBlock(body), -1)
		if v == nil || cf == nil {
			t.Fatalf("no list before saving:\n%s", body)
		}
		return url.Values{"answer": {answer}, "v": {v[1]}, "confirm": {html.UnescapeString(cf[len(cf)-1][1])}}
	}
	inForce := func() team.Answer { return team.InForce(app.Settings.For("acme/app").Apply(app.Settings.Base)) }

	// Read-only people see the team, and can't change it.
	set("write")
	b := page("?team=small_team")
	if !strings.Contains(b, "Who works here") || strings.Contains(b, "Set up my team") || strings.Contains(b, "Set up your team as") ||
		!strings.Contains(b, "Only the repository's admins can change this.") {
		t.Fatalf("write access:\n%s", b)
	}
	before := inForce()
	if code, _, _ := post(url.Values{"answer": {"small_team"}, "v": {"x"}}); code != http.StatusForbidden {
		t.Fatalf("write access saved: %d", code)
	}

	set("admin")
	b = page("")
	picks := 3
	if team.InForce(app.Settings.For("acme/app").Apply(app.Settings.Base)) != team.Custom {
		picks = 2 // the one in force says "Now" instead
	}
	// One way to pick: the three Picks, the one in force marked "Now",
	// and no second "Set up my team" button.
	// The choices are one radio group: every radio in "Who works here"
	// has the same name, so picking one unpicks the others.
	teamRadios := regexp.MustCompile(`aria-label="Who works here"[\s\S]*?</form>`).FindString(b)
	radioForm := teamRadios
	teamRadios = strings.Join(regexp.MustCompile(`<input type="radio" name="[^"]*"`).FindAllString(teamRadios, -1), "\n")
	if n := strings.Count(teamRadios, `<input type="radio" name="answer"`); n != 4 || strings.Count(teamRadios, "\n") != 3 {
		t.Fatalf("The choices aren't one radio group named answer:\n%s", teamRadios)
	}
	if strings.Contains(b, "Set up my team") || strings.Count(radioForm, ` disabled>`) != 4-picks || !strings.Contains(b, ` checked disabled>`) {
		t.Fatalf("Your team has more than the Picks:\n%s", b)
	}
	// The routine gives no approval keys on this server: Just me is
	// recommended.
	if !regexp.MustCompile(`Just me</span><span class="choice-line">[^<]*Recommended\.`).MatchString(b) {
		t.Fatalf("Just me not recommended:\n%s", b)
	}
	// One click shows the list: what turns on, the cost, Save and Change.
	b = page("?team=small_team")
	for _, want := range []string{"Set up your team as Small team?", "Builders and reviewers: up to 24 agent starts a day together.",
		"Usage: Measured after the first week.", ">Save</button>", `href="/r/acme/app/agents?open=z_team">Change</a>`} {
		if !strings.Contains(b, want) {
			t.Fatalf("list before saving: no %q\n%s", want, b)
		}
	}
	if strings.Contains(b, "I&#39;ll approve") || strings.Contains(b, "Merge rules") {
		t.Fatalf("the list says something about merge answers:\n%s", b)
	}

	// Full team: its "Looser:" lines are listed first, and nothing is
	// saved without them sent back.
	b = page("?team=full_team")
	if i, j := strings.Index(b, "Looser:"), strings.Index(b, "What turns on:"); i < 0 || j < 0 || i > j {
		t.Fatalf("Looser: lines not first:\n%s", b)
	}
	if !strings.Contains(b, "Looser: launcher routine-1 also starts the planner agent.") {
		t.Fatalf("the routine's new role isn't listed:\n%s", b)
	}
	full := form(b, "full_team")
	unconfirmed := url.Values{"answer": full["answer"], "v": full["v"]}
	if code, _, body := post(unconfirmed); code != http.StatusConflict || !strings.Contains(body, "Set up your team as Full team?") {
		t.Fatalf("saved without its Looser: lines: %d\n%s", code, body)
	}
	stale := url.Values{"answer": full["answer"], "v": {"0000"}, "confirm": full["confirm"]}
	if code, _, body := post(stale); code != http.StatusConflict || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("stale: %d\n%s", code, body)
	}
	if code, _, _ := post(url.Values{"answer": {"custom"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("custom: %d", code)
	}
	if inForce() != before || len(db.saved[r.ID].Roles) != 2 {
		t.Fatalf("saved before confirming: %s %v", inForce(), db.saved[r.ID].Roles)
	}

	// Saved: the settings and the routine's new roles; every role has an
	// agent, so the page shows the team saved.
	code, loc, body := post(full)
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", code, body)
	}
	if inForce() != team.FullTeam {
		t.Fatalf("in force: %s", inForce())
	}
	got := db.saved[r.ID]
	if !got.ServesRole(launcher.RolePlanner) || !got.ServesRole(launcher.RoleImprover) || !got.ServesRole(launcher.RoleReviewer) || !bytes.Equal(got.Sealed, r.Sealed) {
		t.Fatalf("routine after: %+v", got)
	}
	if loc != "/r/acme/app/agents?team=saved&was=just_me#team" {
		t.Fatalf("redirect: %q", loc)
	}
	if b := page("?team=saved&was=just_me"); !strings.Contains(b, "Saved: Just me → Full team") || !strings.Contains(b, `name="answer" value="full_team" checked disabled>`) ||
		!strings.Contains(b, `href="/r/acme/app/agents?team=just_me#team"`) || !strings.Contains(b, ">Undo</a>") {
		t.Fatalf("after saving:\n%s", b)
	}

	// Without the routine, a role the team needs has no agent: it shows
	// on "What this repository needs" with Add, and a save goes on into
	// "Add agents".
	app.WaitTeamReads() // no read of the page's facts runs while the routine goes
	delete(db.saved, r.ID)
	forgetTeamFacts(app)
	if _, b := getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents"); !strings.Contains(b, "Planner agent: your team needs one, and no agent starts it") ||
		!strings.Contains(b, `<a class="button ui-act" href="/r/acme/app/agents?open=addagent&amp;role=planner">Add</a>`) {
		t.Fatalf("no Add for the planner:\n%s", b)
	}
	b = page("?team=small_team")
	if code, loc, body := post(form(b, "small_team")); code != http.StatusSeeOther || loc != "/r/acme/app/agents?open=addagent&role=planner&team=saved&was=full_team" {
		t.Fatalf("small team: %d %q\n%s", code, loc, body)
	}
	if inForce() != team.SmallTeam {
		t.Fatalf("in force: %s", inForce())
	}
}

// "Your team" changes only a launcher's roles: a launcher paused or
// removed between its read and its save stays paused or removed, one whose
// roles changed meanwhile is left alone, and each change goes in the log.
func TestTeamRolesFieldOnly(t *testing.T) {
	t.Parallel()

	mk := func(id string) launcher.Launcher {
		return launcher.Launcher{ID: id, Repo: "acme/app", Kind: "webhook", URL: "https://hooks.example.com/x", Role: launcher.RoleBuilder,
			Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, Sealed: []byte("sealed")}
	}
	plan := func(id string) []launcher.Launcher {
		l := mk(id)
		l.Roles = append(slices.Clone(l.Roles), launcher.RolePlanner)
		return []launcher.Launcher{l}
	}
	run := func(t *testing.T, hook func(db *fakeLaunchers)) (*Server, *fakeLaunchers, string) {
		app, _, db := launcherServer(t)
		db.saved["l-1"] = mk("l-1")
		db.beforeRoles = func() { hook(db) }
		return app, db, app.teamRoles(context.Background(), "acme/app", "octo", plan("l-1"))
	}

	t.Run("changed", func(t *testing.T) {
		t.Parallel()
		app, db, problem := run(t, func(*fakeLaunchers) {})
		if problem != "" || !db.saved["l-1"].ServesRole(launcher.RolePlanner) {
			t.Fatalf("not changed: %q %+v", problem, db.saved["l-1"])
		}
		ev := app.Events.Recent("acme/app", 5)
		if len(ev) != 1 || ev[0].Kind != events.LauncherRolesChanged || ev[0].Launcher != "l-1" || ev[0].Agent != "octo" ||
			!strings.Contains(ev[0].Detail, "builder+reviewer+planner") || strings.Contains(ev[0].Detail, "sealed") {
			t.Fatalf("events: %+v", ev)
		}
	})
	t.Run("paused meanwhile", func(t *testing.T) {
		t.Parallel()
		_, db, _ := run(t, func(db *fakeLaunchers) {
			db.mu.Lock()
			l := db.saved["l-1"]
			l.Paused = true
			db.saved["l-1"] = l
			db.mu.Unlock()
		})
		if l := db.saved["l-1"]; !l.Paused || !l.ServesRole(launcher.RolePlanner) {
			t.Fatalf("pause undone or roles missing: %+v", l)
		}
	})
	t.Run("removed meanwhile", func(t *testing.T) {
		t.Parallel()
		app, db, _ := run(t, func(db *fakeLaunchers) {
			db.mu.Lock()
			delete(db.saved, "l-1")
			db.mu.Unlock()
		})
		if _, back := db.saved["l-1"]; back {
			t.Fatal("a removed launcher was added again")
		}
		if ev := app.Events.Recent("acme/app", 5); len(ev) != 0 {
			t.Fatalf("events for a launcher not changed: %+v", ev)
		}
	})
	t.Run("roles changed meanwhile", func(t *testing.T) {
		t.Parallel()
		app, db, _ := run(t, func(db *fakeLaunchers) {
			db.mu.Lock()
			l := db.saved["l-1"]
			l.Roles = []launcher.Role{launcher.RoleBuilder}
			db.saved["l-1"] = l
			db.mu.Unlock()
		})
		if l := db.saved["l-1"]; !slices.Equal(l.Roles, []launcher.Role{launcher.RoleBuilder}) {
			t.Fatalf("roles overwritten: %+v", l)
		}
		if ev := app.Events.Recent("acme/app", 5); len(ev) != 0 {
			t.Fatalf("events for a launcher not changed: %+v", ev)
		}
	})
}

// #2979: the size buttons answer an htmx post with the "Your team" block
// only: the list with its "Looser:" lines, a problem, and the saved team;
// a save that needs an agent goes on to "Add agents" (HX-Redirect). Without
// script the post redirects as before (TestYourTeamScreen).
func TestYourTeamHX(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	r := launcher.Launcher{ID: "routine-1", Repo: "acme/app", Kind: "webhook", URL: "https://hooks.example.com/x", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	r.Sealed = sealer.Seal(r.ID, "s3cret")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{r.ID: r}}
	app.Launch.Store, app.Launch.Sealer = db, sealer
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	const path = "/r/acme/app/agents/team"
	_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?team=full_team")
	v, cf := teamVersionRE.FindStringSubmatch(teamBlock(page)), teamConfirmRE.FindAllStringSubmatch(teamBlock(page), -1)
	if v == nil || cf == nil {
		t.Fatalf("no list before saving:\n%s", page)
	}
	only := func(body string, want ...string) {
		t.Helper()
		if !strings.HasPrefix(body, `<section class="card" id="team"`) || strings.Contains(body, "<h1") || strings.Contains(body, "What this repository needs") {
			t.Fatalf("not the team block only:\n%s", body)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("block lacks %q:\n%s", w, body)
			}
		}
	}

	// A problem is said inside the block, with a 200.
	code, hd, body := postHX(t, c, srv.URL, path, url.Values{"answer": {"custom"}})
	only(body, "Nothing was saved: pick Just me, Small team or Full team.")
	if code != http.StatusOK || hd.Get("Cache-Control") != "no-store" {
		t.Fatalf("problem: %d %v", code, hd)
	}
	// Looser lines first: the list again, nothing saved.
	_, _, body = postHX(t, c, srv.URL, path, url.Values{"answer": {"full_team"}, "v": {v[1]}})
	only(body, "Set up your team as Full team?", "Looser:")
	if team.InForce(app.Settings.For("acme/app").Apply(app.Settings.Base)) == team.FullTeam {
		t.Fatal("saved without its Looser: lines")
	}
	// Confirmed: the saved team.
	code, _, body = postHX(t, c, srv.URL, path, url.Values{"answer": {"full_team"}, "v": {v[1]}, "confirm": {html.UnescapeString(cf[len(cf)-1][1])}})
	only(body, "Saved: Just me → Full team", `name="answer" value="full_team" checked disabled>`)
	if code != http.StatusOK || team.InForce(app.Settings.For("acme/app").Apply(app.Settings.Base)) != team.FullTeam {
		t.Fatalf("save: %d", code)
	}
	// Pick and Change load the block without leaving the page; a choice
	// that adds no work is a button that saves at once.
	_, plain := getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(plain, `hx-post="/r/acme/app/agents/team"`) || !strings.Contains(plain, `hx-target="#team"`) || strings.Contains(plain, `>Pick</a>`) {
		t.Errorf("Pick doesn't swap the block:\n%s", plain)
	}
	// Back to Just me removes work: saved at once, with Undo (which asks
	// "Looser:" again, as it adds the work back).
	_, plain = getTeam(t, c, srv.URL+"/r/acme/app/agents")
	jv := regexp.MustCompile(`name="answer" value="just_me" hx-post="[^"]*" hx-trigger="change" hx-vals="\{&#34;confirm&#34;:&#34;([^&]*)&#34;,&#34;v&#34;:&#34;([0-9a-f]+)&#34;`).FindStringSubmatch(plain)
	if jv == nil {
		t.Fatalf("no Pick that saves at once for Just me:\n%s", plain)
	}
	code, _, body = postHX(t, c, srv.URL, path, url.Values{"answer": {"just_me"}, "v": {jv[2]}, "confirm": {html.UnescapeString(jv[1])}})
	only(body, "Saved: Full team → Just me", `?team=full_team#team"`, ">Undo</a>")
	if code != http.StatusOK || team.InForce(app.Settings.For("acme/app").Apply(app.Settings.Base)) != team.JustMe {
		t.Fatalf("save at once: %d", code)
	}
}
