package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/message"
)

// The messages gallery shows every message of the catalogue in each of its
// places (docs/design/messages, "How it stays this way").
func TestDevMessagesShowsEveryMessage(t *testing.T) {
	t.Parallel()
	w := newWebTest(t) // no sign-in: the person at the screen runs the server
	code, body := get(t, w.Srv.Client(), w.Srv.URL+"/dev/messages")
	if code != http.StatusOK {
		t.Fatalf("GET /dev/messages = %d", code)
	}
	for _, e := range message.Catalogue() {
		has(t, body, `class="mp-section"`)
		if !strings.Contains(body, ">"+strings.ReplaceAll(e.Name, "'", "&#39;")+"<") {
			t.Errorf("the gallery doesn't show %q", e.Name)
		}
		for _, p := range e.Places {
			if !strings.Contains(body, "<h3>"+string(p)+"</h3>") {
				t.Errorf("the gallery doesn't show %q as a %s", e.Name, p)
			}
		}
	}
	if c := strings.Count(body, "<h1"); c != 1 {
		t.Errorf("the gallery has %d h1, want 1", c)
	}
}

// Only server admins see the gallery; on the hosted server nobody else does.
func TestDevMessagesHiddenFromOthers(t *testing.T) {
	t.Parallel()
	checkDevHiddenFromOthers(t, "/dev/messages")
}

// checkDevHiddenFromOthers checks that a dev gallery is a 404 on the
// hosted server for anyone who isn't a server admin.
func checkDevHiddenFromOthers(t *testing.T, path string) {
	t.Helper()
	w := newWebTest(t, withServer(func(s *Server) { s.Hosted = true }))
	if code, _ := get(t, w.Srv.Client(), w.Srv.URL+path); code != http.StatusNotFound {
		t.Errorf("hosted, not an admin: GET %s = %d, want 404", path, code)
	}
}
