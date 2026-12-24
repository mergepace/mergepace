package codehost

import (
	"context"
	"errors"
)

// MergeWhy is why a host didn't merge a change, as far as the core acts on
// it differently.
type MergeWhy string

const (
	// MergeNoPermission: Mergepace's connection may not merge there. Trying
	// again soon doesn't help; a person has to change it.
	MergeNoPermission MergeWhy = "no_permission"
	// MergeBaseMoved: another merge landed a moment ago. Trying the same
	// commit again within seconds is usually enough.
	MergeBaseMoved MergeWhy = "base_moved"
	// MergeNotReady: the host says the change can't be merged now. Right
	// after a push it may not have worked it out yet.
	MergeNotReady MergeWhy = "not_ready"
	// MergeOther is every other refusal: conflicts, new commits, no way of
	// merging the repository allows, a change that isn't there.
	MergeOther MergeWhy = "other"
)

// MergeRefusal is a host's clear "no" to Host.Merge: it answered, and it
// didn't merge. A lost answer, a rate limit or a server error is never one:
// an adapter passes those through as they are, so the core tries again.
type MergeRefusal struct {
	Why MergeWhy
	// Status is the host's HTTP status; 0 when there is none to tell.
	Status int
	// Message is why, in words with no secrets. It can be the host's own
	// answer, so it is outside text: people read it, nothing acts on it.
	Message string
	// Err is the error every host shares for it (ErrStale, ErrNotFound), or
	// nil.
	Err error
}

func (e *MergeRefusal) Error() string { return e.Message }

// Unwrap lets errors.Is find ErrStale and ErrNotFound.
func (e *MergeRefusal) Unwrap() error { return e.Err }

// RefusedMerge says whether err, from Host.Merge, is the host refusing the
// merge, and how. The errors every host shares count too: they are clear
// answers. Anything else is false: nobody knows whether it would merge.
func RefusedMerge(err error) (*MergeRefusal, bool) {
	var r *MergeRefusal
	if errors.As(err, &r) {
		return r, true
	}
	var refused *RefusedError
	if errors.As(err, &refused) {
		return &MergeRefusal{Why: MergeNoPermission, Message: refused.Message, Err: err}, true
	}
	for _, known := range []error{ErrStale, ErrNotFound, ErrConflict, ErrUnsupported} {
		if errors.Is(err, known) {
			return &MergeRefusal{Why: MergeOther, Message: known.Error(), Err: known}, true
		}
	}
	return nil, false
}

// MergeByPath merges change number at exactly sha on h, in the repository
// whose stable ID repoID gives. That ID may be one kept from before: when h
// doesn't know it, repoID is asked once more with reread set, and the merge
// is tried again (nothing merged the first time). A nil h is ErrUnsupported.
func MergeByPath(ctx context.Context, h Host, number int, sha string, repoID func(ctx context.Context, reread bool) (string, error)) error {
	if h == nil {
		return ErrUnsupported
	}
	for reread := false; ; reread = true {
		id, err := repoID(ctx, reread)
		if err != nil {
			return err
		}
		err = h.Merge(ctx, id, number, sha)
		var answered *MergeRefusal
		if reread || !errors.Is(err, ErrNotFound) || errors.As(err, &answered) {
			return err
		}
	}
}
