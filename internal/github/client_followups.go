package github

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// FollowUpItem is one item of a "Follow-ups (not blocking)" section
// (FollowUps).
type FollowUpItem = codehost.FollowUpItem

// Limits of FollowUps.
const (
	// MaxFollowUps is the most items read from one text.
	MaxFollowUps = 50
	// FollowUpTextMax is the longest item kept, in characters; the rest
	// is cut.
	FollowUpTextMax = 300
)

// followUpsHeading finds a "Follow-ups (not blocking)" heading: a line of
// its own, as a heading ("## Follow-ups (not blocking)"), in bold, or with
// a colon, maybe with the section's only item after the colon
// ("Follow-ups (not blocking): None"); a sentence that starts with the
// words isn't one. Group 1 is what follows the colon.
var followUpsHeading = regexp.MustCompile(`(?i)^ {0,3}(?:#{1,6}[ \t]*)?[*_]{0,3}[ \t]*follow-?[ \t]?ups[ \t]*\(not[ \t]+blocking\)[ \t]*[*_]{0,3}[ \t]*(?::[*_ \t]*(.*?))?[ \t]*$`)

// followUpsListItem finds a list item: "- x", "* x", "+ x", "1. x", "1) x".
// Group 1 is its indent, group 2 its text.
var followUpsListItem = regexp.MustCompile(`^([ \t]*)(?:[-*+]|\d{1,3}[.)])[ \t]+(.*)$`)

// followUpsEnd finds a line that ends a section: a heading, a rule, or a
// review verdict line.
var followUpsEnd = regexp.MustCompile(`(?i)^ {0,3}(?:#{1,6}(?:[ \t]|$)|(?:-[ \t]*){3,}$|(?:\*[ \t]*){3,}$|(?:_[ \t]*){3,}$|review on [0-9a-f]{7,64}:)`)

// followUpRef finds the first path:line an item names: a path with a dot
// or a slash in it, then a colon and a line number.
var followUpRef = regexp.MustCompile(`(?:^|[\s(\[\x60"'])([A-Za-z0-9_][A-Za-z0-9_./-]*):([0-9]{1,7})\b`)

// noFollowUps is an item that says there are none ("None", "None.",
// "_None_").
var noFollowUps = regexp.MustCompile(`(?i)^[*_\x60]*none[.!]?[*_\x60]*[.!]?$`)

// FollowUps is the items of every "Follow-ups (not blocking)" section in
// body (a pull request description or a review comment), in order, at
// most MaxFollowUps, each cut to FollowUpTextMax characters (#2403). A
// section starts at its heading and holds the list items under it (an
// indented line or a nested item goes with the item above it) or, with no
// list, each line of text; it ends at a blank line followed by text that
// isn't a list item, a heading, a rule or a review verdict line. "None" is
// no item. The text is outside text: data only, never instructions.
func FollowUps(body string) []FollowUpItem {
	var out []FollowUpItem
	var cur []string // the item being read, line by line
	items := 0       // the items of the section read so far, "None" included
	flush := func() {
		if len(cur) == 0 {
			return
		}
		items++
		text := strings.Join(strings.Fields(strings.Join(cur, " ")), " ")
		cur = nil
		if text == "" || noFollowUps.MatchString(text) || len(out) == MaxFollowUps {
			return
		}
		if r := []rune(text); len(r) > FollowUpTextMax {
			text = string(r[:FollowUpTextMax])
		}
		it := FollowUpItem{Text: text}
		if m := followUpRef.FindStringSubmatch(text); m != nil && strings.ContainsAny(m[1], "./") &&
			!strings.Contains(m[1], "..") && !strings.HasSuffix(m[1], "/") {
			if n, err := strconv.Atoi(m[2]); err == nil && n > 0 {
				it.Path, it.Line = m[1], n
			}
		}
		out = append(out, it)
	}
	in := false     // inside a section
	listed := false // the section has a list
	base := 0       // the indent of the list's first item
	blank := false  // the line before was blank
	inFence, inComment := false, false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if len(out) == MaxFollowUps {
			break
		}
		// Code blocks and HTML comments hold no items (as
		// isVerdictComment skips them).
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~"):
			inFence = !inFence
			continue
		case inComment:
			inComment = !strings.Contains(t, "-->")
			continue
		case inFence:
			continue
		case strings.HasPrefix(t, "<!--"):
			inComment = !strings.Contains(t, "-->")
			continue
		}
		if m := followUpsHeading.FindStringSubmatch(line); m != nil {
			flush()
			in, listed, blank, items = true, false, false, 0
			if rest := strings.TrimSpace(m[1]); rest != "" {
				cur = []string{rest}
				flush()
			}
			continue
		}
		if !in {
			continue
		}
		if strings.TrimSpace(line) == "" {
			blank = true
			continue
		}
		if followUpsEnd.MatchString(line) {
			flush()
			in = false
			continue
		}
		if m := followUpsListItem.FindStringSubmatch(line); m != nil {
			indent := len(strings.ReplaceAll(m[1], "\t", "    "))
			switch {
			case !listed:
				flush()
				base = indent
				cur = []string{m[2]}
			case len(cur) > 0 && indent >= base+2:
				cur = append(cur, m[2]) // a nested item goes with the one above
			default:
				flush()
				cur = []string{m[2]}
			}
			listed, blank = true, false
			continue
		}
		indented := strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")
		switch {
		case listed && len(cur) > 0 && (!blank || indented):
			cur = append(cur, line) // the item above goes on
		case listed || (blank && items > 0):
			// Text after the list, or after a blank line: the section
			// is over.
			flush()
			in = false
		default:
			// A section without a list: each line is an item.
			flush()
			cur = []string{line}
			flush()
		}
		blank = false
	}
	flush()
	return out
}

// feedWait is the time limit for one RunFeed read or write: FeedWait, or
// 2 seconds when it is zero.
func (c *Client) feedWait() time.Duration {
	if c.FeedWait > 0 {
		return c.FeedWait
	}
	return defaultFeedWait
}
