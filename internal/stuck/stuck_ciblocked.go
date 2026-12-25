package stuck

import (
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// CIBlocked: jobs that ask for one kind of runner (by their labels) have
// waited CIBlockedAfter or more and none of that kind has started, while
// other kinds run: the machine for that kind is probably off, or no machine
// has the label. It is built from the saved job times only, and only reports:
// nothing is held.
const CIBlocked = "ci_blocked"

// CIBlockedAfter is how long a kind's jobs must have waited.
const CIBlockedAfter = 30 * time.Minute

// RunnerBlock is one kind of runner nothing serves (pace.Blocked): its
// labels, how many jobs wait for it, and since when.
type RunnerBlock struct {
	Labels []string
	Jobs   int
	Since  time.Time
}

// ciBlockedFix is the one next action.
const ciBlockedFix = "Start a machine that has those labels, or change the job's label (runs-on) to one of a machine that is running."

// ciBlockedItems makes one item for each of f.Blocked that has waited
// CIBlockedAfter, the longest first as given. A kind without labels is left
// out: it can't be named.
func ciBlockedItems(f Facts) []Item {
	var out []Item
	for _, b := range f.Blocked {
		if len(b.Labels) == 0 || b.Jobs < 1 || b.Since.IsZero() || f.Now.Sub(b.Since) < CIBlockedAfter {
			continue
		}
		if len(out) == MaxItems {
			break
		}
		labels := strings.Join(b.Labels, ", ")
		out = append(out, Item{Kind: CIBlocked, Ref: "Runners: " + labels, Since: b.Since, Fix: ciBlockedFix,
			Why: fmt.Sprintf("%d %s that ask for a machine labelled %q have waited %s and none has started, while other jobs run.",
				b.Jobs, wording.Plural(b.Jobs, "job", "jobs"), labels, Duration(f.Now.Sub(b.Since)))})
	}
	return out
}
