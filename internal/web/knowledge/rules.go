package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// The panels that are about one thing of many: the feature's ID, a dot, and
// which one. CheckID is the engineers' half of a checked rule.
const (
	CheckedID   = "r1"
	ToldID      = "rule"
	CheckID     = "check"
	DocID       = "doc"
	SuggestedID = "z_suggested"
	PacksID     = "z_packs"
)

// Of is the panel ID of one thing of a feature.
func Of(id, which string) string { return id + "." + which }

// Rule is one house rule: one agents are told, or one that is checked too.
type Rule struct {
	// ID is its panel.
	ID string
	agentrules.Block
	// Key names it to the handler that saves it: a checked rule's id ("p3",
	// "server:p1"); a told one's place in the saved list is At.
	Key string
	At  int
	// From is the level above it comes from in words ("the workspace"), ""
	// for the repository's own. Hidden: the person may only see that there
	// are some.
	From   string
	Hidden bool
	// Above is what the level above says happens when it fails, where the
	// repository made it stricter.
	Above string
	// BeforeLock says it was added before a level above locked the rules: it
	// can be removed, not changed.
	BeforeLock string
}

// Checked reports whether anything checks the rule. "Advise" is no check:
// agents are told it, as any other rule.
func (r Rule) Checked() bool { return r.IsPrinciple() && r.Fails() != agentrules.Advise }

// Value is what happens to a change that breaks the rule.
func (r Rule) Value() (text, tone string) {
	switch {
	case r.Hidden:
		return "Not shown", ""
	case !r.Checked():
		return Told, ""
	}
	return FailsName(r.Fails()), ui.ToneOK
}

// FailsName is what happens when a check fails, as its choice says it. A
// value that can't be read counts as the strictest, as everywhere.
func FailsName(v string) string {
	switch v {
	case agentrules.Advise:
		return "Only tell agents"
	case agentrules.Warn:
		return "Only warn"
	case agentrules.BlockMerge:
		return "Stop the merge"
	}
	return "Send it back"
}

// CheckedBy says who checks the rule.
func (r Rule) CheckedBy() string {
	switch {
	case !r.Checked():
		return ""
	case r.Block.CheckedBy == agentrules.ByReviewer:
		return "Checked by a reviewer."
	case r.Block.CheckedBy == agentrules.ByRule:
		return "Checked by Mergepace."
	}
	return "Checked by Mergepace and a reviewer."
}

// Line is the rule in a line: where it is from, who checks it and for whom
// it is, then its text.
func (r Rule) Line() string {
	var out []string
	if r.From != "" && !r.Hidden {
		out = append(out, "From "+r.From+".")
	}
	if by := r.CheckedBy(); by != "" {
		out = append(out, by)
	}
	if len(r.Roles) > 0 {
		out = append(out, "For "+RolesText(r.Roles)+".")
	}
	if text := strings.Join(strings.Fields(r.Text), " "); text != "" && !strings.EqualFold(strings.TrimRight(text, "."), strings.TrimRight(r.Title, ".")) {
		out = append(out, wording.Shorten(text, 90))
	}
	if len(out) == 0 {
		return "Every agent reads it."
	}
	return strings.Join(out, " ")
}

// RolesText is who reads a rule: "builders", "builders and reviewers",
// "everyone" for no role.
func RolesText(roles []string) string {
	if len(roles) == 0 {
		return "everyone"
	}
	words := make([]string, len(roles))
	for i, r := range roles {
		words[i] = r + "s"
	}
	return wording.AndList(words)
}

// Print is a short fingerprint of a rule, to name one that has no id: its
// place in the list changes when another goes.
func Print(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

// Own are the repository's own rules; beforeLock is said of a told one while
// a level above locks the rules ("" for none).
func Own(blocks []agentrules.Block, beforeLock string) []Rule {
	var out []Rule
	for i, b := range blocks {
		r := Rule{Block: b, At: i, Key: b.ID, BeforeLock: beforeLock}
		if b.IsPrinciple() {
			r.ID = Of(CheckedID, b.ID)
		} else {
			r.ID = Of(ToldID, Print(b))
		}
		out = append(out, r)
	}
	return out
}

// Above are rules from the levels above, each with that level's words; own
// are the repository's stricter answers to some of them.
func Above(rules []agentrules.Rule, own []agentrules.Override, from func(agentrules.From) string) []Rule {
	var out []Rule
	for _, a := range rules {
		b := agentrules.Block{Title: a.Title, Text: a.Text, Roles: a.Roles, Principle: a.Principle}
		r := Rule{Block: b, Key: a.ID, At: -1, From: from(a.From)}
		if !b.IsPrinciple() {
			r.ID = Of(ToldID, a.From.Level+"-"+Print(b))
			out = append(out, r)
			continue
		}
		r.ID = Of(CheckedID, a.ID)
		for _, o := range own {
			if o.Principle == a.ID && agentrules.Strictness(o.WhenFails) > agentrules.Strictness(b.Fails()) {
				r.Above, r.WhenFails = b.Fails(), agentrules.Stricter(o.WhenFails, b.Fails())
			}
		}
		out = append(out, r)
	}
	return out
}

// Find is the rule with that panel ID.
func Find(rules []Rule, id string) (Rule, bool) {
	i := slices.IndexFunc(rules, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return Rule{}, false
	}
	return rules[i], true
}

// Title is a short name for a rule somebody wrote in their own words: its
// first sentence, cut at a word when that is long.
func Title(words string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(words), "\n")
	line = strings.Join(strings.Fields(line), " ")
	if i := strings.Index(line, ". "); i > 0 {
		line = line[:i]
	}
	line = strings.TrimSuffix(line, ".")
	const most = 80
	if r := []rune(line); len(r) > most {
		line = string(r[:most])
		if i := strings.LastIndexByte(line, ' '); i > most/2 {
			line = line[:i]
		}
		line += "…"
	}
	return line
}

// CheckWords says a rule check in plain words.
func CheckWords(c *principles.Check) string {
	if c == nil {
		return ""
	}
	list := func(p []string) string {
		if len(p) == 0 {
			return "the folders it names"
		}
		return strings.Join(p, ", ")
	}
	switch c.Kind {
	case principles.CodeWithoutTests:
		return "code changes and no test does"
	case principles.CodeWithoutDocs:
		return "files change and nothing in " + list(c.Paths) + " does"
	case principles.OutsidePaths:
		return "a file outside its task changes"
	case principles.MaxLines:
		return "more than " + wording.Count(c.Max, "line", "lines") + " change"
	case principles.MaxFiles:
		return "more than " + wording.Count(c.Max, "file", "files") + " change"
	case principles.Touches:
		return "a file in " + list(c.Paths) + " changes"
	case principles.OnlyIn:
		return "a file outside " + list(c.Paths) + " changes"
	case principles.AddsPattern:
		return "a line with a certain text is added"
	}
	return "its check says so"
}
