// Package workspaces is Mergepace's own workspaces, called organizations
// before (docs/design/workspace/README.md, "The model"; first designed as
// organizations in docs/design/orgs/README.md): a workspace has a stable ID,
// a name and a slug for its address, and holds the code accounts connected
// to it (a code host's organization, group or personal account, each in at
// most one workspace), its projects and its settings.
//
// The package holds the rules (names, slugs, what may be connected) and
// Service: make, rename, link, unlink, delete, and the workspace of a
// repository, on a Store (store.DB). It names no code host: a code account
// is its host's configuration ID and the owner's stable ID there.
//
// Who may do each is the caller's to check (workspace roles and the code
// host's owners); the Service only keeps the rules that hold whoever asks.
package workspaces

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxName is the longest name, in characters.
	MaxName = 60
	// MaxSlug is the longest slug, in characters.
	MaxSlug = 60
	// MaxAccounts is the most code accounts one organization lists
	// (Service.Accounts) and can have linked.
	MaxAccounts = 1000
	// OldSlugKeep is how long a renamed organization's old slug redirects
	// to it, and can't be taken by another organization.
	OldSlugKeep = 90 * 24 * time.Hour
	// UnlinkedKeep is how long a code account unlinked from an
	// organization stays listed on its page (docs/design/orgs, "On a
	// shared server").
	UnlinkedKeep = 30 * 24 * time.Hour
)

// Workspace is a workspace: Mergepace's own organization, made in
// Mergepace (not a code host's).
type Workspace struct {
	ID     string // UUIDv7, made by Mergepace
	Name   string // "FABRIKAM"
	Slug   string // "fabrikam": its address, /w/{slug}
	MadeBy Person
	MadeAt time.Time
}

// Account is a code account: a code host's owner (organization, group or
// user), by the host's configuration ID and the owner's stable ID there.
// Login is for display only.
type Account struct {
	Host    string
	OwnerID string
	Login   string
}

// Unlinked is a code account unlinked from an organization, as its page
// lists it for UnlinkedKeep: when, and the audit entry's words (the code
// account in its host's nouns, then "was unlinked on 30 Nov 2026: the app
// was removed."). ByCodeHost is true when the code host's event unlinked it
// (the app removed), not a person.
type Unlinked struct {
	At         time.Time
	Text       string
	ByCodeHost bool
}

// Person is who made a change: their account ID and login on the code
// host, or empty for Mergepace itself.
type Person struct {
	ID    string
	Login string
}

// The refusals, each saying what to do next.
var (
	ErrNotFound  = errors.New("There is no such organization. Check the address, or pick it from the list of organizations.")
	ErrNameTaken = errors.New("Another organization on this server has that name. Pick another name.")
	ErrSlugTaken = errors.New("Another organization on this server uses that address, or did in the last 90 days. Pick another name.")
	// ErrLinkedElsewhere is linking a code account another organization
	// holds. It doesn't name that organization: only the code account's
	// owners may learn it (the caller tells them).
	ErrLinkedElsewhere = errors.New("This code account is linked to another organization. Unlink it there first.")
	ErrNotLinked       = errors.New("This code account isn't linked to this organization, so there is nothing to unlink.")
	ErrHasProjects     = errors.New("This organization still has projects. Delete them first, then delete the organization.")
	ErrNoAccount       = errors.New("A code account needs its code host and the owner's ID. Read them from the code host again.")
	ErrTooManyAccounts = fmt.Errorf("This organization has %d code accounts linked, the most it can have. Unlink one it no longer needs first.", MaxAccounts)
)

// CheckName returns name trimmed, or why it can't be an organization's
// name: 1 to MaxName characters, with at least one letter or digit, no
// line breaks or invisible characters.
func CheckName(name string) (string, error) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	switch {
	case n == 0:
		return "", errors.New("An organization needs a name. Type one, such as your company's.")
	case n > MaxName:
		return "", fmt.Errorf("An organization's name is at most %d characters. Make it shorter.", MaxName)
	case !utf8.ValidString(name):
		return "", errors.New("The name has characters that can't be read. Type it again.")
	}
	hasWord := false
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", errors.New("The name has a line break or an invisible character. Type it again on one line.")
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasWord = true
		}
	}
	if !hasWord {
		return "", errors.New("An organization's name needs at least one letter or digit.")
	}
	return name, nil
}

// SlugFrom is the address a name gives: lower case letters and digits,
// anything else as one "-", at most MaxSlug characters. Letters outside
// a–z (accented, other scripts) are left out, so a name of only those
// gives "org".
func SlugFrom(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if b.Len() >= MaxSlug {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > MaxSlug {
		s = strings.Trim(s[:MaxSlug], "-")
	}
	if s == "" {
		return "org"
	}
	return s
}

// CheckSlug says why s can't be a slug: 1 to MaxSlug characters, lower
// case letters and digits in groups joined by single dashes.
func CheckSlug(s string) error {
	if s == "" || len(s) > MaxSlug {
		return fmt.Errorf("An address is 1 to %d characters.", MaxSlug)
	}
	prevDash := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			prevDash = false
		case c == '-' && !prevDash && i < len(s)-1:
			prevDash = true
		default:
			return errors.New("An address has only lower case letters, digits and single dashes between them.")
		}
	}
	return nil
}

// WithSuffix is slug with "-n" after it (n ≥ 2), cut so it stays within
// MaxSlug: the next address to try when slug is taken.
func WithSuffix(slug string, n int) string {
	suffix := fmt.Sprintf("-%d", n)
	if len(slug)+len(suffix) > MaxSlug {
		slug = strings.TrimRight(slug[:MaxSlug-len(suffix)], "-")
	}
	return slug + suffix
}

func (a Account) check() error {
	if strings.TrimSpace(a.Host) == "" || strings.TrimSpace(a.OwnerID) == "" {
		return ErrNoAccount
	}
	return nil
}

// Store keeps organizations (store.DB).
type Store interface {
	// MakeWorkspace makes an organization with this name, at slug or, when
	// another organization has it, the first free WithSuffix of it.
	MakeWorkspace(ctx context.Context, name, slug string, by Person) (Workspace, error)
	// RenameWorkspace renames the organization and moves it to slug (or the
	// first free WithSuffix of it), keeping its old slug for OldSlugKeep.
	RenameWorkspace(ctx context.Context, id, name, slug string, by Person, now time.Time) (Workspace, error)
	// LinkWorkspaceSource links the code account to the organization.
	LinkWorkspaceSource(ctx context.Context, id string, a Account, by Person) error
	// UnlinkWorkspaceSource unlinks the code account from the organization.
	UnlinkWorkspaceSource(ctx context.Context, id string, a Account, by Person) error
	// DeleteWorkspace deletes the organization, its settings and its links.
	DeleteWorkspace(ctx context.Context, id string, by Person) error
	// WorkspaceByID, WorkspaceBySlug and WorkspaceOfAccount find an organization.
	WorkspaceByID(ctx context.Context, id string) (Workspace, error)
	WorkspaceBySlug(ctx context.Context, slug string, now time.Time) (o Workspace, moved bool, err error)
	WorkspaceOfAccount(ctx context.Context, host, ownerID string) (Workspace, bool, error)
	// WorkspaceAccounts lists the code accounts linked to the organization.
	WorkspaceAccounts(ctx context.Context, id string) ([]Account, error)
}

// UnlinkedStore is a Store that keeps which code accounts were unlinked
// (store.DB).
type UnlinkedStore interface {
	// WorkspaceUnlinked lists the code accounts unlinked from the organization
	// since since, newest first.
	WorkspaceUnlinked(ctx context.Context, id string, since time.Time) ([]Unlinked, error)
}

// ErrNoUnlinkedList is Unlinked on a Store that doesn't keep the list.
var ErrNoUnlinkedList = errors.New("Mergepace can't list the code accounts unlinked from this organization just now. Try again in a minute.")

// Service is organizations on a Store.
type Service struct {
	Store Store
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Make makes an organization named name, its slug from the name. On a
// server that caps how many organizations one person may make
// (org_limits.orgs_per_account; 5 on the hosted server), by's next one
// past the cap is refused with *orglimits.FullError, which says what to
// do.
func (s Service) Make(ctx context.Context, name string, by Person) (Workspace, error) {
	name, err := CheckName(name)
	if err != nil {
		return Workspace{}, err
	}
	return s.Store.MakeWorkspace(ctx, name, SlugFrom(name), by)
}

// Rename renames the organization; its slug follows the new name, and the
// old one redirects for OldSlugKeep.
func (s Service) Rename(ctx context.Context, id, name string, by Person) (Workspace, error) {
	name, err := CheckName(name)
	if err != nil {
		return Workspace{}, err
	}
	return s.Store.RenameWorkspace(ctx, id, name, SlugFrom(name), by, s.now())
}

// Link links the code account a to the workspace: refused with
// ErrLinkedElsewhere when another workspace holds it.
func (s Service) Link(ctx context.Context, id string, a Account, by Person) error {
	return checkedAccount(ctx, id, a, by, s.Store.LinkWorkspaceSource)
}

// Unlink unlinks the code account a from the workspace.
func (s Service) Unlink(ctx context.Context, id string, a Account, by Person) error {
	return checkedAccount(ctx, id, a, by, s.Store.UnlinkWorkspaceSource)
}

// checkedAccount is change for a, once a names a code account.
func checkedAccount(ctx context.Context, id string, a Account, by Person, change func(context.Context, string, Account, Person) error) error {
	if err := a.check(); err != nil {
		return err
	}
	return change(ctx, id, a, by)
}

// Delete deletes the organization: refused with ErrHasProjects while it
// has projects. Its code accounts are unlinked.
func (s Service) Delete(ctx context.Context, id string, by Person) error {
	return s.Store.DeleteWorkspace(ctx, id, by)
}

// ByID is the organization with this ID.
func (s Service) ByID(ctx context.Context, id string) (Workspace, error) {
	return s.Store.WorkspaceByID(ctx, id)
}

// BySlug is the organization at this address; moved is true when slug is
// an old one (the caller redirects to the organization's slug now).
func (s Service) BySlug(ctx context.Context, slug string) (Workspace, bool, error) {
	return s.Store.WorkspaceBySlug(ctx, strings.ToLower(strings.TrimSpace(slug)), s.now())
}

// ForRepo is the organization of a repository: the one its code account
// (host, ownerID) is linked to. ok is false when the code account is
// linked to none.
func (s Service) ForRepo(ctx context.Context, host, ownerID string) (Workspace, bool, error) {
	if err := (Account{Host: host, OwnerID: ownerID}).check(); err != nil {
		return Workspace{}, false, err
	}
	return s.Store.WorkspaceOfAccount(ctx, host, ownerID)
}

// Accounts lists the code accounts linked to the organization.
func (s Service) Accounts(ctx context.Context, id string) ([]Account, error) {
	return s.Store.WorkspaceAccounts(ctx, id)
}

// Unlinked lists the code accounts unlinked from the organization in the
// last UnlinkedKeep, newest first: its page lists them, with why.
func (s Service) Unlinked(ctx context.Context, id string) ([]Unlinked, error) {
	u, ok := s.Store.(UnlinkedStore)
	if !ok {
		return nil, ErrNoUnlinkedList
	}
	return u.WorkspaceUnlinked(ctx, id, s.now().Add(-UnlinkedKeep))
}

// ---- The server file's orgs: (docs/design/orgs, "Server file, API and MCP") ----
//
// The server file lists organizations with their name, address, linked
// code accounts (host and owner login) and projects (name and repository
// paths). The file wins over the screens for what it lists. A code
// account Mergepace hasn't seen yet (no owner ID from its host) is kept as
// a pending link and linked when an installation event, or a read of the
// host Mergepace makes anyway, brings its ID: nothing is served or
// inherited through it until then (fail closed). Nothing reads the host
// for it.

// MaxFileOrgs is the most organizations the server file may list.
const MaxFileOrgs = 1000

// FileWorkspace is an organization the server file lists.
type FileWorkspace struct {
	Name string
	// Slug is its address; CleanFile fills it from the name when the file
	// gives none.
	Slug     string
	Accounts []FileAccount
	Projects []FileProject
}

// FileAccount is a code account the file links: the host's configuration
// ID and the owner's login there, in lower case.
type FileAccount struct {
	Host  string
	Owner string
}

// FileProject is a project the file lists: its name and its repositories'
// paths (owner/name, in lower case). Each repository's code account is
// its path's first part, and must be one of its organization's accounts;
// all of a project's repositories are from one code account, as every
// project's are.
type FileProject struct {
	Name  string
	Repos []string
}

// MaxProjectName is the longest project name, in characters (as the
// projects table allows).
const MaxProjectName = 60

// FileStore keeps what the server file lists (store.DB).
type FileStore interface {
	// ApplyFileWorkspaces makes, renames and links the organizations list
	// names, saves the code accounts not seen yet as pending links and the
	// projects to set, and sets the projects it can. It replaces what the
	// file said before: pending links and file projects the file no
	// longer lists are dropped (a project made from it stays, as a project
	// like any other). All or nothing.
	ApplyFileWorkspaces(ctx context.Context, list []FileWorkspace) error
}

// ErrNoFileStore is ApplyFile on a Store that can't keep the file's
// organizations.
var ErrNoFileStore = errors.New("Mergepace can't apply the server file's organizations without its database. Check DATABASE_URL.")

// ApplyFile applies the server file's organizations (CleanFile first).
func (s Service) ApplyFile(ctx context.Context, list []FileWorkspace) error {
	f, ok := s.Store.(FileStore)
	if !ok {
		return ErrNoFileStore
	}
	list, err := CleanFile(list)
	if err != nil {
		return err
	}
	return f.ApplyFileWorkspaces(ctx, list)
}

// FileAccountName is a code account as the file's sentences name it:
// "acme on git.example.com".
func FileAccountName(a FileAccount) string { return a.Owner + " on " + a.Host }

// RepoOwner is the code account part of a repository path: its first
// part ("acme" in "acme/team/app").
func RepoOwner(path string) string {
	owner, _, _ := strings.Cut(path, "/")
	return owner
}

// CleanFile checks the server file's organizations and returns them
// tidied: names trimmed, logins and paths in lower case, each slug
// filled. It refuses, with a sentence that names what to change:
// a bad or repeated name or address; a code account without host or
// owner, or listed under two organizations; a project without a name or
// listed twice, or holding repositories from more than one code account;
// a repository path that isn't owner/name, listed in two projects, or
// from a code account its organization doesn't list.
func CleanFile(list []FileWorkspace) ([]FileWorkspace, error) {
	if len(list) > MaxFileOrgs {
		return nil, fmt.Errorf("orgs: the file lists %d organizations, the most is %d. List fewer.", len(list), MaxFileOrgs)
	}
	out := make([]FileWorkspace, 0, len(list))
	names := map[string]string{}
	slugs := map[string]string{}
	accountOrg := map[FileAccount]string{}
	repoAt := map[string]string{}
	for i, o := range list {
		name, err := CheckName(o.Name)
		if err != nil {
			return nil, fmt.Errorf("orgs: organization %d: %w", i+1, err)
		}
		if was, dup := names[strings.ToLower(name)]; dup {
			return nil, fmt.Errorf("orgs: %s and %s are the same name. Give each organization its own name.", was, name)
		}
		names[strings.ToLower(name)] = name
		slug := strings.ToLower(strings.TrimSpace(o.Slug))
		if slug == "" {
			slug = SlugFrom(name)
		} else if err := CheckSlug(slug); err != nil {
			return nil, fmt.Errorf("orgs: %s: slug %q: %w Leave slug out to make it from the name.", name, o.Slug, err)
		}
		if was, dup := slugs[slug]; dup {
			return nil, fmt.Errorf("orgs: %s and %s both have the address %s. Give one of them another slug.", was, name, slug)
		}
		slugs[slug] = name
		c := FileWorkspace{Name: name, Slug: slug}
		if len(o.Accounts) > MaxAccounts {
			return nil, fmt.Errorf("orgs: %s lists %d code accounts, the most is %d. List fewer.", name, len(o.Accounts), MaxAccounts)
		}
		mine := map[string][]string{} // owner → hosts
		for j, a := range o.Accounts {
			a = FileAccount{Host: strings.ToLower(strings.TrimSpace(a.Host)), Owner: strings.ToLower(strings.TrimSpace(a.Owner))}
			if a.Host == "" || a.Owner == "" {
				return nil, fmt.Errorf("orgs: %s: account %d needs its host and owner, e.g. {host: git.example.com, owner: acme}.", name, j+1)
			}
			if !pathPart(a.Owner) {
				return nil, fmt.Errorf("orgs: %s: owner %q is a login, such as acme: no slashes, spaces or invisible characters.", name, a.Owner)
			}
			if was, dup := accountOrg[a]; dup {
				if was == name {
					return nil, fmt.Errorf("orgs: %s lists code account %s twice. List it once.", name, FileAccountName(a))
				}
				return nil, fmt.Errorf("orgs: code account %s is listed under %s and %s. A code account is linked to one organization: list it under one of them.", FileAccountName(a), was, name)
			}
			accountOrg[a] = name
			mine[a.Owner] = append(mine[a.Owner], a.Host)
			c.Accounts = append(c.Accounts, a)
		}
		projects := map[string]bool{}
		for j, p := range o.Projects {
			pname := strings.TrimSpace(p.Name)
			if n := utf8.RuneCountInString(pname); n < 1 || n > MaxProjectName || strings.ContainsAny(pname, "\r\n\t") {
				return nil, fmt.Errorf("orgs: %s: project %d needs a name of 1 to %d characters on one line.", name, j+1, MaxProjectName)
			}
			if projects[strings.ToLower(pname)] {
				return nil, fmt.Errorf("orgs: %s lists project %s twice. List it once.", name, pname)
			}
			projects[strings.ToLower(pname)] = true
			fp := FileProject{Name: pname}
			projectOwner := ""
			for _, r := range p.Repos {
				r = strings.ToLower(strings.Trim(strings.TrimSpace(r), "/"))
				if !repoPath(r) {
					return nil, fmt.Errorf("orgs: %s, project %s: %q isn't a repository path. Write it as owner/name, e.g. acme/app.", name, pname, r)
				}
				owner := RepoOwner(r)
				switch hosts := mine[owner]; {
				case len(hosts) == 0:
					where := ""
					if other, ok := accountWorkspaceByOwner(accountOrg, owner); ok {
						where = fmt.Sprintf(" (it is listed under %s)", other)
					}
					return nil, fmt.Errorf("orgs: %s, project %s: repository %s is from code account %s, which isn't linked to %s%s. A project holds only its organization's code: list %s under %s's accounts, or put the repository in a project of the organization it is linked to.", name, pname, r, owner, name, where, owner, name)
				case len(hosts) > 1:
					return nil, fmt.Errorf("orgs: %s, project %s: repository %s could be on %s. A project in the file can't tell them apart: put it in a project on the screen instead.", name, pname, r, strings.Join(hosts, " or "))
				}
				if projectOwner == "" {
					projectOwner = owner
				} else if owner != projectOwner {
					return nil, fmt.Errorf("orgs: %s, project %s: repositories from code accounts %s and %s. A project holds one code account's repositories: list each code account's repositories in its own project.", name, pname, projectOwner, owner)
				}
				if was, dup := repoAt[r]; dup {
					return nil, fmt.Errorf("orgs: repository %s is listed in %s and in %s, project %s. A repository is in one project: list it once.", r, was, name, pname)
				}
				repoAt[r] = name + ", project " + pname
				fp.Repos = append(fp.Repos, r)
			}
			c.Projects = append(c.Projects, fp)
		}
		out = append(out, c)
	}
	return out, nil
}

// accountWorkspaceByOwner is the organization a code account with this owner
// login is listed under, on any host.
func accountWorkspaceByOwner(m map[FileAccount]string, owner string) (string, bool) {
	for a, o := range m {
		if a.Owner == owner {
			return o, true
		}
	}
	return "", false
}

// pathPart is one part of a path: no slashes, spaces, or control or
// invisible characters.
func pathPart(s string) bool {
	if s == "" || s == "." || s == ".." || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '/' || unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// repoPath is owner/name, with groups between them on hosts that have
// them (acme/team/app).
func repoPath(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !pathPart(p) {
			return false
		}
	}
	return true
}
