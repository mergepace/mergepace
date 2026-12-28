package web

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// The side panels (panelroutes.go, panelsave.go): Review Focus 1, 2, 3 and 5
// of the lean pages, and what every panel does.

// panelSite is a signed-in admin's site with settings and history at levels.
type panelSite struct {
	t   *testing.T
	srv *httptest.Server
	app *Server
	h   *prHost
	hl  *histLevels
	c   *http.Client
}

func newPanelSite(t *testing.T) *panelSite {
	t.Helper()
	srv, app, h, hl, c := undoSite(t)
	app.Config.AppErrors.Orgs = []string{"acme"}
	return &panelSite{t: t, srv: srv, app: app, h: h, hl: hl, c: c}
}

func (p *panelSite) hx(method, path string, form url.Values) (int, http.Header, string) {
	p.t.Helper()
	return panelHX(p.t, p.c, p.srv.URL, method, path, form)
}

func panelHX(t *testing.T, c *http.Client, site, method, path string, form url.Values) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(method, site+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "panel")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, html.UnescapeString(string(b))
}

// open is panel id of acme/app as htmx gets it.
func (p *panelSite) open(id string) string {
	p.t.Helper()
	code, _, body := p.hx(http.MethodGet, "/r/acme/app/panel/"+id, nil)
	if code != http.StatusOK || !strings.Contains(body, `<div id="panel" class="mp-panel" data-panel="`+id+`" `) {
		p.t.Fatalf("panel %s: %d\n%s", id, code, body)
	}
	return body
}

var (
	panelFormRe  = regexp.MustCompile(`(?s)<form class="mp-panel-form".*?</form>`)
	panelInputRe = regexp.MustCompile(`<input type="(hidden|radio|checkbox|text|number)" name="([^"]+)" value="([^"]*)"([^>]*)>`)
	panelListRe  = regexp.MustCompile(`(?s)<select name="([^"]+)"([^>]*)>.*?<option value="([^"]*)" selected>`)
	panelAreaRe  = regexp.MustCompile(`(?s)<textarea name="([^"]+)"([^>]*)>(.*?)</textarea>`)
	panelUndoRe  = regexp.MustCompile(`name="undo" value="([^"]*)"`)
	looserFormRe = regexp.MustCompile(`(?s)<div class="ui-looser".*?</form>`)
)

// panelForm is what a browser would send with the panel's form as it stands.
func panelForm(panel string) url.Values {
	form := url.Values{}
	block := panelFormRe.FindString(panel)
	for _, m := range panelInputRe.FindAllStringSubmatch(block, -1) {
		if strings.Contains(m[4], "disabled") || (m[1] == "radio" || m[1] == "checkbox") && !strings.Contains(m[4], "checked") {
			continue
		}
		if m[1] == "checkbox" {
			form.Add(m[2], m[3])
			continue
		}
		form.Set(m[2], m[3])
	}
	for _, m := range slices.Concat(panelAreaRe.FindAllStringSubmatch(block, -1), panelListRe.FindAllStringSubmatch(block, -1)) {
		if !strings.Contains(m[2], "disabled") {
			form.Set(m[1], m[3])
		}
	}
	return form
}

// panelUseIt is what the yes button on a "Looser:" question sends.
func panelUseIt(panel string) url.Values {
	form := url.Values{}
	for _, m := range panelInputRe.FindAllStringSubmatch(looserFormRe.FindString(panel), -1) {
		form.Add(m[2], m[3])
	}
	return form
}

// save posts the panel's form with set over it, saying yes to "Looser:".
func (p *panelSite) save(id string, set url.Values) string {
	p.t.Helper()
	form := panelForm(p.open(id))
	for k, v := range set {
		form[k] = v
	}
	code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
	if strings.Contains(body, `class="ui-looser"`) {
		code, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+id, panelUseIt(body))
	}
	if code != http.StatusOK {
		p.t.Fatalf("saving %s: %d\n%s", id, code, body)
	}
	return body
}

// setPerm changes octo's access to acme/app on the code host.
func (p *panelSite) setPerm(perm string) {
	p.h.mu.Lock()
	p.h.octo = perm
	p.h.mu.Unlock()
	forgetPerms(p.app)
}

func (p *panelSite) saved(s levels.Setting) any {
	p.hl.mu.Lock()
	defer p.hl.mu.Unlock()
	if p.hl.repo == nil {
		return nil
	}
	return p.hl.repo.Level.Settings[s].Value
}

// A saved value the panel can't offer is a choice of its own, picked, and
// saving something else in the same panel never changes it.
func TestPanelKeepsAValueItCantOffer(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.save("limits", url.Values{"claim_minutes.other": {"75"}})
	body := p.open("limits")
	wantIn(t, "limits", body, `name="claim_minutes" value="75" checked`, "75 minutes", `name="claim_minutes" value="120"`)
	p.save("limits", url.Values{"review_rounds": {"2"}})
	if got := p.saved(levels.ClaimMinutes); got != 75 {
		t.Errorf("claim_minutes is %v after saving the rounds, want 75", got)
	}
	if got := p.saved(levels.ReviewRounds); got != 2 {
		t.Errorf("review_rounds is %v, want 2", got)
	}
	if got := p.saved(levels.RunMinutes); got != nil {
		t.Errorf("run_minutes was saved as %v though nobody touched it", got)
	}
}

// Two people have the same panel open: the later save is refused in the
// panel, which then shows the newer value.
func TestPanelConflictShowsTheNewerValue(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	late := panelForm(p.open("speed"))
	p.save("speed", url.Values{"merge.max_per_hour": {"10"}})
	late.Set("merge.max_per_hour", "60")
	code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/speed", late)
	if code != http.StatusOK || p.saved(levels.MaxPerHour) != 10 {
		t.Fatalf("%d, saved %v; want nothing saved over the first\n%s", code, p.saved(levels.MaxPerHour), body)
	}
	wantIn(t, "late", body, "Nothing was saved", `role="alert"`, `name="merge.max_per_hour" value="10" checked`)
	wantNotIn(t, "late", body, `value="60" checked`)
}

// Somebody who may not change settings sees the value and why; the post is
// refused, with and without script.
func TestPanelReadOnly(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"write", "none"} {
		p := newPanelSite(t)
		p.save("speed", url.Values{"merge.max_per_hour": {"10"}})
		form := panelForm(p.open("speed"))
		p.setPerm(perm)
		form.Set("merge.max_per_hour", "5")
		code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/speed", form)
		if p.saved(levels.MaxPerHour) != 10 {
			t.Fatalf("%s: saved %v", perm, p.saved(levels.MaxPerHour))
		}
		if code != http.StatusOK {
			t.Errorf("%s: %d, want the refusal in the panel", perm, code)
		}
		wantIn(t, "refused", body, "Nothing was saved", "admin")
		shown := p.open("speed")
		wantIn(t, "read only", shown, `name="merge.max_per_hour" value="10" checked disabled`, "admin")
		wantNotIn(t, "read only", shown, `type="submit"`)
		if code, _ := undoPost(t, p.c, p.srv.URL, "/r/acme/app/panel/speed", form); code != http.StatusForbidden {
			t.Errorf("without script: %d, want 403", code)
		}
	}
}

// A repository the person can't see has no panel, to read or to post to.
func TestPanelOfAnotherRepository(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		code, _, body := p.hx(method, "/r/other/secret/panel/speed", url.Values{"merge.max_per_hour": {"5"}})
		if code != http.StatusNotFound || strings.Contains(body, "Merges an hour") {
			t.Errorf("%s: %d\n%s", method, code, body)
		}
	}
}

// Without script the row is a link to the page with the panel in it, its form
// posts normally, and a question comes back in the page.
func TestPanelWithoutScript(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	if code, to := undoGet(t, p.c, p.srv.URL+"/r/acme/app/panel/speed"); code != http.StatusSeeOther || to != "/r/acme/app/merging?open=speed" {
		t.Fatalf("the panel's address leads to %d %q", code, to)
	}
	code, page := get(t, p.c, p.srv.URL+"/r/acme/app/merging?open=speed")
	if code != http.StatusOK || !strings.Contains(page, "<h1") {
		t.Fatalf("page %d", code)
	}
	has(t, page, `<div id="panel" class="mp-panel" data-panel="speed" `, `action="/r/acme/app/panel/speed"`, `href="/r/acme/app/merging" data-panel-close`)
	form := panelForm(html.UnescapeString(page))
	form.Set("merge.max_per_hour", "10")
	if code, to := undoPost(t, p.c, p.srv.URL, "/r/acme/app/panel/speed", form); code != http.StatusSeeOther || to != "/r/acme/app/merging?open=speed" || p.saved(levels.MaxPerHour) != 10 {
		t.Fatalf("save: %d %q, saved %v", code, to, p.saved(levels.MaxPerHour))
	}
	_, page = get(t, p.c, p.srv.URL+"/r/acme/app/merging?open=speed")
	form = panelForm(html.UnescapeString(page))
	form.Set("merge.max_per_hour", "60")
	code, page = postPage(t, p.c, p.srv.URL, "/r/acme/app/panel/speed", form)
	if code != http.StatusOK || p.saved(levels.MaxPerHour) != 10 {
		t.Fatalf("looser: %d, saved %v", code, p.saved(levels.MaxPerHour))
	}
	has(t, page, "<h1", `class="ui-looser"`, "Allow more")
	if code, _ := undoPost(t, p.c, p.srv.URL, "/r/acme/app/panel/speed", panelUseIt(html.UnescapeString(page))); code != http.StatusSeeOther || p.saved(levels.MaxPerHour) != 60 {
		t.Errorf("use it: %d, saved %v", code, p.saved(levels.MaxPerHour))
	}
	// Another page's panel, or no panel's name, opens nothing.
	for _, q := range []string{"/r/acme/app/today?open=speed", "/r/acme/app/merging?open=nothing", "/r/acme/app/merging?open=recent"} {
		if _, page := get(t, p.c, p.srv.URL+q); !strings.Contains(page, `<div id="panel" hidden></div>`) {
			t.Errorf("%s opens a panel", q)
		}
	}
}

func undoGet(t *testing.T, c *http.Client, address string) (int, string) {
	t.Helper()
	resp, err := c.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// Every question with choices: pick another one, save, open the panel again.
// The new choice is picked and the feature's row says it. Undo puts it back.
func TestPanelFollowsSavedValue(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	st := settings.From("acme/app", p.app.Settings.Base)
	sources := settings.Sources{GitHub: true}
	st.Sources = &sources
	asked := 0
	for _, f := range featurelist.All() {
		sp := panelSpot{repo: "acme/app", base: "/r/acme/app"}
		if f, ok := sp.feature(t.Context(), p.app, f.ID); !ok || len(f.Asks) == 0 {
			continue
		}
		for _, a := range f.For(featurelist.Names{Host: hostName, HostKey: config.SourceGitHub}).Asks {
			if len(a.Choices) == 0 || slices.Contains([]string{"quiet_hours", "recovery.helper", "docs_tasks", "usage_budgets.each", "usage_budgets.reached", "biggest_task.hold", "sources.builtin", "sources.webhook", "app_errors.helper_sees", "only_known_agents"}, a.Key) || f.ID == "r2" {
				continue // these need more than a pick: they have tests of their own
			}
			before := p.open(f.ID)
			at := regexp.MustCompile(`<input type="radio" name="` + regexp.QuoteMeta(a.Key) + `" value="([^"]*)"([^>]*)>`)
			pick, was := "", ""
			for _, m := range at.FindAllStringSubmatch(before, -1) {
				switch {
				case strings.Contains(m[2], "disabled"):
					pick, was = "", "locked"
				case strings.Contains(m[2], "checked"):
					was = m[1]
				case was != "locked":
					pick = m[1]
				}
			}
			if was == "locked" {
				continue
			}
			if pick == "" {
				pick = was // a feature that is off with one way to be on
			}
			asked++
			body := p.save(f.ID, url.Values{a.Key: {pick}})
			if !strings.Contains(body, "Saved: ") {
				t.Errorf("%s: %s = %s wasn't saved:\n%s", f.ID, a.Key, pick, panelText(body))
				continue
			}
			again := p.open(f.ID)
			if !strings.Contains(again, `name="`+a.Key+`" value="`+pick+`" checked`) {
				t.Errorf("%s: %s = %s isn't picked when it is opened again:\n%s", f.ID, a.Key, pick, panelText(again))
			}
			if f.Page == featurelist.Knowledge { // the page's whole section comes with it
				if !strings.Contains(body, `id="`+knowledge.SectionID(f.Section)+`" hx-swap-oob="true"`) {
					t.Errorf("%s: the page's section isn't sent with the save", f.ID)
				}
			} else if !strings.Contains(body, `<a class="mp-feature" id="feature-`+f.ID+`" hx-swap-oob="true"`) {
				t.Errorf("%s: the page's row isn't sent with the save", f.ID)
			}
			undo := panelUndoRe.FindStringSubmatch(body)
			if undo == nil {
				t.Errorf("%s: no Undo after %s = %s", f.ID, a.Key, pick)
				continue
			}
			_, _, back := p.hx(http.MethodPost, "/r/acme/app/panel/"+f.ID, url.Values{"undo": {undo[1]}})
			if strings.Contains(back, `class="ui-looser"`) {
				_, _, back = p.hx(http.MethodPost, "/r/acme/app/panel/"+f.ID, panelUseIt(back))
			}
			if !strings.Contains(back, "Saved: back as it was") || f.Switch != a.Key && !strings.Contains(back, `name="`+a.Key+`" value="`+was+`" checked`) {
				t.Errorf("%s: Undo of %s = %s doesn't put %s back:\n%s", f.ID, a.Key, pick, was, panelText(back))
			}
		}
	}
	if asked < 40 {
		t.Errorf("only %d questions were tried", asked)
	}
}

// panelText is a panel's words, for a failure's message.
func panelText(body string) string {
	return strings.Join(strings.Fields(pageMarkup.ReplaceAllString(body, " ")), " ")
}

// Undo of a first change goes back to the default: that is stricter than the
// higher number it takes back, so nothing is asked, and looser than a lower
// one, so that is.
func TestPanelUndoToTheDefault(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, key, higher, lower string
		s                      levels.Setting
	}{{"limits", "review_rounds", "5", "2", levels.ReviewRounds}, {"z_rruns", "run_reviews", "10", "1", levels.RunReviews}, {"speed", "merge.max_per_hour", "60", "10", levels.MaxPerHour}} {
		for value, asks := range map[string]bool{c.higher: false, c.lower: true} {
			p := newPanelSite(t)
			body := p.save(c.id, url.Values{c.key: {value}})
			_, _, back := p.hx(http.MethodPost, "/r/acme/app/panel/"+c.id, url.Values{"undo": {panelUndoRe.FindStringSubmatch(body)[1]}})
			if got := strings.Contains(back, `class="ui-looser"`); got != asks {
				t.Errorf("undo of %s = %s asks: %v, want %v\n%s", c.key, value, got, asks, panelText(back))
			}
			if !asks && p.saved(c.s) != nil {
				t.Errorf("undo of %s = %s leaves %v", c.key, value, p.saved(c.s))
			}
		}
	}
}

// offForm is the Turn off form of a panel, up to its button.
func offForm(panel string) string {
	before, _, _ := strings.Cut(panel, ">Turn off<")
	return before[strings.LastIndex(before, `name="turn"`):]
}

// Everything that turns on turns off again in the same panel, and its row
// says so.
func TestTurnedOnCanBeTurnedOff(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	n := 0
	for _, f := range featurelist.All() {
		if f.Switch == "" {
			continue
		}
		n++
		if body := p.open(f.ID); !strings.Contains(body, "Turn on") {
			t.Errorf("%s: no Turn on:\n%s", f.ID, panelText(body))
		}
		on := p.save(f.ID, url.Values{"docs.watch": {"src/"}})
		if !strings.Contains(on, "Saved: ") || !strings.Contains(on, ">Turn off<") {
			t.Errorf("%s isn't on:\n%s", f.ID, panelText(on))
			continue
		}
		off := url.Values{"turn": {"off"}}
		for _, m := range panelInputRe.FindAllStringSubmatch(offForm(on), -1) {
			off.Set(m[2], m[3])
		}
		_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+f.ID, off)
		if !strings.Contains(body, "Turn on") || !strings.Contains(body, `<span class="mp-feature-value">Off</span>`) {
			t.Errorf("%s doesn't turn off:\n%s", f.ID, panelText(body))
		}
	}
	if n < 7 {
		t.Errorf("only %d features turn on", n)
	}
}

// What can't be undone has a red button and never Undo, and deleting asks for
// a name the server checks.
func TestFinalActionHasNoUndoAndAsksForTheName(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for _, f := range featurelist.All() {
		if !f.Final {
			continue
		}
		at := "/r/acme/app/panel/"
		switch {
		case f.Page == featurelist.Settings && f.Section == "You":
			at = "/settings/panel/"
		case f.Page == featurelist.Workspace:
			continue // TestWorkspacePanels
		}
		if f.Each {
			continue // drawn with the task it is about
		}
		if f.ID == "signin" || f.ID == "delme" {
			continue // below, and TestSignInPanelOrder: they need a database
		}
		code, _, body := p.hx(http.MethodGet, at+f.ID, nil)
		if code != http.StatusOK || !strings.Contains(body, "danger") || strings.Contains(body, "Undo") {
			t.Errorf("%s: %d, want a red button and no Undo:\n%s", f.ID, code, body)
		}
	}
	settleBackground(t, p.app)           // the page's own reads end before the server changes
	p.app.Launch.Store = &fakeAccounts{} // a database, so an account can be deleted
	_, _, body := p.hx(http.MethodGet, "/settings/panel/delme", nil)
	wantIn(t, "delete account", body, "Type octo to delete it", `action="/account/delete"`)
	code, _, body := p.hx(http.MethodPost, "/account/delete", url.Values{"confirm": {"someone"}, "panel": {"/settings/panel/delme"}})
	if code != http.StatusOK || !strings.Contains(body, "Type octo to go on.") || !strings.Contains(body, `data-panel="delme"`) {
		t.Errorf("a wrong name: %d\n%s", code, body)
	}
}

// Pause everything posts to today's address, answers in its panel and turns
// into Resume. The post keeps its own checks.
func TestPanelPostsToTodaysAddress(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("pause"))
	code, _, body := p.hx(http.MethodPost, "/r/acme/app/pause", form)
	if code != http.StatusOK || !strings.Contains(body, `data-panel="pause"`) || !strings.Contains(body, ">Resume<") || !strings.Contains(body, `<span class="mp-feature-value">Paused</span>`) {
		t.Fatalf("pause: %d\n%s", code, body)
	}
	p.setPerm("write")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/resume", url.Values{"panel": {"/r/acme/app/panel/pause"}})
	wantIn(t, "resume, not an admin", body, `data-panel="pause"`, `role="alert"`, "Only the repository's admins can resume acme/app")
	// A form that names no panel of ours is answered as before.
	for _, bad := range []string{"", "https://evil.example/panel/x", "/r/acme/app/panel/../../x", "//evil.example/panel/pause"} {
		_, _, body = p.hx(http.MethodPost, "/r/acme/app/resume", url.Values{"panel": {bad}})
		if strings.Contains(body, "data-panel=") {
			t.Errorf("panel=%q was followed", bad)
		}
	}
	// A key can't use a panel.
	req, _ := http.NewRequest(http.MethodPost, p.srv.URL+"/r/acme/app/panel/speed", strings.NewReader("merge.max_per_hour=5"))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a key: %d, want 403", resp.StatusCode)
	}
	// An admin's press says so, and the page behind is as it is now at once.
	p.setPerm("admin")
	_, head, body := p.hx(http.MethodPost, "/r/acme/app/resume", url.Values{"panel": {"/r/acme/app/panel/pause"}})
	wantIn(t, "resumed", body, "<span>Resumed</span>", `id="pause-block" hx-swap-oob="true"`)
	if strings.Contains(body, "Saved: Pause") || head.Get("HX-Trigger") != "mp:paused" {
		t.Errorf("resumed: trigger %q\n%s", head.Get("HX-Trigger"), body)
	}
}

// Every feature's panel opens, in plain words, with no gap left in its text
// and a way to close it, and none is a dead end.
func TestEveryPanelOpens(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	sp := panelSpot{repo: "acme/app", base: "/r/acme/app"}
	n := 0
	// These list what waits or was found; empty, they say that there is nothing,
	// or have a form of their own.
	waits := map[string]string{"dec": "DATABASE_URL", "told": "Email isn't set up on this server.", "delme": "can't be read just now", "changes": "no history of settings", "setup": "Setup", "leave": "Stop using Mergepace", "z_suggested": "None wait now.", "z_addfiles": "hasn't checked the files yet"}
	for _, f := range featurelist.All() {
		at := "/r/acme/app/panel/"
		if _, ok := sp.feature(t.Context(), p.app, f.ID); !ok {
			if _, ok := (panelSpot{}).feature(t.Context(), p.app, f.ID); !ok {
				continue
			}
			at = "/settings/panel/"
		}
		n++
		code, _, body := p.hx(http.MethodGet, at+f.ID, nil)
		if code != http.StatusOK || !strings.Contains(body, "data-panel-close") || !strings.Contains(body, `role="dialog"`) {
			t.Errorf("%s: %d\n%s", f.ID, code, body)
			continue
		}
		if words := shownWords(body); len(words) > 0 {
			t.Errorf("%s shows %q", f.ID, words)
		}
		if regexp.MustCompile(`\{(host|hostkey|trackers)\}`).MatchString(body) {
			t.Errorf("%s has a gap in its text", f.ID)
		}
		if !f.Each && f.ID != "r3" && f.ID != "keys" /* this server has one shared key */ && len(f.Holds) == 0 && !strings.Contains(body, `<button type="submit"`) && !strings.Contains(body, "mp-panel-ask") && !strings.Contains(body, "mp-panel-field") && !strings.Contains(body, `id="where-tasks"`) && !strings.Contains(body, `id="report-panel"`) && !strings.Contains(body, `id="add-steps"`) && !strings.Contains(body, "ui-act") && (waits[f.ID] == "" || !strings.Contains(body, waits[f.ID])) {
			t.Errorf("%s has nothing to do in it:\n%s", f.ID, panelText(body))
		}
		if strings.Contains(body, "Not set") {
			t.Errorf("%s says Not set", f.ID)
		}
	}
	if n < 100 {
		t.Errorf("only %d panels opened", n)
	}
}

// A server that doesn't offer errors from an app shows no panel for them.
func TestPanelNotOffered(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Config.AppErrors.Orgs = nil
	for _, id := range []string{"errors", "z_sees", "nothing", "ws5"} {
		if code, _, _ := p.hx(http.MethodGet, "/r/acme/app/panel/"+id, nil); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", id, code)
		}
	}
}

// Only a workspace's admin lets the helper read error text, and a found file
// is all that can be called not risky.
func TestPanelKeepsTheNarrowRules(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("z_sees"))
	form.Set("app_errors.helper_sees", config.AppErrorsText)
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/z_sees", form)
	if p.saved(levels.AppErrorsHelperSees) != nil || !strings.Contains(body, "Nothing was saved") {
		t.Errorf("saved %v:\n%s", p.saved(levels.AppErrorsHelperSees), panelText(body))
	}
	form = panelForm(p.open("z_found"))
	form.Set("risky_found_off", "made/up/**")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/z_found", form)
	if p.saved(levels.RiskyFoundOff) != nil || !strings.Contains(body, "isn't one of the files Mergepace found") {
		t.Errorf("saved %v:\n%s", p.saved(levels.RiskyFoundOff), panelText(body))
	}
}

// While settings at levels are off, a panel saves with the repository's own
// settings as today's forms do, one setting at a time, and says which can't.
func TestPanelWithoutLevels(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	c := noFollow()
	open := func(id string) string {
		_, _, body := panelHX(t, c, site.URL, http.MethodGet, "/r/acme/app/panel/"+id, nil)
		return body
	}
	form := panelForm(open("reviewers"))
	form.Set("review_parallel", "1")
	_, _, body := panelHX(t, c, site.URL, http.MethodPost, "/r/acme/app/panel/reviewers", form)
	st, _ := app.Settings.Get("acme/app")
	if st.ReviewParallel != 1 || !strings.Contains(body, "Saved: ") {
		t.Fatalf("reviewers %d:\n%s", st.ReviewParallel, panelText(body))
	}
	if moved := levels.MovedBetween(settings.From("acme/app", app.Settings.Base), st, app.Settings.Base); len(moved) != 1 {
		t.Errorf("one save moved %+v", moved)
	}
	undo := panelUndoRe.FindStringSubmatch(body)
	_, _, body = panelHX(t, c, site.URL, http.MethodPost, "/r/acme/app/panel/reviewers", url.Values{"undo": {undo[1]}})
	wantIn(t, "undo is looser", body, `class="ui-looser"`)
	_, _, body = panelHX(t, c, site.URL, http.MethodPost, "/r/acme/app/panel/reviewers", panelUseIt(body))
	if st, _ := app.Settings.Get("acme/app"); st.Reviewers() != 2 {
		t.Errorf("after undo %d reviewers:\n%s", st.Reviewers(), panelText(body))
	}
	wantIn(t, "hours", open("hours"), "needs settings saved at levels", `name="quiet_hours" value="any" checked disabled`)
}

// A workspace's panels save its own level, at its own address: the same
// features a repository has, and deleting it, which asks for its exact name.
func TestWorkspacePanels(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "1", nil, nil)
	hx := func(r *http.Request) *http.Request {
		r.Header.Set("HX-Request", "true")
		r.Header.Set("HX-Target", "panel")
		return r
	}
	page := mustGet(t, o, "/w/fabrikam/defaults?open=speed")
	wantIn(t, "page", page, `data-panel="speed"`, `action="/w/fabrikam/panel/speed"`, `href="/w/fabrikam/defaults" data-panel-close`)
	form := panelForm(page)
	form.Set("merge.max_per_hour", "10")
	code, body := o.post("/w/fabrikam/panel/speed", form, hx)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Setting != levels.MaxPerHour || saves[0].changes[0].Value != 10 || saves[0].level.Kind != levels.Org {
		t.Fatalf("%d, saves %+v\n%s", code, saves, body)
	}
	wantIn(t, "saved", body, "Saved: ", `value="10" checked`)
	form = panelForm(mustGet(t, o, "/w/fabrikam/defaults?open=speed"))
	form.Set("merge.max_per_hour", "60")
	if _, body = o.post("/w/fabrikam/panel/speed", form, hx); !strings.Contains(body, `class="ui-looser"`) || len(o.fl.savesMade()) != 1 {
		t.Errorf("looser isn't asked:\n%s", body)
	}
	// What only a repository keeps has no panel here.
	for _, id := range []string{"z_labels", "pause", "t0"} {
		if code, _ := o.post("/w/fabrikam/panel/"+id, form, hx); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", id, code)
		}
	}
	del := mustGet(t, o, "/w/fabrikam/settings?open=ws5")
	del = del[strings.Index(del, `data-panel="ws5"`):]
	wantIn(t, "delete", del, "Type FABRIKAM to delete it", `action="/w/fabrikam/delete"`, `class="danger">Delete it`)
	if code, _ := o.post("/w/fabrikam/delete", url.Values{"name": {"fabrikam"}}); code != http.StatusBadRequest || len(f.deleted) != 0 {
		t.Errorf("a name not typed exactly: %d, deleted %v", code, f.deleted)
	}
	// A member sees it and changes nothing.
	o2, _ := newOrgPageSite(t, "", nil, nil)
	o2.role(acmeMember, http.StatusOK)
	o2.perm("write")
	shown := mustGet(t, o2, "/w/fabrikam/defaults?open=speed")
	wantIn(t, "member", shown, `data-panel="speed"`, `value="30" checked disabled`)
	form.Set("merge.max_per_hour", "5")
	if code, _ := o2.post("/w/fabrikam/panel/speed", form); code != http.StatusForbidden || len(o2.fl.savesMade()) != 0 {
		t.Errorf("a member's save: %d, %d saves", code, len(o2.fl.savesMade()))
	}
}
