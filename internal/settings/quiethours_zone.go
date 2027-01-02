package settings

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// zoneSep is the separator between a time zone's name and a weekday in a key
// of QuietHours: "Europe/Paris|mon". A key that is only a weekday is hours of
// universal time.
const zoneSep = "|"

// quietStep and quietYear are how Loosens looks: every change of the clocks
// falls inside a year, so a year shows whether one set of hours ever frees
// time another keeps.
const (
	quietStep = 15 * time.Minute // every zone's offset is a whole number of these
	quietYear = 366 * 24 * time.Hour
)

// ZoneOf is the time zone a key of QuietHours is on ("" is universal time)
// and its weekday.
func ZoneOf(key string) (zone, day string) {
	if i := strings.LastIndex(key, zoneSep); i >= 0 {
		return key[:i], key[i+len(zoneSep):]
	}
	return "", key
}

// zoneKey is the key for day on zone; universal time has the plain weekday.
func zoneKey(zone, day string) string {
	if zone == "" || zone == "UTC" {
		return day
	}
	return zone + zoneSep + day
}

// InZone is hours (plain weekdays, as picked on the clock of zone) kept on
// that clock. The zone "" or "UTC" is universal time, as before.
func InZone(zone string, hours QuietHours) QuietHours {
	out := QuietHours{}
	for day, hs := range hours {
		out[zoneKey(zone, day)] = slices.Clone(hs)
	}
	return out
}

// Zones are the time zones q has hours on, sorted; "" (universal time) comes
// first when it has any.
func (q QuietHours) Zones() []string {
	seen := map[string]bool{}
	for key := range q {
		zone, _ := ZoneOf(key)
		seen[zone] = true
	}
	out := make([]string, 0, len(seen))
	for zone := range seen {
		out = append(out, zone)
	}
	slices.Sort(out)
	return out
}

// Part is the hours q has on zone, as plain weekdays.
func (q QuietHours) Part(zone string) QuietHours {
	out := QuietHours{}
	for key, hs := range q {
		if z, day := ZoneOf(key); z == zone {
			out[day] = slices.Clone(hs)
		}
	}
	return out
}

// location is the clock of zone. ok is false for a name no place has: the
// caller then keeps the time quiet.
func location(zone string) (*time.Location, bool) {
	if zone == "" {
		return time.UTC, true
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || loc == time.Local {
		return nil, false
	}
	return loc, true
}

// QuietAt reports whether t is quiet: in any of q's hours, each on its own
// clock at t. Hours on a zone that can't be read count as quiet all day
// (fail closed).
func (q QuietHours) QuietAt(t time.Time) bool {
	for _, zone := range q.Zones() {
		loc, ok := location(zone)
		if !ok {
			return true
		}
		local := t.In(loc)
		if q.Part(zone).Quiet(Weekdays[(int(local.Weekday())+6)%7], local.Hour()) {
			return true
		}
	}
	return false
}

// QuietEnd is when the quiet time that holds at from ends: zero when from is
// not quiet. It is a week after from (to the hour) when no time in
// the coming week is free.
func (q QuietHours) QuietEnd(from time.Time) time.Time {
	start := from.UTC().Truncate(quietStep)
	if !q.QuietAt(start) {
		return time.Time{}
	}
	for i := 1; i <= 7*24*4; i++ {
		if t := start.Add(time.Duration(i) * quietStep); !q.QuietAt(t) {
			return t
		}
	}
	return from.UTC().Truncate(time.Hour).Add(7 * 24 * time.Hour)
}

// Loosens reports whether after frees any time in the coming year (counted
// from now) that q keeps quiet: what the hours mean, not how they are
// written. A year holds every change of the clocks, so the answer doesn't
// depend on the day it is asked.
func (q QuietHours) Loosens(after QuietHours, now time.Time) bool {
	if len(q) == 0 {
		return false
	}
	if len(q.Zones()) <= 1 && len(after.Zones()) <= 1 && slices.Equal(q.Zones(), after.Zones()) {
		// One clock for both: the hours say it all.
		for key, hs := range q {
			for _, h := range hs {
				if !after.Quiet(key, h) {
					return true
				}
			}
		}
		return false
	}
	start := now.UTC().Truncate(quietStep)
	for t := start; t.Before(start.Add(quietYear)); t = t.Add(quietStep) {
		if q.QuietAt(t) && !after.QuietAt(t) {
			return true
		}
	}
	return false
}

// validShape checks the keys and hours without reading the zones' names.
func (q QuietHours) validShape() error {
	for _, key := range sortedKeys(q) {
		zone, day := ZoneOf(key)
		if !slices.Contains(Weekdays, day) {
			return fmt.Errorf("Quiet hours are set per weekday (%s), not %q. Remove it.", strings.Join(Weekdays, ", "), day)
		}
		if strings.Contains(key, zoneSep) && (zone == "" || zone == "UTC") {
			return fmt.Errorf("Quiet hours name a time zone once, with its place name (such as Europe/Paris), not %q. Change it.", key)
		}
		seen := map[int]bool{}
		for _, h := range q[key] {
			if h < 0 || h > 23 {
				return fmt.Errorf("Quiet hours are hours from 0 to 23, not %d (%s). Change it.", h, day)
			}
			if seen[h] {
				return fmt.Errorf("Hour %d is listed twice on %s. List each hour once.", h, day)
			}
			seen[h] = true
		}
	}
	return nil
}

// Validate checks the weekdays, the hours (0 to 23, each once) and that each
// time zone is a place's name. A name that is no place's is refused here, when
// it is saved; one that can't be read later still counts as quiet (QuietAt).
func (q QuietHours) Validate() error {
	if err := q.validShape(); err != nil {
		return err
	}
	for _, zone := range q.Zones() {
		if _, ok := location(zone); !ok {
			return fmt.Errorf("%q is not a time zone Mergepace knows. Pick one from the list, such as Europe/Paris.", zone)
		}
	}
	return nil
}

// ValidShape says whether q can be read: the keys are weekdays (on a zone or
// not) and the hours are from 0 to 23. It leaves the zones' names alone (see
// Validate); a zone that can't be read keeps the time quiet.
func (q QuietHours) ValidShape() bool { return q.validShape() == nil }

// MarshalJSON writes the hours of one zone as {"zone": "Europe/Paris", "mon":
// [22, 23]}, and hours of universal time as before, {"mon": [22, 23]}. Hours
// on several zones (what levels add up to, never saved) keep their keys.
func (q QuietHours) MarshalJSON() ([]byte, error) {
	zones := q.Zones()
	if len(zones) == 1 && zones[0] != "" {
		out := map[string]any{"zone": zones[0]}
		for day, hs := range q.Part(zones[0]) {
			out[day] = hs
		}
		return json.Marshal(out)
	}
	return json.Marshal(map[string][]int(q))
}

// UnmarshalJSON reads the form MarshalJSON writes, and the keys of several
// zones as they are.
func (q *QuietHours) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw == nil {
		*q = nil
		return nil
	}
	zone := ""
	if z, ok := raw["zone"]; ok {
		if err := json.Unmarshal(z, &zone); err != nil {
			return fmt.Errorf("The zone of quiet hours is a place's name, such as Europe/Paris.")
		}
		delete(raw, "zone")
	}
	out := QuietHours{}
	for key, v := range raw {
		var hs []int
		if err := json.Unmarshal(v, &hs); err != nil {
			return fmt.Errorf("Quiet hours for %s are a list of hours from 0 to 23.", key)
		}
		if !strings.Contains(key, zoneSep) {
			key = zoneKey(zone, key)
		}
		out[key] = hs
	}
	*q = out
	return nil
}

// Quiet reports whether hour on key (a weekday, or a weekday on a zone) is
// quiet. Hours of universal time are the plain weekdays.
func (q QuietHours) Quiet(key string, hour int) bool { return slices.Contains(q[key], hour) }

// Add is q with every hour of more added (never fewer: "only stricter").
// Hours on different zones stay apart, each on its own clock.
func (q QuietHours) Add(more QuietHours) QuietHours {
	out := QuietHours{}
	for _, src := range []QuietHours{q, more} {
		for d, hs := range src {
			out[d] = append(out[d], hs...)
		}
	}
	for d := range out {
		slices.Sort(out[d])
		out[d] = slices.Compact(out[d])
	}
	return out
}
