package hostsource

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Makers are the logins, on the repository's host, of who opened a change,
// pushed to it or made its commits (codehost.ChangeReader).
func (r *Repo) Makers(ctx context.Context, number int) ([]string, error) {
	made, err := ofChange(ctx, r, number, Reader.Makers)
	return logins(made), err
}

func logins(list []codehost.Account) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.Login)
	}
	return out
}

// Built is who built a change, on both hosts. The two are matched only by the
// sign-ins people linked: a number or a login of one host is never one of the
// other.
type Built struct {
	Users  []int64  // user IDs on the main host
	Logins []string // logins on the repository's host
	// Unknown: a commit's maker can't be told, so it could be anyone's.
	Unknown bool
	// Unlinked: someone who built it linked no account on the repository's
	// host, so an approval given there could be theirs.
	Unlinked bool
}

// BuiltBy is who built the change: whoever made it on its host, and users, the
// main host's IDs of those who claimed its work.
func (r *Repo) BuiltBy(ctx context.Context, number int, users []int64) (Built, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return Built{}, err
	}
	made, err := h.Makers(ctx, id, number)
	unknown := errors.Is(err, codehost.ErrMakersUnknown)
	if err != nil && !unknown {
		return Built{}, err
	}
	store := r.s.Store()
	if store == nil {
		return Built{}, errNoDatabase
	}
	out := Built{Users: users, Logins: logins(made), Unknown: unknown}
	seen, ids := map[string]bool{}, []string(nil)
	for _, a := range made {
		seen[a.ID], ids = true, append(ids, a.ID)
	}
	linked, err := store.LinkedUsers(ctx, r.host, ids)
	if err != nil {
		return Built{}, err
	}
	out.Users = append(out.Users[:len(out.Users):len(out.Users)], linked...)
	for _, user := range users {
		accounts, err := store.LinkedAccounts(ctx, user, r.host)
		if err != nil {
			return Built{}, err
		}
		out.Unlinked = out.Unlinked || len(accounts) == 0
		for _, account := range accounts {
			if seen[account] {
				continue
			}
			seen[account] = true
			login, err := h.AccountLogin(ctx, account)
			if errors.Is(err, codehost.ErrNotFound) {
				continue // gone: it approves nothing
			}
			if err != nil {
				return Built{}, err
			}
			out.Logins = append(out.Logins, login)
		}
	}
	return out, nil
}
