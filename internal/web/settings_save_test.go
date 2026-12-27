package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// "Use the defaults" keeps the added agent branch prefixes and accounts
// too: clearing them would count fewer pull requests as agents' (looser).
// The row stays when they are all that's left to keep.
func TestSettingsResetKeepsAgentLists(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	addAgents(t, app.Settings, "acme/app", []string{"bot/"}, []string{"helper[bot]"})
	if st, ok := app.Settings.Get("acme/app"); !ok || st.Merge != nil || st.StartsPaused {
		t.Fatalf("set up: %+v", st)
	}
	if resp, body := sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {"reset"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: %d\n%s", resp.StatusCode, body)
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok {
		t.Fatal("reset removed the row with the agent lists")
	}
	if len(st.AgentBranchPrefixes) != 1 || st.AgentBranchPrefixes[0] != "bot/" || len(st.AgentAuthors) != 1 || st.AgentAuthors[0] != "helper[bot]" {
		t.Fatalf("reset dropped the agent lists: prefixes %q, accounts %q", st.AgentBranchPrefixes, st.AgentAuthors)
	}
}

// A save or reset refused because the repository's ID couldn't be read
// just then is a temporary refusal (503 with Retry-After), as for the start
// budget; any other refusal is a setting to fix (422).
func TestSaveErrCode(t *testing.T) {
	t.Parallel()

	w := httptest.NewRecorder()
	if code := saveErrCode(w, settings.ErrRepoIDUnknown); code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("ID unknown: %d Retry-After=%q", code, w.Header().Get("Retry-After"))
	}
	w = httptest.NewRecorder()
	if code := saveErrCode(w, settings.ErrFull); code != http.StatusUnprocessableEntity || w.Header().Get("Retry-After") != "" {
		t.Fatalf("other: %d", code)
	}
}

// ---- The switch on: the pages read and write levels (#210) ----

// formLabel is a label field of a read page form. The choice and the folded
// typed box share the name; the last non-empty value is the one the server
// saves.
func formLabel(v url.Values, name string) string {
	out := ""
	for _, x := range v[name] {
		if x != "" {
			out = x
		}
	}
	return out
}
