// Package quiethours puts quiet hours on a person's own clock. They are kept
// as UTC hours for each weekday (settings.QuietHours); a person picks and
// reads them in their own time zone. Everything here is a function of a zone
// and a moment.
package quiethours

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

// Clock is the clock of a person in Zone at the moment At, which decides
// whether summer time counts.
type Clock struct {
	Zone *time.Location
	At   time.Time
}

// ZoneNamed is the time zone a browser names ("America/New_York"); no name
// is UTC. ok is false for a name that is no place's; "Local" would be the
// server's own zone, which says nothing about the person.
func ZoneNamed(name string) (zone *time.Location, ok bool) {
	loc, err := time.LoadLocation(name)
	if err != nil || loc == time.Local {
		return nil, false
	}
	return loc, true
}

// Text says whose clock hours are on, to follow them.
func (c Clock) Text() string {
	if c.Zone.String() == time.UTC.String() {
		return "in universal time (UTC)"
	}
	return "on your clock (" + strings.ReplaceAll(c.Zone.String(), "_", " ") + ")"
}

// Pick is quiet hours as a person picks them on their clock: from the hour
// Start to the hour End (0 to 23) on each of Days. An End before Start is
// the next morning, and the same hour twice is the whole day.
type Pick struct {
	Start, End int
	Days       []string
}

const (
	dayMinutes  = 24 * 60
	weekMinutes = 7 * dayMinutes
	// step is what every zone's offset from UTC is a whole number of.
	step = 15
)

// ahead is how many minutes the clock is ahead of UTC.
func (c Clock) ahead() int {
	_, seconds := c.At.In(c.Zone).Zone()
	return seconds / 60
}

// inWeek is a minute counted from Monday 00:00, brought back into the week.
func inWeek(minute int) int { return (minute%weekMinutes + weekMinutes) % weekMinutes }

// UTC are the UTC hours that cover what was picked on this clock, or what is
// wrong with the pick. Where the clock isn't a whole number of hours from
// UTC they cover both hours it touches: never less time than was asked for.
func (c Clock) UTC(p Pick) (q settings.QuietHours, problem string) {
	if p.Start < 0 || p.Start > 23 || p.End < 0 || p.End > 23 {
		return nil, "pick the hours from the lists."
	}
	from, hours := p.Start, (p.End-p.Start+24)%24
	if hours == 0 {
		from, hours = 0, 24
	}
	q = settings.QuietHours{}
	for i, day := range settings.Weekdays {
		if !slices.Contains(p.Days, day) {
			continue
		}
		start := i*dayMinutes + from*60 - c.ahead()
		start -= inWeek(start) % 60
		for m := start; m < (i*24+from+hours)*60-c.ahead(); m += 60 {
			d := settings.Weekdays[inWeek(m)/dayMinutes]
			q[d] = append(q[d], inWeek(m)/60%24)
		}
	}
	if len(q) == 0 {
		return nil, "tick at least one day."
	}
	return settings.QuietHours{}.Add(q), ""
}

// quietAt reports whether q is quiet at a minute of the week on this clock.
func (c Clock) quietAt(q settings.QuietHours, minute int) bool {
	m := inWeek(minute - c.ahead())
	return q.Quiet(settings.Weekdays[m/dayMinutes], m/60%24)
}

// found is the pick that gives some hours, with where they start and stop to
// the minute (minutes after midnight): where the clock is half an hour off
// UTC's hours, they cover a little more than was picked.
type found struct {
	Pick
	from, to int
}

// find is the one pick that gives q on this clock. ok is false when no one
// pick does: there are no hours, or they differ from day to day.
func (c Clock) find(q settings.QuietHours) (f found, ok bool) {
	q = c.Flat(q)
	on := map[string]bool{}
	for m := 0; m < weekMinutes; m += step {
		if !c.quietAt(q, m) || c.quietAt(q, m-step) {
			continue // not where a stretch of quiet hours starts
		}
		stop := m
		for c.quietAt(q, stop) {
			stop += step
		}
		// The whole hours in the stretch are the ones that were picked, on
		// each day it covers (hours that end just before they start again
		// run together).
		from, to := (m+59)/60*60, stop/60*60
		days := (to - from + dayMinutes - 1) / dayMinutes
		one := found{Pick: Pick{Start: from / 60 % 24, End: to / 60 % 24}, from: from % dayMinutes, to: to % dayMinutes}
		if days == 1 {
			one.from, one.to = m%dayMinutes, stop%dayMinutes
		}
		if len(on) > 0 && (one.Start != f.Start || one.End != f.End) {
			return found{}, false
		}
		f = one
		for d := range days {
			on[settings.Weekdays[(from/dayMinutes+d)%7]] = true
		}
	}
	always := len(on) == 0 && c.quietAt(q, 0) // quiet all week: nothing starts
	for _, d := range settings.Weekdays {
		if always || on[d] {
			f.Days = append(f.Days, d)
		}
	}
	// Only a pick that gives these very hours counts.
	if again, problem := c.UTC(f.Pick); problem != "" || !Same(again, q) {
		return found{}, false
	}
	return f, true
}

// Picked is the pick that gives q on this clock, so a form can show what is
// saved. ok is false when no one pick does: there are no hours, or they
// differ from day to day.
func (c Clock) Picked(q settings.QuietHours) (p Pick, ok bool) {
	f, ok := c.find(q)
	return f.Pick, ok
}

// Only are the UTC hours to keep quiet so that work starts only in what was
// picked on this clock, or what is wrong with the pick. Where the clock isn't
// a whole number of hours from UTC an hour only partly picked is quiet: work
// never starts outside what was asked for.
func (c Clock) Only(p Pick) (q settings.QuietHours, problem string) {
	if _, problem := c.UTC(p); problem != "" {
		return nil, problem
	}
	hours := (p.End - p.Start + 24) % 24
	if hours == 0 {
		p.Start, hours = 0, 24
	}
	picked := make([]bool, weekMinutes/step)
	for i, day := range settings.Weekdays {
		if !slices.Contains(p.Days, day) {
			continue
		}
		from := i*dayMinutes + p.Start*60
		for m := from; m < from+hours*60; m += step {
			picked[inWeek(m-c.ahead())/step] = true
		}
	}
	q = settings.QuietHours{}
	for h := range weekMinutes / 60 {
		if slices.Contains(picked[h*60/step:(h+1)*60/step], false) {
			d := settings.Weekdays[h/24]
			q[d] = append(q[d], h%24)
		}
	}
	return q, ""
}

// PickedOnly is the pick Only gives q for on this clock, so a form can show
// what is saved. ok is false when no one pick does: work starts at any hour,
// at none, or at hours that differ from day to day.
func (c Clock) PickedOnly(q settings.QuietHours) (p Pick, ok bool) {
	q = c.Flat(q)
	if Same(q, nil) {
		return Pick{}, false
	}
	quiet, free := c.week(q)
	for start := range 24 {
		for hours := 1; hours <= 24; hours++ {
			p := Pick{Start: start, End: (start + hours) % 24}
			for i, day := range settings.Weekdays {
				if from := (i*24 + start) * 60; !anyQuiet(quiet, from, from+hours*60) {
					p.Days = append(p.Days, day)
				}
			}
			// Each day leaves its hours, or one less where the two clocks don't
			// share whole hours.
			if n := len(p.Days); free > n*hours || free < n*(hours-1) || n == 0 {
				continue
			}
			if again, problem := c.Only(p); problem == "" && Same(again, q) {
				return p, true
			}
		}
	}
	return Pick{}, false
}

// week is, for each step of the week on this clock where an hour of UTC
// starts, whether q is quiet then, and how many hours of the week aren't.
func (c Clock) week(q settings.QuietHours) (quiet []bool, free int) {
	quiet, ahead := make([]bool, weekMinutes/step), c.ahead()
	for h := range weekMinutes / 60 {
		on := q.Quiet(settings.Weekdays[h/24], h%24)
		if quiet[inWeek(h*60+ahead)/step] = on; !on {
			free++
		}
	}
	return quiet, free
}

// anyQuiet reports whether an hour of UTC that lies whole between two minutes
// of the week on the clock is quiet (week).
func anyQuiet(quiet []bool, from, to int) bool {
	for m := from; m+60 <= to; m += step {
		if quiet[inWeek(m)/step] {
			return true
		}
	}
	return false
}

// Place is a time zone to pick: its name and how far it is from universal
// time ("Europe/Paris (UTC+1)").
type Place struct{ Name, Text string }

// places are the zones offered: one or two for each time people work in.
var places = []string{"Pacific/Honolulu", "America/Anchorage", "America/Los_Angeles", "America/Denver", "America/Phoenix", "America/Chicago", "America/Mexico_City",
	"America/New_York", "America/Toronto", "America/Bogota", "America/Halifax", "America/St_Johns", "America/Sao_Paulo", "America/Argentina/Buenos_Aires", "UTC", "Europe/London", "Africa/Lagos",
	"Europe/Paris", "Europe/Berlin", "Africa/Cairo", "Africa/Johannesburg", "Europe/Helsinki", "Europe/Istanbul", "Africa/Nairobi", "Asia/Riyadh", "Asia/Tehran", "Asia/Dubai", "Asia/Karachi", "Asia/Kolkata",
	"Asia/Kathmandu", "Asia/Dhaka", "Asia/Bangkok", "Asia/Jakarta", "Asia/Shanghai", "Asia/Singapore", "Asia/Tokyo", "Asia/Seoul", "Australia/Adelaide", "Australia/Brisbane", "Australia/Sydney", "Pacific/Auckland"}

// Places are the time zones to pick from at the moment At, west to east, with
// this clock's own among them.
func (c Clock) Places() []Place {
	names := places
	if own := c.Zone.String(); !slices.Contains(names, own) {
		names = append(slices.Clone(names), own)
	}
	type at struct {
		Place
		ahead int
	}
	var list []at
	for _, name := range names {
		zone, ok := ZoneNamed(name)
		if !ok {
			continue
		}
		there := Clock{Zone: zone, At: c.At}.ahead()
		list = append(list, at{Place{name, placeText(name, there)}, there})
	}
	slices.SortStableFunc(list, func(a, b at) int { return a.ahead - b.ahead })
	out := make([]Place, len(list))
	for i, p := range list {
		out[i] = p.Place
	}
	return out
}

func placeText(name string, ahead int) string {
	if name == time.UTC.String() {
		return "Universal time (UTC)"
	}
	return strings.ReplaceAll(name, "_", " ") + " (" + offset(ahead) + ")"
}

// offset is how far ahead of universal time a clock is: "UTC+5:30".
func offset(minutes int) string {
	if minutes == 0 {
		return "UTC"
	}
	sign := "+"
	if minutes < 0 {
		sign, minutes = "−", -minutes
	}
	text := fmt.Sprintf("UTC%s%d", sign, minutes/60)
	if m := minutes % 60; m != 0 {
		text += fmt.Sprintf(":%02d", m)
	}
	return text
}

// Same reports whether a and b are quiet in the same hours, however each
// lists them.
func Same(a, b settings.QuietHours) bool {
	for _, d := range settings.Weekdays {
		for h := range 24 {
			if a.Quiet(d, h) != b.Quiet(d, h) {
				return false
			}
		}
	}
	return true
}

// None is no quiet hours, in words.
const None = "none"

// Words is q on this clock: "22:00 to 06:00 every day", "all day, Sat–Sun",
// None, and only how many when they differ from day to day.
func (c Clock) Words(q settings.QuietHours) string {
	q = c.Flat(q)
	n := 0
	for _, hs := range q {
		n += len(hs)
	}
	if n == 0 {
		return None
	}
	f, ok := c.find(q)
	if !ok {
		if n == 1 {
			return "1 hour a week"
		}
		return fmt.Sprintf("%d hours a week", n)
	}
	if f.to == 0 {
		f.to = dayMinutes // the end of the day, not its start
	}
	hours, every := clockText(f.from)+" to "+clockText(f.to), " every day"
	if f.Start == f.End {
		hours, every = "all day", ", every day"
	}
	if len(f.Days) == len(settings.Weekdays) {
		return hours + every
	}
	return hours + ", " + runs(f.Days)
}

// clockText is a minute of the day as a clock shows it.
func clockText(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

var labels = map[string]string{"mon": "Mon", "tue": "Tue", "wed": "Wed", "thu": "Thu", "fri": "Fri", "sat": "Sat", "sun": "Sun"}

// DayLabel is a weekday in words: "Mon".
func DayLabel(day string) string { return labels[day] }

// run is the days from the ith to the jth of the week: "Mon", "Mon–Fri".
func run(i, j int) string {
	if i == j {
		return labels[settings.Weekdays[i]]
	}
	return labels[settings.Weekdays[i]] + "–" + labels[settings.Weekdays[j]]
}

// runs is days in words, following ones as one run: "Mon, Wed, Sat–Sun".
func runs(days []string) string {
	last := len(settings.Weekdays) - 1
	var out []string
	for i := 0; i <= last; i++ {
		if !slices.Contains(days, settings.Weekdays[i]) {
			continue
		}
		j := i
		for j < last && slices.Contains(days, settings.Weekdays[j+1]) {
			j++
		}
		out = append(out, run(i, j))
		i = j
	}
	return strings.Join(out, ", ")
}

// Bar is a stretch of the day (hours, From to To) on some days, for a
// picture. Label names the days on the first bar of them.
type Bar struct {
	Label    string
	From, To float64
	Text     string
}

// Work is the hours q leaves for new starts on this clock: a bar for each
// stretch, on each group of following days with the same hours.
func (c Clock) Work(q settings.QuietHours) []Bar {
	q = c.Flat(q)
	last := len(settings.Weekdays) - 1
	var out []Bar
	for i := 0; i <= last; i++ {
		first, spans := i, c.free(q, i)
		for i < last && slices.Equal(c.free(q, i+1), spans) {
			i++
		}
		label := run(first, i)
		if first == 0 && i == last {
			label = "Every day"
		}
		if len(spans) == 0 {
			out = append(out, Bar{Label: label, Text: "no new starts"})
		}
		for _, s := range spans {
			text := clockText(s[0]) + " to " + clockText(s[1])
			if s == [2]int{0, dayMinutes} {
				text = "any hour"
			}
			out = append(out, Bar{Label: label, From: float64(s[0]) / 60, To: float64(s[1]) / 60, Text: text})
			label = "" // the days are named once
		}
	}
	return out
}

// free is the time q leaves on the ith day of the week on this clock, as
// stretches [from, to) in minutes after midnight.
func (c Clock) free(q settings.QuietHours, i int) [][2]int {
	var out [][2]int
	for m := 0; m < dayMinutes; m += step {
		if c.quietAt(q, i*dayMinutes+m) {
			continue
		}
		if n := len(out); n > 0 && out[n-1][1] == m {
			out[n-1][1] += step
			continue
		}
		out = append(out, [2]int{m, m + step})
	}
	return out
}
