package branchclean

import (
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// namesMost is the most branch names one line lists.
const namesMost = 20

// Lines are what the setting's confirmation says of the repository's saved
// look before it is turned on (or its wait shortened): how many branches
// it would delete, and which, with those whose commits never merged
// marked. found is false when no look is saved yet.
func Lines(l Look, found bool, now time.Time) []string {
	switch {
	case !found:
		return []string{"Mergepace hasn't looked at this repository's branches yet, so it can't list what it would delete. It looks within a day; until it has, nothing is deleted."}
	case l.NoHost:
		return []string{"This repository's code host can't list or delete branches, so this setting does nothing here."}
	case l.Count == 0:
		return []string{fmt.Sprintf("Mergepace would delete no branches now (it looked %s).", wording.Ago(now, l.At))}
	}
	var names []string
	never := 0
	for i, b := range l.Branches {
		if b.NeverMerged == Yes {
			never++
		}
		if i == namesMost {
			continue
		}
		n := b.Branch
		if b.NeverMerged == Yes {
			n += " (has commits that never merged)"
		}
		names = append(names, n)
	}
	if rest := l.Count - len(names); rest > 0 {
		names = append(names, fmt.Sprintf("and %d more", rest))
	}
	count := fmt.Sprintf("%d leftover %s", l.Count, plural(l.Count, "branch", "branches"))
	if l.More {
		count = "at least " + count
	}
	line := fmt.Sprintf("Looser: Mergepace would delete %s now (it looked %s): %s.", count, wording.Ago(now, l.At), strings.Join(names, ", "))
	if never > 0 {
		line += fmt.Sprintf(" %d of them %s commits that never merged; each delete is in the history with its last commit, so it can be made again.", never, plural(never, "has", "have"))
	}
	return []string{line}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
