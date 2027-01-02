// Package taskhelp holds what every task source shares: reading a "Paths:"
// line from task text, the rule for a valid path, mapping a source's own
// priority scale to 0-3, owning refs by a pattern, and checking that two
// sources never claim the same ref. It imports neither route nor sources,
// so route can call it and each source can use it without an import cycle.
package taskhelp

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/plaintext"
)

// PlainText reports whether s has no control, format or invisible
// characters (plaintext.Plain).
func PlainText(s string) bool { return plaintext.Plain(s) }

var pathLine = regexp.MustCompile(`(?i)^\s*(?:[-*]\s*)?(?:\*\*)?(paths?|files)(?:\*\*)?\s*:\s*(?:\*\*)?\s*(.*)$`)

// bullet matches a list item. A bare "-" is an empty item, so it doesn't
// end the list.
var bullet = regexp.MustCompile(`^\s*[-*+](?:$|\s+(.*)$)`)

// taskBox matches a task box at the start of a list item.
var taskBox = regexp.MustCompile(`^\[[ xX]\]`)

// item returns a list item's text without its task box. A box with no space
// after it ("[ ]api/x.go") is dropped too, unless a path follows that could
// start with it, so "[x].tsx" and "[id]/page.tsx"-style names stay whole.
func item(s string) string {
	if !taskBox.MatchString(s) {
		return s
	}
	rest := s[3:]
	if rest != "" && (rest[0] == '.' || rest[0] == '/') {
		return s
	}
	return strings.TrimSpace(rest)
}

// Limits on paths read from issue text, which anyone who can edit an issue
// controls.
const (
	MaxPaths      = 50
	MaxPathLength = 300
	MaxPathDepth  = 30
)

// ParsePaths reads the files a task expects to touch from an issue body:
// a "Paths:" (or "Files:") line with comma-separated entries, or a "Paths:"
// line followed by a bullet list. Each entry's first word is a path; the
// words after it are kept only while they look like paths (they have a "/",
// "." or "*"). So "api/x.go (add the endpoint)" gives "api/x.go", "Makefile"
// gives "Makefile", and "Files: none yet" gives nothing. A word starting with
// "(" opens a note: a note closed within its entry is skipped and the word
// after it is read like a first word ("a.go (new) Makefile, c.go" gives all
// three, as holding more files never lets two agents collide); one still
// open at the entry's comma, or with more ")" than "(", ends the line's
// paths, even after a word that ended the entry's paths, so a bracketed
// note with commas isn't read as paths. When the body
// has several such lines (a scope changed later in the text), the last one
// that names a path wins. A bulleted line whose first word is a change word
// (added, removed, now, also, dropped, moved) is a note about the Paths, and
// never replaces an earlier line.
func ParsePaths(body string) []string {
	paths, _ := ParsePathsChecked(body)
	return paths
}

// PathsUnread is the entry of a task's Paths line that could not be read
// (ParsePathsChecked), or "" when all were read. An entry that was only
// dropped (Dropped) is marked so: it holds a task for a person only while
// ideas is decide (needsperson.go); with ideas at ask the paths read are
// handed out as before.
type PathsUnread string

// DroppedMark starts a PathsUnread whose entry was dropped; it is never
// shown (Entry leaves it out).
const DroppedMark = "\x00"

// Dropped reports whether the entry was read only in part: an invalid path
// (one with "..", say), one past MaxPaths, or a word that looks like a path
// after the words that ended the entry's paths ("src/a.go and
// docs/AGENTS.md").
func (u PathsUnread) Dropped() bool { return strings.HasPrefix(string(u), DroppedMark) }

// Entry is the entry's text, as the issue has it.
func (u PathsUnread) Entry() string {
	if u.Both() {
		p, a := u.split()
		return p.Entry() + "; After: " + a.Entry()
	}
	return strings.TrimPrefix(strings.TrimPrefix(string(u), DroppedMark), AfterMark)
}

// AfterMark starts a PathsUnread that is the text of an After: line that
// names no ref that can be read (AfterUnread). Such a task is held for a
// person like one whose Paths line can't be read; the mark is never shown.
const AfterMark = "\x01"

// AfterUnread makes the PathsUnread of an After: line's text (from
// ParseAfterChecked); "" stays "".
func AfterUnread(line string) PathsUnread {
	if line == "" {
		return ""
	}
	return PathsUnread(AfterMark + line)
}

// IsAfter reports whether the only unread line is the After: line, not a
// Paths one (and not both: see Both).
func (u PathsUnread) IsAfter() bool { return strings.HasPrefix(string(u), AfterMark) }

// BothMark separates a Paths entry from the After: line's text when neither
// line can be read (AlsoAfterUnread); it is never shown.
const BothMark = "\x02"

// AlsoAfterUnread adds the After: line's text to a Paths entry that can't
// be read, so a message names both lines. With no text, or no Paths entry
// to add it to, it returns paths as it was (an After: line alone is
// AfterUnread).
func AlsoAfterUnread(paths PathsUnread, line string) PathsUnread {
	if line == "" || paths == "" || paths.IsAfter() {
		return paths
	}
	return PathsUnread(string(paths) + BothMark + AfterMark + line)
}

// Both reports whether neither the Paths line nor the After: line can be
// read.
func (u PathsUnread) Both() bool { return strings.Contains(string(u), BothMark) }

// split returns the Paths part and the After: part of a Both value.
func (u PathsUnread) split() (paths, after PathsUnread) {
	p, a, _ := strings.Cut(string(u), BothMark)
	return PathsUnread(p), PathsUnread(a)
}

// Line names the line that can't be read, for a message: "Paths line" or
// "After: line" or both.
func (u PathsUnread) Line() string {
	if u.Both() {
		return "Paths line and After: line"
	}
	if u.IsAfter() {
		return "After: line"
	}
	return "Paths line"
}

// Fix says in plain words how to write the entry so it can be read, to
// follow "correct the Paths line: ". It names what the parser refused, so
// a person (or the planner) needn't guess: a note in "[ ]" or after a ":"
// is the usual cause, as "[" is a glob class and a note must never hide a
// path.
func (u PathsUnread) Fix() string {
	if u.Both() {
		p, a := u.split()
		return "for the Paths line, " + p.Fix() + "; for the After: line, " + a.Fix()
	}
	if u.IsAfter() {
		return "write each task as #12 (or its link), separated by commas or one per line"
	}
	entry := strings.TrimSpace(u.Entry())
	words := strings.Fields(entry)
	switch {
	case hiddenPath(words):
		return "start each entry with its path, and put any note after it in ( )"
	case strayBracket(words):
		return "put notes in ( ) or on their own line, not in [ ]"
	case strings.HasSuffix(entry, ":") || strings.Contains(entry, ": "):
		return "put notes in ( ) or on their own line"
	default:
		return "list the paths separated by commas, with any note in ( )"
	}
}

// ParsePathsChecked is ParsePaths and also says which entry of the winning
// Paths line it could not read, or "" when all were read. An entry whose first
// word is no path (no "/", "." or "*": "and their _test.go files", "matching
// *_test.go") but that names a path further on is unreadable: reading only
// the paths before it would hand the task out with fewer files than it
// touches, so the task is held for a person (Task.pathsUnread). A lone
// "Makefile" is still a path. When no entry is unreadable but one had a
// path dropped (PathsUnread.Dropped), that entry is returned, marked.
func ParsePathsChecked(body string) (paths []string, unreadable PathsUnread) {
	paths, unreadable, _ = parsePaths(body)
	return paths, unreadable
}

// PathsLines is how many Paths lines of body name a path (or one that can't
// be read). With more than one only the last counts (ParsePaths): a task's
// page says so.
func PathsLines(body string) int {
	_, _, n := parsePaths(body)
	return n
}

// mdFileLink matches "[text](https://…)": a file name a tracker turned into
// a link ("[docs/a.md](http://a.md)"). Only an address with a scheme counts,
// so a glob class such as "[id]" is never taken for a link.
var mdFileLink = regexp.MustCompile(`\[([^\]\s]{1,300})\]\(https?://[^)\s]{0,500}\)|<https?://[^>\s]{0,500}>`)

// unlinkPaths writes each such link as its text.
func unlinkPaths(s string) string {
	return mdFileLink.ReplaceAllString(s, "$1")
}

func parsePaths(body string) (paths []string, unreadable PathsUnread, nLines int) {
	var out, last []string
	var bad, lastBad, drop, lastDrop string
	seen := map[string]bool{}
	// done ends one line's entries: a line that named a path replaces the
	// ones before it.
	done := func() {
		if len(out) > 0 || bad != "" {
			nLines++
			last, lastBad, lastDrop = out, bad, drop
		} else if drop != "" {
			// Only paths it left out: the paths read before stand (ideas
			// at ask is unchanged), but the line is held at decide.
			lastDrop = drop
		}
		out, bad, drop, seen = nil, "", "", map[string]bool{}
	}
	// entry is the entry being read, for drop.
	var entry string
	dropped := func() {
		if drop == "" {
			drop = strings.Join(strings.Fields(entry), " ")
		}
	}
	add := func(f string) {
		f = strings.TrimPrefix(strings.Trim(f, "`'\",;"), "./")
		if f == "" || seen[f] {
			return
		}
		if len(out) >= MaxPaths || !ValidPath(f) {
			dropped()
			return
		}
		seen[f] = true
		out = append(out, f)
	}
	addEntry := func(text string) {
		// A placeholder ("<PR number>") may hold spaces: read it as one
		// wildcard segment before the entry is split into words.
		text = placeholder.ReplaceAllString(unlinkPaths(text), "*")
	items:
		for _, entry = range splitEntries(text) {
			item := entry
			// The first word is the path ("Makefile", "docs"); later words are
			// kept only while they look like paths, so a note after the path
			// ("api/x.go (add the endpoint)") is ignored.
			words := strings.Fields(item)
			// A square bracket outside a closed glob class in one word
			// ("a.go [planner, see x]"), or an entry ending in ":", is no
			// path: its words would be read as folders. It isn't read as a
			// note either ("[" is a glob class, and a note must never hide
			// a path), so the line is unread.
			if hiddenPath(words) || strayBracket(words) || strings.HasSuffix(strings.TrimSpace(item), ":") {
				bad = strings.Join(words, " ")
				break items
			}
			// first is true for a word read under the first-word rule: the
			// item's first word, or the first word after a closed note.
			first := true
			for k := 0; k < len(words); k++ {
				w := words[k]
				// A word starting with "(" opens a note. When the note's
				// brackets close within this comma item ("a.go (new)
				// b.go"), the note is skipped and the word after it is
				// read like a first word. When they are still open at the
				// item's end, the note has commas in it, so the rest of the
				// line (commas included) is not paths.
				if strings.HasPrefix(w, "(") {
					end := noteEnd(words[k:])
					if end < 0 {
						break items
					}
					k += end
					first = true
					continue
				}
				w = strings.TrimPrefix(strings.Trim(w, "`'\";"), "./")
				if (first && noPaths[strings.ToLower(w)]) ||
					(!first && !strings.ContainsAny(w, "/.*")) ||
					!ValidPath(w) {
					// A path left out here, or one named after the
					// words that ended the paths, is dropped.
					if (w != "" && !noPaths[strings.ToLower(w)] && !ValidPath(w) && (first || looksPath(w))) ||
						laterPath(words[k+1:]) {
						dropped()
					}
					// The item's paths end here, but a note opened later
					// in it may still be open at its end: then the rest of
					// the line is note text too.
					if openNote(words[k+1:]) {
						break items
					}
					break
				}
				// A path ending in ":" ("2026-11-25:", "x.go:") is a
				// label or a note's start, not a file: unread.
				if strings.HasSuffix(w, ":") {
					bad = strings.Join(words, " ")
					break items
				}
				add(w)
				first = false
			}
		}
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		m := pathLine.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		inline := strings.TrimSpace(m[2])
		// A bulleted note about the Paths ("- Paths: added x.md (why)") is
		// no Paths line: it never replaces one read before it.
		if (last != nil || lastBad != "") && isPathsNote(lines[i], inline) {
			continue
		}
		// The list may start after blank lines: GitHub shows it the same.
		next := i + 1
		for next < len(lines) && strings.TrimSpace(lines[next]) == "" {
			next++
		}
		// "Paths: see below" introduces a list only when one follows;
		// otherwise the text is the entries ("Paths: docs below" is docs).
		listNext := next < len(lines) && bullet.MatchString(lines[next])
		if inline != "" && !(listNext && seeBelow.MatchString(inline)) {
			addEntry(inline)
			done()
			continue
		}
		if !listNext {
			continue
		}
		// The list ends at its first line that isn't an item, blank or not.
		i = next - 1
		for i+1 < len(lines) {
			b := bullet.FindStringSubmatch(lines[i+1])
			if b == nil {
				break
			}
			addEntry(item(b[1]))
			i++
		}
		done()
	}
	if lastBad == "" && lastDrop != "" {
		return last, PathsUnread(DroppedMark + lastDrop), nLines
	}
	return last, PathsUnread(lastBad), nLines
}

// pathsNoteWords are the first words that make a bulleted "Paths:" line a note
// about the Paths ("- Paths: added x.md"), not a Paths line.
var pathsNoteWords = map[string]bool{"added": true, "removed": true, "now": true, "also": true, "dropped": true, "moved": true}

// isPathsNote reports whether line, a bulleted Paths line with entry inline,
// starts with a change word. A plain (unbulleted) line is never a note.
func isPathsNote(line, inline string) bool {
	t := strings.TrimSpace(line)
	if t == "" || (t[0] != '-' && t[0] != '*') {
		return false
	}
	w := strings.Fields(inline)
	return len(w) > 0 && pathsNoteWords[strings.ToLower(strings.Trim(w[0], ",:;"))]
}

// looksPath reports whether a word, its closing punctuation left out
// ("etc.", "files."), looks like a path: it has a "/", "." or "*".
func looksPath(w string) bool {
	return strings.ContainsAny(strings.TrimRight(w, ".,;:!?)`'\""), "/.*")
}

// laterPath reports whether words name a path outside any note: words
// left after an entry's paths ended ("and docs/AGENTS.md").
func laterPath(words []string) bool {
	depth := 0
	for _, w := range words {
		if depth == 0 && !strings.HasPrefix(w, "(") && looksPath(w) {
			return true
		}
		depth += strings.Count(w, "(") - strings.Count(w, ")")
		depth = max(depth, 0)
	}
	return false
}

// strayBracket reports whether a word outside any note in brackets has a
// "[" or "]" that isn't part of a closed glob class within that word and
// one folder ("a/[ab].go", "docs/[!x]*.md" and "[x].tsx" are paths;
// "[planner", "fix]" and "a/[b/c]" are not).
func strayBracket(words []string) bool {
	depth := 0
	for _, w := range words {
		if depth == 0 && !strings.HasPrefix(w, "(") && !closedClasses(w) {
			return true
		}
		depth += strings.Count(w, "(") - strings.Count(w, ")")
		depth = max(depth, 0)
	}
	return false
}

// closedClasses reports whether every "[" in w opens a class that a "]"
// closes before the next "/" (with at least one character in it), and
// every "]" closes one.
func closedClasses(w string) bool {
	for i := 0; i < len(w); i++ {
		switch w[i] {
		case ']':
			return false
		case '[':
			j := strings.IndexByte(w[i+1:], ']')
			if j <= 0 || strings.ContainsAny(w[i+1:i+1+j], "/[") {
				return false
			}
			i += j + 1
		}
	}
	return true
}

// splitEntries splits a Paths line at its commas, except those inside a note
// in brackets: "a.go (new, see b.go), c.go" is two entries. A note still open
// at the end of the text stays one entry, which the caller reads as the end of
// the line's paths.
func splitEntries(text string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range text {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth <= 0 {
				out = append(out, text[start:i])
				start, depth = i+1, 0
			}
		}
	}
	return append(out, text[start:])
}

// hiddenPath reports whether an entry's words start with a word that is no
// path but name a path later outside any note ("and their _test.go files").
func hiddenPath(words []string) bool {
	if len(words) < 2 || strings.HasPrefix(words[0], "(") || strings.ContainsAny(words[0], "/.*") || noPaths[strings.ToLower(words[0])] {
		return false
	}
	depth := 0
	for _, w := range words[1:] {
		if depth == 0 && !strings.HasPrefix(w, "(") && strings.ContainsAny(w, "/.*") {
			return true
		}
		depth += strings.Count(w, "(") - strings.Count(w, ")")
		depth = max(depth, 0)
	}
	return false
}

// placeholder matches a "<…>" part of a path entry, such as the "<PR number>"
// in "docs/x/<PR number>-name.md".
var placeholder = regexp.MustCompile(`<[^<>\n]*>`)

// noteEnd is the index in words of the word that closes the note words
// starts with (its first word starts with "("), or -1 when the note is
// still open after the last word. A word closing more brackets than are
// open ("(new))") counts as open too: a stray ")" must not end a later note
// early and have its words read as paths.
func noteEnd(words []string) int {
	depth := 0
	for i, w := range words {
		depth += strings.Count(w, "(") - strings.Count(w, ")")
		switch {
		case depth < 0:
			return -1
		case depth == 0:
			return i
		}
	}
	return -1
}

// openNote reports whether a note in words (a word starting with "(") is
// still open after the last word, or closes more brackets than it opens.
func openNote(words []string) bool {
	for k := 0; k < len(words); k++ {
		if !strings.HasPrefix(words[k], "(") {
			continue
		}
		end := noteEnd(words[k:])
		if end < 0 {
			return true
		}
		k += end
	}
	return false
}

// "Paths: see below", "see the list below", "listed below:" introduce a
// bullet list when one follows.
var seeBelow = regexp.MustCompile(`(?i)^[\w\s]{0,80}\bbelow\b[:.]?\s*$`)

// Words that mean "no files" on a Paths: line.

var noPaths = map[string]bool{"none": true, "n/a": true, "na": true, "-": true, "tbd": true, "nothing": true, "?": true}

// ValidPath reports whether s can be a repository path or glob: relative,
// no "..", within the size limits, and naming at least one folder or file:
// an entry made only of wildcards ("**", "*", "**/*", "*/**") would claim
// every file, workflows included, and hold up every other task, so it is
// refused (issue text can be edited after the task is labelled). It holds
// only printable characters: no invalid UTF-8, control, format (bidi,
// zero-width) or other invisible characters and no backtick, so a path can't
// pass for Mergepace's own words or break the quoting it is shown in. An
// ASCII space is allowed.
func ValidPath(s string) bool {
	if s == "" || len(s) > MaxPathLength || strings.Count(s, "/") >= MaxPathDepth {
		return false
	}
	if !utf8.ValidString(s) {
		return false
	}
	if !PlainText(s) {
		return false
	}
	for _, c := range s {
		if !pathRune(c) {
			return false
		}
	}
	if strings.HasPrefix(s, "(") || strings.HasPrefix(s, "/") {
		return false
	}
	named := false
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return false
		}
		if !anyName(seg) {
			named = true
		}
	}
	return named
}

// pathRune reports whether a path may hold c: a printable character
// (an ASCII space included) that isn't a control or format character,
// invisible or a variation selector, and isn't a backtick.
func pathRune(c rune) bool {
	switch {
	case c == '`' || c == utf8.RuneError:
		return false
	case c == ' ':
		return true
	case unicode.IsControl(c), unicode.Is(unicode.Cf, c), !unicode.IsPrint(c),
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, c),
		unicode.Is(unicode.Variation_Selector, c):
		return false
	}
	return true
}

// PathRule says in plain words what ValidPath accepts, for errors.
var PathRule = fmt.Sprintf("Each path must be a file, folder or glob in the repository, like api/users.go or web/src/**: 1 to %d characters, fewer than %d folders, not starting with / and with no .., backtick, invisible or control characters.", MaxPathLength, MaxPathDepth)

// anyName reports whether a path segment matches every name: it is empty
// or made only of "*" and "?", with at least one "*" ("*", "**", "?*").
func anyName(seg string) bool {
	return strings.Trim(seg, "*?") == "" && (seg == "" || strings.Contains(seg, "*"))
}
