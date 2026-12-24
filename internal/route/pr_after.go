package route

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// branchTask reads the task number out of a branch Mergepace names
// ("fix/604-a-short-title").
var branchTask = regexp.MustCompile(`^[A-Za-z0-9_-]+/([0-9]{1,9})-`)

// OwnTasks is the task numbers a pull request is the work of, so it never
// waits for them: the ones its description closes or is part of, and the one
// its branch names. Nothing is read.
func OwnTasks(branch string, closes, partOf []int) []int {
	out := append(slices.Clone(closes), partOf...)
	if m := branchTask.FindStringSubmatch(branch); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// PullAfterWaits says which pull requests wait for another task, from the
// "After: #N" lines of their descriptions (ParseAfter, the same reading as
// for an issue): it returns, by pull request number, the refs still open
// ("#129", "#129, #131 (can't read it)"). A pull request whose refs are all
// closed is left out, so its starts resume on the next run with no person
// needed. A pull request never waits for itself. It uses the same saved and
// remembered prerequisite states as tasks (stateLookup, ClosedStore), reads
// at most maxStateReads open or unknown ones, and counts what it can't read
// as waiting (fail closed). It may read the git host, so callers hold no
// lock. after is each pull request's After lines, by number. own is each
// pull request's own tasks (OwnTasks): it never waits for those, since they
// close only when it merges.
func (r *Router) PullAfterWaits(ctx context.Context, repo string, after map[int]string, own map[int][]int) map[int]string {
	var out map[int]string
	look := &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}
	for _, pr := range slices.Sorted(maps.Keys(after)) {
		text := after[pr]
		var waits []string
		for _, ref := range ParseAfter(text) {
			n := issueNumber(ref)
			if n <= 0 || n == pr || slices.Contains(own[pr], n) {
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
