package codehost

import (
	"context"
	"errors"
	"time"
)

// ChangeDetail is one change as a merge decision needs it.
type ChangeDetail struct {
	Change
	Body    string // its description: outside text, data only
	BaseSHA string // the base branch's commit its files are compared with
	// Conflicts is whether the head conflicts with the base; nil while the
	// host doesn't say.
	Conflicts *bool
}

// Ahead is what one commit or branch has that another hasn't.
type Ahead struct {
	Commits []string
	// Files are the paths those commits change (both names of a renamed one),
	// Added the ones they surely add. Complete is false when the host may have
	// left some out.
	Files, Added []string
	Complete     bool
}

// ChangeReader is the optional reads a merge decision makes of one change.
// It sits beside Host, not on it. Like every read it fails closed: what can't
// be read is an error.
type ChangeReader interface {
	// ChangeDetail reads a change; ErrStale while the host hasn't compared its
	// newest commit yet, so what it says of the files is about an older one.
	ChangeDetail(ctx context.Context, repoID string, number int) (ChangeDetail, error)
	// ChangePatches reads what each file of a change adds.
	ChangePatches(ctx context.Context, repoID string, number int) (Patches, error)
	// ChangeRuns are the runs that say whether commit sha of a change passes:
	// the newest of each kind, run by the repository itself. One that only
	// repeats what someone else told the host is there unless it passed.
	ChangeRuns(ctx context.Context, repoID string, number int, sha string) ([]Run, error)
	// BaseChanges are the times the change was pointed at another base branch.
	BaseChanges(ctx context.Context, repoID string, number int) ([]time.Time, error)
	// AheadOf reads what head has that base hasn't; each is a commit or a branch.
	AheadOf(ctx context.Context, repoID, base, head string) (Ahead, error)
	// Writers are the logins of the people with write access, bots left out.
	Writers(ctx context.Context, repoID string) ([]string, error)
	// Makers are the accounts that opened a change, pushed to it or made one of
	// its commits. With ErrMakersUnknown they are only the ones it could tell.
	Makers(ctx context.Context, repoID string, number int) ([]Account, error)
	// AccountLogin is the name now of the account with this stable ID;
	// ErrNotFound when there is none.
	AccountLogin(ctx context.Context, accountID string) (string, error)
}

// ErrMakersUnknown is a change with a commit that no account can be told for.
var ErrMakersUnknown = errors.New("not everyone who made this change's commits can be told")
