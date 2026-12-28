package quiethours

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

// winter is a Wednesday in January: New York is 5 hours behind UTC then,
// Paris 1 ahead and Auckland 13.
var winter = time.Date(2026, time.January, 14, 12, 0, 0, 0, time.UTC)

// clockIn is the clock of the zone called name in winter.
func clockIn(t *testing.T, name string) Clock {
	t.Helper()
	zone, ok := ZoneNamed(name)
	if !ok {
		t.Fatalf("no zone %s", name)
	}
	return Clock{Zone: zone, At: winter}
}

// utc are the UTC hours of a pick on c's clock, every day when it names none.
func utc(t *testing.T, c Clock, start, end int, days ...string) settings.QuietHours {
	t.Helper()
	if len(days) == 0 {
		days = settings.Weekdays
	}
	q, problem := c.UTC(Pick{Start: start, End: end, Days: days})
	if problem != "" {
		t.Fatalf("%d to %d on %v: %s", start, end, days, problem)
	}
	return q
}

// A browser names a place; the server's own zone and anything that isn't a
// place are refused.
func TestZoneNamed(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"": "UTC", "UTC": "UTC", "America/New_York": "America/New_York", "Asia/Kolkata": "Asia/Kolkata"} {
		if zone, ok := ZoneNamed(name); !ok || zone.String() != want {
			t.Errorf("%q: %v %v, want %s", name, zone, ok, want)
		}
	}
	for _, name := range []string{"Local", "Not/AZone", "../../etc/passwd", "/etc/localtime", "America/New York"} {
		if zone, ok := ZoneNamed(name); ok {
			t.Errorf("%q is taken as %v", name, zone)
		}
	}
}

// A night runs into the next morning, the same hour twice is the whole day,
// and a pick without days or with an hour that isn't one is refused.
func TestUTC(t *testing.T) {
	t.Parallel()
	c := clockIn(t, "UTC")
	if q := utc(t, c, 22, 2, "sun"); !reflect.DeepEqual(q, settings.QuietHours{"sun": {22, 23}, "mon": {0, 1}}) {
		t.Errorf("Sun 22 to Mon 2: %v", q)
	}
	if q := utc(t, c, 5, 5, "wed"); len(q["wed"]) != 24 || len(q) != 1 {
		t.Errorf("the same hour twice is the whole day: %v", q)
	}
	for _, p := range []Pick{{24, 2, []string{"wed"}}, {2, -1, []string{"wed"}}, {22, 6, nil}, {22, 6, []string{"someday"}}} {
		if q, problem := c.UTC(p); problem == "" {
			t.Errorf("%+v is taken as %v", p, q)
		}
	}
}

// Hours picked on a clock are kept as UTC hours that cover the same time,
// across midnight and the week's end; half an hour off covers both UTC hours
// it touches.
func TestUTCInOtherZones(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		zone       string
		start, end int
		day        string
		want       settings.QuietHours
	}{
		{"Europe/Paris", 22, 6, "fri", settings.QuietHours{"fri": {21, 22, 23}, "sat": {0, 1, 2, 3, 4}}},
		{"Asia/Kolkata", 9, 10, "mon", settings.QuietHours{"mon": {3, 4}}},
		{"America/New_York", 22, 1, "sun", settings.QuietHours{"mon": {3, 4, 5}}},
		{"America/New_York", 20, 21, "sun", settings.QuietHours{"mon": {1}}},
		{"Pacific/Auckland", 0, 1, "mon", settings.QuietHours{"sun": {11}}},
	} {
		if got := utc(t, clockIn(t, tc.zone), tc.start, tc.end, tc.day); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s, %s %d to %d: %v, want %v", tc.zone, tc.day, tc.start, tc.end, got, tc.want)
		}
	}
}

// What a person picked is what the form shows them again, on their own
// clock, in every zone: whole hours, half and quarter hours, and across the
// date line.
func TestPickedShowsWhatWasPicked(t *testing.T) {
	t.Parallel()
	week := settings.Weekdays
	for _, zone := range []string{"UTC", "America/New_York", "America/St_Johns", "Europe/Paris", "Asia/Kolkata", "Asia/Kathmandu", "Pacific/Auckland"} {
		c := clockIn(t, zone)
		for _, days := range [][]string{week, week[:5], week[5:], {"wed"}, {"sun"}, {"mon", "wed", "fri"}, {"mon", "sun"}} {
			for start := range 24 {
				for _, hours := range []int{0, 1, 8, 12, 23} { // 0: the whole day
					end := (start + hours) % 24
					q := utc(t, c, start, end, days...)
					p, ok := c.Picked(q)
					if !ok {
						t.Fatalf("%s: %d to %d on %v can't be shown again", zone, start, end, days)
					}
					if again := utc(t, c, p.Start, p.End, p.Days...); !reflect.DeepEqual(again, q) {
						t.Fatalf("%s: %d to %d on %v shows as %+v, other hours", zone, start, end, days, p)
					}
					// On a clock with whole hours the very same pick shows, not
					// only one that means the same.
					if c.ahead()%60 == 0 && hours > 0 && (p.Start != start || p.End != end || !slices.Equal(p.Days, days)) {
						t.Fatalf("%s: %d to %d on %v shows as %+v", zone, start, end, days, p)
					}
				}
			}
		}
	}
}

// Hours one pick can't give (they differ from day to day, or stop twice a
// day) aren't shown as if one had.
func TestPickedSaysWhenNoOnePickGivesTheHours(t *testing.T) {
	t.Parallel()
	c := clockIn(t, "America/New_York")
	nights := utc(t, c, 22, 6, "mon", "tue")
	for name, q := range map[string]settings.QuietHours{
		"none":                         nil,
		"other hours on another day":   nights.Add(utc(t, c, 9, 17, "sat")),
		"twice a day":                  utc(t, c, 1, 3).Add(utc(t, c, 12, 14)),
		"nights and whole weekends":    nights.Add(utc(t, c, 0, 0, "sat", "sun")),
		"from midday to the next noon": utc(t, c, 12, 0, "wed").Add(utc(t, c, 0, 12, "thu")),
	} {
		if p, ok := c.Picked(q); ok {
			t.Errorf("%s: shown as %+v", name, p)
		}
	}
}

// Hours in words are on the person's clock, to the minute where it isn't a
// whole number of hours from UTC.
func TestWords(t *testing.T) {
	t.Parallel()
	ny, delhi := clockIn(t, "America/New_York"), clockIn(t, "Asia/Kolkata")
	for _, tc := range []struct {
		c    Clock
		q    settings.QuietHours
		want string
	}{
		{ny, nil, "none"},
		{ny, utc(t, ny, 23, 6), "23:00 to 06:00 every day"},
		{ny, utc(t, ny, 22, 6, "mon", "tue", "wed", "thu", "fri"), "22:00 to 06:00, Mon–Fri"},
		{ny, utc(t, ny, 12, 0, "fri"), "12:00 to 24:00, Fri"},
		{ny, utc(t, ny, 0, 9, "mon", "wed", "sat", "sun"), "00:00 to 09:00, Mon, Wed, Sat–Sun"},
		{ny, utc(t, ny, 0, 0, "sat", "sun"), "all day, Sat–Sun"},
		{ny, utc(t, ny, 0, 0), "all day, every day"},
		{ny, utc(t, ny, 1, 3).Add(utc(t, ny, 12, 14)), "28 hours a week"},
		{delhi, utc(t, delhi, 22, 6), "21:30 to 06:30 every day"},
	} {
		if got := tc.c.Words(tc.q); got != tc.want {
			t.Errorf("%s, %v: %q, want %q", tc.c.Zone, tc.q, got, tc.want)
		}
	}
}

// The hours left for new starts are on the person's clock too: a night
// picked as 23:00 to 06:00 in New York leaves 06:00 to 23:00, not the UTC
// hours it is kept as, and Friday's night stops on Saturday morning there.
func TestWork(t *testing.T) {
	t.Parallel()
	ny, delhi := clockIn(t, "America/New_York"), clockIn(t, "Asia/Kolkata")
	for name, tc := range map[string]struct {
		got, want []Bar
	}{
		"no quiet hours":  {ny.Work(nil), []Bar{{"Every day", 0, 24, "any hour"}}},
		"never":           {ny.Work(utc(t, ny, 0, 0)), []Bar{{"Every day", 0, 0, "no new starts"}}},
		"nights":          {ny.Work(utc(t, ny, 23, 6)), []Bar{{"Every day", 6, 23, "06:00 to 23:00"}}},
		"nights in Delhi": {delhi.Work(utc(t, delhi, 22, 6)), []Bar{{"Every day", 6.5, 21.5, "06:30 to 21:30"}}},
		"Friday's night": {ny.Work(utc(t, ny, 22, 6, "fri")), []Bar{{"Mon–Thu", 0, 24, "any hour"}, {"Fri", 0, 22, "00:00 to 22:00"},
			{"Sat", 6, 24, "06:00 to 24:00"}, {"Sun", 0, 24, "any hour"}}},
		"a break on Monday": {ny.Work(utc(t, ny, 9, 12, "mon")), []Bar{{"Mon", 0, 9, "00:00 to 09:00"}, {"", 12, 24, "12:00 to 24:00"},
			{"Tue–Sun", 0, 24, "any hour"}}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, tc.got, tc.want)
		}
	}
}

// The clock says whose it is, in words a person knows.
func TestText(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"America/New_York": "on your clock (America/New York)", "UTC": "in universal time (UTC)"} {
		if got := clockIn(t, name).Text(); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// Only leaves work the hours picked and no other, PickedOnly reads them back,
// and where the clock isn't a whole number of hours from UTC work never starts
// outside the pick.
func TestOnly(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"UTC", "America/New_York", "Asia/Kolkata", "Pacific/Auckland"} {
		c := clockIn(t, name)
		for _, p := range []Pick{
			{Start: 9, End: 17, Days: settings.Weekdays[:5]}, {Start: 22, End: 6, Days: []string{"fri", "sun"}}, {Start: 0, End: 0, Days: settings.Weekdays[:5]},
			{Start: 18, End: 8, Days: settings.Weekdays}, {Start: 12, End: 12, Days: []string{"mon"}},
		} {
			q, problem := c.Only(p)
			if problem != "" {
				t.Fatalf("%s %+v: %s", name, p, problem)
			}
			whole := p
			if p.Start == p.End {
				whole.Start, whole.End = 0, 0
			}
			if got, ok := c.PickedOnly(q); !ok || !reflect.DeepEqual(got, whole) {
				t.Errorf("%s %+v reads back as %+v %v", name, p, got, ok)
			}
			hours := (p.End - p.Start + 24) % 24
			for m := 0; m < weekMinutes; m += step {
				in := false
				for i, d := range settings.Weekdays {
					from := i*dayMinutes + whole.Start*60
					in = in || slices.Contains(p.Days, d) && inWeek(m-from) < (hours+23)%24*60+60
				}
				if !c.quietAt(q, m) && !in {
					t.Fatalf("%s %+v: work starts at minute %d of the week, outside it", name, p, m)
				}
				if name != "Asia/Kolkata" && c.quietAt(q, m) && in {
					t.Fatalf("%s %+v: no work at minute %d of the week, inside it", name, p, m)
				}
			}
		}
	}
	c := clockIn(t, "UTC")
	for name, q := range map[string]settings.QuietHours{"any hour": nil, "never": utc(t, c, 0, 0), "quiet by day on work days": utc(t, c, 8, 18, settings.Weekdays[:5]...)} {
		if p, ok := c.PickedOnly(q); ok {
			t.Errorf("%s: shown as %+v", name, p)
		}
	}
	if _, problem := c.Only(Pick{Start: 9, End: 17}); problem == "" {
		t.Error("no days, and nothing is wrong")
	}
}

// The zones to pick from say how far they are from UTC now, west to east,
// with the clock's own among them.
func TestPlaces(t *testing.T) {
	t.Parallel()
	list := clockIn(t, "America/Moncton").Places()
	texts := make([]string, len(list))
	for i, p := range list {
		texts[i] = p.Text
	}
	at := -1
	for _, want := range []string{"America/New York (UTC−5)", "America/Moncton (UTC−4)", "Universal time (UTC)", "Europe/Paris (UTC+1)", "Asia/Kolkata (UTC+5:30)", "Pacific/Auckland (UTC+13)"} {
		i := slices.Index(texts, want)
		if i <= at {
			t.Fatalf("%q at %d, after %d: %q", want, i, at, texts)
		}
		at = i
	}
	if len(list) != len(places)+1 {
		t.Errorf("%d zones, want every one of %d and its own", len(list), len(places))
	}
}
