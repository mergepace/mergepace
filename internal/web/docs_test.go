package web

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mergepace/mergepace/docs/guide"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// privateRepo is the start of links into the project's own repository,
// which beta users can't open (#1881): no served page has one.
const privateRepo = "github.com/mergepace/mergepace/"

func guideSite(t *testing.T) *docsSite {
	t.Helper()
	site, err := loadDocs(guide.Files, defaultDocsBase)
	if err != nil {
		t.Fatal(err)
	}
	return site
}

// Every guide page renders at /docs, signed out, with GitHub sign-in on.
func TestDocsRenderSignedOut(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c := noFollow()
	code, index := get(t, c, site.URL+"/docs")
	if code != http.StatusOK {
		t.Fatalf("/docs answered %d, want 200 without signing in", code)
	}
	has(t, index, "<h1>Help</h1>", `class="help-link" href="/docs"`)
	lacks(t, index, "account-button", "Sign out")
	md, err := fs.Glob(guide.Files, "*.md")
	if err != nil {
		t.Fatal(err)
	}
	how, _ := fs.Glob(guide.Files, "how-to/*.md")
	md = append(md, how...)
	ref, _ := fs.Glob(guide.Files, "reference/*.md")
	md = append(md, ref...)
	md = append(md, "whats-new.md") // built from its entries (#1925)
	if len(md) < 3 {
		t.Fatalf("found only %d guide pages", len(md))
	}
	for _, f := range md {
		name := strings.TrimSuffix(f, ".md")
		has(t, index, `href="/docs/`+name+`"`)
		code, body := get(t, c, site.URL+"/docs/"+name)
		if code != http.StatusOK {
			t.Errorf("/docs/%s answered %d, want 200", name, code)
			continue
		}
		has(t, body, `id="docs-body"`, `href="/docs">All help pages</a>`, `id="docs-find"`)
		// The project's repository is private for the beta: no page
		// links into it (#1881).
		lacks(t, body, privateRepo)
		if strings.Contains(body, "{{") || strings.Contains(body, "](") {
			t.Errorf("/docs/%s shows Markdown or template marks unrendered", name)
		}
	}
	// What's new is in the Start group, with getting started and concepts.
	has(t, index, `<li><a href="/docs/getting-started">Getting started</a></li><li><a href="/docs/concepts">Concepts</a></li><li><a href="/docs/whats-new">What&#39;s new</a></li>`)
	_, ts := get(t, c, site.URL+"/docs/troubleshooting")
	has(t, ts, `<h1 id="troubleshooting">Troubleshooting</h1>`, `aria-label="On this page"`,
		`<p id="host-not-answering"><strong>`, `href="#an-agents-claim-ended"`)
}

// The hosting guide stays out of the user guide while the repository is
// private (owner, 2026-11-09): it lives in docs/hosting.md.
func TestDocsNoHostItYourself(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	if code, _ := get(t, noFollow(), site.URL+"/docs/host-it-yourself"); code == http.StatusOK {
		t.Fatal("/docs/host-it-yourself answered 200; the hosting guide must stay out of the user guide")
	}
}

// A page that doesn't exist is a 404 that leads to the index; nothing else
// under docs/ is served, whatever the address.
func TestDocsMissingAndNothingElse(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "")
	for _, p := range []string{
		"/docs/nope", "/docs/ci", "/docs/ci.md", "/docs/getting-started.md", "/docs/guide.go",
		"/docs/../ci.md", "/docs/%2e%2e/ci", "/docs/design/ui/README", "/docs/guide/getting-started",
		"/docs/how-to", "/docs/how-to/", "/docs/agents/README",
	} {
		code, body := get(t, srv.Client(), srv.URL+p)
		if code == http.StatusOK && !strings.Contains(body, "<h1>Help</h1>") {
			t.Errorf("%s answered 200 with a page; only guide pages are served", p)
			continue
		}
		// "/docs/../ci.md" is cleaned to /ci.md, outside /docs: the app's own "not found".
		if code == http.StatusNotFound && !strings.Contains(body, "<title>Not found · Mergepace</title>") {
			has(t, body, "Page not found", `<a href="/docs">See all help pages</a>`)
		}
		lacks(t, body, "package guide", "go:embed", "# Design")
	}
	code, _ := get(t, srv.Client(), srv.URL+"/docs/nope")
	if code != http.StatusNotFound {
		t.Errorf("/docs/nope answered %d, want 404", code)
	}
}

// Each screen's Help link and each troubleshooting link lands on a page
// and anchor that exist.
func TestDocsLinksLand(t *testing.T) {
	t.Parallel()

	site := guideSite(t)
	land := func(link string) {
		t.Helper()
		name, frag, _ := strings.Cut(strings.TrimPrefix(link, "/docs/"), "#")
		if link == "/docs" {
			return
		}
		p, ok := site.pages[name]
		if !ok {
			t.Errorf("%s: no guide page %q", link, name)
			return
		}
		if frag != "" && !p.IDs[frag] {
			t.Errorf("%s: page %q has no anchor %q", link, name, frag)
		}
	}
	for _, link := range screenHelp {
		land(link)
	}
	for _, e := range troubleshooting {
		land(troubleshootingFor(e.text))
	}
	land("/docs/troubleshooting#no-labelled-tasks") // repo.html's empty queue
	// Every Troubleshooting entry has its anchor.
	ts := site.pages["troubleshooting"]
	if n := strings.Count(string(ts.Body), `<p id="`); n < len(troubleshooting) {
		t.Errorf("Troubleshooting has %d entry anchors, want at least %d", n, len(troubleshooting))
	}
}

func TestScreensLinkTheirHelp(t *testing.T) {
	t.Parallel()

	srv := appServer(t, "")
	for path, want := range map[string]string{
		"/":                                  "/docs/getting-started",
		"/r/acme/app":                        "/docs/concepts#tasks",
		"/r/acme/app/rules":                  "/docs/how-to/set-merge-rules-solo",
		"/r/acme/app/agents":                 "/docs/how-to/add-a-second-agent",
		"/settings?repo=acme/app&open=setup": "/docs/reference/setup-in-detail",
		"/needs":                             "/docs/how-to/get-told-on-github",
		"/r/acme/app/report":                 "/docs/how-to/read-the-report",
		"/somewhere/not/there":               "/docs/getting-started",
	} {
		_, body := get(t, srv.Client(), srv.URL+path)
		has(t, body, `class="help-link" href="`+want+`"`)
	}
}

func TestErrorsLinkTroubleshooting(t *testing.T) {
	t.Parallel()

	if got := troubleshootingFor(`No open issues are labelled "agent-ready".`); got != "/docs/troubleshooting#no-labelled-tasks" {
		t.Errorf("got %q", got)
	}
	for msg, want := range map[string]string{
		"Tests are failing on main, so this task comes before any other. Fix it first.":                                              "main-failing",
		"\"deploy\" failed on main, so this task comes before any other. It holds no files: change whatever the fix needs.":          "main-failing",
		"Tests are failing on main and octo is fixing them. Merges wait for the fix; call next_task for other work.":                 "agents-on-hold",
		"Couldn't reach Mergepace at https://mp.example.com. What to do: https://mp.example.com/docs/troubleshooting#cli-cant-reach": "cli-cant-reach",
		mergerule.NeedsTests: "tests-not-passing", // can_merge while tests run (#3105)
	} {
		if got := troubleshootingFor(msg); got != "/docs/troubleshooting#"+want {
			t.Errorf("%q linked %q, want #%s", msg, got, want)
		}
	}
	if got := troubleshootingFor("Type the repository as owner/name."); got != "" {
		t.Errorf("a message with no entry got %q", got)
	}
	// Pages: an error with an entry links to it.
	srv := appServer(t, "")
	_, body := get(t, srv.Client(), srv.URL+"/somewhere")
	lacks(t, body, "What to do") // "There's no page at this address" has no entry
	// The API: an error with an entry carries it as help.
	w := httptest.NewRecorder()
	writeErr(w, http.StatusNotFound, "No active claim with that ID. It may have expired; ask for your next task again.")
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["help"] != "/docs/troubleshooting#claim-expired" {
		t.Errorf("help = %q", got["help"])
	}
	w = httptest.NewRecorder()
	writeErr(w, http.StatusBadRequest, "Send JSON.")
	if strings.Contains(w.Body.String(), "help") {
		t.Errorf("an error with no entry got help: %s", w.Body)
	}
}

func TestErrorTemplateLinksEntry(t *testing.T) {
	t.Parallel()

	app, err := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"} // the found entries read no real host
	w := httptest.NewRecorder()
	app.render(w, "home", "layout.html", pageData{Title: "x", Error: "Couldn't read the repository from GitHub just now. Try again in a minute."})
	has(t, w.Body.String(), `<a href="/docs/troubleshooting#host-read-failed">What to do</a>`)
}

func TestRenderDoc(t *testing.T) {
	t.Parallel()

	files := fstest.MapFS{
		"a.md":        {Data: []byte("# Page A\n\nIntro with <script>alert(1)</script> and `<b>`.\n\n## One two\n\n<a id=\"entry\"></a>\n**\"Bold\"** text, *em* and snake_case.\nSee [b](how-to/b.md#x), [ci](../ci.md), [web](https://example.com), [bad](javascript:alert), [abs](/r/x).\n\n## One two\n\n- first\n  more\n- second\n\n1. one\n2. two\n\n> Quote\n> more\n\n```\n<raw> & **not bold**\n```\n")},
		"how-to/b.md": {Data: []byte("# B\n\nBack to [A](../a.md) and [far](../../../etc.md).\n")},
	}
	site, err := loadGuide(files, nil, "https://host/docs")
	if err != nil {
		t.Fatal(err)
	}
	a := string(site.pages["a"].Body)
	has(t, a,
		`<h1 id="page-a">Page A</h1>`,
		`&lt;script&gt;alert(1)&lt;/script&gt;`, `<code>&lt;b&gt;</code>`,
		`<h2 id="one-two">`, `<h2 id="one-two-1">`,
		`<p id="entry"><strong>&#34;Bold&#34;</strong> text, <em>em</em> and snake_case.`,
		`<a href="/docs/how-to/b#x">b</a>`,
		`<a href="https://host/docs/ci.md" rel="noopener noreferrer">ci</a>`,
		`<a href="https://example.com" rel="noopener noreferrer">web</a>`,
		` bad, abs.`,
		"<li>first\nmore</li>", "<li>second</li>", "<ol>\n<li>one</li>",
		"<blockquote><p>Quote\nmore</p>", "<pre><code>&lt;raw&gt; &amp; **not bold**</code></pre>")
	lacks(t, a, "<script>", "javascript:", `href="/r/x"`)
	if p := site.pages["a"]; p.Title != "Page A" || len(p.Contents) != 2 {
		t.Errorf("title %q, contents %v", p.Title, p.Contents)
	}
	b := string(site.pages["how-to/b"].Body)
	has(t, b, `<a href="/docs/a">A</a>`, " far.")
	if site.order[0].Name != "how-to/b" { // how-tos before other pages
		t.Errorf("order starts with %q", site.order[0].Name)
	}
}

// Tables render as tables: header, rows, inline marks in cells, escaped
// and code pipes kept in their cell, short rows padded; a table right
// after a paragraph still starts; "|" text without a separator stays text.
func TestRenderDocTable(t *testing.T) {
	t.Parallel()

	src := "# T\n\nIntro line.\n| Key | What it does |\n|---|:---:|\n| `a\\|b` | **bold** and a \\| pipe |\n| short |\n\nAfter.\n\n| not a table\n"
	site, err := loadDocs(fstest.MapFS{"t.md": {Data: []byte(src)}}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := string(site.pages["t"].Body)
	has(t, got,
		"<p>Intro line.</p>",
		`<div class="docs-table"><table><thead><tr><th>Key</th><th>What it does</th></tr></thead><tbody>`,
		"<tr><td><code>a|b</code></td><td><strong>bold</strong> and a | pipe</td></tr>",
		"<tr><td>short</td><td></td></tr>",
		"</tbody></table></div>", "<p>After.</p>", "<p>| not a table</p>")
	lacks(t, got, "|---|")
}

// #1953: a "|" line that starts no table stays in its paragraph; a bare
// --- under a "|" line makes no table; an unmatched backtick in a cell
// doesn't swallow the rest of the row.
func TestRenderDocTableEdges(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, src  string
		has, lacks []string
	}{
		{"a pipe line inside a paragraph", "Some text\n| not a table\nmore text\n",
			[]string{"<p>Some text\n| not a table\nmore text</p>"}, []string{"<table>"}},
		{"a bare --- separator", "| a | b |\n---\n",
			[]string{"| a | b |"}, []string{"<table>"}},
		{"an unmatched backtick", "| a | b | c |\n|---|---|---|\n| `x | y | z |\n",
			[]string{"<td>y</td><td>z</td></tr>"}, nil},
		// GFM splits cells before code spans: backticks pair within a cell only.
		{"backticks in two cells", "| a | b |\n|---|---|\n| `x | `y` |\n",
			[]string{"<tr><td>`x</td><td><code>y</code></td></tr>"}, nil},
		{"an unescaped pipe in code", "| a | b |\n|---|---|\n| `p|q` | r |\n",
			[]string{"<tr><td>`p</td><td>q`</td></tr>"}, []string{"<td>r</td>"}},
		{"an unmatched backtick in running text", "Run `inline and **go**.\n",
			[]string{"<p>Run `inline and <strong>go</strong>.</p>"}, []string{"<code>"}},
	} {
		site, err := loadDocs(fstest.MapFS{"t.md": {Data: []byte("# T\n\n" + c.src)}}, "")
		if err != nil {
			t.Fatal(err)
		}
		got := string(site.pages["t"].Body)
		for _, w := range c.has {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, w := range c.lacks {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q has %q", c.name, got, w)
			}
		}
	}
}

// The index lists getting started, what's new, concepts, the how-tos, troubleshooting,
// then the reference pages, then anything else.
func TestDocsOrder(t *testing.T) {
	t.Parallel()

	fsys := fstest.MapFS{}
	for _, n := range []string{"zz", "reference/a", "troubleshooting", "how-to/z", "concepts", "how-to/a", "getting-started", "reference/b", "aa", "whats-new"} {
		fsys[n+".md"] = &fstest.MapFile{Data: []byte("# " + n + "\n")}
	}
	site, err := loadGuide(fsys, nil, "https://host/docs/")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range site.order {
		got = append(got, p.Name)
	}
	want := []string{"getting-started", "concepts", "whats-new", "how-to/a", "how-to/z", "troubleshooting", "reference/a", "reference/b", "aa", "zz"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

// The index groups pages by goal, in order, and every page is in exactly
// one group.
func TestDocsIndexGroups(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	_, index := get(t, noFollow(), site.URL+"/docs")
	gs := docGroups(guideSite(t).order)
	var titles []string
	for _, g := range gs {
		titles = append(titles, g.Title)
	}
	want := []string{"Start", "Day to day", "When something's wrong", "Team and access", "Leaving", "Reference"}
	if !reflect.DeepEqual(titles, want) {
		t.Fatalf("groups %v, want %v", titles, want)
	}
	last := -1
	for _, g := range gs {
		i := strings.Index(index, "<h2>"+html.EscapeString(g.Title)+"</h2>")
		if i <= last {
			t.Fatalf("group %q missing or out of order in the index", g.Title)
		}
		last = i
	}
	seen := map[string]string{}
	for _, g := range gs {
		for _, p := range g.Pages {
			if prev, dup := seen[p.Name]; dup {
				t.Errorf("%s is in %q and %q", p.Name, prev, g.Title)
			}
			seen[p.Name] = g.Title
			if !strings.Contains(index, `href="/docs/`+p.Name+`"`) {
				t.Errorf("%s isn't linked from the index", p.Name)
			}
		}
	}
	for _, p := range guideSite(t).order {
		if seen[p.Name] == "" {
			t.Errorf("%s is in no group", p.Name)
		}
		if strings.HasPrefix(p.Name, "how-to/") && seen[p.Name] == "More how-tos" {
			t.Errorf("%s has no goal: add it to howToGroup", p.Name)
		}
	}
	if seen["how-to/i-dont-write-code"] != "Start" {
		t.Errorf("the I don't write code page is in %q, want Start", seen["how-to/i-dont-write-code"])
	}
	for _, n := range []string{"pause-everything", "pause-for-a-holiday", "pause-one-agent"} {
		if seen["how-to/"+n] != "Day to day" {
			t.Errorf("%s is in %q, want Day to day", n, seen["how-to/"+n])
		}
	}
}

// A how-to with no goal lands in a fallback group, and is never dropped.
func TestDocsGroupsFallback(t *testing.T) {
	t.Parallel()

	order := []*docPage{{Name: "getting-started"}, {Name: "how-to/brand-new"}, {Name: "how-to/pause-one-agent"}, {Name: "reference/x"}}
	var got []string
	for _, g := range docGroups(order) {
		for _, p := range g.Pages {
			got = append(got, g.Title+":"+p.Name)
		}
	}
	want := []string{"Start:getting-started", "Day to day:how-to/pause-one-agent", "More how-tos:how-to/brand-new", "Reference:reference/x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestDocsSearch(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	c := noFollow()
	code, body := get(t, c, site.URL+"/docs?q=pause")
	if code != http.StatusOK {
		t.Fatalf("/docs?q=pause answered %d", code)
	}
	has(t, body, `href="/docs/how-to/pause-everything"`, `href="/docs/how-to/pause-one-agent"`, `value="pause"`, "Search help")
	lacks(t, body, "<h2>Start</h2>", "Nothing matches")
	_, none := get(t, c, site.URL+"/docs?q=zzqxnothingatall")
	has(t, none, `Nothing matches. <a href="/docs">See all help pages</a>.`)
	// An over-long query is cut, not refused.
	code, long := get(t, c, site.URL+"/docs?q=pause+"+strings.Repeat("x", 300))
	if code != http.StatusOK {
		t.Fatalf("long query answered %d, want 200", code)
	}
	lacks(t, long, strings.Repeat("x", 101))
}

func TestDocsSearchLimits(t *testing.T) {
	t.Parallel()

	var order []*docPage
	for i := 0; i < 30; i++ {
		order = append(order, &docPage{Name: "p", Title: "Page", text: "some text"})
	}
	if got := len(docSearch(order, "TEXT")); got != docResultsMax {
		t.Errorf("%d results, want the cap of %d", got, docResultsMax)
	}
	if got := docSearch(order, "text nothere"); len(got) != 0 {
		t.Errorf("a page without every word matched")
	}
	if got := docSearch(order, "  "); len(got) != 0 {
		t.Errorf("an empty query matched")
	}
}

func TestDocsSearchRanks(t *testing.T) {
	t.Parallel()

	pg := func(name, title, text string, heads ...string) *docPage {
		p := &docPage{Name: name, Title: title, text: text}
		for _, h := range heads {
			p.Contents = append(p.Contents, docHeading{Text: h})
		}
		return p
	}
	order := []*docPage{
		pg("concepts", "Concepts", "you can pause an agent"),
		pg("whats-new", "What's new", "pause one agent"),
		pg("reference/api", "Agent tools and API", "the cost of a run, pause", "Cost"),
		pg("how-to/pause-everything", "How to pause everything", "stops all"),
		pg("reference/cost", "What a run costs", "the cost of a run, pause"),
		pg("whats-new/2026-11-30", "Week of 30 November", "pause"),
	}
	names := func(got []*docPage) string {
		var n []string
		for _, p := range got {
			n = append(n, p.Name)
		}
		return strings.Join(n, " ")
	}
	if got, want := names(docSearch(order, "pause")), "how-to/pause-everything concepts reference/api reference/cost whats-new whats-new/2026-11-30"; got != want {
		t.Errorf("pause: %s, want %s", got, want)
	}
	// A title beats a heading, which beats text.
	order = append(order, pg("reference/costs", "Cost", "x"))
	if got, want := names(docSearch(order, "cost")), "reference/cost reference/costs reference/api"; !strings.HasPrefix(got, want) {
		t.Errorf("cost: %s, want it to start %s", got, want)
	}
	// The cap holds after ranking: a late title match still makes the list.
	var many []*docPage
	for i := 0; i < 30; i++ {
		many = append(many, pg("p", "Page", "word"))
	}
	many = append(many, pg("late", "Word", ""))
	if got := docSearch(many, "word"); len(got) != docResultsMax || got[0].Name != "late" {
		t.Errorf("late title match not first within the cap")
	}
}

// With no guide loaded the page says help is off, not that the page is missing.
func TestDocsWithoutGuide(t *testing.T) {
	t.Parallel()

	_, _, app := signinApp(t)
	app.docsSite = nil
	rec := httptest.NewRecorder()
	app.docs(rec, httptest.NewRequest("GET", "/docs", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	body := rec.Body.String()
	has(t, body, "Help isn't available on this server")
	lacks(t, body, "Page not found")
}

// #1685 item 7: the organization's limit refusals link to their
// Troubleshooting entry.
func TestTroubleshootingOrgLimits(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{
		"acme already has 2 repositories on this server, the most it allows. Turn Mergepace off on one you no longer use, or ask whoever runs this server for more.",
		"acme already has 300 agent keys, the most this server allows. Cancel keys you no longer use on Agents, then try again.",
		"acme already has 50 launchers, the most this server allows. Remove launchers you no longer use on Agents › launchers, then try again.",
		orgReposUnread("acme/app"),
	} {
		if got := troubleshootingFor(msg); got != "/docs/troubleshooting#org-limits" {
			t.Errorf("%q links to %q", msg, got)
		}
	}
}

// What's new is built from one file per entry (#1925): the entries moved
// out of whats-new.md show the same weeks, sections and entries as the
// page did before the move.
func TestWhatsNewMovedEntries(t *testing.T) {
	t.Parallel()

	moved := fstest.MapFS{}
	for _, f := range []string{"README.md", "2026-11-09-0-you-can-now.md", "2026-11-09-0-mergepace-now.md", "2026-11-02-0-you-can-now.md", "2026-11-02-0-mergepace-now.md"} {
		b, err := fs.ReadFile(newsFiles(t), f)
		if err != nil {
			t.Fatal(err)
		}
		moved[f] = &fstest.MapFile{Data: b}
	}
	site, err := loadGuide(guide.Files, moved, "https://host/docs")
	if err != nil {
		t.Fatal(err)
	}
	p := site.pages["whats-new"]
	if p == nil || p.Title != "What's new" {
		t.Fatalf("page %+v", p)
	}
	want := []docHeading{
		{"week-of-9-november-2026", "Week of 9 November 2026", false},
		{"you-can-now", "You can now", true},
		{"earlier-weeks", "Earlier weeks", false},
	}
	if !reflect.DeepEqual(p.Contents, want) {
		t.Errorf("contents %v, want %v", p.Contents, want)
	}
	// The main page shows the newest week's first five entries in a line
	// each, the rest folded as bold leads linked to the week's page, and
	// one link for the older week.
	body := string(p.Body)
	has(t, body,
		`<li><a href="/docs/whats-new/2026-11-09"><strong>`,
		`<li><a href="/docs/whats-new/2026-11-02">Week of 2 November 2026</a></li>`)
	lacks(t, body, "Week of 2 November 2026</h2>")
	if n := strings.Count(body, "<details><summary>"); n != newsTop {
		t.Errorf("%d entries in a line each on the main page, want %d", n, newsTop)
	}
	has(t, body, "Every change this week")
	if n := strings.Count(body, `href="/docs/whats-new/2026-11-09"`); n != maxMainLeads+1 {
		// The newest leads, then one link to every change that week (#2935).
		t.Errorf("%d leads link to the week's page, want %d", n, maxMainLeads+1)
	}
	// The week's own page has every entry in full, as before the split.
	w := site.pages["whats-new/2026-11-09"]
	if w == nil || w.Title != "What's new: week of 9 November 2026" {
		t.Fatalf("week page %+v", w)
	}
	var got []int
	for _, sec := range strings.Split(string(w.Body), "<h2")[1:] {
		got = append(got, strings.Count(sec, "<li>"))
	}
	if !reflect.DeepEqual(got, []int{133}) {
		// 33 and 100 entries: none lost, the Mergepace now ones in the fold.
		t.Errorf("entries per section %v, want [133]", got)
	}
	has(t, string(w.Body),
		`<li><strong>Read where the time went, and what to change, from the API</strong>:`,
		`See <a href="https://host/docs/stats.md#reading-the-numbers-get-apiv1stats" rel="noopener noreferrer">Stats</a>.`,
		`See <a href="/docs/what-mergepace-keeps">What Mergepace keeps</a>.`,
		`<a href="/docs/how-to/pause-one-agent">How to pause one agent</a>`,
		`<a href="/docs/whats-new">All of What&#39;s new</a>`)
	if strings.Contains(body+string(w.Body), "](") {
		t.Error("What's new shows Markdown unrendered")
	}
	if site.pages["whats-new/2026-11-02"] == nil {
		t.Error("no page for the older week")
	}
	for _, q := range site.order {
		if strings.HasPrefix(q.Name, "whats-new/") {
			t.Errorf("%s is listed in the index", q.Name)
		}
	}
}

// What's new's main page stays short however many weeks there are
// (#2935): under 3,000 words, with every week reachable from it.
func TestWhatsNewMainPageShort(t *testing.T) {
	t.Parallel()

	site := guideSite(t)
	p := site.pages["whats-new"]
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(p.Body), " ")
	if n := len(strings.Fields(text)); n >= 3000 {
		t.Errorf("What's new's main page has %d words, want under 3,000", n)
	}
	files, _ := fs.Glob(newsFiles(t), "*.md")
	weeks := map[string]bool{}
	for _, f := range files {
		if f == "README.md" {
			continue
		}
		b, _ := fs.ReadFile(newsFiles(t), f)
		if e, ok := parseNewsEntry(string(b)); ok {
			weeks[e.week.Format(time.DateOnly)] = true
		}
	}
	newest := ""
	for w := range weeks {
		newest = max(newest, w)
	}
	for w := range weeks {
		if site.pages["whats-new/"+w] == nil {
			t.Errorf("no page for the week of %s", w)
		}
		// The newest week's entries show on the main page itself; it links
		// its own page only once more than newsTop entries fold away.
		if w != newest {
			has(t, string(p.Body), `href="/docs/whats-new/`+w+`"`)
		}
	}
}

// newsFiles are the What's new entries embedded with the guide.
func newsFiles(t *testing.T) fs.FS {
	t.Helper()
	news, err := fs.Sub(guide.Files, "whats-new")
	if err != nil {
		t.Fatal(err)
	}
	return news
}

// Every What's new file reads: README.md, or
// <YYYY-MM-DD>-<issue>-<short-name>.md (docs/guide/guide.go) whose front
// matter's week is the Monday of its date. A file that doesn't
// would be left off the page.
func TestWhatsNewEntriesRead(t *testing.T) {
	t.Parallel()

	_, _, bad, err := whatsNewSources(newsFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range bad {
		t.Errorf("docs/guide/whats-new/%s is left off What's new: start it with ---, week: <Monday's date>, kind: You can now (or Mergepace now), ---, then the entry, with no heading", f)
	}
	files, _ := fs.Glob(newsFiles(t), "*.md")
	nameRe := regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-\d+-[a-z0-9][a-z0-9-]*\.md$`)
	for _, f := range files {
		if f == "README.md" {
			continue
		}
		m := nameRe.FindStringSubmatch(f)
		if m == nil {
			t.Errorf("docs/guide/whats-new/%s: name it <YYYY-MM-DD>-<issue>-<short-name>.md, e.g. 2026-11-14-1925-pause-one-agent.md", f)
			continue
		}
		b, _ := fs.ReadFile(newsFiles(t), f)
		e, ok := parseNewsEntry(string(b))
		day, err := time.Parse(time.DateOnly, m[1])
		if !ok || err != nil {
			continue // reported above
		}
		if monday := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7)); !e.week.Equal(monday) {
			t.Errorf("docs/guide/whats-new/%s: week is %s, want %s (the Monday of %s)", f, e.week.Format(time.DateOnly), monday.Format(time.DateOnly), m[1])
		}
	}
}

// docs/guide/whats-new.md is no longer read once the entries make the
// page: one added again (from an old instruction) would be dropped
// silently, so it fails here with what to do instead.
func TestWhatsNewNoOldFile(t *testing.T) {
	t.Parallel()

	if _, err := fs.Stat(guide.Files, "whats-new.md"); err == nil {
		t.Error("docs/guide/whats-new.md is no longer read: put each entry in its own file under docs/guide/whats-new/ (see docs/guide/guide.go) and delete whats-new.md")
	}
}

// The page orders weeks newest first, "You can now" before "Mergepace
// now", the newest file first; files it can't read are left out and the
// page still renders.
func TestWhatsNewBuild(t *testing.T) {
	t.Parallel()

	entry := func(week, kind, body string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("---\nweek: " + week + "\nkind: " + kind + "\n---\n" + body)}
	}
	news := fstest.MapFS{
		"2026-11-03-old.md":     entry("2026-11-02", "Mergepace now", "- Old fix.\n"),
		"2026-11-10-a.md":       entry("2026-11-09", "Mergepace now", "- Checks A.\n"),
		"2026-11-12-b.md":       entry("2026-11-12", "mergepace now", "Checks B,\nnot a list item.\n"), // a Thursday: its week
		"2026-11-11-c.md":       entry("2026-11-09", "You can now", "- **Do C**: see [B](../how-to/b.md).\r\n"),
		"2026-11-13-nofront.md": {Data: []byte("- No front matter.\n")},
		"2026-11-13-kind.md":    entry("2026-11-09", "Fixed", "- Unknown kind.\n"),
		"2026-11-13-date.md":    entry("9 Nov", "You can now", "- Bad date.\n"),
		"2026-11-13-head.md":    entry("2026-11-09", "You can now", "## Week of 1 January 2020\n- Heading.\n"),
		"2026-11-13-empty.md":   entry("2026-11-09", "You can now", "\n"),
		"2026-11-13-open.md":    {Data: []byte("---\nweek: 2026-11-09\nkind: You can now\n- No closing line.\n")},
		"2026-11-13-twice.md":   {Data: []byte("---\nweek: 2026-11-09\nkind: You can now\nkind: Mergepace now\n---\n- Kind twice.\n")},
		"2026-11-13-extra.md":   {Data: []byte("---\nweek: 2026-11-09\nkind: You can now\nweeks: 2026-11-02\n---\n- Unknown key.\n")},
	}
	src, weeks, bad, err := whatsNewSources(news)
	if err != nil {
		t.Fatal(err)
	}
	wantBad := []string{"2026-11-13-date.md", "2026-11-13-empty.md", "2026-11-13-extra.md", "2026-11-13-head.md", "2026-11-13-kind.md", "2026-11-13-nofront.md", "2026-11-13-open.md", "2026-11-13-twice.md"}
	if !reflect.DeepEqual(bad, wantBad) {
		t.Errorf("left out %v, want %v", bad, wantBad)
	}
	want := "# What's new\n" +
		"\n## Week of 9 November 2026\n" +
		"\n### You can now\n\n:::details **Do C**\n- **Do C**: see [B](../how-to/b.md).\n:::\n" +
		"\n### Mergepace now\n\n:::details Checks B,\n- Checks B,\n  not a list item.\n:::\n:::details Checks A.\n- Checks A.\n:::\n" +
		// A quiet newest week still links its own page once (#2935).
		"\n[This week on its own page](2026-11-09.md)\n" +
		"\n## Earlier weeks\n\n- [Week of 2 November 2026](2026-11-02.md)\n"
	if src != want {
		t.Errorf("source\n%s\nwant\n%s", src, want)
	}
	wantWeek := "# What's new: week of 9 November 2026\n\n[All of What's new](README.md)\n" +
		"\n## You can now\n\n:::details **Do C**\n- **Do C**: see [B](../how-to/b.md).\n:::\n" +
		"\n## Mergepace now\n\n:::details Checks B,\n- Checks B,\n  not a list item.\n:::\n:::details Checks A.\n- Checks A.\n:::\n"
	if len(weeks) != 2 || weeks[0].name != "2026-11-09" || weeks[0].src != wantWeek || weeks[1].name != "2026-11-02" {
		t.Errorf("weeks %+v, want the week of 9 November with\n%s", weeks, wantWeek)
	}
	// A link to the page's README leads to the page, not the code host.
	guidePages := fstest.MapFS{"how-to/b.md": {Data: []byte("# B\n\nSee [news](../whats-new/README.md#top).\n")}}
	site, err := loadGuide(guidePages, news, "https://host/docs")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(site.pages["whats-new/2026-11-09"].Body), `<a href="/docs/how-to/b">B</a>`, "<li>Checks B,\nnot a list item.</li>", "<summary>Checks B,</summary>")
	has(t, string(site.pages["how-to/b"].Body), `<a href="/docs/whats-new#top">news</a>`)
	if site.order[0].Name != "whats-new" {
		t.Errorf("order starts with %q", site.order[0].Name)
	}
	// No entries: no page.
	if src, _, _, _ := whatsNewSources(fstest.MapFS{"README.md": {Data: []byte("# What's new\n")}}); src != "" {
		t.Errorf("no entries gave %q", src)
	}
}

// #2149: the guide's header is every page's, so the Organizations link
// shows there to the same people as elsewhere: whoever runs a server with
// a database, nobody else.
func TestDocsHeaderOrganizationsLink(t *testing.T) {
	t.Parallel()
	const link = `<a class="help-link org-link" href="/admin">Operator</a>`
	_, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	for _, path := range []string{"/docs", "/docs/getting-started"} {
		if code, body := get(t, noFollow(), site.URL+path); code != http.StatusOK || !strings.Contains(body, link) {
			t.Errorf("%s, server admin with a database: %d, no link\n%s", path, code, body)
		}
	}
	_, site = adminApp(t, nil, nil)
	if _, body := get(t, noFollow(), site.URL+"/docs"); strings.Contains(body, link) {
		t.Errorf("no database: link shown\n%s", body)
	}
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.Hosted = true // nobody signed in runs the hosted server
	if _, body := get(t, noFollow(), site.URL+"/docs"); strings.Contains(body, link) {
		t.Errorf("not a server admin: link shown\n%s", body)
	}
}

// #2182: behind the server's password, /docs and /privacy show no
// signed-in links to someone who hasn't typed it (fail closed), and the
// usual header once they have.
func TestDocsHeaderBehindPassword(t *testing.T) {
	t.Parallel()
	const link = `<a class="help-link org-link" href="/admin">Operator</a>`
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.UIToken = "pw"
	cfg := config.Default()
	cfg.PrivacyFile = writeLegal(t, "p.md", "# Our privacy\n\nWe keep little.\n")
	legal, err := loadLegal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	app.legal = legal
	c := noFollowT(t)
	// /privacy shares openPageData (legal.go) with /docs: checked here on
	// the same password app too (#2278).
	for _, path := range []string{"/docs", "/docs/getting-started", "/docs/not-there", "/privacy"} {
		_, body := get(t, c, site.URL+path)
		lacks(t, body, link, "account-menu", "Signed in")
	}
	if resp, _ := typePassword(t, c, site, "pw", "/docs"); pwCookie(resp) == nil {
		t.Fatal("the password didn't sign in")
	}
	for _, path := range []string{"/docs", "/privacy"} {
		code, body := get(t, c, site.URL+path)
		if code != http.StatusOK {
			t.Fatalf("%s answered %d after the password", path, code)
		}
		has(t, body, link, "account-menu", "Signed in")
	}
}

// #2811: /start opens the Setup tab, so Help's button says Setup.
func TestHelpButtonSaysSetup(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("templates/docs.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `href="/start">Setup</a>`) || strings.Contains(string(b), "four steps") {
		t.Error("Help's button should say Setup, not Get started or four steps")
	}
}

// repoPathRe is a docs/<page>.md or docs/<page>/ path in text people read.
var repoPathRe = regexp.MustCompile(`docs/[a-z][a-z0-9-]*(?:/[a-z][a-z0-9-]*)*(?:\.md|/)`)

// Help shows no repository paths (#2935): a docs/<page>.md mention or
// link reads as the page's name, linked when the guide has the page; a
// glob or a file named in a mention stays as written.
func TestDocsNoRepoPaths(t *testing.T) {
	t.Parallel()

	known := map[string]bool{"merge-rules": true, "how-to/pause-one-agent": true}
	p := renderDocIn("concepts", "# C\n\nSee docs/merge-rules.md and `docs/how-to/pause-one-agent`, [docs/agents](../agents/), "+
		"docs/worker/. Code in `docs/conf.py` or `docs/**` isn't a page.\n", docLinker("concepts", known, ""), known)
	body := string(p.Body)
	has(t, body,
		`<a href="/docs/merge-rules">Merge rules</a>`,
		`<a href="/docs/how-to/pause-one-agent">Pause one agent</a>`,
		"Agents, Worker.",
		`<code>docs/conf.py</code>`, `<code>docs/**</code>`)
	lacks(t, body, "docs/merge-rules.md", "docs/agents", "docs/worker")
	// Not inside a link's label either.
	known["agents"] = true
	p = renderDocIn("concepts", "[docs/agents](../agents/) and [the docs/merge-rules.md page](../merge-rules.md)\n", docLinker("concepts", known, ""), known)
	has(t, string(p.Body), `<a href="/docs/agents">Agents</a>`, `the <a href="/docs/merge-rules">Merge rules</a> page`)

	// And on every rendered guide page, no docs/<page> path is left.
	site := guideSite(t)
	for name, pg := range site.pages {
		if m := repoPathRe.FindString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(pg.Body), " ")); m != "" {
			t.Errorf("/docs/%s still shows the repository path %q: docs/ paths read as page names", name, m)
		}
	}
}

// The "On this page" heading isn't an h2 before the page's h1 (#2935).
func TestDocsHeadingOrder(t *testing.T) {
	t.Parallel()

	site, _, _ := signinApp(t)
	_, body := get(t, noFollow(), site.URL+"/docs/troubleshooting")
	i, j := strings.Index(body, "<h1"), strings.Index(body, "<h2")
	if i < 0 || j >= 0 && j < i {
		t.Errorf("an h2 comes before the page's h1 (h1 at %d, h2 at %d)", i, j)
	}
	has(t, body, `aria-label="On this page"`, "On this page</p>")
}

// Getting started says how many steps it has and lists that many (#2935).
func TestGettingStartedStepCount(t *testing.T) {
	t.Parallel()

	b, err := fs.ReadFile(guide.Files, "getting-started.md")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	n := len(regexp.MustCompile(`(?m)^## \d+\. `).FindAllString(src, -1))
	words := map[int]string{6: "six", 7: "seven", 8: "eight"}
	if !strings.Contains(src, "This guide has "+words[n]+" parts") {
		t.Errorf("getting-started.md lists %d numbered parts but its text doesn't say so: update \"This guide has … parts\"", n)
	}
	if strings.Contains(src, "these four steps") {
		t.Error("getting-started.md says \"these four steps\" before a list of more")
	}
}

// The built-in guide is rendered once per docs base and shared by every
// Server: rendering it per Server cost about 18 MB each (2026-11-21).
func TestBuiltGuideRenderedOnce(t *testing.T) {
	t.Parallel()

	a, err := builtGuide("https://host/docs-once")
	if err != nil {
		t.Fatal(err)
	}
	b, err := builtGuide("https://host/docs-once")
	if err != nil {
		t.Fatal(err)
	}
	if a != b || len(a.pages) == 0 {
		t.Fatalf("rendered twice or empty: %p %p (%d pages)", a, b, len(a.pages))
	}
	other, err := builtGuide("https://other/docs-once")
	if err != nil {
		t.Fatal(err)
	}
	if other == a {
		t.Fatal("another docs base shares the first base's pages")
	}
}

// A guide page names a tab the way a reader sees it: "**Team** tab",
// "the Setup tab", "Agents and Setup tabs".
var (
	docsBoldTab  = regexp.MustCompile(`\*\*([A-Z][A-Za-z]*(?: [a-z]+)*)\*\*\s+tabs?\b`)
	docsPlainTab = regexp.MustCompile(`\b([A-Z][a-z]+)(?: and ([A-Z][a-z]+))? tabs?\b`)
	repoNav      = regexp.MustCompile(`(?s)<nav aria-label="Repository">(.*?)</nav>`)
	navLink      = regexp.MustCompile(`(?s)<a [^>]*>(.*?)</a>`)
	navWord      = regexp.MustCompile(`^[A-Za-z][A-Za-z ]*`)
	levelTabText = regexp.MustCompile(`\{Text: "([^"]+)", Link:`)
)

// Every tab a guide page names is one a page draws. The repository's tabs
// come from the header the server renders; the organization's and the
// project's come from the tab list in the code that builds them. A page
// that names a tab that's gone (Setup is in the account menu, Agents is
// Team) fails here.
func TestDocsNameOnlyTabsThatExist(t *testing.T) {
	t.Parallel()

	site, _, _ := teamSite(t)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/team")
	nav := repoNav.FindStringSubmatch(body)
	if nav == nil {
		t.Fatalf("the repository page draws no Repository tabs:\n%s", body)
	}
	tabs := map[string]bool{}
	for _, a := range navLink.FindAllStringSubmatch(nav[1], -1) {
		if w := navWord.FindString(strings.TrimSpace(a[1])); w != "" {
			tabs[strings.TrimSpace(w)] = true
		}
	}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	level := 0
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range levelTabText.FindAllStringSubmatch(string(src), -1) {
			tabs[m[1]] = true
			level++
		}
	}
	if len(tabs) < 4 || level == 0 {
		t.Fatalf("found %d tabs, %d of them on organization and project pages: the header or the tab list moved", len(tabs), level)
	}

	err = fs.WalkDir(guide.Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "whats-new" {
				return fs.SkipDir // what's new says what was true when it shipped
			}
			return nil
		}
		if !strings.HasSuffix(p, ".md") {
			return nil
		}
		page, err := fs.ReadFile(guide.Files, p)
		if err != nil {
			return err
		}
		for _, m := range docsBoldTab.FindAllStringSubmatch(string(page), -1) {
			if !tabs[m[1]] {
				t.Errorf("%s names the %q tab, which no page draws", p, m[1])
			}
		}
		for _, m := range docsPlainTab.FindAllStringSubmatch(string(page), -1) {
			for _, name := range m[1:] {
				if name != "" && !tabs[name] {
					t.Errorf("%s names the %q tab, which no page draws", p, name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A week shows its first five entries in a line each and folds the rest
// under "Everything else"; five or fewer have no fold; no entry's text is
// lost (#5664).
func TestWhatsNewTopFive(t *testing.T) {
	t.Parallel()

	build := func(n int) (main, week string) {
		news := fstest.MapFS{}
		for i := 0; i < n; i++ {
			kind := "You can now"
			if i >= 4 {
				kind = "Mergepace now"
			}
			f := fmt.Sprintf("2026-11-10-%02d.md", i)
			body := fmt.Sprintf("- **Change %d.** Details of change %d.\n", i, i)
			news[f] = &fstest.MapFile{Data: []byte("---\nweek: 2026-11-09\nkind: " + kind + "\n---\n" + body)}
		}
		site, err := loadGuide(fstest.MapFS{}, news, "https://host/docs")
		if err != nil {
			t.Fatal(err)
		}
		return string(site.pages["whats-new"].Body), string(site.pages["whats-new/2026-11-09"].Body)
	}
	for _, page := range []int{0, 1} {
		main, week := build(7)
		body := []string{main, week}[page]
		want := []int{5 + 1, 5 + 1 + 2}[page] // the week's page folds each entry too
		if n := strings.Count(body, "<summary>"); n != want {
			t.Errorf("page %d: %d summaries, want %d", page, n, want)
		}
		i := strings.Index(body, `<details class="ui-fold"><summary>Everything else</summary>`)
		if i < 0 {
			t.Fatalf("page %d has no Everything else fold:\n%s", page, body)
		}
		if n := strings.Count(body[:i], "<summary>"); n != 5 {
			t.Errorf("page %d: %d lines before the fold, want 5", page, n)
		}
		has(t, body[i:], "<strong>Mergepace now</strong>")
	}
	_, week := build(7)
	for i := 0; i < 7; i++ {
		has(t, week, fmt.Sprintf("Details of change %d.", i))
	}
	main, week := build(5)
	lacks(t, main+week, "Everything else", "ui-fold")
	has(t, week, "Details of change 4.")
}

// A page that has a new name keeps its old address and the links to it from
// older What's new entries (#237).
func TestDocsMovedPages(t *testing.T) {
	t.Parallel()
	srv := appServer(t, "")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for old, now := range docsMoved {
		res, err := client.Get(srv.URL + "/docs/" + old)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusMovedPermanently || res.Header.Get("Location") != "/docs/"+now {
			t.Errorf("/docs/%s: %d to %q, want /docs/%s", old, res.StatusCode, res.Header.Get("Location"), now)
		}
		if code, _ := get(t, client, srv.URL+"/docs/"+now); code != http.StatusOK {
			t.Errorf("/docs/%s answers %d", now, code)
		}
		href, outside := docLinker("whats-new/x", map[string]bool{now: true}, "")("../" + old + ".md#a")
		if href != "/docs/"+now+"#a" || outside {
			t.Errorf("a link to %s leads to %q", old, href)
		}
	}
}
