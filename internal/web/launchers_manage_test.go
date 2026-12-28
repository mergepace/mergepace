package web

import (
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

func TestLauncherList(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	a := sealedLauncher(t, app, "l-a", "acme/app")
	b := sealedLauncher(t, app, "l-b", "Acme/App")
	b.Created = a.Created.Add(time.Hour)
	b.Paused, b.Broken = true, "3 starts in a row never called in"
	db.saved["l-a"], db.saved["l-b"] = a, b
	db.saved["l-x"] = sealedLauncher(t, app, "l-x", "acme/other")
	now := time.Now().UTC()
	db.starts = []launcher.Start{
		{ID: "s-1", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-2 * time.Hour), Result: launcher.ResultFailed},
		{ID: "s-2", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-time.Hour), Result: launcher.ResultSent},
	}
	code, body := call(t, "GET", u+"?repo=acme/app", sharedToken, "")
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var got launcherList
	decodeJSON(t, body, &got)
	list := got.Launchers
	// Two starts in the last 24 hours, of the default 24.
	if got.Repo != "acme/app" || got.StartBudget != 24 || got.StartsPaused || got.StartsToday != 2 || got.BudgetLeft != 22 {
		t.Fatalf("budget %+v", got.budgetView)
	}
	if len(list) != 2 || list[0].ID != "l-a" || list[1].ID != "l-b" {
		t.Fatalf("got %+v", list)
	}
	if ls := list[0].LastStart; ls == nil || ls.Result != "sent" || !ls.At.Equal(now.Add(-time.Hour)) {
		t.Fatalf("last start %+v, want the newest (sent)", ls)
	}
	if !list[1].Paused || list[1].Broken == "" || list[1].LastStart != nil || list[1].Host != "hooks.example.com" {
		t.Fatalf("got %+v", list[1])
	}
	for _, leak := range []string{"tok-xyz", "trig_SECRETPART", "start/", "sealed"} {
		if strings.Contains(body, leak) {
			t.Fatalf("list contains %q:\n%s", leak, body)
		}
	}
	// The server-wide access key must name the repository.
	if code, body := call(t, "GET", u, sharedToken, ""); code != http.StatusUnprocessableEntity || !strings.Contains(body, "owner/name") {
		t.Fatalf("no repo: %d %s", code, body)
	}
	// None yet: an empty list, not null.
	if code, body := call(t, "GET", u+"?repo=acme/none", sharedToken, ""); code != http.StatusOK || !strings.Contains(body, `"launchers": []`) {
		t.Fatalf("none: %d %s", code, body)
	}
}

func TestLauncherRemove(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.saved["l-2"] = sealedLauncher(t, app, "l-2", "acme/other")
	// Another repository's launcher looks missing.
	if code, body := call(t, "DELETE", u+"/l-2?repo=acme/app", sharedToken, ""); code != http.StatusNotFound || !strings.Contains(body, "has no launcher l-2") {
		t.Fatalf("other repo: %d %s", code, body)
	}
	// Start keys CI jobs got through l-1 (and l-2) were given out.
	now := app.Now()
	r := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	_, mine, _ := listed(t, app)(app.Tokens.MakeCIStart(r, "l-1", "s-00000000c1", agenttoken.RoleReviewer, "", now))
	_, others, _ := listed(t, app)(app.Tokens.MakeCIStart(r, "l-2", "s-00000000c2", agenttoken.RoleBuilder, "", now))
	for _, c := range []agenttoken.Claims{mine, others} {
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
	}
	if code, body := call(t, "DELETE", u+"/l-1?repo=acme/app", sharedToken, ""); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if _, ok := db.saved["l-1"]; ok {
		t.Fatal("l-1 is still saved")
	}
	if got, _ := app.Issued.Get(mine.Nonce); got.Cancelled.IsZero() {
		t.Fatal("a CI start key of the removed launcher still works")
	}
	if got, _ := app.Issued.Get(others.Nonce); !got.Cancelled.IsZero() {
		t.Fatal("another launcher's CI start key was cancelled")
	}
	if code, _ := call(t, "DELETE", u+"/l-1?repo=acme/app", sharedToken, ""); code != http.StatusNotFound {
		t.Fatalf("twice: %d, want 404", code)
	}
	if code, _ := call(t, "DELETE", u+"/l-1", sharedToken, ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("no repo: %d, want 422", code)
	}
	evs := launcherEvents(app)
	if len(evs) != 1 || evs[0].Kind != events.LauncherRemoved || evs[0].Launcher != "l-1" || !strings.Contains(evs[0].Detail, "l-1") {
		t.Fatalf("events %+v", evs)
	}
}

func TestLauncherPauseResume(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	sealed := db.saved["l-1"].Sealed

	pause := func(action string) (int, string) {
		return call(t, "POST", u+"/l-1/"+action, sharedToken, `{"repo":"acme/app"}`)
	}
	if code, body := pause("pause"); code != http.StatusOK || !strings.Contains(body, `"paused": true`) {
		t.Fatalf("pause: %d %s", code, body)
	}
	if !db.saved["l-1"].Paused || string(db.saved["l-1"].Sealed) != string(sealed) {
		t.Fatalf("saved %+v, want paused with the same sealed secret", db.saved["l-1"])
	}
	// Pausing again changes nothing and records nothing.
	if code, _ := pause("pause"); code != http.StatusOK {
		t.Fatalf("pause again: %d", code)
	}
	if code, body := pause("resume"); code != http.StatusOK || !strings.Contains(body, `"paused": false`) || db.saved["l-1"].Paused {
		t.Fatalf("resume: %d %s", code, body)
	}
	evs := launcherEvents(app)
	if len(evs) != 2 || evs[0].Kind != events.LauncherPaused || evs[1].Kind != events.LauncherResumed {
		t.Fatalf("events %+v, want paused then resumed", evs)
	}
	if code, _ := call(t, "POST", u+"/l-9/pause", sharedToken, `{"repo":"acme/app"}`); code != http.StatusNotFound {
		t.Fatalf("missing: %d, want 404", code)
	}
}

func TestLauncherNoDatabase(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	app.Launch.Store = nil
	for _, c := range []struct{ method, url, body string }{
		{"POST", u, `{"repo":"acme/app","kind":"made","role":"builder","url":"` + fakeURL + `"}`},
		{"GET", u + "?repo=acme/app", ""},
		{"DELETE", u + "/l-1?repo=acme/app", ""},
		{"POST", u + "/l-1/pause", `{"repo":"acme/app"}`},
	} {
		code, body := call(t, c.method, c.url, sharedToken, c.body)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "DATABASE_URL") {
			t.Errorf("%s %s: %d %s", c.method, c.url, code, body)
		}
	}
	// Set but not reachable right now: 503, try again.
	app.Launch.Store, db.down = db, true
	if code, body := call(t, "GET", u+"?repo=acme/app", sharedToken, ""); code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again") {
		t.Fatalf("down: %d %s", code, body)
	}
	// No sealing key: 503 saying to set it.
	db.down, app.Launch.Sealer = false, nil
	if code, body := call(t, "GET", u+"?repo=acme/app", sharedToken, ""); code != http.StatusServiceUnavailable || !strings.Contains(body, "MERGEPACE_TOKEN_KEY") {
		t.Fatalf("no key: %d %s", code, body)
	}
}

func TestLauncherSetTier(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	set := func(body string) (int, string) { return call(t, "POST", u+"/l-1/tier", sharedToken, body) }
	if code, body := set(`{"repo":"acme/app","tier":"Strong"}`); code != http.StatusOK || !strings.Contains(body, `"tier": "strong"`) || db.saved["l-1"].Tier != "strong" {
		t.Fatalf("set strong: %d %s", code, body)
	}
	if code, _ := set(`{"repo":"acme/app","tier":"strong"}`); code != http.StatusOK {
		t.Fatalf("same again: %d", code)
	}
	for _, bad := range []string{`{"repo":"acme/app","tier":"huge"}`, `{"repo":"acme/app"}`} {
		if code, _ := set(bad); code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d, want 422", bad, code)
		}
	}
	evs := launcherEvents(app)
	if len(evs) != 1 || evs[0].Kind != events.LauncherTierChanged || !strings.Contains(evs[0].Detail, "now strong") {
		t.Fatalf("events %+v, want one tier change", evs)
	}
	if code, _ := call(t, "POST", u+"/l-9/tier", sharedToken, `{"repo":"acme/app","tier":"light"}`); code != http.StatusNotFound {
		t.Fatalf("missing: %d, want 404", code)
	}
}

// List, remove and pause read only the repository's launchers, never every
// repository's, and leave another repository's launcher alone.
func TestLauncherRoutesReadOneRepository(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.saved["l-2"] = sealedLauncher(t, app, "l-2", "acme/app")
	db.saved["l-x"] = sealedLauncher(t, app, "l-x", "acme/other")
	other := db.saved["l-x"]
	for name, c := range map[string]struct{ method, url, body string }{
		"list":   {"GET", u + "?repo=acme/app", ""},
		"pause":  {"POST", u + "/l-1/pause", `{"repo":"acme/app"}`},
		"remove": {"DELETE", u + "/l-2?repo=acme/app", ""},
		"other":  {"POST", u + "/l-x/pause", `{"repo":"acme/app"}`},
	} {
		code, body := call(t, c.method, c.url, sharedToken, c.body)
		if name != "other" && code != http.StatusOK || name == "other" && code != http.StatusNotFound {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if db.loads != 0 {
		t.Fatalf("read every repository's launchers %d times", db.loads)
	}
	for _, repo := range db.asked {
		if !strings.EqualFold(repo, "acme/app") {
			t.Fatalf("read the launchers of %s", repo)
		}
	}
	if got := db.saved["l-x"]; got.Paused || got.Broken != "" || got.Repo != other.Repo {
		t.Fatalf("another repository's launcher changed: %+v", got)
	}
	if _, ok := db.saved["l-2"]; ok || !db.saved["l-1"].Paused {
		t.Fatalf("the repository's own changes: %+v", db.saved)
	}
}

// A method a launcher address doesn't take answers 405 with Allow.
func TestLauncherWrongMethod(t *testing.T) {
	t.Parallel()

	_, u, _ := launcherServer(t)
	for _, c := range []struct{ method, path, allow string }{
		{"PUT", "", "GET, POST"},
		{"DELETE", "", "GET, POST"},
		{"PUT", "/l-1", "DELETE"},
		{"GET", "/l-1", "DELETE"},
		{"GET", "/l-1/pause", "POST"},
		{"DELETE", "/l-1/test", "POST"},
		{"GET", "/settings", "DELETE, POST"},
		{"PUT", "/pause-all", "DELETE, POST"},
	} {
		req, _ := http.NewRequest(c.method, u+c.path, nil)
		req.Header.Set("Authorization", "Bearer "+sharedToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != c.allow {
			t.Errorf("%s %s: %d, Allow %q, want 405 with %q", c.method, c.path, resp.StatusCode, resp.Header.Get("Allow"), c.allow)
		}
	}
	// An address that isn't one is still 404.
	for _, path := range []string{"/l-1/nope", "/l-1/pause/x", "/a/b/c"} {
		if code, _ := call(t, "POST", u+path, sharedToken, `{}`); code != http.StatusNotFound {
			t.Errorf("POST %s: %d, want 404", path, code)
		}
	}
}

// Anything after the first JSON value is refused.
func TestLauncherBodyOneValue(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	add := `{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"t"}`
	for name, c := range map[string]struct{ url, body string }{
		"add, two values":  {u, add + ` {"repo":"acme/other"}`},
		"add, extra text":  {u, add + `x`},
		"pause, two":       {u + "/l-1/pause", `{"repo":"acme/app"}{"repo":"acme/app"}`},
		"pause, extra end": {u + "/l-1/pause", `{"repo":"acme/app"}]`},
	} {
		if code, body := call(t, "POST", c.url, sharedToken, c.body); code != http.StatusBadRequest || !strings.Contains(body, "JSON with only") {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	if len(db.saved) != 1 || db.saved["l-1"].Paused {
		t.Fatalf("a refused body changed something: %+v", db.saved)
	}
	// Spaces after the value are fine.
	if code, body := call(t, "POST", u, sharedToken, add+"\n  "); code != http.StatusCreated {
		t.Fatalf("trailing space: %d %s", code, body)
	}
}

// launchersFixed reads the events kept longer: on a busy repository, a
// resume or tier change still clears the hold after many newer events
// (#2220).
func TestLaunchersFixedOnABusyRepository(t *testing.T) {
	t.Parallel()
	app := &Server{Events: &events.Log{}}
	t0 := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	app.Events.Add(events.Event{At: t0, Repo: "acme/app", Kind: events.LauncherResumed, Launcher: "l-1", Detail: "l-1 (webhook)"})
	app.Events.Add(events.Event{At: t0.Add(time.Second), Repo: "acme/app", Kind: events.LauncherTierChanged, Launcher: "l-2", Detail: "l-2 (webhook): now strong"})
	for i := range events.KeepPerRepo + 10 {
		app.Events.Add(events.Event{At: t0.Add(time.Minute + time.Duration(i)*time.Second), Repo: "acme/app", Kind: events.TaskAsked, Agent: "busy"})
	}
	got := app.launchersFixed("acme/app")
	if !got["l-1"].Equal(t0) || !got["l-2"].Equal(t0.Add(time.Second)) {
		t.Fatalf("fixed: %v", got)
	}
}

// launchersFixed takes the launcher from the event's own Launcher, and from
// the start of its Detail only for events recorded before that was kept: a
// Detail that names no launcher doesn't hide one the event carries.
func TestLaunchersFixedReadsEventLauncher(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.LauncherTierChanged, Launcher: "l-new", Detail: "now strong"})
	app.Events.Add(events.Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: events.LauncherResumed, Detail: "l-old (Old one)"})
	got := app.launchersFixed("acme/app")
	if len(got) != 2 || !got["l-new"].Equal(at) || !got["l-old"].Equal(at.Add(time.Minute)) {
		t.Fatalf("launchersFixed = %v; want l-new (its Launcher) and l-old (its Detail)", got)
	}
}

// #3931: moving the builder to another account makes the reviewer that
// runs as the builders' old account count as another reviewer: the Save
// lists that reviewer under "Looser:" and saves nothing until the yes button.
// Moving the reviewer to the builders' account lists nothing.
func TestConnectionChangeBuilderAccountLooser(t *testing.T) {
	t.Parallel()
	site, _, db, browser, _ := connSite(t)
	const path = "/r/acme/app/agents/launcher-change"
	move := url.Values{"launcher": {"l-b"}, "v": {formValue(t, changeForm(t, browser, site, "l-b"), "v")}, "role": {"builder"}, "tier": {"standard"}, "runs_as": {"octo"}}
	code, hd, body := postHX(t, browser, site, path, move)
	body = html.UnescapeString(body)
	want := `Looser:</strong> Reviewer approvals from "Reviewer · standard" now count as another reviewer: it runs as mallory, builders run as octo.`
	if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-ask-l-b" || !strings.Contains(body, want) {
		t.Fatalf("the builder's move: %d %v\n%s", code, hd, body)
	}
	if l := connOf(t, db, "l-b"); l.RunsAs != "mallory" {
		t.Fatalf("saved before the yes button: %+v", l)
	}
	move.Set("confirm", formValue(t, body, "confirm"))
	code, hd, body = postHX(t, browser, site, path, move)
	onlyRow(t, code, hd, html.UnescapeString(body), "Saved: runs as mallory → octo.")

	// The reviewer moves onto the builders' account: it stops counting,
	// so it saves at once.
	stricter := url.Values{"launcher": {"l-r"}, "v": {formValue(t, changeForm(t, browser, site, "l-r"), "v")}, "role": {"reviewer"}, "tier": {"standard"}, "runs_as": {"octo"}}
	code, hd, body = postHX(t, browser, site, path, stricter)
	onlyRow(t, code, hd, html.UnescapeString(body), "Saved: runs as mallory → octo.")
}

// #843: Change has a box for the address. A new one needs the token again
// in the same Save, gets the add form's checks, is said by its host alone
// in What happened and Recent changes, and only admins can change it.
func TestConnectionChangeAddress(t *testing.T) {
	t.Parallel()
	site, app, db, browser, set := connSite(t)
	const path = "/r/acme/app/agents/launcher-change"
	before := connOf(t, db, "l-b")
	form := changeForm(t, browser, site, "l-b")
	if !strings.Contains(form, `name="url"`) || !strings.Contains(form, `value="`+fakeURL+`"`) || !strings.Contains(form, "needs the token again") {
		t.Fatalf("no address box:\n%s", form)
	}
	ok := url.Values{"launcher": {"l-b"}, "v": {formValue(t, form, "v")}, "role": {"builder"}, "tier": {"standard"}, "runs_as": {"mallory"},
		"url": {"https://new.example.com/start/trig_NEWPART"}}
	unchanged := func(what string) {
		t.Helper()
		if l := connOf(t, db, "l-b"); l.URL != before.URL || !slices.Equal(l.Sealed, before.Sealed) {
			t.Fatalf("%s saved: %+v", what, l)
		}
	}
	// Without the token: nothing saved, so the saved one never goes there.
	code, hd, body := postHX(t, browser, site, path, ok)
	if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-ask-l-b" || !strings.Contains(body, "needs the token again") || strings.Contains(body, "NEWPART") {
		t.Errorf("no token: %d %v\n%s", code, hd, body)
	}
	unchanged("a new address without its token")
	// The add form's checks: a plain http:// address is refused.
	bad := url.Values{}
	for k, v := range ok {
		bad[k] = slices.Clone(v)
	}
	bad.Set("url", "http://new.example.com/start")
	bad.Set("token", "tok-new")
	if _, hd, body := postHX(t, browser, site, path, bad); hd.Get("HX-Retarget") != "#change-ask-l-b" || !strings.Contains(body, "https://") {
		t.Errorf("an http address: %v\n%s", hd, body)
	}
	unchanged("an http address")
	// Write access only: refused.
	set("write")
	withToken := url.Values{}
	for k, v := range ok {
		withToken[k] = slices.Clone(v)
	}
	withToken.Set("token", "tok-new")
	if _, _, body := postHX(t, browser, site, path, withToken); !strings.Contains(body, "Only the admins") {
		t.Errorf("write access: %s", body)
	}
	unchanged("write access")
	set("admin")

	code, hd, body = postHX(t, browser, site, path, withToken)
	onlyRow(t, code, hd, html.UnescapeString(body), "Saved: address → new.example.com; new token. Press Test to check that it reaches your agent at the new address.")
	if strings.Contains(body, "NEWPART") || strings.Contains(body, "tok-new") {
		t.Fatalf("the answer shows the address or the token:\n%s", body)
	}
	l := connOf(t, db, "l-b")
	if plain, err := app.Launch.Sealer.Open("l-b", l.Sealed); l.URL != "https://new.example.com/start/trig_NEWPART" || err != nil || plain != "tok-new" {
		t.Fatalf("saved %q with %q, %v", l.URL, plain, err)
	}
	var moved []events.Event
	for _, e := range launcherEvents(app) {
		if e.Kind == events.LauncherAddressChanged {
			moved = append(moved, e)
		}
	}
	if len(moved) != 1 || moved[0].Agent != "octo" || moved[0].Launcher != "l-b" || strings.Contains(moved[0].Detail, "NEWPART") || strings.Contains(moved[0].Detail, "SECRETPART") {
		t.Fatalf("address events: %+v", moved)
	}
	if got := eventText(moved[0]); !strings.Contains(got, "changed the address of a builder launcher: hooks.example.com → new.example.com") {
		t.Errorf("What happened: %q", got)
	}
	lines := app.withEventChanges("acme/app", nil)
	if len(lines) != 1 || lines[0].Who != "octo" || lines[0].What != "Builder address" || lines[0].Change != "hooks.example.com → new.example.com" {
		t.Errorf("Recent changes: %+v", lines)
	}
}

// #843: a new address for a kind whose secret Mergepace makes gets a new
// one, saved with it and shown once in the Change form's place.
func TestConnectionChangeAddressMadeSecret(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := connSite(t)
	db.mu.Lock()
	m := db.saved["l-b"]
	m.Kind = "made"
	db.saved["l-b"] = m
	db.mu.Unlock()
	form := changeForm(t, browser, site, "l-b")
	if !strings.Contains(form, `name="url"`) || !strings.Contains(form, "gets a new secret, shown once") {
		t.Fatalf("no address box:\n%s", form)
	}
	code, hd, body := postHX(t, browser, site, "/r/acme/app/agents/launcher-change", url.Values{"launcher": {"l-b"}, "v": {formValue(t, form, "v")},
		"role": {"builder"}, "tier": {"standard"}, "runs_as": {"mallory"}, "url": {"https://new.example.com/hook"}})
	if code != http.StatusOK || hd.Get("HX-Retarget") != "#change-body-l-b" || hd.Get("Cache-Control") != "no-store" || !strings.Contains(body, "Copy the secret now: it's shown once.") {
		t.Fatalf("answer: %d %v\n%s", code, hd, body)
	}
	l := connOf(t, db, "l-b")
	plain, err := app.Launch.Sealer.Open("l-b", l.Sealed)
	if err != nil || l.URL != "https://new.example.com/hook" || len(plain) < 32 || !strings.Contains(body, plain) {
		t.Fatalf("saved %q, secret %d bytes, %v; shown: %v", l.URL, len(plain), err, strings.Contains(body, plain))
	}
	if form := changeForm(t, browser, site, "l-b"); strings.Contains(form, plain) {
		t.Error("the secret is shown again")
	}
}
