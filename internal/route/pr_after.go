package route

import (
	"context"
	"maps"
	"slices"
	"strings"
)

// PullAfterWaits says which pull requests wait for another task, from the
// "After: #N" lines of their descriptions (ParseAfter, the same reading as
// for an issue): it returns, by pull request number, the refs still open
// ("#129", "#129, #131 (can't read it)"). A pull request whose refs are all
// closed is left out, so its starts resume on the next run with no person
// needed. A pull request never waits for itself. It uses the same saved and
// remembered prerequisite states as tasks (stateLookup, ClosedStore), reads
// at most maxStateReads open or unknown ones, and counts what it can't read
// as waiting (fail closed). It may read the git host, so callers hold no
// lock. after is each pull request's After lines, by number.
func (r *Router) PullAfterWaits(ctx context.Context, repo string, after map[int]string) map[int]string {
	var out map[int]string
	look := &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}
	for _, pr := range slices.Sorted(maps.Keys(after)) {
		text := after[pr]
		var waits []string
		for _, ref := range ParseAfter(text) {
			n := issueNumber(ref)
			if n <= 0 || n == pr {
				continue
			}
			switch look.state(n) {
			case refClosed:
			case refOpen:
				waits = append(waits, ref)
			case refMissing:
				waits = append(waits, ref+missingNote)
			default:
				waits = append(waits, ref+" (can't read it)")
			}
		}
		if len(waits) > 0 {
			if out == nil {
				out = map[int]string{}
			}
			out[pr] = strings.Join(waits, ", ")
		}
	}
	return out
}
