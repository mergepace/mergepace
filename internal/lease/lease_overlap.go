package lease

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/match"
)

// Overlap reports whether two path patterns could touch the same file.
// Patterns may be plain paths or globs ("api/**", "*.go"). A plain path also
// covers everything under it, so "backend/users" overlaps
// "backend/users/x.go". When both are globs it errs on the side of "yes" if
// one directory contains the other, except for two globs without "**" in
// the same plain folder ("docs/guide/whats-new/????-??-??-281-*.md" and
// "docs/guide/whats-new/????-??-??-2637-*.md"): those overlap exactly when
// some file name matches both (#2644). A source file also covers its own
// test file (match.TestFilesOf: "a/x.go" overlaps "a/x_test.go" and
// "a/*_test.go"), so a task's tests stay free for it (#1149); the paths a
// claim stores don't change, so the merge rules' paths check doesn't either.
// A name in square brackets ("app/[slug]") is a name here, not a class of
// letters (match.Wild), so two dynamic pages don't overlap (#1770).
func Overlap(a, b string) bool {
	if overlap(a, b) {
		return true
	}
	for _, t := range match.TestFilesOf(a) {
		if overlap(t, b) {
			return true
		}
	}
	for _, t := range match.TestFilesOf(b) {
		if overlap(a, t) {
			return true
		}
	}
	return false
}

// overlap is Overlap without the test files.
func overlap(a, b string) bool {
	da, db := looksDir(a), looksDir(b)
	a, b = strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/")
	wa, wb := hasWild(a), hasWild(b)
	switch {
	case !wa && !wb:
		return a == b || strings.HasPrefix(b, a+"/") || strings.HasPrefix(a, b+"/") || classHolds(a, b) || classHolds(b, a)
	case wa && !wb:
		return plainVsGlob(b, a, db)
	case !wa && wb:
		return plainVsGlob(a, b, da)
	default:
		if a == b {
			return true
		}
		if _, exact, ok := sameFolderNames(a, b); ok {
			return exact
		}
		pa, pb := FixedPrefix(a), FixedPrefix(b)
		return nested(pa, pb) || nested(pb, pa)
	}
}

// classHolds reports whether a, a path with a name in square brackets, holds
// b when the brackets are read as a class of letters: what a claim on a
// covers (events.Covers), which also clashes here.
func classHolds(a, b string) bool {
	return strings.Contains(a, "[") && (match.Glob(a, b) || match.Glob(a+"/**", b))
}

// OverlapAny returns the pairs (one from each list) that overlap.
func OverlapAny(as, bs []string) []string {
	var hits []string
	for _, a := range as {
		for _, b := range bs {
			if Overlap(a, b) {
				if a == b {
					hits = append(hits, a)
				} else {
					hits = append(hits, a+" ↔ "+b)
				}
			}
		}
	}
	return hits
}

// plainVsGlob: the plain path is a file the glob matches, or a folder that
// holds something the glob could match.
func plainVsGlob(plain, glob string, dir bool) bool {
	if match.Glob(glob, plain) {
		return true
	}
	if dir {
		return match.Within(glob, plain)
	}
	// A file can still sit where the glob's fixed start names a folder below.
	return nested(FixedPrefix(glob), strings.Split(plain, "/"))
}

// looksDir guesses whether a plain path names a folder: it ends in "/" or
// its last part has no extension ("docs", "web/src"). Files such as
// "Makefile" are guessed as folders too, which can only add a wait, never
// hide a clash.
func looksDir(p string) bool {
	if strings.HasSuffix(p, "/") {
		return true
	}
	last := p[strings.LastIndex(p, "/")+1:]
	return !strings.Contains(last, ".")
}

func hasWild(p string) bool { return match.Wild(p) }

// FixedPrefix returns the directory segments before the first wildcard.
func FixedPrefix(p string) []string {
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if hasWild(seg) {
			break
		}
		out = append(out, seg)
	}
	return out
}

// nested reports whether directory a is inside (or equal to) directory b.
func nested(a, b []string) bool {
	if len(b) > len(a) {
		return false
	}
	for i := range b {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sameFolderNames decides two globs that name files in the same plain
// folder ("docs/*-281-*.md" and "docs/*-2637-*.md"): no "**", the same
// folder part without wildcards, and a last part that both read as
// match.Glob does (path.Match: "*", "?", "\\" and character classes). ok is
// false otherwise, and the caller keeps its own answer. When ok, overlap
// says exactly whether some file name matches both last parts, and name is
// one such name (it may hold a rune a real name can't, see intersect). A
// glob that names a file directly in the folder only reaches files in it
// and below the folders it names, so two such globs share a file only if
// they share a name in the folder.
func sameFolderNames(a, b string) (name string, overlap, ok bool) {
	ia, ib := strings.LastIndex(a, "/"), strings.LastIndex(b, "/")
	if a[:ia+1] != b[:ib+1] || hasWild(a[:ia+1]) || strings.Contains(a, "**") || strings.Contains(b, "**") {
		return "", false, false
	}
	ta, errA := segTokens(a[ia+1:])
	tb, errB := segTokens(b[ib+1:])
	if errA != nil || errB != nil {
		return "", false, false
	}
	name, overlap = intersect(ta, tb)
	return name, overlap, true
}

// runeSet is a set of runes: those in the ranges, or with neg those not in
// them. '/' is never in it: no part of a path holds one.
type runeSet struct {
	neg    bool
	ranges [][2]rune
	// one, when set, is the only rune in the set (ranges and neg unused),
	// so a glob's plain letters need no slice each.
	one    rune
	hasOne bool
}

func (r runeSet) has(c rune) bool {
	if c == '/' || c < 0 || c > utf8.MaxRune {
		return false
	}
	if r.hasOne {
		return c == r.one
	}
	in := false
	for _, g := range r.ranges {
		if g[0] <= c && c <= g[1] {
			in = true
			break
		}
	}
	return in != r.neg
}

// common returns a rune in both sets, if there is one. Whether a rune is in
// either set only changes at a range's ends, so the first rune of each
// stretch where neither changes is enough to try, and the one after it for
// when that first rune is '/'. A rune it returns may be one no UTF-8 name
// can hold (a surrogate half): that can only call two sets overlapping when
// they don't, never the other way round.
func common(x, y runeSet) (rune, bool) {
	try := func(c rune) bool { return x.has(c) && y.has(c) }
	for _, c := range [...]rune{0, 1, utf8.MaxRune} {
		if try(c) {
			return c, true
		}
	}
	for _, s := range [...]runeSet{x, y} {
		if s.hasOne && try(s.one) {
			return s.one, true
		}
		for _, g := range s.ranges {
			for _, c := range [...]rune{g[0], g[0] + 1, g[1] + 1, g[1] + 2} {
				if try(c) {
					return c, true
				}
			}
		}
	}
	return 0, false
}

// segToken is one part of a glob's last part: "*" (star), or one rune from
// set.
type segToken struct {
	star bool
	set  runeSet
}

var errGlob = errors.New("glob part not read")

// segTokens reads one part of a path (no "/") the way path.Match does. It
// refuses what path.Match refuses, and text that isn't UTF-8 (path.Match
// compares such text byte by byte), so the caller keeps its own answer.
func segTokens(p string) ([]segToken, error) {
	if !utf8.ValidString(p) {
		return nil, errGlob
	}
	out := make([]segToken, 0, len(p))
	for p != "" {
		switch p[0] {
		case '*':
			out = append(out, segToken{star: true})
			p = p[1:]
		case '?':
			out = append(out, segToken{set: runeSet{neg: true}})
			p = p[1:]
		case '[':
			p = p[1:]
			var set runeSet
			if p != "" && p[0] == '^' {
				set.neg = true
				p = p[1:]
			}
			for {
				if p != "" && p[0] == ']' && len(set.ranges) > 0 {
					p = p[1:]
					break
				}
				lo, rest, err := classRune(p)
				if err != nil {
					return nil, err
				}
				hi := lo
				if rest[0] == '-' {
					if hi, rest, err = classRune(rest[1:]); err != nil {
						return nil, err
					}
				}
				set.ranges = append(set.ranges, [2]rune{lo, hi})
				p = rest
			}
			out = append(out, segToken{set: set})
		default:
			if p[0] == '\\' {
				p = p[1:]
				if p == "" {
					return nil, errGlob
				}
			}
			r, n := utf8.DecodeRuneInString(p)
			out = append(out, segToken{set: runeSet{one: r, hasOne: true}})
			p = p[n:]
		}
	}
	return out, nil
}

// classRune reads one rune of a character class, as path.Match's getEsc:
// never a bare "-" or "]", "\\" escapes the next rune, and something must
// follow it.
func classRune(p string) (rune, string, error) {
	if p == "" || p[0] == '-' || p[0] == ']' {
		return 0, "", errGlob
	}
	if p[0] == '\\' {
		p = p[1:]
		if p == "" {
			return 0, "", errGlob
		}
	}
	r, n := utf8.DecodeRuneInString(p)
	if p = p[n:]; p == "" {
		return 0, "", errGlob
	}
	return r, p, nil
}

// intersect reports whether some name matches both token lists, and one
// such name. It walks both at once: a state is how far each has read, a
// "*" may be left behind at any time or take one more rune, and any other
// token takes one rune of its set. Both lists are read to the end only if
// a name matches both. It visits each pair of places once, so it runs in
// time proportional to the product of their lengths.
func intersect(a, b []segToken) (string, bool) {
	// The queue keeps every state visited, each with the one it came from
	// (its place in the queue) and the rune taken, so the name can be read
	// back; seen has one entry per pair of places.
	type visited struct {
		state, from int // state is i*cols + j
		r           rune
		eat         bool
	}
	cols := len(b) + 1
	end := len(a)*cols + len(b)
	seen := make([]bool, (len(a)+1)*cols)
	queue := []visited{{}}
	seen[0] = true
	anyRune := runeSet{neg: true}
	for at := 0; at < len(queue); at++ {
		s := queue[at].state
		if s == end {
			var name []rune
			for v := queue[at]; v.state != 0; v = queue[v.from] {
				if v.eat {
					name = append(name, v.r)
				}
			}
			slices.Reverse(name)
			return string(name), true
		}
		i, j := s/cols, s%cols
		visit := func(i, j int, r rune, eat bool) {
			if n := i*cols + j; !seen[n] {
				seen[n] = true
				queue = append(queue, visited{state: n, from: at, r: r, eat: eat})
			}
		}
		// What each list may do here: leave a "*" behind without taking
		// a rune, or take one rune of set and go on to next.
		type move struct {
			next int
			set  runeSet
		}
		var ma, mb [2]move
		na, nb := 0, 0
		if i < len(a) {
			if a[i].star {
				visit(i+1, j, 0, false)
				ma[0], ma[1], na = move{i + 1, anyRune}, move{i, anyRune}, 2
			} else {
				ma[0], na = move{i + 1, a[i].set}, 1
			}
		}
		if j < len(b) {
			if b[j].star {
				visit(i, j+1, 0, false)
				mb[0], mb[1], nb = move{j + 1, anyRune}, move{j, anyRune}, 2
			} else {
				mb[0], nb = move{j + 1, b[j].set}, 1
			}
		}
		for _, x := range ma[:na] {
			for _, y := range mb[:nb] {
				if r, ok := common(x.set, y.set); ok {
					visit(x.next, y.next, r, true)
				}
			}
		}
	}
	return "", false
}
