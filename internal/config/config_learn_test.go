package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// suggestions.ranges and suggestions.try_orgs are empty by default, so an
// update changes nothing; both load from the server's file, and a key
// Mergepace doesn't know under them is refused.
func TestSuggestionsLearnDefaults(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.Suggestions.Apply != SuggestionsAuto || c.Suggestions.Ranges != (TrialRanges{}) || len(c.Suggestions.TryOrgs) != 0 {
		t.Fatalf("default suggestions: %+v, want auto with no ranges and no organizations", c.Suggestions)
	}
	if c.TryOffered("fabrikam") {
		t.Error("try offered by default")
	}

	p := filepath.Join(t.TempDir(), FileName)
	body := "suggestions:\n  ranges:\n    review_parallel: {fewest: 2, most: 4}\n    agents: {fewest: 3, most: 6}\n    max_open_per_folder: {fewest: 1, most: 4}\n  try_orgs: [Fabrikam]\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := TrialRanges{ReviewParallel: TrialRange{2, 4}, Agents: TrialRange{3, 6}, MaxOpenPerFolder: TrialRange{1, 4}}
	if c.Suggestions.Ranges != want {
		t.Errorf("ranges %+v, want %+v", c.Suggestions.Ranges, want)
	}
	if c.SuggestionsApply() != SuggestionsAuto {
		t.Errorf("apply %q: setting ranges moved it", c.SuggestionsApply())
	}
	if !c.TryOffered("fabrikam") {
		t.Error("fabrikam not offered try")
	}

	if err := os.WriteFile(p, []byte("suggestions:\n  ranges:\n    reviewers: {fewest: 1, most: 2}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "reviewers") {
		t.Errorf("unknown number: %v, want a refusal naming it", err)
	}
}

// A range is tried only when it is usable: from 1 up, the fewest no more
// than the most, within the setting's own limit. Missing, upside down or
// out of range means the number isn't tried.
func TestTrialRangesUsable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number string
		r      TrialRange
		ok     bool
	}{
		{"reviewers 2 to 4", TrialReviewParallel, TrialRange{2, 4}, true},
		{"one value", TrialAgents, TrialRange{3, 3}, true},
		{"missing", TrialReviewParallel, TrialRange{}, false},
		{"upside down", TrialAgents, TrialRange{6, 3}, false},
		{"zero fewest", TrialAgents, TrialRange{0, 3}, false},
		{"negative", TrialReviewParallel, TrialRange{-1, 2}, false},
		{"reviewers over the limit", TrialReviewParallel, TrialRange{1, MaxTrialReviewParallel + 1}, false},
		{"agents at the limit", TrialAgents, TrialRange{1, MaxTrialAgents}, true},
		{"agents over the limit", TrialAgents, TrialRange{1, MaxTrialAgents + 1}, false},
		{"folders over the limit", TrialMaxOpenPerFolder, TrialRange{1, MaxMaxOpenPerFolder + 1}, false},
		{"a number that isn't one", "claim_minutes", TrialRange{1, 2}, false},
	} {
		var r TrialRanges
		if f := r.field(tc.number); f != nil {
			*f = tc.r
		}
		got, ok := r.Range(tc.number)
		if ok != tc.ok || (ok && got != tc.r) {
			t.Errorf("%s: Range = %+v, %v; want ok %v", tc.name, got, ok, tc.ok)
		}
		if u := r.Usable(); tc.ok && u != r || !tc.ok && u != (TrialRanges{}) {
			t.Errorf("%s: Usable %+v from %+v", tc.name, u, r)
		}
	}
}

// Narrow keeps each range inside the floor's (a narrower range is
// stricter); a number either side doesn't try, or whose ranges don't
// overlap, isn't tried. Wider names the numbers that reach further.
func TestTrialRangesNarrowAndWider(t *testing.T) {
	t.Parallel()
	floor := TrialRanges{ReviewParallel: TrialRange{2, 4}, Agents: TrialRange{3, 6}}
	own := TrialRanges{ReviewParallel: TrialRange{1, 3}, Agents: TrialRange{7, 9}, MaxOpenPerFolder: TrialRange{1, 4}}
	want := TrialRanges{ReviewParallel: TrialRange{2, 3}}
	if got := own.Narrow(floor); got != want {
		t.Errorf("Narrow = %+v, want %+v", got, want)
	}
	if got := (TrialRanges{ReviewParallel: TrialRange{5, 1}}).Narrow(floor); got != (TrialRanges{}) {
		t.Errorf("upside down under a floor: %+v, want nothing tried", got)
	}
	if got := own.Wider(floor); !slices.Equal(got, []string{TrialReviewParallel, TrialAgents, TrialMaxOpenPerFolder}) {
		t.Errorf("Wider = %v", got)
	}
	if got := want.Wider(floor); len(got) != 0 {
		t.Errorf("a narrower range is wider: %v", got)
	}
	if got := (TrialRanges{Agents: TrialRange{9, 1}}).Wider(TrialRanges{}); len(got) != 0 {
		t.Errorf("an upside-down range counts as tried: %v", got)
	}
}

// TryOffered answers from suggestions.try_orgs, any case, spaces around
// ignored; an empty organization, list or entry is no.
func TestTryOffered(t *testing.T) {
	t.Parallel()
	c := Default()
	c.Suggestions.TryOrgs = []string{" Fabrikam ", "", "acme"}
	for org, want := range map[string]bool{"fabrikam": true, "FABRIKAM": true, " acme ": true, "contoso": false, "": false, "  ": false, "fab": false} {
		if got := c.TryOffered(org); got != want {
			t.Errorf("TryOffered(%q) = %v, want %v", org, got, want)
		}
	}
	c.Suggestions.TryOrgs = nil
	if c.TryOffered("acme") {
		t.Error("no list offers try")
	}
}
