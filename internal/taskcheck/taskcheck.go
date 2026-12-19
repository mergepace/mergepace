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
)

// LongBody is the body length, in bytes, past which a task with MaxLongPaths
// or fewer Paths gets a warning.
const (
	LongBody     = 8000
	MaxLongPaths = 3
)

// Kind says which check found a Problem.
type Kind string

const (
	NoPaths      Kind = "no_paths"      // the task lists no files
	PathNoMatch  Kind = "path_no_match" // a Paths entry matches no file and isn't marked "(new)" (What's new entries need no mark)
	UnknownAfter Kind = "unknown_after" // an After: number that doesn't exist
	NoDoneWhen   Kind = "no_done_when"  // no "Done when" checklist line
	LongText     Kind = "long_body"     // a very long body for few Paths (warning only)
	NoTestFile   Kind = "no_test_file"  // a source file's existing test file isn't in Paths (warning only)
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
	if len(t.Paths) == 0 {
		out = append(out, Problem{Kind: NoPaths,
			Message: "This task has no Paths line: add one listing the files it changes."})
	}
	for _, p := range t.Paths {
		p = strings.TrimSpace(p)
		if p == "" || markedNew(t.Body, p) || isWhatsNew(p) {
			continue
		}
		if !matchesAny(p, files) {
			if looksNew(p, files) {
				out = append(out, Problem{Kind: NewFileNote, Warning: true, Subject: p,
					Message: fmt.Sprintf("The Paths entry %q is a new file: it is accepted because its folder exists and its name is a test or doc name. Add \"(new)\" after it to say so.", p)})
				continue
			}
			out = append(out, Problem{Kind: PathNoMatch, Subject: p,
				Message: fmt.Sprintf("The Paths entry %q matches no file: fix the name, or add \"(new)\" after it if the task creates it.", p)})
		}
	}
	for _, n := range t.After {
		if known == nil || !known(n) {
			out = append(out, Problem{Kind: UnknownAfter, Subject: fmt.Sprintf("#%d", n),
				Message: fmt.Sprintf("After: #%d is not a task Mergepace knows: fix the number or remove the line.", n)})
		}
	}
	out = append(out, noTestFiles(t.Paths, files)...)
	if !hasDoneWhen(t.Body) {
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
func matchesAny(pattern string, files []string) bool {
	dir := strings.TrimSuffix(pattern, "/") + "/"
	m := match.Compile(pattern)
	for _, f := range files {
		if f == pattern || strings.HasPrefix(f, dir) || m.Match(f) {
			return true
		}
	}
	return false
}

// whatsNewDir is where What's new entries live. An entry is always a new
// file, so a Paths entry under it never needs "(new)".
const whatsNewDir = "docs/guide/whats-new/"

// isWhatsNew reports whether a Paths entry is under the What's new folder.
func isWhatsNew(p string) bool { return strings.HasPrefix(p, whatsNewDir) }

// markedNew reports whether the body writes "(new)" right after path, as in
// "internal/x/** (new)". The task sources drop the mark when they parse
// Paths, so it is read from the body.
func markedNew(body, path string) bool {
	for rest := body; ; {
		i := strings.Index(rest, path)
		if i < 0 {
			return false
		}
		rest = rest[i+len(path):]
		if strings.HasPrefix(strings.TrimLeft(rest, " \t"), "(new)") {
			return true
		}
	}
}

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

// hasDoneWhen reports whether body has a "Done when" with something under
// it: a heading ("## Done when") or label ("Done when:", "**Done when:**")
// followed by list lines (checklist or plain bullets, or numbered), or a
// label with text on the same line ("**Done when:** it works").
func hasDoneWhen(body string) bool {
	in := false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		heading := strings.HasPrefix(t, "#")
		low := strings.TrimLeft(t, "#*_ \t")
		if len(low) >= 9 && strings.EqualFold(low[:9], "done when") {
			rest := strings.TrimLeft(low[9:], "*_ \t")
			label, hasColon := strings.CutPrefix(rest, ":")
			if !heading && !hasColon {
				if rest != "" {
					in = false // ordinary prose that starts with the words
					continue
				}
			}
			if hasColon && strings.Trim(label, "*_ \t") != "" {
				return true
			}
			in = true
			continue
		}
		if !in {
			continue
		}
		if listLine(t) {
			return true
		}
		if t != "" {
			in = false
		}
	}
	return false
}

// listLine reports whether t is a non-empty list line: "- x", "* x",
// "- [ ] x" or "1. x".
func listLine(t string) bool {
	rest := ""
	switch {
	case strings.HasPrefix(t, "- "), strings.HasPrefix(t, "* "), strings.HasPrefix(t, "+ "), strings.HasPrefix(t, "• "):
		_, rest, _ = strings.Cut(t, " ")
	default:
		i := 0
		for i < len(t) && t[i] >= '0' && t[i] <= '9' {
			i++
		}
		if i == 0 || i > 3 || i+1 >= len(t) || (t[i] != '.' && t[i] != ')') || t[i+1] != ' ' {
			return false
		}
		rest = t[i+2:]
	}
	rest = strings.TrimSpace(rest)
	for _, box := range []string{"[ ]", "[x]", "[X]"} {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, box))
	}
	return rest != ""
}
