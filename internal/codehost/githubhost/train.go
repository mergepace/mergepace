package githubhost

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// The branch calls of a merge train (CapTrain): GitHub's refs, merges and
// commit objects, with the App's Contents: write, as for branch updates.
//
// A train starts CI once (#1168). On GitHub only a push starts CI, and each
// branch call is a push, so every commit the branch gets while the train is
// built says skipCI in its message: GitHub Actions starts no run for a push
// whose head commit says it, on any branch, and most other CI services read
// it too. StartCI then moves the branch, once, to a commit with the same
// files that doesn't say it: the one push that starts CI.

// skipCI keeps a commit on a train branch from starting CI.
const skipCI = "[skip ci]"

// CreateBranch makes branch holding commit sha's files, at a new commit on
// top of sha that starts no CI; an error when the branch exists. Making the
// branch at sha itself would start CI on sha.
func (a *Adapter) CreateBranch(ctx context.Context, repoID, branch, sha string) error {
	owner, name, err := a.known(repoID)
	if err != nil {
		return err
	}
	quiet, err := a.sameFiles(ctx, owner, name, sha, "Start "+branch+" "+skipCI)
	if err != nil {
		return err
	}
	return fail(a.api.CreateBranch(ctx, owner, name, branch, quiet))
}

// MergeInto merges commit head into branch and returns the branch's new
// head, a commit that starts no CI; codehost.ErrConflict when they
// conflict.
func (a *Adapter) MergeInto(ctx context.Context, repoID, branch, head string) (string, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return "", err
	}
	sha, err := a.api.MergeIntoBranch(ctx, owner, name, branch, head, "Merge "+head+" into "+branch+" "+skipCI)
	if errors.Is(err, github.ErrMergeConflict) {
		return "", codehost.ErrConflict
	}
	return sha, fail(err)
}

// StartCI moves branch from head to a new commit on top of it holding the
// same files, whose message doesn't skip CI, and returns it: the one push
// that starts the train's CI. GitHub refuses the move when the branch's
// head isn't head any more.
func (a *Adapter) StartCI(ctx context.Context, repoID, branch, head string) (string, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return "", err
	}
	sha, err := a.sameFiles(ctx, owner, name, head, "Test "+branch)
	if err != nil {
		return "", err
	}
	if err := a.api.MoveBranch(ctx, owner, name, branch, sha); err != nil {
		return "", fail(err)
	}
	return sha, nil
}

// sameFiles makes a commit on top of parent holding exactly parent's files,
// with message, on no branch.
func (a *Adapter) sameFiles(ctx context.Context, owner, name, parent, message string) (string, error) {
	tree, err := a.api.CommitTree(ctx, owner, name, parent)
	if err != nil {
		return "", fail(err)
	}
	sha, err := a.api.CreateCommit(ctx, owner, name, tree, message, []string{parent})
	return sha, fail(err)
}

// SameTree says whether commits a and b hold the same tree.
func (a *Adapter) SameTree(ctx context.Context, repoID, x, y string) (bool, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return false, err
	}
	tx, err := a.api.CommitTree(ctx, owner, name, x)
	if err != nil {
		return false, fail(err)
	}
	ty, err := a.api.CommitTree(ctx, owner, name, y)
	if err != nil {
		return false, fail(err)
	}
	return tx == ty, nil
}

// DeleteBranch deletes branch; one already gone is no error.
func (a *Adapter) DeleteBranch(ctx context.Context, repoID, branch string) error {
	owner, name, err := a.known(repoID)
	if err != nil {
		return err
	}
	return fail(a.api.DeleteBranch(ctx, owner, name, branch))
}
