package knowledge

import (
	"regexp"
	"strconv"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
)

// Offer is a ready-made check for a rule in somebody's own words. It is only
// offered: a person sees what it does and picks what happens when it fails.
type Offer struct {
	Check     *principles.Check
	AppliesTo []string
	// Fails is what the ready-made one does when it fails, picked first.
	Fails string
}

var (
	optionalWords = regexp.MustCompile(`(?i)\b(optional|not needed|no need|don't need|do not need)\b`)
	secretWords   = regexp.MustCompile(`(?i)\b(secrets?|passwords?|credentials?|api keys?|(access|private) keys?|tokens?)\b`)
	testWords     = regexp.MustCompile(`(?i)\b(tests?|tested)\b`)
	docWords      = regexp.MustCompile(`(?i)\b(docs?|documentation|documents?|readme)\b`)
	lineWords     = regexp.MustCompile(`(?i)\b(\d[\d,]{0,6})\s+(changed\s+)?lines\b`)
	fileWords     = regexp.MustCompile(`(?i)\b(\d[\d,]{0,6})\s+(changed\s+)?files\b`)
	smallWords    = regexp.MustCompile(`(?i)\bsmall (changes?|pull requests?|prs?)\b|\b(changes?|pull requests?|prs?) small\b`)
	taskWords     = regexp.MustCompile(`(?i)\b(only|outside|inside)\b.*\b(files?|folders?)\b.*\btask\b|\btask's (files?|folders?)\b`)
)

// Match finds the ready-made check that fits a rule's words; ok is false when
// none does. It reads words only, never asks a model, and misses more than it
// guesses: without a match a reviewer checks the rule.
func Match(words string) (o Offer, ok bool) {
	number := func(re *regexp.Regexp) int {
		m := re.FindStringSubmatch(words)
		if m == nil {
			return 0
		}
		n, _ := strconv.Atoi(regexp.MustCompile(`,`).ReplaceAllString(m[1], ""))
		return n
	}
	if optionalWords.MatchString(words) {
		return Offer{}, false
	}
	lines, files := number(lineWords), number(fileWords)
	switch {
	case secretWords.MatchString(words):
		return packed(agentrules.PackSecurity, principles.AddsPattern)
	case lines > 0:
		return Offer{Check: &principles.Check{Kind: principles.MaxLines, Max: lines}, Fails: agentrules.Warn}, true
	case files > 0:
		return Offer{Check: &principles.Check{Kind: principles.MaxFiles, Max: files}, Fails: agentrules.Warn}, true
	case testWords.MatchString(words):
		return packed(agentrules.PackTests, principles.CodeWithoutTests)
	case docWords.MatchString(words):
		// No ready-made rule: which docs describe a change depends on the
		// repository, so the reviewer decides.
		return Offer{}, false
	case smallWords.MatchString(words):
		return packed(agentrules.PackSmall, principles.MaxLines)
	case taskWords.MatchString(words):
		return packed(agentrules.PackSmall, principles.OutsidePaths)
	}
	return Offer{}, false
}

// packed is the check of kind in a ready-made set.
func packed(id string, kind principles.Kind) (Offer, bool) {
	p, _ := agentrules.PackByID(id)
	for _, l := range p.Lines {
		if b := l.Block; b.Check != nil && b.Check.Kind == kind {
			return Offer{Check: b.Check, AppliesTo: b.AppliesTo, Fails: b.WhenFails}, true
		}
	}
	return Offer{}, false
}
