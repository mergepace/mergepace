package taskhelp

import "testing"

func TestParseForPerson(t *testing.T) {
	t.Parallel()
	held := map[string]string{
		"plain":            "Paths: a.go\nFor: a person\n",
		"any case":         "for: A Person",
		"list marker":      "- For: a person",
		"bold":             "**For:** a person",
		"crlf":             "x\r\nFor: a person\r\n",
		"after code block": "```\nx\n```\nFor: a person",
	}
	free := map[string]string{
		"other value":      "For: a builder",
		"more words":       "For: a person to review it",
		"in a sentence":    "This is meant For: a person.",
		"in a code block":  "```\nFor: a person\n```\n",
		"in a tilde block": "~~~\nFor: a person\n~~~\n",
		"none":             "Paths: a.go",
	}
	check := func(cases map[string]string, want bool) {
		for name, text := range cases {
			if ParseForPerson(text) != want {
				t.Errorf("%s: want %v", name, want)
			}
		}
	}
	check(held, true)
	check(free, false)
}
