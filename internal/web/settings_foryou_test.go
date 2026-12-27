package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// "Set for you": most agents at once is a stepper that saves at once going
// down and asks first going up; a change made on a page that is out of
// date saves nothing; a double click saves once; the typed settings
// (Advanced) never change these.
func TestSetForYouControls(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`href="/r/acme/app/agents?open=atonce"`, `<div class="card advanced" id="handout">`} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %s:\n%s", want, body)
		}
	}
	for _, gone := range []string{`id="max_agents"`, `id="daily_starts"`, `id="mergepace_merges"`, `name="max_agents"`, `name="daily_starts"`, `id="most-agents"`} {
		if strings.Contains(body, gone) {
			t.Fatalf("the typed form still has %s", gone)
		}
	}

	// Down: fewer agents is never looser, saved at once.
	if resp, _ := sendSet(t, c, site.URL, app, setAgents, "max_agents", "7", false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("down: %d", resp.StatusCode)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.MaxAgents; got != 7 {
		t.Fatalf("most agents %d, want 7", got)
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?saved=set"); !strings.Contains(body, `id="set-status" class="saved-line">Saved.`) {
		t.Fatalf("no Saved.:\n%s", body)
	}
	// Up: looser, asks first.
	resp, body := sendSet(t, c, site.URL, app, setAgents, "max_agents", "8", false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: up to 8 agents at once, instead of 7.") || !strings.Contains(body, `id="set-confirm"`) {
		t.Fatalf("up: %d\n%s", resp.StatusCode, body)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.MaxAgents; got != 7 {
		t.Fatalf("saved before Use it: %d", got)
	}
	// "Use it" carries the version its "Looser:" lines were worked out
	// against: changed meanwhile, it saves nothing.
	asked := setVersion(app.Settings.Config("acme/app"))
	confirmForm := body[strings.Index(body, `id="set-confirm"`):]
	confirmForm = confirmForm[:strings.Index(confirmForm, "</form>")]
	if !strings.Contains(confirmForm, `name="v" value="`+asked+`"`) {
		t.Fatalf("Use it doesn't send the version it confirmed:\n%s", body)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = 30 }); err != nil {
		t.Fatal(err)
	}
	use := url.Values{"repo": {"acme/app"}, "action": {setAgents}, "max_agents": {"8"}, "v": {asked}, "confirm": {"1"}}
	if resp, body := sendForm(t, c, site.URL, use); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Nothing was saved: these settings changed since you opened the page.") {
		t.Fatalf("Use it after a change: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MaxAgents != 7 {
		t.Fatalf("Use it saved against values never shown: %d", st.MaxAgents)
	}
	// Below the fewest: refused, saying what to do.
	if resp, body := sendSet(t, c, site.URL, app, setAgents, "max_agents", "0", false); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "must be from 1 to 100") {
		t.Fatalf("zero: %d", resp.StatusCode)
	}
	// Below the fewest, in range: refused, nothing saved.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MinAgents = 2 }); err != nil {
		t.Fatal(err)
	}
	if resp, body := sendSet(t, c, site.URL, app, setAgents, "max_agents", "1", false); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "Most agents at once can&#39;t be below the fewest (2).") {
		t.Fatalf("below the fewest: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MaxAgents != 7 {
		t.Fatalf("below the fewest saved: %d", st.MaxAgents)
	}
	app.Settings.Update("acme/app", func(st *settings.Settings) { st.MinAgents, st.DailyStarts = 1, 24 })

	// Out of date: the version sent isn't the one in force.
	old := url.Values{"repo": {"acme/app"}, "action": {setBudget}, "daily_starts": {"12"}, "v": {setVersion(app.Settings.Config("acme/app"))}}
	if resp, _ := sendSet(t, c, site.URL, app, setBudget, "daily_starts", "48", true); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("budget: %d", resp.StatusCode)
	}
	resp, body = sendForm(t, c, site.URL, old)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Nothing was saved: these settings changed since you opened the page.") {
		t.Fatalf("stale: %d\n%s", resp.StatusCode, body)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.DailyStarts; got != 48 {
		t.Fatalf("a stale change saved: %d", got)
	}
	// With script the answer is 200, so htmx shows it.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/settings", strings.NewReader(old.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	req.Header.Set("HX-Request", "true")
	if r, err := c.Do(req); err != nil || r.StatusCode != http.StatusOK {
		t.Fatalf("stale with script: %v %v", r, err)
	}
	// A double click: the second one finds it already so.
	sendSet(t, c, site.URL, app, setBudget, "daily_starts", "12", false)
	if resp, _ := sendSet(t, c, site.URL, app, setBudget, "daily_starts", "12", false); resp.Header.Get("Location") != "/r/acme/app/rules?saved=set&unchanged=1#set-for-you" {
		t.Fatalf("second click: %s", resp.Header.Get("Location"))
	}
	// A budget that isn't one of the picks shows under "Other", open.
	sendSet(t, c, site.URL, app, setBudget, "daily_starts", "5", false)
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, "5 agent starts a day") || strings.Contains(body, `class="set-other"`) {
		t.Fatalf("other budget:\n%s", body)
	}

	// The typed settings keep what "Set for you" set.
	sendSet(t, c, site.URL, app, setMerges, "mergepace_merges", "off", false)
	f := goodForm()
	f.Set("max_agents", "50")
	f.Set("daily_starts", "900")
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("typed save: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MaxAgents != 7 || st.DailyStarts != 5 || st.MergepaceMerges == nil || *st.MergepaceMerges || st.ClaimMinutes != 45 {
		t.Fatalf("typed save changed Set for you: %+v", st)
	}
	// "Use the defaults" asks first when that loosens them: 24 starts
	// instead of 5, 8 agents instead of 7, and merging back on.
	resp, body = sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {"reset"}})
	for _, want := range []string{"Looser: up to 24 agent starts a day, instead of 5.", "Looser: up to 8 agents at once, instead of 7.", "Looser: Mergepace merges"} {
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("reset: %d, want %q\n%s", resp.StatusCode, want, body)
		}
	}
}

// People without admin access see the values only, and their changes are
// refused.
func TestSetForYouOnlyAdmins(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	_, body := get(t, browser, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `id="set-for-you"`) || strings.Contains(body, `role="switch"`) || strings.Contains(body, `name="max_agents"`) || strings.Contains(body, `name="daily_starts"`) {
		t.Fatalf("controls shown to a writer:\n%s", section(t, body, "set-for-you"))
	}
	resp, body := sendSet(t, browser, site.URL, app, setBudget, "daily_starts", "12", false)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Only the repository&#39;s admins") {
		t.Fatalf("writer change: %d", resp.StatusCode)
	}
	if _, saved := app.Settings.Get("acme/app"); saved {
		t.Fatal("a writer's change was saved")
	}
}

// #3457: "Fewest agents at once" is one stepper, in "Set for you". The
// hand-out form has no field for it, and a post that still sends
// min_agents (an old page) or none leaves the saved fewest as it is.
func TestFewestAgentsOnlyInSetForYou(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MinAgents = 3 }); err != nil {
		t.Fatal(err)
	}
	_, page := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if strings.Contains(page, `aria-label="Fewest agents at once"`) {
		t.Fatal("Rules still has a fewest agents control: it lives on Agents › How much")
	}
	if strings.Contains(page, `id="min_agents"`) {
		t.Fatal("More settings still has its own fewest agents field")
	}
	for _, sent := range []string{"", "1", "9", "x"} {
		v := goodForm()
		v.Del("min_agents")
		if sent != "" {
			v.Set("min_agents", sent)
		}
		if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode >= 400 {
			t.Fatalf("save with min_agents %q: %d\n%s", sent, resp.StatusCode, body)
		}
		if st, _ := app.Settings.Get("acme/app"); st.MinAgents != 3 {
			t.Fatalf("min_agents %q changed the fewest to %d, want 3", sent, st.MinAgents)
		}
	}
}
