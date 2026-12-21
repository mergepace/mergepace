package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The page's Content-Security-Policy has no 'unsafe-eval' (#5655, #5689), so
// nothing the app serves may make htmx or the page evaluate a string: a
// trigger filter, hx-on, a js: value, eval( or new Function(. The shared
// vendor script htmx.min.js is not scanned: it holds the evaluator itself.
var evalPatterns = regexp.MustCompile(`hx-trigger=(?:"[^"]*\[|'[^']*\[)|hx-on[:\-a-zA-Z]*=|hx-(?:vals|headers|vars)=["']\s*(?:js|javascript):|\beval\s*\(|\bnew\s+Function\s*\(|\bFunction\s*\(\s*["'` + "`" + `]`)

func TestCSPEvalNoEvaluatedText(t *testing.T) {
	t.Parallel()

	var files []string
	for _, glob := range []string{"templates/*.html", "static/*.js", "*.go"} {
		m, err := filepath.Glob(glob)
		if err != nil || len(m) == 0 {
			t.Fatalf("no files match %s: %v", glob, err)
		}
		files = append(files, m...)
	}
	for _, f := range files {
		if filepath.Base(f) == "htmx.min.js" || strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// Most files hold none of the words the pattern looks for: a plain
		// substring check first keeps this scan of every file cheap under
		// -race, so it doesn't starve the tests running beside it.
		text := string(b)
		if !strings.Contains(text, "hx-") && !strings.Contains(text, "eval") && !strings.Contains(text, "Function") {
			continue
		}
		if m := evalPatterns.FindString(text); m != "" {
			t.Errorf("%s makes the page evaluate text, which the CSP blocks (no unsafe-eval): %s. Use data attributes or plain code instead.", f, m)
		}
	}
}

func TestCSPEvalPatternCatches(t *testing.T) {
	t.Parallel()

	for _, s := range []string{
		`<form hx-trigger="click[detail>0]">`,
		`<form hx-trigger='keyup[key=="Enter"]'>`,
		`<a hx-on:click="x()">`,
		`<a hx-vals='js:{a:1}'>`,
		`<a hx-headers="js:{a:1}">`,
		`x = eval("1")`,
		`f = new Function("return 1")`,
	} {
		if !evalPatterns.MatchString(s) {
			t.Errorf("the pattern misses %q", s)
		}
	}
	for _, s := range []string{`<a hx-trigger="change" hx-vals='{"a":"b"}'>`, `retrieval(`} {
		if evalPatterns.MatchString(s) {
			t.Errorf("the pattern wrongly flags %q", s)
		}
	}
}
