package panels

import (
	"net/url"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// The hours are kept on the zone the form names, as picked, and read back on
// that zone whatever clock the reader has.
func TestHoursKeepTheZoneTheFormNames(t *testing.T) {
	t.Parallel()
	f := feature(t, "hours")
	set := url.Values{"quiet_hours": {Own}, hoursStart: {"09:00"}, hoursEnd: {"17:00"}, hoursDays: {"", "tue"}, hoursZone: {"Asia/Tokyo"}}
	list, wrongs := Changes(f, hoursIn(testCodec, nil), hoursForm(t, testCodec, nil, set))
	if len(wrongs) != 0 || len(list) != 1 {
		t.Fatalf("%+v %+v", list, wrongs)
	}
	q := list[0].Value.(settings.QuietHours)
	if zs := q.Zones(); len(zs) != 1 || zs[0] != "Asia/Tokyo" {
		t.Fatalf("kept on %v, want Asia/Tokyo", zs)
	}
	if p := q.Part("Asia/Tokyo"); p.Quiet("tue", 9) || !p.Quiet("tue", 17) || !p.Quiet("mon", 9) {
		t.Errorf("not the hours picked: %v", p)
	}
	for key, want := range map[string]string{hoursZone: "Asia/Tokyo", hoursStart: "09:00", hoursEnd: "17:00", hoursDays: "tue"} {
		if got := testCodec.hoursText(key, q); got != want {
			t.Errorf("%s reads %q, want %q", key, got, want)
		}
	}
}
