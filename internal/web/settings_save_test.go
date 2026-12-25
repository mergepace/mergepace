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

// The focus order is picked from the repository's labels, kept in order,
// and reaches the router's config.
func TestSettingsFocusOrder(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<select id="focus1" name="focus" form="rules-form">`) || !strings.Contains(body, `<option value="security">`) || strings.Contains(body, `id="focus2"`) {
		t.Fatalf("one empty picker with the repository's labels expected:\n%s", body)
	}
	f := goodForm()
	f["focus"] = []string{"security", "", "docs"}
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	if got := app.Settings.Config("acme/app").Tasks.Focus; !reflect.DeepEqual(got, []string{"security", "docs"}) {
		t.Fatalf("saved focus = %v", got)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<option value="security" selected>`) || !strings.Contains(body, `id="focus3"`) {
		t.Fatalf("saved picks and one more picker expected:\n%s", body)
	}
	f["focus"] = []string{"docs", "Docs"}
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "each listed once") {
		t.Fatalf("duplicate: %d", resp.StatusCode)
	}
	f["focus"] = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "at most 10") {
		t.Fatalf("11 labels: %d", resp.StatusCode)
	}
}

// A repository can turn off a focus order the server sets, with the first
// picker's "no focus" choice and the same Save; the choice is offered only
// when the server sets a focus.
func TestSettingsNoFocus(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if strings.Contains(body, noFocusText) {
		t.Fatalf("no focus on the server, so no choice to turn it off expected:\n%s", body)
	}
	settleBackground(t, app)
	app.Settings.Base.Tasks.Focus = []string{"security"}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<option value="security" selected>`) || !strings.Contains(body, `<option value="`+template.HTMLEscapeString(noFocusChoice)+`">`+noFocusText) {
		t.Fatalf("the server's focus and the choice to turn it off expected:\n%s", body)
	}
	f := goodForm()
	f["focus"] = []string{noFocusChoice, "docs"}
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	if got := app.Settings.Config("acme/app").Tasks.Focus; len(got) != 0 {
		t.Fatalf("focus in force = %v, want none", got)
	}
	if st, _ := app.Settings.Get("acme/app"); !st.NoFocus || len(st.Focus) != 0 {
		t.Fatalf("saved: no focus %v, focus %v", st.NoFocus, st.Focus)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<option value="`+template.HTMLEscapeString(noFocusChoice)+`" selected>`+noFocusText) || strings.Contains(body, `id="focus2"`) {
		t.Fatalf("the no-focus choice picked, in one picker, expected:\n%s", body)
	}
	f["focus"] = []string{"docs"}
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	if got := app.Settings.Config("acme/app").Tasks.Focus; !reflect.DeepEqual(got, []string{"docs"}) {
		t.Fatalf("focus in force = %v, want [docs]", got)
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

// #1785: an admin held for too many refused changes is told so, with when
// to try again, on a settings save; a failed lookup still says GitHub
// couldn't be asked. Both are refused.
func TestSettingsSaveRefusedTooOften(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	before := app.Settings.Version()
	at := holdForRefusals(app, "octo", 1)
	want := (&refusedTooOften{login: "octo", until: at.Add(refusedWindow)}).Msg()
	st, b := postPage(t, c, srv.URL, "/r/acme/app/settings", url.Values{"action": {"save"}})
	if st == http.StatusSeeOther || !strings.Contains(b, htmlText(strings.SplitN(want, " after ", 2)[0])) || !strings.Contains(b, "data-time-only") {
		t.Fatalf("held: %d, want %q in\n%s", st, want, b)
	}
	if strings.Contains(b, "check your access with GitHub") {
		t.Fatal("held: still says GitHub couldn't be asked")
	}
	forgetPerms(app)
	h.mu.Lock()
	h.octo = "outage"
	h.mu.Unlock()
	st, b = postPage(t, c, srv.URL, "/r/acme/app/settings", url.Values{"action": {"save"}})
	if st == http.StatusSeeOther || !strings.Contains(b, "check your access with GitHub") || strings.Contains(b, "Too many changes") {
		t.Fatalf("outage: %d\n%s", st, b)
	}
	if app.Settings.Version() != before {
		t.Fatal("a refused save changed the settings")
	}
}

// "Fix merge conflicts in agents' pull requests" shows on the Settings
// page, saves and reads back, and turning it off or on asks for no
// "Looser:" confirmation.
func TestSettingsConflicts(t *testing.T) {
	t.Parallel()

	site, app, _ := teamSite(t)
	c := noFollow()
	if cfg := app.Settings.Config("acme/app"); !cfg.ConflictsOn() {
		t.Fatal("not on by default")
	}
	// Off: saved without a confirmation.
	f := goodForm() // the box is not ticked
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if got, _ := app.Settings.Get("acme/app"); got.Conflicts != "off" || app.Settings.Config("acme/app").ConflictsOn() {
		t.Fatalf("saved %+v", got)
	}
	// The Rules page shows the box, unticked.
	if _, page := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(page, `name="conflicts"`) || strings.Contains(page, `value="on" checked form="rules-form"> Fix merge conflicts`) {
		t.Fatalf("rules page with conflicts off:\n%s", page)
	}
	// On again: nothing is saved for it, and no "Looser:" line.
	f = goodForm()
	f.Set("conflicts", "on")
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther || strings.Contains(body, "Looser") {
		t.Fatalf("on: %d\n%s", resp.StatusCode, body)
	}
	if got, _ := app.Settings.Get("acme/app"); got.Conflicts != "" || !app.Settings.Config("acme/app").ConflictsOn() {
		t.Fatalf("saved %+v", got)
	}
	// ... and ticked once it's on.
	if _, page := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(page, `name="conflicts" value="on" checked form="rules-form"> Fix merge conflicts`) {
		t.Fatalf("rules page with conflicts on:\n%s", page)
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
