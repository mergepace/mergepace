package panels

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/wording"
)

// Files are a repository's files, to say what a line in a list of files and
// folders covers, in every panel that has such a list (#1770).
type Files struct {
	// Paths are the files, nil while they aren't known. Whole is whether they
	// are all of them.
	Paths []string
	Whole bool
}

// Count is how many of the files pattern covers, a folder's name being the
// folder and everything in it.
func (f Files) Count(pattern string) int {
	m := match.CompileFolder(strings.ToLower(pattern))
	n := 0
	for _, p := range f.Paths {
		if m.Match(strings.ToLower(strings.Trim(p, "/"))) {
			n++
		}
	}
	return n
}

// Line says how many files pattern covers now, "" while they aren't known.
// none is true when it covers none of all files: most often a name that is
// mistyped.
func (f Files) Line(pattern string) (line string, none bool) {
	if f.Paths == nil {
		return "", false
	}
	switch n := f.Count(pattern); {
	case n == 0 && f.Whole:
		return "Covers no file now.", true
	case n == 0:
		return "", false
	case !f.Whole:
		return "Covers at least " + wording.Count(n, "file", "files") + " now.", false
	default:
		return "Covers " + wording.Count(n, "file", "files") + " now.", false
	}
}

// Problem is why lines can't be saved over saved, "" when they can: one that
// is new and names a place the repository doesn't have, which would look
// saved and cover nothing. A line that starts with "**/" names no place, so
// it may wait for its first file.
func (f Files) Problem(lines, saved []string) string {
	for _, l := range lines {
		if strings.HasPrefix(l, "**/") || strings.HasPrefix(l, "@") || slices.Contains(saved, l) {
			continue
		}
		if _, none := f.Line(l); none {
			return "Nothing was saved: " + wording.AtWord(l, 60) + " covers no file in this repository. Check the name. For a folder that isn't there yet, write **/ in front of it."
		}
	}
	return ""
}
