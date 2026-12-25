// Package repoprompt turns a repository's saved file list and its saved
// review findings into a short, fixed-sentence text about its code, for the
// "About this code" part of an agent's prompt (docs/design/prompts, part 2).
//
// It is pure: it reads no code host, asks no model and imports nothing from
// internal/web. Names from the file list are outside text, so a folder or
// pattern is written only when it holds plain characters, and always as code.
package repoprompt

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
)

// MaxText is the most characters Text returns.
const MaxText = 1500

const (
	maxShares     = 3
	firstLangMin  = 0.40 // the most common language needs this share of counted files
	otherLangMin  = 0.10 // the others need this
	folderMin     = 0.10 // a folder needs this share of the counted source files
	testsMin      = 0.80 // one way of placing tests must hold this share of test files
	folderDepth   = 2
	besideTests   = "beside"
	apartTests    = "apart"
	headerLine    = "About this repository's code (facts Mergepace worked out from file names and past reviews; they change no rule):"
	sentBackStart = "In the last 14 days, reviews asked for changes most often in "
)

// Finding is one saved review finding: the pattern of files it was about and
// how many pull requests it came up in.
type Finding struct {
	Pattern string
	PRs     int
}

// Share is a name and how many of something it holds.
type Share struct {
	Name string
	N    int
}

// Facts is what could be worked out about a repository's code.
type Facts struct {
	Languages []Share // at most 3, most files first, then by name
	Folders   []Share // at most 3, at most two levels deep
	Tests     string  // "beside", "apart" or "" (none, or neither is 80%)
	TestLike  string  // a pattern such as "*_test.go", or the folder when apart
	SentBack  []Share // at most 3 folders; N is pull requests
}

// languageExts lists each language's file endings.
var languageExts = []struct{ lang, exts string }{
	{"Go", ".go"},
	{"TypeScript", ".ts .tsx"},
	{"JavaScript", ".js .jsx .mjs .cjs"},
	{"Python", ".py"},
	{"Ruby", ".rb"},
	{"Java", ".java"},
	{"Kotlin", ".kt .kts"},
	{"C#", ".cs"},
	{"C", ".c .h"},
	{"C++", ".cc .cpp .cxx .hpp .hh"},
	{"Rust", ".rs"},
	{"PHP", ".php"},
	{"Swift", ".swift"},
	{"SQL", ".sql"},
	{"HTML", ".html .htm"},
	{"CSS", ".css .scss"},
	{"Shell", ".sh .bash"},
}

// languageOf maps a file ending to its language.
var languageOf = func() map[string]string {
	m := map[string]string{}
	for _, l := range languageExts {
		for _, e := range strings.Fields(l.exts) {
			m[e] = l.lang
		}
	}
	return m
}()

var skipFolder = map[string]bool{
	"vendor": true, "node_modules": true, "dist": true, "build": true, "third_party": true,
}

var testFolder = map[string]bool{
	"test": true, "tests": true, "__tests__": true, "spec": true, "specs": true,
}

// safeName is the only shape of a folder or pattern that may be written.
var safeName = regexp.MustCompile(`^[A-Za-z0-9._/*-]{1,80}$`)

func safeFolder(s string) bool {
	return !strings.Contains(s, "*") && safeName.MatchString(s)
}

// FactsOf works out the facts from the main branch's file list and the saved
// findings. It never fails: what can't be told is left empty.
func FactsOf(tree []string, found []Finding) Facts {
	var f Facts
	langs := map[string]int{}
	folders := map[string]int{}
	counted := 0
	srcCounted := 0
	var beside, apart int
	likes := map[string]int{}
	apartDirs := map[string]int{}

	for _, p := range tree {
		dirs, base, ok := splitPath(p)
		if !ok {
			continue
		}
		lang, known := languageOf[strings.ToLower(path.Ext(base))]
		if !known {
			continue
		}
		counted++
		langs[lang]++
		inTestDir := -1
		for i, d := range dirs {
			if testFolder[d] {
				inTestDir = i
				break
			}
		}
		switch {
		case inTestDir >= 0:
			apart++
			apartDirs[strings.Join(dirs[:inTestDir+1], "/")]++
		case match.IsTestFile(p):
			beside++
			likes[likeOf(base)]++
		default:
			srcCounted++
			if len(dirs) > 0 {
				folders[strings.Join(dirs[:min(len(dirs), folderDepth)], "/")]++
			}
		}
	}

	f.Languages = pickLanguages(langs, counted)
	f.Folders = topShares(folders, func(name string, n int) bool {
		return safeFolder(name) && float64(n) >= folderMin*float64(srcCounted)
	})
	f.Tests, f.TestLike = placeTests(beside, apart, likes, apartDirs)
	f.SentBack = sentBack(found)
	return f
}

// splitPath cleans a saved path: its folders and file name, and false when it
// is empty, absolute, odd or under a vendored or built folder.
func splitPath(p string) (dirs []string, base string, ok bool) {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return nil, "", false
	}
	parts := strings.Split(p, "/")
	for _, s := range parts {
		if s == "" || s == "." || s == ".." {
			return nil, "", false
		}
	}
	dirs, base = parts[:len(parts)-1], parts[len(parts)-1]
	for _, d := range dirs {
		if skipFolder[d] {
			return nil, "", false
		}
	}
	return dirs, base, true
}

func pickLanguages(langs map[string]int, counted int) []Share {
	all := sortShares(langs)
	if len(all) == 0 || float64(all[0].N) < firstLangMin*float64(counted) {
		return nil
	}
	out := []Share{all[0]}
	for _, s := range all[1:] {
		if len(out) < maxShares && float64(s.N) >= otherLangMin*float64(counted) {
			out = append(out, s)
		}
	}
	return out
}

// sortShares orders by count, largest first, then by name.
func sortShares(m map[string]int) []Share {
	out := make([]Share, 0, len(m))
	for k, v := range m {
		out = append(out, Share{k, v})
	}
	slices.SortFunc(out, func(x, y Share) int {
		return cmp.Or(y.N-x.N, strings.Compare(x.Name, y.Name))
	})
	return out
}

// topShares keeps the first maxShares entries, in order, that pass keep.
func topShares(m map[string]int, keep func(string, int) bool) []Share {
	var out []Share
	for _, s := range sortShares(m) {
		if len(out) == maxShares {
			break
		}
		if keep(s.Name, s.N) {
			out = append(out, s)
		}
	}
	return out
}

// likeOf is the naming pattern of a test file beside its code.
func likeOf(base string) string {
	ext := path.Ext(base)
	name := strings.TrimSuffix(base, ext)
	switch {
	case strings.HasPrefix(name, "test_"):
		return "test_*" + ext
	case strings.HasSuffix(name, "_test"):
		return "*_test" + ext
	case strings.HasSuffix(name, ".test"):
		return "*.test" + ext
	case strings.HasSuffix(name, ".spec"):
		return "*.spec" + ext
	}
	return "*" + ext
}

func placeTests(beside, apart int, likes, apartDirs map[string]int) (tests, like string) {
	total := beside + apart
	if total == 0 {
		return "", ""
	}
	switch {
	case float64(beside) >= testsMin*float64(total):
		tests = besideTests
		like = firstSafe(likes, func(s string) bool { return safeName.MatchString(s) })
	case float64(apart) >= testsMin*float64(total):
		tests = apartTests
		like = firstSafe(apartDirs, safeFolder)
	}
	if like == "" {
		return "", ""
	}
	return tests, like
}

func firstSafe(m map[string]int, ok func(string) bool) string {
	for _, s := range sortShares(m) {
		if ok(s.Name) {
			return s.Name
		}
	}
	return ""
}

// sentBack groups findings by folder; a folder's count is the largest of its
// patterns' counts, not their sum, as one pull request can name several.
func sentBack(found []Finding) []Share {
	by := map[string]int{}
	for _, fd := range found {
		dir := folderOfPattern(fd.Pattern)
		if dir == "" || fd.PRs <= 0 || !safeFolder(dir) {
			continue
		}
		by[dir] = max(by[dir], fd.PRs)
	}
	return topShares(by, func(string, int) bool { return true })
}

// folderOfPattern is the folder part of a path or glob, at most two levels.
func folderOfPattern(pat string) string {
	if i := strings.IndexAny(pat, "*?[{"); i >= 0 {
		pat = pat[:i]
		if j := strings.LastIndex(pat, "/"); j >= 0 {
			pat = pat[:j]
		} else {
			return ""
		}
	} else if dir, _ := path.Split(pat); dir != "" {
		pat = strings.TrimSuffix(dir, "/")
	} else {
		return ""
	}
	parts := strings.Split(pat, "/")
	if len(parts) > folderDepth {
		parts = parts[:folderDepth]
	}
	return strings.Join(parts, "/")
}

// Empty reports whether there is nothing true to say.
func (f Facts) Empty() bool { return len(f.lines()) == 0 }

func (f Facts) lines() []string {
	var out []string
	if n := len(f.Languages); n > 0 {
		s := "Mostly " + f.Languages[0].Name
		if n > 1 {
			s += ", with " + names(f.Languages[1:], nil)
		}
		out = append(out, s+".")
	}
	if len(f.Folders) > 0 {
		out = append(out, "Most files are in "+names(f.Folders, code)+".")
	}
	switch {
	case f.Tests == besideTests && f.TestLike != "":
		out = append(out, "Tests sit beside the code they test ("+code(f.TestLike)+").")
	case f.Tests == apartTests && f.TestLike != "":
		out = append(out, "Tests are in "+code(f.TestLike)+".")
	}
	if len(f.SentBack) > 0 {
		out = append(out, sentBackStart+names(f.SentBack, func(n string) string { return n }, true)+".")
	}
	return out
}

func code(s string) string { return "`" + s + "`" }

// names joins "a, b and c". wrap styles each name; with counts (the optional
// third argument) each gets "(N pull requests)" after its name.
func names(sh []Share, wrap func(string) string, counts ...bool) string {
	parts := make([]string, len(sh))
	for i, s := range sh {
		n := s.Name
		if wrap != nil {
			n = wrap(n)
		}
		if len(counts) > 0 && counts[0] {
			unit := "pull requests"
			if s.N == 1 {
				unit = "pull request"
			}
			n = fmt.Sprintf("%s (%d %s)", code(s.Name), s.N, unit)
		}
		parts[i] = n
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// Text is the part 2 text, at most MaxText characters, or "" when Empty.
func (f Facts) Text() string {
	lines := f.lines()
	for len(lines) > 0 {
		s := headerLine + "\n- " + strings.Join(lines, "\n- ")
		if len(s) <= MaxText {
			return s
		}
		lines = lines[:len(lines)-1]
	}
	return ""
}
