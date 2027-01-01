package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Go away's panel asks what the dialog asked, says why it did nothing, and
// brings the page's own notice along; I'm back and the yes button are in it too.
func TestAwayPanel(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	self := url.Values{"panel": {"/r/acme/app/panel/away"}}
	press := func(at string, more url.Values) string {
		t.Helper()
		form := url.Values{"panel": self["panel"]}
		for k, v := range more {
			form[k] = v
		}
		code, _, body := p.hx(http.MethodPost, "/r/acme/app/away"+at, form)
		if code != http.StatusOK || !strings.Contains(body, `data-panel="away"`) {
			t.Fatalf("%s: %d\n%s", at, code, body)
		}
		return body
	}
	body := press("", url.Values{"date": {"2001-01-01"}})
	wantIn(t, "a day gone by", body, `role="alert"`, `name="date"`)
	if awaySaved(p.app).Away != nil {
		t.Fatal("a day gone by was saved")
	}
	day := p.app.Now().UTC().AddDate(0, 0, 3)
	body = press("", url.Values{"date": {day.Format(awayDay)}, "pause": {"1"}, "merge": {"1"}})
	wantIn(t, "away", body, "Away until "+day.Format("Mon Jan 2"), ">I'm back<", `id="away-block" hx-swap-oob="true"`, `id="pause-block" hx-swap-oob="true"`)
	if st := awaySaved(p.app); st.AwayOn(p.app.Now()) == nil || st.Paused == nil || st.ModeNow() != settings.ModeHandOut {
		t.Fatalf("saved %+v", st)
	}
	body = press("/end", nil)
	wantIn(t, "back", body, "What you ticked before you left is still on:", "Looser: ", ">Go back to before<", `name="date"`)
	if st := awaySaved(p.app); st.Paused == nil {
		t.Fatal("coming back resumed by itself")
	}
	press("/use", nil)
	if st := awaySaved(p.app); st.Paused != nil || st.ModeNow() != settings.ModeFull {
		t.Fatalf("the yes button left %+v", st)
	}
	p.setPerm("write")
	wantNotIn(t, "not an admin", p.open("away"), `name="date"`, `action="/r/acme/app/away"`)
	wantIn(t, "not an admin", press("", url.Values{"date": {day.Format(awayDay)}}), "Only the repository's admins")
}

// A group is never called a project on the pages of a workspace.
func TestGroupsHaveOneName(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	tags := regexp.MustCompile(`(?s)<[^>]*>`)
	for _, at := range []string{"/w/fabrikam", "/w/fabrikam?open=group", "/w/fabrikam/p/" + apiProjectID} {
		page := mustGet(t, o, at)
		if words := tags.ReplaceAllString(page, " "); regexp.MustCompile(`(?i)\bprojects?\b`).MatchString(words) {
			t.Errorf("%s says project: %s", at, regexp.MustCompile(`(?i).{0,60}\bprojects?\b.{0,40}`).FindString(words))
		}
	}
	// Entries saved while groups were called projects keep their words.
	e := store.AuditLine{Level: apiOrg, What: "repository left", Summary: "acme/app left project Mobile app: it moved to another account."}
	if names, known := auditRepos(e); !known || len(names) != 1 || names[0] != "acme/app" {
		t.Errorf("an old entry: %q %v", names, known)
	}
	d, _ := levels.Lookup(levels.Merge)
	at := levels.Ref{Kind: levels.Group, Name: "Mobile app"}
	was := strings.Replace(lockSummary(at, d, levels.Locked), "group Mobile app", "project Mobile app", 1)
	if got := auditSettingHead(at, d, was+" Looser: x."); got != lockSummary(at, d, levels.Locked) {
		t.Errorf("an old lock reads %q", got)
	}
}

// Whoever used the app under its old names is told the new ones once; a new
// person never is.
func TestNewNamesToldOnce(t *testing.T) {
	t.Parallel()
	const notice = "Rules is now Merging and Knowledge"
	p := newPanelSite(t)
	at := p.srv.URL + "/r/acme/app/"
	for _, tab := range []string{"today", "merging"} {
		if _, page := get(t, p.c, at+tab); strings.Contains(page, notice) {
			t.Errorf("a new person is told on %s", tab)
		}
	}
	u, _ := url.Parse(p.srv.URL)
	p.c.Jar.SetCookies(u, []*http.Cookie{{Name: namesCookie, Path: "/", MaxAge: -1}})
	if _, page := get(t, p.c, at+"merging"); strings.Count(page, notice) != 1 {
		t.Error("somebody who knew Rules isn't told")
	}
	if _, page := get(t, p.c, at+"today"); strings.Contains(page, notice) {
		t.Error("told twice")
	}
}

// A refused value is tied to what is wrong with it, and what was saved gets
// the focus, so both are read out.
func TestPanelIsReadOut(t *testing.T) {
	t.Parallel()
	body := renderPart(t, "mp-panel", &ui.Panel{ID: "x", Title: "X", Problem: "Type a number.", Save: &ui.Action{Label: "Save", Post: "/x"},
		Fields: []ui.PanelField{{Name: "a", Label: "A", Wrong: true}, {Name: "b", Label: "B"}}})
	wantIn(t, "wrong", body, `<div id="panel-problem"><div tabindex="-1" data-focus`, `name="a" value="" autocomplete="off" autocapitalize="off" spellcheck="false" aria-invalid="true" aria-describedby="panel-problem"`)
	if n := strings.Count(body, "aria-describedby"); n != 1 {
		t.Errorf("%d fields are tied to the problem, want 1", n)
	}
	wantIn(t, "saved", renderPart(t, "mp-panel", &ui.Panel{ID: "x", Title: "X", Saved: &ui.Saved{What: "a → b"}}), `<div tabindex="-1" data-focus><div class="ui-saved" role="status">`)
}
