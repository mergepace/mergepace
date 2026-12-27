package web

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

// Saving the Settings page keeps the repository's added agent branch
// prefixes and accounts: the page doesn't show them, and dropping them
// would count fewer pull requests as agents' (looser).
func TestSettingsSaveKeepsAgentLists(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	addAgents(t, app.Settings, "acme/app", []string{"bot/"}, []string{"helper[bot]"})
	if resp, body := sendForm(t, c, site.URL, goodForm()); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok || st.Label != "ready" {
		t.Fatalf("not saved: %+v", st)
	}
	if len(st.AgentBranchPrefixes) != 1 || st.AgentBranchPrefixes[0] != "bot/" || len(st.AgentAuthors) != 1 || st.AgentAuthors[0] != "helper[bot]" {
		t.Fatalf("save dropped the agent lists: prefixes %q, accounts %q", st.AgentBranchPrefixes, st.AgentAuthors)
	}
}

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

// Saving the Settings page changes only the form's fields: Setup rows put
// off and "Reviewers at once", which the page doesn't show, stay as saved.
func TestSettingsSaveKeepsUnshownFields(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	st := settings.From("acme/app", app.Settings.Base)
	st.PutOff, st.ReviewParallel, st.UpdatedAt = []string{"task_label"}, 4, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if resp, body := sendForm(t, c, site.URL, goodForm()); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	got, ok := app.Settings.Get("acme/app")
	if !ok || got.Label != "ready" || got.MinAgents != 1 {
		t.Fatalf("not saved: %+v", got)
	}
	if len(got.PutOff) != 1 || got.PutOff[0] != "task_label" || got.ReviewParallel != 4 {
		t.Fatalf("save dropped fields the page doesn't show: put off %q, reviewers at once %d", got.PutOff, got.ReviewParallel)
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

// While the repository's ID can't be read, saving or resetting the
// Settings page is refused with 503 and Retry-After (nothing to fix: try
// again), and nothing changes (#1193).
func TestSettingsSaveAndResetWhileIDUnknown(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	addAgents(t, app.Settings, "acme/app", []string{"bot/"}, nil) // a row "Use the defaults" would rewrite
	before, _ := app.Settings.Get("acme/app")
	app.Settings.CurrentID = func(context.Context, string) (string, string) { return "", "" }
	for name, form := range map[string]url.Values{
		"save":  goodForm(),
		"reset": {"repo": {"acme/app"}, "action": {"reset"}},
	} {
		resp, body := sendForm(t, c, site.URL, form)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
			t.Fatalf("%s while the ID is unknown: %d Retry-After=%q\n%s", name, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
		if !strings.Contains(body, template.HTMLEscapeString(settings.ErrRepoIDUnknown.Error())) {
			t.Errorf("%s: the page doesn't say why:\n%s", name, body)
		}
		if after, _ := app.Settings.Get("acme/app"); !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed the settings: %+v, was %+v", name, after, before)
		}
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
