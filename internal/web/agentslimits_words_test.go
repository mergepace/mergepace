package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// Every mistake in a panel is said beside its own field, in the words of the
// page, and what was typed stays; nothing is saved (#1583).
func TestPanelSaysEveryMistakeBesideItsField(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := panelForm(p.open("limits"))
	form.Set("claim_minutes.other", "5000")
	form.Set("run_minutes.other", "many")
	code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/limits", form)
	if code != http.StatusOK && code != http.StatusUnprocessableEntity {
		t.Fatalf("%d\n%s", code, body)
	}
	for _, want := range []string{"Nothing was saved. What to fix is marked below.", `<span class="error" id="why-claim_minutes.other">A claim lasts 10 to 1440 minutes.</span>`,
		`<span class="error" id="why-run_minutes.other">`, `aria-describedby="why-claim_minutes.other"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	again := panelForm(body)
	if again.Get("claim_minutes.other") != "5000" || again.Get("claim_minutes") != "120" {
		t.Errorf("the claim typed isn't kept beside the one in force: %v", again)
	}
	if strings.Contains(panelText(body), "claim_minutes") || strings.Contains(panelText(body), "at repo") {
		t.Errorf("it names a setting as the code does:\n%s", panelText(body))
	}
	if p.saved(levels.ClaimMinutes) != nil || p.saved(levels.RunMinutes) != nil {
		t.Error("a refused form saved something")
	}
}

// Hours says whose clock it is on, by name, and takes another; what was set
// there is what agents get, and the panel shows it as it was set (#1583).
func TestHoursSayTheirZone(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	site, _ := url.Parse(p.srv.URL)
	p.c.Jar.SetCookies(site, []*http.Cookie{{Name: zoneCookie, Value: "America/Toronto"}})
	body := p.open("hours")
	for _, want := range []string{"Only in these hours", "Time zone", `<option value="America/Toronto" selected>America/Toronto (UTC`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, `<label class="mp-day"><input type="checkbox" name="quiet_hours.days"`); n != 7 {
		t.Errorf("%d day buttons, want 7", n)
	}
	body = p.save("hours", url.Values{"quiet_hours": {"own"}, "quiet_hours.start": {"09:00"}, "quiet_hours.end": {"17:00"}, "quiet_hours.days": {"", "tue"}, "quiet_hours.zone": {"Asia/Tokyo"}})
	got := panelForm(body)
	if got.Get("quiet_hours.zone") != "Asia/Tokyo" || got.Get("quiet_hours.start") != "09:00" || got.Get("quiet_hours.end") != "17:00" || !slices.Equal(got["quiet_hours.days"], []string{"", "tue"}) {
		t.Errorf("after the save: %v", got)
	}
	q, _ := p.saved(levels.QuietHours).(settings.QuietHours)
	tokyo := q.Part("Asia/Tokyo")
	if tokyo.Quiet("tue", 9) || tokyo.Quiet("tue", 16) || !tokyo.Quiet("tue", 8) || !tokyo.Quiet("tue", 17) || !tokyo.Quiet("mon", 9) {
		t.Errorf("9 to 17 in Tokyo on Tuesday is quiet at %v", q)
	}
	// Opened again, the hours are still the ones picked, on the zone they were
	// picked on, whatever the browser's own clock is.
	if got := panelForm(p.open("hours")); got.Get("quiet_hours.zone") != "Asia/Tokyo" || got.Get("quiet_hours.start") != "09:00" || !slices.Equal(got["quiet_hours.days"], []string{"", "tue"}) {
		t.Errorf("opened again: %v", got)
	}
}
