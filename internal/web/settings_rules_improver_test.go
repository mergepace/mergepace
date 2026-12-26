package web

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// The improver setting on the Merging page (#2407): one choice, folded under
// "More roles", shown as in force (off by default) with its starts a day;
// turning it on lists its "Looser:" line first and is logged; changing how
// often or turning it off needs no confirmation.
func TestRulesImproverSetting(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<details id="more-roles" >`,
		`<input type="radio" name="improver" value="off" checked form="rules-form">`,
		`<details id="improver-more" class="improver-more" hidden>`,
		`<input type="number" name="improver_daily" value="4" id="improver_daily" min="1" max="50" step="1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
	if n := strings.Count(body, `<summary><strong>More roles</strong>`); n != 1 {
		t.Errorf("%d \"More roles\" folds, want one", n)
	}
	if roles, improver := strings.Index(body, `<details id="more-roles"`), strings.Index(body, `<fieldset id="improver"`); roles < 0 || improver < roles ||
		strings.Count(body[roles:improver], "<details") <= strings.Count(body[roles:improver], "</details>") {
		t.Error("the improver isn't inside \"More roles\"")
	}
	if config.MinImproverDaily != 1 || config.MaxImproverDaily != 50 || config.DefaultImproverDaily != 4 {
		t.Error("the page's limits differ from config's")
	}
	if v := openRules(t, c, site.URL); v.Get("improver") != "off" || len(v["improver"]) != 1 {
		t.Fatalf("the page sends improver %q", v["improver"])
	}

	// On: "Looser:" first, nothing saved until "Use it".
	v := openRules(t, c, site.URL)
	v.Set("improver", config.ImproverOnceADay)
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	if resp.StatusCode != http.StatusConflict || !ok || action != saveAllAction ||
		confirm != "Looser: An agent may open bug and idea issues about how the team works." {
		t.Fatalf("on: %d, Looser: %q\n%s", resp.StatusCode, confirm, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).ImproverLevel(); got != config.ImproverOff {
		t.Fatalf("saved before Use it: %q", got)
	}
	w := pageForm(t, body)
	if w.Get("improver") != config.ImproverOnceADay {
		t.Fatalf("the confirmation shows %q", w.Get("improver"))
	}
	w.Set("repo", "acme/app")
	w.Set("action", action)
	if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d\n%s", resp.StatusCode, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).ImproverLevel(); got != config.ImproverOnceADay {
		t.Fatalf("after Use it: %q", got)
	}
	if !strings.Contains(logs.String(), "open bug and idea issues") || !strings.Contains(logs.String(), `msg="improver change"`) {
		t.Errorf("turning the improver on isn't logged:\n%s", logs.String())
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<details id="more-roles" open>`) || !strings.Contains(body, `value="daily" checked`) ||
		!strings.Contains(body, `<details id="improver-more" class="improver-more">`) {
		t.Errorf("the page doesn't show the saved choice:\n%s", body)
	}

	// More often, and its starts a day: saved at once.
	v = openRules(t, c, site.URL)
	v.Set("improver", config.ImproverEvery6Hours)
	v.Set("improver_daily", "7")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("every 6 hours: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Improver != config.ImproverEvery6Hours || st.ImproverDaily != 7 {
		t.Fatalf("every 6 hours: %q, %d", st.Improver, st.ImproverDaily)
	}

	// Off: saved at once, and logged.
	v = openRules(t, c, site.URL)
	v.Set("improver", config.ImproverOff)
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).ImproverLevel(); got != config.ImproverOff {
		t.Fatalf("off: %q", got)
	}
	if !strings.Contains(logs.String(), "from=every_6h to=off") {
		t.Errorf("turning the improver off isn't logged:\n%s", logs.String())
	}
}

// Improver values Mergepace can't read are refused and save nothing,
// whatever else the Save carries.
func TestRulesImproverRefused(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	for _, tc := range []struct{ field, value, want string }{
		{"improver", "hourly", "Pick one of the improver choices."},
		{"improver", "", "Pick one of the improver choices."},
		{"improver_daily", "51", "Improver starts a day must be a whole number from 1 to 50."},
		{"improver_daily", "0", "Improver starts a day must be a whole number from 1 to 50."},
		{"improver_daily", "four", "Improver starts a day must be a whole number from 1 to 50."},
	} {
		v := openRules(t, c, site.URL)
		v.Set("label", "ready")
		v.Set(tc.field, tc.value)
		resp, body := sendForm(t, c, site.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved. In “How work is handed out”: "+tc.want) {
			t.Errorf("%s=%q: %d, want %q\n%s", tc.field, tc.value, resp.StatusCode, tc.want, body)
		}
		if _, ok := app.Settings.Get("acme/app"); ok {
			t.Fatalf("%s=%q: saved", tc.field, tc.value)
		}
	}
}

// Only admins change the improver setting.
func TestRulesImproverOnlyAdmins(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	_, body := get(t, browser, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<fieldset id="improver" disabled>`) {
		t.Errorf("the improver choice isn't disabled for someone who can't save:\n%s", body)
	}
	v := url.Values{"repo": {"acme/app"}, "action": {saveAllAction}, "label": {"agent-ready"}, "min_agents": {"1"},
		"target_merge_hours": {"2"}, "claim_minutes": {"120"}, "handout": {"1"}, "improver": {config.ImproverEvery6Hours}}
	if resp, _ := sendForm(t, browser, site.URL, v); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write access: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved without admin access")
	}
}

// A repository following the server's improver keeps following it when
// only another field changes; "Use the defaults" back to a server that has
// the improver on lists its "Looser:" line first.
func TestRulesImproverServer(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.Settings.Base.Improver, app.Settings.Base.ImproverDaily = config.ImproverOnceADay, 9
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `name="improver" value="daily" checked`) || !strings.Contains(body, `name="improver_daily" value="9" id="improver_daily" min="1" max="50"`) {
		t.Fatalf("the server's improver isn't shown:\n%s", body)
	}
	v := openRules(t, c, site.URL)
	v.Set("label", "ready")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Label != "ready" || st.Improver != "" || st.ImproverDaily != 0 {
		t.Fatalf("saved %q, improver %q %d, want the server's kept unsaved", st.Label, st.Improver, st.ImproverDaily)
	}

	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Improver = config.ImproverOff }); err != nil {
		t.Fatal(err)
	}
	v = openRules(t, c, site.URL)
	v.Set("action", "reset")
	resp, body := sendForm(t, c, site.URL, v)
	if confirm, action, ok := confirmIn(body); resp.StatusCode != http.StatusOK || !ok || action != "reset" ||
		!strings.Contains(confirm, "Looser: An agent may open bug and idea issues about how the team works.") {
		t.Fatalf("no improver Looser: line: %d %q\n%s", resp.StatusCode, confirm, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).ImproverLevel(); got != config.ImproverOff {
		t.Fatalf("cleared before Use it: %q", got)
	}
}
