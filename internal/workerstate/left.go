package workerstate

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// StartParam carries the command that starts the worker again on its
// computer (#1798): its program's own path, so it works without the PATH,
// and --setup <name> where the computer has more than one setup (#1899).
const StartParam = "start"

// startMax is the longest start command kept, in bytes.
const startMax = 300

// okStart is a start command as the pages show it: a plain path (from the
// home folder, ~/..., or from /), then "work", then maybe --setup and a
// setup's name. Nothing a shell reads as syntax, so it can be copied as
// it is.
var okStart = regexp.MustCompile(`^(~|/)[A-Za-z0-9._/+-]* work( --setup [a-z0-9]+(-[a-z0-9]+)*)?$`)

// DefaultStart is the command that starts a worker the install line put
// in its usual place, for a worker that didn't say its own.
const DefaultStart = "~/.local/bin/mergepace work"

// Start is a wait's ?start= value as the pages show it; DefaultStart when
// it isn't given or isn't a plain command (outside text: never shown as
// it came).
func Start(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > startMax || !okStart.MatchString(v) || strings.Contains(v, "..") {
		return DefaultStart
	}
	return v
}

// Limits of what Stops remembers.
const (
	// leftMax bounds the computers remembered. One that left is shown for
	// LeftListed.
	leftMax = 1000
)

// Stopped is a worker that stopped waiting, as the Agents page shows it.
type Stopped struct {
	// Key is its access key's ID; Repos the repositories it served, lower
	// case; Role its role; Name its agent and computer (Agent.Name); Start
	// the command that starts it again.
	Key        string
	Repos      []string
	Role, Name string
	Start      string
	At         time.Time
}

// Stops remembers the workers that stopped waiting, so the Agents page can
// say how to start one again after its window closed. A worker missing
// from the waits may also be busy (every slot working) or waiting on
// another server copy, so this says only that it waited, never that it
// stopped. Bounded (leftMax),
// each kept LeftListed. Display only: after a restart it starts empty, and a
// worker that still runs is back on the page with its next wait. Not safe
// for use by several goroutines: its owner's lock guards it.
type Stops struct {
	gone map[string]Stopped
	// saved: when each key's computer was last saved for every copy
	// (SaveDue). Bounded by leftMax.
	saved map[string]time.Time
}

// SaveDue says whether key's computer is to be saved at now, at most once
// every SaveEvery (#1860), and notes it saved if so.
func (l *Stops) SaveDue(key string, now time.Time) bool {
	if l.saved == nil {
		l.saved = map[string]time.Time{}
	}
	if t, ok := l.saved[key]; ok && now.Sub(t) < SaveEvery && !t.After(now) {
		return false
	}
	if _, ok := l.saved[key]; !ok && len(l.saved) >= leftMax {
		// Full: those saved long enough ago go, then any, as the
		// worst is one save more.
		for k, t := range l.saved {
			if now.Sub(t) >= SaveEvery {
				delete(l.saved, k)
			}
		}
		for k := range l.saved {
			if len(l.saved) < leftMax {
				break
			}
			delete(l.saved, k)
		}
	}
	l.saved[key] = now
	return true
}

// Unsaved forgets that key's computer was saved (its save failed), so its
// next wait saves it.
func (l *Stops) Unsaved(key string) { delete(l.saved, key) }

// Note remembers g, a worker whose wait ended at g.At.
func (l *Stops) Note(g Stopped) {
	if l.gone == nil {
		l.gone = map[string]Stopped{}
	}
	if _, ok := l.gone[g.Key]; !ok && len(l.gone) >= leftMax {
		oldest := ""
		for k, v := range l.gone {
			if oldest == "" || v.At.Before(l.gone[oldest].At) {
				oldest = k
			}
		}
		delete(l.gone, oldest)
	}
	l.gone[g.Key] = g
}

// In is the workers of repo (lower case) not waiting at now (waiting says
// which keys wait now) whose last wait ended less than LeftListed ago,
// newest first.
func (l *Stops) In(repo string, now time.Time, waiting func(key string) bool) []Stopped {
	var out []Stopped
	for k, g := range l.gone {
		away := now.Sub(g.At)
		if away >= LeftListed {
			delete(l.gone, k)
			continue
		}
		if waiting(k) {
			continue
		}
		for _, r := range g.Repos {
			if r == repo {
				out = append(out, g)
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b Stopped) int { return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Key, b.Key)) })
	return out
}
