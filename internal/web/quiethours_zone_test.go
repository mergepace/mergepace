package web

import (
	"html"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

func savedHours(fl *pageLevels) settings.QuietHours {
	q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours)
	return q
}

// The hours are kept on the zone they were picked on and named in the row;
// someone on another clock sees the same hours, that zone's name and their
// own clock beside it.
func TestHoursKeepAndNameTheirZone(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("America/Toronto")
	u.postLimits(hoursPost(t, hoursCard(t, u.page()), nil), true)
	if q := savedHours(fl); !reflect.DeepEqual(q.Zones(), []string{"America/Toronto"}) {
		t.Fatalf("saved on %v, want Toronto", q.Zones())
	}
	inOrder(t, hoursCard(t, u.page()), "22:00 to 06:00 every day, Toronto time")
	u.onClock("Asia/Tokyo")
	inOrder(t, hoursCard(t, u.page()), "22:00 to 06:00 every day, Toronto time (", "on your clock)")
	// A page opened by someone else changes nothing.
	if q := savedHours(fl); !reflect.DeepEqual(q.Zones(), []string{"America/Toronto"}) {
		t.Errorf("opening the page changed the zone: %v", q.Zones())
	}
}

// A saved zone that can't be read keeps new starts off, and says so.
func TestHoursWithUnreadableZoneSayNoNewStarts(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("Europe/Paris")
	fl.put(apiRepo, levels.QuietHours, levels.Entry{Value: settings.QuietHours{"Not/AZone|mon": {1}}})
	page := u.page()
	inOrder(t, hoursCard(t, page), "No new starts: the time zone of these hours can&#39;t be read")
	if !strings.Contains(hoursCard(t, page), `id="quiet-hours-form"`) {
		t.Error("no way to pick a zone")
	}
}

// Undo puts back the zone too.
func TestHoursUndoPutsBackTheZone(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("Asia/Tokyo")
	u.postLimits(hoursPost(t, hoursCard(t, u.page()), nil), true) // 22:00 to 06:00
	_, b := u.postLimits(hoursPost(t, hoursCard(t, u.page()), url.Values{"quiet_end": {"7"}}), true)
	card := hoursCard(t, b)
	inOrder(t, card, "Saved:", "Tokyo time", ">Undo</button>")
	back := html.UnescapeString(fieldAfter(card, `name="quiet_back" value="`, `"`))
	undo := url.Values{"quiet_hours": {"restore"}, "quiet_back": {back}, "v": {u.limitsVersion()}}
	_, b = u.postLimits(undo, true)
	if confirm := fieldAfter(hoursCard(t, b), `name="confirm" value="`, `"`); confirm != "" {
		undo.Set("confirm", confirm)
		_, _ = u.postLimits(undo, true)
	}
	got := savedHours(fl)
	if !reflect.DeepEqual(got.Zones(), []string{"Asia/Tokyo"}) || !reflect.DeepEqual(got.Part("Asia/Tokyo")["mon"], []int{0, 1, 2, 3, 4, 5, 22, 23}) {
		t.Errorf("after Undo: %v, want 22:00 to 06:00 on Tokyo's clock", got)
	}
}

// Where a level above has hours in another zone, the row shows both, each with
// its zone, and says both count.
func TestHoursFromAboveInAnotherZoneShowBothAndSayBothCount(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("America/Toronto")
	fl.put(apiOrg, levels.QuietHours, levels.Entry{Value: settings.InZone("Europe/Paris", settings.QuietHours{"mon": {1, 2}}), Lock: levels.Stricter})
	fl.put(apiRepo, levels.QuietHours, levels.Entry{Value: settings.InZone("America/Toronto", settings.QuietHours{"mon": {22, 23}})})
	card := hoursCard(t, u.page())
	inOrder(t, card, "Toronto time", "Paris time", "both count")
}

// Hours saved without a zone are asked about once: yes keeps them on the zone
// of the clock they are shown on, no keeps them in universal time and the
// question never comes back; opening the page saves nothing.
func TestHoursWithoutAZoneAskOnce(t *testing.T) {
	t.Parallel()
	const question = "Keep 22:00 to 06:00 all year in Tokyo time?"
	for _, tc := range []struct{ answer, zone string }{{"keep_zone", "Asia/Tokyo"}, {"keep_utc", "Etc/UTC"}} {
		t.Run(tc.answer, func(t *testing.T) {
			t.Parallel()
			u, fl := limitsLevelsSite(t)
			u.onClock("Asia/Tokyo") // no clock changes: 22:00 to 06:00 there is 13:00 to 21:00 UTC
			plain := settings.QuietHours{}
			for _, d := range settings.Weekdays {
				plain[d] = []int{13, 14, 15, 16, 17, 18, 19, 20}
			}
			fl.put(apiRepo, levels.QuietHours, levels.Entry{Value: plain})
			card := hoursCard(t, u.page())
			if !strings.Contains(card, question) {
				t.Fatalf("no question %q in:\n%s", question, card)
			}
			if got := savedHours(fl); !reflect.DeepEqual(got, plain) {
				t.Fatalf("opening the page changed the hours: %v", got)
			}
			i := strings.Index(card, `id="quiet-hours-ask"`)
			form := card[i : i+strings.Index(card[i:], "</form>")]
			post := url.Values{"quiet_hours": {tc.answer}, "quiet_zone": {"Asia/Tokyo"}, "v": {fieldAfter(form, `name="v" value="`, `"`)}}
			code, body := u.postLimits(post, true)
			if confirm := fieldAfter(body, `name="confirm" value="`, `"`); confirm != "" { // the "Looser:" question, where a clock change frees an hour
				post.Set("confirm", confirm)
				code, body = u.postLimits(post, true)
			}
			got := savedHours(fl)
			if !reflect.DeepEqual(got.Zones(), []string{tc.zone}) {
				t.Fatalf("after %s saved on %v, want %s (%d):\n%s", tc.answer, got.Zones(), tc.zone, code, body)
			}
			if !reflect.DeepEqual(got.Part(tc.zone)["mon"], []int{0, 1, 2, 3, 4, 5, 22, 23}) && tc.zone == "Asia/Tokyo" {
				t.Errorf("yes kept %v, want 22:00 to 06:00 on Tokyo's clock", got.Part(tc.zone)["mon"])
			}
			if strings.Contains(hoursCard(t, u.page()), "Keep 22:00") {
				t.Error("the question came back")
			}
		})
	}
}
