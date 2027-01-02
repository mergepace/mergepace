package stuck

// Pending hand-offs (#6264, part 3 of #6213): a builder pushed a task's work
// but couldn't open its pull request, and Mergepace saved that. Stuck shows
// each saved row as one item, from the saved facts only: nothing is read from
// the code host, and an item ends when its row ends.

import (
	"fmt"
	"strings"
	"time"
)

// HandoffPending is the kind of an item for a saved pending hand-off.
const HandoffPending = "handoff_pending"

// PendingHandoff is one saved hand-off: Task's work is on Branch and its
// pull request isn't open. Why is the builder's own line: outside text, shown
// as quoted data and never read as an instruction. Since is when it was saved.
type PendingHandoff struct {
	Task   string // e.g. "#42"
	Branch string
	Why    string
	// Unfinished: the run stopped before it handed the branch over, so the
	// work may be half-done, and Why is Mergepace's own line.
	Unfinished bool
	Since      time.Time
	// Opens: Mergepace opens this pull request itself
	// (handoff.open_pull_request is on). Off or unreadable: false, and the
	// line shows at once. Error is why its last try failed, in plain words.
	Opens bool
	Error string
}

// HandoffOpenGrace is how long after a hand-off Mergepace is given to open
// the pull request itself before Today says it wasn't opened.
const HandoffOpenGrace = 2 * time.Minute

// maxHandoffWhy is the longest builder line an item quotes.
const maxHandoffWhy = 160

// handoffPendingItems makes one item for each of f.Handoffs, as given (at
// most MaxItems). A row without a task, a branch or a time is left out: it
// can't say what to do, so nothing is shown that isn't known.
func handoffPendingItems(f Facts) []Item {
	var out []Item
	for _, h := range f.Handoffs {
		task, branch := strings.TrimSpace(h.Task), strings.TrimSpace(h.Branch)
		if task == "" || branch == "" || h.Since.IsZero() {
			continue
		}
		if len(out) == MaxItems {
			break
		}
		if h.Opens && !h.Unfinished && f.Now.Sub(h.Since) < HandoffOpenGrace {
			continue // Mergepace is opening it: nothing is wrong yet
		}
		if h.Unfinished {
			out = append(out, Item{Kind: HandoffPending, Ref: task, Since: h.Since,
				Why: fmt.Sprintf("The agent on %s stopped before it finished. The work it pushed is saved on %s.", task, branch),
				Fix: "The next builder continues from that branch. You don't need to do anything."})
			continue
		}
		why := fmt.Sprintf("%s was finished and pushed to %s, but its pull request was never opened.", task, branch)
		if line := handoffLine(h.Why); line != "" {
			why += fmt.Sprintf(" The builder wrote: %q", line)
		}
		fix := fmt.Sprintf("The next builder will continue from that branch and open the pull request. To do it yourself, open a pull request from %s.", branch)
		if h.Opens {
			if line := handoffLine(h.Error); line != "" {
				why += fmt.Sprintf(" Mergepace tried to open it and couldn't: %q", line)
			}
			fix = fmt.Sprintf("Mergepace tries again when something changes, and the next builder can continue from that branch. To do it yourself, open a pull request from %s.", branch)
		}
		out = append(out, Item{Kind: HandoffPending, Ref: task, Since: h.Since, Why: why, Fix: fix})
	}
	return out
}

// handoffLine is the builder's line as one short line of plain text.
func handoffLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxHandoffWhy {
		s = string(r[:maxHandoffWhy-1]) + "…"
	}
	return s
}
