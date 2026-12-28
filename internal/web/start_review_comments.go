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

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// commentFindings is the verdict comment asking for changes on head of
// pull request pr, as review_findings, or nil when none counts. named, when
// set, is the verdict the start was made for (reviewID): only that one is
// handed over. Without it, the newest writer's verdict on head decides, as
// in the dispatch decision: when it approves, there is nothing to hand
// over. lookups counts the write-access lookups shared with the reviews
// already read (at most reviewWriterReads).
func (s *Server) commentFindings(ctx context.Context, host github.PullReads, owner, name string, pr int, head, named string, lookups *int) *fixFindings {
	comments, err := host.ChangeNotes(ctx, owner, name, pr)
	if err != nil {
		s.Log.Warn("start_info: reading the comments", "repo", owner+"/"+name, "pr", pr, "err", err)
		return nil
	}
	if len(comments) >= commentsMax {
		return nil // the newest may be missing, as for the dispatch decision
	}
	approve := "Review on " + head + ": Approve"
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		login := c.Login
		if login == "" || strings.HasSuffix(strings.ToLower(login), "[bot]") || !c.Unedited {
			continue // an edited verdict counts for nothing
		}
		asks := asksChanges(c.Body, head, false)
		if !asks && (named != "" || !hasLine(c.Body, approve)) {
			continue
		}
		if named != "" && reviewID(c.Login, c.At) != named {
			continue
		}
		ok, ranOut := s.findingsWriter(ctx, host, owner, name, login, lookups)
		switch {
		case ranOut:
			return nil
		case !ok && named != "":
			return nil // the named verdict doesn't count: never another
		case !ok:
			continue
		case !asks:
			return nil // the newest writer's verdict approves
		}
		return &fixFindings{Note: fixFindingsNote, Reviewer: login, Body: cutRunes(withEarlierAsks(comments[:i], c.Body, login, head), reviewBodyMax)}
	}
	return nil
}

// earlierAskNote heads each earlier request handed over with the newest.
const earlierAskNote = "\n\n---\nAn earlier request by the same reviewer on this commit:\n\n"

// withEarlierAsks is body followed by login's earlier unedited "Request
// changes" comments on head (from earlier, oldest first), newest first
// (#213). Reviewers often ask again with a short comment that only points
// to the findings above; without them the builder sees nothing to fix.
// Only the same account counts, already found to have write access, so no
// more lookups; the caller cuts the whole to the size cap.
func withEarlierAsks(earlier []codehost.Note, body, login, head string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(body))
	for i := len(earlier) - 1; i >= 0 && b.Len() < reviewBodyMax; i-- {
		c := earlier[i]
		if !strings.EqualFold(c.Login, login) || !c.Unedited || !asksChanges(c.Body, head, false) {
			continue
		}
		b.WriteString(earlierAskNote)
		b.WriteString(strings.TrimSpace(c.Body))
	}
	return b.String()
}

// findingsWriter says whether login may write to owner/name, for
// review_findings: ranOut when lookups reached reviewWriterReads (fail
// closed); a lookup that fails counts as no.
func (s *Server) findingsWriter(ctx context.Context, host github.PullReads, owner, name, login string, lookups *int) (ok, ranOut bool) {
	if *lookups >= reviewWriterReads {
		return false, true
	}
	*lookups++
	perm, _, err := host.Permission(ctx, owner, name, login)
	return err == nil && (perm == "admin" || perm == "maintain" || perm == "write"), false
}
