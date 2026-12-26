package github

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/hostpeople"
)

// PeopleHosts is hostpeople.Host for the main host and the connected ones.
type PeopleHosts struct {
	// Names are the workspace's repositories, of every account.
	Names func(ctx context.Context) ([]string, error)
	// IsMain says whether a host is the main one, which Main reads.
	IsMain func(host string) bool
	Main   *Client
	// Away reads a repository on another host, nil when it can't be.
	Away func(repo string) PeopleAway
}

// PeopleAway is a repository on another host (hostsource.Repo). It tells people by
// login only, unique on that host.
type PeopleAway interface {
	Writers(ctx context.Context) ([]string, error)
}

// errNoReader is a repository no connection reads any more.
var errNoReader = errors.New("no connection reads the repository")

// Repos implements hostpeople.Host: the names that start with the account's login.
func (h PeopleHosts) Repos(ctx context.Context, a hostpeople.Account) ([]string, error) {
	all, err := h.Names(ctx)
	if err != nil || a.Login == "" {
		return nil, err
	}
	var out []string
	for _, repo := range all {
		if owner, _, ok := strings.Cut(repo, "/"); ok && strings.EqualFold(owner, a.Login) {
			out = append(out, repo)
		}
	}
	return out, nil
}

// Owners implements hostpeople.Host. Only the main host is asked; a person's own account
// is theirs.
func (h PeopleHosts) Owners(ctx context.Context, a hostpeople.Account, repo string) ([]hostpeople.Access, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !h.IsMain(a.Host) || h.Main == nil {
		return nil, hostpeople.ErrOwnersUnread
	}
	people, err := h.Main.OrgOwners(ctx, owner, name)
	switch {
	case errors.Is(err, ErrNotOrg):
		return []hostpeople.Access{{ID: a.OwnerID, Login: a.Login}}, nil
	case errors.Is(err, ErrNoMembersRead):
		return nil, hostpeople.ErrOwnersUnread
	}
	return accessOf(people), err
}

// Writers implements hostpeople.Host.
func (h PeopleHosts) Writers(ctx context.Context, repo string) ([]hostpeople.Access, error) {
	if away := h.Away(repo); away != nil {
		logins, err := away.Writers(ctx)
		var out []hostpeople.Access
		for _, login := range logins {
			out = append(out, hostpeople.Access{ID: "@" + strings.ToLower(login), Login: login})
		}
		return out, err
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || h.Main == nil {
		return nil, errNoReader
	}
	people, err := h.Main.Writers(ctx, owner, name)
	return accessOf(people), err
}

func accessOf(people []Person) []hostpeople.Access {
	var out []hostpeople.Access
	for _, p := range people {
		out = append(out, hostpeople.Access{ID: strconv.FormatInt(p.ID, 10), Login: p.Login, Admin: p.Admin})
	}
	return out
}
