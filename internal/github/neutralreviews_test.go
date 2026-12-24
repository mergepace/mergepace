package github

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestReviewNeutral(t *testing.T) {
	t.Parallel()

	for state, want := range map[string]codehost.Verdict{
		"APPROVED": codehost.Approve, "CHANGES_REQUESTED": codehost.RequestChanges, "COMMENTED": codehost.Comment,
		"DISMISSED": codehost.Dismissed, "PENDING": codehost.Pending, "": codehost.VerdictUnknown, "NEW": codehost.VerdictUnknown,
	} {
		if got := (Review{State: state}).Neutral().Verdict; got != want {
			t.Errorf("state %q = %q, want %q", state, got, want)
		}
	}
	at := time.Unix(100, 0)
	r := Review{ID: 9, Body: "b", State: "APPROVED", CommitID: "abc", AuthorAssociation: "MEMBER", SubmittedAt: at}
	r.User.Login, r.User.ID = "Rev", 5
	want := codehost.Review{ID: "9", AccountID: "5", Login: "Rev", Standing: codehost.StandingListed, Verdict: codehost.Approve, Body: "b", SHA: "abc", At: at}
	if got := r.Neutral(); got != want {
		t.Errorf("review = %+v, want %+v", got, want)
	}
	if got := (Review{}).Neutral(); got != (codehost.Review{}) {
		t.Errorf("a review with nothing known = %+v", got)
	}
}

func TestCommentNeutral(t *testing.T) {
	t.Parallel()

	at := time.Unix(100, 0)
	c := Comment{Body: "b", CreatedAt: at, UpdatedAt: at}
	c.User.Login, c.User.ID = "Rev", 5
	want := codehost.Note{AccountID: "5", Login: "Rev", Body: "b", At: at, Unedited: true}
	if got := c.Neutral(); got != want {
		t.Errorf("comment = %+v, want %+v", got, want)
	}
	for association, want := range map[string]codehost.Standing{
		"OWNER": codehost.StandingListed, "COLLABORATOR": codehost.StandingListed, "CONTRIBUTOR": codehost.StandingContributor,
		"NONE": codehost.StandingOutsider, "": codehost.StandingUnknown, "NEW": codehost.StandingUnknown,
	} {
		if got := (Comment{AuthorAssociation: association}).Neutral().Standing; got != want {
			t.Errorf("association %q = %q, want %q", association, got, want)
		}
	}
	for name, edited := range map[string]Comment{
		"edited":            {CreatedAt: at, UpdatedAt: at.Add(time.Second)},
		"no update time":    {CreatedAt: at},
		"no times":          {},
		"no creation time":  {UpdatedAt: at},
		"changed before it": {CreatedAt: at, UpdatedAt: at.Add(-time.Second)},
	} {
		if n := edited.Neutral(); n.Unedited || !n.At.Equal(edited.CreatedAt) {
			t.Errorf("%s = %+v, want it to count as edited, at the time it was written", name, n)
		}
	}
}
