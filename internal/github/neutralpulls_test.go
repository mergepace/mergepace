package github

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// A pull request that doesn't say where it comes from or who wrote it
// reads as a fork's and not as a person's, the stricter answers.
func TestNeutralPullFailsClosed(t *testing.T) {
	t.Parallel()
	if c := (PullRequest{Number: 5}).Neutral(); !c.FromFork || !c.AuthorIsBot || c.State != codehost.ChangeOpen {
		t.Errorf("nothing known: %+v", c)
	}
	if c := (PullDetail{Number: 5}).Author(); !c.FromFork || !c.AuthorIsBot {
		t.Errorf("a detail with nothing known: %+v", c)
	}
	own := &Repo{FullName: "acme/app"}
	var p PullRequest
	p.User.Login, p.User.Type, p.Head.Repo, p.Base.Repo = "octo", "User", own, own
	if c := p.Neutral(); c.FromFork || c.AuthorIsBot {
		t.Errorf("a person's own branch: %+v", c)
	}
	// The trial merge commit of an open pull request isn't a merge.
	p.MergeCommitSHA = "abc"
	if c := p.Neutral(); c.MergeSHA != "" {
		t.Errorf("open: merge commit %q, want none", c.MergeSHA)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p.State, p.ClosedAt, p.MergedAt = "closed", &at, &at
	if c := p.Neutral(); c.State != codehost.ChangeMerged || c.MergeSHA != "abc" || !c.Merged.Equal(at) {
		t.Errorf("merged: %+v", c)
	}
}
