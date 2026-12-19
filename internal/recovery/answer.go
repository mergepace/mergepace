package recovery

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Sure is how sure a helper says it is.
type Sure string

const (
	SureHigh   Sure = "high"
	SureMedium Sure = "medium"
	SureLow    Sure = "low"
)

// Checked is a helper's answer after Check. When OK is false the answer
// was refused and Action is AskPerson; Refused says why, in plain words,
// for the record (never shown as the cause).
type Checked struct {
	OK      bool
	Action  Action
	Target  string
	Cause   string // plain text, cut to MaxCauseRunes; display only
	Sure    Sure
	Refused string
}

type answer struct {
	Cause  *string `json:"cause"`
	Action *string `json:"action"`
	Target *string `json:"target"`
	Sure   *string `json:"sure"`
}

// Check reads a helper's raw answer against the case. Only the action, the
// target and sure are read as facts, and only when the action and target
// are a pair the case listed; the cause is kept as display text. Anything
// else (not one JSON object, unknown fields, a missing field, an action or
// target the case didn't list, too long) becomes ask_person: fail closed.
func Check(c Case, raw string) Checked {
	refuse := func(why string) Checked { return Checked{Action: AskPerson, Sure: SureLow, Refused: why} }
	if len(raw) > MaxAnswerBytes {
		return refuse("the answer was too long")
	}
	body := strings.TrimSpace(raw)
	// One fenced block is accepted, as models often add one.
	if rest, ok := strings.CutPrefix(body, "```"); ok {
		rest = strings.TrimPrefix(rest, "json")
		inner, after, ok := strings.Cut(rest, "```")
		if !ok || strings.TrimSpace(after) != "" {
			return refuse("the answer wasn't one JSON object")
		}
		body = strings.TrimSpace(inner)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(body)))
	dec.DisallowUnknownFields()
	var a answer
	if err := dec.Decode(&a); err != nil {
		return refuse("the answer wasn't one JSON object with cause, action, target and sure")
	}
	if dec.More() {
		return refuse("the answer had more than one JSON object")
	}
	if a.Cause == nil || a.Action == nil || a.Sure == nil {
		return refuse("the answer left out cause, action or sure")
	}
	out := Checked{Cause: cleanCause(*a.Cause)}
	switch Sure(*a.Sure) {
	case SureHigh, SureMedium, SureLow:
		out.Sure = Sure(*a.Sure)
	default:
		return withCause(refuse("sure wasn't high, medium or low"), out.Cause)
	}
	target := ""
	if a.Target != nil {
		target = *a.Target
	}
	act := Action(*a.Action)
	if act == AskPerson {
		out.OK, out.Action = true, AskPerson
		return out
	}
	for _, cand := range c.Actions {
		if cand.Action == act && cand.Target == target && cand.Target != "" {
			out.OK, out.Action, out.Target = true, act, target
			return out
		}
	}
	return withCause(refuse("the action and target weren't one of the case's"), out.Cause)
}

func withCause(c Checked, cause string) Checked {
	c.Cause = cause
	return c
}

// cleanCause keeps a cause as one plain line: control characters and
// line breaks become spaces, runs of spaces become one, and it is cut to
// MaxCauseRunes. It is never read as a fact; pages escape it and make no
// links from it.
func cleanCause(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxCauseRunes {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:MaxCauseRunes-1])) + "…"
	}
	return s
}
