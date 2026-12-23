package wording

import (
	"strconv"
	"time"
)

// Duration says how long d is, as the messages design writes it
// (docs/design/messages, "Numbers, times and names"): "45 min", "1 h",
// "3 h 20 min", "4 days". It rounds down to the minute and never shows
// decimals. Every page, message and report uses this one format.
func Duration(d time.Duration) string {
	d = max(d, 0)
	if days := int(d / (24 * time.Hour)); days >= 2 {
		return strconv.Itoa(days) + " days"
	}
	mins := int(d / time.Minute)
	if mins < 60 {
		return strconv.Itoa(mins) + " min"
	}
	h, m := mins/60, mins%60
	if m == 0 {
		return strconv.Itoa(h) + " h"
	}
	return strconv.Itoa(h) + " h " + strconv.Itoa(m) + " min"
}

// Ago says how long before now t was: "4 min ago", "2 days ago". A time
// less than a minute back is "under 1 min ago", never "just now".
func Ago(now, t time.Time) string {
	if now.Sub(t) < time.Minute {
		return "under 1 min ago"
	}
	return Duration(now.Sub(t)) + " ago"
}

// Time is a time as the design writes it outside the app: "15:04 UTC" on
// the day of now, else "Tue 22 Dec, 15:04 UTC".
func Time(now, t time.Time) string {
	now, t = now.UTC(), t.UTC()
	if sameDay(now, t) {
		return t.Format("15:04") + " UTC"
	}
	return t.Format("Mon 2 Jan, 15:04") + " UTC"
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}
