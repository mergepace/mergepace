package web

import (
	"context"
	"encoding/json"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// apiLevels is a settings store for the settings API's tests: acme
// (owner ID 50) with project "Mobile app" holding acme/app (repository ID
// 9). Every save is checked against the version it was read at, as
// store.DB.Save does.
type apiLevels struct {
	mu      sync.Mutex
	counter int64
	byKey   map[string]*store.StoredLevel // by kind + "|" + key
	saves   []fakeSave
	// history is each setting's history at each level, newest first, by
	// kind + "|" + key + "|" + setting.
	history map[string][]store.HistoryEntry
	// saveErr, when set, is what Save answers instead of saving.
	saveErr error
	// noHistory, when set, fails its test on any History read.
	noHistory *testing.T
}

const apiProjectID = "0190a1b2-0000-7000-8000-00000000000a"

var (
	apiOrg     = levels.Ref{Kind: levels.Org, ID: "github.com:50", Name: "acme"}
	apiProject = levels.Ref{Kind: levels.Group, ID: apiProjectID, Name: "Mobile app"}
	apiRepo    = levels.Ref{Kind: levels.Repo, ID: "github.com:9", Name: "acme/app"}
	// apiChangedAt is when every stored setting was last changed.
	apiChangedAt = time.Date(2026, 11, 19, 14, 2, 0, 0, time.UTC)
)

func newAPILevels() *apiLevels {
	return &apiLevels{counter: 1, byKey: map[string]*store.StoredLevel{}, history: map[string][]store.HistoryEntry{}}
}

// level is a copy of the level ref points to (empty when nothing is
// saved there).
func (f *apiLevels) level(ref levels.Ref) *store.StoredLevel {
	out := &store.StoredLevel{Level: levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}
	if l := f.byKey[string(ref.Kind)+"|"+ref.ID]; l != nil {
		maps.Copy(out.Level.Settings, l.Level.Settings)
		maps.Copy(out.Versions, l.Versions)
	}
	return out
}

// put stores e for s at ref, as a save made elsewhere does.
func (f *apiLevels) put(ref levels.Ref, s levels.Setting, e levels.Entry) {
	if ref.Kind == levels.Group {
		panic("a project holds no settings (#327): put the value on the repository's workspace entry (putWorkspace)")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.level(ref)
	l.Level.Settings[s] = e
	l.Versions[s]++
	f.byKey[string(ref.Kind)+"|"+ref.ID] = l
	f.counter++
}

// putWorkspace stores value and lock as the value the workspace set on
// acme/app for s (Entry.Workspace), copied from project Mobile app as
// migration 0216 did, keeping the repository's own value: where a
// project's values were before projects became groups (#327).
func (f *apiLevels) putWorkspace(s levels.Setting, value any, lock levels.Lock) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.level(apiRepo)
	e := l.Level.Settings[s]
	from := apiProject
	e.Workspace = &levels.FromWorkspace{SetBy: levels.SetByWorkspace, Value: value, Lock: lock, CopiedFrom: &from}
	l.Level.Settings[s] = e
	l.Versions[s]++
	f.byKey[string(apiRepo.Kind)+"|"+apiRepo.ID] = l
	f.counter++
}

func (f *apiLevels) ReadChain(_ context.Context, r store.Repository) (store.StoredChain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.OwnerID != "50" || r.RepoID != "9" {
		return store.StoredChain{}, store.ErrProjectNotFound
	}
	return store.StoredChain{Org: f.level(apiOrg), Project: apiProjectRow(), Repo: f.level(apiRepo), SettingsVersion: f.counter}, nil
}

func (f *apiLevels) ReadOrgChain(_ context.Context, host, ownerID, login string) (store.StoredChain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if host != "github.com" || ownerID != "50" {
		return store.StoredChain{}, store.ErrProjectNotFound
	}
	return store.StoredChain{Org: f.level(apiOrg), SettingsVersion: f.counter}, nil
}

func (f *apiLevels) ReadProjectChain(_ context.Context, id string) (store.StoredChain, store.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.EqualFold(id, apiProjectID) {
		return store.StoredChain{}, store.Project{}, store.ErrProjectNotFound
	}
	p := apiProjectRow()
	return store.StoredChain{Org: f.level(apiOrg), Project: p, SettingsVersion: f.counter}, *p, nil
}

// apiProjectRow is project "Mobile app" of acme: it holds no settings.
func apiProjectRow() *store.Project {
	return &store.Project{ID: apiProjectID, Host: "github.com", OwnerID: "50", Name: "Mobile app"}
}

func (f *apiLevels) SettingsVersion(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counter, nil
}

func (f *apiLevels) Save(_ context.Context, ref levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return 0, f.saveErr
	}
	if ref.Kind == levels.Group {
		// As store.DB.Save: a project holds no settings (#327).
		return 0, store.ErrProjectNoSettings
	}
	l := f.level(ref)
	for _, c := range changes {
		if l.Versions[c.Setting] != c.Version {
			return 0, &store.ConflictError{Setting: c.Setting, Level: ref, ChangedAt: apiChangedAt}
		}
	}
	for _, c := range changes {
		e := l.Level.Settings[c.Setting]
		hk := string(ref.Kind) + "|" + ref.ID + "|" + string(c.Setting)
		f.history[hk] = append([]store.HistoryEntry{{Version: l.Versions[c.Setting] + 1, ValueBefore: e.Value, LockBefore: e.Lock, By: who, Summary: c.Summary}}, f.history[hk]...)
		switch c.Op {
		case store.SetValue:
			e.Value = c.Value
		case store.UseParent:
			e.Value = nil
		case store.SetLock:
			e.Lock = c.Lock
			if c.Value != nil {
				e.Value = c.Value
			}
		}
		if e.IsSet() || (e.Lock != "" && e.Lock != levels.Open) || e.Workspace != nil {
			l.Level.Settings[c.Setting] = e
		} else {
			delete(l.Level.Settings, c.Setting)
		}
		l.Versions[c.Setting]++
	}
	f.byKey[string(ref.Kind)+"|"+ref.ID] = l
	f.counter++
	f.saves = append(f.saves, fakeSave{level: ref, who: who, changes: changes})
	return f.counter, nil
}

// LevelsBelow is store.DB.LevelsBelow on the fake: below acme, acme/app
// (a project holds no settings).
func (f *apiLevels) LevelsBelow(_ context.Context, ref levels.Ref, s levels.Setting) (store.Below, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var under []levels.Ref
	switch ref {
	case apiOrg:
		under = []levels.Ref{apiRepo}
	}
	var out store.Below
	for _, u := range under {
		l := f.level(u)
		if e := l.Level.Settings[s]; e.IsSet() {
			out.Values = append(out.Values, store.BelowValue{Level: u, Value: e.Value, Version: l.Versions[s]})
		}
	}
	return out, nil
}

// ChangedBelow is store.DB.ChangedBelow on the fake: below acme, what
// acme/app set itself.
func (f *apiLevels) ChangedBelow(_ context.Context, ref levels.Ref) (map[levels.Setting][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[levels.Setting][]string{}
	if ref != apiOrg {
		return out, nil
	}
	for set, e := range f.level(apiRepo).Level.Settings {
		if e.Value != nil {
			out[set] = []string{apiRepo.Name}
		}
	}
	return out, nil
}

// History is store.DB.History on the fake.
func (f *apiLevels) History(_ context.Context, ref levels.Ref, s levels.Setting) ([]store.HistoryEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noHistory != nil {
		f.noHistory.Errorf("history of %s read at %s %s", s, ref.Kind, ref.ID)
	}
	return append([]store.HistoryEntry(nil), f.history[string(ref.Kind)+"|"+ref.ID+"|"+string(s)]...), nil
}

func (f *apiLevels) SaveAsServer(ctx context.Context, ref levels.Ref, changes []store.Change) (int64, error) {
	return f.Save(ctx, ref, store.ServerWho, changes)
}

func (f *apiLevels) savesMade() []fakeSave {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSave(nil), f.saves...)
}

// levelsAPIServer gives app the settings API on a mux, settings at levels
// on and read from a new apiLevels, and acme/app's IDs without the code
// host.
func levelsAPIServer(t *testing.T, app *Server) (http.Handler, *apiLevels) {
	t.Helper()
	fl := newAPILevels()
	app.Config = config.Default()
	app.APIToken = "shared-token"
	if app.Router == nil {
		app.Router = &route.Router{}
	}
	app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		if !strings.EqualFold(repo, "acme/app") {
			return store.Repository{}, store.ErrProjectNotFound
		}
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	mux := http.NewServeMux()
	app.levelsRoutes(mux)
	return mux, fl
}

// repoLevelsSite is a server without sign-in (as on one's own computer):
// anyone at localhost reads and changes a repository's level.
func repoLevelsSite(t *testing.T) (http.Handler, *apiLevels) {
	t.Helper()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	return levelsAPIServer(t, app)
}

// ownerLevelsSite is a server with sign-in, octo (account ID 1) signed in
// and seeing acme/app; answer says what the code host answers about octo's
// role in acme.
func ownerLevelsSite(t *testing.T) (h http.Handler, fl *apiLevels, answer func(login, body string, status int), signedIn func(*http.Request) *http.Request) {
	t.Helper()
	_, h, fl, answer, signedIn = ownerLevelsApp(t)
	return h, fl, answer, signedIn
}

// ownerLevelsApp is ownerLevelsSite with its Server.
func ownerLevelsApp(t *testing.T) (app *Server, h http.Handler, fl *apiLevels, answer func(login, body string, status int), signedIn func(*http.Request) *http.Request) {
	t.Helper()
	app, _, signedIn = levelSite(t)
	// The code host: octo's role in acme as answer sets it, the App on
	// acme/app, and octo an admin of acme/app.
	var mu sync.Mutex
	role := struct {
		body   string
		status int
	}{`{"message":"Not Found"}`, http.StatusNotFound}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/orgs/acme/memberships/octo":
			mu.Lock()
			body, status := role.body, role.status
			mu.Unlock()
			w.WriteHeader(status)
			io.WriteString(w, body)
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":7,"account":{"login":"acme","id":50}}`)
		case "/repos/acme/app/collaborators/octo/permission":
			io.WriteString(w, `{"permission":"admin","user":{"login":"octo","id":1}}`)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = ghapp.New(1, testAppKey(t), gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	answer = func(login, body string, status int) {
		mu.Lock()
		defer mu.Unlock()
		role.body, role.status = body, status
	}
	h, fl = levelsAPIServer(t, app)
	return app, h, fl, answer, signedIn
}

// levelsCall sends one request to h and decodes the JSON answer.
func levelsCall(t *testing.T, h http.Handler, method, target, body string, prep ...func(*http.Request) *http.Request) (int, map[string]any, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	r.Host = "localhost"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, p := range prep {
		r = p(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	out := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %d, not JSON: %s", method, target, w.Code, w.Body.String())
	}
	return w.Code, out, w.Header()
}

func bearer(token string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
}

// putBody is a PUT's body for value at version.
func putBody(t *testing.T, value any, version float64) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"value": value, "version": int64(version)})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// inForce is setting s in a GET /api/v1/settings answer.
func inForce(t *testing.T, out map[string]any, s levels.Setting) map[string]any {
	t.Helper()
	list, _ := out["settings"].([]any)
	for _, x := range list {
		if m, _ := x.(map[string]any); m["setting"] == string(s) {
			return m
		}
	}
	t.Fatalf("no %s in %v", s, out)
	return nil
}

// fromOf is where a setting in force comes from: "kind id name".
func fromOf(m map[string]any) string {
	f, _ := m["from"].(map[string]any)
	return str(f["level"]) + " " + str(f["id"]) + " " + str(f["name"])
}

// problemOK checks a refusal is a problem detail with status code and
// detail.
func problemOK(t *testing.T, name string, code int, out map[string]any, h http.Header, wantCode int, wantDetail string) {
	t.Helper()
	if code != wantCode || out["detail"] != wantDetail || out["status"] != float64(wantCode) || out["type"] != "about:blank" ||
		h.Get("Content-Type") != "application/problem+json" {
		t.Errorf("%s: %d %v (%s); want %d with %q", name, code, out, h.Get("Content-Type"), wantCode, wantDetail)
	}
}

// A level is named by exactly one query parameter; settings by their
// names; values by their shapes.
func TestLevelsAPIRequests(t *testing.T) {
	t.Parallel()
	h, _ := repoLevelsSite(t)
	for _, q := range []string{"", "org=acme&repo=acme/app", "repo=acme/app&repo=acme/app", "repo=", "team=x"} {
		code, out, hd := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?"+q, "")
		problemOK(t, q, code, out, hd, http.StatusBadRequest, levelQueryText)
	}
	code, out, hd := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/nope?repo=acme/app", "")
	if code != http.StatusNotFound || !strings.HasPrefix(str(out["detail"]), "There's no setting by that name. Known settings: label, agents") || hd.Get("Content-Type") != "application/problem+json" {
		t.Errorf("unknown setting: %d %v", code, out)
	}
	for body, want := range map[string]string{
		`{"value": "x", "version": 0}`:               "The value of claim_minutes isn't one it can take (it should be int). Read it with GET to see its shape, then send it again.",
		`{"value": null, "version": 0}`:              "Send a value for claim_minutes. To use the level above's value instead, send DELETE with the version.",
		`{"value": 1, "version": 0}`:                 "",
		`{"value": 60, "version": 0, "extra": true}`: `Send JSON: {"value": …, "version": …}. ` + levelVersionText,
	} {
		code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/claim_minutes?repo=acme/app", body)
		if want == "" {
			// Out of range: the level's own check, in its words.
			if code != http.StatusUnprocessableEntity || !strings.HasPrefix(str(out["detail"]), "The value of claim_minutes at repo acme/app") {
				t.Errorf("%s: %d %v", body, code, out)
			}
			continue
		}
		if out["detail"] != want {
			t.Errorf("%s: %d %v; want %q", body, code, out, want)
		}
	}
	// Without sign-in or the App, no organization can be found (#2902).
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/settings?org=acme", "")
	problemOK(t, "settings in force for an organization", code, out, hd, http.StatusServiceUnavailable, levelsNoReposText)
	// What a level sets, its lock and version, and what is in force there.
	code, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/claim_minutes?repo=acme/app", "")
	inf, _ := out["in_force"].(map[string]any)
	if code != http.StatusOK || out["set"] != false || out["lock"] != "open" || out["version"] != float64(0) || inf["setting"] != "claim_minutes" {
		t.Errorf("GET: %d %v", code, out)
	}
	if lv, _ := out["level"].(map[string]any); lv["level"] != "repo" || lv["id"] != "github.com:9" || lv["name"] != "acme/app" {
		t.Errorf("level %v", out["level"])
	}
}

// Without the switch to levels, or without a database, nothing is read or
// changed at levels.
func TestLevelsAPIOff(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, Config: config.Default()}
	mux := http.NewServeMux()
	app.levelsRoutes(mux)
	code, out, hd := levelsCall(t, mux, http.MethodGet, "/api/v1/settings?repo=acme/app", "")
	problemOK(t, "no database", code, out, hd, http.StatusServiceUnavailable, levelsNoDBText)
	fl := newAPILevels()
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return fl })
	code, out, hd = levelsCall(t, mux, http.MethodPut, "/api/v1/levels/settings/label?repo=acme/app", putBody(t, "x", 0))
	problemOK(t, "switch off", code, out, hd, http.StatusServiceUnavailable, levelsOffText)
	if len(fl.savesMade()) != 0 {
		t.Error("saved with the switch off")
	}
}

// Without sign-in with GitHub and without the GitHub App, Mergepace can't
// list anyone's repositories: organization and project settings say what
// they need and what to do instead, never "Check the name" (#2902). A
// repository's own settings still work.
func TestLevelsAPINoRepoList(t *testing.T) {
	t.Parallel()
	h, fl := repoLevelsSite(t)
	for _, q := range []string{"org=acme"} {
		code, out, hd := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?"+q, "")
		problemOK(t, q, code, out, hd, http.StatusServiceUnavailable, levelsNoReposText)
		code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?"+q, putBody(t, "x", 0))
		problemOK(t, q+" change", code, out, hd, http.StatusServiceUnavailable, levelsNoReposText)
	}
	if len(fl.savesMade()) != 0 {
		t.Error("saved at a level Mergepace can't find")
	}
	if code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?repo=acme/app", ""); code != http.StatusOK {
		t.Errorf("repository read: %d %v", code, out)
	}
}
