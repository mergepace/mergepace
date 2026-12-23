package message

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The limits of the design ("Writing rules", "Formats").
const (
	maxTitle        = 60 // a check's or an issue's title
	maxSentence     = 20 // words in a sentence
	maxNeedsTitle   = 6  // words in a Needs-you title
	maxNeedsLine    = 12 // words in a Needs-you line
	maxSubject      = 70 // an email subject
	maxCommentWords = 60 // a comment, outside the fold
)

// notWords are the words the design says not to use outside the fold
// ("Words", "Writing rules"). A match is a whole word.
var notWords = regexp.MustCompile(`\b(CI|claim|claims|Paths|head|launcher|tier|code host|please|sorry|oops|successfully|invalid|just now|simply)\b|(?i:\b(please|sorry|oops|successfully|invalid|just now|simply)\b)|!`)

var (
	foldRe    = regexp.MustCompile(`(?s)<details>.*?</details>`)
	tagRe     = regexp.MustCompile(`<[^>]*>`)
	linkRe    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	addrRe    = regexp.MustCompile(`https?://`)
	mentionRe = regexp.MustCompile(`@[\p{L}\p{N}_]`)
	factRe    = regexp.MustCompile(`(?m)^- [✓✗!] `)
	codeRe    = regexp.MustCompile("`[^`]*`")
	sentRe    = regexp.MustCompile(`[^.?:]+[.?:]?`)
)

// KnownWords are catalogue messages that still break a rule, by entry name,
// with the problem as Problems writes it. Words still to be fixed sit here;
// this list only shrinks: a line that no longer applies fails the test, so
// the pull request that fixes the wording removes it.
var KnownWords = map[string][]string{}

// Problems lists what an entry breaks, in every place it appears: title and
// sentence lengths, the "Not" words outside the fold, a next step on every
// state but the finished ones, no bare address, no "@" that could notify.
func Problems(e Entry) []string {
	var out []string
	bad := func(p Place, format string, args ...any) {
		out = append(out, fmt.Sprintf("%s: %s", p, fmt.Sprintf(format, args...)))
	}
	m := e.Message
	if m.What == "" && m.Why == "" && m.Next == "" {
		out = append(out, "nothing to say")
	}
	if !m.State.Finished() && m.Next == "" {
		out = append(out, "no next step: say who does what next, or \"Nothing to do\"")
	}
	for _, p := range e.Places {
		r := Render(p, m)
		if p == PlaceEmail {
			r = Email(m, e.Reason)
		}
		if p == PlaceCheck || p == PlaceIssue {
			if n := utf8.RuneCountInString(r.Title); n > maxTitle {
				bad(p, "title is %d characters, at most %d", n, maxTitle)
			}
			if strings.HasSuffix(r.Title, ".") {
				bad(p, "title ends with a full stop")
			}
		}
		if p == PlaceNeedsYou {
			if n := len(strings.Fields(r.Title)); n > maxNeedsTitle {
				bad(p, "title is %d words, at most %d", n, maxNeedsTitle)
			}
			if n := len(strings.Fields(r.Body)); n > maxNeedsLine {
				bad(p, "line is %d words, at most %d", n, maxNeedsLine)
			}
		}
		if p == PlaceNotification && utf8.RuneCountInString(r.Body) > maxNotification {
			bad(p, "notification is over %d characters", maxNotification)
		}
		if p == PlaceEmail && utf8.RuneCountInString(r.Title) > maxSubject {
			bad(p, "subject is over %d characters", maxSubject)
		}
		// Outside the fold: no engineer words, no bare address, no mention.
		text := foldRe.ReplaceAllString(r.Title+"\n"+r.Body, "")
		plain := tagRe.ReplaceAllString(linkRe.ReplaceAllString(text, "$1"), "")
		plain = codeRe.ReplaceAllString(factRe.ReplaceAllString(plain, "- "), "")
		if w := notWords.FindString(plain); w != "" {
			bad(p, "uses %q outside the fold", w)
		}
		if p != PlaceEmail && addrRe.MatchString(plain) {
			bad(p, "has a bare address: put it in a link with words")
		}
		if mentionRe.MatchString(text) {
			bad(p, "has an @ that could notify someone")
		}
		for _, s := range sentRe.FindAllString(plain, -1) {
			if n := len(strings.Fields(s)); n > maxSentence {
				bad(p, "a sentence is %d words, at most %d: %q", n, maxSentence, strings.TrimSpace(s))
			}
		}
		if p == PlaceComment {
			if n := len(strings.Fields(plain)); n > maxCommentWords {
				bad(p, "comment is %d words outside the fold, at most %d", n, maxCommentWords)
			}
		}
	}
	return out
}
