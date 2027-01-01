package usage

import (
	"bytes"
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Collector reads an agent's output as it is written and turns what it
// has read into a usage report. One file per agent output format
// (parse_*.go); nothing else in this package knows a vendor.
type Collector interface {
	// Write is the agent's standard output, in any pieces.
	Write(p []byte) (int, error)
	// Report is the totals read so far; ok is false while nothing is
	// known (never a report of zeros, but for a run its provider refused
	// for credits before any step ended: refusedTokens). With such a
	// refusal, End is plan_limit (withCreditStop). final says the output ended, so an
	// unfinished last line is read too; before that it waits for the rest.
	Report(final bool) (r Report, ok bool)
}

// lines feeds a line-oriented format to each, one complete line at a time,
// and keeps the unfinished end. Lines over maxLine are skipped.
type lines struct {
	mu   sync.Mutex
	buf  []byte
	each func(line []byte)
}

const maxLine = 1 << 20

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			if len(l.buf) > maxLine {
				l.buf = l.buf[:0] // too long to be ours
			}
			return len(p), nil
		}
		if line := bytes.TrimSpace(l.buf[:i]); len(line) > 0 {
			l.each(line)
		}
		l.buf = l.buf[i+1:]
	}
}

// flush feeds the unfinished end as a line (the output ended without a
// newline).
func (l *lines) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if line := bytes.TrimSpace(l.buf); len(line) > 0 {
		l.each(line)
	}
	l.buf = nil
}

func ptr(n int64) *int64 { return &n }

func nonNeg(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}

func validModel(m string) bool { return modelRe.MatchString(m) }

// A run its provider refused for credits (docs/design/resume/README.md,
// section 5; #1624): the account ran out of credits or of its allowance
// for the day, the week or the plan's window, so starting the agent again
// before the reset can't work. An ordinary "slow down" (a rate limit the
// agent waits out and tries again) is not one.
//
// Each reader knows its agent's own words for it, as fixed phrases
// (creditPhrase); nothing else of the provider's text is kept: the report
// holds only End plan_limit, the provider's fixed name and, when the words
// say it, the reset time. So no key or other text of the provider's answer
// ever reaches Mergepace.

// creditPhrase is one way an agent says its provider refused for credits:
// text, in lower case, found anywhere in the refusal, and the provider
// whose account refused ("" when the words don't say; ValidProvider
// otherwise).
type creditPhrase struct{ text, provider string }

// creditStop is what a reader saw of a refusal for credits.
type creditStop struct {
	provider string
	resets   time.Time // zero: not said
}

// then is the stop kept once next (nil: none) is seen after s (nil: none):
// next, with the reset time and provider s said when next says none, so a
// later shorter line of the same refusal loses nothing.
func (s *creditStop) then(next *creditStop) *creditStop {
	if next == nil || s == nil {
		return cmp.Or(next, s)
	}
	n := *next
	if n.resets.IsZero() {
		n.resets = s.resets
	}
	if n.provider == "" {
		n.provider = s.provider
	}
	return &n
}

// findCreditStop is the stop msg says, by the first of phrases it holds,
// with the reset time its words give (resetsIn), or ok false when it says
// none. at is when the words were read; loc the zone of a reset time the
// words give without one (the agent's machine's: the worker runs there).
func findCreditStop(msg string, phrases []creditPhrase, at time.Time, loc *time.Location) (creditStop, bool) {
	if len(msg) > maxLine {
		msg = msg[:maxLine]
	}
	low := strings.ToLower(msg)
	for _, p := range phrases {
		if strings.Contains(low, p.text) {
			s := creditStop{provider: p.provider, resets: resetsIn(low, at, loc)}
			if !ValidProvider(s.provider) {
				s.provider = ""
			}
			return s, true
		}
	}
	return creditStop{}, false
}

var (
	// "…|1767225600": the Unix time the limit resets, after a bar.
	resetUnixRe = regexp.MustCompile(`\|(\d{10})\b`)
	// "try again in 2 days 3 hours 5 minutes".
	resetInRe   = regexp.MustCompile(`try again in ((?:\d{1,4}\s*(?:days?|hours?|minutes?|mins?|seconds?|secs?)[\s,]*(?:and\s+)?)+)`)
	resetPartRe = regexp.MustCompile(`(\d{1,4})\s*(day|hour|min|sec)`)
	// "try again at jul 7th, 2026 12:35 am" (lower case by then).
	resetAtRe = regexp.MustCompile(`try again at ([a-z]{3})[a-z]* (\d{1,2})(?:st|nd|rd|th)?,? (\d{4}),? (\d{1,2}):(\d{2}) ?(am|pm)`)
)

var months = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

// resetsIn is the reset time low (lower case) gives, after at: a Unix time
// after a bar, "try again in <days, hours, minutes>" or "try again at
// <month> <day>, <year> <h:mm> <am|pm>" in loc. Zero when it gives none, or
// one that isn't after at.
func resetsIn(low string, at time.Time, loc *time.Location) time.Time {
	var t time.Time
	if m := resetUnixRe.FindStringSubmatch(low); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		t = time.Unix(n, 0)
	} else if m := resetInRe.FindStringSubmatch(low); m != nil {
		var d time.Duration
		for _, p := range resetPartRe.FindAllStringSubmatch(m[1], -1) {
			n, _ := strconv.Atoi(p[1])
			unit := map[string]time.Duration{"day": 24 * time.Hour, "hour": time.Hour, "min": time.Minute, "sec": time.Second}[p[2]]
			d += time.Duration(n) * unit
		}
		t = at.Add(d)
	} else if m := resetAtRe.FindStringSubmatch(low); m != nil {
		mon := slices.Index(months, m[1])
		day, _ := strconv.Atoi(m[2])
		year, _ := strconv.Atoi(m[3])
		hour, _ := strconv.Atoi(m[4])
		mins, _ := strconv.Atoi(m[5])
		if mon >= 0 && day >= 1 && day <= 31 && hour >= 1 && hour <= 12 && mins < 60 {
			hour %= 12
			if m[6] == "pm" {
				hour += 12
			}
			t = time.Date(year, time.Month(mon+1), day, hour, mins, 0, 0, loc)
		}
	}
	if !t.After(at) {
		return time.Time{}
	}
	return t.UTC()
}

// withCreditStop is r with the run's end set to plan_limit when s was seen
// (and with its provider and reset time): the stop for credits wins over
// "error", which is how the agent ended.
func withCreditStop(r Report, s *creditStop) Report {
	if s == nil {
		return r
	}
	r.End, r.Provider = EndPlanLimit, s.provider
	if !s.resets.IsZero() {
		r.ResetsAt = s.resets.Format(time.RFC3339)
	}
	return r
}

// refusedTokens are the counts of a run its provider refused before any
// step ended: it used none, and saying so is what lets the report, and the
// stop it carries, be sent (a report needs a count).
func refusedTokens() Tokens { return Tokens{Read: ptr(0), Written: ptr(0)} }

// readClock is a reader's time and zone for reset times: the machine's unless a
// test sets them.
type readClock struct {
	now func() time.Time
	loc *time.Location
}

func (c readClock) at() (time.Time, *time.Location) {
	now, loc := time.Now, time.Local
	if c.now != nil {
		now = c.now
	}
	if c.loc != nil {
		loc = c.loc
	}
	return now(), loc
}
