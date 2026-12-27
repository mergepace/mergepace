package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// #6056: (Trusted CI statuses, the fourth, is tested with its own fixtures in rules_ci_test.go.) The Rules page's folds with a form of their own start closed
// without their contents, and fill when opened.

// rulesPartInside is what each lazy fold holds once it is drawn.
var rulesPartInside = map[string]string{
	"no-tests": `id="no-tests-list"`,
	"tasks":    `id="source-github"`,
}

func rulesFoldGet(t *testing.T, site, part string, hx bool) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, site+"/r/acme/app/rules/fold?part="+part, nil)
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// #6056: Rules' More starts closed and fills when it is opened, through the
// shared lazyfold (#6055).

// Each part of Customize is a fold that says what it is set to now: closed
// on the plain load, open where a link names a part in it, and all open on
// a full page that answers a save or a question.
func TestCustomizeFoldsSayTheirValue(t *testing.T) {
	t.Parallel()
	srv, _, _ := mergeSite(t)
	page := func(q string) string {
		_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules"+q)
		return b
	}
	tag := func(b, id string) string {
		_, after, ok := strings.Cut(b, `<details class="limit-group" id="fold-`+id+`"`)
		if !ok {
			t.Fatalf("no fold %s", id)
		}
		head, _, _ := strings.Cut(after, "</summary>")
		return head
	}
	folds := []string{"mode", "answers", "open-prs", "agents", "safety"}
	plain := page("")
	for _, id := range folds {
		head := tag(plain, id)
		if !strings.HasPrefix(head, "><summary>") {
			t.Errorf("%s is open on the plain load: %s", id, head)
		}
		if strings.Contains(head, `<span class="hint"></span>`) {
			t.Errorf("%s doesn't say what it is set to: %s", id, head)
		}
	}
	if head := tag(plain, "safety"); !strings.Contains(head, "merges an hour") {
		t.Errorf("Merge safety says %s", head)
	}
}
