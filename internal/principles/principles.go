// Package principles decides a principle's rule check from facts only: the
// pull request's changed files, their line counts and their added lines,
// which the caller reads from the code host and passes in. It never calls
// the code host or an AI, and keeps nothing (docs/design/projects,
// "Principles: rules that are checked", "Rule checks (no AI)").
//
// A Result holds a reason, a file and a line, never the text an added line
// matched: a matched line may hold a secret. Checks fail closed: input that
// couldn't be read whole fails every check, a file whose patch the code host
// cut off fails adds_pattern, and adds_pattern fails as "Too big to check"
// over its scan cap.
//
// Path patterns are matched with internal/match. A pattern that can only
// make a check fail (applies to, touches, code patterns) ignores case, as
// the merge rules do; one that can only make it pass (except in, only_in,
// test and docs patterns, the task's Paths) matches case exactly, so case
// never lets a pull request through.
package principles

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/match"
)

// Kind is what a rule check looks at.
type Kind string

// The kinds of rule check. The first five are the merge rule conditions
// used as a check, each with when it fails.
const (
	// MaxLines fails when the files it looks at have more lines added and
	// deleted than Max.
	MaxLines Kind = "max_lines"
	// MaxFiles fails when more than Max files it looks at changed.
	MaxFiles Kind = "max_files"
	// Touches fails when a changed file matches one of Paths.
	Touches Kind = "touches"
	// OnlyIn fails when a changed file is outside Paths.
	OnlyIn Kind = "only_in"
	// OutsidePaths fails when a file outside the task's Paths changed, and
	// passes with "names no task" for a pull request that names none.
	OutsidePaths Kind = "outside_paths"
	// CodeWithoutTests fails when a code file changed and no test file
	// did. Code and test patterns are the found ones (FindPatterns) plus
	// the check's own Pairs. When a changed file matches neither and may
	// be code, it can't tell: AskReviewer.
	CodeWithoutTests Kind = "code_without_tests"
	// CodeWithoutDocs fails when a file changed and no file in Paths (the
	// principle's docs paths) did.
	CodeWithoutDocs Kind = "code_without_docs"
	// AddsPattern fails when an added line contains Pattern (plain text,
	// or Go RE2 when Regexp is set).
	AddsPattern Kind = "adds_pattern"
)

// Kinds are the known kinds, in the order people pick them.
var Kinds = []Kind{MaxLines, MaxFiles, Touches, OnlyIn, OutsidePaths, CodeWithoutTests, CodeWithoutDocs, AddsPattern}

// Limits, checked by Validate and Evaluate.
const (
	// MaxPattern is the longest adds_pattern text, in characters.
	MaxPattern = 200
	// ScanLines and ScanFiles are adds_pattern's scan cap: over either, it
	// fails as "Too big to check".
	ScanLines = 5000
	ScanFiles = 300
	// MaxPaths is the most patterns in one list of a check, and
	// MaxPathLen the longest pattern, in bytes.
	MaxPaths   = 100
	MaxPathLen = 300
	// MaxPairs is the most code and test pairs a check adds.
	MaxPairs = 50
	// maxCount is the largest max_lines or max_files.
	maxCount = 1_000_000
)

// Pair is a code pattern and the pattern of its test files: "**/*.go" and
// "**/*_test.go".
type Pair struct {
	Code string `json:"code" yaml:"code"`
	Test string `json:"test" yaml:"test"`
}

// Check is a principle's rule check: its kind, the one or two fields that
// kind takes, and the files it looks at.
type Check struct {
	Kind Kind `json:"kind" yaml:"kind"`
	// Max: max_lines and max_files.
	Max int `json:"max,omitempty" yaml:"max,omitempty"`
	// Paths: touches and only_in (their list), code_without_docs (the docs
	// paths).
	Paths []string `json:"paths,omitempty" yaml:"paths,omitempty"`
	// Pattern and Regexp: adds_pattern's text, and whether it is a Go RE2
	// regular expression rather than plain text.
	Pattern string `json:"pattern,omitempty" yaml:"pattern,omitempty"`
	Regexp  bool   `json:"regexp,omitempty" yaml:"regexp,omitempty"`
	// Pairs: code_without_tests's code and test patterns added to the
	// found ones.
	Pairs []Pair `json:"pairs,omitempty" yaml:"pairs,omitempty"`
	// AppliesTo are the files the check looks at (empty: every file), and
	// ExceptIn the files it skips.
	AppliesTo []string `json:"applies_to,omitempty" yaml:"applies_to,omitempty"`
	ExceptIn  []string `json:"except_in,omitempty" yaml:"except_in,omitempty"`
}

// Line is one added line: its number in the new file and its text.
type Line struct {
	N    int
	Text string
}

// File is one changed file at the pull request's head.
type File struct {
	Path      string
	Additions int
	Deletions int
	// Added are the file's added lines; only adds_pattern reads them.
	Added []Line
	// CutOff: the code host cut off this file's patch, so Added may miss
	// lines. Only adds_pattern fails on it.
	CutOff bool
}

// Input is what a check is decided from.
type Input struct {
	Files []File
	// Incomplete: the file list or the diff couldn't be read whole. Every
	// check fails (fail closed).
	Incomplete bool
	// Task is the task the pull request is for ("#12"), "" when it names
	// none. TaskPaths are its Paths plus the files its agents added to
	// their claims; TaskPathsUnread says they couldn't be read, so
	// outside_paths fails.
	Task            string
	TaskPaths       []string
	TaskPathsUnread bool
	// NoTaskPaths: the task is known to name no files, so none is outside.
	NoTaskPaths bool
	// Found are the code and test patterns found on the default branch
	// (FindPatterns); code_without_tests adds the check's own Pairs.
	Found []Pair
}

// Outcome is a check's result.
type Outcome string

const (
	Pass Outcome = "pass"
	Fail Outcome = "fail"
	// NotTouched: none of the files the check looks at changed. It passes.
	NotTouched Outcome = "not_touched"
	// AskReviewer: the check can't tell from the files, so a reviewer
	// answers it instead. It isn't a pass (code_without_tests, in a
	// language whose tests aren't known).
	AskReviewer Outcome = "ask_reviewer"
)

// CantTellTests is code_without_tests's reason with AskReviewer.
const CantTellTests = "Mergepace can't tell the tests in these files, so a reviewer checks it"

// Result is a check's outcome, why, and the file and line it points at
// (empty and 0 when it points at none). It never holds an added line's
// text.
type Result struct {
	Outcome Outcome `json:"result"`
	Reason  string  `json:"reason"`
	File    string  `json:"file,omitempty"`
	Line    int     `json:"line,omitempty"`
}

// Validate says what is wrong with c, in plain words that say what to fix,
// or nil. The error never quotes the adds_pattern text.
func Validate(c Check) error {
	known := false
	for _, k := range Kinds {
		known = known || c.Kind == k
	}
	if !known {
		return fmt.Errorf("Pick what the check looks at: %s.", kindList())
	}
	if c.Max != 0 && c.Kind != MaxLines && c.Kind != MaxFiles {
		return fmt.Errorf("%s takes no number: leave it out.", c.Kind)
	}
	if len(c.Paths) > 0 && c.Kind != Touches && c.Kind != OnlyIn && c.Kind != CodeWithoutDocs {
		return fmt.Errorf("%s takes no list of paths: leave it out, or use applies to.", c.Kind)
	}
	if (c.Pattern != "" || c.Regexp) && c.Kind != AddsPattern {
		return fmt.Errorf("%s takes no text to look for: leave it out.", c.Kind)
	}
	if len(c.Pairs) > 0 && c.Kind != CodeWithoutTests {
		return fmt.Errorf("%s takes no code and test patterns: leave them out.", c.Kind)
	}
	if err := checkPatterns("applies to", c.AppliesTo); err != nil {
		return err
	}
	if err := checkPatterns("except in", c.ExceptIn); err != nil {
		return err
	}
	switch c.Kind {
	case MaxLines, MaxFiles:
		if c.Max < 1 || c.Max > maxCount {
			return fmt.Errorf("Give %s a number from 1 to %d.", c.Kind, maxCount)
		}
	case Touches, OnlyIn, CodeWithoutDocs:
		if len(c.Paths) == 0 {
			return fmt.Errorf("Add at least one path pattern to %s, like docs/**.", c.Kind)
		}
		if err := checkPatterns(string(c.Kind), c.Paths); err != nil {
			return err
		}
	case CodeWithoutTests:
		if len(c.Pairs) > MaxPairs {
			return fmt.Errorf("Keep code and test patterns to %d pairs at most.", MaxPairs)
		}
		for _, p := range c.Pairs {
			if p.Code == "" || p.Test == "" {
				return errors.New("Give each added pair both a code pattern and a test pattern, like **/*.go and **/*_test.go.")
			}
			if err := checkPatterns("code and test patterns", []string{p.Code, p.Test}); err != nil {
				return err
			}
		}
	case AddsPattern:
		if strings.TrimSpace(c.Pattern) == "" {
			return errors.New("Type the text to look for in added lines.")
		}
		if !utf8.ValidString(c.Pattern) {
			return errors.New("The text to look for has characters that can't be read: type it again.")
		}
		if n := utf8.RuneCountInString(c.Pattern); n > MaxPattern {
			return fmt.Errorf("The text to look for is %d characters: keep it to %d.", n, MaxPattern)
		}
		if c.Regexp {
			if _, err := regexp.Compile(c.Pattern); err != nil {
				return fmt.Errorf("The regular expression isn't valid (%s): fix it, or look for plain text instead.", regexpProblem(err))
			}
		}
	}
	return nil
}

// regexpProblem names what is wrong with a regular expression without
// quoting it.
func regexpProblem(err error) string {
	var se *syntax.Error
	if errors.As(err, &se) {
		return string(se.Code)
	}
	return "it can't be read"
}

func kindList() string {
	s := make([]string, len(Kinds))
	for i, k := range Kinds {
		s[i] = string(k)
	}
	return strings.Join(s, ", ")
}

// checkPatterns says what is wrong with a list of path patterns, or nil.
func checkPatterns(what string, pats []string) error {
	if len(pats) > MaxPaths {
		return fmt.Errorf("Keep %s to %d patterns at most.", what, MaxPaths)
	}
	for _, p := range pats {
		switch {
		case strings.TrimSpace(p) == "":
			return fmt.Errorf("Remove the empty pattern from %s.", what)
		case len(p) > MaxPathLen:
			return fmt.Errorf("A pattern in %s is longer than %d characters: shorten it.", what, MaxPathLen)
		case strings.HasPrefix(p, "/"):
			return fmt.Errorf("Write %s patterns from the repository root without a leading /, like internal/**.", what)
		case strings.IndexFunc(p, unicode.IsControl) >= 0:
			return fmt.Errorf("A pattern in %s has an invisible character: type it again.", what)
		}
		for _, seg := range strings.Split(p, "/") {
			if _, err := path.Match(seg, ""); err != nil {
				return fmt.Errorf("The pattern %q in %s isn't valid: check its [ and ] and \\.", p, what)
			}
		}
	}
	return nil
}

// Evaluate decides check c from in. A check that isn't valid fails.
func Evaluate(c Check, in Input) Result {
	if err := Validate(c); err != nil {
		return Result{Outcome: Fail, Reason: "The check can't be used: " + err.Error()}
	}
	if in.Incomplete {
		return Result{Outcome: Fail, Reason: "Not every changed file could be read, so it can't be checked"}
	}
	files := lookedAt(c, in.Files)
	if len(files) == 0 {
		return Result{Outcome: NotTouched, Reason: "Changes none of the files it looks at"}
	}
	switch c.Kind {
	case MaxLines:
		n := 0
		for _, f := range files {
			n += max(f.Additions, 0) + max(f.Deletions, 0)
		}
		if n > c.Max {
			return Result{Outcome: Fail, Reason: fmt.Sprintf("%s (most %d)", count(n, "line"), c.Max)}
		}
		return Result{Outcome: Pass, Reason: fmt.Sprintf("%s (most %d)", count(n, "line"), c.Max)}
	case MaxFiles:
		if len(files) > c.Max {
			return Result{Outcome: Fail, Reason: fmt.Sprintf("%s (most %d)", count(len(files), "file"), c.Max)}
		}
		return Result{Outcome: Pass, Reason: fmt.Sprintf("%s (most %d)", count(len(files), "file"), c.Max)}
	case Touches:
		for _, f := range files {
			if anyFold(c.Paths, f.Path) {
				return Result{Outcome: Fail, Reason: f.Path + " changed", File: f.Path}
			}
		}
		return Result{Outcome: Pass, Reason: "Changes none of " + list(c.Paths)}
	case OnlyIn:
		for _, f := range files {
			if !anyExact(c.Paths, f.Path) {
				return Result{Outcome: Fail, Reason: f.Path + " is outside " + list(c.Paths), File: f.Path}
			}
		}
		return Result{Outcome: Pass, Reason: "Every changed file is inside " + list(c.Paths)}
	case OutsidePaths:
		if in.Task == "" {
			return Result{Outcome: Pass, Reason: "names no task"}
		}
		if in.TaskPathsUnread {
			return Result{Outcome: Fail, Reason: "Can't read " + in.Task + "'s Paths just now"}
		}
		if in.NoTaskPaths {
			return Result{Outcome: Pass, Reason: in.Task + " names no files"}
		}
		for _, f := range files {
			if !anyExact(in.TaskPaths, f.Path) {
				return Result{Outcome: Fail, Reason: f.Path + " is outside " + in.Task + "'s Paths", File: f.Path}
			}
		}
		return Result{Outcome: Pass, Reason: "Every changed file is inside " + in.Task + "'s Paths"}
	case CodeWithoutTests:
		return codeWithoutTests(c, in, files)
	case CodeWithoutDocs:
		for _, f := range in.Files {
			if anyExact(c.Paths, f.Path) {
				return Result{Outcome: Pass, Reason: "Docs changed too: " + f.Path}
			}
		}
		return Result{Outcome: Fail, Reason: files[0].Path + " changed and nothing in " + list(c.Paths) + " did", File: files[0].Path}
	case AddsPattern:
		return addsPattern(c, files)
	}
	return Result{Outcome: Fail, Reason: "Unknown check"} // unreachable: Validate knows every kind
}

// lookedAt are the files of fs that c looks at: in applies to (every file
// when empty) and not in except in.
func lookedAt(c Check, fs []File) []File {
	var out []File
	for _, f := range fs {
		if len(c.AppliesTo) > 0 && !anyFold(c.AppliesTo, f.Path) {
			continue
		}
		if anyExact(c.ExceptIn, f.Path) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// codeWithoutTests passes when a test file changed, and fails when only code
// did. A file that is neither by any pattern, and may be code (holdsNoCode),
// is in a language whose tests aren't known here: then a reviewer answers,
// as "No code changed" would let it through unseen.
func codeWithoutTests(c Check, in Input, files []File) Result {
	pairs := append(append([]Pair(nil), in.Found...), c.Pairs...)
	code := make([]string, 0, len(pairs))
	tests := make([]string, 0, len(pairs))
	for _, p := range pairs {
		code = append(code, p.Code)
		tests = append(tests, p.Test)
	}
	// A test file changed anywhere in the pull request counts.
	for _, f := range in.Files {
		if anyExact(tests, f.Path) {
			return Result{Outcome: Pass, Reason: "Tests changed too: " + f.Path}
		}
	}
	for _, f := range files {
		if anyFold(code, f.Path) {
			return Result{Outcome: Fail, Reason: f.Path + " changed and no test file did", File: f.Path}
		}
	}
	for _, f := range files {
		if !holdsNoCode(f.Path) {
			return Result{Outcome: AskReviewer, Reason: CantTellTests, File: f.Path}
		}
	}
	return Result{Outcome: Pass, Reason: "No code changed"}
}

func addsPattern(c Check, files []File) Result {
	lines := 0
	for _, f := range files {
		if f.CutOff {
			return Result{Outcome: Fail, Reason: "The code host cut off the changes to " + f.Path + ", so they can't be checked", File: f.Path}
		}
		lines += len(f.Added)
	}
	if len(files) > ScanFiles || lines > ScanLines {
		return Result{Outcome: Fail, Reason: fmt.Sprintf("Too big to check (%s and %s added; most %d files or %d lines)",
			count(len(files), "file"), count(lines, "line"), ScanFiles, ScanLines)}
	}
	contains := func(s string) bool { return strings.Contains(s, c.Pattern) }
	if c.Regexp {
		re, err := regexp.Compile(c.Pattern)
		if err != nil { // Validate refused it already; fail closed anyway
			return Result{Outcome: Fail, Reason: "The regular expression isn't valid"}
		}
		contains = re.MatchString
	}
	for _, f := range files {
		for _, l := range f.Added {
			if contains(l.Text) {
				// File and line only: the line may hold a secret.
				return Result{Outcome: Fail, Reason: fmt.Sprintf("Added in %s:%d", f.Path, l.N), File: f.Path, Line: l.N}
			}
		}
	}
	return Result{Outcome: Pass, Reason: "No added line has it"}
}

// anyFold reports whether p matches one of pats, ignoring case: for
// patterns that can only make a check fail.
func anyFold(pats []string, p string) bool {
	p = strings.ToLower(p)
	for _, pat := range pats {
		if match.Glob(strings.ToLower(pat), p) {
			return true
		}
	}
	return false
}

// anyExact reports whether p matches one of pats, case and all: for
// patterns that can only make a check pass.
func anyExact(pats []string, p string) bool { return match.Any(pats, p) }

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// list names at most three patterns, then how many more.
func list(pats []string) string {
	if len(pats) <= 3 {
		return strings.Join(pats, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(pats[:3], ", "), len(pats)-3)
}
