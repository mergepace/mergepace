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
