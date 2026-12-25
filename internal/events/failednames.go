package events

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The names saved about a failed CI run, so a task's history says which
// test failed (#26): "Tests failed: TestX and 2 more". They are outside
// text (a job's name from a webhook delivery, a test's name from a log
// Mergepace already read), kept cut to a safe length and shown as text
// only, never acted on.
const (
	// FailedNamesKept is the most names saved for one failed run.
	FailedNamesKept = 3
	// FailedNameMax is the most bytes of one saved name.
	FailedNameMax = 100
)

// FailedJob is one CI job that failed, as its workflow_job delivery said:
// its ID (the same as its check run's, which the failed tests read for it
// are kept by), its run and attempt, its commit and its name.
type FailedJob struct {
	ID      int64
	RunID   int64
	Attempt int
	SHA     string
	Name    string
}

// FailedRun is what was saved about one failed CI run of a pull request:
// the run's name and when it failed (its ci_failed event's Detail and
// time), and up to FailedNamesKept names with how many failed in all.
// Jobs is true when the names are the failed jobs' (no test names were
// read for them).
type FailedRun struct {
	PR    int
	Run   string
	SHA   string
	At    time.Time
	Names []string
	Count int
	Jobs  bool
}

// failedRunNear is how far a ci_failed event and the saved run it is about
// may be apart: both are made while one delivery is handled.
const failedRunNear = 10 * time.Minute

// FailedRunOf is the saved run a ci_failed event e is about: the one of
// its pull request and run name saved nearest to it, within minutes.
// False when none is (a failure from before names were saved, or one whose
// deliveries didn't come): it then reads as before.
func FailedRunOf(e Event, runs []FailedRun) (FailedRun, bool) {
	var best FailedRun
	found := false
	var bestOff time.Duration
	for _, r := range runs {
		if r.PR != e.PR || r.Run != e.Detail || len(r.Names) == 0 {
			continue
		}
		off := r.At.Sub(e.At)
		if off < 0 {
			off = -off
		}
		if off > failedRunNear {
			continue
		}
		if !found || off < bestOff {
			best, bestOff, found = r, off, true
		}
	}
	return best, found
}

// FailedName is name as it is saved and shown: control and invisible
// characters dropped, spaces run together, cut to FailedNameMax bytes on a
// character's edge. "" when nothing is left.
func FailedName(name string) string {
	var b strings.Builder
	space := false
	for _, r := range name {
		switch {
		case r == utf8.RuneError:
			continue
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		}
		add := utf8.RuneLen(r)
		if space {
			add++
		}
		if b.Len()+add > FailedNameMax {
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// FailedNames is names as they are saved: each through FailedName, empty
// ones and repeats dropped, at most FailedNamesKept; count is how many
// names were left before the cut.
func FailedNames(names []string) (kept []string, count int) {
	seen := map[string]bool{}
	for _, n := range names {
		n = FailedName(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		count++
		if len(kept) < FailedNamesKept {
			kept = append(kept, n)
		}
	}
	return kept, count
}

// FailedConclusion reports whether a finished CI run's or job's
// conclusion is a failure, as a ci_failed event counts one: anything but
// a pass (success), a stop without a verdict (cancelled, stale,
// action_required) or no verdict on the change (skipped, neutral, none).
func FailedConclusion(conclusion string) bool {
	switch conclusion {
	case "success", "cancelled", "stale", "action_required", "skipped", "neutral", "":
		return false
	}
	return true
}
