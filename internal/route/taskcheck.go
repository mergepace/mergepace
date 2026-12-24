package route

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/taskcheck"
	"github.com/mergepace/mergepace/internal/taskform"
)

// CheckTask is what taskcheck reads for t.
func CheckTask(t Task) taskcheck.Task {
	c := taskcheck.Task{Body: t.checkText(), Paths: slices.Clone(t.Paths)}
	for _, a := range t.after {
		if n, err := strconv.Atoi(strings.TrimPrefix(a, "#")); err == nil {
			c.After = append(c.After, n)
		}
	}
	return c
}

// checkText is the text taskcheck reads: CheckText, or for a task with none
// (Mergepace's own list) its DoneWhen, as a "Done when" line.
func (t Task) checkText() string {
	if t.CheckText != "" || strings.TrimSpace(t.DoneWhen) == "" {
		return t.CheckText
	}
	return CutCheckText("Done when: " + strings.Join(strings.Fields(t.DoneWhen), " "))
}

// CutCheckText is body cut to MaxCheckText at a character boundary, for
// Task.CheckText.
func CutCheckText(body string) string {
	if len(body) <= MaxCheckText {
		return body
	}
	body = body[:MaxCheckText]
	for len(body) > 0 && !utf8.ValidString(body) {
		body = body[:len(body)-1]
	}
	return body
}

// Form is the task's text read as the one task format: what an agent gets
// beside the title and link. Outside text: data only.
func (t Task) Form() taskform.Task { return taskform.Read(t.BodyText()) }

// The results of CachedTaskChecks, as task_seen's Detail says them.
const (
	CheckPassed  = "passed"  // no problem that needs a fix (warnings alone count as passed)
	CheckFailed  = "failed"  // a problem that needs a fix
	CheckUnknown = "unknown" // a part of the check couldn't run, and nothing else failed
)

// CachedTaskChecks says, for each task in repo's cached ready list (by
// ref), whether it passes the task check: CheckPassed, CheckFailed or
// CheckUnknown. It reads no task source and no code host: files come from
// the shared tree cache, and an After: number counts as known only when it
// is in the cached list. A part that can't run (no whole saved file list, an
// After: number the list doesn't show) is never a pass: the result is
// CheckUnknown unless something else already failed. ok is false when no
// list is cached. It holds no text from a task.
func (r *Router) CachedTaskChecks(repo string) (checks map[string]string, ok bool) {
	r.mu.Lock()
	c, found := r.tasks[strings.ToLower(repo)]
	fresh := found && r.now().Sub(c.at) < r.taskTTL()
	var tasks []Task
	if fresh {
		tasks = slices.Clone(c.tasks)
	}
	r.mu.Unlock()
	if !fresh {
		return nil, false
	}
	var files []string
	haveTree := false
	if tree, cached := r.TreeCache().Cached(repo); cached && tree != nil && tree.Whole() {
		files, haveTree = tree.Paths(), true
	}
	listed := map[int]bool{}
	for _, t := range tasks {
		if n, err := strconv.Atoi(strings.TrimPrefix(t.Ref, "#")); err == nil {
			listed[n] = true
		}
	}
	checks = make(map[string]string, len(tasks))
	for _, t := range tasks {
		ct := CheckTask(t)
		unknown := !haveTree
		for _, n := range ct.After {
			if !listed[n] {
				unknown = true
			}
		}
		result := CheckPassed
		for _, p := range taskcheck.Check(ct, func(int) bool { return true }, files) {
			if !p.Warning {
				result = CheckFailed
				break
			}
		}
		if result == CheckPassed && unknown {
			result = CheckUnknown
		}
		checks[t.Ref] = result
	}
	return checks, true
}
