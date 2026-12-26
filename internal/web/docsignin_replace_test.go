package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
)

// withKey connects Google Docs with a typed key, through the API.
func withKey(t *testing.T, o *levelPageSite) {
	t.Helper()
	o.app.integrationRoutes(o.h.(*http.ServeMux))
	if code, ans, _ := o.api(http.MethodPut, "/api/v1/workspaces/fabrikam/integrations/googledocs", map[string]any{"scope": map[string]string{"documents": gDocA}}); code >= 300 {
		t.Fatalf("add: %d %v", code, ans)
	}
	if code, ans, _ := o.api(http.MethodPut, "/api/v1/workspaces/fabrikam/integrations/googledocs/secret", map[string]any{"secrets": map[string]string{"service_account": `{"a":"b"}`}}); code >= 300 {
		t.Fatalf("key: %d %v", code, ans)
	}
}

// With a key saved, Connect with Google asks on the page first, says what it
// replaces, and goes to Google only after a yes. The key goes only once the
// new sign-in is saved; stopping on the way keeps it.
func TestConnectWithGoogleAsksBeforeReplacingAKey(t *testing.T) {
	t.Parallel()
	o, db, _ := signInSite(t, true)
	withKey(t, o)
	press := url.Values{"act": {docsSignInAct}, "integration": {"googledocs"}}
	w := docsPress(o, press)
	if w.Code != http.StatusOK || w.Header().Get("Location") != "" {
		t.Fatalf("the press: %d to %q", w.Code, w.Header().Get("Location"))
	}
	for _, want := range []string{"is connected with a key now", "replaces it", "deleted only once the new sign-in is saved", "Keep it as it is"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the question lacks %q", want)
		}
	}
	if c, _ := db.find("org", "github.com:50", "googledocs"); c.SecretsSet["service_account"].At.IsZero() {
		t.Fatal("the key went before the yes")
	}

	press.Set("confirm", "yes")
	w = docsPress(o, press)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("after yes: %d", w.Code)
	}
	to, _ := url.Parse(w.Header().Get("Location"))
	// Stopping on Google's page keeps the key.
	if c, _ := db.find("org", "github.com:50", "googledocs"); c.SecretsSet["service_account"].At.IsZero() {
		t.Fatal("the key went before the sign-in was saved")
	}
	back := googleBack(o, w, url.Values{"state": {to.Query().Get("state")}, "code": {"c1"}, "picked_file_ids": {gDocB}})
	c, _ := db.find("org", "github.com:50", "googledocs")
	if _, key := c.SecretsSet["service_account"]; key {
		t.Error("the key stayed after the new sign-in was saved")
	}
	if _, in := c.SecretsSet[sources.GoogleDocsSignIn]; !in {
		t.Errorf("the sign-in wasn't saved: %v (%s)", c.SecretsSet, back.Header().Get("Location"))
	}
}

// A way back that wasn't asked first can't replace the key, even when the
// press said yes to another start.
func TestConnectWithGoogleBackWithoutYesKeepsKey(t *testing.T) {
	t.Parallel()
	o, db, _ := signInSite(t, true)
	withKey(t, o)
	// A sign-in started before the key existed would carry no yes: start
	// it directly, as the handler does without one.
	w := httptestStart(t, o)
	to, _ := url.Parse(w.Header().Get("Location"))
	back := googleBack(o, w, url.Values{"state": {to.Query().Get("state")}, "code": {"c1"}, "picked_file_ids": {gDocB}})
	c, _ := db.find("org", "github.com:50", "googledocs")
	if _, key := c.SecretsSet["service_account"]; !key {
		t.Errorf("the key was replaced without a yes (%s)", back.Header().Get("Location"))
	}
}

// Without a key, nothing new is asked: the press goes to Google.
func TestConnectWithGoogleWithoutKeyAsksNothing(t *testing.T) {
	t.Parallel()
	o, _, _ := signInSite(t, true)
	if w := docsPress(o, url.Values{"act": {docsSignInAct}, "integration": {"googledocs"}}); w.Code != http.StatusSeeOther {
		t.Errorf("no key: %d", w.Code)
	}
}

// httptestStart starts a sign-in as the handler does with no yes to
// replacing a key, and gives its answer.
func httptestStart(t *testing.T, o *levelPageSite) *httptest.ResponseRecorder {
	t.Helper()
	r := o.signedIn(httptest.NewRequest(http.MethodPost, "/w/fabrikam/settings", nil))
	w := httptest.NewRecorder()
	if err := o.app.DocSignIns.Start(w, r, "googledocs", "fabrikam"); err != nil {
		t.Fatal(err)
	}
	return w
}
