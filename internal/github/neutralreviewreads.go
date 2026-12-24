package github

import (
	"context"

	"github.com/mergepace/mergepace/internal/codehost"
)

// ChangeReviews is PullReviews in the words every code host shares.
func (c *Client) ChangeReviews(ctx context.Context, owner, name string, number int) ([]codehost.Review, error) {
	reviews, err := c.PullReviews(ctx, owner, name, number)
	return neutralAll(reviews, err, Review.Neutral)
}

// ChangeNotes is PullComments in the words every code host shares.
func (c *Client) ChangeNotes(ctx context.Context, owner, name string, number int) ([]codehost.Note, error) {
	comments, err := c.PullComments(ctx, owner, name, number)
	return neutralAll(comments, err, Comment.Neutral)
}
