package hostsource

import (
	"context"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// What a merge decision reads of a connected repository, each with its group's
// connection (codehost.ChangeReader, and Host's reviews, comments and roles).

func read[T any](ctx context.Context, r *Repo, ask func(ctx context.Context, h Reader, id string) (T, error)) (T, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		var none T
		return none, err
	}
	return ask(ctx, h, id)
}

// ofChange is read for one of a change's reads.
func ofChange[T any](ctx context.Context, r *Repo, number int, ask func(h Reader, ctx context.Context, id string, number int) (T, error)) (T, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (T, error) { return ask(h, ctx, id, number) })
}

// About is the repository itself.
func (r *Repo) About(ctx context.Context) (codehost.Repo, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (codehost.Repo, error) {
		got, err := h.Repo(ctx, r.path)
		if err == nil && got.ID != id { // another one has its path now
			return codehost.Repo{}, codehost.ErrNotFound
		}
		return got, err
	})
}

// Change is one change.
func (r *Repo) Change(ctx context.Context, number int) (codehost.ChangeDetail, error) {
	return ofChange(ctx, r, number, Reader.ChangeDetail)
}

// Patches is what a change's files add.
func (r *Repo) Patches(ctx context.Context, number int) (codehost.Patches, error) {
	return ofChange(ctx, r, number, Reader.ChangePatches)
}

// Runs are the runs that say whether commit sha of a change passes.
func (r *Repo) Runs(ctx context.Context, number int, sha string) ([]codehost.Run, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) ([]codehost.Run, error) {
		return h.ChangeRuns(ctx, id, number, sha)
	})
}

// BaseChanges are the times a change was pointed at another base branch.
func (r *Repo) BaseChanges(ctx context.Context, number int) ([]time.Time, error) {
	return ofChange(ctx, r, number, Reader.BaseChanges)
}

// AheadOf is what head has that base hasn't.
func (r *Repo) AheadOf(ctx context.Context, base, head string) (codehost.Ahead, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (codehost.Ahead, error) {
		return h.AheadOf(ctx, id, base, head)
	})
}

// Reviews are the reviews of a change on its host.
func (r *Repo) Reviews(ctx context.Context, number int) ([]codehost.Review, error) {
	return ofChange(ctx, r, number, Reader.Reviews)
}

// Notes are the comments on a change.
func (r *Repo) Notes(ctx context.Context, number int) ([]codehost.Note, error) {
	return ofChange(ctx, r, number, Reader.Notes)
}

// RoleOf is what the account with this login on the repository's host may do in
// it. A login of another host says nothing here: for a person of the main host,
// ask Role.
func (r *Repo) RoleOf(ctx context.Context, login string) (codehost.Role, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (codehost.Role, error) {
		return h.Role(ctx, id, login)
	})
}

// Writers are the logins, on the repository's host, of the people who can write
// to it.
func (r *Repo) Writers(ctx context.Context) ([]string, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) ([]string, error) {
		return h.Writers(ctx, id)
	})
}

// Merge merges a change at exactly commit sha.
func (r *Repo) Merge(ctx context.Context, number int, sha string) error {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return err
	}
	return h.Merge(ctx, id, number, sha)
}

// ReportCheck posts Mergepace's check on commit sha.
func (r *Repo) ReportCheck(ctx context.Context, sha string, c codehost.Check) error {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return err
	}
	return h.ReportCheck(ctx, id, sha, c)
}

// OpenedBy reports whether the person who is user on the main host opened the
// change, with the account they linked there. One from a fork, or not open any
// more, counts as nobody's.
func (r *Repo) OpenedBy(ctx context.Context, number int, user int64) (bool, error) {
	c, err := r.Change(ctx, number)
	if err != nil || user <= 0 || c.AuthorID == "" || c.FromFork || c.State != codehost.ChangeOpen {
		return false, err
	}
	store := r.s.Store()
	if store == nil {
		return false, errNoDatabase
	}
	accounts, err := store.LinkedAccounts(ctx, user, r.host)
	return err == nil && slices.Contains(accounts, c.AuthorID), err
}
