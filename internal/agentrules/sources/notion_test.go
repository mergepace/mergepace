package sources_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	notionPage  = "0123456789abcdef0123456789abcdef"
	notionDashd = "01234567-89ab-cdef-0123-456789abcdef"
	notionKid   = "fedcba98-7654-3210-fedc-ba9876543210"
)

// notionOn is a Notion source pointed at the fake, reading through a
// connection whose pages are scope (one per line) and whose token is the
// fake's secret.
func notionOn(f *integrationtest.Fake, scope ...string) *sources.Notion {
	conn := integration.Connection{
		Scope:   map[string]string{"pages": strings.Join(scope, "\n")},
		Secrets: map[string]string{"token": f.Secret},
	}
	return &sources.Notion{Client: f.Client, Base: f.URL,
		Connection: func(context.Context) (integration.Connection, error) { return conn, nil }}
}

// rt is rich text of one plain run.
func rt(s string) []map[string]any { return []map[string]any{{"plain_text": s}} }

// block is a Notion block of a type with content.
func block(typ string, content map[string]any, kids bool) map[string]any {
	return map[string]any{"id": bid(typ), "type": typ, "has_children": kids, typ: content}
}

// bid is a block's ID in the form Notion sends: a dashed UUID.
func bid(typ string) string {
	sum := sha256.Sum256([]byte(typ))
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// pageBody is the fake's answer for a page and for its blocks at once (the
// conformance fake answers every address the same way): the page's fields
// and a list holding one paragraph with text. The edit time follows the text.
func pageBody(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	b, _ := json.Marshal(map[string]any{
		"last_edited_time": "t-" + hex.EncodeToString(sum[:4]),
		"properties":       map[string]any{"Name": map[string]any{"type": "title", "title": rt("Handbook")}},
		"results":          []any{block("paragraph", map[string]any{"rich_text": rt(text)}, false)},
		"has_more":         false,
	})
	return b
}

func TestNotionConformance(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "not a page", "http://www.notion.so/Handbook-" + notionPage, "https://example.com/Handbook-" + notionPage,
			"https://www.notion.so/Handbook", "https://u:p@www.notion.so/Handbook-" + notionPage, "0123"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			return sourcetest.Setup{
				Source:  notionOn(f, notionDashd),
				Address: notionPage,
				Render:  func(text string) (string, []byte) { return "application/json", pageBody(text) },
			}
		},
	})
}

func TestNotionRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("notion")
	if !ok {
		t.Fatal("the notion source isn't registered")
	}
	spec := src.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Title != "Notion" || src.Changes() != sources.ChangesDaily {
		t.Errorf("title %q, changes %q", spec.Title, src.Changes())
	}
	if _, err := src.Read(context.Background(), notionPage); err == nil || !strings.Contains(err.Error(), "isn't connected") {
		t.Errorf("a read with no connection: %v", err)
	}
	if sources.Readable(src) {
		t.Error("the registered source has no connection and must not be readable")
	}
}

func TestNotionAddresses(t *testing.T) {
	t.Parallel()
	n := &sources.Notion{}
	for _, a := range []string{notionPage, notionDashd, strings.ToUpper(notionPage),
		"https://www.notion.so/Handbook-" + notionPage + "?pvs=4", "https://notion.so/ws/Team-Rules-" + notionPage + "#frag",
		"https://app.notion.com/p/Handbook-" + notionPage + "?pvs=4", "https://app.notion.com/p/Plans-" + strings.ReplaceAll(notionKid, "-", "") + "?p=" + notionPage,
		"https://acme.notion.site/" + notionPage, notionPage + "+", "https://www.notion.so/Handbook-" + notionPage + " +"} {
		if err := n.Check(a); err != nil {
			t.Errorf("Check(%q) = %v", a, err)
		}
	}
}

// notionFake serves a small workspace: the named page, with every kind of
// block, a child page, and a page that is shared with nobody.
func notionFake(t *testing.T, f *integrationtest.Fake, seen *[]string) {
	t.Helper()
	cell := func(s string) []any { return []any{rt(s)} }
	kids := map[string][]any{
		"/v1/blocks/" + notionDashd + "/children": {
			block("heading_1", map[string]any{"rich_text": rt("Rules")}, false),
			block("paragraph", map[string]any{"rich_text": []any{
				map[string]any{"plain_text": "Be "}, map[string]any{"plain_text": "kind", "annotations": map[string]any{"bold": true}},
				map[string]any{"plain_text": " here", "href": "https://example.com/x"}}}, false),
			block("bulleted_list_item", map[string]any{"rich_text": rt("first")}, true),
			block("numbered_list_item", map[string]any{"rich_text": rt("one")}, false),
			block("numbered_list_item", map[string]any{"rich_text": rt("two")}, false),
			block("to_do", map[string]any{"rich_text": rt("ship"), "checked": true}, false),
			block("code", map[string]any{"rich_text": rt("go test ./..."), "language": "bash"}, false),
			block("image", map[string]any{"caption": rt("a secret picture")}, false),
			map[string]any{"id": bid("table"), "type": "table", "has_children": true, "table": map[string]any{"has_column_header": true}},
			map[string]any{"id": kidID(), "type": "child_page", "child_page": map[string]any{"title": "Details"}},
		},
		"/v1/blocks/" + bid("bulleted_list_item") + "/children": {
			block("bulleted_list_item", map[string]any{"rich_text": rt("nested")}, false),
			block("code", map[string]any{"rich_text": rt("make\nmake test"), "language": "sh"}, false),
		},
		"/v1/blocks/" + bid("table") + "/children": {
			map[string]any{"id": "r1", "type": "table_row", "table_row": map[string]any{"cells": []any{rt("Name"), rt("Role")}}},
			map[string]any{"id": "r2", "type": "table_row", "table_row": map[string]any{"cells": []any{rt("Ann"), rt("a|b")}}},
		},
	}
	_ = cell
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Notion-Version")+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/pages/"+notionDashd:
			json.NewEncoder(w).Encode(map[string]any{"last_edited_time": "2026-11-20T10:00:00.000Z",
				"properties": map[string]any{"Name": map[string]any{"type": "title", "title": rt("Team rules")}}})
		case r.URL.Path == "/v1/pages/"+notionKid:
			json.NewEncoder(w).Encode(map[string]any{"last_edited_time": "2026-11-21T10:00:00.000Z",
				"parent":     map[string]any{"type": "page_id", "page_id": notionDashd},
				"properties": map[string]any{"title": map[string]any{"type": "title", "title": rt("Details")}}})
		case notionStrangers[strings.TrimPrefix(r.URL.Path, "/v1/pages/")] != nil:
			page := map[string]any{"last_edited_time": "2026-11-22T10:00:00.000Z",
				"properties": map[string]any{"title": map[string]any{"type": "title", "title": rt("Elsewhere")}}}
			if p := notionStrangers[strings.TrimPrefix(r.URL.Path, "/v1/pages/")]; len(p) > 0 {
				page["parent"] = p
			}
			json.NewEncoder(w).Encode(page)
		case strings.HasPrefix(r.URL.Path, "/v1/blocks/") && notionStrangers[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/blocks/"), "/children")] != nil:
			json.NewEncoder(w).Encode(map[string]any{"results": []any{block("paragraph", map[string]any{"rich_text": rt("not yours")}, false)}})
		case r.URL.Path == "/v1/blocks/"+notionKid+"/children":
			json.NewEncoder(w).Encode(map[string]any{"results": []any{block("paragraph", map[string]any{"rich_text": rt("child text")}, false)}})
		case kids[r.URL.Path] != nil:
			json.NewEncoder(w).Encode(map[string]any{"results": kids[r.URL.Path], "has_more": false})
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"code":"object_not_found","message":"Could not find page; share it with your integration"}`))
		}
	})
}

func kidID() string { return notionKid }

// notionStrangers are pages the token can see that aren't child pages of
// the named page, each with the parent Notion gives it: another page, a
// block, the workspace, a parent with no page, and none at all (empty).
var notionStrangers = map[string]map[string]any{
	"aaaaaaaa-0000-0000-0000-000000000001": map[string]any{"type": "page_id", "page_id": "bbbbbbbb-0000-0000-0000-000000000002"},
	"aaaaaaaa-0000-0000-0000-000000000002": map[string]any{"type": "block_id", "block_id": notionDashd},
	"aaaaaaaa-0000-0000-0000-000000000003": map[string]any{"type": "workspace", "workspace": true},
	"aaaaaaaa-0000-0000-0000-000000000004": map[string]any{"type": "page_id"},
	"aaaaaaaa-0000-0000-0000-000000000005": {},
}

func TestNotionReadsAsMarkdown(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	var seen []string
	notionFake(t, f, &seen)
	n := notionOn(f, notionDashd)
	// The read runs under a guard whose scope holds the page, so every call
	// (the page, its blocks, the nested list and the table) is placed in it.
	scope := &integration.Guard{Spec: n.Spec(), Scope: map[string]string{"pages": notionDashd}, Name: "Notion", Test: true}
	doc, err := sources.Fetch(integration.WithGuard(context.Background(), scope), n, "https://www.notion.so/Team-rules-"+notionPage)
	if err != nil {
		t.Fatal(err)
	}
	// The code block in the list keeps the list's indent on every line.
	want := "# Rules\n\nBe **kind**[ here](https://example.com/x)\n\n- first\n  - nested\n  ```sh\n  make\n  make test\n  ```\n\n1. one\n2. two\n- [x] ship\n" +
		"```bash\ngo test ./...\n```\n\n| Name | Role |\n| --- | --- |\n| Ann | a\\|b |\n\nChild page: Details"
	// "kind" and " here" are runs of one paragraph: bold, then a link.
	want = strings.Replace(want, "Be **kind**[ here](https://example.com/x)", "Be **kind** [here](https://example.com/x)", 1)
	if doc.Text != want {
		t.Errorf("text:\n%q\nwant:\n%q", doc.Text, want)
	}
	if doc.Title != "Team rules" {
		t.Errorf("title %q", doc.Title)
	}
	if doc.Version != "2026-11-20T10:00:00.000Z" {
		t.Errorf("version %q: want the page's last edited time", doc.Version)
	}
	if strings.Contains(doc.Text, "secret picture") {
		t.Error("an image's caption was kept")
	}
	for _, s := range seen {
		if !strings.HasPrefix(s, "GET ") || !strings.Contains(s, "2022-06-28 Bearer ") {
			t.Errorf("a call that isn't a versioned, signed-in read: %q", s)
		}
	}
	for _, s := range seen {
		if strings.Contains(s, "search") {
			t.Errorf("Mergepace searched the account: %q", s)
		}
	}
}

// A "+" after the address reads the page's child pages too, each inside the
// scope of the page it was found under; a child on its own is not in scope.
func TestNotionFolder(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	var seen []string
	notionFake(t, f, &seen)
	n := notionOn(f, notionDashd)
	scope := &integration.Guard{Spec: n.Spec(), Scope: map[string]string{"pages": notionDashd}, Name: "Notion", Test: true}
	ctx := integration.WithGuard(context.Background(), scope)
	doc, err := sources.Fetch(ctx, n, notionPage+"+")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Text, "\n\n## Details\n\nchild text") || !strings.Contains(doc.Text, "# Rules") {
		t.Errorf("text:\n%s", doc.Text)
	}
	if want := "2026-11-20T10:00:00.000Z;" + notionKid + "=2026-11-21T10:00:00.000Z"; doc.Version != want {
		t.Errorf("version %q, want %q", doc.Version, want)
	}
	for _, s := range seen {
		if strings.Contains(s, "/v1/pages/"+bid("table")) || strings.Contains(s, "/v1/pages/"+bid("image")) {
			t.Errorf("a block that isn't a child page was read as one: %q", s)
		}
	}
	// With no +, the child is not read.
	seen = nil
	if _, err := sources.Fetch(ctx, n, notionPage); err != nil {
		t.Fatal(err)
	}
	for _, s := range seen {
		if strings.Contains(s, "/v1/pages/"+notionKid) {
			t.Errorf("a child page was read without a +: %q", s)
		}
	}
	// A child on its own, or another page, is not one of the connection's.
	for _, a := range []string{notionKid, "ffffffff-ffff-ffff-ffff-ffffffffffff", notionKid + "+"} {
		seen = nil
		if _, err := n.Read(ctx, a); err == nil || !strings.Contains(err.Error(), "isn't one this connection may read") {
			t.Errorf("Read(%s) outside the connection's pages: %v", a, err)
		}
		if len(seen) != 0 {
			t.Errorf("a page outside the pages made calls: %v", seen)
		}
	}
	// The scope is also held by the guard: a call for a page it doesn't list
	// is refused even from a connection that lists it.
	wide := notionOn(f, notionDashd, notionKid)
	if _, err := wide.Read(ctx, notionKid); !errors.Is(err, integration.ErrOutOfScope) {
		t.Errorf("a page outside the guard's scope: %v", err)
	}
}

// A "+" reads at most 50 child pages and says so when there were more.
func TestNotionFolderCapsAtFifty(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	kid := func(i int) string { return fmt.Sprintf("cccccccc-0000-0000-0000-%012d", i) }
	var list []any
	for i := range 60 {
		list = append(list, map[string]any{"id": kid(i), "type": "child_page", "child_page": map[string]any{"title": "K"}})
	}
	reads := 0
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch id := strings.TrimPrefix(r.URL.Path, "/v1/pages/"); {
		case id == notionDashd:
			json.NewEncoder(w).Encode(map[string]any{"properties": map[string]any{}})
		case strings.HasPrefix(id, "cccccccc-"):
			reads++
			json.NewEncoder(w).Encode(map[string]any{"parent": map[string]any{"type": "page_id", "page_id": notionDashd}})
		case r.URL.Path == "/v1/blocks/"+notionDashd+"/children":
			json.NewEncoder(w).Encode(map[string]any{"results": list})
		default:
			json.NewEncoder(w).Encode(map[string]any{"results": []any{block("paragraph", map[string]any{"rich_text": rt("kid")}, false)}})
		}
	})
	n := notionOn(f, notionDashd)
	doc, err := n.Read(context.Background(), notionPage+"+")
	if err != nil {
		t.Fatal(err)
	}
	if reads != sources.MaxFolderDocs || !strings.Contains(doc.Text, "Read the first 50 of 60") {
		t.Errorf("%d child pages read; text ends %q", reads, doc.Text[max(0, len(doc.Text)-80):])
	}
}

// A page Notion lists as a child is read only when the page itself says
// the folder's page is its parent. Any other page the token can see, or one
// whose parent can't be told, is refused before its text is read.
func TestNotionFolderRefusesAPageNotUnderTheParent(t *testing.T) {
	t.Parallel()
	for id, parent := range notionStrangers {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			f := integrationtest.Start(t, (&sources.Notion{}).Spec())
			var textRead bool
			f.Serve(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/pages/" + notionDashd:
					json.NewEncoder(w).Encode(map[string]any{"properties": map[string]any{}})
				case "/v1/blocks/" + notionDashd + "/children":
					json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{"id": id, "type": "child_page", "child_page": map[string]any{"title": "X"}}}})
				case "/v1/pages/" + id:
					page := map[string]any{"properties": map[string]any{}}
					if len(parent) > 0 {
						page["parent"] = parent
					}
					json.NewEncoder(w).Encode(page)
				default:
					textRead = true
					json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
				}
			})
			n := notionOn(f, notionDashd)
			doc, err := n.Read(context.Background(), notionPage+"+")
			if err == nil || !strings.Contains(err.Error(), "isn't a child page") {
				t.Errorf("Read = %+v, %v: want a refusal", doc, err)
			}
			if textRead {
				t.Error("a refused page's text was read")
			}
		})
	}
}

// A page is listed by the address people copy, and kept as the ID the scope
// check compares.
func TestNotionPagesAreSavedByID(t *testing.T) {
	t.Parallel()
	spec := (&sources.Notion{}).Spec()
	scope, err := spec.CheckScope(map[string]string{"pages": "https://app.notion.com/p/Handbook-" + notionPage + "\n" + strings.ToUpper(notionKid)})
	if err != nil || scope["pages"] != notionDashd+"\n"+notionKid {
		t.Errorf("saved %q, err %v", scope["pages"], err)
	}
	if _, err := spec.CheckScope(map[string]string{"pages": "https://example.com/Handbook"}); err == nil {
		t.Error("an address that isn't Notion's was saved")
	}
}

// Within says, with no call, whether a page is one of the connection's, and
// a page taken off the list is never read or served again.
func TestNotionWithin(t *testing.T) {
	t.Parallel()
	n := &sources.Notion{}
	conn := integration.Connection{Scope: map[string]string{"pages": notionKid + "\n" + notionDashd}}
	for _, a := range []string{notionPage, notionPage + "+", "https://www.notion.so/Handbook-" + notionPage, strings.ToUpper(notionDashd)} {
		if err := n.Within(conn, a); err != nil {
			t.Errorf("Within(%q) = %v", a, err)
		}
	}
	removed := integration.Connection{Scope: map[string]string{"pages": notionKid}}
	empty := integration.Connection{}
	for _, c := range []integration.Connection{removed, empty, {Scope: map[string]string{"pages": "garbage"}}} {
		if err := n.Within(c, notionPage); err == nil || !strings.Contains(err.Error(), "An admin can add it") {
			t.Errorf("Within(%v) = %v: want a refusal that says who can add it", c.Scope, err)
		}
	}
	if err := n.Within(conn, "not a page"); err == nil {
		t.Error("Within accepted an address that isn't a page")
	}
}

type notionStore struct{ c store.Connection }

func (s notionStore) LevelConnection(context.Context, string, string, string) (store.Connection, bool, error) {
	return s.c, true, nil
}

// What was read and saved is served only while the connection, as it is now,
// still lists the page: taking it off the list stops it at once.
func TestNotionServedOnlyWhileInTheConnection(t *testing.T) {
	t.Parallel()
	src, _ := sources.Default.Lookup("notion")
	th, ok := sources.ThroughOf(src)
	if !ok {
		t.Fatal("Notion doesn't read through a connection")
	}
	c := store.Connection{Scope: map[string]string{"pages": notionDashd}, MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed")}
	serves := func(c store.Connection) bool {
		g := docconnect.Gate{Store: notionStore{c}}
		return g.Serves(context.Background(), th, "ws", "acme/app", notionPage+"+")
	}
	if !serves(c) {
		t.Error("a page on the connection isn't served")
	}
	c.Scope = map[string]string{"pages": notionKid}
	if serves(c) {
		t.Error("a page removed from the connection is still served")
	}
}

// The connection's own test reads each of its pages, and says what to do
// when it lists none or has no token.
func TestNotionTest(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	var seen []string
	notionFake(t, f, &seen)
	n := &sources.Notion{Client: f.Client, Base: f.URL}
	good := integration.Connection{Scope: map[string]string{"pages": notionDashd}, Secrets: map[string]string{"token": f.Secret}}
	if msg, err := n.Test(context.Background(), good); err != nil || msg != "Read 1 of the connection's pages." {
		t.Errorf("Test = %q, %v", msg, err)
	}
	noPages := integration.Connection{Secrets: map[string]string{"token": f.Secret}}
	if _, err := n.Test(context.Background(), noPages); err == nil || !strings.Contains(err.Error(), "lists no pages") {
		t.Errorf("no pages: %v", err)
	}
	noToken := integration.Connection{Scope: map[string]string{"pages": notionDashd}}
	if _, err := n.Test(context.Background(), noToken); err == nil || !strings.Contains(err.Error(), "no token") {
		t.Errorf("no token: %v", err)
	}
	gone := integration.Connection{Scope: map[string]string{"pages": "ffffffff-ffff-ffff-ffff-ffffffffffff"}, Secrets: map[string]string{"token": f.Secret}}
	if _, err := n.Test(context.Background(), gone); err == nil || !strings.Contains(err.Error(), "Share it with the integration") {
		t.Errorf("a page nobody shared: %v", err)
	}
}

func TestNotionNotSharedSaysWhatToDo(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Notion{}).Spec())
	var seen []string
	notionFake(t, f, &seen)
	n := notionOn(f, "ffffffff-ffff-ffff-ffff-ffffffffffff")
	_, err := n.Read(context.Background(), "ffffffffffffffffffffffffffffffff")
	if err == nil || !strings.Contains(err.Error(), "Share it with the integration") {
		t.Fatalf("a page nobody shared: %v", err)
	}
	if strings.Contains(err.Error(), "object_not_found") || strings.Contains(err.Error(), f.Secret) {
		t.Errorf("the error holds Notion's answer or the token: %v", err)
	}
}

func TestNotionScopeEntries(t *testing.T) {
	t.Parallel()
	spec := (&sources.Notion{}).Spec()
	pages := spec.Scope[0]
	if err := pages.Validate(notionDashd + "\n\n" + notionKid); err != nil {
		t.Errorf("dashed lower-case IDs: %v", err)
	}
	// Any other form would never match a call's page, so it is refused at
	// save and the message gives the form to write.
	for _, v := range []string{notionPage, strings.ToUpper(notionDashd), "https://www.notion.so/Handbook-" + notionPage} {
		err := pages.Validate(v)
		if err == nil || !strings.Contains(err.Error(), notionDashd) {
			t.Errorf("Validate(%q) = %v: want a refusal naming %s", v, err, notionDashd)
		}
	}
	if err := pages.Validate("not a page"); err == nil {
		t.Error("a line that isn't a page was accepted")
	}
}
