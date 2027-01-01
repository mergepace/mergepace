package match

import (
	"path"
	"slices"
	"strings"
)

// People type a folder's name where a list asks for files: "internal/ledger",
// "internal/ledger/", "./internal/ledger/**". Read as a pattern, each of
// those matches no file, so a list that looks saved protects nothing
// (#1770). Covers and CompileFolders read them as meant. They match more
// than Glob, never less, so they are for lists where more files is stricter:
// risky files, and the files that call a reviewer. A list that lets
// something through (files that need no tests, files an agent may merge)
// stays with Glob, and is written out by FolderPatterns when it is saved,
// where a person sees and confirms it.

// Clean is pattern as written from the repository's top: no "./" or "/" in
// front, no "/" at the end, folders separated by "/" alone. The top itself
// ("/" or ".") is every file.
func Clean(pattern string) string {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return ""
	}
	if backslashFolders(p) {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	if p = strings.TrimLeft(path.Clean(p), "/"); p == "" || p == "." {
		return "**"
	}
	return p
}

// backslashFolders reports whether p separates its folders with "\", as
// Windows does: no "/", and a "\" before a letter or a digit, which a
// pattern has no reason to escape.
func backslashFolders(p string) bool {
	if strings.Contains(p, "/") {
		return false
	}
	for i := 0; i+1 < len(p); i++ {
		if p[i] == '\\' {
			if c := p[i+1]; c >= 0x80 || c == '_' || '0' <= c && c <= '9' || 'a' <= c|0x20 && c|0x20 <= 'z' {
				return true
			}
			i++
		}
	}
	return false
}

// endsInName reports whether p's last part names a file or a folder, rather
// than a wildcard.
func endsInName(p string) bool {
	return p != "" && !strings.ContainsAny(p[strings.LastIndexByte(p, '/')+1:], "*?")
}

// Covers reports whether p is one of the files a person means by pattern: one
// it matches, or one in a folder it names.
func Covers(pattern, p string) bool {
	pattern = Clean(pattern)
	m := compiled(pattern)
	m.folder = endsInName(pattern)
	return m.Match(p)
}

// CompileFolder is Compile for a pattern a person typed: its Match is
// Covers(pattern, p).
func CompileFolder(pattern string) Matcher {
	pattern = Clean(pattern)
	m := Compile(pattern)
	m.folder = endsInName(pattern)
	return m
}

// CompileFolders is CompileSet for patterns a person typed (CompileFolder).
func CompileFolders(patterns []string) Set {
	s := make(Set, len(patterns))
	for i, p := range patterns {
		s[i] = CompileFolder(p)
	}
	return s
}

// FolderPattern is pattern with what Covers reads into it written out, for a
// check that compares patterns with each other: a name at the end is the
// folder too.
func FolderPattern(pattern string) string {
	if pattern = Clean(pattern); endsInName(pattern) {
		pattern += "/**"
	}
	return pattern
}

// FolderPatterns are the patterns to save for a list as a person typed it,
// each once: a folder's name, with no wildcard and no file extension or with
// a "/" at its end, is the folder and everything in it.
func FolderPatterns(list []string) []string {
	var out []string
	for _, typed := range list {
		p := Clean(typed)
		if endsInName(p) && (strings.HasSuffix(strings.TrimSpace(typed), "/") || !strings.Contains(withoutNames(p[strings.LastIndexByte(p, '/')+1:]), ".")) {
			p += "/**"
		}
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// withoutNames is s, the last part of a path, without what is in square
// brackets: the dots of "[...rest]" are no file extension.
func withoutNames(s string) string {
	for {
		i := strings.IndexByte(s, '[')
		j := strings.LastIndexByte(s, ']')
		if i < 0 || j < i {
			return s
		}
		s = s[:i] + s[j+1:]
	}
}

// Holds reports whether every file narrow covers is one wide covers too, as
// far as their texts tell: the same pattern, or one inside a folder wide
// names ("src/**" holds "src/", "src/a/**" and "src/*.go"). false is also
// "can't tell".
func Holds(wide, narrow string) bool {
	wide, narrow = FolderPattern(wide), FolderPattern(narrow)
	dir, all := strings.CutSuffix(wide, "**")
	return wide != "" && narrow != "" && (wide == narrow || all && strings.HasPrefix(narrow, dir))
}

// AnyHolds reports whether one of wide holds narrow (Holds).
func AnyHolds(wide []string, narrow string) bool {
	return slices.ContainsFunc(wide, func(w string) bool { return Holds(w, narrow) })
}
