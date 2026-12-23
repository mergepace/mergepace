package github

import (
	"context"
	"fmt"
	"time"
)

// ClosedAt is when issue number was closed, or zero while it is open.
func (w IssueWriter) ClosedAt(ctx context.Context, owner, name string, number int) (time.Time, error) {
	var issue struct {
		ClosedAt *time.Time `json:"closed_at"`
	}
	if err := w.C.get(ctx, fmt.Sprintf("%s/issues/%d", repoPath(owner, name), number), &issue); err != nil {
		return time.Time{}, err
	}
	if issue.ClosedAt == nil {
		return time.Time{}, nil
	}
	return *issue.ClosedAt, nil
}
