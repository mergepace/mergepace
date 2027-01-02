// The finders Find calls: one function per kind of stuck item.

package stuck

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/wording"
)

// DoneElsewhere is an open pull request whose task (Issue) was done by
// another, merged pull request (By), open since Since.
type DoneElsewhere struct {
	PR, Issue, By int
	Since         time.Time
}

// NotNeeded says that an open pull request's task issue was done by merged
// pull request by: the one sentence for it, on every page and in can_merge.
func NotNeeded(issue, by int) string {
	return fmt.Sprintf("Not needed: #%d already did its task #%d.", by, issue)
}

// NotNeededFix is what a person does about a pull request that is NotNeeded.
func NotNeededFix(pr, issue int) string {
	return fmt.Sprintf("Close #%d. If it adds something, write \"Part of #%d\" in its description instead of \"Closes #%d\", and it goes on.", pr, issue, issue)
}

// doneElsewhereItems lists one task_done_elsewhere item per pull request of
// f.Done, oldest first.
func doneElsewhereItems(f Facts) []Item {
	var out []Item
	for _, d := range f.Done {
		if d.Since.IsZero() || d.PR <= 0 || d.Issue <= 0 || d.By <= 0 {
			continue
		}
		out = append(out, Item{Kind: TaskDoneElsewhere, Ref: fmt.Sprintf("PR #%d", d.PR), Since: d.Since,
			Why: NotNeeded(d.Issue, d.By) + " It holds no files, and no agent works on it.", Fix: NotNeededFix(d.PR, d.Issue)})
	}
	slices.SortStableFunc(out, func(a, b Item) int { return a.Since.Compare(b.Since) })
	return out
}

// IssueDone is an open issue that merged pull request By already closed,
// merged at Since.
type IssueDone struct {
	Issue, By int
	Since     time.Time
}

// issueDoneItems lists one issue_done_elsewhere item per issue of
// f.IssuesDone, oldest first, at most MaxItems. One with no known time
// isn't listed, as for the others.
func issueDoneItems(f Facts) []Item {
	var out []Item
	for _, d := range f.IssuesDone {
		if d.Since.IsZero() || d.Issue <= 0 || d.By <= 0 {
			continue
		}
		out = append(out, Item{Kind: IssueDoneElsewhere, Ref: fmt.Sprintf("#%d", d.Issue), Since: d.Since,
			Why: fmt.Sprintf("#%d is still open, but #%d already fixed it and merged.", d.Issue, d.By),
			Fix: fmt.Sprintf("Close #%d: #%d already fixed it.", d.Issue, d.By)})
	}
	slices.SortStableFunc(out, func(a, b Item) int { return a.Since.Compare(b.Since) })
	return out[:min(len(out), MaxItems)]
}

// pullBlocksItems lists one pull_blocks_tasks item per pull request of
// f.Blocking that blocks a task, the longest waiting first. A pull request
// with no known time isn't listed, as for the others.
func pullBlocksItems(f Facts) []Item {
	var out []Item
	for _, b := range f.Blocking {
		if b.PR <= 0 || len(b.Tasks) == 0 || b.Since.IsZero() {
			continue
		}
		pr := fmt.Sprintf("PR #%d", b.PR)
		out = append(out, Item{Kind: PullBlocksTasks, Ref: pr, Since: b.Since,
			Why: fmt.Sprintf("%s (green CI) holds files that %s %s wait%s on.", pr, wording.Plural(len(b.Tasks), "task", "tasks"), wording.AndList(b.Tasks), wording.Plural(len(b.Tasks), "s", "")),
			Fix: fmt.Sprintf("Review or merge %s, or close it to free its files.", pr)})
	}
	slices.SortStableFunc(out, func(a, b Item) int { return a.Since.Compare(b.Since) })
	return out[:min(len(out), MaxItems)]
}

func isAre(n int) string { return wording.Plural(n, "is", "are") }

// flakyItems lists a flaky_test item for each test that failed and then
// passed on one commit in the last FlakyWindow, or for each job when the
// code host named no tests ("matched by job only"), the most often first.
// One that FlakyQuietMerges pull requests merged after is left out. The fix
// is a task to copy. Tests that only ever failed together are one
// item (flakyTogether).
func flakyItems(f Facts) []Item {
	by := map[string]*flakyUnit{}
	var order []string
	for _, e := range f.Events {
		if e.Kind != events.Flaky || e.At.IsZero() || f.Now.Sub(e.At) > FlakyWindow || e.At.After(f.Now) {
			continue
		}
		commit, job, tests := events.ParseFlaky(e.Detail)
		names, jobOnly := tests, false
		if len(names) == 0 {
			names, jobOnly = []string{job}, true
		}
		for _, n := range names {
			if n == "" {
				continue
			}
			key := fmt.Sprintf("%t\x00%s", jobOnly, n)
			u := by[key]
			if u == nil {
				u = &flakyUnit{name: n, jobOnly: jobOnly, job: job, commits: map[string]bool{}}
				by[key] = u
				order = append(order, key)
			}
			if u.first.IsZero() || e.At.Before(u.first) {
				u.first = e.At
			}
			if e.At.After(u.last) {
				u.last = e.At
			}
			if !u.commits[commit] {
				u.commits[commit] = true
				if e.PR > 0 {
					u.prs++
				} else {
					u.main++
				}
			}
		}
	}
	units := make([]*flakyUnit, 0, len(order))
	for _, k := range order {
		if u := by[k]; !quietSince(f.Merges, u.last) {
			units = append(units, u)
		}
	}
	slices.SortStableFunc(units, func(a, b *flakyUnit) int {
		if d := len(b.commits) - len(a.commits); d != 0 {
			return d
		}
		return a.first.Compare(b.first)
	})
	together, units := flakyTogether(units)
	out := make([]Item, 0, len(together)+len(units))
	for _, g := range together {
		out = append(out, flakyGroupItem(g, f.FlakyTasks))
	}
	units = units[:min(len(units), max(0, MaxFlakyItems-len(out)))]
	for _, u := range units {
		times := len(u.commits)
		what, only := "The test", ""
		if u.jobOnly {
			what, only = "The CI job", " The code host named no tests (matched by job only): the job's failed runs show which one."
		}
		why := fmt.Sprintf("%s %s failed, then passed on the same commit, %d %s in the last 7 days (%d on main, %d on pull requests).%s",
			what, u.name, times, wording.Plural(times, "time", "times"), u.main, u.prs, only)
		task := fmt.Sprintf("Flaky test: %s. It failed and then passed on the same commit %d %s in the last 7 days. Find why it is not reliable and fix that; don't skip it or add retries. Done when: it passes 50 times in a row.",
			u.name, times, wording.Plural(times, "time", "times"))
		if u.jobOnly {
			task += " Matched by job only: look at the job's failed runs to find the test."
		}
		if t, ok := taskFor(f.FlakyTasks, u.name); ok {
			// An open task already names it: link to that, no copy (#67).
			out = append(out, Item{Kind: FlakyTest, Ref: u.name, Since: u.last, Why: why, Fix: beingFixedFix + t.Ref, Link: t.URL})
			continue
		}
		out = append(out, Item{Kind: FlakyTest, Ref: u.name, Since: u.last, Why: why, Fix: copyTaskFix + "\"" + task + "\"", Copy: task})
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// AskedFix is the needs_answer item's fix for question label label.
func AskedFix(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "the question label"
	}
	return "Answer the question on the issue, then remove " + label + " and put the task label back."
}

// askedItems are the needs_answer items: one for each of f.Asked still
// waiting for an answer, the longest waiting first, and a question_settled
// item for each one whose questions are all answered; at most MaxItems of
// both. An item with no known time isn't listed, as for the others.
func askedItems(f Facts) []Item {
	asked := slices.Clone(f.Asked)
	slices.SortStableFunc(asked, func(a, b Asked) int { return a.Since.Compare(b.Since) })
	var out []Item
	for _, a := range asked {
		if a.Ref == "" || a.Since.IsZero() {
			continue
		}
		if a.Settled {
			if len(out) == MaxItems {
				break
			}
			out = append(out, Item{Kind: QuestionSettled, Ref: a.Ref, Since: a.Since, Link: a.Link,
				RemoveLabel: f.QuestionLabel,
				Why:         fmt.Sprintf("No open question left on %s.", a.Ref),
				Fix:         settledFix(f.QuestionLabel, a.NotTask)})
			continue
		}
		if f.Now.Sub(a.Since) < NeedsAnswerAfter {
			continue
		}
		if len(out) == MaxItems {
			break
		}
		why := fmt.Sprintf("%s has waited %s for an answer to a question.", a.Ref, Duration(f.Now.Sub(a.Since)))
		if a.Line != "" {
			why = fmt.Sprintf("%s has waited %s for an answer: %s", a.Ref, Duration(f.Now.Sub(a.Since)), a.Line)
		}
		out = append(out, Item{Kind: NeedsAnswer, Ref: a.Ref, Since: a.Since, Link: a.Link, Why: why,
			Fix: AskedFix(f.QuestionLabel)})
	}
	return out
}

// settledFix is the question_settled item's fix: handing out is only said
// for an issue that is a task.
func settledFix(label string, notTask bool) string {
	if notTask {
		return "Remove " + labelName(label) + "."
	}
	return "Remove " + labelName(label) + " so it is handed out again."
}

// labelName is label, or "the question label" when none is set.
func labelName(label string) string {
	if label = strings.TrimSpace(label); label != "" {
		return label
	}
	return "the question label"
}

// unreadItems are the paths_unread items: one for each of f.Unread, the
// longest waiting first, at most MaxItems. A task with no known time isn't
// listed, as for the others.
func unreadItems(f Facts) []Item {
	unread := slices.Clone(f.Unread)
	slices.SortStableFunc(unread, func(a, b UnreadPaths) int { return a.Since.Compare(b.Since) })
	var out []Item
	for _, u := range unread {
		if u.Ref == "" || u.Since.IsZero() {
			continue
		}
		if len(out) == MaxItems {
			break
		}
		out = append(out, Item{Kind: PathsUnread, Ref: u.Ref, Since: u.Since,
			Why: fmt.Sprintf("%s isn't handed out: its %s can't be read (%s).", u.Ref, unreadLine(u), u.Entry),
			Fix: unreadFix(u)})
	}
	return out
}

// unreadFix is a paths_unread item's fix: what to change on the Paths line
// when the reason is known, else the entry to correct.
func unreadFix(u UnreadPaths) string {
	if u.Fix != "" {
		return "Edit the issue's " + unreadLine(u) + ": " + u.Fix + "."
	}
	return "Correct the issue's " + unreadLine(u) + ": " + u.Entry
}

// unreadLine names the line that can't be read.
func unreadLine(u UnreadPaths) string {
	if u.Both {
		return "Paths line and After: line"
	}
	if u.After {
		return "After: line"
	}
	return "Paths line"
}

// notTaskItems are the waiting_not_task items: one for each set of issues
// that tasks wait for, however many tasks wait for it (one row per cause),
// the longest waiting first, at most MaxItems. The item's Ref and Since are
// the longest waiting task's; its Why names every waiting task. A task with
// no known time isn't listed, as for the others.
func notTaskItems(f Facts) []Item {
	waits := slices.Clone(f.NotTask)
	slices.SortStableFunc(waits, func(a, b NotTaskWait) int { return a.Since.Compare(b.Since) })
	type cause struct {
		on    []string
		tasks []string // the longest waiting first
		since time.Time
	}
	var causes []*cause
	byOn := map[string]*cause{}
	for _, w := range waits {
		if w.Ref == "" || len(w.On) == 0 || w.Since.IsZero() {
			continue
		}
		key := strings.Join(slices.Sorted(slices.Values(w.On)), " ")
		c := byOn[key]
		if c == nil {
			c = &cause{on: w.On, since: w.Since}
			byOn[key] = c
			causes = append(causes, c)
		}
		if !slices.Contains(c.tasks, w.Ref) {
			c.tasks = append(c.tasks, w.Ref)
		}
	}
	var out []Item
	for _, c := range causes {
		if len(out) == MaxItems {
			break
		}
		on := wording.AndList(c.on)
		why := fmt.Sprintf("%s waits for %s, which %s for agents.", c.tasks[0], on, notTaskIs(len(c.on)))
		if len(c.tasks) > 1 {
			why = fmt.Sprintf("%s %s %d tasks (%s), and %s for agents.", on, notTaskBlocks(len(c.on)), len(c.tasks),
				strings.Join(c.tasks, ", "), notTaskIs(len(c.on)))
		}
		out = append(out, Item{Kind: WaitingNotTask, Ref: c.tasks[0], Since: c.since, Why: why, Fix: wording.NotTaskFix(c.on)})
	}
	return out
}

func notTaskBlocks(n int) string {
	if n == 1 {
		return "blocks"
	}
	return "block"
}

func notTaskIs(n int) string {
	if n == 1 {
		return "isn't a task"
	}
	return "aren't tasks"
}
