package taskhelp

import "testing"

func TestParseForPerson(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"plain", "Paths: a.go\nFor: a person\n", true},
		{"any case", "for: A Person", true},
		{"list marker", "- For: a person", true},
		{"bold", "**For:** a person", true},
		{"crlf", "x\r\nFor: a person\r\n", true},
		{"other value", "For: a builder", false},
		{"more words", "For: a person to review it", false},
		{"in a sentence", "This is meant For: a person.", false},
		{"in a code block", "```\nFor: a person\n```\n", false},
		{"in a tilde block", "~~~\nFor: a person\n~~~\n", false},
		{"after a code block", "```\nx\n```\nFor: a person", true},
		{"none", "Paths: a.go", false},
	} {
		if got := ParseForPerson(c.text); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
