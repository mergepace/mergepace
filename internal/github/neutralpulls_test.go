package github

import (
	"reflect"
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

// PullOf is the way back: a change made into a pull request and read again
// is the same change, for every field a page reads.
func TestPullOfKeepsTheChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	full := codehost.Change{Number: 5, Ref: "#5", Title: "t", Head: "b", HeadSHA: "abc", Base: "main", AuthorID: "octo", AuthorLogin: "octo", Draft: true,
		State: codehost.ChangeOpen, Labels: []string{"x"}, Created: at, Updated: at, Files: []string{"a.go"}, Closes: []int{1}, PartOf: []int{2}, Fixes: []string{"mergepace:x"},
		FollowUps: []codehost.FollowUpItem{{Text: "f", Path: "a.go", Line: 3}}, AfterText: "After: #3"}
	merged, fork, bot := full, full, full
	merged.State, merged.Closed, merged.Merged, merged.MergeSHA = codehost.ChangeMerged, at, at, "def"
	fork.FromFork, bot.AuthorIsBot = true, true
	closed := full
	closed.State, closed.Closed = codehost.ChangeClosed, at
	for name, c := range map[string]codehost.Change{"open": full, "merged": merged, "a fork's": fork, "a bot's": bot, "closed": closed} {
		p := PullOf(c)
		if got := p.Neutral(); !reflect.DeepEqual(got, c) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, c)
		}
		if p.FromFork() != c.FromFork || p.AuthorIsPerson() != c.AuthorIsPerson() {
			t.Errorf("%s: fork %v, person %v", name, p.FromFork(), p.AuthorIsPerson())
		}
	}
}
