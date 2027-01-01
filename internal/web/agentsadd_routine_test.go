package web

import (
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/settings"
)

// "Add an agent" leads with the one setup line for a routine that serves
// every role the team answer in force needs; nobody types the roles. The
// worker and CI steps sit under "Other ways" and open when a link asks.
func TestAgentsScreenRoutineLeads(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, "One routine for every role") || !strings.Contains(b, html.EscapeString(prompts.SetupLine)) {
		t.Fatalf("the page doesn't lead with the routine and its one setup line:\n%s", b)
	}
	if !strings.Contains(b, "It serves builders and reviewers.") {
		t.Fatalf("custom settings: the routine should serve builder and reviewer:\n%s", b)
	}
	if strings.Contains(b, `id="other-ways" open`) {
		t.Fatalf("the other ways should be folded away by default:\n%s", b)
	}
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci"); !strings.Contains(b, `id="other-ways" open`) {
		t.Fatalf("a link to the CI way should open the other ways:\n%s", b)
	}
	// The planner on: the same routine serves it too, with nothing typed.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestions }); err != nil {
		t.Fatal(err)
	}
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(b, "builders, reviewers and the planner") {
		t.Fatalf("planner on: the routine should serve the planner too:\n%s", b)
	}
}

// #2489: with the improver on, the one routine's line names the improver
// too, as new launchers serve it; with it off, it isn't named.
func TestAgentsScreenRoutineImprover(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	for value, want := range map[string]bool{config.ImproverOff: false, config.ImproverOnceADay: true} {
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Improver = value }); err != nil {
			t.Fatal(err)
		}
		_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents")
		if got := strings.Contains(b, "It serves builders, reviewers and the improver"); got != want {
			t.Fatalf("improver %q: names the improver %v, want %v:\n%s", value, got, want, b)
		}
	}
}

// routineFake is a launcher kind that starts the routine, as the
// claudecode kind does: its Spec gives the form's fields.
type routineFake struct{ *launcher.Fake }

func (routineFake) Routine() bool { return true }

func (k routineFake) Spec() integration.Spec {
	return integration.Spec{Name: k.Name(), Title: "Test routine", Tagline: "Test routine in the cloud", Area: integration.AreaLauncher, Docs: "docs/launchers/webhook.md",
		Options: []integration.Option{{Key: "url", Label: "Fire URL", Kind: integration.OptionURL, Help: "Paste the trigger's address.",
			Validate: func(v string) error {
				if !strings.HasPrefix(v, "https://hooks.example.com/") {
					return errors.New("It starts with https://hooks.example.com/.")
				}
				return nil
			}}},
		Secrets: []integration.SecretSpec{{Key: "token", Label: "Token", Help: "The trigger's token, shown once."}},
		Steps: []integration.Step{
			{Title: "The connector", Status: integration.StatusConnector, Copy: integration.CopyConnectorAddress},
			{Title: "Make one routine", Copy: integration.CopyPrompt, CopyLabel: "Copy the prompt", Open: &integration.Link{Label: "Open the routines", URL: "https://example.com/routines"},
				Acts: []string{"Press New.", "Repository: pick {repo}. Without it the runs can't work."}},
			{Title: "Paste its Fire URL and token", Fills: []string{"url", "token"},
				Picks: []integration.PickKey{integration.PickRunsAs, integration.PickRoles, integration.PickTier}},
			{Title: "Save and test", Test: &integration.TestTexts{Testing: "Testing…", Connected: "Connected",
				Failed: "Test failed: the routine refused it", NoCallBack: "No call-back after 5 min: check the prompt"}},
		},
	}
}

// routineSite is a signed-in site (octo, an admin by default) whose server
// keeps launchers and has a routine kind.
func routineSite(t *testing.T) (*httptest.Server, *Server, *prHost, *http.Client, *fakeLaunchers, *launcher.Fake) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	fake := &launcher.Fake{KindName: "routine", Pasted: true}
	kinds := new(launcher.Registry)
	kinds.Register(routineFake{fake})
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = db, sealer, kinds
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return srv, app, h, c, db, fake
}

// postRoutine sends the routine form.
func postRoutine(t *testing.T, c *http.Client, site, bearer string, v url.Values) (int, string, string) {
	t.Helper()
	return postAgentsForm(t, c, site, "/r/acme/app/agents/routine", bearer, v)
}

// postAgentsForm sends a form of the Agents page to path.
func postAgentsForm(t *testing.T, c *http.Client, site, path, bearer string, v url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// #2990: a repository admin connects the routine on the Agents page by
// pasting its address and token: the launcher is added with the API's
// checks, runs as them, serves the roles of Your team, and is tested once.
// The token is never shown again.
func TestAgentsRoutineForm(t *testing.T) {
	t.Parallel()

	srv, app, _, c, db, fake := routineSite(t)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	const token = "tok-SECRET-2990"
	const fire = "https://hooks.example.com/routines/trig_1/fire"

	_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?agent=claude")
	has(t, page, `action="/r/acme/app/agents/routine"`, `<label for="routine-url">Fire URL</label>`,
		`<label for="routine-token">Token</label>`, `name="token" type="password"`, "Runs as octo.", ">Save and test</button>", `id="routine-tier"`, `<option value="standard" selected>`)
	if strings.Contains(page, "Ask an admin of this repository") {
		t.Error("an admin is told to ask an admin")
	}

	// A wrong address: refused with what to fix, nothing added, the
	// address kept and the token not.
	code, _, body := postRoutine(t, c, srv.URL, "", url.Values{"url": {"https://evil.example/x"}, "token": {token}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "This Fire URL can&#39;t be used. It starts with https://hooks.example.com/.") {
		t.Fatalf("wrong address: %d\n%s", code, body)
	}
	if !strings.Contains(body, `value="https://evil.example/x"`) || strings.Contains(body, token) {
		t.Error("after a refusal the address isn't kept, or the token is shown")
	}
	// No token, or a token with a line break.
	for _, tok := range []string{"", "tok\nSECRET"} {
		code, _, body = postRoutine(t, c, srv.URL, "", url.Values{"url": {fire}, "token": {tok}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Paste the Token again, on one line.") || strings.Contains(body, "SECRET") {
			t.Fatalf("token %q: %d\n%s", tok, code, body)
		}
	}
	// A key on the page address.
	if code, _, _ := postRoutine(t, c, srv.URL, sharedToken, url.Values{"url": {fire}, "token": {token}}); code != http.StatusForbidden {
		t.Fatalf("a key on the page address: %d", code)
	}
	if len(db.saved) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("refused saves added %d launchers, started %d", len(db.saved), len(fake.Calls()))
	}

	code, loc, body := postRoutine(t, c, srv.URL, "", url.Values{"url": {" " + fire + " "}, "token": {token + "\n"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/agents?open=connections&saved=tested" {
		t.Fatalf("save: %d %q\n%s", code, loc, body)
	}
	if len(db.saved) != 1 {
		t.Fatalf("%d launchers saved", len(db.saved))
	}
	var l launcher.Launcher
	for _, l = range db.saved {
	}
	if l.Kind != "routine" || l.URL != fire || launcher.TierOf(l) != "standard" || l.RunsAs != "octo" || l.CreatedBy != "octo" || l.Secret != "" || len(l.Sealed) == 0 ||
		strings.Join(roleNames(l), ",") != "builder,reviewer" {
		t.Fatalf("saved %+v", l)
	}
	if got, err := app.Launch.Sealer.Open(l.ID, l.Sealed); err != nil || got != token {
		t.Fatalf("sealed token opens to %q, %v", got, err)
	}
	ev := launcherEvents(app)
	if len(ev) != 1 || ev[0].Kind != events.LauncherAdded || ev[0].Agent != "octo" || strings.Contains(ev[0].Detail, token) {
		t.Fatalf("events %+v", ev)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Launcher.ID != l.ID || calls[0].Request.Reason != testReason || calls[0].Secret != token {
		t.Fatalf("calls %+v, want one test start", calls)
	}
	// Saving it again would start it twice.
	if code, _, body := postRoutine(t, c, srv.URL, "", url.Values{"url": {fire}, "token": {token}}); code != http.StatusConflict ||
		!strings.Contains(body, "already connected") || len(db.saved) != 1 {
		t.Fatalf("the same routine again: %d, %d launchers\n%s", code, len(db.saved), body)
	}
	_, page = get(t, c, srv.URL+onTeam(loc))
	has(t, page, statusTesting, savedTested)
	if strings.Contains(page, token) || strings.Contains(logs.String(), token) {
		t.Fatal("the token shows on the page or in the logs")
	}
}

// #2990: only repository admins connect the routine; a writer and a
// read-only person see the line and who to ask, and their Save is refused.
func TestAgentsRoutineFormAdminsOnly(t *testing.T) {
	t.Parallel()

	for _, perm := range []string{"write", "read"} {
		t.Run(perm, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, db, fake := routineSite(t)
			h.mu.Lock()
			h.octo = perm
			h.mu.Unlock()
			forgetPerms(app)
			_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?agent=claude")
			if perm == "write" {
				has(t, page, "Ask an admin of this repository to connect it.")
			}
			if strings.Contains(page, `action="/r/acme/app/agents/routine"`) {
				t.Errorf("%s access sees the form", perm)
			}
			code, _, body := postRoutine(t, c, srv.URL, "", url.Values{"url": {"https://hooks.example.com/routines/trig_1/fire"}, "token": {"tok-1"}})
			if code != http.StatusForbidden || strings.Contains(body, "tok-1") {
				t.Fatalf("%s access: %d\n%s", perm, code, body)
			}
			if len(db.saved) != 0 || len(fake.Calls()) != 0 {
				t.Fatalf("%s access added %d launchers", perm, len(db.saved))
			}
		})
	}
}

// Without sign-in on the server, nobody can say which account the routine
// runs as: the form doesn't show, and a Save is refused (fail closed).
func TestAgentsRoutineFormNeedsSignIn(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	app.Launch.Kinds.Register(routineFake{&launcher.Fake{KindName: "routine", Pasted: true}})
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	code, _, body := postRoutine(t, c, site, "", url.Values{"url": {"https://hooks.example.com/routines/trig_1/fire"}, "token": {"tok-1"}})
	if code != http.StatusForbidden || !strings.Contains(body, "needs sign-in with GitHub") {
		t.Fatalf("no sign-in: %d\n%s", code, body)
	}
	if len(db.saved) != 0 {
		t.Fatal("a launcher was added without sign-in")
	}
}

// The routine's form takes the task size too, and each "Saved." notice
// shows on the page its Save goes back to.
func TestAgentsRoutineFormTier(t *testing.T) {
	t.Parallel()

	srv, _, _, c, db, _ := routineSite(t)
	code, loc, body := postRoutine(t, c, srv.URL, "", url.Values{"url": {"https://hooks.example.com/routines/trig_2/fire"}, "token": {"tok-2"}, "tier": {"light"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/agents?open=connections&saved=tested" || len(db.saved) != 1 {
		t.Fatalf("save: %d %q\n%s", code, loc, body)
	}
	for _, l := range db.saved {
		if l.Tier != "light" {
			t.Fatalf("tier %q", l.Tier)
		}
	}
	for q, want := range map[string]string{"tested": savedTested, "untested": savedUntested} {
		_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?saved="+q)
		has(t, page, `id="saved"`, want)
	}
	if _, page := getTeam(t, c, srv.URL+"/r/acme/app/agents"); strings.Contains(page, `id="saved"`) {
		t.Error("Saved. shows without a Save")
	}
}

// A form without a tagline shows its title on its tile.
func TestRoutineFormTile(t *testing.T) {
	t.Parallel()
	if got := (&routineForm{Title: "Webhook"}).Tile(); got != "Webhook" {
		t.Errorf("tile %q", got)
	}
	if got := (&routineForm{Title: "Webhook", Tagline: "Your own server"}).Tile(); got != "Your own server" {
		t.Errorf("tile %q", got)
	}
}

// #1796: a step's acts are numbered lines of their own, with the page's
// repository in place of {repo}.
func TestAgentsRoutineStepActs(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?agent=claude")
	for _, want := range []string{`<ol class="acts"><li>Press New.</li><li>Repository: pick acme/app. Without it the runs can&#39;t work.</li></ol>`} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %q in:\n%s", want, b)
		}
	}
	if strings.Contains(b, "{repo}") {
		t.Error("the placeholder was left in the page")
	}
}
