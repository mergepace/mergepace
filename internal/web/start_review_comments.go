package web

// The verdict comment for a builder started to fix requested changes.
// Reviewer agents ask for changes with a comment whose line is "Review on
// <head>: Request changes" (reviewer.txt), and the dispatch decision counts
// it as it counts a review (changeRequest, #2400). start_info only read
// reviews, so a builder started for such a comment got "couldn't read the
// review", couldn't read it on the git host with git-only access either,
// and gave the task back. The same checks as for a review hold: the head's
// own verdict, unedited (an edited verdict counts for nothing), from an
// account with write access that isn't a bot. The pull request's author
// counts as the dispatch decision counts them: agents often share one
// account, so a reviewer agent may be its author. It is outside text, marked
// as data, read once when the start asks, and nothing is saved.

import (
	"context"
	"strings"

	"github.com/mergepace/mergepace/internal/github"
)

// commentFindings is the verdict comment asking for changes on head of
// pull request pr, as review_findings, or nil when none counts. named, when
// set, is the verdict the start was made for (reviewID): only that one is
// handed over. Without it, the newest that counts is. lookups counts the
// write-access lookups shared with the reviews already read (at most
// reviewWriterReads).
func (s *Server) commentFindings(ctx context.Context, owner, name string, pr int, head, named string, lookups *int) *fixFindings {
	comments, err := s.GitHub.PullComments(ctx, owner, name, pr)
	if err != nil {
		s.Log.Warn("start_info: reading the comments", "repo", owner+"/"+name, "pr", pr, "err", err)
		return nil
	}
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		login := c.User.Login
		edited := !c.UpdatedAt.Equal(c.CreatedAt)
		if login == "" || strings.HasSuffix(strings.ToLower(login), "[bot]") || edited || !asksChanges(c.Body, head, false) {
			continue
		}
		if named != "" && reviewID(github.Review{User: c.User, SubmittedAt: c.CreatedAt}) != named {
			continue
		}
		if *lookups == reviewWriterReads {
			return nil
		}
		*lookups++
		perm, _, err := s.GitHub.Permission(ctx, owner, name, login)
		if err != nil || (perm != "admin" && perm != "maintain" && perm != "write") {
			if named != "" {
				return nil // the named verdict doesn't count: never another
			}
			continue
		}
		return &fixFindings{Note: fixFindingsNote, Reviewer: login, Body: cutRunes(strings.TrimSpace(c.Body), reviewBodyMax)}
	}
	return nil
}
