package interrupted

import (
	"context"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// The resume note (docs/design/resume/README.md, section 4; #1473): what the
// answer that hands out an interrupted task says of the run before it. Which
// branch its work is on, the files changed there, the checks and the review
// findings on it, what the save left out, and that run's own last line. It is
// made from what Mergepace saved and what the code host has, never from what
// a run says happened.

// Past is what Mergepace knows of the runs before a claim on a task.
type Past struct {
	// Stop is the task's newest stop, nil when none is saved.
	Stop *Stop
	// Pushed is the branch an earlier run pushed its commits to: the
	// unfinished hand-off's, or the open pull request's. "" for none.
	Pushed string
	// PR is the task's open pull request, 0 when none is open.
	PR int
	// Main is the default branch, "" when it isn't known.
	Main string
	// Saved are the task's saved branches, the newest first, without the
	// one just named for this claim (savework.SavedFor).
	Saved []string
	// Line is the last run's own line about what is left: outside text.
	Line string
}

// Diff is what head has that base doesn't.
type Diff struct {
	// Ahead: base is one of head's own commits, and head has more.
	Ahead bool
	Files []string
	// Cut: there may be more files than Files.
	Cut bool
}

// Check is a check that ran on a commit, or the whole CI of it: Result is
// "passed", "failed", "running" or "skipped".
type Check struct{ Name, Result string }

// Host reads one repository on its code host.
type Host interface {
	// Branch is the commit branch is at; false when there is no such branch.
	Branch(ctx context.Context, branch string) (sha string, found bool, err error)
	// Commit is when sha was made, and its message.
	Commit(ctx context.Context, sha string) (at time.Time, message string, err error)
	// Compare is what head (a commit) has that base (a commit or a branch)
	// doesn't.
	Compare(ctx context.Context, base, head string) (Diff, error)
	// Checks are the checks on sha, of pull request pr when it isn't 0.
	Checks(ctx context.Context, sha string, pr int) ([]Check, error)
	// Findings are pull request pr's review findings still open, a line
	// each: outside text.
	Findings(ctx context.Context, pr int) ([]string, error)
}

// savedTries is how many saved branches are looked for on the host: a claim's
// branch is named before anything is pushed to it.
const savedTries = 3

// Note is what a claim that continues earlier work is told.
type Note struct {
	// StoppedAt and Why are the newest stop's (zero: none is saved).
	StoppedAt time.Time
	Why       string
	// From is the branch to start from, at Commit, made at At. IsSaved: it
	// is a saved branch, never to be pushed to. "" when no work was found.
	From    string
	IsSaved bool
	Commit  string
	At      time.Time
	// Files are the files changed there. FilesCut: there may be more;
	// FilesUnread: they couldn't be read.
	Files                 []string
	FilesCut, FilesUnread bool
	// LeftOut are the files the save left out, each with its reason in
	// brackets: outside text.
	LeftOut []string
	// Checks ran on ChecksOn, the last commit the run pushed itself.
	Checks       []Check
	ChecksOn     string
	ChecksUnread bool
	// PR and Findings are the open pull request and the review findings
	// still open on it: outside text.
	PR             int
	Findings       []string
	FindingsUnread bool
	// Line is the last run's own line about what is left: outside text.
	Line string
}

// Resume is the note for a claim on a task with past p, nil when there is
// nothing to say: no stop, no branch to go on from and no line. A pull
// request open with nothing saved after its last push has none either: that
// work isn't interrupted. What can't be read is said to be unread, never
// guessed.
func Resume(ctx context.Context, h Host, p Past) *Note {
	n := &Note{Line: p.Line}
	if p.Stop != nil {
		n.StoppedAt, n.Why = p.Stop.At, p.Stop.Why
	}
	pushed := ""
	if p.Pushed != "" {
		if sha, found, err := h.Branch(ctx, p.Pushed); err == nil && found {
			pushed = sha
		}
	}
	n.findSaved(ctx, h, p.Saved, pushed)
	switch {
	case n.From != "":
	case p.PR > 0:
		return nil
	case pushed != "":
		n.From, n.Commit = p.Pushed, pushed
		if at, _, err := h.Commit(ctx, pushed); err == nil {
			n.At = at
		}
	case n.Line == "" && p.Stop == nil:
		return nil
	}
	if n.From != "" {
		d, err := Diff{}, error(nil)
		if p.Main != "" {
			d, err = h.Compare(ctx, p.Main, n.Commit)
		}
		n.Files, n.FilesCut, n.FilesUnread = d.Files, d.Cut, err != nil || p.Main == ""
		if n.ChecksOn = pushed; pushed != "" {
			n.Checks, err = h.Checks(ctx, pushed, p.PR)
			n.ChecksUnread = err != nil
		}
	}
	if n.PR = p.PR; n.PR > 0 {
		var err error
		n.Findings, err = h.Findings(ctx, n.PR)
		n.FindingsUnread = err != nil
	}
	return n
}

// findSaved sets n to start from the newest of saved that is on the host,
// when it has edits that aren't in pushed, the commit the run pushed itself
// (""): a save made before that push is older work, and one with the same
// files has nothing more. When that can't be read the pushed branch is used.
func (n *Note) findSaved(ctx context.Context, h Host, saved []string, pushed string) {
	for _, b := range saved[:min(len(saved), savedTries)] {
		sha, found, err := h.Branch(ctx, b)
		if err != nil {
			return
		}
		if !found {
			continue
		}
		if pushed != "" {
			if d, err := h.Compare(ctx, pushed, sha); err != nil || !d.Ahead || len(d.Files) == 0 {
				return
			}
		}
		n.From, n.IsSaved, n.Commit = b, true, sha
		if at, msg, err := h.Commit(ctx, sha); err == nil {
			n.At, n.LeftOut = at, slices.Clone(savework.Parse(msg).LeftOut)
		}
		return
	}
}
