package knowledge

import (
	"regexp"
	"strconv"
	"strings"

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

// The words Match knows. Each pattern is a whole way of asking for what its
// check does, never the check's word alone (#1568): "Test accounts live in
// src/accounts" asks for no tests, and "Don't write tests for generated
// files" asks for the opposite of the check.
const (
	aSecret = `(secrets?|passwords?|credentials?|api keys?|(access|private) keys?|((access|api) )?tokens?)`
	inCode  = `(in|into|to) ((the|this|our|your|any|a) )?(source code|code|repositor(y|ies)|repos?|git|version control|commits?|pull requests?|files?)`
	aChange = `(changes?|pull requests?|prs?|diffs?|commits?)`
	theTask = `((the|your|its|a|this) )?`
	edit    = `(change|touch|edit|modify)`
	notDo   = `(never|don't|do not|must not|mustn't|must never|should not|shouldn't|should never|cannot|can't)`
	number  = `(?P<n>\d[\d,]{0,6}) (changed )?`
	most    = `(at most|no more than|not more than|a maximum of|max|up to|under|below|fewer than|less than|within|limited to)`
	over    = `(more than|over|above|larger than|longer than)`
)

// A sentence with one of these words has an exception, a condition or a no in
// it, so no check says what it says: the reviewer reads it.
var (
	exceptions = words(`unless`, `except`, `if`, `when`, `but`, `without`, `optional`, `not (needed|required)`, `no need`, `needn't`,
		`(don't|do not|doesn't|does not) need`, `fine`, `okay`, `ok`, `allowed`, `acceptable`, `welcome`, `no problem`)
	saysNo = words(notDo, `no`, `not`, `skip`, `avoid`, `only`, `isn't`, `aren't`)
	// notAChange: a limit on something else than a change's size.
	notAChange = words(`functions?`, `methods?`, `class(es)?`, `comments?`, `descriptions?`, `titles?`, `messages?`, `tests?`, `docs?`, `skip`, `reviews?`, `reviewers?`, `merge[sd]?`, `approv(e|es|ed|al)`)
	aFile      = words(`files?`)
	numberFile = words(number + `files`)

	asksSecrets = words(
		notDo+` (ever )?(commit|check in|hard-?code) ((a|an|any|your|the|our) )?`+aSecret,
		notDo+` (ever )?(put|push|store|save|keep|add|include|leave|write|paste) ((a|an|any|your|the|our) )?`+aSecret+` (or [a-z ]+ )?`+inCode,
		`no (hard-?coded )?`+aSecret+` `+inCode,
		`keep (all )?`+aSecret+` out of ((the|this|our|your) )?(source code|code|repositor(y|ies)|repos?|git|commits?|pull requests?)`,
		aSecret+` (`+notDo+`|never) (go|belong|live|end up) `+inCode,
		aSecret+` (must|should|may) (never|not) be (committed|hard-?coded|checked in|pushed)`,
	)
	onlySecrets = regexp.MustCompile(`^no (hard-?coded )?` + aSecret + `[.!]?$`)

	// Each starts a sentence: "Every change to the billing code needs a
	// test" is about some of the code, and the check is about all of it.
	asksTests = starts(
		`((every|each|all|any|new|a) )?((new )?code changes?|changes?( to( the)? code)?|(new )?code|features?|fix(es)?|bug ?fix(es)?|pull requests?|prs?) `+
			`((must|should|has to|have to|needs? to|always) )?(needs?|have|has|comes? with|includes?|requires?|gets?|adds?) ((a|an|its|their|new|own|at least one) ){0,2}(automated |unit )?tests?( (too|as well|with it|that|which|and)\b|[.,;:!]|$)`,
		`((every|each|all|any|new) )?(code|changes?|features?|fix(es)?) (must|should|has to|have to|needs? to) be tested([.,;:!]|$)`,
		`(always )?(add|write|include) ((a|new|unit|automated) ){0,2}tests?( (for|with|to) ((every|each|all|any|new|your|the) ){0,2}(change|changes|code|feature|features|fix|fixes|pull requests?|prs?))?([.,;:!]|$)`,
		`tests? (are|is) (always )?(required|mandatory)([.,;:!]|$)`,
	)

	limitsLines = limits(`lines`)
	limitsFiles = limits(`files`)

	asksSmall = words(
		`keep ((your|the|all|every|each) )?(changes?|pull requests?|prs?) small`,
		`(changes|pull requests|prs) ((must|should|have to|need to|always) )?(be|stay|are|remain) small([.,;:!]|$)`,
		`(make|open|send|prefer|submit) small (changes|pull requests|prs)([.,;:!]|$)`,
	)
	saysSmall = regexp.MustCompile(`^small (changes|pull requests|prs)[.!]?$`)

	asksTask = words(
		`(only `+edit+`|`+edit+` only) (the )?(files|folders) (of|in|from|named in|listed in) `+theTask+`task`,
		`(only `+edit+`|`+edit+` only) `+theTask+`task's (files|folders|paths)`,
		`stay (in|inside|within) `+theTask+`task's (files|folders|paths)`,
		notDo+` `+edit+` ((any|a|the) )?(files?|folders?|code|anything) outside (of )?`+theTask+`task('s (files|folders|paths))?`,
	)
)

// words is a pattern that finds any of these whole words.
func words(any ...string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^a-z0-9'-])(` + strings.Join(any, "|") + `)($|[^a-z0-9'-])`)
}

// starts is a pattern that finds any of these at the start of a sentence.
func starts(any ...string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[.;:!] )(` + strings.Join(any, "|") + `)`)
}

// limits finds a limit on how many of unit one change may have; its group n
// is the number.
func limits(unit string) []*regexp.Regexp {
	n := number + unit
	return []*regexp.Regexp{
		words(most + ` ` + n),
		words(n + ` (at most|or less|or fewer|max|maximum)`),
		words(notDo + ` (` + edit + `|have|open|make|send|submit|push|create|be) ([a-z]+ ){0,4}` + over + ` ` + n),
		words(notDo + ` (exceed|go over) ` + n),
		words(`no ` + aChange + ` ([a-z]+ ){1,3}` + over + ` ` + n),
	}
}

// ofAChange finds that a sentence is about one change, and not, say, about
// how many files to read.
var ofAChange = words(
	`(an?|one|each|every|per|single|any|no|the|this) (change|pull request|pr|diff|commit)`,
	`(changes|pull requests|prs|diffs|commits)`,
	edit+` (`+over+`|`+most+`)`,
)

// Match finds the ready-made check that fits a rule's words; ok is false when
// none does. It reads words only, never asks a model, and misses more than it
// guesses: without a match a reviewer checks the rule, which costs one look,
// while a wrong match enforces what nobody asked for.
func Match(rule string) (o Offer, ok bool) {
	said := strings.Join(strings.Fields(strings.ToLower(strings.ReplaceAll(rule, "’", "'"))), " ")
	if exceptions.MatchString(said) {
		return Offer{}, false
	}
	if asksSecrets.MatchString(said) || onlySecrets.MatchString(said) {
		return packed(agentrules.PackSecurity, principles.AddsPattern)
	}
	if ofAChange.MatchString(said) && !notAChange.MatchString(said) {
		// "Files stay under 300 lines" limits a file, not a change.
		if n := limitOf(limitsLines, said); n > 0 && !aFile.MatchString(numberFile.ReplaceAllString(said, " ")) {
			return Offer{Check: &principles.Check{Kind: principles.MaxLines, Max: n}, Fails: agentrules.Warn}, true
		}
		if n := limitOf(limitsFiles, said); n > 0 {
			return Offer{Check: &principles.Check{Kind: principles.MaxFiles, Max: n}, Fails: agentrules.Warn}, true
		}
	}
	if asksTask.MatchString(said) {
		return packed(agentrules.PackSmall, principles.OutsidePaths)
	}
	if saysNo.MatchString(said) {
		return Offer{}, false
	}
	switch {
	case asksTests.MatchString(said):
		return packed(agentrules.PackTests, principles.CodeWithoutTests)
	case asksSmall.MatchString(said) || saysSmall.MatchString(said):
		return packed(agentrules.PackSmall, principles.MaxLines)
	}
	return Offer{}, false
}

// limitOf is the number the first of these patterns finds, 0 for none.
func limitOf(res []*regexp.Regexp, said string) int {
	for _, re := range res {
		if m := re.FindStringSubmatch(said); m != nil {
			n, _ := strconv.Atoi(strings.ReplaceAll(m[re.SubexpIndex("n")], ",", ""))
			return n
		}
	}
	return 0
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
