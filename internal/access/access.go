// Package access is Mergepace's one access check: may this person do this
// action at this level (the access design's Access.Can).
//
// A person's role comes from two sources (docs/design/access, "What each
// source allows"): the code host (a Roles source, the code host adapter's
// part), read again for every action that writes and possibly kept a few
// minutes for what only shows a page; and grants at an organization or a
// project (a Grants source), which reach down to every project and
// repository below. Grants count only for the actions the design allows
// them (not CodeHostOnly ones) and only for a person's own web sign-in,
// never for an agent key or a connector session. A session's sign-ins
// through an organization's own provider count as company.go says: each
// provider vouches only for its organization, group grants count only from
// it, an organization may require it, and a stop at a level ends its group
// grants there until a newer sign-in. The check fails closed: an
// action, level or role it doesn't know, or a source that can't answer, is
// a refusal, and Why tells "the code host didn't answer" apart from "you
// don't have this role". No vendor names here: each code host maps its
// own roles with FromCodeHost or its own mapping. No I/O either: both
// sources come in through interfaces.
package access

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Role is what a person may do at a level. Each role includes the ones
// below it.
type Role int

// The roles, weakest first. None is no access at all, and the zero value,
// so a role that was never set refuses.
const (
	None Role = iota
	Viewer
	Member
	Admin
	Owner
)

func (r Role) String() string {
	switch r {
	case Viewer:
		return "viewer"
	case Member:
		return "member"
	case Admin:
		return "admin"
	case Owner:
		return "owner"
	}
	return "none"
}

// FromCodeHost is the Mergepace role for a code host's repository access
// in the common names (the design's table): admin is Admin, maintain or
// write is Member, triage or read is Viewer. Any other answer, an empty one
// included, is None: a role Mergepace doesn't know counts as no access.
func FromCodeHost(perm string) Role {
	switch strings.ToLower(perm) {
	case "admin":
		return Admin
	case "maintain", "write":
		return Member
	case "triage", "read":
		return Viewer
	}
	return None
}

// CodeHost is the repository access in the code host's common names that
// r stands for ("admin", "write", "read" or "none"), for code that still
// compares those names. Owner, an organization role, includes admin.
func (r Role) CodeHost() string {
	switch {
	case r >= Admin:
		return "admin"
	case r == Member:
		return "write"
	case r == Viewer:
		return "read"
	}
	return "none"
}

// Action is something a person asks to do.
type Action int

// The actions. The zero value is no action and is always refused.
const (
	_ Action = iota
	// See is looking at a level: its pages, board, tasks and claims.
	See
	// Work is taking or changing work: claims, tasks, resuming, agent
	// keys and anything else the merge decision counts. It needs live
	// write on the repository. Pausing alone may be Pause.
	Work
	// EditSettings is changing a level's settings and rules: making one
	// looser, unlocking, removing a floor, any change to a setting with
	// no stricter direction (rules for agents, launchers, labels and the
	// like), or a stricter change the caller can't show is stricter on
	// every repository below. Only a code host role allows it
	// (CodeHostOnly); TightenSettings is the part a grant may do.
	EditSettings
	// Connect is adding a connection, testing one, changing one not yet
	// in use, and setting the first secret of one never in use and never
	// revoked (docs/design/access, "What each source allows").
	Connect
	// ChangeConnection is changing a connection in use: its secret or
	// account (a new secret after "Revoke the secret" included), its
	// scope, audience or "may serve", or removing it. Only a code host
	// role allows it, never a grant (CodeHostOnly).
	ChangeConnection
	// RevokeSecret is "Revoke the secret" of any connection, in use or
	// not: an emergency stop that only ever takes access away.
	RevokeSecret
	// Pause is pausing agents: it only ever slows work, so a Member grant
	// allows it. Resuming is Work.
	Pause
	// TightenSettings is a change to a setting with a stricter direction
	// (merge rules, limits, budgets and the like) that makes it stricter,
	// adds a lock or a floor, uses the parent's value or restores an
	// earlier version, and that the caller has found, exactly, makes no
	// repository below the level looser ("Judged on every repository
	// below", "Stricter only when sure, for grants"). The check doesn't
	// compare settings: asking for TightenSettings is the caller's fact
	// that the change is such a one. Anything else is EditSettings.
	TightenSettings
	// GrantMembers is granting or removing the Member or Viewer role at an
	// organization or a project. ForGrant picks it from a role.
	GrantMembers
	// GrantAdmins is granting or removing the Admin or Owner role at an
	// organization or a project.
	GrantAdmins
	// EndGrants is ending someone's grants at an organization or a
	// project.
	EndGrants
	// WidenConnection is saving an organization's or a project's
	// connection with its scope widened or opened to lower levels: its
	// scope, audience or "may serve" reaching more repositories than
	// saved (a new connection's anything beyond the level's own). Add it
	// to Connect or ChangeConnection, whichever the save needs as well:
	// a grant needs Owner for it, as a code host role does (the code host
	// organization owner), so an Admin by grant adds and tests
	// connections but doesn't send what they read to more repositories
	// (docs/design/access, "What each source allows"). A repository has no
	// levels below it, so it doesn't apply there.
	WidenConnection
	// GroupRepos is grouping a workspace's repositories: making, renaming
	// and deleting a project, and which repositories are in it. A project
	// holds no settings and no roles, so nothing gets looser by it, and a
	// Member grant is enough.
	GroupRepos
)

func (a Action) String() string {
	switch a {
	case See:
		return "see"
	case Work:
		return "work"
	case EditSettings:
		return "edit settings"
	case Connect:
		return "connect"
	case ChangeConnection:
		return "change a connection in use"
	case RevokeSecret:
		return "revoke a secret"
	case Pause:
		return "pause agents"
	case TightenSettings:
		return "make settings stricter"
	case GrantMembers:
		return "grant members and viewers"
	case GrantAdmins:
		return "grant admins and owners"
	case EndGrants:
		return "end grants"
	case WidenConnection:
		return "widen a connection's scope"
	case GroupRepos:
		return "group repositories"
	}
	return "unknown action"
}

// ForGrant is the action that grants or removes role: GrantMembers for
// Viewer and Member, GrantAdmins for Admin and Owner. Any other role is
// no action, which the check refuses.
func ForGrant(role Role) Action {
	switch role {
	case Viewer, Member:
		return GrantMembers
	case Admin, Owner:
		return GrantAdmins
	}
	return 0
}

// needs is the role a can't be done without (None: a is unknown).
func (a Action) needs() Role {
	switch a {
	case See:
		return Viewer
	case Work, Pause, GroupRepos:
		return Member
	case EditSettings, Connect, ChangeConnection, RevokeSecret, TightenSettings, GrantMembers:
		return Admin
	case GrantAdmins, EndGrants, WidenConnection:
		return Owner
	}
	return None
}

// aboveRepo is whether a applies only above a repository: done to an
// organization's or a project's grants (grants are made only above one),
// or widening a connection to the levels below (a repository has none).
func (a Action) aboveRepo() bool {
	return a == GrantMembers || a == GrantAdmins || a == EndGrants || a == WidenConnection
}

// Writes is whether a changes something, so its role is read again from
// the source rather than from a kept answer.
func (a Action) Writes() bool {
	switch a {
	case Work, EditSettings, Connect, ChangeConnection, RevokeSecret,
		Pause, TightenSettings, GrantMembers, GrantAdmins, EndGrants, WidenConnection, GroupRepos:
		return true
	}
	return false
}

// CodeHostOnly is whether only a code host role allows a, never a grant
// (docs/design/access, "Needs a code host role"): grants never count for
// these. The stricter changes a grant may make are TightenSettings.
func (a Action) CodeHostOnly() bool { return a == Work || a == EditSettings || a == ChangeConnection }

// Allows is whether role allows action, the same comparison Can makes
// once it has the role. Use it only with a role read as Can reads it
// (fresh for an action that writes), to decide several actions with one
// read. An unknown action is refused.
func Allows(role Role, action Action) bool {
	needs := action.needs()
	return needs != None && role >= needs && role <= Owner
}

// Kind is the kind of a level.
type Kind int

// The kinds of level. Roles come from the code host at a repository or an
// organization; grants are made at an organization or a project.
const (
	_ Kind = iota
	Repository
	Organization
	Project
)

func (k Kind) String() string {
	switch k {
	case Repository:
		return "repository"
	case Organization:
		return "organization"
	case Project:
		return "project"
	}
	return "unknown level"
}

// MaxWithin is the most levels above one a Level may carry: a repository's
// projects and its organization.
const MaxWithin = 100

// Level is where an action is done.
type Level struct {
	Kind Kind
	// Name is the level's name: owner/name for a repository, the owner's
	// login for an organization, the name people see for a project.
	Name string
	// ID is an organization's or a project's stable key, the one its
	// grants are kept under (an organization's code host and owner ID, a
	// project's own ID). A repository needs none: it is named by Name.
	ID string
	// Within is the levels above this one, the ones whose grants reach
	// down to it: for a repository, its projects and then its
	// organization (last); for a project, its organization. A repository
	// with none counts no grants. Each is a plain level, with no Within
	// of its own.
	Within []Level
}

// Repo is the repository level owner/name, with no levels above it (In
// adds them).
func Repo(name string) Level { return Level{Kind: Repository, Name: name} }

// Org is the organization level with the stable key id and the login name.
func Org(id, name string) Level { return Level{Kind: Organization, Name: name, ID: id} }

// ProjectIn is the project level with the stable key id and the name
// people see, in the organization org.
func ProjectIn(id, name string, org Level) Level {
	return Level{Kind: Project, Name: name, ID: id}.In(org)
}

// In is l with above as the levels above it, nearest first (a
// repository's projects, then its organization).
func (l Level) In(above ...Level) Level {
	l.Within = append([]Level(nil), above...)
	return l
}

// plain is l without the levels above it.
func (l Level) plain() Level { l.Within = nil; return l }

// same is whether a and b are the same level, ignoring the levels above:
// for an organization or a project, the same kind and stable key (ID),
// whatever its name now, so a renamed one keeps its grants; for a
// repository, which has no key, the same name.
func same(a, b Level) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Kind == Repository {
		return a.Name == b.Name && a.ID == b.ID
	}
	return a.ID != "" && a.ID == b.ID
}

// known is whether l is a level the check knows: a repository named
// owner/name, an organization with a key and a login, or a project with a
// key in its organization; and the levels above it are its projects and
// then its own organization, in that order.
func (l Level) known() bool {
	switch l.Kind {
	case Repository:
		owner, name, ok := strings.Cut(l.Name, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") || len(l.Within) > MaxWithin {
			return false
		}
		for i, w := range l.Within {
			last := i == len(l.Within)-1
			switch {
			case w.Kind == Project && !last && w.knownPlain():
			case w.Kind == Organization && last && w.knownPlain() && strings.EqualFold(w.Name, owner):
			default:
				return false
			}
		}
		return true
	case Organization:
		return l.knownPlain() && len(l.Within) == 0
	case Project:
		return l.plain().knownPlain() && len(l.Within) == 1 && l.Within[0].Kind == Organization && l.Within[0].knownPlain()
	}
	return false
}

// knownPlain is whether l, as one of the levels above another, is an
// organization or a project with a key and a name and nothing above it.
func (l Level) knownPlain() bool {
	if l.ID == "" || l.Name == "" || len(l.Within) != 0 {
		return false
	}
	switch l.Kind {
	case Organization:
		return !strings.Contains(l.Name, "/")
	case Project:
		return true
	}
	return false
}

// codeHostLevel is where who's code host role at l is read: the
// repository or the organization itself, or a project's organization (the
// code host has no projects; the design's "code host organization owner").
func (l Level) codeHostLevel() Level {
	if l.Kind == Project {
		return l.Within[0].plain()
	}
	return l.plain()
}

// grantLevels is the levels whose grants count at l: l itself when it is
// an organization or a project, and every level above it, each plain.
func (l Level) grantLevels() []Level {
	out := make([]Level, 0, len(l.Within)+1)
	if l.Kind != Repository {
		out = append(out, l.plain())
	}
	for _, w := range l.Within {
		out = append(out, w.plain())
	}
	return out
}

// Via is where a call comes from.
type Via int

// Where calls come from. The zero value is unknown and counts as an
// agent: grants count only for ViaWeb.
const (
	ViaUnknown Via = iota
	// ViaAgentKey is an agent's access key.
	ViaAgentKey
	// ViaConnector is a connector session (the MCP sign-in).
	ViaConnector
	// ViaWeb is the person's own web sign-in.
	ViaWeb
)

// Who is the person asking: their code host login and user ID, their
// Mergepace account, and where the call comes from. IDs are what count (a
// login can be renamed and taken by someone else).
type Who struct {
	Login string
	// AccountID is the person's code host user ID, the one code host roles
	// are read for; 0 means it isn't known (or the session has no code
	// host sign-in), and the code host source decides what that allows.
	AccountID int64
	// Account is the person's Mergepace account ID, the one grants are
	// kept under; 0 means it isn't known. A session signed in only through
	// a company has one and no code host ID: its grants count by it.
	// Callers that set only AccountID (a code host sign-in whose grant
	// source finds the account itself) count grants as before.
	Account int64
	// Via is where the call comes from. Grants never apply through agents
	// or the connector, so only ViaWeb counts them; the zero value counts
	// as an agent.
	Via Via
	// Session is the web session's sign-ins (company.go). nil is today's
	// session, signed in through the code host only, and what agent keys
	// and connector sessions carry. A pointer, so Who stays comparable.
	Session *Session
}

// Roles gives a person's role at a level. fresh asks the source again
// rather than using a kept answer; when it can't answer, it returns an
// error (never a role from an older answer for a fresh read).
type Roles interface {
	Role(ctx context.Context, who Who, level Level, fresh bool) (Role, error)
}

// Grant is a role granted at a level: to the person's account, or, when
// Group is set, to a group of the level's organization's own provider.
type Grant struct {
	Level Level
	Role  Role
	// Provider, Tenant and Group name a group grant: the organization's
	// provider config, its tenant and the group's stable ID. An account
	// grant has none of them; a grant with only some counts for nothing.
	Provider, Tenant, Group string
}

// Grants gives a person's grants (the grant store's part, through an
// adapter). The check calls it only for a person's own web sign-in with a
// known account ID.
type Grants interface {
	// Granted is who's grants on levels (organizations and projects, each
	// with no Within), at most one per level, none for a level without
	// one. fresh reads them again rather than from a kept answer (a write
	// always does); when the source can't answer, it returns an error.
	Granted(ctx context.Context, who Who, levels []Level, fresh bool) ([]Grant, error)
}

// Reason is why a check came out as it did.
type Reason int

const (
	// Allowed: the person's role allows the action.
	Allowed Reason = iota
	// NoRole: the person doesn't have the role the action needs.
	NoRole
	// NotAnswered: a source couldn't answer (Why.Err says why); try
	// again in a minute.
	NotAnswered
	// Unknown: the action or level isn't one the check knows, or the
	// action doesn't apply at the level (grants, or widening a
	// connection, at a repository).
	Unknown
)

// Why says why Can answered as it did.
type Why struct {
	Reason Reason
	// Role is the role the check counted: the highest of the code host's
	// and of the grants it counted (None when it counted none).
	Role Role
	// Grant is the highest granted role the check counted at the level or
	// above (None when it counted none), so a caller can say a role comes
	// from a grant.
	Grant Role
	// Needs is the role the action needs (None for an unknown action).
	Needs Role
	// Err is a source's error, for NotAnswered and Unknown. Callers may
	// look into it (errors.As) to say more, such as when to try again.
	Err error
	// SignIn is, on a refusal, the sign-in this session lacks that would
	// let a role count (SignInWords says it in plain words); zero when
	// none would.
	SignIn SignInNeeded
}

// ErrUnknown is Why.Err when the action or the level isn't one the check
// knows.
var ErrUnknown = errors.New("access: unknown action or level")

// ErrNoSource is Why.Err when the check has no source of roles.
var ErrNoSource = errors.New("access: no source of roles")

// WhoCan says, in plain words for a refusal, who may do action at level:
// the role it needs there, at the level or above, and to ask one of them;
// "" for an action or level the check doesn't know. For example: "Only an
// owner of Mobile app or of acme can widen a connection's scope. Ask one
// of them."
func WhoCan(action Action, level Level) string {
	needs := action.needs()
	if needs == None || !level.known() || (action.aboveRepo() && level.Kind == Repository) {
		return ""
	}
	where := level.Name
	for _, w := range level.Within {
		where += " or of " + w.Name
	}
	article := "a"
	if needs == Admin || needs == Owner {
		article = "an"
	}
	return "Only " + article + " " + needs.String() + " of " + where + " can " + action.String() + ". Ask one of them."
}

// Checker is the access check. Its zero value has no source and refuses
// everything. With no Grants, no grant ever counts. With no Stops, no group
// grant counts; with no Requires, no organization requires its sign-in
// (a server without company sign-in). Now is the clock (nil: the real one).
type Checker struct {
	Roles    Roles
	Grants   Grants
	Stops    Stops
	Requires Requires
	Now      func() time.Time
}

// Can is whether who may do action at level now. An action that writes
// reads the roles fresh from the sources. It fails closed: an unknown action
// or level, a missing source, or a source that can't answer is false.
func (c Checker) Can(ctx context.Context, who Who, action Action, level Level) (bool, Why) {
	return c.check(ctx, who, action, level, action.Writes())
}

// Shown is Can for showing a page (whether to offer action there): it may
// use kept answers, even for an action that writes. Doing the action
// still needs Can.
func (c Checker) Shown(ctx context.Context, who Who, action Action, level Level) (bool, Why) {
	return c.check(ctx, who, action, level, false)
}

// check reads the code host role first, and the grants only when they
// count and the code host role isn't enough. A grant source (or a Stops or
// Requires source a grant depends on) that can't answer refuses a fresh
// read (a write) and counts no grant on a kept one (a page shows no extra
// role). A refusal names the sign-in that would help, if one would.
func (c Checker) check(ctx context.Context, who Who, action Action, level Level, fresh bool) (bool, Why) {
	needs := action.needs()
	if needs == None || !level.known() || (action.aboveRepo() && level.Kind == Repository) {
		return false, Why{Reason: Unknown, Needs: needs, Err: ErrUnknown}
	}
	role, err := c.Role(ctx, who, level, fresh)
	if err == nil && role >= needs {
		return true, Why{Reason: Allowed, Role: role, Needs: needs}
	}
	var signIn SignInNeeded
	if !who.codeHostSignedIn() {
		signIn.CodeHost = true
	}
	if c.grantsCount(who, action) {
		got, gerr := c.granted(ctx, who, level, fresh)
		if gerr == nil {
			gerr = got.sources
		}
		grant := got.role
		if got.missed >= needs && got.missed > grant {
			signIn = got.signIn
		}
		switch {
		case grant >= needs:
			return true, Why{Reason: Allowed, Role: max(role, grant), Grant: grant, Needs: needs}
		case gerr != nil && fresh:
			return false, Why{Reason: NotAnswered, Role: role, Needs: needs, Err: gerr, SignIn: signIn}
		case err == nil:
			return false, Why{Reason: NoRole, Role: max(role, grant), Grant: grant, Needs: needs, SignIn: signIn}
		}
	}
	if err != nil {
		return false, Why{Reason: NotAnswered, Needs: needs, Err: err}
	}
	return false, Why{Reason: NoRole, Role: role, Needs: needs, SignIn: signIn}
}

// grantsCount is whether grants may count for who doing action: never for
// a CodeHostOnly action, never through an agent key, a connector session
// or a call from somewhere unknown, never for a person the check can't
// name (no Mergepace account and no code host ID), and never without a
// grant source.
func (c Checker) grantsCount(who Who, action Action) bool {
	return c.Grants != nil && who.Via == ViaWeb && (who.Account > 0 || who.AccountID > 0) && !action.CodeHostOnly()
}

// granted is the highest role granted to who at level or above that
// counts under the company sign-in rules (company.go). Grants the source
// gives for a level it wasn't asked about, with a role outside the known
// ones, or naming their grantee only in part, don't count.
func (c Checker) granted(ctx context.Context, who Who, level Level, fresh bool) (counted, error) {
	asked := level.grantLevels()
	if len(asked) == 0 {
		return counted{}, nil
	}
	grants, err := c.Grants.Granted(ctx, who, asked, fresh)
	if err != nil {
		return counted{}, err
	}
	// The last level asked is the level's organization (known levels end
	// with it): every grant here is at it or below it.
	return c.company(ctx, who, asked[len(asked)-1], asked, grants, fresh), nil
}

// Role is who's code host role at level from the source (fresh as Roles
// says), never counting grants: at a repository or an organization, the
// role there; at a project, the role at its organization. A level the
// check doesn't know is None without asking the source (no access there,
// as for a repository that doesn't exist); a missing source is
// ErrNoSource; the source's own error comes back as it is, and with any
// error the role is None. A role the source gives outside the known ones
// is None. A session with other sign-ins but none through the code host
// has no code host role (None without asking the source).
func (c Checker) Role(ctx context.Context, who Who, level Level, fresh bool) (Role, error) {
	if !level.known() || !who.codeHostSignedIn() {
		return None, nil
	}
	if c.Roles == nil {
		return None, ErrNoSource
	}
	role, err := c.Roles.Role(ctx, who, level.codeHostLevel(), fresh)
	if err != nil {
		return None, err
	}
	if role < None || role > Owner {
		return None, nil
	}
	return role, nil
}
