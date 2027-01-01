package agentname

import "strings"

// maxProgram is the longest program name Shown keeps.
const maxProgram = 24

// Program is the name of the program an agent runs ("Codex", "Claude
// Code"), cut from text a worker or a sign-in sent. That text is from
// outside: it is shortened to plain words (letters, digits, space, "." and
// "-"), at most 24 characters, and is empty when nothing plain is left. It is
// for showing only: no rule, limit or approval may read it.
func Program(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '_':
			b.WriteByte(' ')
		default:
			return ""
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if len(s) > maxProgram {
		s = strings.TrimSpace(s[:maxProgram])
	}
	return s
}

// Shown is how a page says which agent did the work: "Codex (alice)",
// "Codex on build-1 (alice)". program is the program's name (Program cuts
// it), host the machine it runs on and owner the person it works for; any of
// them may be empty. With no known program it is "", so the caller shows
// the agent's name as before.
func Shown(program, host, owner string) string {
	p := Program(program)
	if p == "" {
		return ""
	}
	if h := Program(host); h != "" {
		p += " on " + h
	}
	if o := Program(owner); o != "" {
		p += " (" + o + ")"
	}
	return p
}
