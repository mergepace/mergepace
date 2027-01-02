package quiethours

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

func zone(t *testing.T, name string, at time.Time) Clock {
	t.Helper()
	z, ok := ZoneNamed(name)
	if !ok {
		t.Fatalf("no zone %s", name)
	}
	return Clock{Zone: z, At: at}
}

// Hours kept on a zone read the same in January and in July.
func TestKeptHoursReadTheSameAllYear(t *testing.T) {
	t.Parallel()
	winter := zone(t, "America/Toronto", time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC))
	summer := zone(t, "America/Toronto", time.Date(2027, 7, 14, 12, 0, 0, 0, time.UTC))
	q, problem := winter.Kept(Pick{Start: 22, End: 6, Days: settings.Weekdays}, false)
	if problem != "" {
		t.Fatal(problem)
	}
	if zs := q.Zones(); len(zs) != 1 || zs[0] != "America/Toronto" {
		t.Fatalf("zones %v", zs)
	}
	for name, c := range map[string]Clock{"January": winter, "July": summer} {
		if got := c.Says(q); got != "22:00 to 06:00 every day, Toronto time" {
			t.Errorf("%s: %q", name, got)
		}
	}
	// What it means in universal time moves with the clocks.
	for when, quiet := range map[time.Time]bool{
		time.Date(2027, 1, 13, 3, 30, 0, 0, time.UTC):  true,  // 22:30 in Toronto
		time.Date(2027, 7, 14, 3, 30, 0, 0, time.UTC):  true,  // 23:30
		time.Date(2027, 1, 13, 10, 30, 0, 0, time.UTC): true,  // 05:30
		time.Date(2027, 7, 14, 10, 30, 0, 0, time.UTC): false, // 06:30
	} {
		if q.QuietAt(when) != quiet {
			t.Errorf("quiet at %s: want %v", when, quiet)
		}
	}
}

// Somebody in another zone sees the same hours with that zone's name and
// their own beside it; two zones both count; an unreadable one says so.
func TestSaysOtherZones(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)
	toronto := zone(t, "America/Toronto", at)
	q, _ := toronto.Kept(Pick{Start: 22, End: 6, Days: settings.Weekdays}, false)
	paris := zone(t, "Europe/Paris", at)
	if got, want := paris.Says(q), "22:00 to 06:00 every day, Toronto time (04:00 to 12:00 every day on your clock)"; got != want {
		t.Errorf("from Paris: %q, want %q", got, want)
	}
	two := q.Add(settings.InZone("Europe/Paris", settings.QuietHours{"mon": {9}}))
	if got := toronto.Says(two); got == "" || !strings.Contains(got, "both count") || !strings.Contains(got, "Toronto time") || !strings.Contains(got, "Paris time") {
		t.Errorf("two zones: %q", got)
	}
	bad := settings.QuietHours{"Not/AZone|mon": {1}}
	if got := toronto.Says(bad); got != Unreadable {
		t.Errorf("unreadable: %q", got)
	}
	// Hours saved before zones keep their words.
	if got := toronto.Says(settings.QuietHours{"mon": {3, 4}}); got != toronto.Words(settings.QuietHours{"mon": {3, 4}}) {
		t.Errorf("legacy: %q", got)
	}
}

// Hours picked as "work only in these" keep the zone too.
func TestKeptOnly(t *testing.T) {
	t.Parallel()
	c := zone(t, "Asia/Tokyo", time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC))
	q, problem := c.Kept(Pick{Start: 9, End: 17, Days: []string{"tue"}}, true)
	if problem != "" {
		t.Fatal(problem)
	}
	p := q.Part("Asia/Tokyo")
	if p.Quiet("tue", 9) || p.Quiet("tue", 16) || !p.Quiet("tue", 8) || !p.Quiet("tue", 17) || !p.Quiet("mon", 9) {
		t.Errorf("%v", p)
	}
	if _, problem := c.Kept(Pick{Start: 9, End: 17}, true); problem == "" {
		t.Error("no day picked was accepted")
	}
}

func TestSameHours(t *testing.T) {
	t.Parallel()
	a := settings.InZone("Europe/Paris", settings.QuietHours{"mon": {1}})
	if !SameHours(a, settings.InZone("Europe/Paris", settings.QuietHours{"mon": {1}})) {
		t.Error("the same hours differ")
	}
	if SameHours(a, settings.InZone("Asia/Tokyo", settings.QuietHours{"mon": {1}})) || SameHours(a, nil) || !SameHours(nil, settings.QuietHours{}) {
		t.Error("different zones or none were taken as the same")
	}
}

func TestAskOnlyForHoursWithoutAZone(t *testing.T) {
	t.Parallel()
	tokyo, _ := ZoneNamed("Asia/Tokyo")
	c := Clock{Zone: tokyo, At: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)}
	plain := settings.QuietHours{}
	for _, d := range settings.Weekdays {
		plain[d] = []int{13, 14, 15, 16, 17, 18, 19, 20}
	}
	if q, ok := c.Ask(plain); !ok || q != "Keep 22:00 to 06:00 all year in Tokyo time?" {
		t.Errorf("Ask = %q, %v", q, ok)
	}
	if _, ok := c.Ask(UTCKept(plain)); ok {
		t.Error("asked again after no")
	}
	if kept, _ := c.Keep(plain); len(kept.Zones()) != 1 || kept.Zones()[0] != "Asia/Tokyo" {
		t.Errorf("Keep = %v", kept)
	}
	if _, ok := (Clock{Zone: time.UTC, At: c.At}).Ask(plain); ok {
		t.Error("asked on a universal-time clock")
	}
	if _, ok := c.Ask(nil); ok {
		t.Error("asked with no hours")
	}
}
