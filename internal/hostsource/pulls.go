package hostsource

import (
	"context"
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
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (codehost.ChangeDetail, error) {
		return h.ChangeDetail(ctx, id, number)
	})
}

// Patches is what a change's files add.
func (r *Repo) Patches(ctx context.Context, number int) (codehost.Patches, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (codehost.Patches, error) {
		return h.ChangePatches(ctx, id, number)
	})
}

// Runs are the runs that say whether commit sha of a change passes.
func (r *Repo) Runs(ctx context.Context, number int, sha string) ([]codehost.Run, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) ([]codehost.Run, error) {
		return h.ChangeRuns(ctx, id, number, sha)
	})
}

// BaseChanges are the times a change was pointed at another base branch.
func (r *Repo) BaseChanges(ctx context.Context, number int) ([]time.Time, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) ([]time.Time, error) {
		return h.BaseChanges(ctx, id, number)
	})
}

// AheadOf is what head has that base hasn't.
func (r *Repo) AheadOf(ctx context.Context, base, head string) (codehost.Ahead, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (codehost.Ahead, error) {
		return h.AheadOf(ctx, id, base, head)
	})
}

// Reviews are the reviews of a change on its host.
func (r *Repo) Reviews(ctx context.Context, number int) ([]codehost.Review, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) ([]codehost.Review, error) {
		return h.Reviews(ctx, id, number)
	})
}

// Notes are the comments on a change.
func (r *Repo) Notes(ctx context.Context, number int) ([]codehost.Note, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) ([]codehost.Note, error) {
		return h.Notes(ctx, id, number)
	})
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
