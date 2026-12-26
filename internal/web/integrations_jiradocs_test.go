package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// A workspace admin connects Jira for documents through the API: the site,
// the account email, the projects and the repositories it may serve (its
// own, private), then the token, sealed and never answered; tests it, which
// reads each project once; then removes it. It is saved under its own name,
// never as the Jira that hands out tasks.
func TestWorkspaceIntegrationsAPIJiraDocs(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&jira.Jira{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("bot@example.com:"+f.Secret)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"key":"MOB"}`))
	})
	call, db, app, _ := workspaceIntegrationsSite(t)
	src, ok := sources.Default.Lookup(jira.Name)
	th, through := sources.ThroughOf(src)
	if !ok || !through {
		t.Fatalf("%s isn't a registered doc source that reads through a connection", jira.Name)
	}
	integration.RegisterConnectableIn(app.Connectables, th.Through(f.Client, nil).(integration.Connectable))

	add := `{"options":{"url":"` + f.URL + `","email":"bot@example.com"},"scope":{"projects":"MOB"},"may_serve":["acme/app"]}`
	if code, out := call("PUT", "/"+jira.Name, add); code != http.StatusCreated || out["connected"] != true {
		t.Fatalf("add: %d %v", code, out)
	}
	saved, ok := db.find("org", apiOrg.ID, jira.Name)
	if !ok || saved.Options["email"] != "bot@example.com" || saved.Scope["projects"] != "MOB" || strings.Join(saved.MayServe, ",") != "acme/app" {
		t.Fatalf("saved: %+v %v", saved, ok)
	}
	if _, ok := db.find("org", apiOrg.ID, "jira"); ok {
		t.Error("saved as the Jira that hands out tasks")
	}
	if code, out := call("PUT", "/"+jira.Name, `{"options":{"url":"`+f.URL+`","email":"bot@example.com"},"scope":{"projects":"MOB"},"may_serve":["acme/site"]}`); code != http.StatusUnprocessableEntity || !strings.Contains(str(out["error"]), "is public") {
		t.Errorf("a public repository: %d %v", code, out)
	}
	body, _ := json.Marshal(map[string]any{"secrets": map[string]string{"token": f.Secret}})
	if code, out := call("PUT", "/"+jira.Name+"/secret", string(body)); code != http.StatusOK {
		t.Fatalf("token: %d %v", code, out)
	}
	saved, _ = db.find("org", apiOrg.ID, jira.Name)
	if saved.SealedSecret == nil || bytes.Contains(saved.SealedSecret, []byte(f.Secret)) {
		t.Errorf("the token isn't sealed: %q", saved.SealedSecret)
	}
	code, out := call("POST", "/"+jira.Name+"/test", ``)
	if code != http.StatusOK || out["ok"] != true || out["message"] != "Read the project MOB." {
		t.Fatalf("test: %d %v", code, out)
	}
	if code, out := call("DELETE", "/"+jira.Name, ""); code != http.StatusOK {
		t.Fatalf("remove: %d %v", code, out)
	}
	if _, ok := db.find("org", apiOrg.ID, jira.Name); ok {
		t.Error("removed, but still saved")
	}
}

// "Use the same account": with Confluence connected for the workspace on a
// cloud site, Jira for documents is added with same_account_as instead of
// a site, email and token: they are taken over on the server, never
// answered, and the token is sealed again as Jira's own copy, so removing
// Confluence leaves Jira its token. The projects and repositories are
// still given. It is refused, saving nothing, while the other has no
// token, for a source that shares no account, for a site Confluence runs
// on its own server, and once Jira is connected.
func TestWorkspaceIntegrationsSameAccount(t *testing.T) {
	t.Parallel()
	call, db, app, _ := workspaceIntegrationsSite(t)
	integration.RegisterConnectableIn(app.Connectables, &jira.Jira{})
	same := `{"scope":{"projects":"MOB"},"may_serve":["acme/app"],"same_account_as":"confluence"}`
	if code, out := call("PUT", "/"+jira.Name, same); code != http.StatusUnprocessableEntity || !strings.Contains(str(out["error"]), "isn't connected here with a saved token") {
		t.Fatalf("Confluence not connected: %d %v", code, out)
	}
	if code, out := call("PUT", "/confluence", `{"options":{"url":"https://Acme.atlassian.net/wiki","email":"bot@example.com"},"scope":{"spaces":"ENG"}}`); code != http.StatusCreated {
		t.Fatalf("Confluence: %d %v", code, out)
	}
	if code, out := call("PUT", "/"+jira.Name, same); code != http.StatusUnprocessableEntity || !strings.Contains(str(out["error"]), "isn't connected here with a saved token") {
		t.Fatalf("Confluence without its token: %d %v", code, out)
	}
	fake := "atlassian-fake-value-2468"
	if code, out := call("PUT", "/confluence/secret", `{"secrets":{"token":"`+fake+`"}}`); code != http.StatusOK {
		t.Fatalf("Confluence's token: %d %v", code, out)
	}
	if code, out := call("PUT", "/"+jira.Name, `{"scope":{"projects":"MOB"},"same_account_as":"tracker"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("an integration a workspace doesn't connect: %d %v", code, out)
	}
	if _, ok := db.find("org", apiOrg.ID, jira.Name); ok {
		t.Fatal("saved while refused")
	}

	code, out := call("PUT", "/"+jira.Name, same)
	if code != http.StatusCreated || out["connected"] != true {
		t.Fatalf("the same account: %d %v", code, out)
	}
	if b, _ := json.Marshal(out); bytes.Contains(b, []byte(fake)) {
		t.Errorf("the token is answered: %s", b)
	}
	j, _ := db.find("org", apiOrg.ID, jira.Name)
	c, _ := db.find("org", apiOrg.ID, "confluence")
	if j.Options["url"] != "https://acme.atlassian.net" || j.Options["email"] != "bot@example.com" || j.Scope["projects"] != "MOB" || strings.Join(j.MayServe, ",") != "acme/app" {
		t.Fatalf("saved: %+v", j)
	}
	if j.SealedSecret == nil || bytes.Equal(j.SealedSecret, c.SealedSecret) || bytes.Contains(j.SealedSecret, []byte(fake)) {
		t.Fatalf("not its own sealed copy: %q", j.SealedSecret)
	}
	if _, err := app.Launch.Sealer.Open(c.ID, j.SealedSecret); err == nil {
		t.Error("Jira's copy opens as Confluence's: it isn't bound to Jira's connection")
	}
	if got, err := docconnect.OpenSecrets(t.Context(), app.Launch.Sealer, j); err != nil || got["token"] != fake {
		t.Fatalf("Jira's token: %v", err)
	}
	if _, set := j.SecretsSet["token"]; !set {
		t.Errorf("the token shows as not saved: %+v", j.SecretsSet)
	}
	if code, out := call("PUT", "/"+jira.Name, same); code != http.StatusConflict {
		t.Errorf("once connected: %d %v", code, out)
	}

	if code, out := call("DELETE", "/confluence", ""); code != http.StatusOK {
		t.Fatalf("remove Confluence: %d %v", code, out)
	}
	j, ok := db.find("org", apiOrg.ID, jira.Name)
	if got, err := docconnect.OpenSecrets(t.Context(), app.Launch.Sealer, j); !ok || err != nil || got["token"] != fake {
		t.Fatalf("removing Confluence took Jira's token: %v %v", ok, err)
	}

	// Confluence on its own server shares no site with Jira.
	if code, out := call("DELETE", "/"+jira.Name, ""); code != http.StatusOK {
		t.Fatalf("remove Jira: %d %v", code, out)
	}
	if code, _ := call("PUT", "/confluence", `{"options":{"url":"https://wiki.example.com"},"scope":{"spaces":"ENG"}}`); code != http.StatusCreated {
		t.Fatalf("Confluence on its own server: %d", code)
	}
	if code, _ := call("PUT", "/confluence/secret", `{"secrets":{"token":"`+fake+`"}}`); code != http.StatusOK {
		t.Fatalf("its token: %d", code)
	}
	if code, out := call("PUT", "/"+jira.Name, same); code != http.StatusUnprocessableEntity || !strings.Contains(str(out["error"]), "on a site both read") {
		t.Errorf("its own server: %d %v", code, out)
	}
}
