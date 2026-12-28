package stats

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// Keys of the lines on runs that stopped before they handed their work in
// (docs/design/resume/README.md, section 7; #1475).
const (
	MoreInterrupted = "interrupted"
	MoreCreditsBack = "credits_back"
)

// Interrupted is what stopped runs cost in a period.
type Interrupted struct {
	// Tasks is the tasks whose run stopped before it handed its work in;
	// Continued those an agent took again after their last stop.
	Tasks, Continued int
	// Lost is the work lost: from each run's last save to its last call.
	Lost time.Duration
	// Back is, for each time an account's credits came back, how long after
	// the reset its first run called in.
	Back []time.Duration
}

// InterruptedOf counts evs for [from, to): run_interrupted, the claims taken
// after them, and credits_back. A claim after the period still counts as one
// that continued a task stopped in it.
func InterruptedOf(evs []events.Event, from, to time.Time) Interrupted {
	var n Interrupted
	stopped := map[string]time.Time{}
	for _, e := range evs {
		minutes, err := strconv.Atoi(strings.TrimSpace(e.Detail))
		known := err == nil && minutes >= 0
		switch {
		case !inPeriod(e.At, from, to):
		case e.Kind == events.RunInterrupted && e.Task != "":
			task := strings.ToLower(e.Task)
			if e.At.After(stopped[task]) {
				stopped[task] = e.At
			}
			if known {
				n.Lost += time.Duration(minutes) * time.Minute
			}
		case e.Kind == events.CreditsBack && known:
			n.Back = append(n.Back, time.Duration(minutes)*time.Minute)
		}
	}
	n.Tasks = len(stopped)
	for _, e := range evs {
		task := strings.ToLower(e.Task)
		if at, ok := stopped[task]; ok && e.Kind == events.ClaimGranted && e.At.After(at) {
			n.Continued++
			delete(stopped, task)
		}
	}
	return n
}

// InterruptedLines are the Report's lines for InterruptedOf. A line with
// nothing to say is left out, never shown as 0.
func InterruptedLines(evs []events.Event, from, to time.Time) []MoreLine {
	n := InterruptedOf(evs, from, to)
	var out []MoreLine
	if n.Tasks > 0 {
		out = append(out, MoreLine{Key: MoreInterrupted, Label: "Tasks interrupted", Value: strconv.Itoa(n.Tasks),
			Of: fmt.Sprintf("%d continued · %s of work lost", n.Continued, lostText(n.Lost)),
			Why: "Tasks whose agent stopped before it handed its work in: out of credits, out of time or a crash. Continued means that an agent took the task again. " +
				"The work lost is the time from the agent's last save to its last call to Mergepace."})
	}
	if len(n.Back) > 0 {
		of := "after 1 reset"
		if len(n.Back) > 1 {
			of = fmt.Sprintf("the middle of %d resets", len(n.Back))
		}
		out = append(out, MoreLine{Key: MoreCreditsBack, Label: "Back at work after a limit reset", Value: lostText(durMedian(n.Back)), Of: of,
			Why: "How long after an account's usage limit reset its first agent called Mergepace again. It counts only stops that said when the limit resets."})
	}
	return out
}

// lostText is d in words, with "under 1 min" for less than a minute.
func lostText(d time.Duration) string {
	if d < time.Minute {
		return "under 1 min"
	}
	return Duration(d)
}
