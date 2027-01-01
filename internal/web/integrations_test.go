package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeConnections is an in-memory ConnectionStore.
type fakeConnections struct {
	mu   sync.Mutex
	rows map[string]store.Connection // by ID
	err  error
	// secretRace makes the next SetConnectionSecret find the secrets
	// changed meanwhile.
	secretRace bool
	// useRace marks the connection in use just before the next
	// DeleteConnection, as a call that worked between the handler's read
	// and its delete would.
	useRace bool
}

func (f *fakeConnections) find(level, levelID, integ string) (store.Connection, bool) {
	for _, c := range f.rows {
		if c.Level == level && c.LevelID == levelID && c.Integration == integ {
			return c, true
		}
	}
	return store.Connection{}, false
}

func (f *fakeConnections) LevelConnection(_ context.Context, level, levelID, integ string) (store.Connection, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return store.Connection{}, false, f.err
	}
	c, ok := f.find(level, levelID, integ)
	return c, ok, nil
}

func (f *fakeConnections) LevelConnections(_ context.Context, level, levelID string) ([]store.Connection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Connection
	for _, c := range f.rows {
		if c.Level == level && c.LevelID == levelID {
			out = append(out, c)
		}
	}
	return out, f.err
}

func (f *fakeConnections) AddConnection(_ context.Context, c store.Connection) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.find(c.Level, c.LevelID, c.Integration); ok {
		return store.ErrConnectionTaken
	}
	if f.rows == nil {
		f.rows = map[string]store.Connection{}
	}
	f.rows[c.ID] = c
	return nil
}

func (f *fakeConnections) UpdateConnection(_ context.Context, c store.Connection) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, ok := f.rows[c.ID]
	if !ok || old.InUse() != c.InUse() {
		return false, nil
	}
	old.Options, old.Scope, old.Audience, old.ChangedBy, old.Changed = c.Options, c.Scope, c.Audience, c.ChangedBy, c.Changed
	old.MayServe = c.MayServe
	f.rows[c.ID] = old
	return true, nil
}

func (f *fakeConnections) SetConnectionSecret(_ context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, _ string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, ok := f.rows[id]
	if f.secretRace {
		f.secretRace = false
		return false, nil
	}
	if !ok || !bytes.Equal(old.SealedSecret, before) {
		return false, nil
	}
	old.SealedSecret, old.SecretsSet = sealed, set
	f.rows[id] = old
	return true, nil
}

func (f *fakeConnections) DeleteConnection(_ context.Context, level, levelID, integ string, onlyUnused bool) (store.Connection, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.find(level, levelID, integ)
	if ok && f.useRace {
		f.useRace = false
		used := time.Now()
		c.FirstUsed = &used
		f.rows[c.ID] = c
	}
	if ok && onlyUnused && c.InUse() {
		return store.Connection{}, false, store.ErrConnectionInUse
	}
	if ok {
		delete(f.rows, c.ID)
	}
	return c, ok, nil
}

func (f *fakeConnections) only(t *testing.T) store.Connection {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.rows) != 1 {
		t.Fatalf("%d connections kept, want 1", len(f.rows))
	}
	for _, c := range f.rows {
		return c
	}
	return store.Connection{}
}

// fakeTracker is a Connectable with every kind of field: a pasted token
// and a signing secret Mergepace makes.
type fakeTracker struct {
	mu   sync.Mutex
	got  []integration.Connection
	fail bool // Test fails, repeating the token
	// client and url, when set, are what Test calls: GET url+path.
	client *integration.Client
	url    string
	path   string
}

func (*fakeTracker) Name() string { return "tracker" }

func (*fakeTracker) Spec() integration.Spec {
	return integration.Spec{Name: "tracker", Title: "Tracker", Area: integration.AreaTaskSource, Docs: "docs/tracker.md",
		Options: []integration.Option{
			{Key: "team", Label: "Team", Kind: integration.OptionText, Help: "The team's key."},
			{Key: "state", Label: "State", Kind: integration.OptionChoice, Choices: []string{"open", "all"}, Default: "open"},
		},
		Scope: []integration.Option{{Key: "projects", Label: "Projects", Kind: integration.OptionList}},
		// /projects/<key>/... reaches that project; anything else isn't
		// known.
		Reaches: func(r integration.Request) (integration.Reach, bool) {
			_, rest, ok := strings.Cut(r.URL, "/projects/")
			if !ok {
				return integration.Reach{}, false
			}
			key, _, _ := strings.Cut(rest, "/")
			return integration.Reach{Key: "projects", Entry: key}, true
		},
		Secrets: []integration.SecretSpec{
			{Key: "token", Label: "Token", Help: "From your settings."},
			{Key: "signing", Label: "Signing secret", Made: true},
		}}
}

func (f *fakeTracker) Test(ctx context.Context, c integration.Connection) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, c)
	if f.fail {
		return "", errors.New("the tracker refused the token " + c.Secrets["token"])
	}
	if f.client != nil {
		if _, err := f.client.Do(ctx, integration.Request{URL: f.url + f.path}); err != nil {
			return "", err
		}
	}
	return "Read 12 tasks from team " + c.Options["team"] + ".", nil
}

// integrationSite is a signed-in site (octo, admin of acme/app) with the
// fake tracker, an in-memory store and a sealer; logs go to the buffer.
func integrationSite(t *testing.T) (call func(method, path, body string) (int, string), app *Server, db *fakeConnections, tracker *fakeTracker, h *prHost, logs *bytes.Buffer) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	db, tracker, logs = &fakeConnections{}, &fakeTracker{}, &bytes.Buffer{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, tracker)
	app.Connections = db
	sealer, err := secret.NewSealer("integrations test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	call = func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/repos/acme/app/integrations"+path, strings.NewReader(body))
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	return call, app, db, tracker, h, logs
}

func integrationEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) { // newest first
		if strings.HasPrefix(e.Kind, "integration_") {
			out = append([]events.Event{e}, out...)
		}
	}
	return out
}

// An admin connects the repository, sets its token, tests it, makes a new
// signing secret, and removes it: options checked against the Spec, secrets
// sealed and never answered, logged or recorded (but a made one, once).
func TestIntegrationsAPI(t *testing.T) {
	t.Parallel()
	call, app, db, tracker, _, logs := integrationSite(t)

	if code, body := call("PUT", "/tracker", `{"options":{"teem":"ABC"}}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, `Tracker has no option named \"teem\"`) {
		t.Fatalf("an unknown option: %d %s", code, body)
	}
	if code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"},"scope":{"projects":"WEB\nMOB"}}`); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	} else {
		var v connectionView
		decodeJSON(t, body, &v)
		if !v.Connected || v.Options["state"] != "open" || v.Scope["projects"] != "WEB\nMOB" || v.Audience != "admins" || v.AddedBy != "octo" {
			t.Errorf("added: %+v", v)
		}
		if len(v.Made["signing"]) != 64 || !strings.Contains(v.Note, "won't show them again") {
			t.Errorf("the made secret isn't shown once: %+v", v)
		}
		if strings.Contains(body, `"token"`) && !strings.Contains(body, `"key": "token"`) {
			t.Errorf("a token value in the answer: %s", body)
		}
	}
	made := func() string {
		c := db.only(t)
		plain, err := app.Launch.Sealer.Open(c.ID, c.SealedSecret)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		_ = json.Unmarshal([]byte(plain), &m)
		return m["signing"]
	}
	signing := made()
	if c := db.only(t); c.AddedByID != 1 {
		t.Errorf("added by account %d, want octo's (1): deleting that account must find it", c.AddedByID)
	}
	if c := db.only(t); c.Level != "repo" || c.LevelID != "acme/app" || c.Options["team"] != "ABC" || c.SecretsSet["signing"].By != "octo" {
		t.Errorf("kept: %+v", c)
	}
	// Changed: no secret made again.
	if code, body := call("PUT", "/tracker", `{"options":{"team":"XYZ","state":"all"}}`); code != http.StatusOK || strings.Contains(body, `"made"`) || strings.Contains(body, signing) {
		t.Fatalf("change: %d %s", code, body)
	}
	if made() != signing {
		t.Error("changing the options changed the secret")
	}
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusOK || !strings.Contains(body, "Set Token first, then test.") {
		t.Fatalf("test without the token: %d %s", code, body)
	}

	const token = "tok-very-secret-123"
	if code, body := call("PUT", "/tracker/secret", `{"secrets":{"token":"`+token+`"}}`); code != http.StatusOK || strings.Contains(body, token) || strings.Contains(body, signing) ||
		!strings.Contains(body, "Saved by octo, ") {
		t.Fatalf("set the token: %d %s", code, body)
	}
	if made() != signing {
		t.Error("setting the token lost the signing secret")
	}
	c := db.only(t)
	if bytes.Contains(c.SealedSecret, []byte(token)) {
		t.Error("the token is kept in plain")
	}
	if code, body := call("GET", "", ``); code != http.StatusOK || strings.Contains(body, token) || strings.Contains(body, signing) ||
		!strings.Contains(body, `"set": true`) || !strings.Contains(body, `"title": "Tracker"`) {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusOK || !strings.Contains(body, `"ok": true`) || !strings.Contains(body, "Read 12 tasks from team XYZ.") {
		t.Fatalf("test: %d %s", code, body)
	}
	if got := tracker.got[len(tracker.got)-1]; got.Secrets["token"] != token || got.Secrets["signing"] != signing || got.Scope["projects"] != "" {
		t.Errorf("the test got the wrong connection")
	}
	tracker.mu.Lock()
	tracker.fail = true
	tracker.mu.Unlock()
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusOK || !strings.Contains(body, `"ok": false`) || strings.Contains(body, token) || !strings.Contains(body, "[secret hidden]") {
		t.Fatalf("a failing test repeating the token: %d %s", code, body)
	}

	// Mergepace's own secret is made, not pasted; a pasted one is checked.
	for body, want := range map[string]string{
		`{"secrets":{"signing":"mine"}}`: `send \"make\": [\"signing\"]`,
		`{"make":["token"]}`:             "Mergepace makes only the secrets marked so",
		`{"secrets":{"pin":"1"}}`:        "Tracker keeps no secret by that name. Its secrets are: token, signing (made by Mergepace).",
		`{"secrets":{"token":" "}}`:      "Token: it is empty",
		`{"secrets":{"token":"a\nb"}}`:   "Token: it holds a line break",
		`{}`:                             `Send the secrets to set in \"secrets\"`,
	} {
		if code, got := call("PUT", "/tracker/secret", body); code != http.StatusUnprocessableEntity || !strings.Contains(got, want) {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
	if code, body := call("PUT", "/tracker/secret", `{"make":["signing"]}`); code != http.StatusOK || strings.Contains(body, token) || strings.Contains(body, signing) || !strings.Contains(body, `"made"`) {
		t.Fatalf("make a new signing secret: %d %s", code, body)
	}
	if again := made(); again == signing || len(again) != 64 {
		t.Error("no new signing secret")
	}

	if code, body := call("DELETE", "/tracker/secret", ``); code != http.StatusOK || strings.Contains(body, `"set": true`) {
		t.Fatalf("remove the secrets: %d %s", code, body)
	}
	if c := db.only(t); c.SealedSecret != nil || len(c.SecretsSet) != 0 || c.Options["team"] != "XYZ" {
		t.Errorf("after removing the secrets: %+v", c)
	}
	// Without its made secret, Test asks to save; saving makes it again
	// (shown once) and keeps the options.
	if code, _ := call("PUT", "/tracker/secret", `{"secrets":{"token":"`+token+`"}}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusOK || !strings.Contains(body, "Mergepace hasn't made Signing secret yet: save Tracker so it makes one, then test.") {
		t.Fatalf("test without the made secret: %d %s", code, body)
	}
	if code, body := call("PUT", "/tracker", `{"options":{"team":"XYZ","state":"all"}}`); code != http.StatusOK || !strings.Contains(body, `"made"`) || strings.Contains(body, token) {
		t.Fatalf("save without the made secret: %d %s", code, body)
	} else {
		var v connectionView
		decodeJSON(t, body, &v)
		if signing = made(); v.Made["signing"] != signing || len(signing) != 64 {
			t.Errorf("the made secret isn't made again and shown once: %+v", v)
		}
	}
	if code, body := call("PUT", "/tracker", `{"options":{"team":"XYZ","state":"all"}}`); code != http.StatusOK || strings.Contains(body, `"made"`) || made() != signing {
		t.Fatalf("saving again made it again: %d %s", code, body)
	}
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusOK || !strings.Contains(body, `"ok": false`) || !strings.Contains(body, "[secret hidden]") {
		t.Fatalf("test after saving: %d %s", code, body)
	}
	if got := tracker.got[len(tracker.got)-1]; got.Secrets["token"] != token || got.Secrets["signing"] != signing {
		t.Errorf("the test after saving got the wrong secrets")
	}
	if code, body := call("DELETE", "/tracker", ``); code != http.StatusOK || strings.Contains(body, `"connected": true`) {
		t.Fatalf("remove: %d %s", code, body)
	}
	if len(db.rows) != 0 {
		t.Error("removing the integration kept its row and secrets")
	}
	if code, _ := call("DELETE", "/tracker", ``); code != http.StatusNotFound {
		t.Errorf("removing again: %d", code)
	}
	if code, _ := call("POST", "/tracker/test", ``); code != http.StatusNotFound {
		t.Errorf("testing a removed one: %d", code)
	}

	var kinds []string
	for _, e := range integrationEvents(app) {
		kinds = append(kinds, e.Kind+" "+e.Agent+" "+e.Detail)
		if strings.Contains(e.Detail, token) || strings.Contains(e.Detail, signing) {
			t.Errorf("a secret in the event log: %+v", e)
		}
	}
	want := []string{
		"integration_added octo Tracker: added; may serve no repository",
		"integration_changed octo Tracker: options and scope changed",
		"integration_secret_set octo Tracker: token set",
		"integration_tested octo Tracker: test worked",
		"integration_tested octo Tracker: test failed",
		"integration_secret_set octo Tracker: signing set",
		"integration_secret_removed octo Tracker: secrets revoked",
		"integration_secret_set octo Tracker: token set",
		"integration_changed octo Tracker: options and scope changed",
		"integration_secret_set octo Tracker: signing made",
		"integration_changed octo Tracker: options and scope changed",
		"integration_tested octo Tracker: test failed",
		"integration_removed octo Tracker: removed, with its secrets",
	}
	if strings.Join(kinds, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(kinds, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), signing) {
		t.Errorf("a secret in the logs:\n%s", logs)
	}
}

// Saving when the secrets changed meanwhile (another tab) keeps the
// options and says so, rather than "it changed" as if nothing was saved.
func TestIntegrationsSaveMakeRace(t *testing.T) {
	t.Parallel()
	call, _, db, _, _, _ := integrationSite(t)
	if code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"}}`); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	if code, body := call("DELETE", "/tracker/secret", ``); code != http.StatusOK {
		t.Fatalf("remove the secrets: %d %s", code, body)
	}
	db.mu.Lock()
	db.secretRace = true
	db.mu.Unlock()
	code, body := call("PUT", "/tracker", `{"options":{"team":"XYZ"}}`)
	if code != http.StatusConflict || !strings.Contains(body, "Saved the options, but the secrets changed meanwhile") || strings.Contains(body, `"made"`) {
		t.Fatalf("save while the secrets changed: %d %s", code, body)
	}
	if c := db.only(t); c.Options["team"] != "XYZ" || c.SealedSecret != nil {
		t.Errorf("after the race: %+v", c)
	}
}

// Only an admin of the repository, signed in on the pages, may change its
// integrations: keys, other sites, people with less access and a failed
// access check are refused; so are an unknown integration, a wider
// audience, and a server without its store.
func TestIntegrationsAPIRefusals(t *testing.T) {
	t.Parallel()
	call, app, db, _, h, _ := integrationSite(t)
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock() }
	if code, body := call("PUT", "/nothing", `{}`); code != http.StatusNotFound || !strings.Contains(body, "There's no integration named nothing. This server has: tracker.") {
		t.Errorf("an unknown integration: %d %s", code, body)
	}
	if code, body := call("PUT", "/tracker", `{"audience":"everyone"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, `send \"audience\" as \"admins\"`) {
		t.Errorf("a wider audience: %d %s", code, body)
	}
	if code, body := call("PUT", "/tracker", `{"options":{},"extra":1}`); code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d %s", code, body)
	}
	if code, body := call("PUT", "/tracker/secret", `{"secrets":{"token":"x"}}`); code != http.StatusNotFound || !strings.Contains(body, "isn't connected to Tracker. Add it first") {
		t.Errorf("a secret before adding: %d %s", code, body)
	}
	set(func() { h.octo = "write" })
	if code, body := call("PUT", "/tracker", `{}`); code != http.StatusForbidden || !strings.Contains(body, "Only the admins of acme/app") {
		t.Errorf("write access: %d %s", code, body)
	}
	if code, _ := call("DELETE", "/tracker", ``); code != http.StatusForbidden {
		t.Errorf("write access removes: %d", code)
	}
	if code, _ := call("GET", "", ``); code != http.StatusForbidden {
		t.Errorf("write access lists: %d", code)
	}
	set(func() { h.octo = "outage" })
	if code, _ := call("PUT", "/tracker", `{}`); code != http.StatusServiceUnavailable {
		t.Errorf("the access check failing: %d", code)
	}
	set(func() { h.octo = "" })
	if len(db.rows) != 0 {
		t.Fatal("a refused call saved something")
	}

	srvURL := app.Auth.PublicURL()
	for _, c := range []struct {
		name   string
		header map[string]string
	}{
		{"an access key", map[string]string{"Authorization": "Bearer tok", "Origin": srvURL}},
		{"another site", map[string]string{"Origin": "https://evil.example"}},
	} {
		req, _ := http.NewRequest("PUT", srvURL+"/api/v1/repos/acme/app/integrations/tracker", strings.NewReader(`{}`))
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: %d", c.name, resp.StatusCode)
		}
	}
	if len(db.rows) != 0 {
		t.Fatal("a refused call saved something")
	}

	app.Connections = nil // and the launcher store keeps none
	if code, body := call("PUT", "/tracker", `{}`); code != http.StatusServiceUnavailable || !strings.Contains(body, "Set DATABASE_URL") {
		t.Errorf("no store: %d %s", code, body)
	}
	app.Connections = db
	app.Launch.Sealer = nil
	if code, body := call("PUT", "/tracker", `{}`); code != http.StatusServiceUnavailable || !strings.Contains(body, "MERGEPACE_TOKEN_KEY") {
		t.Errorf("no sealer: %d %s", code, body)
	}
}

// A signed-in admin's session is needed for the calls that send an access
// key: one with a key and a session cookie is still refused.
func TestIntegrationsAPIKeyWithSession(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, &fakeTracker{})
	db := &fakeConnections{}
	app.Connections = db
	app.Launch.Sealer, _ = secret.NewSealer("integrations test key: at least thirty-two characters")
	req, _ := http.NewRequest("PUT", srv.URL+"/api/v1/repos/acme/app/integrations/tracker", strings.NewReader(`{}`))
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "access keys, the server-wide access key and the connector can't") || len(db.rows) != 0 {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}

// Without sign-in with GitHub nobody adds, changes or tests an
// integration on screen; revoking its secret and removing it still work
// (docs/design/access, "Password mode").
func TestIntegrationsWithoutSignIn(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, &fakeTracker{})
	db := &fakeConnections{}
	app.Connections = db
	app.Launch.Sealer, _ = secret.NewSealer("integrations test key: at least thirty-two characters")
	now := time.Now()
	if err := db.AddConnection(context.Background(), store.Connection{ID: "c-1", Level: "repo", LevelID: "acme/app", Integration: "tracker",
		Audience: "admins", At: now, Changed: now, SealedSecret: app.Launch.Sealer.Seal("c-1", `{"token":"t"}`)}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/repos/acme/app/integrations"+path, strings.NewReader(body))
		req.Header.Set("Origin", srv.URL)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/tracker", `{}`},
		{"PUT", "/tracker/secret", `{"secrets":{"token":"x"}}`},
		{"POST", "/tracker/test", ``},
	} {
		if code, body := call(c.method, c.path, c.body); code != http.StatusForbidden || !strings.Contains(body, "Sign-in with GitHub is off on this server") {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	if code, body := call("DELETE", "/tracker/secret", ``); code != http.StatusOK || db.only(t).SealedSecret != nil {
		t.Errorf("revoke the secret: %d %s", code, body)
	}
	if code, body := call("DELETE", "/tracker", ``); code != http.StatusOK {
		t.Errorf("remove: %d %s", code, body)
	}
	if len(db.rows) != 0 {
		t.Error("not removed")
	}
}

// The shared fields part renders any Spec's options, scope and secrets
// from the registry: saved values, never a secret, only its state.
func TestIntegrationFieldsPart(t *testing.T) {
	t.Parallel()
	tmpl := template.Must(template.New("x").Funcs(template.FuncMap{"localTimes": func(text string) string { return text }}).ParseFS(templateFS, "templates/integration_fields.html"))
	app := &Server{}
	spec := (&fakeTracker{}).Spec()
	now := time.Date(2026, 11, 16, 14, 2, 0, 0, time.UTC)
	sealer, _ := secret.NewSealer("integrations test key: at least thirty-two characters")
	c := &store.Connection{ID: "c-1", Options: map[string]string{"team": "ABC", "state": "all"}, Scope: map[string]string{"projects": "WEB\nMOB"},
		SealedSecret: sealer.Seal("c-1", `{"token":"tok-hidden"}`), SecretsSet: map[string]store.SecretSet{"token": {At: now, By: "alex"}}}
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, "integration-fields", app.integrationFields(spec, c)); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	for _, want := range []string{
		`<legend>Tracker</legend>`,
		`name="option:team" value="ABC"`,
		`<option selected>all</option>`,
		`<legend>Can reach</legend>`,
		`name="scope:projects" rows="3"`, ">WEB\nMOB</textarea>",
		`type="password" id="integration-tracker-secret-token" name="secret:token"`,
		`placeholder="Paste a new one to replace it"`,
		`Saved by alex, Mon Nov 16, 14:02 UTC. From your settings.`,
		`<strong>Signing secret</strong>: Not set. Mergepace makes it when you save.`,
		`The team&#39;s key.`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q in\n%s", want, page)
		}
	}
	if strings.Contains(page, "tok-hidden") || strings.Contains(page, "How to set up") {
		t.Errorf("a secret, or a docs link with no docs address:\n%s", page)
	}
	// Not connected yet: the defaults.
	b.Reset()
	if err := tmpl.ExecuteTemplate(&b, "integration-fields", app.integrationFields(spec, nil)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `<option selected>open</option>`) || strings.Contains(b.String(), "placeholder=") {
		t.Errorf("defaults:\n%s", b.String())
	}
}

// On a hosted server a repository's connection secrets are sealed with its
// organization's own key (#983), and keep opening after a change.
func TestIntegrationsHostedOrgKey(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	keys := &memOrgKeys{}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	if code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"}}`); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	const token = "tok-very-secret-123"
	if code, body := call("PUT", "/tracker/secret", `{"secrets":{"token":"`+token+`"}}`); code != http.StatusOK {
		t.Fatalf("set the token: %d %s", code, body)
	}
	c := db.only(t)
	if c.SealedSecret[0] != 2 || keys.byOrg["acme"] == "" {
		t.Fatalf("not sealed with acme's key: %x, keys %v", c.SealedSecret[:1], keys.byOrg)
	}
	plain, err := app.Launch.Sealer.OpenContext(context.Background(), c.ID, c.SealedSecret)
	if err != nil || !strings.Contains(plain, token) || !strings.Contains(plain, `"signing"`) {
		t.Fatalf("opens to %v (%d bytes)", err, len(plain))
	}
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusOK || !strings.Contains(body, `"ok": true`) {
		t.Fatalf("test: %d %s", code, body)
	}
}

// When the organization's key can't be read, nothing is sealed with
// another key, and setting one secret never drops the others it couldn't
// open: the answer says to try again.
func TestIntegrationsOrgKeyUnreadable(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	down := &memOrgKeys{fail: true}
	app.Launch.Sealer.UseOrgKeys(down, true)
	if code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"}}`); code != http.StatusServiceUnavailable || !strings.Contains(body, integrationsNoDBNow) {
		t.Fatalf("add without the key: %d %s", code, body)
	}
	db.mu.Lock()
	n := len(db.rows)
	db.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections added without the key", n)
	}
	// A connection sealed with acme's key while it could be read.
	sealer, _ := secret.NewSealer("integrations test key: at least thirty-two characters")
	sealer.UseOrgKeys(&memOrgKeys{}, true)
	sealed, err := sealer.SealOrg(context.Background(), "acme", "c-1", `{"signing":"kept-signing","token":"kept-token"}`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	db.mu.Lock()
	db.rows = map[string]store.Connection{"c-1": {ID: "c-1", Level: "repo", LevelID: "acme/app", Integration: "tracker", Repo: "acme/app",
		Options: map[string]string{"team": "ABC"}, SealedSecret: sealed, SecretsSet: map[string]store.SecretSet{"signing": {At: now, By: "octo"}, "token": {At: now, By: "octo"}},
		Audience: store.ConnectionAudienceAdmins, AddedBy: "octo", At: now, ChangedBy: "octo", Changed: now}}
	db.mu.Unlock()
	if code, body := call("PUT", "/tracker/secret", `{"secrets":{"token":"tok-new"}}`); code != http.StatusServiceUnavailable || strings.Contains(body, "tok-new") {
		t.Fatalf("set a secret without the key: %d %s", code, body)
	}
	if !bytes.Equal(db.only(t).SealedSecret, sealed) {
		t.Error("the kept secrets were replaced")
	}
	if code, body := call("POST", "/tracker/test", ``); code != http.StatusServiceUnavailable || strings.Contains(body, "kept-token") {
		t.Fatalf("test without the key: %d %s", code, body)
	}
}

// While the organization's data is being deleted, nothing is saved, and
// the answer says so rather than blaming the database (#2610).
func TestIntegrationsOrgDeleting(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	app.Launch.Sealer.UseOrgKeys(&memOrgKeys{deleting: true}, true)
	code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"}}`)
	if code != http.StatusConflict || !strings.Contains(body, integrationsDeleting) || strings.Contains(body, "database") {
		t.Fatalf("add while acme's data is being deleted: %d %s", code, body)
	}
	db.mu.Lock()
	n := len(db.rows)
	db.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections added", n)
	}
}

// When the organization's key was made with another MERGEPACE_TOKEN_KEY,
// nothing is sealed, and the answer names that key rather than the
// database (trying again doesn't help).
func TestIntegrationsOrgKeyOtherServerKey(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	keys := &memOrgKeys{}
	before, err := secret.NewSealer("another integrations test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	before.UseOrgKeys(keys, true)
	if _, err := before.SealOrg(context.Background(), "acme", "c-0", "x"); err != nil { // acme's key, on the other server key
		t.Fatal(err)
	}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"}}`)
	if code != http.StatusInternalServerError || body == "" || !strings.Contains(body, "MERGEPACE_TOKEN_KEY") || strings.Contains(body, "DATABASE_URL") {
		t.Fatalf("add with another server key: %d %s", code, body)
	}
	db.mu.Lock()
	n := len(db.rows)
	db.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections added", n)
	}
}

// Saving a connection whose made secret was removed, while its
// organization's key can't be read, answers "try again in a minute" and
// saves nothing, rather than saving without the secret (#2597).
func TestIntegrationsSaveOrgKeyUnreadable(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	app.Launch.Sealer.UseOrgKeys(&memOrgKeys{fail: true}, true)
	sealer, _ := secret.NewSealer("integrations test key: at least thirty-two characters")
	sealer.UseOrgKeys(&memOrgKeys{}, true)
	sealed, err := sealer.SealOrg(context.Background(), "acme", "c-1", `{"token":"kept-token"}`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	before := store.Connection{ID: "c-1", Level: "repo", LevelID: "acme/app", Integration: "tracker", Repo: "acme/app",
		Options: map[string]string{"team": "ABC"}, SealedSecret: sealed, SecretsSet: map[string]store.SecretSet{"token": {At: now, By: "octo"}},
		Audience: store.ConnectionAudienceAdmins, AddedBy: "octo", At: now, ChangedBy: "octo", Changed: now}
	db.mu.Lock()
	db.rows = map[string]store.Connection{"c-1": before}
	db.mu.Unlock()
	code, body := call("PUT", "/tracker", `{"options":{"team":"XYZ"}}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, integrationsNoDBNow) || strings.Contains(body, `"made"`) || strings.Contains(body, "kept-token") {
		t.Fatalf("save without the key: %d %s", code, body)
	}
	c := db.only(t)
	if c.Options["team"] != "ABC" || !bytes.Equal(c.SealedSecret, sealed) || len(c.SecretsSet) != 1 || c.ChangedBy != "octo" {
		t.Errorf("saved without the key: %+v", c)
	}
}

// Saving a connection whose saved secrets can't be opened at all (sealed
// with another key) saves the options and makes nothing: the person sets
// the secrets again first.
func TestIntegrationsSaveSecretsCantOpen(t *testing.T) {
	t.Parallel()
	call, _, db, _, _, _ := integrationSite(t)
	other, _ := secret.NewSealer("another integrations test key: at least thirty-two characters")
	sealed := other.Seal("c-1", `{"token":"kept-token"}`)
	now := time.Now().UTC()
	db.mu.Lock()
	db.rows = map[string]store.Connection{"c-1": {ID: "c-1", Level: "repo", LevelID: "acme/app", Integration: "tracker", Repo: "acme/app",
		Options: map[string]string{"team": "ABC"}, SealedSecret: sealed, SecretsSet: map[string]store.SecretSet{"token": {At: now, By: "octo"}},
		Audience: store.ConnectionAudienceAdmins, AddedBy: "octo", At: now, ChangedBy: "octo", Changed: now}}
	db.mu.Unlock()
	code, body := call("PUT", "/tracker", `{"options":{"team":"XYZ"}}`)
	if code != http.StatusOK || strings.Contains(body, `"made"`) {
		t.Fatalf("save with secrets that can't be opened: %d %s", code, body)
	}
	if c := db.only(t); c.Options["team"] != "XYZ" || !bytes.Equal(c.SealedSecret, sealed) {
		t.Errorf("after saving: %+v", c)
	}
}

// Someone allowed only to connect (a role without access.ChangeConnection)
// never removes a connection that comes into use between the handler's
// read and its delete: the delete itself checks, and the answer says who
// can remove it and what to do instead (#4223). Someone who may change a
// connection in use still removes it.
func TestDeleteIntegrationInUseMeanwhile(t *testing.T) {
	t.Parallel()
	_, app, db, tracker, _, _ := integrationSite(t)
	now := time.Now()
	add := func() {
		t.Helper()
		if err := db.AddConnection(context.Background(), store.Connection{ID: "c-1", Level: "repo", LevelID: "acme/app", Integration: "tracker",
			Audience: "admins", At: now, Changed: now}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(role access.Role) (int, string) {
		t.Helper()
		db.mu.Lock()
		db.useRace = true
		db.mu.Unlock()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("DELETE", "/api/v1/repos/acme/app/integrations/tracker", nil)
		app.deleteIntegration(w, r, integrationCall{repo: "acme/app", levelID: "acme/app", db: db, role: role, spec: tracker.Spec()})
		return w.Code, w.Body.String()
	}
	add()
	code, body := remove(access.None)
	if code != http.StatusForbidden || !strings.Contains(body, "Tracker is in use, so only someone with admin access to acme/app on GitHub can change it or remove it. Ask one of them, or revoke its secret") {
		t.Errorf("connect-only, in use meanwhile: %d %s", code, body)
	}
	if c := db.only(t); !c.InUse() {
		t.Errorf("kept: %+v", c)
	}
	db.mu.Lock()
	db.rows = nil
	db.mu.Unlock()
	add()
	if code, body := remove(access.Admin); code != http.StatusOK {
		t.Errorf("admin, in use meanwhile: %d %s", code, body)
	}
	if len(db.rows) != 0 {
		t.Error("admin: not removed")
	}
}

// #574: Team's "Error tool" card loads behind the page's frame from saved
// data; Connect makes the connection and shows the signing secret once, in
// an answer that is never kept (so never compressed); Test says it is
// ready; Remove deletes it, and the secret with it; a press without
// script makes nothing; someone who can't connect sees no button.
func TestErrorToolCard(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	db := &fakeConnections{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, apperrors.Webhook{})
	app.Connections = db
	sealer, err := secret.NewSealer("error tool test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.Log = slog.New(slog.DiscardHandler)
	app.Config.AppErrors.Orgs = []string{"acme"}
	leadsTo(t, c, srv.URL, "/r/acme/app/error-tool", "/r/acme/app/tasks?open=errors")
	wantIn(t, "Errors from your app", getPanel(t, c, srv.URL, "errors"), `hx-get="/r/acme/app/error-tool"`, "Error tool", "Reading…")
	code, card := getHX(t, c, srv.URL+"/r/acme/app/error-tool")
	wantIn(t, "card", card, "Connect")
	_ = code
	press := func(action string, hx bool) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/error-tool", strings.NewReader("action="+action))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		if hx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	if resp, _ := press("connect", false); resp.StatusCode != http.StatusBadRequest || len(db.rows) != 0 {
		t.Fatalf("a press without script made %d rows (status %d)", len(db.rows), resp.StatusCode)
	}
	resp, b := press("connect", true)
	if !isPartialAnswer(resp, b, `<section class="card" id="error-tool"`) || len(db.rows) != 1 {
		t.Fatalf("connect: %d, %d rows\n%s", resp.StatusCode, len(db.rows), b)
	}
	wantIn(t, "connect", b, "only this once", `id="error-tool-secret"`, "/api/v1/errors/error-webhook/acme/app", "No errors counted yet")
	resp, b = press("test", true)
	if !isPartialAnswer(resp, b, `<section class="card" id="error-tool"`) || !strings.Contains(b, "Ready") || strings.Contains(b, `id="error-tool-secret"`) {
		t.Fatalf("test: %d\n%s", resp.StatusCode, b)
	}
	if _, card = getHX(t, c, srv.URL+"/r/acme/app/error-tool"); strings.Contains(card, `id="error-tool-secret"`) || !strings.Contains(card, "shown once") {
		t.Fatalf("the secret came back:\n%s", card)
	}
	resp, b = press("remove", true)
	if !isPartialAnswer(resp, b, `<section class="card" id="error-tool"`) || len(db.rows) != 0 || !strings.Contains(b, "disconnected") {
		t.Fatalf("remove: %d, %d rows\n%s", resp.StatusCode, len(db.rows), b)
	}
}

// Where the server doesn't offer errors, a tool connected before still shows
// on Work, to be seen and removed; nothing can be connected or chosen there.
func TestErrorToolShowsWhereNotOffered(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	db := &fakeConnections{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, apperrors.Webhook{})
	app.Connections = db
	app.Launch.Sealer, _ = secret.NewSealer("error tool test key: at least thirty-two characters")
	app.Log = slog.New(slog.DiscardHandler)
	const at = "/r/acme/app"
	press := func(action string) string {
		t.Helper()
		_, _, b := panelHX(t, c, srv.URL, http.MethodPost, at+"/error-tool", url.Values{"action": {action}})
		return b
	}
	row := func() bool {
		t.Helper()
		_, work := get(t, c, srv.URL+at+"/tasks")
		return strings.Contains(work, `id="feature-errors"`)
	}
	if row() {
		t.Fatal("Work shows Errors from your app with nothing connected and nothing offered")
	}
	if b := press("connect"); len(db.rows) != 0 || !strings.Contains(b, "Nothing was changed") {
		t.Fatalf("a tool was connected where none is offered (%d rows)\n%s", len(db.rows), b)
	}
	settleBackground(t, app) // the page's own reads end before the server changes
	app.Config.AppErrors.Orgs = []string{"acme"}
	if press("connect"); len(db.rows) != 1 {
		t.Fatalf("connect made %d rows", len(db.rows))
	}
	settleBackground(t, app) // the page's own reads end before the server changes
	app.Config.AppErrors.Orgs = nil
	if !row() {
		t.Error("Work hides a tool that is connected")
	}
	panel := getPanel(t, c, srv.URL, "errors")
	wantIn(t, "panel", panel, "A tool is still connected", `hx-get="/r/acme/app/error-tool"`)
	if strings.Contains(panel, `name="app_errors.act"`) || strings.Contains(panel, "feature-z_sees") {
		t.Errorf("the panel offers a choice this server doesn't:\n%s", panel)
	}
	if code, _, _ := panelHX(t, c, srv.URL, http.MethodPost, at+"/panel/errors", url.Values{"app_errors.act": {"fix"}}); code != http.StatusNotFound {
		t.Errorf("saving a choice there answered %d, want 404", code)
	}
	_, card := getHX(t, c, srv.URL+at+"/error-tool")
	if !strings.Contains(card, `value="remove"`) || strings.Contains(card, `value="connect"`) || strings.Contains(card, `value="test"`) {
		t.Errorf("the card must offer Remove alone:\n%s", card)
	}
	if b := press("remove"); len(db.rows) != 0 || strings.Contains(b, `value="connect"`) {
		t.Errorf("remove left %d rows, or offers Connect:\n%s", len(db.rows), b)
	}
	if row() {
		t.Error("Work still shows it once it is removed")
	}
}

// workspaceIntegrationsSite is orgsAPISite with a connection store, a key,
// Confluence and a tracker to connect, and acme/app private and
// acme/site public.
func workspaceIntegrationsSite(t *testing.T) (call func(method, path, body string, prep ...func(*http.Request) *http.Request) (int, map[string]any), db *fakeConnections, app *Server, h *http.ServeMux) {
	t.Helper()
	app, _, _, _, _, signedIn := orgsAPISite(t)
	h = http.NewServeMux()
	app.levelsRoutes(h)
	app.integrationRoutes(h)
	db = &fakeConnections{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, &fakeTracker{})
	integration.RegisterConnectableIn(app.Connectables, &sources.Confluence{})
	app.Connections = db
	sealer, err := secret.NewSealer("integrations test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.RepoPublic = func(_ context.Context, repo string) (bool, error) { return repo == "acme/site", nil }
	call = func(method, path, body string, prep ...func(*http.Request) *http.Request) (int, map[string]any) {
		t.Helper()
		code, out, _ := levelsCall(t, h, method, "/api/v1/workspaces/fabrikam/integrations"+path, body, append([]func(*http.Request) *http.Request{signedIn}, prep...)...)
		return code, out
	}
	return call, db, app, h
}

// A workspace admin connects Confluence once for the workspace, at its
// settings' level ID: address, account email, spaces, the repositories it
// serves (its own, private) and the token, sealed and never answered;
// then changes and removes it. Only integrations a workspace connects are
// offered.
func TestWorkspaceIntegrationsAPI(t *testing.T) {
	t.Parallel()
	call, db, _, _ := workspaceIntegrationsSite(t)
	code, out := call("GET", "", "")
	list, _ := out["integrations"].([]any)
	if code != http.StatusOK || out["workspace"] != "fabrikam" || len(list) != 1 || list[0].(map[string]any)["integration"] != "confluence" {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out := call("PUT", "/tracker", `{}`); code != http.StatusNotFound {
		t.Errorf("a tracker for a workspace: %d %v", code, out)
	}
	add := `{"options":{"url":"https://acme.atlassian.net/wiki","email":"bot@example.com"},"scope":{"spaces":"ENG"},"may_serve":["acme/app"]}`
	if code, out := call("PUT", "/confluence", add); code != http.StatusCreated || out["connected"] != true {
		t.Fatalf("add: %d %v", code, out)
	}
	saved, ok := db.find("org", apiOrg.ID, "confluence")
	if !ok || saved.Options["email"] != "bot@example.com" || saved.Scope["spaces"] != "ENG" || strings.Join(saved.MayServe, ",") != "acme/app" || saved.Repo != "" {
		t.Fatalf("saved: %+v %v", saved, ok)
	}
	fake := "confluence-fake-value-1234"
	code, out = call("PUT", "/confluence/secret", `{"secrets":{"token":"`+fake+`"}}`)
	if code != http.StatusOK {
		t.Fatalf("token: %d %v", code, out)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), fake) {
		t.Errorf("the token is answered: %s", b)
	}
	saved, _ = db.find("org", apiOrg.ID, "confluence")
	if saved.SealedSecret == nil || bytes.Contains(saved.SealedSecret, []byte(fake)) {
		t.Errorf("the token isn't sealed: %q", saved.SealedSecret)
	}
	for _, tc := range []struct {
		serve string
		code  int
		want  string
	}{
		{`["beta/app"]`, http.StatusUnprocessableEntity, "isn't in this workspace"},
		{`["acme/site"]`, http.StatusUnprocessableEntity, "is public"},
	} {
		code, out := call("PUT", "/confluence", `{"options":{"url":"https://acme.atlassian.net/wiki"},"scope":{"spaces":"ENG"},"may_serve":`+tc.serve+`}`)
		if code != tc.code || !strings.Contains(str(out["error"]), tc.want) {
			t.Errorf("may serve %s: %d %v, want %q", tc.serve, code, out, tc.want)
		}
	}
	if code, out := call("PUT", "/confluence", `{"options":{"url":"https://acme.atlassian.net/wiki"},"scope":{"spaces":"ENG\nOPS"},"may_serve":["acme/app","acme/api"]}`); code != http.StatusOK {
		t.Fatalf("change: %d %v", code, out)
	}
	saved, _ = db.find("org", apiOrg.ID, "confluence")
	if saved.Scope["spaces"] != "ENG\nOPS" || len(saved.MayServe) != 2 || saved.SealedSecret == nil {
		t.Errorf("changed: %+v", saved)
	}
	if code, out := call("DELETE", "/confluence", ""); code != http.StatusOK {
		t.Fatalf("remove: %d %v", code, out)
	}
	if _, ok := db.find("org", apiOrg.ID, "confluence"); ok {
		t.Error("removed, but still saved")
	}
}

// Only an admin of the workspace, signed in on the pages, may: an access
// key, a person signed out and a member who may only write are refused,
// and nothing is saved.
func TestWorkspaceIntegrationsAPIRefusals(t *testing.T) {
	t.Parallel()
	call, db, app, h := workspaceIntegrationsSite(t)
	// octo may write to acme/app, and is a member of acme, not an admin:
	// set before the first call.
	gh := httptest.NewTLSServer(githubtest.Routes{
		"/orgs/acme/memberships/octo":                   acmeMember,
		"/repos/acme/app/collaborators/octo/permission": `{"permission":"write","user":{"login":"octo","id":1}}`,
		"/repos/acme/app/installation":                  `{"id":7,"account":{"login":"acme","id":50}}`,
	})
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	add := `{"options":{"url":"https://acme.atlassian.net/wiki"},"scope":{"spaces":"ENG"}}`
	if code, out := call("PUT", "/confluence", add, bearer("shared-token")); code != http.StatusForbidden || !strings.Contains(str(out["error"]), "access keys") {
		t.Errorf("an access key: %d %v", code, out)
	}
	signedOut := httptest.NewRecorder()
	h.ServeHTTP(signedOut, httptest.NewRequest("PUT", "/api/v1/workspaces/fabrikam/integrations/confluence", strings.NewReader(add)))
	if signedOut.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d %s", signedOut.Code, signedOut.Body)
	}
	if code, out := call("PUT", "/confluence", add); code != http.StatusForbidden || !strings.Contains(str(out["error"]), "Only the admins of workspace FABRIKAM") {
		t.Errorf("a member: %d %v", code, out)
	}
	if len(db.rows) != 0 {
		t.Errorf("saved by a refused call: %+v", db.rows)
	}
}

// ServingConnections finds the saved connections at level to integ that
// serve repo (docconnect.Serving).
func (f *fakeConnections) ServingConnections(_ context.Context, level, integ, repo string) ([]store.Connection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Connection
	for _, c := range f.rows {
		if c.Level == level && c.Integration == integ && c.Serves(repo) {
			out = append(out, c)
		}
	}
	return out, f.err
}

// Confluence reads only through a workspace's connection, so connecting
// it for one repository is refused, and says where to do it instead; the
// repository's list leaves it out. Nothing is saved.
func TestRepoIntegrationsRefuseWorkspaceOnly(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	integration.RegisterConnectableIn(app.Connectables, &sources.Confluence{})
	for _, path := range []string{"/confluence", "/confluence/secret", "/confluence/test"} {
		method := map[bool]string{true: "PUT", false: "POST"}[!strings.HasSuffix(path, "/test")]
		code, body := call(method, path, `{"options":{"url":"https://acme.atlassian.net/wiki"},"scope":{"spaces":"ENG"},"secrets":{"token":"x"}}`)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Knowledge › Documents") {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if code, body := call("GET", "", ""); code != http.StatusOK || strings.Contains(body, "confluence") || !strings.Contains(body, "tracker") {
		t.Errorf("the list: %d %s", code, body)
	}
	if len(db.rows) != 0 {
		t.Errorf("saved %d rows", len(db.rows))
	}
}

// twoWays is a Connectable with two ways to connect, each its own pasted
// secret: saving one replaces the other, after asking.
type twoWays struct{}

func (twoWays) Name() string { return "twoways" }

func (twoWays) Spec() integration.Spec {
	return integration.Spec{Name: "twoways", Title: "Two ways", Area: integration.AreaTaskSource, Docs: "docs/twoways.md",
		Secrets: []integration.SecretSpec{
			{Key: "button", Label: "Button", Way: "button"},
			{Key: "key", Label: "Key", Way: "key"},
		}}
}

func (twoWays) Test(context.Context, integration.Connection) (string, error) { return "ok", nil }

// A connection made one way is told from one made the other way, and saving
// the other way changes nothing until the person says yes.
func TestIntegrationsSecretWaysAskBeforeReplacing(t *testing.T) {
	t.Parallel()
	call, app, db, _, _, _ := integrationSite(t)
	integration.RegisterConnectableIn(app.Connectables, twoWays{})
	secrets := func() map[string]string {
		c := db.only(t)
		plain, err := app.Launch.Sealer.Open(c.ID, c.SealedSecret)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		_ = json.Unmarshal([]byte(plain), &m)
		return m
	}
	if code, body := call("PUT", "/twoways", `{}`); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	if code, body := call("PUT", "/twoways/secret", `{"secrets":{"key":"KEYSECRET-1234"}}`); code != http.StatusOK || !strings.Contains(body, `"way": "key"`) {
		t.Fatalf("the first way: %d %s", code, body)
	}
	// Another secret of the same way is no clash.
	if code, body := call("PUT", "/twoways/secret", `{"secrets":{"key":"KEYSECRET-5678"}}`); code != http.StatusOK {
		t.Fatalf("the same way again: %d %s", code, body)
	}
	// The other way asks first, and changes nothing.
	code, body := call("PUT", "/twoways/secret", `{"secrets":{"button":"BUTTON-1234"}}`)
	if code != http.StatusConflict || !strings.Contains(body, `replace\": true`) || strings.Contains(body, "KEYSECRET") || strings.Contains(body, "BUTTON-1234") {
		t.Fatalf("the other way wasn't asked about: %d %s", code, body)
	}
	if m := secrets(); m["key"] != "KEYSECRET-5678" || m["button"] != "" {
		t.Errorf("asking changed the secrets: %d kept", len(m))
	}
	// Yes replaces it: the key is gone and the connection is the other way.
	code, body = call("PUT", "/twoways/secret", `{"secrets":{"button":"BUTTON-1234"},"replace":true}`)
	if code != http.StatusOK || !strings.Contains(body, `"way": "button"`) {
		t.Fatalf("replace: %d %s", code, body)
	}
	if m := secrets(); m["button"] != "BUTTON-1234" || m["key"] != "" {
		t.Errorf("after replacing, kept %d secrets, want only the button's", len(m))
	}
}

// "Connect with Google" on a connection made with a key can't ask first
// (the way back is a redirect), so it is refused and the key is kept.
func TestDocsSignInRefusedOverKey(t *testing.T) {
	t.Parallel()
	app, _, _, _, _, signedIn := orgsAPISite(t)
	db := &fakeConnections{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, &sources.GoogleDocs{})
	app.Connections = db
	sealer, err := secret.NewSealer("integrations test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	h := http.NewServeMux()
	app.levelsRoutes(h)
	app.integrationRoutes(h)
	if code, out, _ := levelsCall(t, h, "PUT", "/api/v1/workspaces/fabrikam/integrations/googledocs", `{}`, signedIn); code != http.StatusCreated {
		t.Fatalf("add: %d %v", code, out)
	}
	if code, out, _ := levelsCall(t, h, "PUT", "/api/v1/workspaces/fabrikam/integrations/googledocs/secret", `{"secrets":{"service_account":"{\"a\":\"b\"}"}}`, signedIn); code != http.StatusOK {
		t.Fatalf("key: %d %v", code, out)
	}
	req := signedIn(httptest.NewRequest(http.MethodGet, "/auth/docs/googledocs", nil))
	got := docsSignInSave(app, req.Context(), req, docsignin.Picked{Source: "googledocs", Workspace: "fabrikam",
		Entries: []string{"abcdefghijklmnopqrstuvwxyz"}, Tokens: integration.SignedInTokens{Access: "ACCESS"}, Account: "a@example.com"})
	if got != docsignin.Failed {
		t.Errorf("sign-in over a key: %v, want failed", got)
	}
	c, _ := db.find("org", apiOrg.ID, "googledocs")
	if _, ok := c.SecretsSet["service_account"]; !ok || len(c.SecretsSet) != 1 || c.Scope["documents"] != "" {
		t.Errorf("the key connection changed: %+v", c.SecretsSet)
	}
}
