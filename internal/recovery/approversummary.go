package recovery

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The approver summary (docs/design/recovery/README.md, "Other uses of the
// helper"): five short lines for the person who must approve a pull
// request. Like recovery's case, it holds only Mergepace's own facts and
// the helper's answer is a suggestion shown as plain text. It never
// approves, and nothing in it is read as a decision.

// ApproverInstructions is the fixed text a helper gets with every summary
// case.
const ApproverInstructions = `You help a person decide whether to approve a pull request.
Read the case: its size, the files it changes, its checks, its merge rule, its risk and its review rounds.
Write at most five short lines, one fact or one thing to look at per line, in plain words.
Do not approve, reject or tell the person what to decide. Do not write links.
Answer with plain text only: one line per line, nothing else.`

// Limits of an approver summary.
const (
	// MaxSummaryLines is the most lines a summary shows.
	MaxSummaryLines = 5
	// MaxSummaryLineRunes is the most of one line that is kept.
	MaxSummaryLineRunes = 160
	// MaxSummaryAnswerBytes is the most of a raw answer that is read.
	MaxSummaryAnswerBytes = 4000
	// MaxSummaryFiles is the most changed files a case lists; the rest are
	// counted.
	MaxSummaryFiles = 30
	// MaxSummaryChecks is the most checks a case lists.
	MaxSummaryChecks = 30
)

// ApproverCheck is one check that ran, by its name, and whether it
// passed.
type ApproverCheck struct {
	Name   string
	Passed bool
}

// ApproverFacts is what Mergepace knows about a pull request that waits
// for a person's approval. It holds no title, body, comment or diff.
type ApproverFacts struct {
	PR   int
	Head string // the commit; part of the key, never sent to the helper
	// Files are the changed files' paths; Partial: the code host listed
	// fewer than it changes.
	Files   []string
	Partial bool
	// Added and Deleted are its lines in all, as saved with the decision;
	// there are no counts for each file.
	Added, Deleted int
	// Checks are the checks that ran on Head.
	Checks []ApproverCheck
	// Rule is the merge rule that waits for the person, as a plain token
	// (for example "needs_person"); Risk is "high" (a file or an alert the
	// rules watch closely) or "normal".
	Rule, Risk string
	// Rounds is how many times reviewers sent it back; negative when that
	// isn't known.
	Rounds int
}

// ApproverKey is the key a summary is made once for: the pull request
// and its head. A new push is a new key.
func ApproverKey(f ApproverFacts) string {
	return fmt.Sprintf("%d@%s", f.PR, f.Head)
}

// pathRe is the only shape of path a case carries. A file name is outside
// text (anyone who can push chooses it), so any other is left out.
var pathRe = regexp.MustCompile(`^[A-Za-z0-9._/+@-]{1,120}$`)

// checkNameRe is the only shape of check name a case carries.
var checkNameRe = regexp.MustCompile(`^[A-Za-z0-9._/ +()-]{1,60}$`)

// ApproverCase is the summary's case as plain text for a helper. It lists
// only cleaned facts, cut to MaxSummaryFiles and MaxSummaryChecks.
func ApproverCase(f ApproverFacts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Pull request #%d\n", max(f.PR, 0))
	least := ""
	if f.Partial {
		least = "at least "
	}
	fmt.Fprintf(&b, "Changes: %s%d files, %d lines added, %d lines deleted\n", least, len(f.Files), max(f.Added, 0), max(f.Deleted, 0))
	b.WriteString("\nFiles:\n")
	shown, odd := 0, 0
	for _, x := range f.Files {
		if !pathRe.MatchString(x) {
			odd++
			continue
		}
		if shown == MaxSummaryFiles {
			continue
		}
		shown++
		fmt.Fprintf(&b, "- %s\n", x)
	}
	if shown == 0 {
		b.WriteString("- none listed\n")
	}
	if rest := len(f.Files) - odd - shown; rest > 0 {
		fmt.Fprintf(&b, "- and %d more files\n", rest)
	}
	if odd > 0 {
		fmt.Fprintf(&b, "- %d files with unusual names\n", odd)
	}
	b.WriteString("\nChecks:\n")
	listed, passed, failed := 0, 0, 0
	for _, c := range f.Checks {
		if c.Passed {
			passed++
		} else {
			failed++
		}
		if listed < MaxSummaryChecks && checkNameRe.MatchString(c.Name) {
			listed++
			word := "failed"
			if c.Passed {
				word = "passed"
			}
			fmt.Fprintf(&b, "- %s: %s\n", c.Name, word)
		}
	}
	fmt.Fprintf(&b, "- %d passed, %d failed\n", passed, failed)
	rule, risk := cleanToken(f.Rule), cleanToken(f.Risk)
	if rule == "" {
		rule = "unknown"
	}
	if risk == "" {
		risk = "unknown"
	}
	rounds := "unknown"
	if f.Rounds >= 0 {
		rounds = strconv.Itoa(f.Rounds)
	}
	fmt.Fprintf(&b, "\nMerge rule waiting: %s\nRisk: %s\nReview rounds: %s\n", rule, risk, rounds)
	return b.String()
}

var (
	mdLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	urlRe    = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://\S*|\bwww\.\S*`)
	listRe   = regexp.MustCompile(`^(?:[-*•]|\d{1,2}[.)])\s+`)
)

// CheckSummary reads a helper's raw answer: at most MaxSummaryLines
// plain lines, each cut to MaxSummaryLineRunes. Control characters
// become spaces, list marks and links are removed, so a page that
// escapes the lines shows no link. Too long an answer, or one with no
// line left, gives nil: the page then shows no summary (fail closed).
// The lines are display text only and never read as facts.
func CheckSummary(raw string) []string {
	if len(raw) > MaxSummaryAnswerBytes || !utf8.ValidString(raw) {
		return nil
	}
	var out []string
	for _, l := range strings.Split(raw, "\n") {
		l = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, l)
		l = strings.Join(strings.Fields(urlRe.ReplaceAllString(mdLinkRe.ReplaceAllString(l, "$1"), "")), " ")
		l = strings.TrimSpace(listRe.ReplaceAllString(l, ""))
		if l == "" {
			continue
		}
		if utf8.RuneCountInString(l) > MaxSummaryLineRunes {
			r := []rune(l)
			l = strings.TrimSpace(string(r[:MaxSummaryLineRunes-1])) + "…"
		}
		if len(out) == MaxSummaryLines {
			return nil // more than five lines: not what was asked
		}
		out = append(out, l)
	}
	return out
}
