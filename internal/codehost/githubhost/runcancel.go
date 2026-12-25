package githubhost

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// runCancelAPI is the optional part of API that stops CI runs
// (*github.Client.CancelBranchRuns, Actions: read and write).
type runCancelAPI interface {
	CancelBranchRuns(ctx context.Context, owner, name, branch, sha string) (int, error)
}

var (
	_ runCancelAPI          = (*github.Client)(nil)
	_ codehost.RunCanceller = (*Adapter)(nil)
)

// CancelRuns stops the GitHub Actions runs of exactly sha on branch that
// are queued or running (codehost.RunCanceller). An API without the call is
// codehost.ErrUnsupported; GitHub refusing it is
// codehost.ErrCancelNotAllowed.
func (a *Adapter) CancelRuns(ctx context.Context, repoID, branch, sha string) (int, error) {
	c, ok := a.api.(runCancelAPI)
	if !ok {
		return 0, codehost.ErrUnsupported
	}
	owner, name, err := a.known(repoID)
	if err != nil {
		return 0, err
	}
	n, err := c.CancelBranchRuns(ctx, owner, name, branch, sha)
	if errors.Is(err, github.ErrCancelNotAllowed) {
		return n, codehost.ErrCancelNotAllowed
	}
	return n, err
}
