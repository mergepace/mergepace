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

// OpenAlerts is 0 when no security alert of the repository is open.
func (r *Repo) OpenAlerts(ctx context.Context) (int, error) {
	return read(ctx, r, func(ctx context.Context, h Reader, id string) (int, error) {
		a, ok := h.(codehost.AlertReader)
		if !ok {
			return 0, codehost.ErrUnsupported
		}
		return a.OpenAlerts(ctx, id)
	})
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

// Host is the repository's own host as its adapter, for what works on a
// codehost.Host: it reads and changes this repository only, whatever ID or path
// it is given, with its group's connection. The adapter's other calls have no
// token, so they end in an error. False when the host isn't listed.
func (r *Repo) Host() (codehost.Host, bool) {
	h, ok := r.s.Hosts[r.host]
	if !ok {
		return nil, false
	}
	return ownHost{h, r}, true
}

type ownHost struct {
	Reader
	r *Repo
}

var (
	_ codehost.Reverter  = ownHost{}
	_ codehost.Labeler   = ownHost{}
	_ codehost.HeadMover = ownHost{}
)

func (o ownHost) Repo(ctx context.Context, _ string) (codehost.Repo, error) { return o.r.About(ctx) }

// PageLink links to page p of the repository on its host.
func (o ownHost) PageLink(p codehost.Page, _ string) (codehost.Link, bool) {
	if l, ok := o.Reader.(codehost.Pages); ok {
		return l.PageLink(p, o.r.path)
	}
	return codehost.Link{}, false
}

func (o ownHost) ChangeFiles(ctx context.Context, _ string, number int) (codehost.Files, error) {
	return ofChange(ctx, o.r, number, Reader.ChangeFiles)
}

func (o ownHost) ChangesBetween(ctx context.Context, _ string, from, to time.Time) ([]codehost.Change, error) {
	return read(ctx, o.r, func(ctx context.Context, h Reader, id string) ([]codehost.Change, error) {
		return h.ChangesBetween(ctx, id, from, to)
	})
}

func (o ownHost) RunsBetween(ctx context.Context, _, branch string, from, to time.Time) ([]codehost.Run, error) {
	return read(ctx, o.r, func(ctx context.Context, h Reader, id string) ([]codehost.Run, error) {
		return h.RunsBetween(ctx, id, branch, from, to)
	})
}

// onlySome makes a call that only some adapters have, C, on o's repository.
func onlySome[C, T any](ctx context.Context, o ownHost, call func(ctx context.Context, h C, id string) (T, error)) (T, error) {
	return read(ctx, o.r, func(ctx context.Context, h Reader, id string) (T, error) {
		if can, ok := h.(C); ok {
			return call(ctx, can, id)
		}
		var none T
		return none, codehost.ErrUnsupported
	})
}

func (o ownHost) RevertChange(ctx context.Context, _ string, number int, title, body string) (codehost.Change, error) {
	return onlySome(ctx, o, func(ctx context.Context, h codehost.Reverter, id string) (codehost.Change, error) {
		return h.RevertChange(ctx, id, number, title, body)
	})
}

func (o ownHost) AddChangeLabel(ctx context.Context, _ string, number int, label string) error {
	_, err := onlySome(ctx, o, func(ctx context.Context, h codehost.Labeler, id string) (struct{}, error) {
		return struct{}{}, h.AddChangeLabel(ctx, id, number, label)
	})
	return err
}

func (o ownHost) ReadHeadMove(ctx context.Context, _, approved, head, base string) (codehost.HeadMove, error) {
	return onlySome(ctx, o, func(ctx context.Context, h codehost.HeadMover, id string) (codehost.HeadMove, error) {
		return h.ReadHeadMove(ctx, id, approved, head, base)
	})
}
