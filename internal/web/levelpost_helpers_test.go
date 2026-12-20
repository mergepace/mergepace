package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// wantPosted posts f to target on o and checks the answer: its status
// (any when code is 0), the saves made so far, and words on the page. It
// says what failed, named what, and reports whether all held.
func wantPosted(t *testing.T, o *levelPageSite, what, target string, f url.Values, code, saves int, words ...string) bool {
	t.Helper()
	got, page := o.post(target, f)
	ok := (code == 0 || got == code) && len(o.fl.savesMade()) == saves
	for _, w := range words {
		ok = ok && strings.Contains(page, w)
	}
	if !ok {
		t.Errorf("%s: %d, %d saves; want %d, %d saves and %q\n%s", what, got, len(o.fl.savesMade()), code, saves, words, page)
	}
	return ok
}

// wantLinkedTo checks that a Link to press answered with a redirect to
// loc, and that the code account (github.com, ownerID) is now linked to
// the workspace id.
func wantLinkedTo(t *testing.T, w *httptest.ResponseRecorder, f *orgPageStore, loc, ownerID, id string) {
	t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != loc || f.linkedTo("github.com", ownerID) != id {
		t.Fatalf("linking %s: %d to %q, linked to %q", ownerID, w.Code, w.Header().Get("Location"), f.linkedTo("github.com", ownerID))
	}
}
