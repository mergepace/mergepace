package route

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/taskform"
	"github.com/mergepace/mergepace/internal/wording"
)

// FlakyIssues is the optional part of a code host's adapter that keeps one
// task issue per flaky test (launch design, "Flaky tests don't stop the
// team"), next to StatusIssueWriter's FindIssue. It writes to the
// repository, so it is used only where the repository turned
// flaky.issues on. Values are plain, so another code host is a new adapter.
type FlakyIssues interface {
	// FindTitledIssue finds the newest issue Mergepace itself opened with
	// exactly title, open or closed, however many others it opened
	// since; number is 0 when there is none.
	FindTitledIssue(ctx context.Context, owner, name, title string) (number int, open bool, err error)
	// OpenIssue opens an issue with title, body and labels, and returns
	// its number.
	OpenIssue(ctx context.Context, owner, name, title, body string, labels []string) (number int, err error)
	// AddComment adds a comment to issue number.
	AddComment(ctx context.Context, owner, name string, number int, body string) error
	// ActiveSince says whether Mergepace itself opened issue number, or
	// commented on it, at or after since. The answer is read from the
	// issue, so it holds across restarts and server copies.
	ActiveSince(ctx context.Context, owner, name string, number int, since time.Time) (bool, error)
}

// FlakyCommentEvery is the least time between two of Mergepace's comments
// on one flaky test's issue.
const FlakyCommentEvery = 24 * time.Hour

// FlakyIssueTitlePrefix starts every flaky test issue's title.
const FlakyIssueTitlePrefix = "Flaky test: "

// FlakyUnits lists what one flaky event is about: its tests, or its job
// alone (jobOnly) when the code host named no tests. At most max.
func FlakyUnits(detail string, max int) (names []string, jobOnly bool) {
	names, _, jobOnly = FlakyUnitFiles(detail, max)
	return names, jobOnly
}

// FlakyUnitFiles is FlakyUnits and the file of each unit (files[i] is
// names[i]'s, "" when the code host didn't say or it isn't a plain
// repository-relative path).
func FlakyUnitFiles(detail string, max int) (names, files []string, jobOnly bool) {
	_, job, tests, paths := events.ParseFlakyFiles(detail)
	if len(tests) == 0 {
		tests, jobOnly = []string{job}, true
	}
	for i, n := range tests {
		if n = SafeFlakyName(n); n != "" && len(names) < max {
			f := ""
			if i < len(paths) {
				f = events.SafeRepoFile(paths[i])
			}
			names, files = append(names, n), append(files, f)
		}
	}
	return names, files, jobOnly
}

// SafeFlakyName makes a test or job name from the outside safe to write
// into an issue: only letters, digits, spaces and . _ - / : ( ) [ ] , + =
// stay, and everything else (backticks, @, #, <, newlines) becomes "_", so
// a name can't end a code span, mention someone or link anywhere. Names
// are cut at 100 characters.
func SafeFlakyName(n string) string {
	var b strings.Builder
	for _, r := range strings.Join(strings.Fields(n), " ") {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == ' ', strings.ContainsRune("._-/:()[],+=", r):
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 100 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// FlakyIssueTitle is the title of the task issue for the test (or job) name.
func FlakyIssueTitle(name string) string { return FlakyIssueTitlePrefix + name }

// flakyTurnOff is the engineers' line every flaky issue and comment ends
// with: why Mergepace wrote it and how to stop it.
const flakyTurnOff = "Opened because `flaky.issues` is on in `.mergepace.yml`. Turn it off there. Mergepace adds at most one comment a day."

// flakyRunLine is the line that points at the run that passed (or failed): a
// link when run is an address, else its ID. Empty when there is none.
func flakyRunLine(label, run string) string {
	switch {
	case run == "":
		return ""
	case strings.HasPrefix(run, "http://") || strings.HasPrefix(run, "https://"):
		return "[" + label + "](" + run + ")"
	}
	return label + ": " + run
}

// flakyRunLinks is flakyRunLine for a comment: the link goes in its small
// last line; an ID that isn't an address stays in the text (the second
// result).
func flakyRunLinks(label, run string) (links []message.Action, text string) {
	if strings.HasPrefix(run, "http://") || strings.HasPrefix(run, "https://") {
		return []message.Action{{Label: label, URL: run}}, ""
	}
	return nil, flakyRunLine(label, run)
}

// flakyShort is the commit as people read it: 7 characters.
func flakyShort(commit string) string { return wording.ShortSHA(commit, 7) }

// FlakyIssueBody is the first text of a flaky test's issue (design, "Issue
// opened by Mergepace"): what happened, the proof, what to do, then the
// lines the task list reads (Paths, Done when). run is a link to (or the
// ID of) the run that passed, or empty. Only names and commit IDs from the
// event go in, as data. file is the test's file when the code host said
// it: only a plain repository-relative path (events.SafeRepoFile) is
// written, as a Paths line; otherwise there is none and whoever fixes it
// adds one.
func FlakyIssueBody(name string, jobOnly bool, detail, run, file string) string {
	commit, job, _ := events.ParseFlaky(detail)
	commit, job = SafeFlakyName(commit), SafeFlakyName(job)
	why := "`" + name + "` failed and then passed on the same commit, `" + flakyShort(commit) + "`. Nothing changed in between, so the test is unreliable."
	next := "find why it fails at random and fix that. Don't skip it or add retries."
	detailLines := []string{"Test job: `" + job + "`. Commit: `" + commit + "`.", flakyTurnOff}
	if jobOnly {
		why = "The test job `" + name + "` failed and then passed on the same commit, `" + flakyShort(commit) + "`. No test names were reported, so it is matched by job only. Nothing changed in between, so it is unreliable."
		next = "look at the job's failed runs to find the test, then fix why it fails at random. Don't skip it or add retries."
		detailLines[0] = "Commit: `" + commit + "`."
	}
	t := taskform.Task{Title: FlakyIssueTitle(name), DoneWhen: []string{"The test passes 50 times in a row under the repository's own stress check."}}
	if file = events.SafeRepoFile(file); file != "" {
		t.Paths = []taskform.Path{{Name: file}}
	}
	return flakyTaskIssue(message.Message{Why: why, Next: next, Detail: detailLines}, run, t)
}

// flakyTaskIssue writes a flaky issue in the one task layout (message.
// TaskIssue). If the writer refuses (a name that reads as a label), the
// issue is still opened, as plain text with its Done when line, and the
// task check sends it to a person.
func flakyTaskIssue(m message.Message, run string, t taskform.Task) string {
	if r, err := message.TaskIssue(m, flakyRunLine("See the run that passed", run), t); err == nil {
		return r.Body
	}
	m.Next += "\n\nDone when: " + strings.Join(t.DoneWhen, " ")
	if r := flakyRunLine("See the run that passed", run); r != "" {
		m.Why += "\n\n" + r
	}
	return message.Issue(m).Body
}

// FlakyIssueComment is a later comment on a flaky test's issue.
func FlakyIssueComment(name string, jobOnly bool, detail, run string) string {
	commit, _, _ := events.ParseFlaky(detail)
	commit = SafeFlakyName(commit)
	what := "`" + name + "` failed at random again, on `" + flakyShort(commit) + "`."
	if jobOnly {
		what = "The test job `" + name + "` failed at random again, on `" + flakyShort(commit) + "`. No test names were reported, so it is matched by job only."
	}
	links, why := flakyRunLinks("See the run that passed", run)
	return message.Comment(message.Message{What: what, Why: why, Links: links, Next: "nothing new to do; this task is still open.", Detail: []string{"Commit: `" + commit + "`.", flakyTurnOff}}).Body
}

// FlakyTogether is how many flaky tests one CI job must name at once for
// Mergepace to open one issue for the job instead of one per test: tests
// that fail together usually share one cause (a data race, a full disk).
// It counts names only, so it holds for any language and any CI.
const FlakyTogether = stuck.FlakyTogether

// FlakyGroupListMax is the most test names a grouped issue lists.
const FlakyGroupListMax = 20

// FlakyGroupTitle is the title of the one issue for the job's tests that
// failed together. It is the same each time for one job, so the same job
// failing again finds the same issue. names are only used to name the
// issue when the job's own name is empty.
func FlakyGroupTitle(job string, names []string) string {
	job = SafeFlakyName(job)
	if job == "" && len(names) > 0 {
		job = SafeFlakyName(names[0])
	}
	return "Flaky tests: " + job
}

// FlakyGroupBody is the first text of a grouped issue: names (already
// through SafeFlakyName) lists up to FlakyGroupListMax of the total tests.
// Only names and commit IDs from the event go in, as data.
func FlakyGroupBody(job string, names []string, total int, detail, run string) string {
	commit, _, _ := events.ParseFlaky(detail)
	commit, job = SafeFlakyName(commit), SafeFlakyName(job)
	why := wording.Count(total, "test", "tests") + " of the test job `" + job + "` failed and then passed on the same commit, `" + flakyShort(commit) + "`. Nothing changed in between, so they are unreliable. So many at once likely share one cause, such as a data race, so this is one issue and not one per test.\n\nThe tests:\n\n" + strings.TrimRight(flakyNameList(names, total), "\n")
	next := "find the shared cause and fix that. Don't skip the tests or add retries."
	t := taskform.Task{Title: FlakyGroupTitle(job, names), DoneWhen: []string{"The job's tests pass 50 times in a row under the repository's own stress check."}}
	return flakyTaskIssue(message.Message{Why: why, Next: next, Detail: []string{"Commit: `" + commit + "`.", flakyTurnOff + " Close it when the cause is fixed."}}, run, t)
}

// FlakyGroupComment is a later comment on a grouped issue.
func FlakyGroupComment(job string, names []string, total int, detail, run string) string {
	commit, _, _ := events.ParseFlaky(detail)
	commit, job = SafeFlakyName(commit), SafeFlakyName(job)
	links, text := flakyRunLinks("See the run that passed", run)
	why := "The tests:\n\n" + strings.TrimRight(flakyNameList(names, total), "\n")
	if text != "" {
		why += "\n\n" + text
	}
	what := wording.Count(total, "test", "tests") + " of the test job `" + job + "` failed at random again, on `" + flakyShort(commit) + "`."
	return message.Comment(message.Message{What: what, Why: why, Links: links, Next: "nothing new to do; this task is still open.", Detail: []string{"Commit: `" + commit + "`.", flakyTurnOff}}).Body
}

func flakyNameList(names []string, total int) string {
	var b strings.Builder
	for i, n := range names {
		if i == FlakyGroupListMax {
			break
		}
		fmt.Fprintf(&b, "- `%s`\n", n)
	}
	if total > len(names) || len(names) > FlakyGroupListMax {
		fmt.Fprintf(&b, "- and %d more\n", total-min(len(names), FlakyGroupListMax))
	}
	return b.String()
}
