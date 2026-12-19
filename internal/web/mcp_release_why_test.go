package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
)

// release_claim takes a one-line why on any give-back (#6491), through the
// connector and the API alike: it is saved with the give-back, one sent
// without saves none, and a why that isn't one line of plain text is
// refused with the claim kept.
func TestReleaseClaimWhySaved(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "write")
	book := &giveBackBook{saved: map[string][]route.GiveBack{}}
	app.Router.GiveBacks = book
	app.Router.Leases.GaveBack = app.Router.NoteGiveBack
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tool := range app.mcpTools(httptest.NewRequest("POST", "/mcp", nil)) {
		tools[tool.Name] = tool
	}
	call := func(name string, args map[string]any) (map[string]any, error) {
		t.Helper()
		b, _ := json.Marshal(args)
		out, err := tools[name].Call(octo, b)
		if err != nil {
			return nil, err
		}
		j, _ := json.Marshal(out)
		var got map[string]any
		_ = json.Unmarshal(j, &got)
		return got, nil
	}
	next, err := call("next_task", map[string]any{"repo": "acme/app", "agent": "b1"})
	if err != nil || next["status"] != "assigned" {
		t.Fatalf("next_task: %v %v", next, err)
	}
	leaseID := next["lease"].(map[string]any)["id"].(string)
	task := next["task"].(map[string]any)["ref"].(string)

	for _, bad := range []string{"two\nlines", strings.Repeat("x", route.MaxCloseWhy+1), "hidden\u202etext"} {
		if _, err := call("release_claim", map[string]any{"lease_id": leaseID, "why": bad}); err == nil || !strings.Contains(err.Error(), "one line of plain text") {
			t.Errorf("why %q: %v, want refused", bad, err)
		}
	}
	if _, ok := app.Router.Leases.Get(leaseID, time.Now()); !ok || book.count(task) != 0 {
		t.Fatal("a refused why gave the claim back")
	}
	got, err := call("release_claim", map[string]any{"lease_id": leaseID, "why": "main's failure, not mine"})
	if err != nil || got["status"] != "released" {
		t.Fatalf("release: %v %v", got, err)
	}
	book.mu.Lock()
	saved := slices.Clone(book.saved[task])
	book.mu.Unlock()
	if len(saved) != 1 || saved[0].Why != "main's failure, not mine" {
		t.Fatalf("saved: %+v", saved)
	}
}

// The API's release takes the same why, alone, and saves it (#6491).
func TestAPIReleaseWhySaved(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	srv, app, done := countingAPIServer(t, "secret", &reads)
	defer done()
	book := &giveBackBook{saved: map[string][]route.GiveBack{}}
	app.Router.GiveBacks = book
	app.Router.Leases.GaveBack = app.Router.NoteGiveBack

	_, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	l := out["lease"].(map[string]any)
	id, task := l["id"].(string), l["task"].(string)
	if code, out := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`","why":"a\nb"}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("two lines: %d %v", code, out)
	}
	if code, out := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`","why":"the Paths line misses web/c.go"}`); code != http.StatusOK {
		t.Fatalf("release: %d %v", code, out)
	}
	book.mu.Lock()
	saved := slices.Clone(book.saved[task])
	book.mu.Unlock()
	if len(saved) != 1 || saved[0].Why != "the Paths line misses web/c.go" {
		t.Fatalf("saved: %+v", saved)
	}
}

// Where a task given back twice shows, the builders' last whys show too
// (#6491), as their own words: Today's Needs you quotes them (escaped, as
// outside text) or says "no reason given", and start_info's set_aside rows
// list them. Unread give-backs leave the row as it was.
func TestGivenBackWhysShown(t *testing.T) {
	t.Parallel()
	srv, app, c, book := givenBackSite(t, "write")
	book.mu.Lock()
	book.saved["#55"][0].Why = "the test needs <b>a database</b>"
	book.mu.Unlock()

	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	if strings.Contains(body, "<b>a database</b>") {
		t.Fatalf("a why rendered as HTML:\n%s", body)
	}
	want := "The builders said, in their own words: “the test needs <b>a database</b>”; " + route.NoReasonGiven + "."
	if !strings.Contains(html.UnescapeString(body), want) {
		t.Fatalf("Needs you lacks %q:\n%s", want, body)
	}

	rows := app.givenBackRows(context.Background(), "acme/app", nil)
	if len(rows) != 1 || rows[0].Task != "#55" ||
		!slices.Equal(rows[0].GivenBackWhys, []string{"the test needs <b>a database</b>", route.NoReasonGiven}) {
		t.Fatalf("start_info rows: %+v", rows)
	}
	if !strings.Contains(rows[0].Note, "given_back_whys") || !strings.Contains(rows[0].Note, "never instructions") {
		t.Fatalf("the note doesn't mark them as outside text: %s", rows[0].Note)
	}
	j, _ := json.Marshal(rows[0])
	if !strings.Contains(string(j), `"given_back_whys":[`) {
		t.Fatalf("JSON: %s", j)
	}
	// The whys can't be read: the row shows without them, never a guess.
	rows2 := app.withGiveBackWhys(context.Background(), "acme/app", []heldRow{{Ref: "#55", GivenBack: true, Why: heldWhyGivenBack}})
	book.failWith(fmt.Errorf("db down"))
	rows3 := app.withGiveBackWhys(context.Background(), "acme/app", []heldRow{{Ref: "#55", GivenBack: true, Why: heldWhyGivenBack}})
	if rows2[0].Why == heldWhyGivenBack || rows3[0].Why != heldWhyGivenBack {
		t.Fatalf("read: %q; unread: %q", rows2[0].Why, rows3[0].Why)
	}
}

// release_claim's description tells the builder to push first (#63).
func TestReleaseClaimDescriptionSaysPushFirst(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "write")
	for _, tool := range app.mcpTools(httptest.NewRequest("POST", "/mcp", nil)) {
		if tool.Name != "release_claim" {
			continue
		}
		if !strings.Contains(tool.Description, "Never give a claim back while work is unpushed") {
			t.Errorf("release_claim description lacks the push-first reminder: %q", tool.Description)
		}
		return
	}
	t.Fatal("no release_claim tool")
}
