package github

import (
	"strconv"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/match"
)

// verdictOf is a review's state in neutral words. One GitHub adds later, or
// none at all, is codehost.VerdictUnknown: it approves nothing.
func verdictOf(state string) codehost.Verdict {
	switch state {
	case "APPROVED":
		return codehost.Approve
	case "CHANGES_REQUESTED":
		return codehost.RequestChanges
	case "COMMENTED":
		return codehost.Comment
	case "DISMISSED":
		return codehost.Dismissed
	case "PENDING":
		return codehost.Pending
	}
	return codehost.VerdictUnknown
}

// standingOf is an author_association in neutral words.
func standingOf(association string) codehost.Standing {
	switch match.StandingOf(association) {
	case match.Listed:
		return codehost.StandingListed
	case match.Contributor:
		return codehost.StandingContributor
	case match.Outsider:
		return codehost.StandingOutsider
	}
	return codehost.StandingUnknown
}

// idText is an ID in neutral words: "" when GitHub didn't send one. Never
// the login in its place: a login can change hands, and one of digits would
// read as another account's ID.
func idText(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// Neutral is r in the words every code host shares.
func (r Review) Neutral() codehost.Review {
	return codehost.Review{ID: idText(r.ID), AccountID: idText(r.User.ID), Login: r.User.Login, Standing: standingOf(r.AuthorAssociation),
		Verdict: verdictOf(r.State), Body: r.Body, SHA: r.CommitID, At: r.SubmittedAt}
}

// Neutral is c in the words every code host shares. GitHub changes a
// comment's updated_at when anyone edits it, so equal times mean the text is
// as its author wrote it.
func (c Comment) Neutral() codehost.Note {
	return codehost.Note{AccountID: idText(c.User.ID), Login: c.User.Login, Standing: standingOf(c.AuthorAssociation),
		Body: c.Body, At: c.CreatedAt, Unedited: !c.CreatedAt.IsZero() && c.UpdatedAt.Equal(c.CreatedAt)}
}
