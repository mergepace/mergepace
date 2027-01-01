package web

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/label"
)

func TestLauncherAddPastedSecret(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-123"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if v.ID == "" || v.Kind != "pasted" || v.Role != "builder" || v.Tier != "standard" || v.Host != "hooks.example.com" || v.SecretShownOnce != "" {
		t.Fatalf("got %+v", v)
	}
	for _, leak := range []string{"tok-123", "trig_SECRETPART", "secret_shown_once"} {
		if strings.Contains(body, leak) {
			t.Fatalf("answer contains %q:\n%s", leak, body)
		}
	}
	saved := db.saved[v.ID]
	if saved.URL != fakeURL || saved.Secret != "" {
		t.Fatalf("saved %+v", saved)
	}
	if plain, err := app.Launch.Sealer.Open(v.ID, saved.Sealed); err != nil || plain != "tok-123" {
		t.Fatalf("sealed secret opens to %q, %v", plain, err)
	}
	evs := launcherEvents(app)
	if len(evs) != 1 || evs[0].Kind != events.LauncherAdded || evs[0].Agent != launcherBy || evs[0].Launcher != v.ID ||
		!strings.Contains(evs[0].Detail, v.ID) || strings.Contains(evs[0].Detail, "trig_SECRETPART") || strings.Contains(evs[0].Detail, "tok-123") {
		t.Fatalf("events %+v", evs)
	}
}

func TestLauncherAddWithTier(t *testing.T) {
	t.Parallel()

	_, u, db := launcherServer(t)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"reviewer","tier":" Strong ","url":"`+fakeURL+`","secret":"tok-123"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if v.Tier != "strong" || db.saved[v.ID].Tier != "strong" {
		t.Fatalf("tier: view %q, saved %q", v.Tier, db.saved[v.ID].Tier)
	}
}

func TestLauncherAddMadeSecret(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"made","role":"reviewer","url":"`+fakeURL+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if len(v.SecretShownOnce) != 64 {
		t.Fatalf("made secret %q, want 64 hex characters", v.SecretShownOnce)
	}
	if plain, err := app.Launch.Sealer.Open(v.ID, db.saved[v.ID].Sealed); err != nil || plain != v.SecretShownOnce {
		t.Fatalf("sealed secret opens to %q, %v", plain, err)
	}
	// Shown once: never in the list.
	_, list := call(t, "GET", u+"?repo=acme/app", sharedToken, "")
	if strings.Contains(list, v.SecretShownOnce) || strings.Contains(list, "secret") {
		t.Fatalf("list shows the secret:\n%s", list)
	}
	// A made-secret kind refuses a pasted one; a pasted kind needs one.
	if code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"made","role":"builder","url":"`+fakeURL+`","secret":"x"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Leave") {
		t.Fatalf("made with a secret: %d %s", code, body)
	}
	if code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Paste") {
		t.Fatalf("pasted without one: %d %s", code, body)
	}
}

func TestLauncherAddRefusals(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	for name, c := range map[string]struct {
		body string
		code int
		want string
	}{
		"unknown kind":   {`{"repo":"acme/app","kind":"nope","role":"builder","url":"` + fakeURL + `","secret":"t"}`, 422, `one of: made, pasted, picky`},
		"bad URL":        {`{"repo":"acme/app","kind":"picky","role":"builder","url":"` + fakeURL + `","secret":"t"}`, 422, "Fire URL"},
		"bad role":       {`{"repo":"acme/app","kind":"pasted","role":"boss","url":"` + fakeURL + `","secret":"t"}`, 422, `the role must be`},
		"http URL":       {`{"repo":"acme/app","kind":"pasted","role":"builder","url":"http://example.com","secret":"t"}`, 422, "https://"},
		"bad tier":       {`{"repo":"acme/app","kind":"pasted","role":"builder","tier":"huge","url":"` + fakeURL + `","secret":"t"}`, 422, "the tier must be"},
		"bad repo":       {`{"repo":"acme","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"t"}`, 422, "owner/name"},
		"secret newline": {`{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"a\nb"}`, 422, "control character"},
		"unknown field":  {`{"repo":"acme/app","kind":"pasted","token":"t"}`, 400, `JSON with only`},
		"too big":        {`{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"` + strings.Repeat("a", 17<<10) + `"}`, 413, "16 KB"},
	} {
		code, body := call(t, "POST", u, sharedToken, c.body)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want %d with %q", name, code, body, c.code, c.want)
		}
	}
	if len(db.saved) != 0 || len(launcherEvents(app)) != 0 {
		t.Fatalf("saved %d, events %d after refusals", len(db.saved), len(launcherEvents(app)))
	}
}

func TestLauncherAddStartEvent(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	k := &hostKind{Fake: launcher.Fake{KindName: launcher.KindStartEvent}, files: map[string]bool{"mergepace.yml": true}}
	app.Launch.Kinds.Register(k)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"code_host_event","role":"builder","workflow":"mergepace.yml"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if v.Kind != launcher.KindStartEvent || v.Workflow != "mergepace.yml" || v.Host != "" || v.SecretShownOnce != "" {
		t.Fatalf("got %+v", v)
	}
	if strings.Contains(body, "secret") {
		t.Fatalf("the answer shows a secret:\n%s", body)
	}
	if saved := db.saved[v.ID]; saved.URL != "mergepace.yml" || len(saved.Sealed) == 0 {
		t.Fatalf("saved %+v", saved)
	}
	if len(k.checked) != 1 || k.checked[0] != "acme/app mergepace.yml" {
		t.Fatalf("checked %q", k.checked)
	}
	// "url" works too.
	if code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"code_host_event","role":"reviewer","url":"mergepace.yml"}`); code != http.StatusCreated {
		t.Fatalf("with url: %d %s", code, body)
	}

	before := len(db.saved)
	for name, c := range map[string]struct{ body, want string }{
		"missing file":       {`{"repo":"acme/app","kind":"code_host_event","role":"builder","workflow":"other.yml"}`, "default branch"},
		"a secret":           {`{"repo":"acme/app","kind":"code_host_event","role":"builder","workflow":"mergepace.yml","secret":"x"}`, `Leave \"secret\" out`},
		"workflow and url":   {`{"repo":"acme/app","kind":"code_host_event","role":"builder","workflow":"mergepace.yml","url":"mergepace.yml"}`, "leave \\\"url\\\" out"},
		"workflow elsewhere": {`{"repo":"acme/app","kind":"made","role":"builder","workflow":"mergepace.yml"}`, "only for the start event"},
		"a folder":           {`{"repo":"acme/app","kind":"code_host_event","role":"builder","workflow":".github/workflows/mergepace.yml"}`, "workflow file"},
	} {
		code, body := call(t, "POST", u, sharedToken, c.body)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want 422 with %q", name, code, body, c.want)
		}
	}
	if len(db.saved) != before {
		t.Fatalf("refused launchers were saved")
	}
}

// The answer to an add may carry the secret Mergepace made: no cache keeps
// it, whatever the kind.
func TestLauncherAddNoStore(t *testing.T) {
	t.Parallel()

	_, u, _ := launcherServer(t)
	for _, body := range []string{
		`{"repo":"acme/app","kind":"made","role":"builder","url":"` + fakeURL + `"}`,
		`{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"tok"}`,
	} {
		req, _ := http.NewRequest("POST", u, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+sharedToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d, Cache-Control %q", body, resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
	}
}

// Adding never replaces a launcher: an ID already used gets a new one, once.
func TestLauncherAddIDClash(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	add := `{"repo":"acme/app","kind":"made","role":"builder","url":"` + fakeURL + `"}`
	db.clashes = 1
	code, body := call(t, "POST", u, sharedToken, add)
	if code != http.StatusCreated {
		t.Fatalf("one clash: %d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if len(db.tried) != 2 || db.tried[1] != v.ID || db.tried[0] == v.ID {
		t.Fatalf("tried %v, added %s", db.tried, v.ID)
	}
	// Sealed under the ID it was saved with.
	if plain, err := app.Launch.Sealer.Open(v.ID, db.saved[v.ID].Sealed); err != nil || plain != v.SecretShownOnce {
		t.Fatalf("sealed secret opens to %q, %v", plain, err)
	}
	// Two clashes in a row: nothing is saved, try again.
	db.clashes, db.tried = 2, nil
	if code, body := call(t, "POST", u, sharedToken, add); code != http.StatusInternalServerError || !strings.Contains(body, "Try again") {
		t.Fatalf("two clashes: %d %s", code, body)
	}
	if len(db.tried) != 2 || len(db.saved) != 1 {
		t.Fatalf("tried %v, saved %d", db.tried, len(db.saved))
	}
	if evs := launcherEvents(app); len(evs) != 1 {
		t.Fatalf("events %+v, want one launcher_added", evs)
	}
}

// A repository has at most maxRepoLaunchers launchers, so each can be
// found to pause, remove or test.
func TestLauncherAddCap(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	for i := range maxRepoLaunchers {
		id := fmt.Sprintf("l-%03d", i)
		db.saved[id] = sealedLauncher(t, app, id, "acme/app")
	}
	add := `{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"t"}`
	if code, body := call(t, "POST", u, sharedToken, add); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Remove one") {
		t.Fatalf("101st: %d %s", code, body)
	}
	if len(db.saved) != maxRepoLaunchers {
		t.Fatalf("saved %d", len(db.saved))
	}
	// Another repository still can.
	if code, body := call(t, "POST", u, sharedToken, strings.Replace(add, "acme/app", "acme/other", 1)); code != http.StatusCreated {
		t.Fatalf("another repository: %d %s", code, body)
	}
}

// Two adds at once at maxRepoLaunchers-1: the API's count says there is
// room for both, but the store's insert checks the count again, and the
// one that loses gets the same plain answer.
func TestLauncherAddCapRace(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	for i := range maxRepoLaunchers - 1 {
		id := fmt.Sprintf("l-%03d", i)
		db.saved[id] = sealedLauncher(t, app, id, "acme/app")
	}
	db.beforeAdd = func() {
		db.beforeAdd = nil
		db.mu.Lock()
		db.saved["l-other"] = sealedLauncher(t, app, "l-other", "acme/app")
		db.mu.Unlock()
	}
	add := `{"repo":"acme/app","kind":"pasted","role":"builder","url":"` + fakeURL + `","secret":"t"}`
	if code, body := call(t, "POST", u, sharedToken, add); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Remove one") || !strings.Contains(body, "acme/app already has 100 launchers") {
		t.Fatalf("lost the race: %d %s", code, body)
	}
	if len(db.saved) != maxRepoLaunchers {
		t.Fatalf("saved %d, want %d", len(db.saved), maxRepoLaunchers)
	}
}

// #796: a new launcher keeps the account ID of the login it runs as, read
// from GitHub, so a renamed login keeps it. A login GitHub doesn't know is
// refused, and so is the add while GitHub can't be read (fail closed).
func TestLauncherAddKeepsRunsAsAccount(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/collaborators/octo/permission":
			w.Write([]byte(`{"permission":"write","user":{"id":7}}`))
		case "/repos/acme/app/collaborators/down/permission":
			http.Error(w, "oops", http.StatusBadGateway)
		case "/repos/acme/app/collaborators/outsider/permission":
			w.Write([]byte(`{"permission":"none","user":{"id":0}}`))
		case "/users/outsider":
			w.Write([]byte(`{"login":"outsider","id":9}`))
		case "/users/flaky":
			http.Error(w, "oops", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	add := func(runsAs string) (int, string) {
		return call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-123","runs_as":"`+runsAs+`"}`)
	}

	code, body := add("octo")
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if got := db.saved[v.ID]; got.RunsAs != "octo" || got.RunsAsID != 7 {
		t.Fatalf("saved runs_as %q, account %d; want octo, 7", got.RunsAs, got.RunsAsID)
	}
	if strings.Contains(body, `"7"`) || strings.Contains(body, "runs_as_id") {
		t.Fatalf("answer shows the account ID:\n%s", body)
	}
	// No such account: said so. An account without access, or one
	// GitHub can't say about, gets the general message.
	if code, body := add("ghost"); code != http.StatusUnprocessableEntity || !strings.Contains(body, `GitHub has no account called \"ghost\"`) || !strings.Contains(body, "Check runs_as") {
		t.Fatalf("unknown login: %d %s", code, body)
	}
	for _, login := range []string{"outsider", "flaky"} {
		if code, body := add(login); code != http.StatusUnprocessableEntity || !strings.Contains(body, "as an account that can open acme/app") || strings.Contains(body, "no account called") {
			t.Fatalf("%s: %d %s", login, code, body)
		}
	}
	if code, body := add("down"); code != http.StatusServiceUnavailable || !strings.Contains(body, "try again") {
		t.Fatalf("GitHub down: %d %s", code, body)
	}
	if len(db.saved) != 1 {
		t.Fatalf("saved %d launchers, want 1", len(db.saved))
	}
}

// On a hosted server a new launcher's secret is sealed with its
// organization's own key (#983); when that key can't be read, nothing is
// added rather than sealed with another key.
func TestLauncherAddSealsWithTheOrgKey(t *testing.T) {
	t.Parallel()
	app, u, db := launcherServer(t)
	keys := &memOrgKeys{}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"Acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-123"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	saved := db.saved[v.ID]
	if len(saved.Sealed) == 0 || saved.Sealed[0] != 2 || len(keys.byOrg) != 1 || keys.byOrg["acme"] == "" {
		t.Fatalf("not sealed with acme's key: %x, keys %v", saved.Sealed[:1], keys.byOrg)
	}
	if plain, err := app.Launch.Sealer.OpenContext(context.Background(), v.ID, saved.Sealed); err != nil || plain != "tok-123" {
		t.Fatalf("sealed secret opens to %q, %v", plain, err)
	}

	// A copy that can't read the keys: nothing added, try again later.
	other, otherU, otherDB := launcherServer(t)
	other.Launch.Sealer.UseOrgKeys(&memOrgKeys{fail: true}, true)
	code, body = call(t, "POST", otherU, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-456"}`)
	if code != http.StatusServiceUnavailable || strings.Contains(body, "tok-456") || len(otherDB.saved) != 0 {
		t.Fatalf("without the organization's key: %d %s, %d saved", code, body, len(otherDB.saved))
	}

	// A copy with another MERGEPACE_TOKEN_KEY than acme's key was made
	// with: nothing added, and the answer names the key rather than the
	// database (trying again doesn't help).
	moved, movedU, movedDB := launcherServer(t)
	sealer, err := secret.NewSealer("another launchers test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	sealer.UseOrgKeys(keys, true)
	moved.Launch.Sealer = sealer
	code, body = call(t, "POST", movedU, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-789"}`)
	if code != http.StatusInternalServerError || !strings.Contains(body, "MERGEPACE_TOKEN_KEY") || strings.Contains(body, "DATABASE_URL") ||
		strings.Contains(body, "tok-789") || len(movedDB.saved) != 0 {
		t.Fatalf("with another server key: %d %s, %d saved", code, body, len(movedDB.saved))
	}
}

// A new launcher at an organization or a shared one is sealed with its
// organization's key, as a repository's is, never with the server key; one
// at a level that names no organization is refused and nothing is saved,
// and the refusal never carries the secret (#3596).
func TestAddNewLauncherAtALevelSealsWithTheOrgKey(t *testing.T) {
	t.Parallel()
	app, _, db := launcherServer(t)
	keys := &memOrgKeys{}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	ctx := context.Background()
	for _, l := range []launcher.Launcher{
		{ID: "l-org", Repo: "Acme", Level: launcher.LevelOrg, LevelKey: "github.com:1", Host: "github.com", Role: launcher.RoleBuilder},
		{ID: "l-shared", Repo: "acme", Level: launcher.LevelShared, LevelKey: "github.com:1", Host: "github.com", Role: launcher.RoleBuilder},
		{ID: "l-repo", Repo: "acme/app", Role: launcher.RoleBuilder},
	} {
		if err := app.addNewLauncher(ctx, &l, "lvl-s3cret"); err != nil {
			t.Fatalf("%s: %v", l.ID, err)
		}
		saved, ok := db.saved[l.ID]
		if !ok || len(saved.Sealed) < 1+secret.KeyIDSize || saved.Sealed[0] != 2 ||
			hex.EncodeToString(saved.Sealed[1:1+secret.KeyIDSize]) != keys.byOrg["acme"] {
			t.Fatalf("%s isn't sealed with acme's key: %x, keys %v", l.ID, saved.Sealed, keys.byOrg)
		}
		if plain, err := app.Launch.Sealer.OpenContext(ctx, l.ID, saved.Sealed); err != nil || plain != "lvl-s3cret" {
			t.Fatalf("%s opens to %q, %v", l.ID, plain, err)
		}
	}
	if len(keys.byOrg) != 1 {
		t.Fatalf("keys made: %v, want acme's only", keys.byOrg)
	}
	// At a level, with no organization's login: refused, nothing saved.
	for _, repo := range []string{"", "  ", "acme/app"} {
		l := launcher.Launcher{ID: "l-bad", Repo: repo, Level: launcher.LevelOrg, LevelKey: "github.com:1", Host: "github.com", Role: launcher.RoleBuilder}
		err := app.addNewLauncher(ctx, &l, "lvl-s3cret")
		if err == nil || strings.Contains(err.Error(), "lvl-s3cret") {
			t.Fatalf("repo %q: %v", repo, err)
		}
		if _, ok := db.saved["l-bad"]; ok || len(l.Sealed) != 0 {
			t.Fatalf("repo %q: saved or sealed without its organization", repo)
		}
	}
	if len(keys.byOrg) != 1 {
		t.Fatalf("keys made after the refusals: %v", keys.byOrg)
	}
}

// While the organization's data is being deleted, nothing is added, and
// the answer says so rather than blaming the database (#2610).
func TestLauncherAddWhileOrgDeleting(t *testing.T) {
	t.Parallel()
	app, u, db := launcherServer(t)
	app.Launch.Sealer.UseOrgKeys(&memOrgKeys{deleting: true}, true)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-123"}`)
	if code != http.StatusConflict || !strings.Contains(body, launchersDeleting) || strings.Contains(body, "database") ||
		strings.Contains(body, "tok-123") || len(db.saved) != 0 {
		t.Fatalf("while acme's data is being deleted: %d %s, %d saved", code, body, len(db.saved))
	}
}

// labelAccessHost is a label kind's Host for the add API: it hands out no
// task, and says whether Mergepace may add labels (can) or can't tell
// (err).
type labelAccessHost struct {
	can bool
	err error
}

func (labelAccessHost) Assign(context.Context, string, string) (label.Assigned, bool, error) {
	return label.Assigned{}, false, nil
}
func (labelAccessHost) Release(string)                                      {}
func (labelAccessHost) AddLabel(context.Context, string, int, string) error { return nil }
func (h labelAccessHost) CanLabel(context.Context, string) (bool, error)    { return h.can, h.err }

// A label launcher (an agent that starts on one) is added with its label in "url", as a builder
// whatever roles are left out, with no secret asked for or shown; without
// Issues: write it isn't added, and the answer says what to turn on.
func TestLauncherAddIssueLabel(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	app.Launch.Kinds.Register(&label.Kind{Host: labelAccessHost{can: true}})
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"issue_label","url":"my-agent"}`)
	if code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	var v launcherView
	decodeJSON(t, body, &v)
	if v.Kind != launcher.KindIssueLabel || v.Role != "builder" || v.SecretShownOnce != "" || strings.Contains(body, "secret") {
		t.Fatalf("got %+v\n%s", v, body)
	}
	if saved := db.saved[v.ID]; saved.URL != "my-agent" || len(saved.Sealed) == 0 || saved.Role != launcher.RoleBuilder || len(saved.Roles) > 1 {
		t.Fatalf("saved %+v", saved)
	}

	before := len(db.saved)
	for name, c := range map[string]struct {
		host labelAccessHost
		body string
		want string
	}{
		"a secret":          {labelAccessHost{can: true}, `{"repo":"acme/app","kind":"issue_label","url":"my-agent","secret":"x"}`, `Leave \"secret\" out`},
		"a reviewer":        {labelAccessHost{can: true}, `{"repo":"acme/app","kind":"issue_label","url":"my-agent","roles":["builder","reviewer"]}`, "never reviews"},
		"a bad label":       {labelAccessHost{can: true}, `{"repo":"acme/app","kind":"issue_label","url":"a,b"}`, "no commas"},
		"no Issues: write":  {labelAccessHost{}, `{"repo":"acme/app","kind":"issue_label","url":"my-agent"}`, "turn on Issues: write"},
		"can't tell access": {labelAccessHost{err: errors.New("down")}, `{"repo":"acme/app","kind":"issue_label","url":"my-agent"}`, "Try again in a minute"},
	} {
		app, u, db := launcherServer(t)
		app.Launch.Kinds.Register(&label.Kind{Host: c.host})
		code, body := call(t, "POST", u, sharedToken, c.body)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) || strings.Contains(body, "down") {
			t.Errorf("%s: %d %s, want 422 with %q", name, code, body, c.want)
		}
		if len(db.saved) != 0 {
			t.Errorf("%s: saved %d", name, len(db.saved))
		}
	}
	if len(db.saved) != before {
		t.Fatalf("refused launchers were saved")
	}
}
