package recovery

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/helperuse"
)

// The token report (docs/design/recovery/README.md, "Other uses of the
// helper"; #159): once a week per repository the helper reads the usage
// rollups and may suggest up to three changes, each a setting or a role's
// text, with the numbers behind it. Like recovery's case, the case holds
// only Mergepace's own numbers (no title, body, comment or log). The
// answer is data a person reads: it is checked here (fail closed: what
// isn't exactly a setting or role-text suggestion is dropped), kept
// waiting by helperuse.Keeper, and applied only by a person.

// TokenInstructions is the fixed text a helper gets with every token
// report case.
const TokenInstructions = `You help a team that runs coding agents spend fewer tokens.
Read the case: its numbers for the last weeks, by kind of agent and by role.
Suggest at most 3 changes. Each is either a setting change or a new text for one role, and carries the numbers that led to it.
Answer with JSON only, in this shape and nothing else:
{"suggestions":[
 {"kind":"setting","setting":"<setting name>","value":<new value>,"numbers":[{"label":"<what the number is>","value":<number>}]},
 {"kind":"role_text","role":"builder|reviewer|planner|improver","text":"<the role's new text>","numbers":[{"label":"<what the number is>","value":<number>}]}
]}
If nothing is worth changing, answer {"suggestions":[]}. Do not write links.`

// Limits of a token report.
const (
	// MaxTokenAnswerBytes is the most of a raw answer that is read.
	MaxTokenAnswerBytes = 64 << 10
	// MaxTokenRows is the most rows of each list a case carries.
	MaxTokenRows = 12
)

// TokenRow is one line of the usage numbers: a tier or a role, what it
// ran and what it cost. The name is Mergepace's own word (a tier or a
// role), never outside text.
type TokenRow struct {
	Name string
	// Merged is the pull requests merged (tiers) or the runs counted
	// (roles); Tokens the mean tokens per merged pull request (tiers) or
	// the total (roles); 0 with Known false: not known, never zero.
	Merged int
	Tokens float64
	Known  bool
	// Rounds is the mean review rounds per merged pull request (tiers).
	Rounds float64
}

// TokenFacts is what the token report reads about one repository: the
// usage rollups of the last weeks and nothing else.
type TokenFacts struct {
	Weeks int
	// Tiers are the merged pull requests by tier; Roles the runs by role.
	Tiers, Roles []TokenRow
	// EmptyRuns are runs that ended with no work done, GivenBack the tasks
	// given back or set aside without merging.
	EmptyRuns, GivenBack int
	// TotalTokens is all usage reported, ThrownAway the part of it thrown
	// away.
	TotalTokens, ThrownAway float64
}

// Empty reports whether f has nothing to read: no report is asked for.
func (f TokenFacts) Empty() bool { return len(f.Tiers) == 0 && len(f.Roles) == 0 && f.TotalTokens <= 0 }

func tokenRows(b *strings.Builder, title string, rows []TokenRow, unit string) {
	fmt.Fprintf(b, "\n%s:\n", title)
	if len(rows) == 0 {
		b.WriteString("- none\n")
		return
	}
	for i, r := range rows {
		if i == MaxTokenRows {
			fmt.Fprintf(b, "- and %d more\n", len(rows)-i)
			break
		}
		name := cleanToken(r.Name)
		if name == "" {
			name = "unknown"
		}
		tokens := "not known"
		if r.Known {
			tokens = fmt.Sprintf("%.0f", max(r.Tokens, 0))
		}
		fmt.Fprintf(b, "- %s: %d %s, %s tokens, %.1f review rounds\n", name, max(r.Merged, 0), unit, tokens, max(r.Rounds, 0))
	}
}

// TokenCase is the report's case as plain text for a helper: only the
// numbers of f.
func TokenCase(f TokenFacts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Usage of the last %d weeks\n", max(f.Weeks, 0))
	fmt.Fprintf(&b, "Tokens in all: %.0f, thrown away: %.0f\n", max(f.TotalTokens, 0), max(f.ThrownAway, 0))
	fmt.Fprintf(&b, "Runs that did nothing: %d\nTasks given back: %d\n", max(f.EmptyRuns, 0), max(f.GivenBack, 0))
	tokenRows(&b, "Merged pull requests by kind of agent (mean tokens per merged pull request)", f.Tiers, "merged")
	tokenRows(&b, "Runs by role (total tokens)", f.Roles, "runs")
	return b.String()
}

// tokenAnswer is the shape of the helper's answer. Anything else in it is
// ignored; a field of the wrong type fails the whole answer.
type tokenAnswer struct {
	Suggestions []struct {
		Kind    string             `json:"kind"`
		Setting string             `json:"setting"`
		Value   any                `json:"value"`
		Role    string             `json:"role"`
		Title   string             `json:"title"`
		Text    *string            `json:"text"`
		Numbers []helperuse.Number `json:"numbers"`
	} `json:"suggestions"`
}

// TokenRoles are the roles a role-text suggestion may name.
var TokenRoles = []string{"builder", "reviewer", "planner", "improver"}

// CheckTokenReport reads a helper's raw answer into at most
// helperuse.MaxPerRun changes, each passing helperuse.Check. validSetting
// says whether a setting and its value may be suggested (the caller's own
// list of settings, which also checks the value's kind); a suggestion for
// anything else, a role that isn't one of TokenRoles, a number that isn't
// finite, one with a link, or one that fails helperuse.Check is dropped.
// An answer that is too long, isn't the JSON asked for, or has more
// than helperuse.MaxPerRun suggestions gives none (fail closed).
func CheckTokenReport(raw string, validSetting func(setting string, value any) bool) []helperuse.Change {
	var a tokenAnswer
	if !readSuggestions(raw, &a) || len(a.Suggestions) > helperuse.MaxPerRun {
		return nil
	}
	var out []helperuse.Change
	for _, s := range a.Suggestions {
		c := helperuse.Change{Kind: helperuse.Kind(s.Kind), Numbers: s.Numbers}
		switch c.Kind {
		case helperuse.KindSetting:
			c.Setting, c.Value = strings.TrimSpace(s.Setting), s.Value
			if validSetting == nil || !validSetting(c.Setting, c.Value) {
				continue
			}
		case helperuse.KindRoleText:
			if s.Text == nil {
				continue
			}
			c.Role, c.Text = strings.ToLower(strings.TrimSpace(s.Role)), *s.Text
			if !containsString(TokenRoles, c.Role) {
				continue
			}
		default:
			continue
		}
		if suggestionOK(helperuse.TokenReport, c) {
			out = append(out, c)
		}
	}
	return out
}

// readSuggestions reads a helper's raw JSON answer into a; false when it is
// too long or isn't the JSON asked for. A fenced answer is read as the JSON
// inside it.
func readSuggestions(raw string, a *tokenAnswer) bool {
	if len(raw) > MaxTokenAnswerBytes || !utf8.ValidString(raw) {
		return false
	}
	raw = strings.TrimSpace(raw)
	if rest, ok := strings.CutPrefix(raw, "```"); ok {
		rest = strings.TrimPrefix(rest, "json")
		raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
	}
	return json.NewDecoder(strings.NewReader(raw)).Decode(a) == nil
}

// suggestionOK says whether c may be kept for use: finite numbers, no link
// and what helperuse.Check asks.
func suggestionOK(use helperuse.Use, c helperuse.Change) bool {
	return tokenNumbersOK(c.Numbers) && !tokenHasLink(c) && helperuse.Check(use, c) == nil
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// tokenNumbersOK says whether every number is a finite number.
func tokenNumbersOK(list []helperuse.Number) bool {
	for _, n := range list {
		if n.Value != n.Value || n.Value > 1e15 || n.Value < -1e15 {
			return false
		}
	}
	return true
}

// tokenHasLink says whether any text of c holds a link (the report is
// plain words; a link is the helper's own and never shown).
func tokenHasLink(c helperuse.Change) bool {
	texts := []string{c.Text, c.Role, c.Title}
	for _, n := range c.Numbers {
		texts = append(texts, n.Label)
	}
	for _, t := range texts {
		if urlRe.MatchString(t) || mdLinkRe.MatchString(t) {
			return true
		}
	}
	return false
}
