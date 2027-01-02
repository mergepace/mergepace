package mergerule

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/integration"
)

// Validate says, in words for the Settings page, what is wrong with p.
func (p Policy) Validate() error { return p.validate(true) }

// ValidateSaved checks what Validate does except whether each file pattern
// can be read: for rules already saved, so a saved rule holding such a
// pattern is kept (Decide makes it let nothing merge) rather than dropped,
// which could fall back to looser rules.
func (p Policy) ValidateSaved() error { return p.validate(false) }

// UnreadablePatternError refuses a rule holding a file pattern Mergepace
// can't read (an unclosed "[", a trailing "\\").
type UnreadablePatternError struct {
	Rule    int    // 1-based
	Pattern string // the pattern, as written
}

func (e *UnreadablePatternError) Error() string {
	return fmt.Sprintf("Rule %d: this file pattern can't be read: %q. Check its [ ] brackets and \\ characters, or remove it.", e.Rule, e.Pattern)
}

func (p Policy) validate(readable bool) error {
	if len(p.Rules) > MaxRules {
		return fmt.Errorf("Keep to %d rules or fewer.", MaxRules)
	}
	if err := p.Default.validate(); err != nil {
		return fmt.Errorf("Everything else: %w", err)
	}
	if err := p.validateBrake(); err != nil {
		return err
	}
	if err := p.validateNeedsNoTests(readable); err != nil {
		return err
	}
	// A merge.queue value is QueueOff or a name as the integrations base
	// names adapters; a well-formed name no queue has is still read, and
	// counts as off (QueueIn).
	if q := p.Queue; q != "" && !integration.ValidName(q) {
		return fmt.Errorf("merge.queue is off or the name of a merge queue, in lower-case letters, digits, - and _ (%q isn't one).", q)
	}
	if len(p.Reviewers) > MaxLabels {
		return fmt.Errorf("Keep to %d reviewer accounts or fewer.", MaxLabels)
	}
	for _, r := range p.Reviewers {
		if !loginRe.MatchString(r) {
			return fmt.Errorf("Reviewer accounts are GitHub logins, like coderabbitai[bot] (%q isn't one).", r)
		}
	}
	for i, r := range p.Rules {
		at := fmt.Sprintf("Rule %d: ", i+1)
		if len([]rune(r.Name)) > MaxRuleName || badText(r.Name) {
			return fmt.Errorf("%sthe name must be at most %d characters of plain text.", at, MaxRuleName)
		}
		if err := r.Then.validate(); err != nil {
			return fmt.Errorf("%s%w", at, err)
		}
		c := r.When
		for k, set := range [][]string{c.Touches, c.OnlyIn} {
			if len(set) > MaxPatterns {
				return fmt.Errorf("%skeep to %d file patterns or fewer.", at, MaxPatterns)
			}
			for _, g := range set {
				if g == "" || len(g) > MaxPattern || badText(g) {
					return fmt.Errorf("%seach file pattern must be 1 to %d characters, without commas or hidden characters.", at, MaxPattern)
				}
				if why := patternList(g); why != "" {
					return fmt.Errorf("%s%s", at, why)
				}
				if readable {
					if err := markerProblem(g, k == 0); err != "" {
						return fmt.Errorf("%s%s", at, err)
					}
				}
				if readable && !readablePattern(g) {
					return &UnreadablePatternError{Rule: i + 1, Pattern: g}
				}
			}
		}
		if len(c.Labels) > MaxLabels {
			return fmt.Errorf("%skeep to %d labels or fewer.", at, MaxLabels)
		}
		for _, l := range c.Labels {
			if l == "" || len([]rune(l)) > MaxLabel || badText(l) || strings.Contains(l, ",") {
				return fmt.Errorf("%seach label must be 1 to %d characters, without commas.", at, MaxLabel)
			}
		}
		if c.MaxLines < 0 || c.MaxLines > maxLineLimit || c.MaxFiles < 0 || c.MaxFiles > maxLineLimit {
			return fmt.Errorf("%sline and file limits must be from 0 (no limit) to %d.", at, maxLineLimit)
		}
		if !oneOf(c.CI, Any, Passing, NotPassing) || !oneOf(c.Alerts, Any, NoAlerts, HasAlerts) || !oneOf(c.OpenedBy, Any, ByAgent, ByPerson) {
			return fmt.Errorf("%spick a choice from the lists.", at)
		}
	}
	return nil
}

// markerProblem says, for Validate, what is wrong with file pattern g of
// a "touches" list (touches) or an "only touches" list, if it is a marker:
// RiskyMarker is only for "touches", and no other pattern may start with
// "@". Rules saved before aren't refused for it (ValidateSaved): such a
// pattern only ever matched files whose names start with "@".
func markerProblem(g string, touches bool) string {
	switch {
	case g == RiskyMarker && touches:
		return ""
	case g == RiskyMarker:
		return "@risky (the risky files list) can only be used in \"touches\", not in \"only touches\". Use it under \"touches\", or write the file patterns."
	case strings.HasPrefix(g, "@"):
		return fmt.Sprintf("%q isn't a file pattern Mergepace knows: patterns can't start with @, except @risky (the risky files list). Remove the @, or write @risky.", g)
	}
	return ""
}

func (o Outcome) validate() error {
	switch o.Kind {
	case AgentMerges, ReviewerAgent, Never:
		if o.People != 0 {
			return fmt.Errorf("only \"people approve\" takes a number of people")
		}
	case People:
		if o.People < 1 || o.People > MaxPeople {
			return fmt.Errorf("the number of people must be from 1 to %d", MaxPeople)
		}
	}
	switch o.Kind {
	case ReviewerAgent:
		if o.Reviewers < 0 || o.Reviewers > MaxReviewers {
			return fmt.Errorf("the number of reviewer agents must be from 1 to %d", MaxReviewers)
		}
	case AgentMerges, People, Never:
		if o.Reviewers != 0 {
			return fmt.Errorf("only \"reviewer agent approves\" takes a number of reviewer agents")
		}
	default:
		return fmt.Errorf("pick what happens")
	}
	return nil
}

var loginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})(?:\[bot\])?$`)

func oneOf(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

func badText(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}
