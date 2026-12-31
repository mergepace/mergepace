// Package why turns the events about one pull request or one task into a
// timeline in plain words: what Mergepace decided and the reason, oldest
// first (trust design, section 6, "Who did what, and why"). It does no I/O:
// the caller hands it events it has already read.
//
// Every line is built from an event's kind and the facts in its detail,
// never from outside text, and never shows a kind or code as it is stored.
// A kind it doesn't know is left out.
package why

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/events"
)

// MaxLines is the most lines a timeline has, the note about older ones
// included.
const MaxLines = 500

// Line is one step of a timeline.
type Line struct {
	// At is when it happened; for a collapsed line, the first time.
	At time.Time
	// Until is the last time of a collapsed line (the same verdict seen
	// again and again); the zero time for a line that happened once.
	Until time.Time
	// Title is a few words: what happened.
	Title string
	// Reason is one sentence in plain words: why.
	Reason string
	// Waits: the step held the work back or went wrong (tests failed, a
	// merge rule not met, changes asked, held back), so the task page
	// shows it as waiting rather than done.
	Waits bool
}

// ForPR is the timeline of pull request pr, from the events about it.
func ForPR(evs []events.Event, pr int) []Line {
	if pr <= 0 {
		return nil
	}
	return build(evs, func(e events.Event) bool {
		if e.Kind == events.PRReverts {
			return e.PR == pr || e.Detail == strconv.Itoa(pr)
		}
		return e.PR == pr
	}, pr)
}

// ForTask is the timeline of task (its ref, such as "#41"), from the events
// about it.
func ForTask(evs []events.Event, task string) []Line {
	if task == "" {
		return nil
	}
	return build(evs, func(e events.Event) bool { return e.Task == task }, 0)
}

// ForTaskAndPR is the timeline of task and its pull request pr as one
// story (the task page, #192): the events about either, each once (the
// same event may be read with the task and with the pull request). Either
// may be empty or 0. failed is what was saved about pr's failed runs
// (#26): a failure it has names for names them ("Tests failed: TestX and
// 2 more"); one it hasn't reads as before.
func ForTaskAndPR(evs []events.Event, task string, pr int, failed ...events.FailedRun) []Line {
	if task == "" && pr <= 0 {
		return nil
	}
	seen := map[string]bool{}
	return build(evs, func(e events.Event) bool {
		forPR := pr > 0 && (e.PR == pr || (e.Kind == events.PRReverts && e.Detail == strconv.Itoa(pr)))
		if !forPR && (task == "" || e.Task != task) {
			return false
		}
		key := e.At.UTC().Format(time.RFC3339Nano) + "\x00" + e.Kind + "\x00" + e.Task + "\x00" + strconv.Itoa(e.PR) + "\x00" + e.Agent + "\x00" + e.Detail
		if seen[key] {
			return false
		}
		seen[key] = true
		return true
	}, max(pr, 0), failed...)
}

func build(evs []events.Event, about func(events.Event) bool, pr int, failed ...events.FailedRun) []Line {
	var picked []events.Event
	for _, e := range evs {
		if about(e) {
			picked = append(picked, e)
		}
	}
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].At.Before(picked[j].At) })
	picked = dropRepeatedMerge(picked)
	var out []Line
	allowedAt := -1 // index in out of the "Allowed to merge" line for the current commit
	for i, e := range picked {
		l, ok := word(e, pr)
		if !ok {
			continue
		}
		if e.Kind == events.CIFailed {
			if r, named := events.FailedRunOf(e, failed); named {
				l = failedLine(r)
			}
		}
		l.At = e.At
		if e.Kind == events.ClaimReleased && handedIn(picked, i) {
			l = Line{At: e.At, Title: "Handed in", Reason: "Its pull request is open."}
		}
		if e.Kind == events.PRPushed {
			allowedAt = -1
		}
		// The same answer for the same commit, from the check and from an
		// agent that asked: one line, from the first time to the last.
		if l.Title == "Allowed to merge" {
			if allowedAt >= 0 {
				out[allowedAt].Until = e.At
				continue
			}
			allowedAt = len(out)
		}
		// The same step again: the line it had, not another. A task held by
		// two others is held by each in turn, so a hold looks back over the
		// holds just before it.
		again := false
		for n := len(out) - 1; n >= 0 && out[n].Title == l.Title; n-- {
			if out[n].Reason == l.Reason {
				out[n].Until, again = e.At, true
				break
			}
			if e.Kind != events.TaskHeld {
				break
			}
		}
		if again {
			continue
		}
		out = append(out, l)
	}
	if len(out) > MaxLines {
		left := len(out) - (MaxLines - 1)
		first := Line{
			At:     out[left].At,
			Title:  "Older steps left out",
			Reason: fmt.Sprintf("%d older steps are not shown.", left),
		}
		out = append([]Line{first}, out[left:]...)
	}
	return out
}

// runEndedDetail: the claim was freed because its run ended: quietly with
// its pull request open ("run_ended"), or as a give-back whose noted reason
// is route.RunEndedWhy.
func runEndedDetail(d string) bool {
	d = strings.ToLower(strings.TrimSpace(d))
	return d == "run_ended" || d == "why: its run ended"
}

// handedIn: the claim given back at picked[i] was handed in with its pull
// request: that is open now, or opens within an hour. A claim that was
// never answered (start_silent) or was taken over is not. A claim freed
// because its run ended (run_ended) was handed in only when its pull
// request was open then: one that opens later was not the run's doing.
func handedIn(picked []events.Event, i int) bool {
	rel := picked[i]
	d := strings.ToLower(strings.TrimSpace(rel.Detail))
	if d == "start_silent" || strings.HasPrefix(d, "takeover") {
		return false
	}
	runEnded := runEndedDetail(d)
	open := false
	for _, e := range picked {
		if e.At.After(rel.At) {
			if !runEnded && (e.Kind == events.PROpened || e.Kind == events.PRReopened) && e.At.Sub(rel.At) <= time.Hour {
				return true
			}
			continue
		}
		switch e.Kind {
		case events.PROpened, events.PRReopened:
			open = true
		case events.PRClosed, events.PRMerged, events.MergeRecorded, events.ClaimDone:
			open = false
		}
	}
	return open
}

// dropRepeatedMerge leaves one line for one merge: the merge record
// (who merged, under which rule) stands for the plain "merged" event and
// for "done" that follow it within minutes.
func dropRepeatedMerge(picked []events.Event) []events.Event {
	const near = 10 * time.Minute
	out := make([]events.Event, 0, len(picked))
	for _, e := range picked {
		if e.Kind == events.PRMerged || e.Kind == events.ClaimDone {
			dup := false
			for _, m := range picked {
				if m.Kind == events.MergeRecorded || (e.Kind == events.ClaimDone && m.Kind == events.PRMerged) {
					if d := e.At.Sub(m.At); d >= -near && d <= near {
						dup = true
						break
					}
				}
			}
			if dup {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// word words one event; false when it isn't part of a timeline.
func word(e events.Event, pr int) (Line, bool) {
	who := name(e.Agent)
	field := func(i int) string {
		f := strings.Fields(e.Detail)
		if i < len(f) {
			return f[i]
		}
		return ""
	}
	l := func(title, reason string) (Line, bool) {
		return Line{Title: clean(title), Reason: clean(reason)}, true
	}
	// wait is a step that held the work back or went wrong.
	wait := func(title, reason string) (Line, bool) {
		out, ok := l(title, reason)
		out.Waits = true
		return out, ok
	}
	switch e.Kind {
	case events.ClaimGranted:
		return l("Started by "+who, "Mergepace gave this to "+who+" because its files were free.")
	case events.ClaimPathsAdded:
		return l("More files added", who+" asked for more files and none of them were in use.")
	case events.ClaimReleased:
		if e.Detail == "start_silent" {
			return l("Given back", "The agent that was started did not answer, so Mergepace freed it for another.")
		}
		if runEndedDetail(e.Detail) {
			return l("Run ended", who+"'s run ended, so Mergepace freed it for another agent.")
		}
		return l("Given back", who+" gave it back, so another agent can take it.")
	case events.ClaimExpired:
		return wait("Time ran out", "Nobody renewed it in time, so it went back to the list.")
	case events.ClaimDone:
		return l("Done", "Its pull request was merged or its task was finished.")
	case events.PROpened:
		return l("Pull request opened", "A pull request was opened for this work.")
	case events.PRReopened:
		return l("Pull request reopened", "It was opened again after being closed.")
	case events.PRClosed:
		return wait("Closed without merging", "It was closed and nothing was merged.")
	case events.PRPushed:
		return l("New commit", "The branch changed, so earlier checks and reviews are about an older commit.")
	case events.Review:
		if field(0) == "approved" {
			return l("Review: approved", "A reviewer approved this commit.")
		}
		return wait("Review: changes asked", "A reviewer asked for changes before it can merge.")
	case events.Approved:
		return l("Approval counted", who+" approved this commit through Mergepace, and the merge rules count it.")
	case events.ApproveRefused:
		if strings.HasPrefix(e.Detail, "base ") {
			return wait("Approval did not count", "The branch it merges into changed after the review began, so the reviewer looks again.")
		}
		return wait("Approval did not count", who+"'s account also takes tasks here, so its approval doesn't count as a review.")
	case events.ReviewHandedOut:
		return l("Handed to a reviewer", "Mergepace gave this commit to one reviewer so it is read once.")
	case events.ReviewHandoutEnded:
		return l("Review hand-out ended", "The reviewer's run ended or could not start, so another can be chosen.")
	case events.FixerStarted:
		_, rule := events.ParseFixerDetail(e.Detail)
		return l("Fixer started", "Mergepace started an agent to "+fixerWhy(rule)+".")
	case events.FixerEnded:
		return wait("Fixer stopped without a change", "The agent that was started to fix this ended and pushed nothing, so Mergepace can start another.")
	case events.MergeCheck:
		switch e.Detail {
		case "success":
			return l("Allowed to merge", "The merge rules are met.")
		case "failure":
			return wait("Blocked", "A merge rule is not met yet.")
		case "in_progress":
			return wait("Waiting", "Tests are running, or a review is still needed.")
		}
	case events.CanMerge:
		if field(0) == "yes" {
			return l("Allowed to merge", "An agent asked and the merge rules are met.")
		}
		if field(0) == "not_yet" {
			return wait("Blocked", "An agent asked and the merge rules are not met yet.")
		}
	case events.CIPassed:
		return l("Tests passed", "CI finished and every test passed.")
	case events.CIFailed:
		return wait("Tests failed", "CI finished and a test failed.")
	case events.TestsCancelled:
		return wait("Tests stopped", "A test run was stopped without a result, so it needs to run again.")
	case events.MergeFailed:
		return wait("Merge refused", "Mergepace tried to merge and the git host said no.")
	case events.BranchUpdated:
		return l("Branch brought up to date", "Only the base branch had moved, so Mergepace merged it in.")
	case events.PRRerunAfterMain:
		return l("Tests run again", "The tests failed while main was broken, so Mergepace updated the branch to run them again.")
	case events.MergeRecorded:
		m := events.ParseMerge(e.Detail)
		return l("Merged", mergeReason(m))
	case events.PRMerged:
		return l("Merged", "The pull request was merged.")
	case events.PRReverts:
		if pr != 0 && e.PR == pr {
			return l("Undoes #"+e.Detail, "This pull request reverts #"+e.Detail+".")
		}
		if pr != 0 {
			return l("Undone", "Pull request #"+strconv.Itoa(e.PR)+" reverts this merge.")
		}
	case events.StartHeld:
		return wait("No agent started", startHeld(e.Detail))
	case events.TaskHeld:
		return wait("Held back", taskHeld(e.Detail))
	case events.TaskAccepted:
		return l("Accepted by "+who, who+" accepted its text after it was edited, so Mergepace hands it out again.")
	}
	return Line{}, false
}

func mergeReason(m events.Merge) string {
	by := "Merged"
	switch m.By {
	case events.MergedByMergepace():
		by = "Mergepace merged it"
		if m.ByLabel {
			by += ", because it has the label"
		}
	case events.MergedByAgent():
		by = "An agent merged it"
	case events.MergedByPerson():
		by = "A person merged it"
	}
	s := by
	if m.Rule != "" {
		s += " under the rule \"" + m.Rule + "\""
	}
	switch {
	case !m.ApprovalsKnown:
	case len(m.Approvals) == 0 && m.MoreApprovals == 0:
		s += ", with no approvals counted"
	default:
		names := make([]string, 0, len(m.Approvals))
		for _, a := range m.Approvals {
			names = append(names, name(a))
		}
		s += ", with approvals from " + strings.Join(names, ", ")
		if m.MoreApprovals > 0 {
			s += fmt.Sprintf(" and %d more", m.MoreApprovals)
		}
	}
	return s + "."
}

func startHeld(code string) string {
	switch code {
	case "budget":
		return "The usage budget is used up."
	case "hourly_limit":
		return "The most agent starts for one hour were reached."
	case "paused":
		return "Starts are paused."
	case "main_broken":
		return "Tests are failing on the main branch, so fixing it comes first."
	case "no_launcher":
		return "No way to start an agent is set up."
	}
	return "Mergepace held the start back."
}

func taskHeld(detail string) string {
	kind, blocker, _ := strings.Cut(detail, " ")
	blocker = strings.TrimSpace(blocker)
	switch kind {
	case "files":
		if blocker != "" {
			return "Its files are in use by " + blocker + "."
		}
		return "Its files are in use."
	case "after":
		if blocker != "" {
			return "It waits for " + blocker + " to merge first."
		}
		return "It waits for another task to merge first."
	}
	return "Mergepace held it back for now."
}

// name is an agent or account name made safe to show: no underscores, so a
// stored word can't show through, and no longer than a name needs to be.
func name(s string) string {
	// Without the launcher and the start ID, as every page shows agents.
	s = agentname.Base(agentname.Plain(strings.TrimSpace(s)))
	if s == "" {
		return "an agent"
	}
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return s
}

// clean keeps stored words (those with an underscore) out of the lines.
func clean(s string) string { return strings.ReplaceAll(s, "_", "-") }

// failedLine is the line of a failed run whose names were saved (#26):
// the first name in the title, how many failed in the reason. The names
// are outside text, cut when saved (events.FailedName), and shown as they
// are: never through clean, which is for Mergepace's own words.
func failedLine(r events.FailedRun) Line {
	count := max(r.Count, len(r.Names))
	title := "Tests failed: " + r.Names[0]
	if count > 1 {
		title += fmt.Sprintf(" and %d more", count-1)
	}
	var reason string
	switch {
	case r.Jobs && count == 1:
		reason = "CI finished and the job " + r.Names[0] + " failed."
	case r.Jobs:
		reason = fmt.Sprintf("CI finished and %d jobs failed: %s.", count, listNames(r.Names, count))
	case count == 1:
		reason = "CI finished and the test " + r.Names[0] + " failed."
	default:
		reason = fmt.Sprintf("CI finished and %d tests failed: %s.", count, listNames(r.Names, count))
	}
	return Line{Title: title, Reason: reason, Waits: true}
}

// listNames is names in words: "A, B and C", or "A, B, C and others" when
// count is more than the names kept.
func listNames(names []string, count int) string {
	if count > len(names) {
		return strings.Join(names, ", ") + " and others"
	}
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// fixerWhy is what a fixer was started for, by the rule that started it.
func fixerWhy(rule string) string {
	switch rule {
	case "changes":
		return "answer the changes a review asked for"
	case "ci_failing":
		return "fix the failing tests"
	case "conflict":
		return "fix the merge conflict"
	case "checks":
		return "run the checks before merging"
	}
	return "fix this"
}
