package quiethours

import (
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

// Hours saved with a time zone (settings.InZone) keep the hours as they were
// picked on that zone's clock, so they read the same in January and in July.
// Everything else here works on UTC hours of the week, so a zoned set is
// first brought to the UTC hours it means at the moment of the Clock.

// ZoneName is a zone's place in words: "America/New_York" is "New York".
func ZoneName(zone string) string {
	if i := strings.LastIndex(zone, "/"); i >= 0 {
		zone = zone[i+1:]
	}
	return strings.ReplaceAll(zone, "_", " ")
}

// zoned reports whether q has hours on a zone other than universal time.
func zoned(q settings.QuietHours) bool {
	for _, z := range q.Zones() {
		if z != "" {
			return true
		}
	}
	return false
}

// Flat is the UTC hours of the week that q means at the moment of this clock:
// each part on its own zone's clock. An hour that is only partly quiet on a
// zone that is not a whole number of hours from UTC counts as quiet, and a
// zone that can't be read counts as quiet all week (fail closed).
func (c Clock) Flat(q settings.QuietHours) settings.QuietHours {
	if !zoned(q) {
		return q
	}
	at := c.At.UTC()
	monday := time.Date(at.Year(), at.Month(), at.Day()-(int(at.Weekday())+6)%7, 0, 0, 0, 0, time.UTC)
	out := settings.QuietHours{}
	for h := range weekMinutes / 60 {
		start := monday.Add(time.Duration(h) * time.Hour)
		for i := range 4 {
			if q.QuietAt(start.Add(time.Duration(i) * step * time.Minute)) {
				day := settings.Weekdays[h/24]
				out[day] = append(out[day], h%24)
				break
			}
		}
	}
	return out
}

// Kept is the hours picked on this clock, kept as they are on its zone: hours
// quiet are the ones picked, and where only is true (the pick is when work
// may start) the ones that aren't. The same problems as UTC and Only give.
func (c Clock) Kept(p Pick, only bool) (settings.QuietHours, string) {
	if _, problem := c.UTC(p); problem != "" {
		return nil, problem
	}
	hours := (p.End - p.Start + 24) % 24
	if hours == 0 {
		p.Start, hours = 0, 24
	}
	picked := map[string][]bool{}
	for _, d := range settings.Weekdays {
		picked[d] = make([]bool, 24)
	}
	for i, day := range settings.Weekdays {
		if !slices.Contains(p.Days, day) {
			continue
		}
		for k := range hours {
			m := i*24 + p.Start + k
			picked[settings.Weekdays[m/24%7]][m%24] = true
		}
	}
	q := settings.QuietHours{}
	for _, d := range settings.Weekdays {
		for h, on := range picked[d] {
			if on != only {
				q[d] = append(q[d], h)
			}
		}
	}
	return settings.InZone(c.Zone.String(), q), ""
}

// SameHours reports whether a and b are the same hours on the same zones.
func SameHours(a, b settings.QuietHours) bool {
	za := a.Zones()
	if none(a) || none(b) {
		return none(a) && none(b)
	}
	if !slices.Equal(za, b.Zones()) {
		return false
	}
	for _, z := range za {
		if !Same(a.Part(z), b.Part(z)) {
			return false
		}
	}
	return true
}

// none reports whether q has no hour at all, on any zone.
func none(q settings.QuietHours) bool {
	for _, hs := range q {
		if len(hs) > 0 {
			return false
		}
	}
	return true
}

// ZoneWords is where q's hours are kept, for a row: "Toronto time", "Toronto
// time and Paris time"; "" for hours of universal time (saved before zones).
func ZoneWords(q settings.QuietHours) string {
	var names []string
	for _, z := range q.Zones() {
		if z != "" {
			names = append(names, ZoneName(z)+" time")
		}
	}
	return strings.Join(names, " and ")
}

// Unreadable is the words for hours whose time zone can't be read.
const Unreadable = "No new starts: the time zone of these hours can't be read. Pick a time zone and save the hours again."

// ZoneProblem says whether a zone of q can't be read.
func ZoneProblem(q settings.QuietHours) bool {
	for _, z := range q.Zones() {
		if z == "" {
			continue
		}
		if _, ok := ZoneNamed(z); !ok {
			return true
		}
	}
	return false
}

// Says is q in words for a person on this clock, with the zone it is kept on:
// "22:00 to 06:00 every day, Toronto time". Someone on another clock sees the
// same hours with that zone's name and their own beside it ("22:00 to 06:00
// every day, Toronto time (19:00 to 03:00 on your clock)"). Hours on several
// zones are each said, and both count.
func (c Clock) Says(q settings.QuietHours) string {
	if ZoneProblem(q) {
		return Unreadable
	}
	if !zoned(q) {
		return c.Words(q)
	}
	var parts []string
	for _, z := range q.Zones() {
		part := q.Part(z)
		if z == "" {
			parts = append(parts, c.Words(part))
			continue
		}
		zone, _ := ZoneNamed(z)
		own := Clock{Zone: zone, At: c.At}
		theirs := own.Words(own.Flat(settings.InZone(z, part)))
		text := theirs + ", " + ZoneName(z) + " time"
		if z != c.Zone.String() {
			if mine := c.Words(c.Flat(settings.InZone(z, part))); mine != theirs {
				text += " (" + mine + " on your clock)"
			}
		}
		parts = append(parts, text)
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts, " and ") + ": both count"
}

// UTCKept is zone-less hours kept on purpose in universal time: the same
// hours on the zone "Etc/UTC", which no clock change moves and which is never
// asked about again.
func UTCKept(q settings.QuietHours) settings.QuietHours { return settings.InZone("Etc/UTC", q) }

// Ask is the question put once for hours saved without a time zone, on a
// clock that isn't universal time: "Keep 22:00 to 06:00 all year in Toronto
// time?". ok is false when there is nothing to ask: the hours already have a
// zone, are none, differ from day to day, or this clock is universal time.
// Yes is Kept on this clock; no is UTCKept.
func (c Clock) Ask(q settings.QuietHours) (question string, ok bool) {
	if none(q) || zoned(q) || !q.ValidShape() || c.Zone.String() == time.UTC.String() {
		return "", false
	}
	if _, picked := c.Picked(q); !picked {
		return "", false
	}
	return "Keep " + strings.TrimSuffix(c.Words(q), " every day") + " all year in " + ZoneName(c.Zone.String()) + " time?", true
}

// Keep is the hours of q kept on this clock's zone: what "yes" to Ask saves.
func (c Clock) Keep(q settings.QuietHours) (settings.QuietHours, bool) {
	p, ok := c.Picked(q)
	if !ok {
		return nil, false
	}
	kept, problem := c.Kept(p, false)
	return kept, problem == ""
}
