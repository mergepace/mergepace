package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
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
	for _, r := range rules {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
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

// A told rule has no id of its own, so the panel that opens it sends what
// it read (WasField, its fingerprint: the rule's version) and its name
// (NameField, the title it had). A save looks the rule up by these, never by
// its place in the list, which moves when another rule goes.
const (
	WasField  = "rule_was"
	NameField = "rule_name"
)

// Where a rule a panel opened is in the saved list now.
type Where int

const (
	// Unmoved: it is there as it was opened, at Locate's place.
	Unmoved Where = iota
	// Changed: a rule of that name is there, but it says something else now.
	Changed
	// Removed: no rule of that name is there any more.
	Removed
)

// Locate finds the told rule a panel opened: by its fingerprint (was), else
// by its name, which says it changed, else it was removed. It never
// answers another rule's place.
func Locate(blocks []agentrules.Block, was, name string) (int, Where) {
	for i, b := range blocks {
		if !b.IsPrinciple() && Print(b) == was {
			return i, Unmoved
		}
	}
	for i, b := range blocks {
		if !b.IsPrinciple() && strings.EqualFold(strings.TrimSpace(b.Title), strings.TrimSpace(name)) {
			return i, Changed
		}
	}
	return -1, Removed
}

// SameWords reports whether two rules say the same words: case, spaces and
// punctuation at the end ignored.
func SameWords(a, b string) bool { return sayings(a) != "" && sayings(a) == sayings(b) }

func sayings(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	return strings.TrimRight(s, " .,;:!?…")
}

// Twin is the place of the rule in blocks that says the same words as
// text, -1 for none.
func Twin(blocks []agentrules.Block, text string) int {
	for i, b := range blocks {
		if !b.IsPrinciple() && SameWords(b.Text, text) {
			return i
		}
	}
	return -1
}

// ruleFields are the form fields that belong to one rule, by place.
var ruleFields = []string{"rule_title", "rule_text", "rule_remove", "rule_roles", "rule_role", WasField, NameField}

// Remap is form with each rule's fields moved to where that rule is in
// blocks now, so a panel shows what was typed in the boxes of the rule it
// was typed for. A rule that is gone keeps no fields.
func Remap(form url.Values, blocks []agentrules.Block) url.Values {
	out := url.Values{}
	moved := map[string]string{}
	for k := range form {
		if name, at, ok := strings.Cut(k, "."); ok && name == WasField {
			i, where := Locate(blocks, form.Get(k), form.Get(NameField+"."+at))
			if where == Removed {
				moved[at] = ""
			} else {
				moved[at] = strconv.Itoa(i)
			}
		}
	}
	for k, v := range form {
		name, at, ok := strings.Cut(k, ".")
		if to, has := moved[at]; ok && has && slices.Contains(ruleFields, name) {
			if to != "" {
				out[name+"."+to] = v
			}
			continue
		}
		out[k] = v
	}
	return out
}
