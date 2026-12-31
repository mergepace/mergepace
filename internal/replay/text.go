package replay

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// FormatHours says a length of time given in hours the way people read it:
// "10 min" under an hour, "1 h 20 min" or "2 h" from an hour, and "under
// 1 min" for a few seconds. It rounds to the minute.
func FormatHours(h float64) string {
	if math.IsNaN(h) || h <= 0 {
		return "0 min"
	}
	m := int(math.Round(h * 60))
	switch {
	case m == 0:
		return "under 1 min"
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m%60 == 0:
		return fmt.Sprintf("%d h", m/60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// FormatMinutes is FormatHours for a length given in minutes.
func FormatMinutes(m float64) string { return FormatHours(m / 60) }

// WriteText prints a report for people reading a terminal.
func WriteText(w io.Writer, r Report) {
	p := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }
	p("Mergepace replay: %s, %s to %s", r.Repo, r.From.Format("Mon 2 Jan, 15:04"), r.To.Format("Mon 2 Jan, 15:04 MST"))
	p("")
	p("Pull requests")
	p("  %d opened, %d merged, %d closed without merging, %d still open", r.PullsOpened, r.PullsMerged, r.PullsClosed, r.PullsOpen)
	if r.AgentPulls > 0 {
		p("  %d look like agent pull requests", r.AgentPulls)
	}
	p("  up to %d open at once; %.1f merged per day", r.MaxOpenAtOnce, r.MergedPerDay)
	p("  time to merge: half within %s, 1 in 10 over %s", FormatHours(r.MergeHoursMedian), FormatHours(r.MergeHoursP90))
	if r.PullsWithGenerated > 0 {
		p("  %d touched generated files", r.PullsWithGenerated)
	}
	if len(r.HotFiles) > 0 {
		p("")
		p("Files many open pull requests touched at once")
		for _, h := range r.HotFiles {
			tag := ""
			if h.Generated {
				tag = " (generated)"
			}
			p("  %-50s %3d PRs, overlapped %.1f on average, up to %d%s", trim(h.Path, 50), h.Pulls, h.AvgOverlap, h.MaxOverlap, tag)
		}
	}
	p("")
	p("CI")
	p("  %d runs: %d cancelled, %d failed", r.Runs, r.RunsCancelled, r.RunsFailed)
	p("  %s", CancelledLine(r))
	p("  run time: half within %s, 1 in 10 over %s", FormatMinutes(r.RunMinutesMedian), FormatMinutes(r.RunMinutesP90))
	if r.MainRuns > 0 {
		p("  %d runs on %s, %d cancelled by the next merge", r.MainRuns, r.DefaultBranch, r.MainRunsCancelled)
	}
	p("")
	// The Report page's measure first, in its words; then all the time
	// main was red, merge or not.
	if r.FailingHours > 0 {
		p("%s's tests failed: %s", r.DefaultBranch, stats.Duration(time.Duration(r.FailingHours*float64(time.Hour))))
		p("  %s", stats.MainTotalsHint)
	} else {
		p("No merge broke the tests on %s.", r.DefaultBranch)
	}
	p("All the time %s was red, any workflow: %s", r.DefaultBranch, FormatHours(r.RedMainHours))
	for _, win := range r.RedMain {
		state := ""
		if win.Ongoing {
			state = " (still red)"
		}
		p("  %s: %s to %s, %s%s", win.Workflow, win.From.Format("Mon 2 Jan, 15:04"), win.To.Format("Mon 2 Jan, 15:04"), FormatHours(win.Hours()), state)
	}
	// The terminal can't tell whether a server starts the agents.
	shown := r.Shown(false)
	for _, group := range []struct {
		heading string
		done    bool
	}{{"Already on", true}, {"You can change", false}} {
		n := 0
		for _, s := range shown {
			if (s.Kind == KindDone) != group.done {
				continue
			}
			if n == 0 {
				p("")
				p("%s", group.heading)
			}
			n++
			p("  %d. %s", n, s.Title)
			p("     %s", s.Evidence)
		}
	}
}

// CancelledLine says how many CI runs were cancelled before they finished,
// and the runner time they had used: "8 of 101 CI runs were cancelled
// before they finished, after using up to 40 min of runner time".
func CancelledLine(r Report) string {
	s := fmt.Sprintf("%d of %d CI runs were cancelled before they finished", r.RunsCancelled, r.Runs)
	if r.RunsCancelled > 0 && r.CancelledMinutes > 0 {
		s += ", after using up to " + FormatMinutes(r.CancelledMinutes) + " of runner time"
	}
	return s
}

// trim keeps the last n-1 characters (not bytes) of s, with a leading "…".
func trim(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-(n-1):])
}

// Short is a one-line summary, for digests and logs.
func Short(r Report) string {
	parts := []string{
		fmt.Sprintf("%d PRs merged", r.PullsMerged),
		fmt.Sprintf("%s red %s", FormatHours(r.RedMainHours), r.DefaultBranch),
		fmt.Sprintf("%d of %d CI runs cancelled", r.RunsCancelled, r.Runs),
	}
	if len(r.HotFiles) > 0 {
		parts = append(parts, "hottest file "+r.HotFiles[0].Path)
	}
	return strings.Join(parts, " · ")
}
