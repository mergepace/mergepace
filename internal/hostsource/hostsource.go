// Package hostsource reads the repositories of connected groups from their own
// code hosts, with their group's connection, in the shape the router reads the
// main host's (route.Source). It knows no host by name: each comes as its
// adapter (docs/design/hosts).
package hostsource

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/listcache"
)

const (
	keptFor  = 30 * time.Second // how long which connection a repository has is reused
	keptMost = 2000             // repositories remembered (bounded memory)
)

var (
	// ErrNotConnected is a repository no group's connection has.
	ErrNotConnected = errors.New("No connected group has this repository. Connect its group, or pick the repository there.")
	// ErrAccessLost is a group whose connection the host no longer takes.
	ErrAccessLost = errors.New("Mergepace lost its access to this repository's group. Connect the group again.")
	errNoDatabase = errors.New("The database isn't connected, so Mergepace can't read this repository just now.")
	errNotListed  = errors.New("This server doesn't list that code host any more. Whoever runs it can add it back.")
	errNoGroup    = errors.New("hostsource: a call was made for no group")
)

// Reader is what a host's adapter reads: any codehost.Host with its files and
// its history.
type Reader interface {
	codehost.Host
	codehost.Windowed
	codehost.TreeReader
	codehost.FileReader
	codehost.AccountRoles
	codehost.MemberRepos
	codehost.ChangeReader
	codehost.CheckReporter
}

// Found is a connected repository: its stable ID on its host, and the group
// whose connection it is read with.
type Found struct {
	RepoID, GroupID string
	OwnerID         string // the group its organization is linked to (hostconnect.Connection)
}

// Store is where the connections are kept (store.DB).
type Store interface {
	// ConnectedRepo finds the repository at path on host; ok is false when no
	// group's connection has it.
	ConnectedRepo(ctx context.Context, host, path string) (f Found, ok bool, err error)
	// LinkedAccounts are the stable IDs on host of the sign-ins linked to the
	// account of the person who is user on the main host; none when they
	// linked none.
	LinkedAccounts(ctx context.Context, user int64, host string) ([]string, error)
	// LinkedUsers are the main host's user IDs of the people who linked one of
	// these accounts on host.
	LinkedUsers(ctx context.Context, host string, accounts []string) ([]int64, error)
	// ConnectedPaths are the paths of those of the repositories with these IDs
	// on host that a group's connection has.
	ConnectedPaths(ctx context.Context, host string, ids []string) ([]string, error)
}

// Tokens gives a group's access token (hosttoken.Keeper).
type Tokens interface {
	Token(ctx context.Context, group, host string) (string, error)
}

// Sources reads connected repositories. Fill it once, at start.
type Sources struct {
	// Store is the database connected now, nil for none.
	Store  func() Store
	Tokens Tokens
	// Hosts are the listed hosts' adapters by config ID, each made with this
	// Sources' Token.
	Hosts map[string]Reader
	Now   func() time.Time // nil: time.Now

	// People gives a person's own access token by their web session's hash
	// (another hosttoken.Keeper); nil: nobody can open a repository here.
	People Tokens

	kept *listcache.LRU[string, keptRepo]
	seen *listcache.LRU[string, seenBy] // see person.go
	mine *listcache.LRU[string, theirs] // by session; see mine.go

	born      *listcache.LRU[string, born] // by repository; see history.go
	bornReads sync.Map                     // the repositories it is being read for now
}

type keptRepo struct {
	Found
	at time.Time
}

// New is a Sources with no host yet.
func New(store func() Store, tokens Tokens) *Sources {
	return &Sources{Store: store, Tokens: tokens, Hosts: map[string]Reader{},
		kept: listcache.NewLRU[string, keptRepo](keptMost, keptMost, nil),
		seen: listcache.NewLRU[string, seenBy](seenMost, seenEach, sessionOf),
		mine: listcache.NewLRU[string, theirs](mineMost, mineMost, nil),
		born: listcache.NewLRU[string, born](keptMost, keptMost, nil)}
}

func (s *Sources) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type groupKey struct{}

// Token is the token function of host's adapter: the token of the group whose
// repository the call is for, or the person's own when it asks what they can
// open (CanSee). A call for neither gets none, so one group's repository is
// never read with another's connection.
func (s *Sources) Token(host string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		if session, ok := ctx.Value(personKey{}).(string); ok {
			return s.People.Token(ctx, session, host)
		}
		group, _ := ctx.Value(groupKey{}).(string)
		if group == "" {
			return "", errNoGroup
		}
		return s.Tokens.Token(ctx, group, host)
	}
}

// Of is the reader of the repository named repo ("forge.example:acme/web",
// hostconnect.RepoName); nil for one on the main host. A repository on a host
// this server doesn't list still has one, which answers every read with an
// error: it must never be read from the main host.
func (s *Sources) Of(repo string) *Repo {
	owner, _, _ := strings.Cut(repo, "/")
	if !strings.Contains(owner, ":") {
		return nil
	}
	host, path, _ := hostconnect.SplitRepo(repo) // "" when it is no such name: never listed
	return &Repo{s: s, host: host, path: path}
}

// find is which connection has the repository, as read in the last keptFor.
func (s *Sources) find(ctx context.Context, host, path string) (Found, error) {
	now := s.now
	key := host + ":" + strings.ToLower(path)
	if k, ok := s.kept.Get(key); ok && now().Sub(k.at) < keptFor {
		return k.Found, nil
	}
	store := s.Store()
	if store == nil {
		return Found{}, errNoDatabase
	}
	f, ok, err := store.ConnectedRepo(ctx, host, path)
	switch {
	case err != nil:
		return Found{}, err
	case !ok:
		s.kept.Delete(key)
		return Found{}, ErrNotConnected
	}
	s.kept.Put(key, keptRepo{f, now()})
	return f, nil
}

// Repo reads one connected repository. Its methods take an owner and a name
// because route.Source's do; it always reads the repository it is for.
type Repo struct {
	s          *Sources
	host, path string
}

// Info is what the repository's host calls itself and its things; false for one
// this server doesn't list.
func (r *Repo) Info() (codehost.Info, bool) {
	h, ok := r.s.Hosts[r.host]
	if !ok {
		return codehost.Info{}, false
	}
	return h.Info(), true
}

// ChangeLink is change n's page on the repository's own host; false when the
// host isn't listed or has no such page.
func (r *Repo) ChangeLink(n int) (string, bool) {
	if l, ok := r.s.Hosts[r.host].(codehost.ChangeLinker); ok {
		return l.ChangeLink(r.path, n)
	}
	return "", false
}

// IssueLink is issue n's page on the repository's own host; false when the host
// isn't listed or has no such page.
func (r *Repo) IssueLink(n int) (string, bool) {
	if l, ok := r.s.Hosts[r.host].(codehost.ChangeLinker); ok {
		return l.IssueLink(r.path, n)
	}
	return "", false
}

// open is what a read needs: the adapter, the repository, and ctx with its
// group. The group's access is checked first: an adapter says only that there
// is no token, not why.
func (r *Repo) open(ctx context.Context) (context.Context, Reader, string, error) {
	h, ok := r.s.Hosts[r.host]
	if !ok {
		return ctx, nil, "", errNotListed
	}
	f, err := r.s.find(ctx, r.host, r.path)
	if err != nil {
		return ctx, nil, "", err
	}
	if _, err := r.s.Tokens.Token(ctx, f.GroupID, r.host); err != nil {
		if errors.Is(err, oauthclient.ErrSignInAgain) {
			err = ErrAccessLost
		}
		return ctx, nil, "", err
	}
	return context.WithValue(ctx, groupKey{}, f.GroupID), h, f.RepoID, nil
}

// split is the path as the owner and the name codehost.TreeReader takes.
func (r *Repo) split() (owner, name string) {
	i := strings.LastIndex(r.path, "/")
	return r.path[:i], r.path[i+1:]
}

// DefaultBranch is the repository's default branch. The files are read by
// path, so it also checks that the path is still this repository's: after a
// move, another one can have it.
func (r *Repo) DefaultBranch(ctx context.Context, _, _ string) (string, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return "", err
	}
	got, err := h.Repo(ctx, r.path)
	if err != nil {
		return "", err
	}
	if got.ID != id {
		return "", codehost.ErrNotFound
	}
	return got.DefaultBranch, nil
}

// OpenChanges lists the open changes.
func (r *Repo) OpenChanges(ctx context.Context, _, _ string) ([]codehost.Change, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	return h.OpenChanges(ctx, id)
}

// PullFiles lists the paths a change touches: every path ("**") for one with
// too many to list, so nothing is handed out beside it.
func (r *Repo) PullFiles(ctx context.Context, _, _ string, number int) ([]string, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	files, err := h.ChangeFiles(ctx, id, number)
	if err == nil && files.TooMany {
		return []string{"**"}, nil
	}
	return files.Paths, err
}

// ChangesActiveSince lists the changes open at some point since then.
func (r *Repo) ChangesActiveSince(ctx context.Context, _, _ string, since time.Time) ([]codehost.Change, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	// A minute more, for a host whose clock is ahead.
	return h.ChangesBetween(ctx, id, since, r.s.now().Add(time.Minute))
}

// CIRuns lists the newest runs on branch.
func (r *Repo) CIRuns(ctx context.Context, _, _, branch string, n int) ([]codehost.Run, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	return h.BranchRuns(ctx, id, branch, n)
}

// QueuedRuns counts the runs waiting to start.
func (r *Repo) QueuedRuns(ctx context.Context, _, _ string) (int, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return 0, err
	}
	return h.QueuedRuns(ctx, id)
}

// MergedPullForCommit is the change whose merge made sha, 0 when none did.
func (r *Repo) MergedPullForCommit(ctx context.Context, _, _, sha string) (int, error) {
	ctx, h, id, err := r.open(ctx)
	if err != nil {
		return 0, err
	}
	c, err := h.ChangeForCommit(ctx, id, sha)
	if errors.Is(err, codehost.ErrNotFound) {
		return 0, nil
	}
	if err != nil || c.State != codehost.ChangeMerged || !strings.EqualFold(c.MergeSHA, sha) {
		return 0, err
	}
	return c.Number, nil
}

// BranchHead is the commit at the tip of branch.
func (r *Repo) BranchHead(ctx context.Context, _, _, branch string) (string, error) {
	ctx, h, _, err := r.open(ctx)
	if err != nil {
		return "", err
	}
	owner, name := r.split()
	return h.BranchHead(ctx, owner, name, branch)
}

// TreePaths lists every path at commit.
func (r *Repo) TreePaths(ctx context.Context, _, _, commit string) ([]string, bool, error) {
	ctx, h, _, err := r.open(ctx)
	if err != nil {
		return nil, false, err
	}
	owner, name := r.split()
	return h.TreePaths(ctx, owner, name, commit)
}

// ReadFile reads path at ref; found is false when there is no such file.
func (r *Repo) ReadFile(ctx context.Context, _, _, ref, path string) ([]byte, bool, error) {
	ctx, h, _, err := r.open(ctx)
	if err != nil {
		return nil, false, err
	}
	owner, name := r.split()
	return h.ReadFile(ctx, owner, name, ref, path)
}
