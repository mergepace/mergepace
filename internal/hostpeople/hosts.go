package hostpeople

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// Hosts is Host for the main host and the connected ones.
type Hosts struct {
	// Names are the workspace's repositories, of every account.
	Names func(ctx context.Context) ([]string, error)
	// IsMain says whether a host is the main one, which Main reads.
	IsMain func(host string) bool
	Main   *github.Client
	// Away reads a repository on another host, nil when it can't be.
	Away func(repo string) Away
}

// Away is a repository on another host (hostsource.Repo). It tells people by
// login only, unique on that host.
type Away interface {
	Writers(ctx context.Context) ([]string, error)
}

// errNoReader is a repository no connection reads any more.
var errNoReader = errors.New("no connection reads the repository")

// Repos implements Host: the names that start with the account's login.
func (h Hosts) Repos(ctx context.Context, a workspaces.Account) ([]string, error) {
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

// Owners implements Host. Only the main host is asked; a person's own account
// is theirs.
func (h Hosts) Owners(ctx context.Context, a workspaces.Account, repo string) ([]Access, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !h.IsMain(a.Host) || h.Main == nil {
		return nil, ErrOwnersUnread
	}
	people, err := h.Main.OrgOwners(ctx, owner, name)
	switch {
	case errors.Is(err, github.ErrNotOrg):
		return []Access{{ID: a.OwnerID, Login: a.Login}}, nil
	case errors.Is(err, github.ErrNoMembersRead):
		return nil, ErrOwnersUnread
	}
	return accessOf(people), err
}

// Writers implements Host.
func (h Hosts) Writers(ctx context.Context, repo string) ([]Access, error) {
	if away := h.Away(repo); away != nil {
		logins, err := away.Writers(ctx)
		var out []Access
		for _, login := range logins {
			out = append(out, Access{ID: "@" + strings.ToLower(login), Login: login})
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

func accessOf(people []github.Person) []Access {
	var out []Access
	for _, p := range people {
		out = append(out, Access{ID: strconv.FormatInt(p.ID, 10), Login: p.Login, Admin: p.Admin})
	}
	return out
}
