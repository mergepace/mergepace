package workspaces

// Roles at an organization and who may do what through it
// (docs/design/orgs/README.md, "Levels and values" and "Roles", build
// step 3). The code host's part is read through HostRoles, which each
// caller backs with the code host adapters (codehost.Host.Role for a
// repository, the host's owner role for a code account): nothing here
// names a host.
//
// What these decide:
//   - Role: a person's role at an organization from its maker, the owners
//     of its linked code accounts and their repository access (grants are
//     added by the access check, internal/access);
//   - MayLoosen: whether a change at an organization or a project that
//     the access design gives to "same as looser" may be saved: admin
//     from its host on every repository it applies to, read fresh, or the
//     organization's Owner when it has no repository yet;
//   - MayLink and MayUnlink: linking needs the code account's owner and
//     the organization's Admin; unlinking either, but never a role given
//     in Mergepace alone;
//   - MayMove: moving a code account needs Admin on both workspaces, and its
//     owner when it makes anything looser;
//   - Holds: a project holds only repositories of its organization's
//     linked code accounts.
//
// Each fails closed: an answer the host can't give is no.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/codehost"
)

// MaxLoosenRepos is the most repositories MayLoosen reads the person's
// role in for one save. A level with more, where the person owns none of
// their code accounts, is refused (they can't all be checked fresh).
const MaxLoosenRepos = 200

// maxNamed is the most repositories a refusal names.
const maxNamed = 5

// Repo is a repository an organization's level applies to: its code
// account, its stable ID there and its path (for display).
type Repo struct {
	Account Account
	ID      string
	Path    string
}

// HostRoles is what the code hosts say about a person (by
// Person.Login on each host, as the caller maps it), read fresh when
// fresh is true. Anything a host can't answer is an error or
// codehost.RoleNone, never a guess.
type HostRoles interface {
	// AccountRole is the person's role on the code account a:
	// codehost.RoleOwner for its owners (the owners of a host's
	// organization or top-level group, or a personal account itself).
	AccountRole(ctx context.Context, a Account, who Person, fresh bool) (codehost.Role, error)
	// RepoRole is the person's role in the repository r.
	RepoRole(ctx context.Context, r Repo, who Person, fresh bool) (codehost.Role, error)
}

// Facts are what Role is worked out from, read by the caller.
type Facts struct {
	// Maker: the person made the organization.
	Maker bool
	// OwnsLinked: the person owns at least one of its linked code
	// accounts on their host.
	OwnsLinked bool
	// Best is the person's best role in any of its repositories
	// (codehost.RoleNone when none, or none could be read).
	Best codehost.Role
}

// RoleFrom is the organization role Facts give: its maker and the owners
// of its linked code accounts are Owner; write on one of its
// repositories is Member and read is Viewer (admin of a repository is
// Member at the organization: it makes no one Admin of the others).
// Grants are added by the access check.
func RoleFrom(f Facts) access.Role {
	switch {
	case f.Maker || f.OwnsLinked:
		return access.Owner
	case f.Best == codehost.RoleOwner, f.Best == codehost.RoleAdmin, f.Best == codehost.RoleMember:
		return access.Member
	case f.Best == codehost.RoleViewer:
		return access.Viewer
	}
	return access.None
}

// IsMaker says whether who made o: by their account ID, never a login
// (a login can be renamed and taken by someone else). An organization
// Mergepace made itself (the move of today's data) has no maker.
func IsMaker(o Workspace, who Person) bool {
	return o.MadeBy.ID != "" && who.ID != "" && o.MadeBy.ID == who.ID
}

// Role is who's role at the organization o, whose linked code accounts
// are accounts and repositories repos (those the caller knows; for
// Member and Viewer): RoleFrom the facts read through h. A code account
// or repository whose role can't be read counts for nothing.
func Role(ctx context.Context, o Workspace, accounts []Account, repos []Repo, who Person, h HostRoles, fresh bool) access.Role {
	f := Facts{Maker: IsMaker(o, who)}
	if f.Maker {
		return RoleFrom(f)
	}
	if h == nil {
		return access.None
	}
	for _, a := range accounts {
		if r, err := h.AccountRole(ctx, a, who, fresh); err == nil && r == codehost.RoleOwner {
			f.OwnsLinked = true
			return RoleFrom(f)
		}
	}
	for _, r := range repos {
		got, err := h.RepoRole(ctx, r, who, fresh)
		if err != nil {
			continue
		}
		if rank(got) > rank(f.Best) {
			f.Best = got
		}
		if rank(f.Best) >= rank(codehost.RoleMember) {
			break // repositories give at most Member
		}
	}
	return RoleFrom(f)
}

// rank orders code host roles from none; anything unknown is none.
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

// NotAdminError is MayLoosen's refusal: the repositories (paths) where
// the person isn't admin on the code host, or that couldn't be read, and
// how many there are in all.
type NotAdminError struct {
	Repos []string // at most maxNamed, in the order given
	Total int
}

func (e *NotAdminError) Error() string {
	names := strings.Join(e.Repos, ", ")
	if more := e.Total - len(e.Repos); more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return "This change can make rules looser, so it needs admin on every repository it applies to, and you aren't admin of " +
		names + " on its code host. Ask someone who is admin of each to make it."
}

// ErrTooManyRepos is MayLoosen's refusal of a level with more than
// MaxLoosenRepos repositories to read the person's role in.
var ErrTooManyRepos = fmt.Errorf("This change can make rules looser, and it applies to more than %d repositories whose accounts you don't own, so Mergepace can't check that you're admin on each. Ask an owner of those accounts.", MaxLoosenRepos)

// ErrEmptyNeedsOwner is MayLoosen's refusal at an organization with no
// repository, for someone who isn't its Owner.
var ErrEmptyNeedsOwner = errors.New("Only an owner of this workspace can make this change while it has no repository.")

// MayLoosen says whether who may save a change that may make rules
// looser ("same as looser" in the access design) at a level that applies
// to repos: nil when they are admin from its host on every one of them,
// read fresh (owning a repository's code account counts as admin there,
// with one read per code account). With no repository (an organization
// with none yet), only its Owner (role) may: nothing is served there.
// Otherwise a *NotAdminError naming the repositories, or
// ErrTooManyRepos; a read that fails counts as not admin.
func MayLoosen(ctx context.Context, repos []Repo, role access.Role, who Person, h HostRoles) error {
	if len(repos) == 0 {
		if role >= access.Owner {
			return nil
		}
		return ErrEmptyNeedsOwner
	}
	if h == nil {
		return notAdmin(repos)
	}
	owns := map[Account]bool{}
	var missing []Repo
	for _, r := range repos {
		key := Account{Host: r.Account.Host, OwnerID: r.Account.OwnerID}
		yes, asked := owns[key]
		if !asked {
			got, err := h.AccountRole(ctx, r.Account, who, true)
			yes = err == nil && got == codehost.RoleOwner
			owns[key] = yes
		}
		if !yes {
			missing = append(missing, r)
		}
	}
	if len(missing) > MaxLoosenRepos {
		return ErrTooManyRepos
	}
	var no []Repo
	for _, r := range missing {
		got, err := h.RepoRole(ctx, r, who, true)
		if err != nil || rank(got) < rank(codehost.RoleAdmin) {
			no = append(no, r)
		}
	}
	if len(no) > 0 {
		return notAdmin(no)
	}
	return nil
}

func notAdmin(repos []Repo) *NotAdminError {
	e := &NotAdminError{Total: len(repos)}
	for _, r := range repos {
		if len(e.Repos) == maxNamed {
			break
		}
		e.Repos = append(e.Repos, r.Path)
	}
	return e
}

// NeedsAccountOwnerError is MayLink's refusal of someone who isn't an
// owner of the code account on its host. Name is how the caller names
// the code account (the host's noun and its login).
type NeedsAccountOwnerError struct{ Name string }

func (e *NeedsAccountOwnerError) Error() string {
	return "Only an owner of " + e.Name + " can connect it. Ask an owner of " + e.Name + " to connect it."
}

// ErrLinkNeedsAdmin is MayLink's refusal of someone who isn't Admin of
// the organization.
var ErrLinkNeedsAdmin = errors.New("Only an admin of this workspace can connect an account to it. Ask one of its admins or owners.")

// ErrUnlinkNeedsRole is MayUnlink's refusal of someone who is neither an
// owner of the code account nor runs the workspace by more than a role given
// to them.
var ErrUnlinkNeedsRole = errors.New("Disconnecting it makes rules looser, so a role given in Mergepace isn't enough. Ask an owner of the account on its code host to disconnect it.")

// MayLink says whether who may link the code account a (named name on
// screen) to an organization where their role is role: they must be
// owner of a on its host, read fresh, and Admin of the organization; a
// read that fails is no.
func MayLink(ctx context.Context, a Account, name string, role access.Role, who Person, h HostRoles) error {
	if err := a.check(); err != nil {
		return err
	}
	if !ownsAccount(ctx, a, who, h) {
		return &NeedsAccountOwnerError{Name: name}
	}
	if role < access.Admin {
		return ErrLinkNeedsAdmin
	}
	return nil
}

// MayUnlink says whether who may unlink the code account a from an
// organization: an owner of a on its host (read fresh), or an Admin of the
// organization by own, their role there without the ones given in Mergepace.
// Unlinking makes a's repositories looser, which a given role never may.
func MayUnlink(ctx context.Context, a Account, own access.Role, who Person, h HostRoles) error {
	if err := a.check(); err != nil {
		return err
	}
	if own >= access.Admin || ownsAccount(ctx, a, who, h) {
		return nil
	}
	return ErrUnlinkNeedsRole
}

// The refusals of a move of a code account to another workspace (#1199).
var (
	ErrMoveNeedsAdmin = errors.New("Only an admin of both workspaces can move an account from one to the other. Ask an admin of each.")
	// ErrMoveLooserNeedsOwner: a move that loosens a rule is as any other
	// change that does: a role given in Mergepace isn't enough.
	ErrMoveLooserNeedsOwner = errors.New("Moving it makes rules looser, so it needs an owner of the account on its code host. Ask one of them to move it.")
)

// MayMove says whether who may move the code account a between two
// workspaces where their roles are from and to, both read fresh: an Admin of
// both and, when the move makes anything looser, an owner of a on its host
// too (read fresh; a read that fails is no).
func MayMove(ctx context.Context, a Account, from, to access.Role, looser bool, who Person, h HostRoles) error {
	if err := a.check(); err != nil {
		return err
	}
	if from < access.Admin || to < access.Admin {
		return ErrMoveNeedsAdmin
	}
	if looser && !ownsAccount(ctx, a, who, h) {
		return ErrMoveLooserNeedsOwner
	}
	return nil
}

func ownsAccount(ctx context.Context, a Account, who Person, h HostRoles) bool {
	if h == nil {
		return false
	}
	got, err := h.AccountRole(ctx, a, who, true)
	return err == nil && got == codehost.RoleOwner
}

// LinkedElsewhereText is the refusal of linking a code account another
// organization holds: it names that organization only to the code
// account's owners (owner), and to anyone else says only that it is
// linked elsewhere.
func LinkedElsewhereText(other string, owner bool) string {
	if owner && other != "" {
		return "This account is in workspace " + other + ". An admin of both can move it here from that workspace's settings."
	}
	return ErrLinkedElsewhere.Error()
}

// ErrNotInWorkspace is Holds' refusal: the repository's code account isn't
// linked to the project's organization.
var ErrNotInWorkspace = errors.New("This repository's account isn't connected to the project's workspace, so the project can't hold it. Connect the account to the workspace first.")

// Holds says whether a project of the organization orgID may hold a
// repository of the code account a: only when a is linked to that
// organization. A code account linked to none, or to another, is
// ErrNotInWorkspace; a read that fails is its error (no either way).
func (s Service) Holds(ctx context.Context, orgID string, a Account) error {
	if err := a.check(); err != nil {
		return err
	}
	if orgID == "" {
		return ErrNotInWorkspace
	}
	o, ok, err := s.Store.WorkspaceOfAccount(ctx, a.Host, a.OwnerID)
	switch {
	case err != nil:
		return err
	case !ok || !strings.EqualFold(o.ID, orgID):
		return ErrNotInWorkspace
	}
	return nil
}
