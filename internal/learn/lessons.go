package learn

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Lessons (docs/design/learning/README.md, "Lessons"; #558): a problem of
// the same kind in several pull requests becomes a candidate instruction.
// Mergepace saves which files reviewers' blocking findings name, never what
// they say, so a lesson is made of one fixed sentence and a file pattern and
// nothing else: no review text is read here or shown to an agent.

// The design's numbers for lessons.
const (
	// LessonPulls is how many pull requests with a blocking finding on the
	// same pattern make a candidate.
	LessonPulls = 3
	// LessonDays is the window those pull requests count in.
	LessonDays = 14
	// MaxLessons is the most lessons in force per role.
	MaxLessons = 10
	// LessonAgainDays is how long after it was kept a lesson is tried again.
	LessonAgainDays = 90
	// maxPatternLen keeps a pattern short enough to be a path.
	maxPatternLen = 200
	// maxFindings bounds what one count reads.
	maxFindings = 5000
)

// Finding is one pull request's blocking findings as saved: the files they
// name. It holds no review text.
type Finding struct {
	Pull  int
	At    time.Time
	Paths []string
}

// Candidate is a pattern named by the blocking findings of Pulls pull
// requests inside the window.
type Candidate struct {
	Pattern string
	Pulls   int
}

const (
	lessonHead = "Reviews often ask for changes in `"
	lessonTail = "`: run its tests before you push."
)

// PlainPath reports whether p is a plain path: letters, digits and
// . _ - / only, relative, with no empty or dot-dot part. Anything else (a
// glob, a space, a quote, a backtick, a line break, text that isn't a
// path) is not, so it never reaches an instruction: fail closed.
func PlainPath(p string) bool {
	if p == "" || len(p) > maxPatternLen || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-', r == '/':
		default:
			return false
		}
	}
	return true
}

// Candidates are the patterns named in the blocking findings of
// LessonPulls or more distinct pull requests in the LessonDays before now,
// most pull requests first, then by name. A pattern that isn't a plain path
// is dropped. Only the newest maxFindings findings are read.
func Candidates(findings []Finding, now time.Time) []Candidate {
	since := now.Add(-LessonDays * 24 * time.Hour)
	if len(findings) > maxFindings {
		findings = findings[:maxFindings]
	}
	pulls := map[string]map[int]bool{}
	for _, f := range findings {
		if f.At.Before(since) || f.At.After(now) {
			continue
		}
		for _, p := range f.Paths {
			if !PlainPath(p) {
				continue
			}
			if pulls[p] == nil {
				pulls[p] = map[int]bool{}
			}
			pulls[p][f.Pull] = true
		}
	}
	var out []Candidate
	for p, set := range pulls {
		if len(set) >= LessonPulls {
			out = append(out, Candidate{Pattern: p, Pulls: len(set)})
		}
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		return cmp.Or(b.Pulls-a.Pulls, strings.Compare(a.Pattern, b.Pattern))
	})
	return out
}

// Sentence is the lesson for pattern, from the fixed sentence and the
// pattern alone; ok is false for a pattern that isn't a plain path.
func Sentence(pattern string) (string, bool) {
	if !PlainPath(pattern) {
		return "", false
	}
	return lessonHead + pattern + lessonTail, true
}

// PatternOf is the pattern of a lesson line made by Sentence.
func PatternOf(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, lessonHead) || !strings.HasSuffix(line, lessonTail) {
		return "", false
	}
	p := line[len(lessonHead) : len(line)-len(lessonTail)]
	return p, PlainPath(p)
}

// InForce are the patterns of the lessons in text (a role's instructions),
// in order.
func InForce(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if p, ok := PatternOf(line); ok {
			out = append(out, p)
		}
	}
	return out
}

// Room reports whether text has room for one more lesson.
func Room(text string) bool { return len(InForce(text)) < MaxLessons }

// Restates reports whether text (the role's instructions and the rules for
// agents, as saved) already says what the lesson for pattern says: the
// lesson itself is there, or a line names the pattern together with its
// tests ("test") or running before a push.
func Restates(text, pattern string) bool {
	want := strings.ToLower(pattern)
	for _, line := range strings.Split(strings.ToLower(text), "\n") {
		if !namesPath(line, want) {
			continue
		}
		if strings.Contains(line, "test") || strings.Contains(line, "before you push") {
			return true
		}
	}
	return false
}

// namesPath reports whether line names path as whole path parts: not as the
// start of a longer path such as path+"/foo", or inside another word.
func namesPath(line, path string) bool {
	for from := 0; ; {
		i := strings.Index(line[from:], path)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(path)
		from = start + 1
		if start > 0 && !strings.ContainsRune(" `'\"(:,", rune(line[start-1])) {
			continue
		}
		if end < len(line) && !strings.ContainsRune(" `'\")),.:;", rune(line[end])) {
			// A trailing slash is the directory itself.
			if line[end] != '/' || (end+1 < len(line) && !strings.ContainsRune(" `'\")),.:;", rune(line[end+1]))) {
				continue
			}
		}
		return true
	}
}

// AgainDue reports whether a lesson kept at keptAt is due to be tried
// again at now.
func AgainDue(keptAt, now time.Time) bool {
	return !now.Before(keptAt.Add(LessonAgainDays * 24 * time.Hour))
}
