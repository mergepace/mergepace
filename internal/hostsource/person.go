package hostsource

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

const (
	seenFor  = 5 * time.Minute // how long an answer about a person is reused, as the main host's is
	seenMost = 10000           // answers kept in all
	seenEach = 500             // and for one session
)

// seenBy is whether a person could open a repository.
type seenBy struct {
	ok bool
	at time.Time
}

// personKey marks a call made as a person, with their session's hash.
type personKey struct{}

func seenKey(session, host, path string) string {
	return session + " " + host + ":" + strings.ToLower(path)
}

// sessionOf is a seenKey's session.
func sessionOf(key string) string {
	session, _, _ := strings.Cut(key, " ")
	return session
}

// CanSee reports whether the person whose web session has this hash can open
// the repository on its host, with their own sign-in there, and a connected
// group has it. Seeing its page there isn't enough: they must be able to read
// its code, since Mergepace shows file names. False, with no error, for
// someone who isn't signed in with the host in that session. An error is a host
// or a database that can't answer now: no access either.
func (r *Repo) CanSee(ctx context.Context, session string) (bool, error) {
	h, ok := r.s.Hosts[r.host]
	if !ok || session == "" || r.s.People == nil {
		return false, nil
	}
	f, err := r.s.find(ctx, r.host, r.path)
	switch {
	case errors.Is(err, ErrNotConnected):
		return false, nil
	case err != nil:
		return false, err
	}
	key := seenKey(session, r.host, r.path)
	now := r.s.now()
	if a, ok := r.s.seen.Get(key); ok && now.Sub(a.at) < seenFor {
		return a.ok, nil
	}
	if _, err := r.s.People.Token(ctx, session, r.host); errors.Is(err, oauthclient.ErrSignInAgain) {
		return false, nil // not kept: they may sign in with it any moment
	} else if err != nil {
		return false, err
	}
	sees, err := r.readsCode(context.WithValue(ctx, personKey{}, session), h, f.RepoID)
	if err != nil {
		return false, err
	}
	r.s.seen.Put(key, seenBy{sees, now})
	return sees, nil
}

// SignedIn reports whether the person whose web session has this hash is signed
// in with the repository's host there. It says nothing about the repository.
func (r *Repo) SignedIn(ctx context.Context, session string) (bool, error) {
	if session == "" || r.s.People == nil {
		return false, nil
	}
	_, err := r.s.People.Token(ctx, session, r.host)
	if errors.Is(err, oauthclient.ErrSignInAgain) {
		return false, nil
	}
	return err == nil, err
}

// Linked reports whether the person who is user on the main host has linked an
// account on the repository's host.
func (r *Repo) Linked(ctx context.Context, user int64) (bool, error) {
	store := r.s.Store()
	if store == nil {
		return false, errNoDatabase
	}
	accounts, err := store.LinkedAccounts(ctx, user, r.host)
	return len(accounts) > 0, err
}

// readsCode reports whether ctx's person can read the code of the repository
// with ID id, which must still be the one at r's path. One with no commit yet
// has no code to read: there, it is whether they are a member who could.
func (r *Repo) readsCode(ctx context.Context, h Reader, id string) (bool, error) {
	got, err := h.Repo(ctx, r.path)
	if errors.Is(err, codehost.ErrNotFound) {
		return false, nil
	}
	if err != nil || got.ID != id {
		return false, err
	}
	if got.DefaultBranch != "" {
		owner, name := r.split()
		head, err := h.BranchHead(ctx, owner, name, got.DefaultBranch)
		if !errors.Is(err, codehost.ErrNotFound) {
			return err == nil && head != "", err
		}
	}
	// No commit, or not for them to see: a host can answer both the same.
	ids, err := h.MemberRepos(ctx)
	return err == nil && slices.Contains(ids, id), err
}

// Role is what the person who is user on the main host may do in the
// repository: their role on its host, read with its group's connection for the
// sign-in there that they linked to their account, by its stable ID and never by
// a name. With more than one linked there, the highest. Nothing for someone who
// linked none, and for a repository no group has.
func (r *Repo) Role(ctx context.Context, user int64) (codehost.Role, error) {
	if user <= 0 {
		return codehost.RoleNone, nil
	}
	ctx, h, id, err := r.open(ctx)
	if errors.Is(err, ErrNotConnected) || errors.Is(err, errNotListed) {
		return codehost.RoleNone, nil
	}
	if err != nil {
		return codehost.RoleNone, err
	}
	store := r.s.Store()
	if store == nil {
		return codehost.RoleNone, errNoDatabase
	}
	accounts, err := store.LinkedAccounts(ctx, user, r.host)
	if err != nil {
		return codehost.RoleNone, err
	}
	best := codehost.RoleNone
	for _, account := range accounts {
		role, err := h.AccountRole(ctx, id, account)
		if err != nil {
			return codehost.RoleNone, err
		}
		if rank(role) > rank(best) {
			best = role
		}
	}
	return best, nil
}

// rank orders the roles; one it doesn't know is none.
func rank(r codehost.Role) int {
	switch r {
	case codehost.RoleViewer:
		return 1
	case codehost.RoleMember:
		return 2
	case codehost.RoleAdmin:
		return 3
	case codehost.RoleOwner:
		return 4
	}
	return 0
}
