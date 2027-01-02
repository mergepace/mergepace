package workerstate

import (
	"regexp"
	"sort"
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
	// LeftAfter is how long a worker has not waited before it counts as
	// gone: between two waits a worker that runs is away for seconds.
	LeftAfter = 3 * time.Minute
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
// say how to start one again after its window closed. Bounded (leftMax),
// each kept LeftListed. Display only: after a restart it starts empty, and a
// worker that still runs is back on the page with its next wait. Not safe
// for use by several goroutines: its owner's lock guards it.
type Stops struct {
	gone map[string]Stopped
}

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

// In is the workers of repo (lower case) gone at now, newest first: not
// waiting (waiting says which keys wait now) for LeftAfter or longer, and
// for less than LeftListed.
func (l *Stops) In(repo string, now time.Time, waiting func(key string) bool) []Stopped {
	var out []Stopped
	for k, g := range l.gone {
		away := now.Sub(g.At)
		if away >= LeftListed {
			delete(l.gone, k)
			continue
		}
		if away < LeftAfter || waiting(k) {
			continue
		}
		for _, r := range g.Repos {
			if r == repo {
				out = append(out, g)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Key < out[j].Key
	})
	return out
}
