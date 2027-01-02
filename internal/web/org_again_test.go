package web

import (
	"net/url"
	"testing"
)

// Try again on the failed-check notice goes back to the same Home page,
// with the view and the Find text the person had.
func TestOrgAgainKeepsViewAndSearch(t *testing.T) {
	t.Parallel()
	q := url.Values{"q": {"api"}, "show": {orgShowNeeds}}
	d := orgData{View: orgViewOf(q)}
	got, err := url.Parse(d.Again())
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/" || got.Query().Get("q") != "api" || got.Query().Get("show") != orgShowNeeds {
		t.Fatalf("Again() = %q, want Home with q=api and show=%s", d.Again(), orgShowNeeds)
	}
	if plain := (orgData{View: orgViewOf(url.Values{})}).Again(); plain != "/" {
		t.Fatalf("Again() with no view = %q, want /", plain)
	}
}
