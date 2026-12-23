package route

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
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

// FlakyIssueBody is the first text of a flaky test's issue: what happened,
// and the task. run is a link to (or the ID of) the run that passed, or
// empty. Only names and commit IDs from the event go in, as data.
// file is the test's file when the code host said it: only a plain
// repository-relative path (events.SafeRepoFile) is written, as a Paths
// line; otherwise there is none and whoever fixes it adds one.
func FlakyIssueBody(name string, jobOnly bool, detail, run, file string) string {
	commit, job, _ := events.ParseFlaky(detail)
	commit, job = SafeFlakyName(commit), SafeFlakyName(job)
	var b strings.Builder
	fmt.Fprintf(&b, "Mergepace saw this fail and then pass on the same commit, with no change in between. That is a flaky test.\n\n")
	if jobOnly {
		fmt.Fprintf(&b, "The CI job `%s` failed and then passed on commit `%s`. The code host named no tests, so this is matched by job only: look at the job's failed runs to find the test.\n\n", name, commit)
	} else {
		fmt.Fprintf(&b, "The test `%s` (CI job `%s`) failed and then passed on commit `%s`.\n\n", name, job, commit)
	}
	if run != "" {
		fmt.Fprintf(&b, "The run that passed: %s\n\n", run)
	}
	if file = events.SafeRepoFile(file); file != "" {
		fmt.Fprintf(&b, "Paths: %s\n\n", file)
	}
	b.WriteString("Find why it is not reliable and fix that. Don't skip it or add retries.\n\n")
	b.WriteString("Done when: the test passes 50 times in a row under the repository's own stress check.\n\n")
	b.WriteString("_Opened by Mergepace because `flaky.issues` is on in `.mergepace.yml`. It adds at most one comment a day when this happens again._")
	return b.String()
}

// FlakyIssueComment is a later comment on a flaky test's issue.
func FlakyIssueComment(name string, jobOnly bool, detail, run string) string {
	commit, job, _ := events.ParseFlaky(detail)
	commit, job = SafeFlakyName(commit), SafeFlakyName(job)
	what := "The test `" + name + "` (CI job `" + job + "`)"
	if jobOnly {
		what = "The CI job `" + name + "`"
	}
	if run != "" {
		run = " Run that passed: " + run + "."
	}
	if jobOnly {
		what += " (the code host named no tests, so this is matched by job only)"
	}
	return fmt.Sprintf("%s failed and then passed again on the same commit `%s`.%s Mergepace comments at most once a day.", what, commit, run)
}

// FlakyTogether is how many flaky tests one CI job must name at once for
// Mergepace to open one issue for the job instead of one per test: tests
// that fail together usually share one cause (a data race, a full disk).
// It counts names only, so it holds for any language and any CI.
const FlakyTogether = 3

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
	var b strings.Builder
	fmt.Fprintf(&b, "Mergepace saw %d tests of the CI job `%s` fail and then pass on the same commit `%s`, with no change in between. That is flaky. So many at once likely share one cause, such as a data race, so this is one issue and not one per test.\n\n", total, job, commit)
	b.WriteString("The tests:\n\n")
	b.WriteString(flakyNameList(names, total))
	b.WriteString("\n")
	if run != "" {
		fmt.Fprintf(&b, "The run that passed: %s\n\n", run)
	}
	b.WriteString("Find the shared cause and fix that. Don't skip the tests or add retries.\n\n")
	b.WriteString("Done when: the job's tests pass 50 times in a row under the repository's own stress check.\n\n")
	b.WriteString("_Opened by Mergepace because `flaky.issues` is on in `.mergepace.yml`. It adds at most one comment a day when this happens again. Close it when the cause is fixed._")
	return b.String()
}

// FlakyGroupComment is a later comment on a grouped issue.
func FlakyGroupComment(job string, names []string, total int, detail, run string) string {
	commit, _, _ := events.ParseFlaky(detail)
	commit, job = SafeFlakyName(commit), SafeFlakyName(job)
	if run != "" {
		run = " Run that passed: " + run + "."
	}
	return fmt.Sprintf("%d tests of the CI job `%s` failed and then passed again on the same commit `%s`.%s Mergepace comments at most once a day.\n\n%s", total, job, commit, run, flakyNameList(names, total))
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
