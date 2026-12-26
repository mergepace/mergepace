// Package hostpeople lists who has access to a workspace's repositories from
// their code hosts, for People (#1432): the owners of its connected accounts
// and everyone who can write to one of its repositories, each with where that
// comes from. They are never invited and never changed from Mergepace, and the
// list decides nothing: every check still asks the code host itself.
//
// The list is saved, so People draws it at once with its age. It is read again
// behind the page when the code host said that someone's access changed (Store
// marks it), or after MaxAge, and by one server copy at a time.
package hostpeople

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxAge is how old a list that nothing said has changed may be before a
	// visit reads it again: a missed event, or a host that sends none.
	MaxAge = 24 * time.Hour
	// ClaimFor is how long one copy has to read a list before another may:
	// many events in a short time make one read.
	ClaimFor = 5 * time.Minute
	// MaxRepos is the most repositories one read asks about, and MaxPeople the
	// most people a list keeps.
	MaxRepos  = 200
	MaxPeople = 1000
	// readsAtOnce is how many repositories are asked about at the same time.
	readsAtOnce = 4
)

// Account is a connected code account: its host, its stable ID there, and its
// login, which starts its repositories' names.
type Account struct{ Host, OwnerID, Login string }

// Access is one person who can write to a repository, or owns an account.
type Access struct {
	ID    string // their stable ID on the host
	Login string
	Admin bool // of the repository
}

// Person is one person of the list.
type Person struct {
	Host  string `json:"host"`
	ID    string `json:"id"`
	Login string `json:"login"`
	// Owns are the connected accounts they own, by login.
	Owns []string `json:"owns,omitempty"`
	// Writes is how many of the workspace's repositories they can write to,
	// and Admins how many of those they administer.
	Writes int `json:"writes,omitempty"`
	Admins int `json:"admins,omitempty"`
}

// Line says where the person's access comes from, on the host titled title:
// "owner of acme on Forge", "can write to 3 repositories on Forge, admin of 1".
func (p Person) Line(title string) string {
	if len(p.Owns) > 0 {
		return "owner of " + strings.Join(p.Owns, " and ") + " on " + title
	}
	repos := func(n int) string {
		if n == 1 {
			return "1 repository"
		}
		return strconv.Itoa(n) + " repositories"
	}
	if p.Admins == p.Writes {
		return "admin of " + repos(p.Admins) + " on " + title
	}
	line := "can write to " + repos(p.Writes) + " on " + title
	if p.Admins > 0 {
		line += ", admin of " + strconv.Itoa(p.Admins)
	}
	return line
}

// List is a workspace's saved list.
type List struct {
	People []Person `json:"people"`
	// Unread are the connected accounts whose owners the host doesn't tell
	// Mergepace, by login: People then says "The owners of acme".
	Unread []string `json:"unread,omitempty"`
	// Accounts are the connected accounts it was read from (accountsOf): one
	// read from others isn't shown.
	Accounts []string `json:"accounts"`
	// Repos is how many repositories were asked about, of Of.
	Repos int `json:"repos"`
	Of    int `json:"of"`
	// Read is when; zero: never.
	Read time.Time `json:"-"`
	// Stale: a host said something changed since.
	Stale bool `json:"-"`
}

// Store keeps the lists (store.DB).
type Store interface {
	HostPeople(ctx context.Context, workspace string) (List, error)
	// ClaimHostPeople takes the read of the workspace's list for this copy
	// until until; false while another has it.
	ClaimHostPeople(ctx context.Context, workspace string, now, until time.Time) (bool, error)
	SaveHostPeople(ctx context.Context, workspace string, l List, started time.Time) error
}

// ErrOwnersUnread is Host.Owners' answer when the host won't say who owns the
// account.
var ErrOwnersUnread = errors.New("the code host doesn't say who owns the account")

// Host reads who has access to an account's repositories.
type Host interface {
	// Repos are the account's repositories Mergepace is connected to, by name.
	Repos(ctx context.Context, a Account) ([]string, error)
	// Owners are the people who own the account, asked through repo, one of
	// its repositories.
	Owners(ctx context.Context, a Account, repo string) ([]Access, error)
	// Writers are the people who can write to repo.
	Writers(ctx context.Context, repo string) ([]Access, error)
}

// Read reads a workspace's list from its hosts. A repository or an account
// that can't be read fails the whole read, so a person is never missing from
// a list without a word; the saved list then stays.
func Read(ctx context.Context, h Host, accounts []Account) (List, error) {
	l := List{Accounts: accountsOf(accounts)}
	byKey := map[string]*Person{}
	person := func(host string, a Access) *Person {
		key := host + ":" + a.ID
		p := byKey[key]
		if p == nil {
			p = &Person{Host: host, ID: a.ID, Login: a.Login}
			byKey[key] = p
		}
		return p
	}
	type job struct{ host, repo string }
	var jobs []job
	for _, a := range accounts {
		repos, err := h.Repos(ctx, a)
		if err != nil {
			return List{}, err
		}
		l.Of += len(repos)
		via := ""
		if len(repos) > 0 {
			via = repos[0]
		}
		owners, err := h.Owners(ctx, a, via)
		switch {
		case errors.Is(err, ErrOwnersUnread):
			l.Unread = append(l.Unread, a.Login)
		case err != nil:
			return List{}, err
		}
		for _, o := range owners {
			p := person(a.Host, o)
			p.Owns = append(p.Owns, a.Login)
		}
		for _, repo := range repos {
			if len(jobs) < MaxRepos {
				jobs = append(jobs, job{a.Host, repo})
			}
		}
	}
	l.Repos = len(jobs)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var failed error
	next := make(chan job)
	var wg sync.WaitGroup
	for range min(readsAtOnce, len(jobs)) {
		wg.Go(func() {
			for j := range next {
				writers, err := h.Writers(ctx, j.repo)
				mu.Lock()
				if err != nil {
					failed = cmp.Or(failed, err)
					cancel()
				}
				for _, w := range writers {
					p := person(j.host, w)
					p.Writes++
					if w.Admin {
						p.Admins++
					}
				}
				mu.Unlock()
			}
		})
	}
send:
	for _, j := range jobs {
		select {
		case next <- j:
		case <-ctx.Done():
			break send
		}
	}
	close(next)
	wg.Wait()
	if failed != nil {
		return List{}, failed
	}
	if err := ctx.Err(); err != nil {
		return List{}, err
	}
	for _, p := range byKey {
		l.People = append(l.People, *p)
	}
	slices.SortFunc(l.People, compare)
	l.People = l.People[:min(len(l.People), MaxPeople)]
	return l, nil
}

// accountsOf names the accounts, in order.
func accountsOf(accounts []Account) []string {
	var out []string
	for _, a := range accounts {
		out = append(out, a.Host+":"+a.OwnerID)
	}
	slices.Sort(out)
	return out
}

// compare orders owners first, then admins, then by login.
func compare(a, b Person) int {
	rank := func(p Person) int {
		switch {
		case len(p.Owns) > 0:
			return 0
		case p.Admins > 0:
			return 1
		}
		return 2
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login)),
		cmp.Compare(a.Host, b.Host), cmp.Compare(a.ID, b.ID))
}

// Lister gives People its list.
type Lister struct {
	Store Store
	Host  Host
	Now   func() time.Time
	// Behind runs f after the page is answered.
	Behind func(f func())
	// Failed hears of a read that failed.
	Failed func(error)
}

// Of is the workspace's saved list, and whether it is being read again: when it
// was never read, was read from no repository, was marked, or is older than
// MaxAge, a read starts behind the page. It never waits for a code host.
func (l Lister) Of(ctx context.Context, workspace string, accounts []Account) (list List, reading bool, err error) {
	list, err = l.Store.HostPeople(ctx, workspace)
	if err != nil {
		return List{}, false, err
	}
	now := l.Now()
	if !slices.Equal(list.Accounts, accountsOf(accounts)) {
		list = List{}
	}
	if !list.Read.IsZero() && list.Of > 0 && !list.Stale && now.Sub(list.Read) < MaxAge {
		return list, false, nil
	}
	mine, err := l.Store.ClaimHostPeople(ctx, workspace, now, now.Add(ClaimFor))
	if err != nil {
		return list, false, err
	}
	if mine {
		l.Behind(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ClaimFor)
			defer cancel()
			got, err := Read(ctx, l.Host, accounts)
			if err == nil {
				err = l.Store.SaveHostPeople(ctx, workspace, got, now)
			}
			if err != nil {
				l.Failed(err)
			}
		})
	}
	return list, true, nil
}
