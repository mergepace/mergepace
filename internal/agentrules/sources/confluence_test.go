package sources_test

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// cfConn is a connection to the fake, listing the space ENG.
func cfConn(f *integrationtest.Fake, email string) func(context.Context) (integration.Connection, error) {
	return func(context.Context) (integration.Connection, error) {
		return integration.Connection{
			Options: map[string]string{"url": f.URL + "/wiki", "email": email},
			Scope:   map[string]string{"spaces": "ENG\nOPS"},
			Secrets: map[string]string{"token": f.Secret},
		}, nil
	}
}

// cfPageJSON is Confluence's answer for a page.
func cfPageJSON(id, title, space string, version int, htmlBody string) map[string]any {
	return map[string]any{
		"id": id, "title": title,
		"version": map[string]any{"number": version},
		"space":   map[string]any{"key": space},
		"body":    map[string]any{"export_view": map[string]any{"value": htmlBody}},
	}
}

// cfCloudJSON is Cloud's answer for a page: its space is a number, and it
// carries no key.
func cfCloudJSON(id, title, spaceID string, version int, htmlBody string) map[string]any {
	p := cfPageJSON(id, title, "", version, htmlBody)
	delete(p, "space")
	p["spaceId"] = spaceID
	return p
}

func TestConfluenceConformance(t *testing.T) {
	t.Parallel()
	for name, email := range map[string]string{"cloud": "me@example.com", "their own server": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sourcetest.Run(t, sourcetest.Fixture{
				Bad: []string{"", "not an address", "http://example.com/wiki/spaces/ENG/pages/1", "https://example.com/wiki/display/ENG/Home",
					"ENG:abc", "ENG", "https://u:p@example.com/wiki/spaces/ENG/pages/1"},
				New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
					return sourcetest.Setup{
						Source:  &sources.Confluence{Client: f.Client, Connection: cfConn(f, email)},
						Address: f.URL + "/wiki/spaces/ENG/pages/12345/Handbook?m=" + f.Marker,
						Serve: func(text string) http.HandlerFunc {
							h := fnv.New32a()
							h.Write([]byte(text))
							version, body := int(h.Sum32()%1000000), "<p>"+text+"</p>"
							return func(w http.ResponseWriter, r *http.Request) {
								w.Header().Set("Content-Type", "application/json")
								switch {
								case email == "":
									json.NewEncoder(w).Encode(cfPageJSON("12345", "Handbook", "ENG", version, body))
								case strings.HasSuffix(r.URL.Path, "/api/v2/spaces"):
									w.Write([]byte(`{"results":[{"id":"77","key":"ENG"}]}`))
								default:
									json.NewEncoder(w).Encode(cfCloudJSON("12345", "Handbook", "77", version, body))
								}
							}
						},
					}
				},
			})
		})
	}
}

func TestConfluenceRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("confluence")
	if !ok {
		t.Fatal("the confluence source isn't registered")
	}
	if err := src.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if src.Spec().Title != "Confluence" {
		t.Errorf("title %q", src.Spec().Title)
	}
	if src.Changes() != sources.ChangesDaily {
		t.Errorf("without a webhook intake Changes() = %q, want daily", src.Changes())
	}
	if c := (&sources.Confluence{Events: true}).Changes(); c != sources.ChangesEvent {
		t.Errorf("with a webhook intake Changes() = %q, want event", c)
	}
	// Registered with no connection: it says so rather than reading.
	if _, err := sources.Fetch(context.Background(), src, "ENG:1"); err == nil || !strings.Contains(err.Error(), "Connect") {
		t.Errorf("a read with no connection: %v", err)
	}
}

func TestConfluenceCheck(t *testing.T) {
	t.Parallel()
	c := &sources.Confluence{}
	for _, ok := range []string{
		"ENG:123", "ENG:123+", "123", "https://acme.atlassian.net/wiki/spaces/ENG/pages/123/Title",
		"https://acme.atlassian.net/wiki/spaces/ENG/pages/123+", "https://wiki.example.com/pages/viewpage.action?pageId=123",
		"https://acme.atlassian.net/wiki/spaces/ENG/pages/edit-v2/123?draft=1", "https://acme.atlassian.net/wiki/spaces/ENG/overview?homepageId=123",
		"https://acme.atlassian.net/wiki/spaces/ENG", "https://acme.atlassian.net/wiki/x/D4AB",
	} {
		if err := c.Check(ok); err != nil {
			t.Errorf("Check(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"https://acme.atlassian.net/wiki/spaces/ENG/folder/12", "https://acme.atlassian.net/wiki/x/A", "ENG:", ":12", "https://acme.atlassian.net/wiki/search?text=x"} {
		if c.Check(bad) == nil {
			t.Errorf("Check(%q) accepted a bad address", bad)
		}
	}
}

// cfServer answers like Confluence for the pages in pages, and records the
// requests' paths and headers.
type cfServer struct {
	mu    sync.Mutex
	paths []string
	auth  string
	space string
	pages map[string]map[string]any
	kids  []map[string]any
}

func (s *cfServer) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.URL.Path)
	s.auth = r.Header.Get("Authorization")
	s.space = r.Header.Get("X-Mergepace-Space")
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/child/page"):
		json.NewEncoder(w).Encode(map[string]any{"results": s.kids})
	case strings.Contains(r.URL.Path, "/rest/api/space/"):
		w.Write([]byte(`{}`))
	default:
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		p, ok := s.pages[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"secret detail"}`))
			return
		}
		json.NewEncoder(w).Encode(p)
	}
}

func cfSetup(t *testing.T, email string, s *cfServer) (*sources.Confluence, *integrationtest.Fake) {
	t.Helper()
	f := integrationtest.Start(t, (&sources.Confluence{}).Spec())
	f.Serve(s.handler)
	return &sources.Confluence{Client: f.Client, Connection: cfConn(f, email)}, f
}

func TestConfluenceConvertsTablesAndDropsImages(t *testing.T) {
	t.Parallel()
	body := `<h1>Team</h1><p>Hello <b>all</b>.</p><ul><li>One</li><li>Two</li></ul>
<p><img src="a.png" alt="secret picture"/></p>
<table><tbody><tr><th>Name</th><th>Role</th></tr><tr><td>Ann</td><td>Lead | <i>QA</i></td></tr></tbody></table>
<p>After.</p>`
	got := sources.ConfluenceHTMLToMarkdown(body)
	want := "# Team\n\nHello all.\n\n- One\n- Two\n\n| Name | Role |\n| --- | --- |\n| Ann | Lead \\| QA |\n\nAfter."
	if got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	if strings.Contains(got, "picture") || strings.Contains(got, "png") {
		t.Errorf("an image shows in %q", got)
	}
}

func TestConfluenceReadsPageWithVersionAndAuth(t *testing.T) {
	t.Parallel()
	s := &cfServer{pages: map[string]map[string]any{"7": cfPageJSON("7", "Rules", "ENG", 12, "<p>Be kind.</p>")}}
	{
		c, f := cfSetup(t, "", s)
		doc, err := sources.Fetch(context.Background(), c, "ENG:7")
		if err != nil {
			t.Fatal(err)
		}
		if doc.Version != "12" || doc.Title != "Rules" || doc.Text != "Be kind." {
			t.Errorf("doc %+v: want version 12, the page's version number", doc)
		}
		s.mu.Lock()
		if !strings.HasPrefix(s.auth, "Bearer ") || s.space != "ENG" || strings.Contains(strings.Join(s.paths, " "), "search") {
			t.Errorf("auth %q space %q paths %v", s.auth, s.space, s.paths)
		}
		s.mu.Unlock()
		_ = f
	}
}

func TestConfluenceChildrenAreReadAndVersioned(t *testing.T) {
	t.Parallel()
	s := &cfServer{
		pages: map[string]map[string]any{"7": cfPageJSON("7", "Root", "ENG", 3, "<p>Top.</p>")},
		kids:  []map[string]any{cfPageJSON("8", "Child A", "ENG", 2, "<p>A text.</p>"), cfPageJSON("9", "Child B", "ENG", 5, "<p>B text.</p>")},
	}
	c, _ := cfSetup(t, "", s)
	doc, err := sources.Fetch(context.Background(), c, "ENG:7+")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Top.\n\n## Child A\n\nA text.\n\n## Child B\n\nB text."; doc.Text != want {
		t.Errorf("text %q, want %q", doc.Text, want)
	}
	if doc.Version != "3;8=2;9=5" {
		t.Errorf("version %q", doc.Version)
	}
	// A child that moved to another space is refused, with nothing of it.
	s.kids = append(s.kids, cfPageJSON("10", "Elsewhere", "HR", 1, "<p>Payroll.</p>"))
	if d, err := sources.Fetch(context.Background(), c, "ENG:7+"); err == nil || strings.Contains(d.Text, "Payroll") {
		t.Errorf("a child from another space: %v %q", err, d.Text)
	}
}

func TestConfluenceStaysInsideTheScope(t *testing.T) {
	t.Parallel()
	s := &cfServer{pages: map[string]map[string]any{
		"7": cfPageJSON("7", "Rules", "ENG", 1, "<p>x</p>"),
		"9": cfPageJSON("9", "Payroll", "HR", 1, "<p>secret pay</p>"),
	}}
	c, f := cfSetup(t, "", s)
	ctx := context.Background()
	calls := func() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.paths) }

	// A space the connection doesn't list: refused before any call.
	if _, err := sources.Fetch(ctx, c, "HR:9"); err == nil || calls() != 0 {
		t.Errorf("a space outside the scope: err %v after %d calls", err, calls())
	}
	// A page that says it is in ENG but the answer says HR: nothing is used.
	s.pages["9"] = cfPageJSON("9", "Payroll", "HR", 1, "<p>secret pay</p>")
	if d, err := sources.Fetch(ctx, c, "ENG:9"); err == nil || strings.Contains(d.Text, "secret pay") {
		t.Errorf("a page of another space: %v %q", err, d.Text)
	}
	// An address on another site is refused before any call.
	n := calls()
	if _, err := sources.Fetch(ctx, c, "https://other.example.net/wiki/spaces/ENG/pages/7"); err == nil || calls() != n {
		t.Errorf("another site: err %v", err)
	}
	// The connection's guard refuses a call for a space outside its scope.
	g := &integration.Guard{Spec: c.Spec(), Scope: map[string]string{"spaces": "OPS"}, Test: true}
	n = calls()
	if _, err := sources.Fetch(integration.WithGuard(ctx, g), c, "ENG:7"); err == nil || calls() != n {
		t.Errorf("guard with other spaces: err %v", err)
	}
	g.Scope = map[string]string{"spaces": "ENG"}
	if _, err := sources.Fetch(integration.WithGuard(ctx, g), c, "ENG:7"); err != nil {
		t.Errorf("guard with the space: %v", err)
	}
	// A bare page number needs the space unless the connection lists one.
	if _, err := sources.Fetch(ctx, c, "7"); err == nil {
		t.Error("a bare number with two spaces was read")
	}
	_ = f
}

func TestConfluenceErrorsAreInPlainWords(t *testing.T) {
	t.Parallel()
	s := &cfServer{pages: map[string]map[string]any{}}
	c, f := cfSetup(t, "", s)
	_, err := sources.Fetch(context.Background(), c, "ENG:404")
	if err == nil || !strings.Contains(err.Error(), "no page 404") || strings.Contains(err.Error(), "secret detail") || strings.Contains(err.Error(), f.Secret) {
		t.Errorf("a missing page: %v", err)
	}
}

func TestConfluenceTest(t *testing.T) {
	t.Parallel()
	s := &cfServer{}
	c, f := cfSetup(t, "", s)
	conn, _ := cfConn(f, "")(context.Background())
	msg, err := c.Test(context.Background(), conn)
	if err != nil || msg != "Read 2 of the connection's spaces." {
		t.Errorf("Test = %q, %v", msg, err)
	}
	conn.Scope = map[string]string{}
	if _, err := c.Test(context.Background(), conn); err == nil {
		t.Error("a connection with no spaces passed its test")
	}
}

func TestConfluenceChange(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"event":"page_updated","page":{"id":"123","spaceKey":"ENG"}}`:    "ENG:123",
		`{"page":{"id":456,"spaceKey":"OPS"},"updateTrigger":"edit_page"}`: "OPS:456",
		`{"event":"comment_created","page":{"id":"1"}}`:                    "",
		`{"event":"page_updated"}`:                                         "",
		`not json`:                                                         "",
	} {
		space, id, ok := sources.ConfluenceChange([]byte(body))
		got := ""
		if ok {
			got = space + ":" + id
		}
		if got != want {
			t.Errorf("ConfluenceChange(%s) = %q, want %q", body, got, want)
		}
	}
}

// #4849: the Confluence address goes through the shared public https check:
// localhost and a #part are refused as everywhere else, and each refusal
// names the Confluence address and says what to do next.
func TestConfluenceAddressSaysWhatToDoNext(t *testing.T) {
	t.Parallel()
	validate := (&sources.Confluence{}).Spec().Options[0].Validate
	if err := validate(" https://acme.atlassian.net/wiki "); err != nil {
		t.Errorf("a public address is refused: %v", err)
	}
	for raw, want := range map[string]string{
		"http://acme.atlassian.net/wiki":                         "Give the full https:// address, e.g. https://acme.atlassian.net/wiki.",
		"https://10.0.0.7/wiki":                                  "The Confluence address points to a private or local address (10.0.0.7); give a public one, or ask whoever runs this Mergepace server to allow it.",
		"https://localhost/wiki":                                 "The Confluence address points to this computer (localhost); give a public one, or ask whoever runs this Mergepace server to allow it.",
		"https://acme.atlassian.net/wiki#x":                      "Take the #part off the end of the Confluence address; it is never sent.",
		"https://u:p@acme.atlassian.net/wiki":                    "Take the user name and password out of the Confluence address, so it reads like https://acme.atlassian.net/wiki.",
		"https://acme.atlassian.net/" + strings.Repeat("a", 500): "too long",
	} {
		if err := validate(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate(%.40q) = %v, want %q", raw, err, want)
		}
	}
}

// Within places a page in a connection with no call: on its Confluence,
// in one of its spaces; a page number alone only when it lists one space.
func TestConfluenceWithin(t *testing.T) {
	t.Parallel()
	c := &sources.Confluence{}
	conn := func(spaces string) integration.Connection {
		return integration.Connection{Options: map[string]string{"url": "https://acme.atlassian.net/wiki"}, Scope: map[string]string{"spaces": spaces}}
	}
	for _, tc := range []struct {
		spaces, address string
		ok              bool
	}{
		{"ENG\nOPS", "ENG:12", true},
		{"ENG\nOPS", "https://acme.atlassian.net/wiki/spaces/OPS/pages/12/Runbook", true},
		{"ENG\nOPS", "HR:12", false},
		{"ENG\nOPS", "12", false}, // which space can't be told
		{"ENG", "12", true},
		{"ENG", "https://other.atlassian.net/wiki/spaces/ENG/pages/12", false},
		{"", "ENG:12", false},
		{"ENG", "not a page", false},
	} {
		if err := c.Within(conn(tc.spaces), tc.address); (err == nil) != tc.ok {
			t.Errorf("Within(%q, %q) = %v, want ok %v", tc.spaces, tc.address, err, tc.ok)
		}
	}
	if c.Within(integration.Connection{Scope: map[string]string{"spaces": "ENG"}}, "ENG:1") == nil {
		t.Error("a connection with no address placed a page")
	}
}

// Through is a copy that reads through the connection given, with the
// client given, and leaves the registered source unconnected.
func TestConfluenceThrough(t *testing.T) {
	t.Parallel()
	s := &cfServer{pages: map[string]map[string]any{"7": cfPageJSON("7", "Rules", "ENG", 4, "<p>Read me.</p>")}}
	f := integrationtest.Start(t, (&sources.Confluence{}).Spec())
	f.Serve(s.handler)
	registered, _ := sources.Default.Lookup("confluence")
	th, ok := sources.ThroughOf(registered)
	if !ok {
		t.Fatal("the registered confluence source doesn't read through a connection")
	}
	reader := th.Through(f.Client, cfConn(f, ""))
	doc, err := sources.Fetch(context.Background(), reader, "ENG:7")
	if err != nil || doc.Text != "Read me." {
		t.Fatalf("read through: %q %v", doc.Text, err)
	}
	if sources.Readable(registered) {
		t.Error("the registered source became connected")
	}
	if _, ok := sources.ThroughOf(&sources.Web{}); ok {
		t.Error("the web source claims to read through a connection")
	}
}
