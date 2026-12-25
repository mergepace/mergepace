// Package taskcheck finds what is wrong with a task before an agent is
// handed it: no Paths, a Paths entry that matches no file, an After: number
// that doesn't exist, or no "Done when" checklist. It does no I/O: the
// caller passes the task's parsed fields, a way to ask whether a task number
// exists and the repository's file list.
//
// The task's body is outside text. Check only reads the fields named above
// and changes no rule or permission.
package taskcheck

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/taskform"
)

// LongBody is the body length, in bytes, past which a task with MaxLongPaths
// or fewer Paths gets a warning.
const (
	LongBody     = 8000
	MaxLongPaths = 3
	// WideFiles is how many files one Paths entry matches before it gets a
	// warning.
	WideFiles = 100
)

// Kind says which check found a Problem.
type Kind string

const (
	NoPaths      Kind = "no_paths"      // the task lists no files
	PathNoMatch  Kind = "path_no_match" // a Paths entry matches no file and isn't marked "(new)" (What's new entries need no mark; warning only: it is nearly always a file the task creates)
	UnknownAfter Kind = "unknown_after" // an After: number that doesn't exist
	NoDoneWhen   Kind = "no_done_when"  // no "Done when" checklist line
	LongText     Kind = "long_body"     // a very long body for few Paths (warning only)
	NoTestFile   Kind = "no_test_file"  // a source file's existing test file isn't in Paths (warning only)
	WidePath     Kind = "wide_path"     // a Paths entry that matches so many files that other work nearly always holds one (warning only)
	NewFileNote  Kind = "new_file_note" // a Paths entry for a file that doesn't exist yet, in a folder that does, named like a test or doc (warning only)
)

// Problem is one thing to fix in a task.
type Problem struct {
	Kind    Kind
	Warning bool   // true: worth saying, but the task is still handed out
	Subject string // the Paths entry or After: number it is about, if any
	Message string // a plain sentence that says what to fix
}

// Task is what Check reads.
type Task struct {
	Body  string   // the task's text
	Paths []string // its Paths, as the task source parsed them
	After []int    // its After: numbers, as the task source parsed them
}

// Check returns the problems of t, in the order Paths, After:, Done when,
// length; nil when there are none. known says whether a task number exists;
// files is the repository's file list.
func Check(t Task, known func(ref int) bool, files []string) []Problem {
	var out []Problem
	form := taskform.Read(t.Body)
	if len(t.Paths) == 0 {
		out = append(out, Problem{Kind: NoPaths,
			Message: "This task has no Paths line: add one listing the files it changes."})
	}
	for _, p := range t.Paths {
		p = strings.TrimSpace(p)
		if p == "" || form.IsNew(p) || isWhatsNew(p) {
			continue
		}
		if n := countMatches(p, files); n >= WideFiles {
			out = append(out, Problem{Kind: WidePath, Warning: true, Subject: p,
				Message: fmt.Sprintf("The Paths entry %q covers %d files or more: the task waits while any other work changes one of them. Name the files or a smaller folder.", p, n)})
		} else if n == 0 {
			if looksNew(p, files) {
				out = append(out, Problem{Kind: NewFileNote, Warning: true, Subject: p,
					Message: fmt.Sprintf("The Paths entry %q is a new file: it is accepted because its folder exists and its name is a test or doc name. Add \"(new)\" after it to say so.", p)})
				continue
			}
			out = append(out, Problem{Kind: PathNoMatch, Warning: true, Subject: p,
				Message: fmt.Sprintf("The Paths entry %q matches no file: if the task creates it, add \"(new)\" after it; otherwise fix the name.", p)})
		}
	}
	for _, n := range t.After {
		if known == nil || !known(n) {
			out = append(out, Problem{Kind: UnknownAfter, Subject: fmt.Sprintf("#%d", n),
				Message: fmt.Sprintf("After: #%d is not a task Mergepace knows: fix the number or remove the line.", n)})
		}
	}
	out = append(out, noTestFiles(t.Paths, files)...)
	if len(form.DoneWhen) == 0 {
		out = append(out, Problem{Kind: NoDoneWhen,
			Message: "This task has no \"Done when\" checklist: add one with at least one \"- [ ]\" line."})
	}
	if len(t.Body) > LongBody && len(t.Paths) <= MaxLongPaths {
		out = append(out, Problem{Kind: LongText, Warning: true,
			Message: fmt.Sprintf("This task's text is very long (over %d characters) for %d or fewer files: consider splitting it into smaller tasks.", LongBody, MaxLongPaths)})
	}
	return out
}

// noTestFiles warns, for each Paths entry that is a plain source file, when
// its test file exists in files, no Paths entry covers that test file, and
// no entry names another test file in the same folder. With no files there
// is nothing to compare, so no warning.
func noTestFiles(paths, files []string) []Problem {
	if len(files) == 0 {
		return nil
	}
	var out []Problem
	for _, p := range paths {
		p = strings.TrimSpace(p)
		for _, tf := range match.TestFilesOf(p) {
			if !slices.Contains(files, tf) || coversTest(paths, tf) {
				continue
			}
			out = append(out, Problem{Kind: NoTestFile, Warning: true, Subject: tf,
				Message: fmt.Sprintf("%s isn't in Paths (the tests of a listed file): add it, or the agent may have to stop and ask.", tf)})
		}
	}
	return out
}

// coversTest reports whether a Paths entry covers test file tf (exactly, as
// a folder or as a glob) or names another test file in tf's folder.
func coversTest(paths []string, tf string) bool {
	dir := path.Dir(tf)
	for _, q := range paths {
		q = strings.TrimSpace(q)
		if q != "" && matchesAny(q, []string{tf}) {
			return true
		}
		if match.IsTestFile(q) && path.Dir(q) == dir {
			return true
		}
	}
	return false
}

// matchesAny reports whether pattern names a file: exactly, as a folder
// (with or without a trailing slash) or as a glob.
func matchesAny(pattern string, files []string) bool { return countMatches(pattern, files) > 0 }

// countMatches is how many files pattern names, as matchesAny reads it; it
// stops at WideFiles, and at 1 for a file's own name.
func countMatches(pattern string, files []string) int {
	dir := strings.TrimSuffix(pattern, "/") + "/"
	m := match.Compile(pattern)
	n := 0
	for _, f := range files {
		if f == pattern {
			return 1
		}
		if strings.HasPrefix(f, dir) || m.Match(f) {
			if n++; n == WideFiles {
				break
			}
		}
	}
	return n
}

// whatsNewDir is where What's new entries live. An entry is always a new
// file, so a Paths entry under it never needs "(new)".
const whatsNewDir = "docs/guide/whats-new/"

// isWhatsNew reports whether a Paths entry is under the What's new folder.
func isWhatsNew(p string) bool { return strings.HasPrefix(p, whatsNewDir) }

// looksNew reports whether p is a plain file that doesn't exist yet but
// plausibly is one the task creates: its folder holds files and its name is
// a test file's or a doc's. A path in a folder that doesn't exist, or a
// source file, still needs "(new)".
func looksNew(p string, files []string) bool {
	if strings.ContainsAny(p, "*?[") || strings.HasSuffix(p, "/") {
		return false
	}
	if !match.IsTestFile(p) && path.Ext(p) != ".md" {
		return false
	}
	dir := path.Dir(p)
	if dir == "." {
		return len(files) > 0
	}
	dir += "/"
	for _, f := range files {
		if strings.HasPrefix(f, dir) {
			return true
		}
	}
	return false
}
