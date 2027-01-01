package sources_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// What carries meaning on a page reaches the agent: cells stay apart, code
// keeps its indentation, lists their numbers and links their address.
func TestHTMLToTextKeepsMeaning(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ page, want string }{
		"table": {`<table><tr><th>Plan</th><th>Price</th></tr><tr><td><p>Small</p></td><td>10 | <b>20</b></td></tr></table>`,
			"| Plan | Price |\n| --- | --- |\n| Small | 10 \\| 20 |"},
		"table that only places": {`<table><tr><td><h1>Guide</h1><p>One.</p><table><tr><td>a</td><td>b</td></tr></table></td><td>Two.</td></tr></table>`,
			"# Guide\n\nOne.\n\n| a | b |\n| --- | --- |\n\nTwo."},
		"table with line numbers beside the code": {`<table><tr><td><pre>1
2</pre></td><td><pre>a:
  b: c</pre></td></tr></table>`, "```\n1\n2\n```\n\n```\na:\n  b: c\n```"},
		"code": {"<p>Like this:</p><pre class=\"x\"><code class=\"language-python\">\ndef f():\n    if a &lt; b:\n\n        return <span>\"x\"</span>\n</code></pre><p>Done.</p>",
			"Like this:\n\n```python\ndef f():\n    if a < b:\n\n        return \"x\"\n```\n\nDone."},
		"code a box for each line": {`<pre data-language="yaml"><code><div class="l"><div class="c">ci:</div></div><div class="l"><div class="c">  <span>rerun</span>: true</div></div></code></pre>`,
			"```yaml\nci:\n  rerun: true\n```"},
		"code that holds a fence": {"<pre>```\na\n```</pre>", "````\n```\na\n```\n````"},
		"numbers": {`<ol><li><p>First</p></li><li>Second<ul><li>a</li><li>b</li></ul></li></ol><ol start="7"><li>Seventh</li></ol>`,
			"1. First\n2. Second\n   - a\n   - b\n7. Seventh"},
		"code in a list":       {"<ul><li>Run<pre>a\n  b</pre></li></ul>", "- Run\n  ```\n  a\n    b\n  ```"},
		"an item with no text": {"<ul><li></li><li> </li><li>x</li></ul><p>42.</p>", "- x\n\n42."},
		"links": {`<p>See <a class="a" href="https://example.com/a_(b)">the guide </a>, <a href="/docs">docs</a>, <a href="#top">top</a> and <a href="https://example.com">https://example.com</a>.</p>`,
			"See [the guide](https://example.com/a_%28b%29) , docs, top and https://example.com."},
		"a link that runs code": {`<p><a href="javascript:alert(1)">press</a></p>`, "press"},
		"a heading's own mark":  {`<h2>Rules <a href="#rules">#</a></h2><p>Be kind.</p>`, "## Rules\n\nBe kind."},
		"a box around":          {`<h1><div>Guide</div></h1><div>a</div><div>b</div>`, "# Guide\n\na\nb"},
		"menus":                 {`<header><a href="/">Home</a></header><nav><ul><li>Docs</li></ul></nav><article><header><h1>Guide</h1></header><p>Text.</p><footer>By Ann</footer></article><button>Copy</button><footer>Cookies</footer>`, "# Guide\n\nText.\n\nBy Ann"},
		"its main part":         {`<div>Accept cookies</div><main id="m"><header><h1>Guide</h1></header><nav>On this page</nav><p>Text.</p></main><div>Chat with us</div>`, "# Guide\n\nText."},
		"an empty main part":    {`<main></main><p>Text.</p>`, "Text."},
		"nothing but a menu":    {`<nav><a href="https://example.com/a">A</a></nav>`, "[A](https://example.com/a)"},
		"marks of our own":      {"<p>a\x00b\x010\x01\x02c</p>", "ab0c"},
		"a break in the source": {"<p>one\n  two</p>", "one two"},
	} {
		if _, got := sources.HTMLToText(tc.page); got != tc.want {
			t.Errorf("%s: got\n%q\nwant\n%q", name, got, tc.want)
		}
	}
}

// Broken pages are read as far as they go.
func TestHTMLToTextOfBrokenPages(t *testing.T) {
	t.Parallel()
	for _, page := range []string{"<", "<pre>", "<pre>a", "</li></ul></table></a></nav>", "<table><tr><td>a", "<ul><li><ol><li>", "<script>a", "<a href=\"x", "<title>", "<h1>", "<nav>", "<!--"} {
		_, _ = sources.HTMLToText(page)
	}
	if _, got := sources.HTMLToText("<p>a</p><table><tr><td>b</td></tr>"); !strings.Contains(got, "a") || !strings.Contains(got, "b") {
		t.Errorf("a table never closed lost its text: %q", got)
	}
}

// A page's own links keep a whole address, so an agent can name the page.
func TestWebLinksAreWhole(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Web{}).Spec())
	f.Serve(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Guide</title><p>See <a href="../tests">tests</a>.</p>`))
	})
	doc, err := sources.Fetch(context.Background(), &sources.Web{Client: f.Client}, f.URL+"/docs/guide/")
	if want := "See [tests](" + f.URL + "/docs/tests)."; err != nil || doc.Text != want || doc.Title != "Guide" {
		t.Errorf("doc %+v, err %v, want text %q", doc, err, want)
	}
}
