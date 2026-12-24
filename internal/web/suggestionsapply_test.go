package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// The server's file sets suggestions.apply at the server level, auto by
// default, and lock.suggestions.apply locks it there: an ask in the file is
// never lost for the default auto.
func TestSuggestionsApplyServerLevel(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	if e := serverLevelOf(cfg).Settings[levels.SuggestionsApply]; e.Value != config.SuggestionsAuto || e.Lock != "" {
		t.Fatalf("default: %+v, want auto, open", e)
	}
	cfg.Suggestions.Apply = config.SuggestionsAsk
	if e := serverLevelOf(cfg).Settings[levels.SuggestionsApply]; e.Value != config.SuggestionsAsk {
		t.Fatalf("file says ask: %+v", e)
	}
	cfg.Suggestions.Apply = "sometimes"
	if e := serverLevelOf(cfg).Settings[levels.SuggestionsApply]; e.Value != config.SuggestionsAsk {
		t.Fatalf("unreadable: %+v, want ask", e)
	}
	cfg.Lock.Modes = map[string]string{"suggestions.apply": config.LockLocked}
	if e := serverLevelOf(cfg).Settings[levels.SuggestionsApply]; e.Lock != levels.Locked {
		t.Fatalf("lock: %+v, want locked", e)
	}
}

// The server's file sets suggestions.ranges at the server level with only
// the ranges that can be tried, and lock.suggestions.ranges locks it
// there: a range that can't be read leaves that number unset.
func TestSuggestionsRangesServerLevel(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Suggestions.Ranges.ReviewParallel = config.TrialRange{Fewest: 1, Most: 4}
	cfg.Suggestions.Ranges.Agents = config.TrialRange{Fewest: 5, Most: 2} // upside down
	e := serverLevelOf(cfg).Settings[levels.SuggestionsRanges]
	r, _ := e.Value.(config.TrialRanges)
	if r.ReviewParallel != (config.TrialRange{Fewest: 1, Most: 4}) || r.Agents.Set() || e.Lock != "" {
		t.Fatalf("ranges: %+v lock %q", r, e.Lock)
	}
	cfg.Lock.Modes = map[string]string{"suggestions.ranges": config.LockStricter}
	if e := serverLevelOf(cfg).Settings[levels.SuggestionsRanges]; e.Lock != levels.Stricter {
		t.Fatalf("lock: %+v, want stricter", e)
	}
}
