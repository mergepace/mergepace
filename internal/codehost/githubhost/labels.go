package githubhost

import (
	"context"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// labelAPI is the client call AddChangeLabel makes: on GitHub a pull
// request's labels are its issue's.
type labelAPI interface {
	AddIssueLabel(ctx context.Context, owner, name string, number int, label string) error
}

var (
	_ labelAPI         = (*github.Client)(nil)
	_ codehost.Labeler = (*Adapter)(nil)
)

// AddChangeLabel adds label to pull request number (Issues: write).
func (a *Adapter) AddChangeLabel(ctx context.Context, repoID string, number int, label string) error {
	owner, name, err := a.known(repoID)
	if err != nil {
		return err
	}
	api, ok := a.api.(labelAPI)
	if !ok {
		return codehost.ErrUnsupported
	}
	return api.AddIssueLabel(ctx, owner, name, number, label)
}
