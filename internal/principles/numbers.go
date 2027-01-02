package principles

import (
	"regexp"
	"strconv"
	"strings"
)

// Count is how many numbers of a check's own kind (lines for max_lines,
// files for max_files) a rule's words hold.
type Count int

const (
	// NoNumber: the words hold no number of that kind.
	NoNumber Count = iota
	// OneNumber: they hold exactly one, so it is the one the words mean.
	OneNumber
	// SeveralNumbers: they hold different ones, so no one can be picked.
	SeveralNumbers
)

// numberWords finds "400 lines", "400 changed lines", "20 files", "1,000
// lines" and "50-line": a number, at most one word, then the unit.
var numberWords = regexp.MustCompile(`(?i)\b(\d{1,3}(?:,\d{3})+|\d+)(?:\s+|-)(?:[a-z]+\s+)?(lines?|files?)\b`)

// unitOf is the unit a kind counts, "" for a kind without a number.
func unitOf(k Kind) string {
	switch k {
	case MaxLines:
		return "line"
	case MaxFiles:
		return "file"
	}
	return ""
}

// NumberIn reads the number a rule's words give for a check of kind k, from
// the words only. With one number (the same one said twice counts as one)
// it returns it and OneNumber; with none NoNumber; with different ones
// SeveralNumbers and 0. A kind without a number always answers NoNumber.
func NumberIn(text string, k Kind) (n int, c Count) {
	unit := unitOf(k)
	if unit == "" {
		return 0, NoNumber
	}
	for _, m := range numberWords.FindAllStringSubmatch(text, -1) {
		if strings.TrimSuffix(strings.ToLower(m[2]), "s") != unit {
			continue
		}
		v, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
		if err != nil || v < 1 || v > maxCount {
			return 0, SeveralNumbers // can't be read as a count: never guess
		}
		switch {
		case c == NoNumber:
			n, c = v, OneNumber
		case v != n:
			return 0, SeveralNumbers
		}
	}
	return n, c
}

// Unit says a count of k in words: "400 lines", "1 file". "" for a kind
// without a number.
func Unit(k Kind, n int) string {
	u := unitOf(k)
	if u == "" {
		return ""
	}
	if n != 1 {
		u += "s"
	}
	return strconv.Itoa(n) + " " + u
}

// NumberAsk says whether saving a rule's new words should ask about its
// check's number: the words now give one number of the check's kind that
// they didn't give before and that isn't the check's (so 400 stays 400 when
// someone edits the title, or the words never said it). Then n is that
// number. sentMax is the number the form sent for the check; when it is no
// longer the saved one, the person changed it themselves and nothing is asked.
func NumberAsk(saved *Check, oldText, newText string, sentMax int) (n int, ask bool) {
	if saved == nil || unitOf(saved.Kind) == "" || sentMax != saved.Max {
		return 0, false
	}
	n, c := NumberIn(newText, saved.Kind)
	if c != OneNumber || n == saved.Max {
		return 0, false
	}
	if was, wc := NumberIn(oldText, saved.Kind); wc == OneNumber && was == n {
		return 0, false
	}
	return n, true
}

// NumberAskWords is the question NumberAsk leads to: "Mergepace still checks
// 400 lines. Check 50 too?"
func NumberAskWords(saved *Check, n int) string {
	if saved == nil {
		return ""
	}
	return "Mergepace still checks " + Unit(saved.Kind, saved.Max) + ". Check " + strconv.Itoa(n) + " too?"
}
