package github

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestChangeReviewsAndNotes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	c := fixedPathClient(t, "/repos/acme/app/pulls/7/reviews", `[{"id":9,"state":"APPROVED","commit_id":"abc","user":{"login":"rev","id":5}}]`)
	reviews, err := c.ChangeReviews(ctx, "acme", "app", 7)
	if err != nil || len(reviews) != 1 || reviews[0].Verdict != codehost.Approve || reviews[0].AccountID != "5" || reviews[0].SHA != "abc" {
		t.Errorf("reviews = %+v, %v", reviews, err)
	}
	if got, err := c.ChangeReviews(ctx, "acme", "gone", 7); err == nil || got != nil {
		t.Errorf("a read that fails = %+v, %v", got, err)
	}
	c = fixedPathClient(t, "/repos/acme/app/issues/7/comments",
		`[{"body":"kept","user":{"login":"rev","id":5},"created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}]`)
	notes, err := c.ChangeNotes(ctx, "acme", "app", 7)
	if err != nil || len(notes) != 1 || notes[0].Login != "rev" || !notes[0].Unedited {
		t.Errorf("notes = %+v, %v", notes, err)
	}
	if got, err := c.ChangeNotes(ctx, "acme", "gone", 7); err == nil || got != nil {
		t.Errorf("a read that fails = %+v, %v", got, err)
	}
}
