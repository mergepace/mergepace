package codehost

import (
	"context"
	"errors"
)

// RunCanceller is the optional stop of CI runs that no longer count: a
// merge train that ended without landing keeps its CI going on the host,
// and its jobs take runners the next train waits for (#936). It sits
// beside Host, not on it; ask with a type assertion (CancelRuns does), and
// a host without it works as before: nothing is stopped.
type RunCanceller interface {
	// CancelRuns stops the CI runs of commit sha on branch that are queued
	// or running, and only those: a run on another branch or of another
	// commit, or one whose branch or commit can't be read, is left alone.
	// It answers how many it asked to stop. ErrCancelNotAllowed when the
	// host refuses because Mergepace's connection may not stop runs there.
	CancelRuns(ctx context.Context, repoID, branch, sha string) (int, error)
}

// ErrCancelNotAllowed: the host refused to stop a run because Mergepace's
// connection may not (the permission the adapter names is missing).
// Callers treat it as nothing to do, not as a failure.
var ErrCancelNotAllowed = errors.New("Mergepace's connection may not stop CI runs on this repository")

// CancelRuns stops h's queued and running CI runs of exactly sha on
// branch, when h can (RunCanceller). A nil host or one without it is
// ErrUnsupported, and so is an empty branch or commit: nothing is ever
// stopped by a guess.
func CancelRuns(ctx context.Context, h Host, repoID, branch, sha string) (int, error) {
	c, ok := h.(RunCanceller)
	if !ok || h == nil || repoID == "" || branch == "" || sha == "" {
		return 0, ErrUnsupported
	}
	return c.CancelRuns(ctx, repoID, branch, sha)
}
