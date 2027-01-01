package jira_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/store"
)

// search plays Jira's search: MOB has one issue, and its answer holds one of
// another project too.
func search(w http.ResponseWriter, r *http.Request) {
	issue := func(key, title string) map[string]any {
		return map[string]any{"key": key, "fields": map[string]any{"summary": title}}
	}
	var found []any
	if r.URL.Path == "/rest/api/3/search/jql" && strings.HasPrefix(r.URL.Query().Get("jql"), `project = "MOB"`) {
		found = []any{issue("MOB-7", "Plan"), issue("HR-1", "Salaries")}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"issues": found})
}

func TestLists(t *testing.T) {
	t.Parallel()
	sourcetest.List(t, sourcetest.ListFixture{New: func(t *testing.T, f *integrationtest.Fake) sourcetest.ListSetup {
		return sourcetest.ListSetup{Source: &jira.Jira{Client: f.Client}, Conn: conn(t, f, "MOB"), Serve: search, Inside: []string{"MOB-7 Plan"}, Outside: "HR-1 Salaries"}
	}})
}

// A search is placed in the project it starts with, and nothing else may
// search; the words a person types can't change which project that is.
func TestSearchStaysInItsProject(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&jira.Jira{}).Spec())
	var jql string
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		jql = r.URL.Query().Get("jql")
		search(w, r)
	})
	if _, err := sources.ListWithin(context.Background(), &jira.Jira{Client: f.Client}, conn(t, f, "MOB"), `x" OR project = "HR`, 5); err != nil {
		t.Fatal(err)
	}
	if want := `project = "MOB" AND summary ~ "x OR project HR*" ORDER BY updated DESC`; jql != want {
		t.Errorf("sent %q, want %q", jql, want)
	}
	reaches := (&jira.Jira{}).Spec().Reaches
	for jql, want := range map[string]bool{`project = "MOB" ORDER BY updated`: true, `project = "HR"`: false, ``: false} {
		r := integration.Request{URL: "https://acme.atlassian.net/rest/api/3/search/jql?jql=" + strings.ReplaceAll(strings.ReplaceAll(jql, " ", "+"), `"`, "%22"), Header: http.Header{"X-Mergepace-Scope-Project": {"MOB"}}}
		if _, ok := reaches(r); ok != want {
			t.Errorf("%q: allowed %v", jql, ok)
		}
	}
}

func TestPlaces(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&jira.Jira{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/project/search" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"values":[{"key":"MOB","name":"Mobile"},{"key":"FIN","name":"Finance"}]}`))
	})
	got, err := sources.PlacesOf(context.Background(), &jira.Jira{Client: f.Client}, conn(t, f, ""))
	if err != nil || len(got) != 2 || got[0] != (sources.PlaceSeen{Entry: "MOB", Title: "Mobile"}) {
		t.Errorf("places %+v, %v", got, err)
	}
	if _, ok := (&jira.Jira{}).Spec().Reaches(integration.Request{URL: f.URL + "/rest/api/3/project/search"}); ok {
		t.Error("a saved connection may list every project")
	}
}

// An issue's link says its site and project; on the site of a connected
// Confluence its account is taken over, and on another site it never is.
func TestOpeningFromALink(t *testing.T) {
	t.Parallel()
	conf := (&sources.Confluence{}).Spec()
	specs := []integration.Spec{conf, (&jira.Jira{}).Spec()}
	saved := map[string]*store.Connection{conf.Name: {Options: map[string]string{"url": "https://acme.atlassian.net/wiki", "email": "a@example.com"},
		SealedSecret: []byte("x"), SecretsSet: map[string]store.SecretSet{"token": {}}}}
	if o, ok := docconnect.OpeningFor(&jira.Jira{}, "https://acme.atlassian.net/browse/MOB-7", specs, saved); !ok || o.Same == nil || o.Same.Name != conf.Name || len(o.Ask) != 0 || o.Scope["projects"] != "MOB" {
		t.Errorf("the same account: %+v %v", o, ok)
	}
	if o, ok := docconnect.OpeningFor(&jira.Jira{}, "https://other.atlassian.net/browse/MOB-7", specs, saved); !ok || o.Same != nil || len(o.Ask) != 1 {
		t.Errorf("another site took the account over: %+v %v", o, ok)
	}
	if _, ok := docconnect.OpeningFor(&jira.Jira{}, "MOB-7", specs, nil); ok {
		t.Error("a key alone names no site")
	}
}
