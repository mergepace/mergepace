package github

import (
	"context"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// The pull request reads of the router (route.Source), in the words every
// code host shares. Each is one of the client's own reads, with the same
// calls.

// OpenChanges is OpenPulls in neutral words.
func (c *Client) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return NeutralPulls(c.OpenPulls(ctx, owner, name))
}

// ChangesActiveSince is PullsActiveSince in neutral words.
func (c *Client) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return NeutralPulls(c.PullsActiveSince(ctx, owner, name, since))
}

// MergedChanges is MergedSince in neutral words.
func (c *Client) MergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return NeutralPulls(c.MergedSince(ctx, owner, name, since))
}

// AllMergedChanges is MergedAll in neutral words.
func (c *Client) AllMergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, bool, error) {
	pulls, complete, err := c.MergedAll(ctx, owner, name, since)
	out, err := NeutralPulls(pulls, err)
	return out, complete, err
}

// NeutralPulls is a read's pull requests in neutral words, or its error.
func NeutralPulls(pulls []PullRequest, err error) ([]codehost.Change, error) {
	return neutralAll(pulls, err, PullRequest.Neutral)
}

func neutralAll[T, N any](list []T, err error, neutral func(T) N) ([]N, error) {
	if err != nil {
		return nil, err
	}
	out := make([]N, len(list))
	for i, v := range list {
		out[i] = neutral(v)
	}
	return out, nil
}

// Neutral is p in the words every code host shares, with no web link (that
// needs the host's address). Build a pull request here and convert it,
// rather than filling in a Change by hand: a Change says "not from a fork"
// unless told, where a pull request that doesn't know says it is.
func (p PullRequest) Neutral() codehost.Change {
	st := codehost.ChangeOpen
	switch {
	case p.MergedAt != nil:
		st = codehost.ChangeMerged
	case p.State == "closed":
		st = codehost.ChangeClosed
	}
	c := codehost.Change{
		Number: p.Number, Ref: "#" + strconv.Itoa(p.Number), Title: p.Title,
		Head: p.Head.Ref, HeadSHA: p.Head.SHA, Draft: p.Draft, State: st,
		AuthorID: p.User.Login, AuthorLogin: p.User.Login, AuthorIsBot: !p.AuthorIsPerson(),
		FromFork: p.FromFork(), Created: p.CreatedAt, Updated: p.UpdatedAt, Base: p.BaseRef,
		Files: p.Files, Closes: p.Closes, PartOf: p.PartOf, Fixes: p.Fixes, FollowUps: p.FollowUps, AfterText: p.AfterText,
	}
	if p.ClosedAt != nil {
		c.Closed = *p.ClosedAt
	}
	if p.MergedAt != nil {
		c.Merged = *p.MergedAt
		// For an open pull request GitHub gives a trial merge commit: not
		// a commit on the base branch, so it is kept only once merged.
		c.MergeSHA = p.MergeCommitSHA
	}
	for _, l := range p.Labels {
		c.Labels = append(c.Labels, l.Name)
	}
	return c
}

// PullOf is c as a pull request, the way back from Neutral, for the pages
// that haven't moved to codehost.Change yet (#661). Only what c says is in
// it: the head's repository is the base's, or not known.
func PullOf(c codehost.Change) PullRequest {
	p := PullRequest{Number: c.Number, Title: c.Title, State: "open", Draft: c.Draft, CreatedAt: c.Created, UpdatedAt: c.Updated,
		MergeCommitSHA: c.MergeSHA, BaseRef: c.Base, Files: c.Files, Closes: c.Closes, Fixes: c.Fixes, PartOf: c.PartOf,
		FollowUps: c.FollowUps, AfterText: c.AfterText}
	p.Head.Ref, p.Head.SHA = c.Head, c.HeadSHA
	p.User.Login, p.User.Type = c.AuthorLogin, "User"
	if c.AuthorIsBot {
		p.User.Type = "Bot"
	}
	if own := (&Repo{FullName: "own/repository"}); !c.FromFork {
		p.Head.Repo, p.Base.Repo = own, own
	}
	if c.State != codehost.ChangeOpen {
		p.State = "closed"
	}
	if !c.Closed.IsZero() {
		p.ClosedAt = &c.Closed
	}
	if !c.Merged.IsZero() {
		p.MergedAt = &c.Merged
	}
	for _, l := range c.Labels {
		p.Labels = append(p.Labels, Label{Name: l})
	}
	return p
}

// Author is who opened d and from where, in neutral words: its number,
// branch, author and whether it comes from a fork. The author's kind of
// account isn't known here, so it doesn't read as a person's.
func (d PullDetail) Author() codehost.Change {
	var p PullRequest
	p.Number, p.Head.Ref, p.User.Login = d.Number, d.Head.Ref, d.User.Login
	p.Head.Repo, p.Base.Repo = d.Head.Repo, d.Base.Repo
	return p.Neutral()
}
