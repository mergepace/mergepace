package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Words that say a new number ask before the save, and either answer saves
// once; the Saved line says what changed.
func TestPrinciplesNumberInWordsAsks(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	words := func(n string) string { return "Keep a pull request to " + n + " changed lines or fewer." }
	if code, body := principlesPost(t, c, srv.URL, newPrinciple("Small PRs", url.Values{"kind": {"max_lines"}, "number": {"400"}, "text": {words("400")}})); code != http.StatusOK {
		t.Fatalf("add: %d\n%s", code, body)
	}
	edit := func(extra url.Values) url.Values {
		return newPrinciple("Small PRs", mergeValues(url.Values{"id": {"p1"}, "kind": {"max_lines"}, "number": {"400"}, "text": {words("50")}, "when_fails": {"warn"}}, extra))
	}
	code, body := principlesPost(t, c, srv.URL, edit(nil))
	if code != http.StatusConflict || !strings.Contains(body, "Mergepace still checks 400 lines. Check 50 too?") ||
		!strings.Contains(body, "Check 50") || !strings.Contains(body, "Only change the words") {
		t.Fatalf("ask: %d\n%s", code, principlesSection(t, body))
	}
	if got := ownPrinciples(t, app); got[0].Check.Max != 400 || got[0].Text != words("400") {
		t.Fatalf("saved before asking: %+v", got)
	}
	code, body = principlesPost(t, c, srv.URL, edit(url.Values{"number_choice": {"words"}}))
	if code != http.StatusOK {
		t.Fatalf("words only: %d\n%s", code, body)
	}
	if got := ownPrinciples(t, app); got[0].Check.Max != 400 || got[0].Text != words("50") {
		t.Fatalf("words only: %+v", got)
	}
	code, body = principlesPost(t, c, srv.URL, newPrinciple("Small PRs", url.Values{"id": {"p1"}, "kind": {"max_lines"}, "number": {"50"}, "number_choice": {"check"}, "text": {words("50")}}))
	if code != http.StatusOK || !strings.Contains(body, "400 lines → 50 lines") {
		t.Fatalf("check too: %d\n%s", code, principlesSection(t, body))
	}
	if got := ownPrinciples(t, app); got[0].Check.Max != 50 {
		t.Fatalf("check too: %+v", got)
	}
}

func mergeValues(a, b url.Values) url.Values {
	for k, v := range b {
		a[k] = v
	}
	return a
}
