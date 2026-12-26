package stuck

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// Tests that fail in one run mostly have one cause (a race fails every test
// that was running), so they are one item, as they are one issue on the
// code host (route.FlakyTogether).

const (
	// FlakyTogether (as route.FlakyTogether) is how many tests must have failed in the same run, and
	// in no other, to be one item.
	FlakyTogether = 3
	// flakyNamesMax is how many of a group's tests its item names.
	flakyNamesMax = 20
	// flakyGroupTitle starts the title of the one issue for a job's tests
	// that failed together (route.FlakyGroupTitle).
	flakyGroupTitle = "Flaky tests: "
)

// flakyUnit is a test, or a job whose code host named no tests, that failed
// and then passed on the same commit.
type flakyUnit struct {
	name, job string
	jobOnly   bool
	// first and last are its oldest and newest failure in FlakyWindow.
	first, last time.Time
	main, prs   int
	commits     map[string]bool
}

// flakyTogether takes out of units the tests that only ever failed in the
// same job on the same commit, FlakyTogether or more of them: one group
// each, in units' order. rest is the others, in the same order.
func flakyTogether(units []*flakyUnit) (groups [][]*flakyUnit, rest []*flakyUnit) {
	key := func(u *flakyUnit) string {
		if u.jobOnly || len(u.commits) != 1 {
			return ""
		}
		for c := range u.commits {
			return u.job + "\x00" + c
		}
		return ""
	}
	by := map[string][]*flakyUnit{}
	var order []string
	for _, u := range units {
		if k := key(u); k != "" {
			if by[k] == nil {
				order = append(order, k)
			}
			by[k] = append(by[k], u)
		}
	}
	for _, k := range order {
		if len(by[k]) >= FlakyTogether {
			groups = append(groups, by[k])
		}
	}
	for _, u := range units {
		if k := key(u); k == "" || len(by[k]) < FlakyTogether {
			rest = append(rest, u)
		}
	}
	return groups[:min(len(groups), MaxFlakyItems)], rest
}

// flakyGroupItem is the one item of tests that failed together. The open
// issue for their job, or tasks that name every one of them, are the
// fix; otherwise it is one task to copy.
func flakyGroupItem(g []*flakyUnit, tasks []FlakyTask) Item {
	names := make([]string, 0, len(g))
	for _, u := range g {
		names = append(names, u.name)
	}
	listed := strings.Join(names[:min(len(names), flakyNamesMax)], ", ")
	if more := len(names) - flakyNamesMax; more > 0 {
		listed += fmt.Sprintf(" and %d more", more)
	}
	job := g[0].job
	it := Item{Kind: FlakyTest, Ref: fmt.Sprintf("%d tests in %s", len(g), job), Refs: names, Since: lastFailed(g),
		Why: fmt.Sprintf("%d tests failed together in %s, then passed on the same commit. They likely share one cause: %s.", len(g), job, listed)}
	for _, t := range tasks[:min(len(tasks), maxFlakyTasks)] {
		// The whole title: a job's name alone ("test") is in any other.
		if strings.EqualFold(strings.TrimSpace(t.Title), flakyGroupTitle+job) {
			it.Fix, it.Link = beingFixedFix+t.Ref, t.URL
			return it
		}
	}
	var refs []string
	for _, u := range g {
		t, ok := taskFor(tasks, u.name)
		if !ok {
			refs = nil
			break
		}
		if !slices.Contains(refs, t.Ref) {
			refs = append(refs, t.Ref)
		}
	}
	if len(refs) > 0 {
		it.Fix = beingFixedFix + wording.AndList(refs)
		return it
	}
	it.Copy = fmt.Sprintf("Flaky tests: %d tests failed together in %s and then passed on the same commit: %s. They likely share one cause. Read the first failure in that run's log and fix that; don't fix the tests one by one, skip them or add retries. Done when: they pass 50 times in a row under the repository's own stress check.",
		len(g), job, listed)
	it.Fix = copyTaskFix + "\"" + it.Copy + "\""
	return it
}
