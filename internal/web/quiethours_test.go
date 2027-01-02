package web

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// onClock makes the site's browser name zone as its time zone, as the
// page's script does.
func (u usageSite) onClock(zone string) {
	u.t.Helper()
	at, err := url.Parse(u.srv.URL)
	if err != nil {
		u.t.Fatal(err)
	}
	u.c.Jar.SetCookies(at, []*http.Cookie{{Name: zoneCookie, Value: zone, Path: "/"}})
}

// hoursCard is "When do they work?" of a Agents page or of a press's answer,
// up to the fold of the other limits.
func hoursCard(t *testing.T, b string) string {
	t.Helper()
	i := strings.Index(b, `id="work-hours"`)
	j := strings.Index(b, `id="more-limits"`)
	if i < 0 || j < i {
		t.Fatalf("no hours card before More limits:\n%s", b)
	}
	return b[i:j]
}

// moreLimits is the fold of the other limits.
func moreLimits(t *testing.T, b string) string {
	t.Helper()
	i := strings.Index(b, `id="more-limits"`)
	if i < 0 {
		t.Fatalf("no More limits:\n%s", b)
	}
	return b[i : i+strings.Index(b[i:], "</section>")]
}

// hoursPost is the hours form as the card shows it, with changes made to
// it: what a press of "Save the hours" sends.
func hoursPost(t *testing.T, card string, change url.Values) url.Values {
	t.Helper()
	i := strings.Index(card, `id="quiet-hours-form"`)
	if i < 0 {
		t.Fatalf("no form for the hours:\n%s", card)
	}
	form := card[i : i+strings.Index(card[i:], "</form>")]
	v := url.Values{}
	for _, name := range []string{"v", "quiet_hours", "quiet_zone"} {
		v.Set(name, fieldAfter(form, `name="`+name+`" value="`, `"`))
	}
	for _, name := range []string{"quiet_start", "quiet_end"} {
		list := fieldAfter(form, `name="`+name+`">`, "</select>")
		head, _, ok := strings.Cut(list, `" selected`)
		if !ok {
			t.Fatalf("%s has no hour chosen:\n%s", name, list)
		}
		v.Set(name, head[strings.LastIndex(head, `"`)+1:])
	}
	for _, d := range settings.Weekdays {
		if strings.Contains(form, `name="quiet_days" value="`+d+`" checked`) {
			v.Add("quiet_days", d)
		}
	}
	for name, vals := range change {
		v[name] = vals
	}
	return v
}

// The hours are read and picked on the person's own clock, right under
// their picture: one press on Save makes every night quiet, the picture
// changes with it, and the answer stands above it. Tokyo is 9 hours ahead
// of UTC all year.
func TestTeamHoursOnThePersonsClock(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("Asia/Tokyo")
	card := hoursCard(t, u.page())
	inOrder(t, card, "any hour", "Hours are on your clock (Asia/Tokyo).", "<summary>Change hours</summary>", "No new work from", "Save the hours")
	lacks(t, card, "universal time", "?limit=quiet_hours", "Remove the hours", "From server")
	form := hoursPost(t, card, nil)
	if form.Get("quiet_start") != "22" || form.Get("quiet_end") != "6" || form.Get("quiet_zone") != "Asia/Tokyo" || !reflect.DeepEqual(form["quiet_days"], settings.Weekdays) {
		t.Fatalf("the form starts with %v, want every night, 22 to 6", form)
	}
	code, b := u.postLimits(form, true)
	card = hoursCard(t, b)
	inOrder(t, card, "When do they work?", "Saved: Hours none → 22:00 to 06:00 every day, Tokyo time", ">Undo</button>", "Every day", "06:00 to 22:00", "Change hours", "Remove the hours")
	if code != http.StatusOK || strings.Contains(moreLimits(t, b), "Saved:") {
		t.Errorf("%d: the other limits answer for the hours", code)
	}
	q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours)
	// Kept as picked on Tokyo's clock, not as the UTC hours of the day.
	if !reflect.DeepEqual(q.Zones(), []string{"Asia/Tokyo"}) {
		t.Fatalf("stored on %v, want Asia/Tokyo", q.Zones())
	}
	for _, d := range settings.Weekdays {
		if got := q.Part("Asia/Tokyo")[d]; !reflect.DeepEqual(got, []int{0, 1, 2, 3, 4, 5, 22, 23}) {
			t.Fatalf("stored on %s: %v, want 22 to 6 on Tokyo's clock", d, got)
		}
	}
	// Opened again, the form shows what is saved, and saving it changes
	// nothing.
	card = hoursCard(t, u.page())
	form = hoursPost(t, card, nil)
	if form.Get("quiet_start") != "22" || form.Get("quiet_end") != "6" || !reflect.DeepEqual(form["quiet_days"], settings.Weekdays) {
		t.Fatalf("the form shows %v, want the saved nights", form)
	}
	if _, b = u.postLimits(form, true); !strings.Contains(hoursCard(t, b), "Nothing changed: it was already set that way.") {
		t.Errorf("saving the same hours:\n%s", hoursCard(t, b))
	}
	lacks(t, card, "differ from day to day")
	// Someone in Phoenix reads the same hours on their own clock, and someone
	// whose browser names no place in universal time.
	u.onClock("America/Phoenix")
	inOrder(t, hoursCard(t, u.page()), "Every day", "00:00 to 06:00", "14:00 to 24:00", "Hours are on your clock (America/Phoenix).", `<option value="6" selected>`, `<option value="14" selected>`)
	u.onClock("nowhere")
	inOrder(t, hoursCard(t, u.page()), "Every day", "00:00 to 13:00", "21:00 to 24:00", "Hours are in universal time (UTC).")
}

// Fewer quiet hours ask first, in the hours' own card, and "Keep" leads
// back to it.
func TestTeamHoursAskInTheirOwnCard(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("Asia/Tokyo")
	u.postLimits(hoursPost(t, hoursCard(t, u.page()), nil), true)
	shorter := hoursPost(t, hoursCard(t, u.page()), url.Values{"quiet_end": {"5"}})
	_, b := u.postLimits(shorter, true)
	card := hoursCard(t, b)
	inOrder(t, card, "Looser: 7 hours a week are no longer quiet.", ">Allow more hours</button>", "Keep the hours as they are", "06:00 to 22:00")
	if kept := hoursPost(t, card, nil); kept.Get("quiet_start") != "22" || kept.Get("quiet_end") != "5" {
		t.Errorf("while it asks the form shows %v, want what was picked, 22 to 5", kept)
	}
	has(t, card, `href="/r/acme/app/agents#work-hours"`)
	lacks(t, moreLimits(t, b), "Looser:")
	shorter.Set("confirm", fieldAfter(card, `name="confirm" value="`, `"`))
	_, b = u.postLimits(shorter, true)
	inOrder(t, hoursCard(t, b), "Saved: Hours 22:00 to 06:00 every day, Tokyo time → 22:00 to 05:00 every day, Tokyo time", "05:00 to 22:00")
	if q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours); len(q.Part("Asia/Tokyo")["mon"]) != 7 {
		t.Errorf("stored %v, want 7 hours a day", q)
	}
	// A refused save says why in the card and leaves the form open, as it
	// was filled in.
	_, b = u.postLimits(hoursPost(t, hoursCard(t, u.page()), url.Values{"quiet_start": {"20"}, "quiet_days": nil}), true)
	card = hoursCard(t, b)
	inOrder(t, card, "Nothing was saved: tick at least one day.", `<details id="quiet-hours" class="ui-fold" open>`)
	if kept := hoursPost(t, card, nil); kept.Get("quiet_start") != "20" || len(kept["quiet_days"]) != 0 {
		t.Errorf("after a refused save the form shows %v, want what was picked, from 20 on no day", kept)
	}
}

// The other limits save without the hours: they have no part in that form,
// and a page from before that still sends them there is told to look again
// instead of having its hours dropped.
func TestMoreLimitsLeaveTheHoursAlone(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	lacks(t, moreLimits(t, b), "Hours", "quiet_")
	old := url.Values{"save_all": {"1"}, "run_minutes": {"120"}, "quiet_start": {"22"}, "quiet_end": {"6"}, "quiet_days": {"fri"}, "v": {u.limitsVersion()}}
	_, b = u.postLimits(old, true)
	has(t, moreLimits(t, b), "Nothing was saved: a limit changed while you were looking.")
	if set := fl.level(apiRepo).Level.Settings; set[levels.RunMinutes].IsSet() || set[levels.QuietHours].IsSet() {
		t.Errorf("an old page's post saved %v", set)
	}
}

// Hours that come from above start the form, so a change starts from what
// is in force; keeping them as they are sets nothing here.
func TestTeamHoursFromAboveStartTheForm(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.QuietHours, levels.Entry{Value: settings.QuietHours{"sat": {1, 2, 3}, "sun": {1, 2, 3}}})
	card := hoursCard(t, u.page())
	inOrder(t, card, `<div class="mp-hours">`, "Mon–Fri", "any hour", "Sat–Sun", "00:00 to 01:00", "04:00 to 24:00", "Change hours")
	form := hoursPost(t, card, nil)
	if form.Get("quiet_start") != "1" || form.Get("quiet_end") != "4" || !reflect.DeepEqual(form["quiet_days"], []string{"sat", "sun"}) {
		t.Fatalf("the form starts with %v, want the hours in force", form)
	}
	_, b := u.postLimits(form, true)
	has(t, hoursCard(t, b), "Nothing changed")
	if fl.level(apiRepo).Level.Settings[levels.QuietHours].IsSet() {
		t.Error("the hours from above are now set here too")
	}
}

// Hours the form can't show (they differ from day to day) say so, and that
// saving here replaces them.
func TestTeamHoursTheFormCantShow(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiRepo, levels.QuietHours, levels.Entry{Value: settings.QuietHours{"mon": {1, 2}, "tue": {9}}})
	card := hoursCard(t, u.page())
	has(t, card, "The hours set now (3 hours a week) differ from day to day, so this form can&#39;t show them. Hours you save here replace them.")
}

// Who can't change the hours sees them and where they come from, and no
// form: a reader, and an admin while a level above locks them.
func TestTeamHoursWithoutAForm(t *testing.T) {
	t.Parallel()
	night := levels.Entry{Value: settings.QuietHours{"mon": {3}}}
	reader, fl := limitsLevelsSiteAs(t, "write")
	fl.put(apiRepo, levels.QuietHours, night)
	card := hoursCard(t, reader.page())
	has(t, card, "Hours", "03:00 to 04:00, Mon", "Changed here")
	lacks(t, card, "Change hours", "Save the hours", "Remove the hours")

	admin, fl := limitsLevelsSite(t)
	night.Lock = levels.Locked
	fl.put(apiOrg, levels.QuietHours, night)
	card = hoursCard(t, admin.page())
	has(t, card, "Hours", "03:00 to 04:00, Mon", "Set by the workspace")
	lacks(t, card, "Change hours", "Save the hours")
}
