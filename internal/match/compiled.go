package match

import "strings"

// Matcher is one pattern read once, to match many paths: Match(p) is
// Glob(pattern, p), without reading the pattern again and, for patterns of
// up to maxFast segments, without allocating.
type Matcher struct {
	pattern string
	segs    []seg
	anys    uint64 // bit i set when segs[i] is "**" (patterns up to maxFast)
	folder  bool   // a path in a folder the pattern matches counts too (Covers)
}

// seg is one segment of a pattern.
type seg struct {
	kind segKind
	text string // what kind compares: the segment, or it without its one "*"
}

type segKind uint8

const (
	segOther   segKind = iota // any other wildcard: matchSeg
	segAny                    // "**": zero or more segments
	segLiteral                // no wildcard: matched with ==
	segSuffix                 // "*" then plain text ("*.go")
	segPrefix                 // plain text then "*" ("deploy*", and "*" alone)
)

// readSeg reads one segment of a pattern.
func readSeg(s string) seg {
	plain := func(s string) bool { return !strings.ContainsAny(s, `*?[]\`) }
	switch {
	case s == "**":
		return seg{segAny, s}
	case plain(s):
		return seg{segLiteral, s}
	case s[0] == '*' && len(s) > 1 && plain(s[1:]):
		return seg{segSuffix, s[1:]}
	case s[len(s)-1] == '*' && plain(s[:len(s)-1]):
		return seg{segPrefix, s[:len(s)-1]}
	}
	return seg{segOther, s}
}

// match reports whether the segment matches s, one segment of a path.
func (g *seg) match(s string) bool {
	switch g.kind {
	case segLiteral:
		return g.text == s
	case segSuffix:
		return strings.HasSuffix(s, g.text)
	case segPrefix:
		return strings.HasPrefix(s, g.text)
	}
	return matchSeg(g.text, s)
}

// maxFast is the most pattern segments (after "**" runs are collapsed) the
// allocation-free matcher handles; longer patterns go through glob.
const maxFast = 63

// Compile reads pattern once for matching many paths.
func Compile(pattern string) Matcher {
	pat := collapse(strings.Split(pattern, "/"))
	m := Matcher{pattern: pattern, segs: make([]seg, len(pat))}
	for i, s := range pat {
		m.segs[i] = readSeg(s)
		if m.segs[i].kind == segAny && i < 64 {
			m.anys |= 1 << i
		}
	}
	return m
}

// Pattern is the pattern m was compiled from.
func (m Matcher) Pattern() string { return m.pattern }

// Match reports whether p matches m's pattern, as Glob does (or Covers, for
// CompileFolder's).
func (m Matcher) Match(p string) bool {
	n := len(m.segs)
	if n > maxFast {
		return glob(m.pattern, p, false) || m.folder && glob(m.pattern+"/**", p, false)
	}
	// active has bit i set when pattern segments [0, i) matched the path
	// segments read so far. Each path segment moves every active state at
	// most one step: time is (pattern segments × path segments), like glob.
	active := m.closure(1)
	for start := 0; ; {
		end := strings.IndexByte(p[start:], '/')
		last := end < 0
		var s string
		if last {
			s = p[start:]
		} else {
			s = p[start : start+end]
		}
		var next uint64
		for i := 0; i < n && active>>i != 0; i++ {
			if active&(1<<i) == 0 {
				continue
			}
			if sg := &m.segs[i]; sg.kind == segAny {
				next |= 1 << i // "**" takes this segment and stays
			} else if sg.match(s) {
				next |= 1 << (i + 1)
			}
		}
		active = m.closure(next)
		if active == 0 || last || m.folder && active&(1<<n) != 0 {
			break
		}
		start += end + 1
	}
	return active&(1<<n) != 0
}

// closure adds to active every state reached by "**" matching zero
// segments. One step is enough: runs of "**" are collapsed.
func (m Matcher) closure(active uint64) uint64 { return active | (active&m.anys)<<1 }

// Set is many patterns read once.
type Set []Matcher

// CompileSet compiles each of patterns.
func CompileSet(patterns []string) Set {
	s := make(Set, len(patterns))
	for i, p := range patterns {
		s[i] = Compile(p)
	}
	return s
}

// Any reports whether p matches at least one pattern of s, as Any does.
func (s Set) Any(p string) bool {
	for i := range s {
		if s[i].Match(p) {
			return true
		}
	}
	return false
}
