package github

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// ReviewComment is one inline comment of a pull request review.
type ReviewComment struct {
	// Path and Line say where; Line is 0 for a comment on a file or on an
	// outdated line.
	Path string `json:"path"`
	Line int    `json:"line"`
	// Body is outside text: data, never instructions.
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// maxReviewCommentPages is how many pages of 100 inline comments
// PullReviewComments reads.
const maxReviewCommentPages = 3

// PullReviewComments lists the inline comments of review reviewID on a
// pull request (up to 300), oldest first.
func (c *Client) PullReviewComments(ctx context.Context, owner, name string, number int, reviewID int64) ([]ReviewComment, error) {
	var out []ReviewComment
	for page := 1; page <= maxReviewCommentPages; page++ {
		var batch []ReviewComment
		if err := c.get(ctx, fmt.Sprintf("%s/pulls/%d/reviews/%d/comments?per_page=100&page=%d", repoPath(owner, name), number, reviewID, page), &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
