package mergequeue

import (
	"fmt"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// StuckAfter is the least time a train tests before it counts as stuck
// (StuckTesting); with trains that landed lately, twice the time they
// usually took counts when that is longer.
const StuckAfter = 30 * time.Minute

// StuckTesting says whether train r, testing since r.Started, has tested for
// much longer than its tests take at now (StuckAfter, or twice typical: how
// long the trains that landed lately ran, 0 when not known), and if so, why
// in plain words and what happens next (fix): Mergepace reads its tests
// again by itself, pull requests stop waiting for it SoloWait after it
// started (HoldsSolo), and it ends by itself at endsAt (when nothing was
// heard of it for long enough). A split's part counts from its own start.
func (r Running) StuckTesting(typical time.Duration, endsAt, now time.Time) (why, fix string, stuck bool) {
	took := now.Sub(r.Started)
	if r.Started.IsZero() || took < max(StuckAfter, 2*typical) {
		return "", "", false
	}
	refs := make([]string, 0, len(r.Pulls))
	for _, p := range r.Pulls {
		refs = append(refs, "#"+strconv.Itoa(p.Number))
	}
	why = fmt.Sprintf("%s %s been tested together for %s", wording.AndList(refs), wording.Plural(len(refs), "has", "have"), wording.Duration(took))
	if typical > 0 {
		why += fmt.Sprintf(", much longer than their tests usually take (%s)", wording.Duration(typical))
	}
	why += ": Mergepace may have missed that their tests finished."
	fix = "Nothing to do: Mergepace reads their tests again by itself, then merges them or ends the group."
	if until, holds := r.HoldsSolo(now); holds {
		fix += " Pull requests ready to merge stop waiting for it at " + wording.ResetAt(until, now) + "."
	} else {
		fix += " Pull requests ready to merge no longer wait for it."
	}
	if !endsAt.IsZero() {
		fix += " It ends by itself at " + wording.ResetAt(endsAt, now) + "."
	}
	if r.Branch != "" {
		fix += " If it stays, look at the tests on " + r.Branch + "."
	}
	return why, fix, true
}
