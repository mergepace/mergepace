package route

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/message"
)

// Closing a flaky test's issue (#331): Mergepace closes its own "Flaky
// test:" issue when saved facts say the test is fixed, and the next flake
// of the same test opens that same issue again (FlakyIssueReopenComment).
// Only issues Mergepace opened itself are closed: the ones a quarantined
// test's record names, found by FindTitledIssue. Names and text from the
// outside are data: they are only searched for the test's name or the
// issue's number.

const (
	// FlakyQuietRuns is how many times a flaky test's CI job must pass on
	// the default branch, with no failure of that job in between, before
	// its issue closes by itself; FlakyQuietDays the least days since the
	// test last failed there (or since it was listed) as well.
	FlakyQuietRuns = 20
	FlakyQuietDays = 7
)

// FlakyCloser is the optional part of a FlakyIssues code host that closes
// an issue and opens it again (GitHub: github.IssueWriter). The comment
// that says why is written with AddComment first.
type FlakyCloser interface {
	CloseIssue(ctx context.Context, owner, name string, number int) error
	ReopenIssue(ctx context.Context, owner, name string, number int) error
}

// FlakyQuiet is what is saved about one quarantined test's runs on the
// default branch: its job, its issue (0 until found), since when it has
// been quiet (the later of when it was listed and when its job last failed
// on main) and how many times its job has passed there since.
type FlakyQuiet struct {
	Test  string
	Job   string
	Issue int
	Since time.Time
	Runs  int
}

// FlakyQuietStore is the optional part of a QuarantineStore that counts a
// quarantined test's job runs on the default branch (*store.DB, through
// the persister). NoteJobRun records one finished run of job (its ID on
// the code host): passed adds one to the count of each of repo's tests of
// that job, once per run ID; a failure starts their count again and saves
// at as their last failure. It returns those tests as saved now.
type FlakyQuietStore interface {
	NoteJobRun(ctx context.Context, repo, job string, run int64, passed bool, at time.Time) ([]FlakyQuiet, error)
}

// FlakyFixFact is a fact that may name a flaky test as fixed: a pull
// request that merged into the default branch, or an issue closed as done
// by someone with write access. Text is its title and description, outside
// text read only for a test's name or an issue's number.
type FlakyFixFact struct {
	// Kind is "pull request" or "issue".
	Kind   string
	Number int
	Text   string
}

// FlakyFixed decides from saved facts only, with no reads, whether the
// flaky test q (with its issue) is fixed: fix names the test or its
// issue's number, or its job has passed FlakyQuietRuns times on the
// default branch with no failure and FlakyQuietDays have passed since it
// last failed there. why is the comment that says which fact settled it.
// fix may be nil. A test with no issue is never fixed here.
func FlakyFixed(q FlakyQuiet, fix *FlakyFixFact, now time.Time) (fixed bool, why string) {
	if q.Issue <= 0 || q.Test == "" {
		return false, ""
	}
	name := SafeFlakyName(q.Test)
	if fix != nil && fix.Number > 0 && fix.Number != q.Issue && (namesWord(fix.Text, q.Test) || namesIssue(fix.Text, q.Issue)) {
		kind := "Pull request"
		did := "merged"
		if fix.Kind == "issue" {
			kind, did = "Issue", "was closed as done"
		}
		return true, flakyClosed(fmt.Sprintf("Fixed: %s #%d %s and names the test `%s`.", strings.ToLower(kind), fix.Number, did, name), "")
	}
	if q.Runs >= FlakyQuietRuns && !q.Since.IsZero() && now.Sub(q.Since) >= FlakyQuietDays*24*time.Hour {
		return true, flakyClosed(fmt.Sprintf("Fixed: the test `%s` hasn't failed on `main` for %d days.", name, int(now.Sub(q.Since)/(24*time.Hour))),
			fmt.Sprintf("The test job `%s` passed %d times on `main` with no failure.", SafeFlakyName(q.Job), q.Runs))
	}
	return false, ""
}

// FlakyIssueReopenComment is the comment on a flaky test's issue that
// Mergepace closed, when the test is flaky again and the issue opens again.
func FlakyIssueReopenComment(name string, jobOnly bool, detail, run string) string {
	return strings.Replace(FlakyIssueComment(name, jobOnly, detail, run), "failed at random again", "failed at random again, so Mergepace opened this issue again", 1)
}

// namesWord says whether text has word in it with no letter, digit or _
// right before or after it, so TestA doesn't match TestAB.
func namesWord(text, word string) bool {
	if word == "" {
		return false
	}
	for i := 0; ; {
		j := strings.Index(text[i:], word)
		if j < 0 {
			return false
		}
		at := i + j
		end := at + len(word)
		if (at == 0 || !isWordByte(text[at-1])) && (end == len(text) || !isWordByte(text[end])) {
			return true
		}
		i = at + 1
	}
}

// namesIssue says whether text names issue number of this repository as
// "#N": no digit right after it, and nothing right before it that would
// make it another repository's ("acme/web#N").
func namesIssue(text string, number int) bool {
	ref := "#" + strconv.Itoa(number)
	for i := 0; ; {
		j := strings.Index(text[i:], ref)
		if j < 0 {
			return false
		}
		at := i + j
		end := at + len(ref)
		if (at == 0 || !isWordByte(text[at-1]) && text[at-1] != '/' && text[at-1] != '-' && text[at-1] != '.') &&
			(end == len(text) || text[end] < '0' || text[end] > '9') {
			return true
		}
		i = end
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// flakyClosed is the comment Mergepace leaves when it closes a flaky test's
// issue: what settled it, why when what doesn't say it, and what happens if
// the test is flaky again.
func flakyClosed(what, why string) string {
	return message.Comment(message.Message{What: what, Why: why,
		Next:   "nothing to do. If the test fails and then passes again on the same commit, Mergepace opens this issue again.",
		Detail: []string{"Closed by Mergepace because `flaky.issues` is on in `.mergepace.yml`."}}).Body
}
