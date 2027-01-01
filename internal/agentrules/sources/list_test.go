package sources_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// cfListConn is a Confluence connection to the fake with the spaces ENG
// and OPS.
func cfListConn(f *integrationtest.Fake) integration.Connection {
	c, _ := cfConn(f, "me@example.com")(context.Background())
	return c
}

// cfSearch plays Confluence's search: each space has one page, and OPS's
// answer also holds a page the answer says is in HR.
func cfSearch(seen *[]string, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cql := r.URL.Query().Get("cql")
		if mu != nil {
			mu.Lock()
			*seen = append(*seen, cql)
			mu.Unlock()
		}
		var res []map[string]any
		switch {
		case strings.HasPrefix(cql, `space = "ENG"`):
			res = append(res, cfPageJSON("11", "Handbook", "ENG", 1, ""))
		case strings.HasPrefix(cql, `space = "OPS"`):
			res = append(res, cfPageJSON("22", "On call\nrota", "OPS", 1, ""), cfPageJSON("33", "Salaries", "HR", 1, ""))
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	}
}

func TestConfluenceLists(t *testing.T) {
	t.Parallel()
	sourcetest.List(t, sourcetest.ListFixture{New: func(t *testing.T, f *integrationtest.Fake) sourcetest.ListSetup {
		return sourcetest.ListSetup{Source: &sources.Confluence{Client: f.Client}, Conn: cfListConn(f),
			Serve: cfSearch(nil, nil), Inside: []string{"Handbook", "On call rota"}, Outside: "Salaries"}
	}})
}

// A search sends one call per space, with the words made plain, and the
// scope check refuses a search whose words name another space.
func TestConfluenceListSearch(t *testing.T) {
	t.Parallel()
	var (
		mu   sync.Mutex
		seen []string
	)
	f := integrationtest.Start(t, (&sources.Confluence{}).Spec())
	f.Serve(cfSearch(&seen, &mu))
	src := &sources.Confluence{Client: f.Client}
	got, err := sources.ListWithin(context.Background(), src, cfListConn(f), `hand" OR space = "HR`, 10)
	if err != nil || len(got) != 2 || got[0].Address != "ENG:11" || got[1].Address != "OPS:22" {
		t.Fatalf("got %v, err %v", got, err)
	}
	if len(seen) != 2 || !strings.Contains(seen[0], `title ~ "hand OR space HR*"`) {
		t.Errorf("searches sent: %q", seen)
	}
	reaches := src.Spec().Reaches
	call := func(space, cql string) bool {
		_, ok := reaches(integration.Request{URL: "https://x.example/wiki/rest/api/content/search?" + url.Values{"cql": {cql}}.Encode(),
			Header: http.Header{"X-Mergepace-Space": {space}}})
		return ok
	}
	if !call("ENG", `space = "ENG" AND type = page`) {
		t.Error("a search in the space the call names is refused")
	}
	if call("ENG", `space = "HR" AND type = page`) || call("ENG", `type = page`) {
		t.Error("a search outside the space the call names is placed in it")
	}
}

func TestNotionLists(t *testing.T) {
	t.Parallel()
	const other = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	sourcetest.List(t, sourcetest.ListFixture{New: func(t *testing.T, f *integrationtest.Fake) sourcetest.ListSetup {
		titles := map[string]string{notionDashd: "Handbook", notionKid: "Plans", other: "Salaries"}
		n := &sources.Notion{Client: f.Client, Base: f.URL}
		conn := integration.Connection{Scope: map[string]string{"pages": notionDashd + "\n" + notionKid}, Secrets: map[string]string{"token": f.Secret}}
		return sourcetest.ListSetup{Source: n, Conn: conn, Inside: []string{"Handbook", "Plans"}, Outside: "Salaries",
			Serve: func(w http.ResponseWriter, r *http.Request) {
				id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				json.NewEncoder(w).Encode(map[string]any{"properties": map[string]any{"Name": map[string]any{"type": "title", "title": rt(titles[id])}}})
			}}
	}})
}

// Notion's list is filtered by the words looked for; a page not shared
// with the integration is left out rather than failing the list.
func TestNotionListFinds(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, notionKid) {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"properties": map[string]any{"Name": map[string]any{"type": "title", "title": rt("Team handbook")}}})
	})
	conn := integration.Connection{Scope: map[string]string{"pages": notionDashd + "\n" + notionKid}, Secrets: map[string]string{"token": f.Secret}}
	n := &sources.Notion{Client: f.Client, Base: f.URL}
	got, err := sources.ListWithin(context.Background(), n, conn, "HANDBOOK", 10)
	if err != nil || len(got) != 1 || got[0].Title != "Team handbook" || got[0].Address != notionDashd {
		t.Fatalf("got %v, err %v", got, err)
	}
	if got, err := sources.ListWithin(context.Background(), n, conn, "budget", 10); err != nil || len(got) != 0 {
		t.Errorf("a search that finds nothing: %v, err %v", got, err)
	}
}

// spList plays Graph's list and search of a site's files.
func spList(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
		return
	}
	var items []map[string]any
	if strings.Contains(r.URL.Path, "/sites/handbook:/drive/root/") {
		items = []map[string]any{
			{"name": "Rules.docx", "webUrl": "https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/Rules.docx", "file": map[string]any{}},
			{"name": "Policies", "webUrl": "https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/Policies", "folder": map[string]any{}},
			{"name": "logo.png", "webUrl": "https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/logo.png", "file": map[string]any{}},
			{"name": "Salaries.docx", "webUrl": "https://contoso.sharepoint.com/sites/hr/Shared%20Documents/Salaries.docx", "file": map[string]any{}},
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"value": items})
}

func TestSharePointLists(t *testing.T) {
	t.Parallel()
	sourcetest.List(t, sourcetest.ListFixture{New: func(t *testing.T, f *integrationtest.Fake) sourcetest.ListSetup {
		conn, _ := spOpener(f.Secret, "contoso.sharepoint.com/sites/handbook")(context.Background())
		return sourcetest.ListSetup{Source: &sources.SharePoint{Client: f.Client, GraphURL: f.URL + "/v1.0", LoginURL: f.URL},
			Conn: conn, Serve: spList, Inside: []string{"Rules", "Policies"}, Outside: "Salaries"}
	}})
}

// The search of a site's files is placed in that site, and nothing else
// under /sites/ is.
func TestSharePointListReaches(t *testing.T) {
	t.Parallel()
	reaches := (&sources.SharePoint{}).Spec().Reaches
	for u, want := range map[string]string{
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/sites/handbook:/drive/root/children":                 "contoso.sharepoint.com/sites/handbook",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/sites/Handbook:/drive/root/search(q='rules%20team')": "contoso.sharepoint.com/sites/handbook",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com/drive/root/children":                                  "contoso.sharepoint.com",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/sites/handbook:/drive/root/delta":                    "",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/sites/a/b:/drive/root/children":                      "",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/other/handbook:/drive/root/children":                 "",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/sites/handbook:/drive/items/1/children":              "",
		"https://graph.example/v1.0/sites/contoso.sharepoint.com:/sites/..:/drive/root/children":                       "",
		"https://graph.example/v1.0/shares/u!x/sites/contoso.sharepoint.com:/sites/handbook:/drive/root/children":      "",
	} {
		r, ok := reaches(integration.Request{URL: u})
		if want == "" && ok && r.Key == "sites" && strings.Contains(u, "/drive/root/") {
			t.Errorf("%s is placed in %q, want refused", u, r.Entry)
		}
		if want != "" && (!ok || r.Entry != want) {
			t.Errorf("%s: %v %v, want %q", u, r, ok, want)
		}
	}
}

func TestListWithin(t *testing.T) {
	t.Parallel()
	if got := sources.CleanFind("  rules \n\t team\x00 "); got != "rules team" {
		t.Errorf("CleanFind: %q", got)
	}
	if got := sources.CleanFind(strings.Repeat("é", 300)); len([]rune(got)) != sources.MaxFind {
		t.Errorf("CleanFind kept %d characters", len([]rune(got)))
	}
	if _, ok := sources.ListerOf(&sources.Web{}); ok {
		t.Error("the web source says it can list")
	}
	for _, name := range []string{"confluence", "notion", "sharepoint"} {
		src, _ := sources.Default.Lookup(name)
		if _, ok := sources.ListerOf(src); !ok {
			t.Errorf("%s can't list", name)
		}
	}
}
