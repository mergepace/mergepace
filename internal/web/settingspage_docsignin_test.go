package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	gDocA = "1AbCdEfGhIjKlMnOpQrStUvWxYz0123"
	gDocB = "1ZyXwVuTsRqPoNmLkJiHgFeDcBa9876"
)

// signInSite is workspaceDocsSite with Google Docs to connect, and, with
// on, its sign-in set up against a fake Google: its token address and the
// read of the account. tokens counts the token calls.
func signInSite(t *testing.T, on bool) (*levelPageSite, *fakeConnections, *atomic.Int32) {
	t.Helper()
	o, db, _ := workspaceDocsSite(t)
	integration.RegisterConnectableIn(o.app.Connectables, &sources.GoogleDocs{})
	var tokens atomic.Int32
	if !on {
		return o, db, &tokens
	}
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			tokens.Add(1)
			w.Write([]byte(`{"access_token":"gfakeaccess","refresh_token":"gfakerefre","token_type":"Bearer","expires_in":3600}`))
		case "/drive/v3/about":
			w.Write([]byte(`{"user":{"emailAddress":"ana@example.com"}}`))
		}
	})
	spec := (&sources.GoogleDocs{DriveURL: f.URL}).Spec()
	si := *spec.SignIn
	si.TokenURL = f.URL + "/token"
	spec.SignIn = &si
	app, err := docsignin.NewApp(spec, "client-1", nil, "https://mergepace.example", f.Client)
	if err != nil {
		t.Fatal(err)
	}
	o.app.DocSignIns = &docsignin.Handler{Apps: []docsignin.App{app}, Sessions: o.app.Auth, Log: o.app.Log}
	docsSignInRoutes(o.app, o.h.(*http.ServeMux))
	return o, db, &tokens
}

// docsPress posts the Documents form as octo and gives the answer.
func docsPress(o *levelPageSite, form url.Values) *httptest.ResponseRecorder {
	r := o.signedIn(httptest.NewRequest(http.MethodPost, "/w/fabrikam/settings", strings.NewReader(form.Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w
}

// googleBack is Google sending octo back with q, carrying the cookies start
// set.
func googleBack(o *levelPageSite, start *httptest.ResponseRecorder, q url.Values) *httptest.ResponseRecorder {
	r := o.signedIn(httptest.NewRequest(http.MethodGet, docsignin.CallbackPath("googledocs")+"?"+q.Encode(), nil))
	r.Host = "localhost"
	for _, c := range start.Result().Cookies() {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w
}

// signIn presses the button and gives its answer and the state Google is
// sent.
func signInState(t *testing.T, o *levelPageSite) (*httptest.ResponseRecorder, string) {
	t.Helper()
	w := docsPress(o, url.Values{"act": {docsSignInAct}, "integration": {"googledocs"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("Connect with Google: %d %s", w.Code, w.Body)
	}
	to, _ := url.Parse(w.Header().Get("Location"))
	if to.Host != "accounts.google.com" || to.Query().Get("scope") != "https://www.googleapis.com/auth/drive.file" || to.Query().Get("trigger_onepick") != "true" {
		t.Fatalf("sent to %s", to)
	}
	return w, to.Query().Get("state")
}

// An admin presses Connect with Google, picks documents in Google's own
// chooser, and comes back with them connected: no key and no ID. The tokens
// are sealed, the row says whose account it reads with, and the form opens
// to pick the repositories. Choose documents in Google adds more; coming
// back with none changes nothing.
func TestConnectWithGoogle(t *testing.T) {
	t.Parallel()
	o, db, tokens := signInSite(t, true)
	_, page := o.get("/w/fabrikam/knowledge?open=d6")
	wantIn(t, "the button", page, "Google Docs", "Connect with Google")
	wantNotIn(t, "no key", page, `name="secret:service_account"`, `name="secret:google_sign_in"`)

	start, state := signInState(t, o)
	back := googleBack(o, start, url.Values{"state": {state}, "code": {"c1"}, "picked_file_ids": {gDocA}})
	if back.Code != http.StatusSeeOther || !strings.Contains(back.Header().Get("Location"), "/w/fabrikam/knowledge?open=d6&") {
		t.Fatalf("back: %d %s", back.Code, back.Header().Get("Location"))
	}
	saved, ok := db.find("org", "github.com:50", "googledocs")
	if !ok || saved.Scope[sources.GoogleDocsScope] != gDocA || len(saved.MayServe) != 0 || saved.SealedSecret == nil {
		t.Fatalf("saved %+v %v", saved, ok)
	}
	for _, leak := range []string{"gfakeaccess", "gfakerefre"} {
		if bytes.Contains(saved.SealedSecret, []byte(leak)) {
			t.Fatalf("%s isn't sealed", leak)
		}
	}
	if by := saved.SecretsSet[sources.GoogleDocsSignIn].By; by != "octo as ana@example.com" {
		t.Errorf("recorded as set by %q", by)
	}
	_, page = o.get(landing(back))
	wantIn(t, "connected", page, "Google Docs can read the documents you picked now.", "Reads as ana@example.com, connected by octo",
		"Choose documents in Google", `id="documents-form"`, "Which repositories may use it")
	for _, leak := range []string{"gfakeaccess", "gfakerefre"} {
		if strings.Contains(page, leak) {
			t.Fatalf("the page shows %s", leak)
		}
	}

	// Choose documents in Google adds more, and keeps the first.
	start, state = signInState(t, o)
	googleBack(o, start, url.Values{"state": {state}, "code": {"c2"}, "picked_file_ids": {gDocB + "," + gDocA}})
	if got, _ := db.find("org", "github.com:50", "googledocs"); got.Scope[sources.GoogleDocsScope] != gDocA+"\n"+gDocB {
		t.Errorf("more picked: %q", got.Scope[sources.GoogleDocsScope])
	}
	// Coming back with none changes nothing, and asks Google nothing.
	before, _ := db.find("org", "github.com:50", "googledocs")
	n := tokens.Load()
	start, state = signInState(t, o)
	back = googleBack(o, start, url.Values{"state": {state}, "code": {"c3"}})
	after, _ := db.find("org", "github.com:50", "googledocs")
	if after.Scope[sources.GoogleDocsScope] != before.Scope[sources.GoogleDocsScope] || !bytes.Equal(after.SealedSecret, before.SealedSecret) || tokens.Load() != n {
		t.Error("coming back with none changed something")
	}
	_, page = o.get(landing(back))
	wantIn(t, "none", page, "Nothing changed: no document was picked.")
}

// The way back saves nothing without the state of the session that started
// it, and a sign-in Google refuses is shown as refused.
func TestConnectWithGoogleNeedsItsState(t *testing.T) {
	t.Parallel()
	o, db, tokens := signInSite(t, true)
	start, state := signInState(t, o)
	back := googleBack(o, start, url.Values{"state": {state + "x"}, "code": {"c1"}, "picked_file_ids": {gDocA}})
	// No cookie at all: someone else's link.
	other := googleBack(o, httptest.NewRecorder(), url.Values{"state": {state}, "code": {"c1"}, "picked_file_ids": {gDocA}})
	if _, ok := db.find("org", "github.com:50", "googledocs"); ok || tokens.Load() != 0 {
		t.Fatalf("saved without its state (%d token calls)", tokens.Load())
	}
	_, page := o.get(landing(back))
	wantIn(t, "expired", page, "That took longer than 10 minutes")
	if other.Code != http.StatusBadRequest {
		t.Errorf("no sign-in in progress: %d", other.Code)
	}
	start, state = signInState(t, o)
	back = googleBack(o, start, url.Values{"state": {state}, "error": {"invalid_scope"}})
	_, page = o.get(landing(back))
	wantIn(t, "refused", page, "The sign-in was refused, so nothing changed.")
	// The address can't make the page say anything else.
	_, page = o.get("/w/fabrikam/knowledge?open=d6&signin=%3Cb%3Ehi&source=googledocs")
	wantNotIn(t, "forged", page, "<b>hi")
}

// Only someone who may change the workspace's connections can start it:
// anyone else is refused and sent nowhere. The sign-in's tokens can't be
// typed through the integrations API.
func TestConnectWithGoogleOnlyAdmins(t *testing.T) {
	t.Parallel()
	o, db, _ := signInSite(t, true)
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	_, page := o.get("/w/fabrikam/knowledge?open=d6")
	wantNotIn(t, "no button", page, "Connect with Google")
	w := docsPress(o, url.Values{"act": {docsSignInAct}, "integration": {"googledocs"}})
	if w.Code != http.StatusForbidden || w.Header().Get("Location") != "" || len(db.rows) != 0 {
		t.Errorf("a member's press: %d to %q", w.Code, w.Header().Get("Location"))
	}
}

// A server with no sign-in with Google shows no button: the key, as before.
func TestConnectWithGoogleNotSetUp(t *testing.T) {
	t.Parallel()
	o, _, _ := signInSite(t, false)
	_, page := o.get("/w/fabrikam/knowledge?open=d6")
	wantIn(t, "the row", page, "Google Docs can't be connected on this server yet.", "Coming")
	wantNotIn(t, "no button", page, "Connect with Google", `aria-label="Connect Google Docs"`)
	_, page = o.get("/w/fabrikam/knowledge?open=d6&connect=googledocs")
	wantIn(t, "the key", page, `name="secret:service_account"`)
	wantNotIn(t, "no sign-in field", page, `name="secret:google_sign_in"`)
	if w := docsPress(o, url.Values{"act": {docsSignInAct}, "integration": {"googledocs"}}); w.Code != http.StatusBadRequest {
		t.Errorf("a press with no sign-in set up: %d", w.Code)
	}
	o.app.integrationRoutes(o.h.(*http.ServeMux))
	code, ans, _ := o.api(http.MethodPut, "/api/v1/workspaces/fabrikam/integrations/googledocs", map[string]any{"scope": map[string]string{"documents": gDocA}})
	if code >= 300 {
		t.Fatalf("add: %d %v", code, ans)
	}
	code, ans, _ = o.api(http.MethodPut, "/api/v1/workspaces/fabrikam/integrations/googledocs/secret", map[string]any{"secrets": map[string]string{"google_sign_in": `{"a":"typed"}`}})
	if code != http.StatusUnprocessableEntity {
		t.Errorf("typing the sign-in's tokens: %d %v", code, ans)
	}
}

// landing is where a way back sends the browser, as it asks for it: with
// no #part, which browsers never send.
func landing(w *httptest.ResponseRecorder) string {
	to, _, _ := strings.Cut(w.Header().Get("Location"), "#")
	return to
}

// The pickers leave Google Docs out while this server has no sign-in for it;
// one connected before keeps Change.
func TestGoogleDocsIsComingWithoutItsSignIn(t *testing.T) {
	t.Parallel()
	o, db, _ := signInSite(t, false)
	for _, a := range pickerApps(o.app, func(sources.DocSource) bool { return false }) {
		if a.Name == "googledocs" {
			t.Error("the picker offers it")
		}
	}
	db.mu.Lock()
	db.rows = map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: "github.com:50", Integration: "googledocs", Scope: map[string]string{sources.GoogleDocsScope: gDocA}, SealedSecret: []byte("sealed")}}
	db.mu.Unlock()
	_, page := o.get("/w/fabrikam/knowledge?open=d6")
	wantIn(t, "connected before", page, `aria-label="Change Google Docs"`)
}
