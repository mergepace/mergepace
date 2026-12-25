// Package hostconnect is the connection of a code host's group
// (docs/design/hosts, "Connecting a host"), for a host that has no app to
// install: a second authorization a person gives, wider than their sign-in,
// which Mergepace acts with there; and the repositories they picked. Nobody's
// role is ever read with it: that is what their own sign-in is for
// (internal/hosttoken).
package hostconnect

import (
	"crypto/rand"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// MaxRepos is the most repositories one connection holds: as many as a
// group's list shows.
const MaxRepos = 3000

var (
	// ErrNotLinked: the group's top-level owner is linked to no
	// organization here, or not any more.
	ErrNotLinked = errors.New("This group isn't linked to an organization here. Link it first, then connect it.")
	// ErrRepoTaken: one of the repositories is in another connection.
	ErrRepoTaken = errors.New("Another connected group already has one of these repositories. Take it out there first, or leave it out here.")
	// ErrRepos: no repository, too many, or one with no ID or path.
	ErrRepos = errors.New("Pick between 1 and 3000 repositories.")
)

// Repo is a repository picked, by its stable ID on the host.
type Repo struct{ ID, Path string }

// Missing is a repository whose webhook isn't in place: Why it couldn't be
// added, "" while it hasn't been tried.
type Missing struct{ Path, Why string }

// Connection is one group's connection. It never holds its secrets.
type Connection struct {
	// Host is the host's config ID, and GroupID the group's stable ID there.
	Host, GroupID string
	// GroupPath is the group as people read it.
	GroupPath string
	// OwnerID is the ID of the top-level owner the group is in: the code
	// account linked to an organization.
	OwnerID string
	// Account is the Mergepace account that connected it, and Login that
	// person on the host: Mergepace acts there as them.
	Account int64
	Login   string
	Repos   []Repo
	Made    time.Time
	// Ended is when the host refused the connection; zero while it works.
	// It has to be connected again.
	Ended time.Time
}

// Top is the path of the top-level group it is in, its owner's.
func (c Connection) Top() string {
	top, _, _ := strings.Cut(c.GroupPath, "/")
	return top
}

// ID is the connection's ID, also of its token pair (hosttoken.ID).
func (c Connection) ID() string { return hosttoken.ID(c.GroupID, c.Host) }

// Check says whether c can be saved.
func (c Connection) Check() error {
	if c.Host == "" || c.GroupID == "" || c.GroupPath == "" || c.OwnerID == "" || c.Account == 0 || c.Login == "" || c.Made.IsZero() {
		return errors.New("hostconnect: a connection needs its host, group, owner, account, login and time")
	}
	if len(c.Repos) == 0 || len(c.Repos) > MaxRepos {
		return ErrRepos
	}
	seen := map[string]bool{}
	for _, r := range c.Repos {
		if r.ID == "" || r.Path == "" || seen[r.ID] {
			return ErrRepos
		}
		seen[r.ID] = true
	}
	return nil
}

// maxName is the longest repository name taken.
const maxName = 1000

// PersonID is how the person with this stable ID on host is recorded where
// the main host's account IDs are too (workspaces.Person.ID): with the host in
// front, so that they are never taken for the main host's account with the
// same number, which owns what it made.
func PersonID(host, id string) string { return host + ":" + id }

// OwnerName is the name that the owner at path on host goes by wherever an
// owner or a repository is kept by name with no host (host_owners.owner_login,
// org_keys, org_repos and every "owner/name"): "forge.example:acme". Those
// names are the main host's; it gives none with a colon, so an owner called
// the same on another host is never taken for its owner.
func OwnerName(host, path string) string { return host + ":" + path }

// RepoName is the "owner/name" that the repository at path on host goes by
// (see OwnerName): "forge.example:acme/web". It always has one slash: a group
// inside the owner is told from what follows it by a colon, which no path on a
// host has, so "acme/apps/web" is "forge.example:acme/apps:web".
func RepoName(host, path string) string {
	owner, rest, _ := strings.Cut(path, "/")
	return OwnerName(host, owner) + "/" + strings.ReplaceAll(rest, "/", ":")
}

// SplitRepo is the host and the path that name was made from (RepoName); ok is
// false for a repository on the main host, and for a name RepoName never makes.
func SplitRepo(name string) (host, path string, ok bool) {
	owner, rest, _ := strings.Cut(name, "/")
	host, top, there := strings.Cut(owner, ":")
	path = top + "/" + strings.ReplaceAll(rest, ":", "/")
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return "", "", false
		}
	}
	if !there || host == "" || strings.Contains(top, ":") || strings.Contains(rest, "/") {
		return "", "", false
	}
	return host, path, true
}

// namePart is each part of a name: hosts, groups and projects have no other
// characters.
var namePart = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)

// ValidRepo reports whether name is one that RepoName makes. It says nothing
// about whether there is such a repository or who may open it.
func ValidRepo(name string) bool {
	host, path, ok := SplitRepo(name)
	if !ok || len(name) > maxName {
		return false
	}
	for _, part := range append(strings.Split(path, "/"), host) {
		if !namePart.MatchString(part) {
			return false
		}
	}
	return true
}

// NewHookKey is a new connection's key, which its webhooks' secrets are made
// from. Seal it for HookKeySealID; never log or show it.
func NewHookKey() string { return rand.Text() + rand.Text() }

// HookKeySealID is what the hook key of the connection named id is sealed
// for (secret.Sealer.Seal's id).
func HookKeySealID(id string) string { return "host-hook:" + id }

// HookSecret is the secret of the webhook on the repository with ID repoID,
// from its connection's key: another for each repository, so one that leaks
// is good for that repository only: the key's signature (sign.Sign) of the
// repository, in hex. nil without a key or a repository.
func HookSecret(key, repoID string) []byte {
	if key == "" || repoID == "" {
		return nil
	}
	return []byte(strings.TrimPrefix(sign.Sign([]byte(key), hookPayload(repoID)), sign.Prefix))
}

// hookPayload is what a repository's webhook secret signs.
func hookPayload(repoID string) []byte { return []byte("mergepace webhook\x00" + repoID) }
