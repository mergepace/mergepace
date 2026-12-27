package launcher

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

// MaxRefusalReason is the longest platform reason kept, in characters.
const MaxRefusalReason = 80

// RefusalReason reads the platform's own reason from the body of a refused
// start: a short "error" code or message in a JSON answer ({"error":"x"},
// {"error":{"type":"x"}} or {"error":{"message":"x"}}). The body is outside
// text, shown as data and never followed. Only letters, digits, spaces and
// _ - . : are kept, at most MaxRefusalReason characters; "" when the body
// isn't JSON or has nothing readable, so the caller shows its usual line.
func RefusalReason(body []byte) string {
	var v struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil || len(v.Error) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Error, &s) != nil {
		var o struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(v.Error, &o) != nil {
			return ""
		}
		for _, c := range []string{o.Type, o.Code, o.Message} {
			if r := cleanRefusal(c); r != "" {
				return r
			}
		}
		return ""
	}
	return cleanRefusal(s)
}

func cleanRefusal(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '_' || r == '-' || r == '.' || r == ':':
			return r
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > MaxRefusalReason {
		s = strings.TrimSpace(string(rs[:MaxRefusalReason]))
	}
	return s
}

// RefusedLine is "<who> answered <code>." with the platform's reason in
// brackets when the body has one: "Claude Code answered 500 (overloaded_error)."
func RefusedLine(who string, code int, body []byte) string {
	line := who + " answered " + strconv.Itoa(code)
	if r := RefusalReason(body); r != "" {
		line += " (" + r + ")"
	}
	return line + "."
}
