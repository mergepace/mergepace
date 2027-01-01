package githubhost

import (
	"context"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// branchAPI is the part of the GitHub client the branch reads need
// (codehost.BranchLister, #1647). It sits beside API, so a client without
// it answers codehost.ErrUnsupported instead of failing to build.
type branchAPI interface {
	Branches(ctx context.Context, owner, name string, most int) ([]github.ListedBranch, bool, error)
	BranchRef(ctx context.Context, owner, name, branch string) (sha string, found bool, err error)
	MergedFromBranch(ctx context.Context, owner, name, branch, head string) (bool, error)
}

var (
	_ branchAPI             = (*github.Client)(nil)
	_ codehost.BranchLister = (*Adapter)(nil)
)

func (a *Adapter) branches(repoID string) (branchAPI, string, string, error) {
	api, ok := a.api.(branchAPI)
	if !ok {
		return nil, "", "", codehost.ErrUnsupported
	}
	owner, name, err := a.known(repoID)
	return api, owner, name, err
}

// Branches lists repoID's branches, at most most.
func (a *Adapter) Branches(ctx context.Context, repoID string, most int) ([]codehost.Branch, bool, error) {
	api, owner, name, err := a.branches(repoID)
	if err != nil {
		return nil, false, err
	}
	got, more, err := api.Branches(ctx, owner, name, most)
	if err != nil {
		return nil, false, fail(err)
	}
	out := make([]codehost.Branch, 0, len(got))
	for _, b := range got {
		out = append(out, codehost.Branch{Name: b.Name, Head: b.Commit.SHA, Protected: b.Protected})
	}
	return out, more, nil
}

// BranchHead is branch's head now; codehost.ErrNotFound when it is gone.
func (a *Adapter) BranchHead(ctx context.Context, repoID, branch string) (string, error) {
	api, owner, name, err := a.branches(repoID)
	if err != nil {
		return "", err
	}
	sha, found, err := api.BranchRef(ctx, owner, name, branch)
	switch {
	case err != nil:
		return "", fail(err)
	case !found:
		return "", codehost.ErrNotFound
	}
	return sha, nil
}

// MergedAt reports whether a pull request from branch merged at exactly
// head.
func (a *Adapter) MergedAt(ctx context.Context, repoID, branch, head string) (bool, error) {
	api, owner, name, err := a.branches(repoID)
	if err != nil {
		return false, err
	}
	ok, err := api.MergedFromBranch(ctx, owner, name, branch, head)
	return ok, fail(err)
}
