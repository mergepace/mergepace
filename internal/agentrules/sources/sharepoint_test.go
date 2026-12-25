package sources_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

const (
	spDoc    = "https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/Rules.docx"
	spFolder = "https://contoso.sharepoint.com/sites/handbook/Shared%20Documents"
	spPage   = "https://contoso.sharepoint.com/sites/handbook/SitePages/Home.aspx"
)

// docxOf builds a Word file whose body is the given w:body XML.
func docxOf(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("word/document.xml")
	w.Write([]byte(`<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + body + `</w:body></w:document>`))
	c, _ := zw.Create("word/comments.xml")
	c.Write([]byte(`<w:comments xmlns:w="x"><w:comment><w:p><w:r><w:t>COMMENTTEXT</w:t></w:r></w:p></w:comment></w:comments>`))
	zw.Close()
	return buf.Bytes()
}

func para(text string) string { return `<w:p><w:r><w:t>` + text + `</w:t></w:r></w:p>` }

// graph plays Microsoft: the sign-in and Graph. Items are keyed by the
// address their share id names.
type graph struct {
	base   string // the fake's address
	t      *testing.T
	tokens atomic.Int32
	items  map[string]gItem
	drive  map[string][]byte // download path -> bytes
}

type gItem struct {
	name, etag string
	folder     bool
	kids       []string // addresses
	download   string
	canvas     string
	title      string
}

func (g *graph) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
			g.tokens.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
			return
		case strings.HasSuffix(r.URL.Path, "/_layouts/15/download.aspx"):
			if r.Header.Get("Authorization") != "" {
				g.t.Error("the sign-in token went to the download address")
			}
			w.Write(g.drive[r.URL.Query().Get("id")])
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, rest, _ := strings.Cut(r.URL.Path, "/shares/")
		id, tail, _ := strings.Cut(rest, "/")
		raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(id, "u!"))
		addr, _, _ := strings.Cut(string(raw), "?")
		it, ok := g.items[addr]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch tail {
		case "driveItem":
			o := map[string]any{"name": it.name, "eTag": it.etag, "webUrl": addr, "@microsoft.graph.downloadUrl": g.dl(it)}
			if it.folder {
				o["folder"] = map[string]any{}
			} else {
				o["file"] = map[string]any{}
			}
			json.NewEncoder(w).Encode(o)
		case "driveItem/children":
			var kids []map[string]any
			for _, k := range it.kids {
				c := g.items[k]
				kids = append(kids, map[string]any{"name": c.name, "eTag": c.etag, "webUrl": k, "file": map[string]any{}, "@microsoft.graph.downloadUrl": g.dl(c)})
			}
			json.NewEncoder(w).Encode(map[string]any{"value": kids})
		case "listItem":
			json.NewEncoder(w).Encode(map[string]any{"fields": map[string]any{"Title": it.title, "CanvasContent1": it.canvas}})
		default:
			http.NotFound(w, r)
		}
	}
}

// dl is the download address Graph gives for an item.
func (g *graph) dl(it gItem) string {
	if it.download == "" {
		return ""
	}
	return g.base + "/sites/handbook/_layouts/15/download.aspx?id=" + it.download
}

func newGraph(t *testing.T, base string) *graph {
	return &graph{base: base, t: t, items: map[string]gItem{}, drive: map[string][]byte{}}
}

func (g *graph) source(f *integrationtest.Fake) *sources.SharePoint {
	return &sources.SharePoint{
		Client: f.Client, GraphURL: f.URL + "/v1.0", LoginURL: f.URL,
		Connection: spOpener(f.Secret, "contoso.sharepoint.com/sites/handbook\ncontoso.sharepoint.com/sites/finance"),
	}
}

// spOpener opens a connection of the Entra app with the sites given.
func spOpener(secret, sites string) sources.Opener {
	return func(context.Context) (integration.Connection, error) {
		return integration.Connection{
			Options: map[string]string{"tenant": "contoso-tenant", "client_id": "app-1"},
			Secrets: map[string]string{"client_secret": secret},
			Scope:   map[string]string{"sites": sites},
		}, nil
	}
}

func TestSharePointConformance(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "not an address", "http://contoso.sharepoint.com/a.docx", "https://example.com/a.docx",
			"https://sharepoint.com.example.com/a.docx", "https://user:pw@contoso.sharepoint.com/a.docx",
			"https://contoso.sharepoint.com/sites/handbook/../finance/Budget.docx",
			"https://contoso.sharepoint.com/sites/handbook/%2e%2e/finance/Budget.docx",
			"https://contoso.sharepoint.com/sites/handbook/%2E./finance/Budget.docx",
			`https://contoso.sharepoint.com/sites/handbook\..\finance\Budget.docx`,
			"https://contoso.sharepoint.com/sites/handbook%2f..%2ffinance/Budget.docx",
			"https://contoso.sharepoint.com/sites/handbook/%5c../Budget.docx",
			"https://contoso.sharepoint.com/sites/handbook/a%00.docx"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			g := newGraph(t, f.URL)
			return sourcetest.Setup{
				Source:  g.source(f),
				Address: spDoc + "?m=" + f.Marker,
				Serve: func(text string) http.HandlerFunc {
					g.items[spDoc] = gItem{name: "Rules.docx", etag: `"` + sources.VersionOf(text)[:12] + `"`, download: "rules"}
					g.drive["rules"] = docxOf(t, para(text))
					return g.handler()
				},
			}
		},
	})
}

func TestSharePointRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("sharepoint")
	if !ok {
		t.Fatal("the sharepoint source isn't registered")
	}
	spec := src.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Title != "SharePoint and OneDrive" || len(spec.Secrets) != 1 || len(spec.Scope) != 1 {
		t.Errorf("spec %+v", spec)
	}
	if src.Changes() != sources.ChangesDaily {
		t.Errorf("Changes() = %q, want daily without notifications", src.Changes())
	}
	if (&sources.SharePoint{Notifications: true}).Changes() != sources.ChangesEvent {
		t.Error("with notifications set up, changes come as events")
	}
	// Not connected: a plain way forward, and no call.
	_, err := sources.Fetch(context.Background(), src, spDoc)
	if err == nil || !strings.Contains(err.Error(), "isn't connected") {
		t.Errorf("an unconnected source said %v", err)
	}
}

// The version is the item's eTag, and a Word file is read as Markdown with
// headings, lists and tables kept and images and comments dropped.
func TestSharePointReadsWord(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	body := `<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Rules</w:t></w:r></w:p>` +
		para("Be kind &amp; clear.") +
		`<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/></w:numPr></w:pPr><w:r><w:t>First</w:t></w:r></w:p>` +
		`<w:p><w:pPr><w:numPr><w:ilvl w:val="1"/></w:numPr></w:pPr><w:r><w:t>Nested</w:t></w:r></w:p>` +
		`<w:p><w:r><w:drawing><wp:inline><w:p><w:r><w:t>IMAGETEXT</w:t></w:r></w:p></wp:inline></w:drawing></w:r></w:p>` +
		`<w:p><w:r><w:t>Kept</w:t></w:r><w:del><w:r><w:delText>DELETED</w:delText></w:r></w:del></w:p>` +
		`<w:tbl><w:tr><w:tc>` + para("Name") + `</w:tc><w:tc>` + para("Role") + `</w:tc></w:tr>` +
		`<w:tr><w:tc>` + para("Ann") + `</w:tc><w:tc>` + para("a|b") + `</w:tc></w:tr></w:tbl>`
	body += `<w:p><w:pPr><w:numPr><w:numId w:val="0"/></w:numPr></w:pPr><w:r><w:t>Not a list</w:t></w:r></w:p>`
	body = strings.Replace(body, "<w:drawing>", `<w:drawing xmlns:wp="x">`, 1)
	g.items[spDoc] = gItem{name: "Rules.docx", etag: `"etag-1"`, download: "rules"}
	g.drive["rules"] = docxOf(t, body)
	f.Serve(g.handler())
	src := g.source(f)
	src.GraphURL, src.LoginURL = f.URL+"/v1.0", f.URL

	d, err := sources.Fetch(context.Background(), src, spDoc)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Rules\n\nBe kind & clear.\n\n- First\n  - Nested\n\nKept\n\n| Name | Role |\n| --- | --- |\n| Ann | a\\|b |\n\nNot a list"
	if d.Text != want {
		t.Errorf("text\n%q\nwant\n%q", d.Text, want)
	}
	for _, bad := range []string{"IMAGETEXT", "DELETED", "COMMENTTEXT"} {
		if strings.Contains(d.Text, bad) {
			t.Errorf("text holds %q", bad)
		}
	}
	if d.Version != `"etag-1"` || d.Title != "Rules" {
		t.Errorf("version %q, title %q: want the eTag and the name", d.Version, d.Title)
	}
	// A second read signs in once more only when the token ran out.
	if _, err := sources.Fetch(context.Background(), src, spDoc); err != nil {
		t.Fatal(err)
	}
	if n := g.tokens.Load(); n != 1 {
		t.Errorf("signed in %d times for two reads, want 1", n)
	}
}

func TestSharePointReadsPageAndText(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	canvas := `[{"controlType":4,"innerHTML":"<h2>Welcome</h2><p>Hello <b>team</b></p>"},{"controlType":3,"webPartData":{"title":"Docs"}},{"innerHTML":"<ul><li>One</li></ul>"}]`
	g.items[spPage] = gItem{name: "Home.aspx", etag: `"p1"`, title: "Home page", canvas: canvas}
	notes := "https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/notes.txt"
	g.items[notes] = gItem{name: "notes.txt", etag: `"n1"`, download: "notes"}
	g.drive["notes"] = []byte("  plain notes \n")
	f.Serve(g.handler())
	src := g.source(f)

	d, err := sources.Fetch(context.Background(), src, spPage)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "Home page" || d.Text != "## Welcome\n\nHello team\n\n- One" || d.Version != `"p1"` {
		t.Errorf("page: %+v", d)
	}
	d, err = sources.Fetch(context.Background(), src, notes)
	if err != nil || d.Text != "plain notes" {
		t.Errorf("text file: %+v, %v", d, err)
	}
}

// A folder is read as one document with a heading for each readable file,
// capped at the shared folder limit, and its version changes when a file's
// eTag does.
func TestSharePointReadsFolder(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	folder := gItem{name: "Shared Documents", etag: `"f"`, folder: true}
	for i := 0; i < sources.MaxFolderDocs+5; i++ {
		name := "doc" + string(rune('a'+i/26)) + string(rune('a'+i%26)) + ".txt"
		addr := spFolder + "/" + name
		g.items[addr] = gItem{name: name, etag: `"e` + name + `"`, download: name}
		g.drive[name] = []byte("text of " + name)
		folder.kids = append(folder.kids, addr)
	}
	// Not a thing Mergepace reads: skipped, not an error.
	img := spFolder + "/logo.png"
	g.items[img] = gItem{name: "logo.png", etag: `"i"`}
	folder.kids = append(folder.kids, img)
	g.items[spFolder] = folder
	f.Serve(g.handler())
	src := g.source(f)

	d, err := src.Read(context.Background(), spFolder)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(d.Text, "\n## "); n != sources.MaxFolderDocs-1 || !strings.HasPrefix(d.Text, "## docaa.txt\n\ntext of docaa.txt") ||
		!strings.Contains(d.Text, "Read the first 50 of 55 documents") || strings.Contains(d.Text, "logo") {
		t.Errorf("folder text has %d later headings; start %q", n, d.Text[:40])
	}
	first := d.Version
	g.items[spFolder+"/docaa.txt"] = gItem{name: "docaa.txt", etag: `"changed"`, download: "docaa.txt"}
	d, err = src.Read(context.Background(), spFolder)
	if err != nil || d.Version == first {
		t.Errorf("a changed file kept the folder's version (err %v)", err)
	}
}

// What can't be read fails in plain words that hold none of the answer.
func TestSharePointErrors(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	g.items[spDoc] = gItem{name: "Rules.docx", etag: `"e"`, download: "bad"}
	g.drive["bad"] = []byte("SECRETBODY not a zip")
	g.items["https://contoso.sharepoint.com/sites/handbook/a.pdf"] = gItem{name: "a.pdf", etag: `"e"`}
	f.Serve(g.handler())
	src := g.source(f)
	for addr, want := range map[string]string{
		spDoc: "couldn't read that Word file",
		"https://contoso.sharepoint.com/sites/handbook/a.pdf":     "Mergepace reads Word files",
		"https://contoso.sharepoint.com/sites/handbook/gone.docx": "can't find that address",
	} {
		_, err := sources.Fetch(context.Background(), src, addr)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "SECRETBODY") || strings.Contains(err.Error(), f.Secret) {
			t.Errorf("%s: err %v, want one saying %q", addr, err, want)
		}
	}
}

// Reads stay inside the connection's sites: a call outside them is refused
// and nothing is sent, and a repository the connection may not serve gets
// nothing.
func TestSharePointScope(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	var hits atomic.Int32
	g.items[spDoc] = gItem{name: "Rules.docx", etag: `"e"`, download: "rules"}
	g.drive["rules"] = docxOf(t, para("Inside."))
	other := "https://contoso.sharepoint.com/sites/finance/Budget.docx"
	g.items[other] = gItem{name: "Budget.docx", etag: `"b"`, download: "rules"}
	h := g.handler()
	f.Serve(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); h(w, r) })
	src := g.source(f)
	spec := src.Spec()
	host := strings.TrimPrefix(f.URL, "https://")
	guard := func(forRepo string) context.Context {
		return integration.WithGuard(context.Background(), &integration.Guard{
			Spec: spec, Name: "SharePoint for acme/app", MayServe: []string{"acme/app"}, For: forRepo,
			Scope: map[string]string{"sites": "contoso.sharepoint.com/sites/handbook\n" + host + "/sites/handbook"},
		})
	}
	if d, err := sources.Fetch(guard("acme/app"), src, spDoc); err != nil || d.Text != "Inside." {
		t.Fatalf("a document inside the scope: %+v, %v", d, err)
	}
	before := hits.Load()
	if _, err := sources.Fetch(guard("acme/app"), src, other); !errors.Is(err, integration.ErrOutOfScope) {
		t.Errorf("a document in another site: err %v, want out of scope", err)
	}
	if _, err := sources.Fetch(guard("acme/other"), src, spDoc); !errors.Is(err, integration.ErrOutOfScope) {
		t.Errorf("a repository the connection may not serve: err %v, want out of scope", err)
	}
	if hits.Load() != before {
		t.Error("a refused call was sent")
	}
}

// An address that could name one site and reach another is refused before
// any call is made.
func TestSharePointRefusesAmbiguousAddress(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	var hits atomic.Int32
	h := g.handler()
	f.Serve(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); h(w, r) })
	src := g.source(f)
	for _, addr := range []string{
		"https://contoso.sharepoint.com/sites/handbook/../finance/Budget.docx",
		"https://contoso.sharepoint.com/sites/handbook/%2e%2e/finance/Budget.docx",
		`https://contoso.sharepoint.com/sites/handbook\..\finance\Budget.docx`,
		"https://contoso.sharepoint.com/sites/handbook%2Ffinance/Budget.docx",
	} {
		if err := src.Check(addr); err == nil {
			t.Errorf("Check accepted %q", addr)
		}
		if _, err := src.Read(context.Background(), addr); err == nil {
			t.Errorf("Read accepted %q", addr)
		}
	}
	if hits.Load() != 0 {
		t.Error("a refused address made a call")
	}
	if err := src.Check(spDoc); err != nil {
		t.Errorf("a normal address was refused: %v", err)
	}
}

func TestSharePointCheckNotification(t *testing.T) {
	t.Parallel()
	body := []byte(`{"value":[{"clientState":"state-1","resource":"drives/d/items/i","changeType":"updated"}]}`)
	got, err := sources.CheckNotification(body, "state-1")
	if err != nil || len(got) != 1 || got[0] != "drives/d/items/i" {
		t.Errorf("a good notification: %v, %v", got, err)
	}
	for name, c := range map[string]struct{ body, state string }{
		"wrong state": {string(body), "other"},
		"no state":    {string(body), ""},
		"not json":    {"nope", "state-1"},
		"empty":       {`{"value":[]}`, "state-1"},
	} {
		if _, err := sources.CheckNotification([]byte(c.body), c.state); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Within places an address on the connection's sites with no call, and a
// short link is refused with the way forward.
func TestSharePointWithin(t *testing.T) {
	t.Parallel()
	sp := &sources.SharePoint{}
	conn := func(sites string) integration.Connection {
		return integration.Connection{Scope: map[string]string{"sites": sites}}
	}
	for _, tc := range []struct {
		sites, address string
		ok             bool
	}{
		{"contoso.sharepoint.com/sites/handbook", spDoc, true},
		{"Contoso.SharePoint.com/Sites/Handbook/", spPage, true},
		{"contoso.sharepoint.com/sites/finance\ncontoso.sharepoint.com/sites/handbook", spFolder, true},
		{"contoso.sharepoint.com/sites/finance", spDoc, false},
		{"contoso.sharepoint.com/sites/handbook", "https://other.sharepoint.com/sites/handbook/a.docx", false},
		{"", spDoc, false},
		{"contoso.sharepoint.com/sites/handbook", "https://example.com/a.docx", false},
	} {
		if err := sp.Within(conn(tc.sites), tc.address); (err == nil) != tc.ok {
			t.Errorf("Within(%q, %q) = %v, want ok %v", tc.sites, tc.address, err, tc.ok)
		}
	}
}

func TestSharePointShortLinkIsRefused(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	var hits atomic.Int32
	f.Serve(func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	src := (&sources.SharePoint{Client: f.Client, Connection: spOpener(f.Secret, "1drv.ms")})
	const link = "https://1drv.ms/w/s!AbCdEf"
	for name, err := range map[string]error{
		"Check":  src.Check(link),
		"Within": src.Within(integration.Connection{Scope: map[string]string{"sites": "1drv.ms"}}, link),
		"Fetch":  func() error { _, err := sources.Fetch(context.Background(), src, link); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "Open it and copy the address from your browser") {
			t.Errorf("%s: %v, want the short link refused with the way forward", name, err)
		}
	}
	if hits.Load() != 0 {
		t.Error("a short link caused a call")
	}
}

// A document on a site the connection doesn't list is refused before any
// call, and Through reads with the connection given.
func TestSharePointThrough(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	var hits atomic.Int32
	g.items[spDoc] = gItem{name: "Rules.docx", etag: `"e"`, download: "rules"}
	g.drive["rules"] = docxOf(t, para("Read me."))
	h := g.handler()
	f.Serve(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); h(w, r) })
	registered, _ := sources.Default.Lookup("sharepoint")
	if _, ok := sources.ThroughOf(registered); !ok {
		t.Fatal("the registered sharepoint source doesn't read through a connection")
	}
	base := &sources.SharePoint{GraphURL: f.URL + "/v1.0", LoginURL: f.URL}
	reader := base.Through(f.Client, spOpener(f.Secret, "contoso.sharepoint.com/sites/handbook"))
	if d, err := sources.Fetch(context.Background(), reader, spDoc); err != nil || d.Text != "Read me." {
		t.Fatalf("read through: %q %v", d.Text, err)
	}
	before := hits.Load()
	closed := base.Through(f.Client, spOpener(f.Secret, ""))
	if _, err := sources.Fetch(context.Background(), closed, spDoc); err == nil || !strings.Contains(err.Error(), "may not read") {
		t.Errorf("a connection with no sites read a document: %v", err)
	}
	if hits.Load() != before {
		t.Error("a document outside the sites caused a call")
	}
	if sources.Readable(registered) {
		t.Error("the registered source became connected")
	}
}

// Test signs in for each site, and says plainly what is missing.
func TestSharePointTest(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	f.Serve(g.handler())
	src := &sources.SharePoint{Client: f.Client, GraphURL: f.URL + "/v1.0", LoginURL: f.URL}
	conn, _ := spOpener(f.Secret, "contoso.sharepoint.com/sites/handbook\ncontoso.sharepoint.com/sites/finance")(context.Background())
	msg, err := src.Test(context.Background(), conn)
	if err != nil || !strings.Contains(msg, "2 of the connection's sites") || strings.Contains(msg, f.Secret) {
		t.Fatalf("Test = %q, %v", msg, err)
	}
	if g.tokens.Load() != 2 {
		t.Errorf("signed in %d times, want once for each site", g.tokens.Load())
	}
	conn.Scope = nil
	if _, err := src.Test(context.Background(), conn); err == nil || !strings.Contains(err.Error(), "lists no sites") {
		t.Errorf("no sites: %v", err)
	}
	conn.Secrets = nil
	if _, err := src.Test(context.Background(), conn); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("no secret: %v", err)
	}
}

// A shared client that reads less than a Word file can be never hands over
// half a file: a file that fills it is refused in plain words.
func TestSharePointRefusesFileCutByClient(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.SharePoint{}).Spec())
	g := newGraph(t, f.URL)
	g.items[spDoc] = gItem{name: "Rules.docx", etag: `"e"`, download: "big"}
	g.drive["big"] = bytes.Repeat([]byte("x"), 2<<20)
	f.Serve(g.handler())
	f.Client.MaxBody = 1 << 20
	_, err := sources.Fetch(context.Background(), g.source(f), spDoc)
	if err == nil || !strings.Contains(err.Error(), "bigger than Mergepace reads here") {
		t.Errorf("a file the client cut: %v", err)
	}
}
