package operator

import (
	"net/http"
	"strings"
	"testing"
)

// Every panel's address and the name the page's own address has for it lead to
// each other, and a name that is none leads nowhere.
func TestPanelAddresses(t *testing.T) {
	t.Parallel()
	for id, at := range map[string]string{"case-5": "/admin/case/5", "person-7": "/admin/person/7", "workspace-acme-co": "/admin/workspace/acme-co",
		"people": "/admin/people", "log": "/admin/log", "server": "/admin/server", "weak-spots": "/admin/weak-spots", "workspaces": "/admin/workspaces"} {
		if got := panelAddress(id); got != at {
			t.Errorf("%s opens %q, want %q", id, got, at)
		}
		if got := panelID(at + "?q=x"); got != id {
			t.Errorf("%s is named %q, want %q", at, got, id)
		}
	}
	for _, id := range []string{"", "case", "case-", "remove", "workspace-a/fix/1", "case-5?done=sent", "x-1", "//elsewhere.example"} {
		if got := panelAddress(id); got != "" {
			t.Errorf("%q opens %q", id, got)
		}
	}
}

// The page is Cases with rows; ?open= leads to the panel it names, for the
// operator only.
func TestCasesOpensTheNamedPanel(t *testing.T) {
	t.Parallel()
	s := site(t, twoCases(), true, "me")
	if code, to, _ := do(t, "GET", s.URL+"/admin?open=case-2", nil); code != http.StatusSeeOther || to != "/admin/case/2" {
		t.Errorf("open=case-2: %d %q", code, to)
	}
	if _, _, body := do(t, "GET", s.URL+"/admin?open=nothing", nil); !strings.Contains(body, "look: Workspaces") || !strings.Contains(body, "look: Log") {
		t.Errorf("a name that is none:\n%s", body)
	}
	other := site(t, twoCases(), false, "me")
	for _, path := range []string{"/admin?open=case-2", "/admin/server"} {
		if code, to, _ := do(t, "GET", other.URL+path, nil); code != http.StatusNotFound || to != "" {
			t.Errorf("%s for somebody else: %d %q", path, code, to)
		}
	}
}
