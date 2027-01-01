package sources_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// placesOf lists what p's key can see, its calls checked as a try's are.
func placesOf(p sources.Placer, conn integration.Connection) ([]sources.PlaceSeen, error) {
	spec := p.Spec()
	spec.Reaches = func(r integration.Request) (integration.Reach, bool) { return integration.Reach{}, p.Listing(r) }
	return sources.PlacesOf(integration.WithGuard(context.Background(), &integration.Guard{Spec: spec, Test: true}), p, conn)
}

// A Notion key lists the pages it was given, newest first, without those in
// the trash; the same call is refused to a saved connection.
func TestNotionPlaces(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/search" || !strings.Contains(string(b), `"value":"page"`) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.Secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		page := func(id, title string, gone bool) map[string]any {
			return map[string]any{"id": id, "archived": gone, "properties": map[string]any{"title": map[string]any{"type": "title", "title": rt(title)}}}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": []any{page(notionDashd, "TEST Notion handbook", false), page(notionKid, "Old", true), page(notionDashd, "Twice", false)}})
	})
	n := &sources.Notion{Client: f.Client, Base: f.URL}
	conn := integration.Connection{Secrets: map[string]string{"token": f.Secret}}
	got, err := placesOf(n, conn)
	if err != nil || len(got) != 1 || got[0] != (sources.PlaceSeen{Entry: notionDashd, Title: "TEST Notion handbook"}) {
		t.Fatalf("places %+v, %v", got, err)
	}
	conn.Secrets["token"] = "another"
	if _, err := placesOf(n, conn); err == nil || !strings.Contains(err.Error(), "Notion refused the key") {
		t.Errorf("a wrong key: %v", err)
	}
	if _, ok := n.Spec().Reaches(integration.Request{Method: http.MethodPost, URL: f.URL + "/v1/search"}); ok {
		t.Error("a saved connection may search the account")
	}
}

// An account's spaces are listed, without people's own, on Atlassian's cloud
// and on a Confluence a team runs itself.
func TestConfluencePlaces(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Confluence{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		cloud := strings.HasPrefix(r.Header.Get("Authorization"), "Basic ")
		switch {
		case cloud && r.URL.Path == "/wiki/api/v2/spaces", !cloud && r.URL.Path == "/wiki/rest/api/space":
			w.Write([]byte(`{"results":[{"key":"ENG","name":"Engineering\nteam","type":"global"},{"key":"~7120","name":"Ann","type":"personal"},{"key":"OPS","type":"global"}]}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	c := &sources.Confluence{Client: f.Client}
	for _, email := range []string{"me@example.com", ""} {
		conn, _ := cfConn(f, email)(context.Background())
		got, err := placesOf(c, conn)
		if err != nil || len(got) != 2 || got[0] != (sources.PlaceSeen{Entry: "ENG", Title: "Engineering team"}) || got[1].Title != "OPS" {
			t.Errorf("email %q: %+v, %v", email, got, err)
		}
	}
	conn, _ := cfConn(f, "me@example.com")(context.Background())
	conn.Options["url"] = f.URL + "/elsewhere"
	if _, err := placesOf(c, conn); err == nil || !strings.Contains(err.Error(), "refused the email and key") {
		t.Errorf("refused: %v", err)
	}
	if _, ok := c.Spec().Reaches(integration.Request{URL: f.URL + "/wiki/api/v2/spaces?limit=100", Header: http.Header{"X-Mergepace-Space": {"ENG"}}}); ok {
		t.Error("a saved connection may list every space")
	}
}
