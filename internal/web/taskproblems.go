package web

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/taskcheck"
)

// Task problems (#156, part 2a): an Up next task that taskcheck.Check finds
// something wrong with shows it in one line, "Needs a look: After #999
// doesn't exist", or "Worth a look: …" for a warning. Nothing is read from
// the code host: the files are the tree cache's (no tree kept, or not all of
// it: the Paths check is skipped, as a file it lacks may still exist), and a number "doesn't exist" only when the router has
// read it and the git host said it isn't there (Queued.AfterMissing). A
// task with no Paths line keeps its suggested files and isn't also told
// "no Paths". The task's text is outside text: only what taskcheck reads
// counts, and nothing here changes a rule.

// taskProblems is each of queue's tasks' notices, in the same order (nil
// where there is nothing to say), or nil when none has any. suggested is
// suggestFiles' answer for queue.
func (s *Server) taskProblems(repo string, queue []route.Queued, suggested [][]string) [][]*uiNotice {
	var files []string
	haveTree := false
	if len(queue) > 0 {
		if tree, ok := s.trees().Cached(repo); ok && tree != nil && tree.Whole() {
			files, haveTree = tree.Files, true
		}
	}
	var out [][]*uiNotice
	for i, t := range queue {
		missing := t.AfterMissing
		known := func(n int) bool { return !slices.Contains(missing, n) }
		var hasSuggestion bool
		if i < len(suggested) {
			hasSuggestion = len(suggested[i]) > 0
		}
		var needs, worth []string
		for _, p := range taskcheck.Check(t.Check, known, files) {
			switch {
			case p.Kind == taskcheck.PathNoMatch && !haveTree:
				continue
			case p.Kind == taskcheck.NoPaths && hasSuggestion:
				continue
			}
			if p.Warning {
				worth = append(worth, problemText(p))
			} else {
				needs = append(needs, problemText(p))
			}
		}
		if route.PathsLines(t.Check.Body) > 1 {
			worth = append(worth, "Two Paths lines: only the last one counts.")
		}
		if route.HasExampleText(t.Check.Body) {
			needs = append(needs, route.ExampleTextSays()) // not handed out until it is replaced (#1793)
		}
		for _, ref := range route.NotInTool(t.WaitsFor) {
			needs = append(needs, "After: "+ref)
		}
		n := problemNotices(needs, worth)
		if n == nil {
			continue
		}
		if out == nil {
			out = make([][]*uiNotice, len(queue))
		}
		out[i] = n
	}
	return out
}

// problemNotices is the "Needs a look" and "Worth a look" lines, in that
// order; nil for none.
func problemNotices(needs, worth []string) []*uiNotice {
	var out []*uiNotice
	if len(needs) > 0 {
		out = append(out, &uiNotice{Tone: toneWarn, Text: "Needs a look: " + strings.Join(needs, "; ")})
	}
	if len(worth) > 0 {
		out = append(out, &uiNotice{Text: "Worth a look: " + strings.Join(worth, "; ")})
	}
	return out
}

// problemText is one problem as a short phrase.
func problemText(p taskcheck.Problem) string {
	switch p.Kind {
	case taskcheck.NoPaths:
		return "no Paths line"
	case taskcheck.PathNoMatch:
		return fmt.Sprintf("%s matches no file (add \"(new)\" if the task creates it)", p.Subject)
	case taskcheck.UnknownAfter:
		return fmt.Sprintf("After %s doesn't exist", p.Subject)
	case taskcheck.NoDoneWhen:
		return "no \"Done when\" checklist"
	case taskcheck.NoTestFile:
		return fmt.Sprintf("%s isn't in Paths (the tests of a listed file)", p.Subject)
	case taskcheck.WidePath:
		return fmt.Sprintf("%s covers so many files that the task waits for nearly all other work; name the files", p.Subject)
	case taskcheck.LongText:
		return "the text is very long for so few files; consider splitting it"
	}
	return p.Message
}

// TaskProblems is Up next task i's problem lines; nil for none.
func (d liveData) TaskProblems(i int) []*uiNotice {
	if i < 0 || i >= len(d.Problems) {
		return nil
	}
	return d.Problems[i]
}
