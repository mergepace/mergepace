// Package faults holds the rules that decide when an error is worth a task
// (docs/design/errors/README.md, "What becomes a task"). It is pure: no
// store, no page, no vendor name. The server's own errors
// (internal/problems) use it, and so does any tool that sends errors.
//
// The rules:
//   - a crash or a fatal error is worth a task at once;
//   - any other error, the Often-th time within Window;
//   - Together or more kinds within Gather make one task for all;
//   - at most MaxNewADay new tasks a day.
package faults

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// Window is how far back a kind's sightings count.
	Window = time.Hour
	// Often is how many sightings in Window make an ordinary error worth a
	// task.
	Often = 3
	// Together is how many kinds at once make one task instead of one each:
	// they likely share a cause.
	Together = 5
	// Gather is how long after the first kind the others are waited for.
	Gather = time.Minute
	// MaxNewADay bounds the new tasks opened in one day (UTC).
	MaxNewADay = 10
)

// Sightings are the times one kind was seen within Window. The zero value
// is ready. It keeps the newest Often at most, so it stays small.
type Sightings struct {
	times []time.Time
}

// Add records a sighting at now. When the last one is Window old or more,
// the count starts again, and Add says so with fresh true.
func (s *Sightings) Add(now time.Time) (fresh bool) {
	if s.Stale(now) && len(s.times) > 0 {
		s.times, fresh = nil, true
	}
	s.times = append(s.times, now)
	if len(s.times) > Often {
		s.times = s.times[1:]
	}
	return fresh
}

// Stale says whether nothing was seen within Window of now.
func (s *Sightings) Stale(now time.Time) bool {
	return len(s.times) == 0 || now.Sub(s.times[len(s.times)-1]) >= Window
}

// Due says whether the kind is worth a task now: a crash (or a fatal
// error) once seen, any other kind on the Often-th sighting within Window.
func (s *Sightings) Due(now time.Time, crash bool) bool {
	if s.Stale(now) {
		return false
	}
	return crash || len(s.times) == Often && now.Sub(s.times[0]) < Window
}

// Full is a Sightings that is due at once, for a kind put back after its
// task couldn't be written.
func Full(now time.Time) Sightings {
	s := Sightings{times: make([]time.Time, Often)}
	for i := range s.times {
		s.times[i] = now
	}
	return s
}

// OneForAll says whether kinds kinds seen together make one task for all.
func OneForAll(kinds int) bool { return kinds >= Together }

// DayKey names the i-th new task of the day of now (UTC), for a
// once-only key; i runs from 0 to MaxNewADay-1.
func DayKey(now time.Time, i int) (key string, ok bool) {
	if i < 0 || i >= MaxNewADay {
		return "", false
	}
	return "new:" + now.UTC().Format("2006-01-02") + ":" + strconv.Itoa(i), true
}

var lineNo = regexp.MustCompile(`:\d+`)

// Name names a kind from its type, file and function, or from the group
// the tool sends (group wins when set). Never its text and never a line
// number, so a new version keeps the name: ":12" in file is dropped.
func Name(typ, file, fn, group string) string {
	if group = strings.TrimSpace(group); group != "" {
		return "group:" + group
	}
	file = lineNo.ReplaceAllString(file, "")
	return strings.Join([]string{typ, file, fn}, "|")
}
