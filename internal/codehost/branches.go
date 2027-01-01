package codehost

import "context"

// Branch is one branch of a repository as its host lists it.
type Branch struct {
	Name string
	Head string // the commit it points to
	// Protected is true when the host protects it (rules, protection), and
	// also when the host didn't say: an unknown branch is never taken for
	// an unprotected one.
	Protected bool
}

// BranchLister is the optional read of a repository's branches that
// deleting agents' leftover branches needs (internal/branchclean, #1647).
// It sits beside Host, not on it; ask with a type assertion and treat a
// host without it as unable to (nothing is deleted, and the setting says
// so). The delete itself is Host.DeleteBranch. Like every read it fails
// closed: what can't be read is an error, never a guess.
type BranchLister interface {
	// Branches lists repoID's branches, in the host's order, at most most;
	// more is true when there were others it didn't list.
	Branches(ctx context.Context, repoID string, most int) (list []Branch, more bool, err error)
	// BranchHead is branch's head now; ErrNotFound when there is no such
	// branch.
	BranchHead(ctx context.Context, repoID, branch string) (string, error)
	// MergedAt reports whether a change from branch merged with exactly
	// head as its head, so the branch holds no commit that never merged.
	MergedAt(ctx context.Context, repoID, branch, head string) (bool, error)
}
