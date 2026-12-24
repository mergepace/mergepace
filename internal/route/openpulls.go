package route

import (
	"context"

	"github.com/mergepace/mergepace/internal/github"
)

// OpenPulls is OpenChanges in GitHub's own type, for the pages that haven't
// moved to codehost.Change yet (#661). New code calls OpenChanges.
func (r *Router) OpenPulls(ctx context.Context, repo string) ([]github.PullRequest, error) {
	changes, err := r.OpenChanges(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := make([]github.PullRequest, len(changes))
	for i, c := range changes {
		out[i] = github.PullOf(c)
	}
	return out, nil
}
