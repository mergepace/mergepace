package web

import (
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/stuck"
)

// recoveryAddStuck adds the Stuck panel's items (stuck.Find, as the
// dispatcher's run already read them: no new read) to facts as recovery
// items, most urgent first, so each becomes due at its since + Recover
// after (#256). Only the kind, the ref and since are kept: Why and Fix
// are for people (they can quote titles, tests and names), and a ref only
// when it has a number's shape (recovery.CleanRef: a test's name or the
// repository's is dropped). An item
// with no since-time isn't added, and main_red only when facts doesn't
// have it already (recoveryFacts adds its own, with the saved since).
func recoveryAddStuck(facts *recovery.Facts, items []stuck.Item) {
	hasMainRed := false
	for _, it := range facts.Items {
		if it.Kind == stuck.MainRed {
			hasMainRed = true
		}
	}
	for _, it := range items {
		if it.Since.IsZero() || (it.Kind == stuck.MainRed && hasMainRed) {
			continue
		}
		facts.Items = append(facts.Items, recovery.Item{Kind: it.Kind, Ref: recovery.CleanRef(it.Ref), Since: it.Since})
	}
}
