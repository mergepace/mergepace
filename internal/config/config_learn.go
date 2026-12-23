package config

import (
	"strings"
)

// The numbers a trial may change under suggestions.apply: try (learning
// design, "What it learns" part 1, and "Settings"), by their names under
// suggestions.ranges.
const (
	TrialReviewParallel   = "review_parallel"     // Reviewers at once
	TrialAgents           = "agents"              // the most agents at once
	TrialMaxOpenPerFolder = "max_open_per_folder" // Most open pull requests per folder
)

// TrialNumbers lists the numbers a trial may change, in the design's
// order.
var TrialNumbers = []string{TrialReviewParallel, TrialAgents, TrialMaxOpenPerFolder}

// The limits of a range under suggestions.ranges: the same as the
// settings' own limits (Reviewers at once, the most agents at once, Most
// open pull requests per folder), which the levels package's tests check.
const (
	MaxTrialReviewParallel = 50
	MaxTrialAgents         = 100
)

// TrialRange is one number's range under suggestions.ranges: the fewest and
// the most a trial may use.
type TrialRange struct {
	Fewest int `yaml:"fewest" json:"fewest"`
	Most   int `yaml:"most" json:"most"`
}

// Set reports whether the range sets anything (the zero range is missing).
func (r TrialRange) Set() bool { return r != TrialRange{} }

// TrialRanges is suggestions.ranges: one range for each number in
// TrialNumbers. A missing one is the zero TrialRange.
type TrialRanges struct {
	ReviewParallel   TrialRange `yaml:"review_parallel" json:"review_parallel"`
	Agents           TrialRange `yaml:"agents" json:"agents"`
	MaxOpenPerFolder TrialRange `yaml:"max_open_per_folder" json:"max_open_per_folder"`
}

// field is the range of number in r, nil for a number that isn't one of
// TrialNumbers.
func (r *TrialRanges) field(number string) *TrialRange {
	switch number {
	case TrialReviewParallel:
		return &r.ReviewParallel
	case TrialAgents:
		return &r.Agents
	case TrialMaxOpenPerFolder:
		return &r.MaxOpenPerFolder
	}
	return nil
}

// trialLimit is the most a range of number may reach; 0 for a number that
// isn't one of TrialNumbers.
func trialLimit(number string) int {
	switch number {
	case TrialReviewParallel:
		return MaxTrialReviewParallel
	case TrialAgents:
		return MaxTrialAgents
	case TrialMaxOpenPerFolder:
		return MaxMaxOpenPerFolder
	}
	return 0
}

// TrialRangeUsable reports whether r can be used as number's range: from 1
// (or MinMaxOpenPerFolder) up, the fewest no more than the most, and the
// most within the setting's own limit. A range that isn't is one
// Mergepace can't read, or one upside down: that number isn't tried.
func TrialRangeUsable(number string, r TrialRange) bool {
	lo := 1
	if number == TrialMaxOpenPerFolder {
		lo = MinMaxOpenPerFolder
	}
	return r.Fewest >= lo && r.Fewest <= r.Most && r.Most <= trialLimit(number)
}

// Range is number's range in r and whether it may be tried: false for a
// missing range, one TrialRangeUsable refuses and a number that isn't one
// of TrialNumbers (fail closed: that number isn't tried).
func (r TrialRanges) Range(number string) (TrialRange, bool) {
	f := r.field(number)
	if f == nil || !TrialRangeUsable(number, *f) {
		return TrialRange{}, false
	}
	return *f, true
}

// Usable is r with every range that can't be tried removed (missing,
// unreadable or upside down).
func (r TrialRanges) Usable() TrialRanges {
	var out TrialRanges
	for _, n := range TrialNumbers {
		if v, ok := r.Range(n); ok {
			*out.field(n) = v
		}
	}
	return out
}

// Narrow is r kept inside floor, number by number (a narrower range is
// stricter): the overlap of the two usable ranges. A number either leaves
// out, or whose ranges don't overlap, isn't tried. Neither is changed.
func (r TrialRanges) Narrow(floor TrialRanges) TrialRanges {
	var out TrialRanges
	for _, n := range TrialNumbers {
		a, aok := r.Range(n)
		b, bok := floor.Range(n)
		if !aok || !bok {
			continue
		}
		if v := (TrialRange{Fewest: max(a.Fewest, b.Fewest), Most: min(a.Most, b.Most)}); v.Fewest <= v.Most {
			*out.field(n) = v
		}
	}
	return out
}

// Wider lists the numbers, in TrialNumbers' order, whose usable range in r
// reaches outside their usable range in was (or that was doesn't try at
// all): each makes the setting looser.
func (r TrialRanges) Wider(was TrialRanges) []string {
	var out []string
	for _, n := range TrialNumbers {
		a, aok := r.Range(n)
		if !aok {
			continue
		}
		if b, bok := was.Range(n); !bok || a.Fewest < b.Fewest || a.Most > b.Most {
			out = append(out, n)
		}
	}
	return out
}

// TryOffered reports whether organization org is offered
// suggestions.apply: try: whether suggestions.try_orgs, in the server's
// file, lists it (any case, spaces around ignored). An empty org, an empty
// list or an entry Mergepace can't read is no.
func (c Config) TryOffered(org string) bool {
	org = strings.TrimSpace(org)
	if org == "" {
		return false
	}
	for _, o := range c.Suggestions.TryOrgs {
		if strings.EqualFold(strings.TrimSpace(o), org) {
			return true
		}
	}
	return false
}
