package apperrors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Issues on the code host (docs/design/errors/README.md, "Where the tasks
// go"): where app_errors.tasks_in is issues, each task made from an error
// is an issue in the repository, and the server's own errors
// (internal/problems, docs/server-problems.md) are written the same way.
// One issue for each kind of error, found again by its title among those
// Mergepace opened itself; a closed one opens again only when its caller
// says it may.

// IssueHost writes issues on the code host. An issue is found again by its
// title, among those Mergepace opened itself.
type IssueHost interface {
	FindTitledIssue(ctx context.Context, owner, name, title string) (number int, open bool, err error)
	OpenIssue(ctx context.Context, owner, name, title, body string, labels []string) (number int, err error)
	AddComment(ctx context.Context, owner, name string, number int, body string) error
	ReopenIssue(ctx context.Context, owner, name string, number int) error
	// ClosedAt is when issue number was closed, zero when it is open.
	ClosedAt(ctx context.Context, owner, name string, number int) (time.Time, error)
}

// IssueLabels takes a label off an issue, so an issue opened again isn't
// handed to an agent by a label it kept.
type IssueLabels interface {
	RemoveIssueLabel(ctx context.Context, owner, name string, number int, label string) error
}

// Issue is the issue for one kind of error, or for many seen at once.
type Issue struct {
	Title, Body string
	Labels      []string
	// Again is the comment that says a closed issue opened again. ""
	// never opens a closed issue again: a new one is opened instead (many
	// errors at once are a new event each time).
	Again string
	// MayReopen says whether the issue, closed at closed, may open again
	// now. nil never opens it again: it stays closed.
	MayReopen func(closed time.Time) bool
	// BeforeReopen runs before a closed issue opens again; an error
	// leaves it closed. nil: nothing runs.
	BeforeReopen func(ctx context.Context, number int) error
}

// What FileIssue did.
const (
	IssueOpened   = "opened"   // a new issue
	IssueReopened = "reopened" // a closed one opened again
	IssueOpen     = "open"     // it was open already: it says it all
	IssueLeft     = "left"     // closed, and it may not open again yet
	IssueNoRoom   = "no_room"  // a new one was due, and the day had no room
)

// Room is asked before a new issue is opened: ok false when the day's
// issues are used up. giveBack hands the room back when the issue couldn't
// be opened; it may be nil.
type Room func(ctx context.Context) (giveBack func(), ok bool, err error)

// FileIssue writes iss to repo (owner/name): one issue for each title. An
// open one says it all already; a closed one opens again, with iss.Again,
// when iss.MayReopen allows it; with none, a new one is opened when room
// (nil: always) has room. number is the issue's, 0 when none was written.
func FileIssue(ctx context.Context, host IssueHost, repo string, iss Issue, room Room) (number int, did string, err error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return 0, "", fmt.Errorf("app errors: %q is not a repository as owner/name", repo)
	}
	n, open, err := host.FindTitledIssue(ctx, owner, name, iss.Title)
	if err != nil {
		return 0, "", err
	}
	if open {
		return n, IssueOpen, nil
	}
	if n != 0 && iss.Again != "" {
		if iss.MayReopen == nil {
			return n, IssueLeft, nil
		}
		closed, err := host.ClosedAt(ctx, owner, name, n)
		if err != nil {
			return 0, "", err
		}
		if !iss.MayReopen(closed) {
			return n, IssueLeft, nil
		}
		if iss.BeforeReopen != nil {
			if err := iss.BeforeReopen(ctx, n); err != nil {
				return 0, "", err
			}
		}
		if err := host.ReopenIssue(ctx, owner, name, n); err != nil {
			return 0, "", err
		}
		// It is open again, which is what counts: a comment that couldn't
		// be written is returned with it.
		return n, IssueReopened, host.AddComment(ctx, owner, name, n, iss.Again)
	}
	var giveBack func()
	if room != nil {
		var ok bool
		if giveBack, ok, err = room(ctx); err != nil || !ok {
			return 0, IssueNoRoom, err
		}
	}
	n, err = host.OpenIssue(ctx, owner, name, iss.Title, iss.Body, iss.Labels)
	if err != nil {
		if giveBack != nil {
			giveBack()
		}
		return 0, "", err
	}
	return n, IssueOpened, nil
}

// IssueTasks puts the tasks made from a team's errors in issues on the code
// host (Tasks), where app_errors.tasks_in is issues. It holds no Server and
// no store: the server gives it what it needs.
//
// On a public repository an issue holds names from the code only, whatever
// else is set: never the error's text, its link in the tool or the
// helper's notes. A repository whose visibility can't be read counts as
// public.
type IssueTasks struct {
	Host IssueHost
	// Labels takes the task label off an issue that opens again for a
	// person. nil: an issue that may carry the task label stays closed.
	Labels IssueLabels
	// Public says whether repo is public. nil, or an error, counts as
	// public.
	Public func(ctx context.Context, repo string) (bool, error)
	// TaskLabel is repo's label that makes an issue a task for agents; ""
	// when it has none.
	TaskLabel func(repo string) string
	// Made is told the number of each issue written, so a pull request
	// that closes it is known to fix an error. An error fails the write:
	// the kind's next sighting finds the issue and tells it again.
	Made func(ctx context.Context, repo string, number int) error
	Now  func() time.Time
}

// PutErrorTask writes t as repo's issue. A task under FixBy gets the task
// label, so an agent takes it; under AskBy (and a waiting task) it has no
// label until a person adds it. A kind whose issue was closed is seen
// again only after its once-key ended: then the issue opens again, if it
// closed at least NoVersionAfter ago, and waits for a person. Mergepace
// can't tell from the issue how many fixes it had, so it counts as seen
// again after the second fix (fail closed): no agent starts on it.
func (it IssueTasks) PutErrorTask(ctx context.Context, repo string, t Task) error {
	if it.Host == nil {
		return errors.New("app errors: tasks go to issues, and there is no code host connection to write them")
	}
	label := ""
	if it.TaskLabel != nil {
		label = strings.TrimSpace(it.TaskLabel(repo))
	}
	public := it.public(ctx, repo)
	iss := Issue{Title: t.Title, Body: issueBody(t, public, label), Again: againText(label)}
	if t.By == FixBy && label != "" {
		iss.Labels = []string{label}
	}
	now := it.Now
	if now == nil {
		now = time.Now
	}
	iss.MayReopen = func(closed time.Time) bool { return !now().Before(closed.Add(NoVersionAfter)) }
	if label != "" {
		// The label goes first, so the issue is never open with it.
		iss.BeforeReopen = func(ctx context.Context, n int) error {
			if it.Labels == nil {
				return errors.New("app errors: the issue can't open again without its task label, and the labels can't be changed")
			}
			owner, name, _ := strings.Cut(repo, "/")
			return it.Labels.RemoveIssueLabel(ctx, owner, name, n, label)
		}
	}
	n, _, err := FileIssue(ctx, it.Host, repo, iss, nil)
	if n != 0 && it.Made != nil {
		err = errors.Join(err, it.Made(ctx, repo, n))
	}
	return err
}

// public is true unless repo is known to be private.
func (it IssueTasks) public(ctx context.Context, repo string) bool {
	if it.Public == nil {
		return true
	}
	public, err := it.Public(ctx, repo)
	return public || err != nil
}

// issueBody is t's body as an issue. On a public repository it is Names:
// names from the code only; a task kept without them (a saved wait) gets
// the title's names only, never DoneWhen.
func issueBody(t Task, public bool, label string) string {
	body := t.DoneWhen
	if public {
		body = t.Names
		if body == "" {
			body = "An error from the app's error tool. Find its cause and fix it.\n"
		}
	}
	if t.By != FixBy && label != "" {
		body += "\nA person starts it: add the label " + quote1(label, 50) + " to hand it to an agent.\n"
	}
	return body
}

// againText is the comment on an issue that opened again.
func againText(label string) string {
	s := "This error was seen again after the issue was closed, so it is open again. It waits for a person: Mergepace can't tell how many fixes it had."
	if label != "" {
		s += " Add the label " + quote1(label, 50) + " to hand it to an agent."
	}
	return s
}
