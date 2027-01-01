package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostpeople"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/invitemail"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The People API (#4364, part 4d of #981; docs/design/access/README.md,
// "Roles", "Invite links", "Screens" and "Data"): who has which role at
// a workspace and why, and the grants and invite links that give one.
// Roles are given on the workspace only (#808): a project's People call
// answers 410 (store.ErrProjectNoRoles). The People tab (part 4e) is built on it.
//
//   - GET /api/v1/levels/people?org={owner}: the code
//     host's role there ("change on GitHub"), each grant with who made it
//     and when, your own role and what you may give, and, for those who
//     may give roles, the open invite links;
//   - POST /api/v1/levels/people?…: give a role to a code host login
//     ({"login": "ana", "role": "member"}), or change the one they have;
//     the login is turned into the person's stable account when it's
//     given, so a later rename doesn't move it;
//   - DELETE /api/v1/levels/people?…&account={id}: remove a grant;
//   - POST /api/v1/levels/people/invites?…: make an invite link
//     ({"role": "member"}), shown this once; with "emails", one for each
//     address, sent by email instead (internal/invitemail);
//   - DELETE /api/v1/levels/people/invites/{id}?…: withdraw one;
//   - POST /api/v1/invites/preview: what an open invite link gives, its
//     level, role and how many repositories it shows ({"token": "mpi_…"}),
//     changing nothing, so the invite page names them before Join;
//   - POST /api/v1/invites/accept: accept one ({"token": "mpi_…"}), from
//     a signed-in page.
//
// Each change checks the caller with the one access check (internal/access)
// read fresh: an Admin gives and removes Member and Viewer, an Owner any
// role; the code host's organization owners are Owners. Changes come only
// from a person's web sign-in with a same-origin request, never an agent
// key, the shared token or a connector session, and each is in the audit
// log (written with the change, internal/store). Every refusal says who
// can do it.

// PeopleStore keeps grants and invite links (store.DB).
type PeopleStore interface {
	LevelGrants(ctx context.Context, level levels.Kind, levelID string) ([]store.Grant, error)
	AccountGrants(ctx context.Context, account int64, refs []levels.Ref) ([]store.Grant, error)
	// AccountGrantStops is account's stops on refs (grantChecker).
	AccountGrantStops(ctx context.Context, account int64, refs []levels.Ref) ([]store.GrantStop, error)
	AddGrant(ctx context.Context, g store.Grant, mayChange string) (store.GrantChange, error)
	RemoveGrant(ctx context.Context, level levels.Kind, levelID, granteeKind, grantee string, by store.Who, at time.Time, mayChange string) (store.GrantChange, bool, error)
	CodeHostAccount(ctx context.Context, provider, subject, display string, like int64, now time.Time) (int64, error)
	AccountNames(ctx context.Context, accounts []int64) (map[int64]string, error)
	MakeInvite(ctx context.Context, level levels.Kind, levelID, role string, by store.Who, now time.Time) (store.Invite, string, error)
	MakeEmailInvites(ctx context.Context, level levels.Kind, levelID, role, workspace string, sealed [][]byte, by store.Who, now time.Time, check func(open []store.Invite) error) ([]store.MadeInvite, error)
	WithdrawInvite(ctx context.Context, level levels.Kind, levelID string, id int64, by store.Who, now time.Time) (store.Invite, bool, error)
	OpenInvites(ctx context.Context, level levels.Kind, levelID string, now time.Time) ([]store.Invite, error)
	AcceptInvite(ctx context.Context, token string, who store.InviteAccept) (store.Invite, store.GrantChange, error)
	PreviewInvite(ctx context.Context, token string, now time.Time) (store.InvitePreview, error)
	// RolesMovedNotice is what moving project roles changed here, once
	// for each Owner (rolesMovedOut).
	RolesMovedNotice(ctx context.Context, key string, account int64, now time.Time) (store.RolesMoved, bool, error)
	// OwnedBy tells what each person owns at a level (ownsAt).
	OwnedBy(ctx context.Context, a store.Account, loginIsTheirs bool) (store.Owned, error)
}

// Limits of the People API.
const (
	// peopleBodyMax bounds a request's body: invitemail.AtOnce addresses
	// of the longest kind fit.
	peopleBodyMax = 16 << 10
	// peopleAskNames is the most names a refusal lists as who to ask.
	peopleAskNames = 5
)

// invitePath is the page an invite link opens; the token follows "#", so
// browsers never send it to any server (nor put it in logs or a Referer).
const invitePath = "/invite"

// Sentences of the People API.
const (
	peopleAgentsText    = "Agents can't see or change who has which role. Sign in to Mergepace in your browser to see the People tab."
	peopleNoSignInText  = "Roles given in Mergepace need sign-in with GitHub on this server. Whoever runs this server turns it on (docs/github-app.md)."
	peopleNoDBText      = "Roles given in Mergepace need a database. Whoever runs this server sets DATABASE_URL."
	peopleNoAccountText = "Mergepace couldn't find your account. Sign out, sign in again and try once more."
	peopleLevelText     = "Roles are given on the workspace. Use ?org={owner}, one of its code accounts."
	peopleReadText      = "Mergepace can't read who has which role just now. Try again in a minute."
	peopleSaveText      = "Mergepace couldn't save this just now, so nothing was changed. Try again in a minute."
	peopleRoleText      = "Pick a role: viewer, member, admin or owner."
	peopleLoginText     = "Type the person's login on %s, for example octocat."
	peopleNoLoginText   = "%s has no account %s. Check the login and try again."
	peopleLookupText    = "Mergepace couldn't look up %s on %s just now. Try again in a minute."
	peopleAccountText   = "Name the person by their account: ?account={id}, as the list of people gives it."
	peopleNoGrantText   = "This person has no role given here, so there is nothing to remove."
	peopleNoInviteText  = "This invite link isn't open any more: it was used, withdrawn or has expired."
	peopleInviteIDText  = "Name the invite link by its id, as the list of open invite links gives it."
	peopleNotSentText   = "Mergepace couldn't send the email just now, so nobody was invited. Try again in a minute, or make an invite link."
	peopleTokenText     = `Send the invite link's token: {"token": "mpi_…"}, the part after "#" in the link.`
)

// peopleRoutes adds the People API.
func (s *Server) peopleRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/levels/people", s.peopleAPI(s.apiPeople))
	mux.Handle("POST /api/v1/levels/people", s.peopleAPI(s.apiPeopleGrant))
	mux.Handle("DELETE /api/v1/levels/people", s.peopleAPI(s.apiPeopleRemove))
	mux.Handle("POST /api/v1/levels/people/invites", s.peopleAPI(s.apiPeopleInvite))
	mux.Handle("DELETE /api/v1/levels/people/invites/{id}", s.peopleAPI(s.apiPeopleWithdraw))
	mux.Handle("POST /api/v1/invites/preview", s.peopleCall(s.apiInvitePreview))
	mux.Handle("POST /api/v1/invites/accept", s.peopleCall(s.apiInviteAccept))
}

// peopleCaller is the person on a People API call: their web sign-in.
type peopleCaller struct {
	u  *auth.User
	db PeopleStore
	// company: a session signed in only with a company (no code host
	// role): it reads the People tab of its own organization, through its
	// grants there, and changes nothing (companyUser).
	company bool
}

// who is the caller for the access check: their own web sign-in, the
// only one grants count for, with their account and the session's
// sign-ins.
func (p peopleCaller) who() access.Who { return p.u.Who() }

// by is the caller as the store records who made a change.
func (p peopleCaller) by() store.Who {
	return store.Who{ID: strconv.FormatInt(p.u.ID, 10), Login: p.u.Login}
}

// peopleCall wraps a People API handler: never a token (an agent key, the
// shared token or a connector session), only a person signed in with
// GitHub on the web whose account Mergepace knows, through the pages'
// checks (s.ui: a session the database confirms and a same-origin
// request for a change), on a server with a database.
func (s *Server) peopleCall(h func(http.ResponseWriter, *http.Request, peopleCaller)) http.Handler {
	inner := s.ui(func(w http.ResponseWriter, r *http.Request) {
		u := s.Auth.Current(r)
		if u == nil {
			writeProblem(w, http.StatusUnauthorized, levelSignInText, nil)
			return
		}
		if u.AccountID <= 0 || u.ID <= 0 {
			writeProblem(w, http.StatusForbidden, peopleNoAccountText, nil)
			return
		}
		h(w, r, peopleCaller{u: u, db: s.People})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case agentCall(r):
			writeProblem(w, http.StatusForbidden, peopleAgentsText, nil)
			return
		case s.Auth == nil:
			writeProblem(w, http.StatusServiceUnavailable, peopleNoSignInText, nil)
			return
		case s.People == nil:
			writeProblem(w, http.StatusServiceUnavailable, peopleNoDBText, nil)
			return
		case s.Auth.Current(r) == nil:
			if cu := s.companyUser(r); cu != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				h(w, r, peopleCaller{u: cu, db: s.People, company: true})
				return
			}
			// An API answer, not the sign-in page's redirect.
			writeProblem(w, http.StatusUnauthorized, levelSignInText, nil)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

// peopleAPI is peopleCall for a call about one level: an organization or
// a project the person can open (readLevelCall, the same level query as
// the settings API), read fresh.
func (s *Server) peopleAPI(h func(http.ResponseWriter, *http.Request, peopleCaller, *peopleLevel)) http.Handler {
	return s.peopleCall(func(w http.ResponseWriter, r *http.Request, p peopleCaller) {
		kind, _, ok := levelQuery(r.URL.Query())
		switch {
		case ok && kind == levels.Group:
			// Roles are given on the workspace only (#808).
			writeProblem(w, http.StatusGone, store.ErrProjectNoRoles.Error(), nil)
			return
		case ok && kind == levels.Repo:
			writeProblem(w, http.StatusBadRequest, peopleLevelText, nil)
			return
		}
		c, ok := s.readLevelCall(w, r)
		if !ok {
			return
		}
		lv, ok := s.peopleLevelOf(w, c)
		if !ok {
			return
		}
		if p.company {
			// Its sign-ins are named by the organization's code account,
			// as the level's grants are.
			org := lv.level
			if n := len(org.Within); n > 0 {
				org = org.Within[n-1]
			}
			if p.u = s.companyScope(r.Context(), p.u, org); p.u == nil {
				writeProblem(w, http.StatusNotFound, "Mergepace can't find this workspace among the ones you can open. Check the name.", nil)
				return
			}
		}
		h(w, r, p, lv)
	})
}

// peopleLevel is the level a People call is about: a workspace, by one of
// its code accounts.
type peopleLevel struct {
	call *levelCall
	// ref is the level (its kind, key and name); level is the same for
	// the access check.
	ref   levels.Ref
	level access.Level
	// org is the code account's login on the code host, whose owners are
	// the level's code host Owners.
	org string
}

// peopleLevelOf is c's level as the People API uses it: a workspace's code
// account (roles are given on the workspace only).
func (s *Server) peopleLevelOf(w http.ResponseWriter, c *levelCall) (*peopleLevel, bool) {
	orgName := c.target.Owner
	orgRef := levels.Ref{Kind: levels.Org, ID: store.OrgKey(c.orgHost, c.orgOwnerID), Name: orgName}
	if c.chain.Org != nil && c.chain.Org.Level.Ref.ID != "" {
		orgRef.ID = c.chain.Org.Level.Ref.ID
	}
	org := access.Org(orgRef.ID, orgName)
	lv := &peopleLevel{call: c, ref: c.ref, org: orgName}
	if c.ref.Kind != levels.Org {
		writeProblem(w, http.StatusBadRequest, peopleLevelText, nil)
		return nil, false
	}
	lv.ref.Name = orgName
	lv.level = org
	if c.orgHost == "" || c.orgOwnerID == "" || orgName == "" {
		writeProblem(w, http.StatusServiceUnavailable, peopleReadText, nil)
		return nil, false
	}
	return lv, true
}

// peopleCheck is the access check for p at lv: the code host's
// organization owners are Owners (ownerRole, asked of the code host
// through the call's repository for the owner the call resolved, fresh
// for every change, and only for p at lv's organization), and p's own grants at the level and above count
// (read from the database on every check), at an organization that
// requires its own sign-in only with one in the session.
func (s *Server) peopleCheck(p peopleCaller, lv *peopleLevel) access.Checker {
	t := lv.call.target
	only := &roleScope{accountID: p.u.ID, orgID: lv.codeHostOrgID(), ownerID: t.OwnerID, repo: t.Repo}
	check := grantChecker(p.db, p.u, s.CompanyRequired)
	check.Roles = codeHostRoles{s: s, only: only}
	return check
}

// grantChecker is the access check of u's own grants from db, with their
// stops (a group grant counts only for a sign-in after its level's stop)
// and requires: no code host roles (the caller adds its own).
func grantChecker(db PeopleStore, u *auth.User, requires access.Requires) access.Checker {
	a := accountGrants{db: db, u: u}
	return access.Checker{Grants: a, Stops: a, Requires: requires}
}

// peopleWho is p for the access check at lv: a session with the code host
// has its sign-ins through lv's organization named as its grants are
// (grantSession); a company-only one was named so already (peopleAPI).
func (s *Server) peopleWho(ctx context.Context, p peopleCaller, lv *peopleLevel) access.Who {
	who := p.who()
	if !p.company && p.u.Session != nil && p.u.Session.CodeHost {
		if who.Session = s.grantSession(ctx, p.u, orgOfLevel(lv.level)); who.Session == nil {
			who.Session = &access.Session{CodeHost: true}
		}
	}
	return who
}

// accountGrants is the access check's grants and their stops: the
// signed-in person's own, by their Mergepace account, from the database
// (always fresh).
type accountGrants struct {
	db PeopleStore
	u  *auth.User
}

// own is whether who is a's person, with a Mergepace account.
func (a accountGrants) own(who access.Who) bool {
	return who.AccountID == a.u.ID && a.u.AccountID > 0 && (who.Account == 0 || who.Account == a.u.AccountID)
}

// grantRefs is the levels of asked that hold grants and stops: roles are
// given on the workspace only (#808), so a project holds none and only
// the workspace is asked.
func grantRefs(asked []access.Level) []levels.Ref {
	refs := make([]levels.Ref, 0, len(asked))
	for _, l := range asked {
		if l.Kind == access.Organization {
			refs = append(refs, levels.Ref{Kind: levels.Org, ID: l.ID})
		}
	}
	return refs
}

func (a accountGrants) Granted(ctx context.Context, who access.Who, asked []access.Level, _ bool) ([]access.Grant, error) {
	if !a.own(who) {
		return nil, nil
	}
	grants, err := a.db.AccountGrants(ctx, a.u.AccountID, grantRefs(asked))
	if err != nil {
		return nil, err
	}
	var out []access.Grant
	for _, g := range grants {
		for _, l := range asked {
			if l.ID == g.LevelID && levelKindOf(l.Kind) == g.Level {
				out = append(out, access.Grant{Level: l, Role: roleOfGrant(g.Role)})
			}
		}
	}
	return out, nil
}

// Stopped is the person's stops on asked (access.Stops), each under the
// level asked. Someone else's are an error, so their group grants never
// count; a read that fails is its error, and counts as stopped.
func (a accountGrants) Stopped(ctx context.Context, who access.Who, asked []access.Level) ([]access.Stop, error) {
	if !a.own(who) {
		return nil, errNotOwnStops
	}
	stops, err := a.db.AccountGrantStops(ctx, a.u.AccountID, grantRefs(asked))
	if err != nil {
		return nil, err
	}
	var out []access.Stop
	for _, st := range stops {
		for _, l := range asked {
			if l.ID == st.LevelID && levelKindOf(l.Kind) == st.Level {
				out = append(out, access.Stop{Level: l, At: st.At})
			}
		}
	}
	return out, nil
}

// errNotOwnStops is Stopped's answer for someone other than its person.
var errNotOwnStops = errors.New("web: stops are read only for the signed-in person")

// codeHostOrgID is the key of the code account whose code host owners are
// Owners at l.
func (l *peopleLevel) codeHostOrgID() string { return l.level.ID }

// levelKindOf is the store's level kind of an access level kind that holds
// grants: a workspace only.
func levelKindOf(k access.Kind) levels.Kind {
	if k == access.Organization {
		return levels.Org
	}
	return ""
}

// roleOfGrant is a stored grant's role (None for one Mergepace doesn't
// know: it gives nothing).
func roleOfGrant(role string) access.Role {
	switch role {
	case store.GrantViewer:
		return access.Viewer
	case store.GrantMember:
		return access.Member
	case store.GrantAdmin:
		return access.Admin
	case store.GrantOwner:
		return access.Owner
	}
	return access.None
}

// grantRoleOf is the stored name of role ("" for none).
func grantRoleOf(role access.Role) string {
	switch role {
	case access.Viewer:
		return store.GrantViewer
	case access.Member:
		return store.GrantMember
	case access.Admin:
		return store.GrantAdmin
	case access.Owner:
		return store.GrantOwner
	}
	return ""
}

// peopleWhy is the access check's answer for the caller doing action at
// lv, read as Can reads it (fresh for a change, kept answers for showing
// the list). Asking for the action a change needs means a grant that
// allows it counts even when the code host can't answer just now.
func (s *Server) peopleWhy(r *http.Request, p peopleCaller, lv *peopleLevel, action access.Action, fresh bool) access.Why {
	check := s.peopleCheck(p, lv)
	can := check.Shown
	if fresh {
		can = check.Can
	}
	_, why := can(r.Context(), s.peopleWho(r.Context(), p, lv), action, lv.level)
	return why
}

// peopleRole is the caller's role at lv for action (peopleWhy), and
// whether it comes from a grant. It answers the call itself (ok false)
// when the role can't be read.
func (s *Server) peopleRole(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel, action access.Action, fresh bool) (role access.Role, granted bool, ok bool) {
	why := s.peopleWhy(r, p, lv, action, fresh)
	if roleRead(why) {
		return why.Role, why.Grant > access.None && why.Grant >= why.Role, true
	}
	switch {
	case why.Reason == access.NotAnswered && errors.Is(why.Err, errNoMembersRead):
		writeProblem(w, http.StatusForbidden, noMembersReadText(lv.org), nil)
	case why.Reason == access.NotAnswered:
		s.Log.Warn("people API: access check", "level", lv.ref.ID, "err", why.Err)
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, accessCheckFailed, nil)
	default:
		writeProblem(w, http.StatusServiceUnavailable, peopleReadText, nil)
	}
	return access.None, false, false
}

// roleRead is whether why carries the caller's role: allowed or not, the
// sources answered.
func roleRead(why access.Why) bool {
	return why.Reason == access.Allowed || why.Reason == access.NoRole
}

// mayChangeUpTo is the highest role someone with role may give or take
// away ("" for none): an Owner any, an Admin Member and Viewer.
func mayChangeUpTo(role access.Role) string {
	switch {
	case access.Allows(role, access.GrantAdmins):
		return store.GrantOwner
	case access.Allows(role, access.GrantMembers):
		return store.GrantMember
	}
	return ""
}

// askWho is the refusal for someone who may not give or take away role
// at lv: who can, by name (the level's grants that may), then the code
// host's owners of the organization ("Ask an Owner of fabrikam: Alex or the
// owners of fabrikam on GitHub.").
func (s *Server) askWho(ctx context.Context, p peopleCaller, lv *peopleLevel, role access.Role) string {
	action := access.ForGrant(role)
	needs, title := access.Owner, "an Owner"
	if action == access.GrantMembers {
		needs, title = access.Admin, "an Admin or Owner"
	}
	what := "give or remove the Member and Viewer roles"
	if needs == access.Owner {
		what = "give or remove the Admin and Owner roles"
	}
	var ids []int64
	seen := map[int64]bool{}
	if grants, err := p.db.LevelGrants(ctx, lv.ref.Kind, lv.ref.ID); err == nil { // else the code host's owners are still named
		for _, g := range grants {
			id, err := strconv.ParseInt(g.Grantee, 10, 64)
			if g.GranteeKind != store.GranteeAccount || roleOfGrant(g.Role) < needs || err != nil || seen[id] || len(ids) >= peopleAskNames {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	var names []string
	if known, err := p.db.AccountNames(ctx, ids); err == nil {
		for _, id := range ids {
			if n := known[id]; n != "" {
				names = append(names, n)
			}
		}
	}
	names = append(names, "the owners of "+lv.org+" on "+hostName)
	list := names[0]
	if len(names) > 1 {
		list = strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
	}
	return fmt.Sprintf("Only %s of %s can %s. Ask %s of %s: %s.", title, lv.ref.Name, what, title, lv.ref.Name, list)
}

// ---- Answers ----

// personOut is one grant in the list of people.
type personOut struct {
	// Account is the person's Mergepace account ID, the key to remove the
	// grant with; Name is the name shown (their login).
	Account string `json:"account,omitempty"`
	Name    string `json:"name,omitempty"`
	// Group is a group's ID, for a grant to a group of the organization's
	// own sign-in.
	Group string `json:"group,omitempty"`
	Role  string `json:"role"`
	// HostRole is the higher role they have from a code host.
	HostRole string `json:"host_role,omitempty"`
	// Why says where the role comes from: "granted by alex", and "owner of
	// acme on GitHub" after it for someone who has access there too.
	Why string    `json:"why"`
	By  string    `json:"by"`
	At  time.Time `json:"at"`
	// Owns is what the person owns at this level and its repositories
	// (ownsAt); left out for a group, and when it couldn't be read
	// (OwnsUnread says so).
	Owns       *ownsOut `json:"owns,omitempty"`
	OwnsUnread bool     `json:"owns_unread,omitempty"`
}

// inviteOut is one open invite link (never its token).
type inviteOut struct {
	ID      int64     `json:"id"`
	Role    string    `json:"role"`
	By      string    `json:"by"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	// Email is the address it was emailed to, "" for a link to copy (and
	// when the address can't be read any more: the server's key changed).
	Email string `json:"email,omitempty"`
}

func inviteOf(inv store.Invite, sealer *secret.Sealer) inviteOut {
	out := inviteOut{ID: inv.ID, Role: inv.Role, By: inv.By.Login, Created: inv.Created, Expires: inv.Expires}
	if sealer != nil && len(inv.SealedAddress) > 0 {
		out.Email, _ = sealer.Open(inv.AddressSealID(), inv.SealedAddress)
	}
	return out
}

// youOut is the caller's own role and what they may give.
type youOut struct {
	Role string `json:"role"`
	// From is where it comes from: "code_host", "grant" or "" (none).
	From string `json:"from"`
	// CanGive is the roles the caller may give and remove; CanInvite the
	// roles they may make an invite link for (never Owner).
	CanGive   []string `json:"can_give"`
	CanInvite []string `json:"can_invite"`
}

// codeHostOut is the role the code host gives at the level.
type codeHostOut struct {
	Role   string `json:"role"`
	Who    string `json:"who"`
	Change string `json:"change"`
}

func youOf(role access.Role, granted bool) youOut {
	out := youOut{Role: grantRoleOf(role), CanGive: []string{}, CanInvite: []string{}}
	switch {
	case role == access.None:
	case granted:
		out.From = "grant"
	default:
		out.From = "code_host"
	}
	for _, r := range []access.Role{access.Viewer, access.Member, access.Admin, access.Owner} {
		if access.Allows(role, access.ForGrant(r)) {
			out.CanGive = append(out.CanGive, grantRoleOf(r))
			if r != access.Owner {
				out.CanInvite = append(out.CanInvite, grantRoleOf(r))
			}
		}
	}
	return out
}

// apiPeople is GET /api/v1/levels/people?…: who has which role here and
// why. Anyone who can open the level sees it; the open invite links only
// those who may give roles.
func (s *Server) apiPeople(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	ctx := r.Context()
	// What only an Owner may do reads both sources and gives the caller's
	// role either way; when the code host can't answer, a grant that lets
	// them give Member and Viewer still shows.
	var role access.Role
	var granted, ok bool
	if why := s.peopleWhy(r, p, lv, access.GrantAdmins, false); roleRead(why) {
		role, granted = why.Role, why.Grant > access.None && why.Grant >= why.Role
	} else if role, granted, ok = s.peopleRole(w, r, p, lv, access.GrantMembers, false); !ok {
		return
	}
	grants, err := p.db.LevelGrants(ctx, lv.ref.Kind, lv.ref.ID)
	if err != nil {
		s.peopleFailed(w, "list grants", err, peopleReadText)
		return
	}
	var ids []int64
	for _, g := range grants {
		if g.GranteeKind == store.GranteeAccount {
			if id, err := strconv.ParseInt(g.Grantee, 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
	}
	names, err := p.db.AccountNames(ctx, ids)
	if err != nil {
		s.peopleFailed(w, "read names", err, peopleReadText)
		return
	}
	people := make([]personOut, 0, len(grants))
	owns := s.ownsAt(ctx, p.db, lv)
	groupNames := companyGroupNames{}
	for _, g := range grants {
		o := personOut{Role: g.Role, Why: "granted by " + g.By.Login, By: g.By.Login, At: g.At}
		switch g.GranteeKind {
		case store.GranteeAccount:
			o.Account = g.Grantee
			id, _ := strconv.ParseInt(g.Grantee, 10, 64)
			o.Name = names[id]
			if id > 0 {
				o.Owns, o.OwnsUnread = owns(store.Account{ID: id, Login: o.Name})
			}
		case store.GranteeGroup:
			o.Group = g.Grantee
			o.Name = groupNames.nameOf(ctx, s, g)
			o.Why += ", from a group of the workspace's sign-in"
		}
		people = append(people, o)
	}
	out := map[string]any{
		"level": levelRefOf(lv.ref),
		"you":   youOf(role, granted),
		"code_host": codeHostOut{Role: store.GrantOwner, Who: "The owners of " + lv.org + " on " + hostName,
			Change: "Change on " + hostName},
		"people": people,
	}
	if access.Allows(role, access.GrantMembers) {
		if from, list := hostPeopleOf(ctx, s, p.db, lv); list != nil {
			joinHostPeople(s, people, grants, from, list)
			out["from_code_hosts"] = list
		}
		open, err := p.db.OpenInvites(ctx, lv.ref.Kind, lv.ref.ID, s.Now())
		if err != nil {
			s.peopleFailed(w, "list invites", err, peopleReadText)
			return
		}
		invites := make([]inviteOut, 0, len(open))
		for _, inv := range open {
			invites = append(invites, inviteOf(inv, s.Launch.Sealer))
		}
		out["invites"] = invites
		out["can_email"] = inviteNotifier(s) != nil
	}
	if moved := rolesMovedOf(ctx, s.Log, p, lv, role, s.Now()); moved != nil {
		out["roles_moved"] = moved
	}
	writeJSON(w, http.StatusOK, out)
}

// companyGroupNames keeps the groups read for one page, by provider, so a
// page with many roles reads each provider's groups once.
type companyGroupNames map[string]map[string]string

// nameOf is the company's name for g's group, "" when it gave none.
func (c companyGroupNames) nameOf(ctx context.Context, s *Server, g store.Grant) string {
	if s.CompanySetup == nil {
		return ""
	}
	names, ok := c[g.ProviderConfig]
	if !ok {
		names = map[string]string{}
		seen, err := s.CompanySetup.CompanyGroups(ctx, g.ProviderConfig)
		if err != nil {
			s.Log.Warn("people: couldn't read a group's name", "err", err)
		}
		for _, cg := range seen {
			if cg.Name != "" {
				names[cg.ID] = cg.Name
			}
		}
		c[g.ProviderConfig] = names
	}
	return names[g.Grantee]
}

// rolesMovedOut is what moving the workspace's project roles changed
// (#808), for an Owner who hasn't seen it yet (rolesMovedOf).
type rolesMovedOut struct {
	SeesMore int    `json:"sees_more"`
	Capped   int    `json:"capped"`
	Text     string `json:"text"`
}

// rolesMovedOf is rolesMovedOut for p at lv with role: reading it marks it
// seen for them, so each Owner sees it once. nil for anyone else, when
// nothing changed or it can't be read (it only tells).

func rolesMovedOf(ctx context.Context, log *slog.Logger, p peopleCaller, lv *peopleLevel, role access.Role, now time.Time) *rolesMovedOut {
	if p.company || role != access.Owner || p.u.AccountID <= 0 {
		return nil
	}
	m, ok, err := p.db.RolesMovedNotice(ctx, lv.ref.ID, p.u.AccountID, now)
	if err != nil {
		log.Warn("people API: reading the moved roles", "err", err)
		return nil
	}
	if !ok || rolesMovedText(m) == "" {
		return nil
	}
	return &rolesMovedOut{SeesMore: m.SeesMore, Capped: m.Capped, Text: rolesMovedText(m)}
}

// rolesMovedText is m in plain words: "3 people now see every project
// here; 1 project Admin or Owner now has a lower role: …". A group counts
// as one.
func rolesMovedText(m store.RolesMoved) string {
	var parts []string
	if m.SeesMore > 0 {
		parts = append(parts, countText(m.SeesMore, "person now sees", "people now see")+" every group here")
	}
	if m.Capped > 0 {
		parts = append(parts, countText(m.Capped, "group Admin or Owner now has a lower role", "group Admins or Owners now have a lower role"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + ". Roles given on a group are now roles on the workspace, at most Member."
}

// peopleFailed answers a store call that failed: in plain words, never
// the error itself, which goes to the log.
func (s *Server) peopleFailed(w http.ResponseWriter, what string, err error, text string) {
	s.Log.Warn("people API: "+what, "err", err)
	w.Header().Set("Retry-After", "60")
	writeProblem(w, http.StatusServiceUnavailable, text, nil)
}

// readPeopleBody decodes a change's JSON body into v, answering the call
// itself (false) when it isn't one.
func readPeopleBody(w http.ResponseWriter, r *http.Request, v any, shape string) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, peopleBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeProblem(w, http.StatusBadRequest, "Send JSON: "+shape+".", nil)
		return false
	}
	return true
}

// roleNamed is the role a change asks for: role, or Member when it's
// left out (the role most people are given).
func roleNamed(role string) (access.Role, bool) {
	if strings.TrimSpace(role) == "" {
		return access.Member, true
	}
	r := roleOfGrant(strings.ToLower(strings.TrimSpace(role)))
	return r, r != access.None
}

// apiPeopleGrant is POST /api/v1/levels/people?…: give login role here,
// or change the role they were given.
func (s *Server) apiPeopleGrant(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	ctx := r.Context()
	var body struct {
		Login string `json:"login"`
		Role  string `json:"role"`
	}
	if !readPeopleBody(w, r, &body, `{"login": "octocat", "role": "member"}`) {
		return
	}
	role, ok := roleNamed(body.Role)
	if !ok {
		writeProblem(w, http.StatusUnprocessableEntity, peopleRoleText, nil)
		return
	}
	login := strings.TrimPrefix(strings.TrimSpace(body.Login), "@")
	if login == "" || !github.ValidRepo(login, "x") {
		writeProblem(w, http.StatusUnprocessableEntity, fmt.Sprintf(peopleLoginText, hostName), nil)
		return
	}
	mine, _, ok := s.peopleRole(w, r, p, lv, access.ForGrant(role), true)
	if !ok {
		return
	}
	upTo := mayChangeUpTo(mine)
	if !access.Allows(mine, access.ForGrant(role)) {
		writeProblem(w, http.StatusForbidden, s.askWho(ctx, p, lv, role), nil)
		return
	}
	if s.GitHub == nil {
		writeProblem(w, http.StatusServiceUnavailable, fmt.Sprintf(peopleLookupText, login, hostName), nil)
		return
	}
	userID, err := s.GitHub.UserID(ctx, login)
	switch {
	case errors.Is(err, github.ErrNoSuchAccount):
		writeProblem(w, http.StatusUnprocessableEntity, fmt.Sprintf(peopleNoLoginText, hostName, login), nil)
		return
	case err != nil:
		s.peopleFailed(w, "look up a login", err, fmt.Sprintf(peopleLookupText, login, hostName))
		return
	}
	subject := strconv.FormatInt(userID, 10)
	now := s.Now()
	account, err := p.db.CodeHostAccount(ctx, auth.ProviderGitHub, subject, login, p.u.AccountID, now)
	if err != nil {
		s.peopleFailed(w, "find the account", err, peopleSaveText)
		return
	}
	g := store.Grant{Level: lv.ref.Kind, LevelID: lv.ref.ID, GranteeKind: store.GranteeAccount,
		Grantee: strconv.FormatInt(account, 10), CodeHost: s.GitHub.Host(), CodeHostUserID: subject,
		Role: grantRoleOf(role), By: p.by(), At: now}
	change, err := p.db.AddGrant(ctx, g, upTo)
	switch {
	case errors.Is(err, store.ErrGrantAbove):
		writeProblem(w, http.StatusForbidden, s.askWho(ctx, p, lv, access.Owner), nil)
		return
	case errors.Is(err, store.ErrGrantsFull):
		writeProblem(w, http.StatusConflict, err.Error(), nil)
		return
	case err != nil:
		s.peopleFailed(w, "give a role", err, peopleSaveText)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"level":   levelRefOf(lv.ref),
		"person":  personOut{Account: g.Grantee, Name: login, Role: change.NewRole, Why: "granted by " + p.u.Login, By: p.u.Login, At: now},
		"changed": change.OldRole != change.NewRole,
		"was":     change.OldRole,
	})
}

// apiPeopleRemove is DELETE /api/v1/levels/people?…&account={id}: remove
// the role given to that account here.
func (s *Server) apiPeopleRemove(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	ctx := r.Context()
	vs := r.URL.Query()["account"]
	if len(vs) != 1 {
		writeProblem(w, http.StatusBadRequest, peopleAccountText, nil)
		return
	}
	id, err := strconv.ParseInt(vs[0], 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != vs[0] {
		writeProblem(w, http.StatusBadRequest, peopleAccountText, nil)
		return
	}
	mine, _, ok := s.peopleRole(w, r, p, lv, access.GrantMembers, true)
	if !ok {
		return
	}
	upTo := mayChangeUpTo(mine)
	if upTo == "" {
		writeProblem(w, http.StatusForbidden, s.askWho(ctx, p, lv, access.Member), nil)
		return
	}
	change, found, err := p.db.RemoveGrant(ctx, lv.ref.Kind, lv.ref.ID, store.GranteeAccount, vs[0], p.by(), s.Now(), upTo)
	switch {
	case errors.Is(err, store.ErrGrantAbove):
		writeProblem(w, http.StatusForbidden, s.askWho(ctx, p, lv, access.Owner), nil)
		return
	case err != nil:
		s.peopleFailed(w, "remove a role", err, peopleSaveText)
		return
	case !found:
		writeProblem(w, http.StatusNotFound, peopleNoGrantText, nil)
		return
	}
	if uid, err := strconv.ParseInt(change.CodeHostUserID, 10, 64); err == nil {
		signerMayHaveLeft(s, lv.codeHostOrgID(), lv.org, uid)
	}
	writeJSON(w, http.StatusOK, map[string]any{"level": levelRefOf(lv.ref), "account": change.Grantee, "removed": change.OldRole})
}

// A document connection made by signing in stops when the person who
// signed in has no role left in its workspace (#1366; the logic is
// docconnect.Leaver's). Here: its source of code host ownership, and the
// events that say someone may have lost their role.

// errOwnerUnread is the code host ownership check's "can't tell": nothing
// is stopped on it.
var errOwnerUnread = errors.New("web: whether they own the account on the code host can't be read")

// DocLeaver is the check, with the server's connections, the grants kept
// with them and the code host: nil without a store that keeps both.
func DocLeaver(s *Server) *docconnect.Leaver {
	st := s.connectionStore()
	grants, ok := st.(docconnect.GrantStore)
	left, ok2 := st.(docconnect.LeftStore)
	if !ok || !ok2 || s.GitHub == nil {
		return nil
	}
	return &docconnect.Leaver{Host: s.GitHub.Host(), Grants: grants, Store: left, Now: s.Now, Log: s.Log,
		Owner: func(ctx context.Context, workspace, org string, sg docconnect.Signer, fresh bool) (bool, error) {
			return signerOwns(ctx, s, workspace, org, sg, fresh)
		}}
}

// signerOwns is whether sg owns the code account org (workspace its key)
// on the code host (isOwnerAdmin, by account ID: the code host's answer
// names the organization's ID, checked against the key's). It never
// answers no when that can't be told: no GitHub App to ask with, no
// repository of org to ask through, or a login saved with the sign-in
// that is no longer sg's (renamed: the code host would find nobody under
// it).
func signerOwns(ctx context.Context, s *Server, workspace, org string, sg docconnect.Signer, fresh bool) (bool, error) {
	host, idText, _ := strings.Cut(workspace, ":")
	ownerID, err := strconv.ParseInt(idText, 10, 64)
	if s.GitHub == nil || !onMainHost(s, host) || s.App == nil || err != nil || ownerID <= 0 || org == "" {
		return false, errOwnerUnread
	}
	repo, err := s.orgRepoOf(ctx, org)
	if err != nil {
		return false, err
	}
	if repo == "" {
		return false, errOwnerUnread
	}
	yes, err := s.isOwnerAdmin(ctx, sg.ID, sg.Login, ownerID, repo, fresh)
	if err != nil || yes {
		return yes, err
	}
	id, err := s.GitHub.UserID(ctx, sg.Login)
	switch {
	case err != nil:
		return false, err
	case id != sg.ID:
		return false, errOwnerUnread
	}
	return false, nil
}

// signerMayHaveLeft checks, in the background, the document connections
// of workspace (the key of the code account org) that the code host
// account uid signed in for: they stop if uid has no role left there. A
// check that fails leaves them as they are; the check before each read
// tries again.
func signerMayHaveLeft(s *Server, workspace, org string, uid int64) {
	l := DocLeaver(s)
	lister, ok := s.connectionStore().(docconnect.Lister)
	if l == nil || !ok || workspace == "" || uid <= 0 {
		return
	}
	s.goBackground("documents: a signer may have left", func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		n, err := l.Account(ctx, lister, sources.Default.All(), workspace, org, uid)
		if err != nil {
			s.Log.Warn("documents: couldn't check whether a signer left; checked again before the next read", "workspace", workspace, "err", err)
		}
		if n > 0 {
			s.Log.Info("documents: stopped connections whose signer left the workspace", "workspace", workspace, "connections", n)
		}
	})
}

// memberLeftEvent is the code host's word that someone was removed from
// an organization (GitHub's organization member_removed, with the
// membership's account): their document sign-ins there are checked.
func memberLeftEvent(s *Server, event string, p *webhookPayload, body []byte) {
	if event != "organization" || p.Action != "member_removed" || p.Organization == nil || p.Organization.ID <= 0 ||
		!validOwner(p.Organization.Login) || s.GitHub == nil {
		return
	}
	var v struct {
		Membership *struct {
			User *struct {
				ID int64 `json:"id"`
			} `json:"user"`
		} `json:"membership"`
	}
	if json.Unmarshal(body, &v) != nil || v.Membership == nil || v.Membership.User == nil {
		return
	}
	workspace := store.OrgKey(s.GitHub.Host(), strconv.FormatInt(p.Organization.ID, 10))
	signerMayHaveLeft(s, workspace, strings.ToLower(p.Organization.Login), v.Membership.User.ID)
}

// apiPeopleInvite is POST /api/v1/levels/people/invites?…: make an invite
// link for a role (Member when left out). The link is in this answer only.
// With emails, one is made for each address and emailed (emailInvites).
func (s *Server) apiPeopleInvite(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	ctx := r.Context()
	var body struct {
		Role   string    `json:"role"`
		Emails *[]string `json:"emails"`
	}
	if !readPeopleBody(w, r, &body, `{"role": "member"}`) {
		return
	}
	role, ok := roleNamed(body.Role)
	if !ok || role == access.Owner {
		writeProblem(w, http.StatusUnprocessableEntity, "An invite link gives viewer, member or admin. Give Owner to a named login instead.", nil)
		return
	}
	mine, _, ok := s.peopleRole(w, r, p, lv, access.ForGrant(role), true)
	if !ok {
		return
	}
	if !access.Allows(mine, access.ForGrant(role)) {
		writeProblem(w, http.StatusForbidden, s.askWho(ctx, p, lv, role), nil)
		return
	}
	if body.Emails != nil {
		emailInvites(ctx, s, w, p, lv, role, *body.Emails)
		return
	}
	inv, token, err := p.db.MakeInvite(ctx, lv.ref.Kind, lv.ref.ID, grantRoleOf(role), p.by(), s.Now())
	switch {
	case errors.Is(err, store.ErrInvitesFull):
		writeProblem(w, http.StatusConflict, err.Error(), nil)
		return
	case errors.Is(err, store.ErrInviteMakerGone):
		// Deleted while this request ran (#4772): signed out everywhere.
		writeProblem(w, http.StatusUnauthorized, err.Error(), nil)
		return
	case err != nil:
		s.peopleFailed(w, "make an invite", err, peopleSaveText)
		return
	}
	// The link is a credential, shown this once: never kept by a cache.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"level":  levelRefOf(lv.ref),
		"invite": inviteOf(inv, nil),
		"link":   inviteLink(s, token),
		"note":   "Copy this link now: Mergepace shows it only once. It works once, for 7 days.",
	})
}

// inviteLink is the link that gives token's invite.
func inviteLink(s *Server, token string) string {
	return strings.TrimRight(s.Auth.PublicURL(), "/") + invitePath + "#" + token
}

// inviteNotifier sends invites by email, or nil when this server can't:
// it has no mail server, no public address for the link, or no key to seal
// the addresses with.
func inviteNotifier(s *Server) notifier.Notifier {
	if s.AlertEmail == nil || s.AlertEmail.Notifier == nil || !s.AlertEmail.Notifier.On() ||
		s.Auth == nil || s.Auth.PublicURL() == "" || s.Launch.Sealer == nil {
		return nil
	}
	return s.AlertEmail.Notifier
}

// emailInvites makes an invite for role for each of typed (email
// addresses) and emails each its link: p may give role here (checked by
// apiPeopleInvite). Past a limit nothing is made. The links are in the
// emails only; an invite whose email couldn't be sent is withdrawn, and
// the answer names its address. The log never does.
func emailInvites(ctx context.Context, s *Server, w http.ResponseWriter, p peopleCaller, lv *peopleLevel, role access.Role, typed []string) {
	refuse := func(code int, err error) { writeProblem(w, code, err.Error(), nil) }
	n := inviteNotifier(s)
	if n == nil {
		refuse(http.StatusConflict, invitemail.ErrOff)
		return
	}
	to, err := invitemail.Check(typed)
	if err != nil {
		refuse(http.StatusUnprocessableEntity, err)
		return
	}
	now := s.Now()
	// Checked inside the send's own lock, so two sends at once to one
	// address make one invite.
	notOpen := func(open []store.Invite) error {
		for _, inv := range open {
			have := inviteOf(inv, s.Launch.Sealer).Email
			for _, a := range to {
				if strings.EqualFold(a, have) {
					return invitemail.AlreadyOpen(a)
				}
			}
		}
		return nil
	}
	sealed := make([][]byte, len(to))
	for i, a := range to {
		sealed[i] = s.Launch.Sealer.Seal(store.InviteAddressSealID(lv.ref.Kind, lv.ref.ID), a)
	}
	made, err := p.db.MakeEmailInvites(ctx, lv.ref.Kind, lv.ref.ID, grantRoleOf(role), lv.codeHostOrgID(), sealed, p.by(), now, notOpen)
	var refused invitemail.Refusal
	switch {
	case errors.As(err, &refused), errors.Is(err, store.ErrInvitesFull):
		refuse(http.StatusConflict, err)
		return
	case errors.Is(err, store.ErrInviteMakerGone):
		refuse(http.StatusUnauthorized, err)
		return
	case err != nil:
		s.peopleFailed(w, "make invites to email", err, peopleSaveText)
		return
	}
	letter := invitemail.Letter{From: p.u.Login, Workspace: lv.org, Role: roleName(grantRoleOf(role))}
	if name := lv.call.chain.Workspace; name != "" {
		letter.Workspace = name
	}
	letters := make([]invitemail.Letter, len(made))
	for i, m := range made {
		letters[i] = letter
		letters[i].To, letters[i].Link, letters[i].Until = to[i], inviteLink(s, m.Token), m.Expires
	}
	// The invites are made: closing the page doesn't stop their emails, nor
	// the clean-up after one that failed. The person waits for them only
	// a page wait; past it the sending goes on behind the answer.
	ctx = context.WithoutCancel(ctx)
	done := make(chan []error, 1)
	s.goBackground("invite emails", func() {
		errs := invitemail.Send(ctx, n, letters)
		for i, err := range errs {
			if err != nil {
				withdrawUnsent(ctx, s, p, lv, made[i].ID, err)
			}
		}
		done <- errs
	})
	wait := time.NewTimer(inviteSendWaitOf(s))
	defer wait.Stop()
	var errs []error
	select {
	case errs = <-done:
	case <-wait.C:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusAccepted, map[string]any{"level": levelRefOf(lv.ref), "sending": to, "note": invitemail.Sending(to)})
		return
	}
	sent, failed := []string{}, []string{}
	for i, err := range errs {
		if err == nil {
			sent = append(sent, to[i])
		} else {
			failed = append(failed, to[i])
		}
	}
	if len(sent) == 0 {
		w.Header().Set("Retry-After", "60")
		refuse(http.StatusServiceUnavailable, errors.New(peopleNotSentText))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"level": levelRefOf(lv.ref), "sent": sent, "failed": failed})
}

// inviteUndoWithin bounds the withdrawal of one invite whose email failed.
const inviteUndoWithin = 5 * time.Second

// inviteSendWait is how long the invite form waits for its emails before
// it answers that they are still being sent.
const inviteSendWait = 2 * time.Second

// inviteSendWaitOf is s's wait for invite emails: inviteSendWait through
// pageWait, or a test's own (AlertEmail.inviteWait).
func inviteSendWaitOf(s *Server) time.Duration {
	if s.AlertEmail != nil && s.AlertEmail.inviteWait != 0 {
		return s.AlertEmail.inviteWait
	}
	return pageWait(inviteSendWait)
}

// withdrawUnsent withdraws invite id, whose email couldn't be sent (err).
// The log names the invite, never its address.
func withdrawUnsent(ctx context.Context, s *Server, p peopleCaller, lv *peopleLevel, id int64, err error) {
	s.Log.Warn("people API: an invite's email wasn't sent; the invite is withdrawn", "invite", id, "err", err)
	undo, cancel := context.WithTimeout(ctx, inviteUndoWithin)
	defer cancel()
	if _, _, err := p.db.WithdrawInvite(undo, lv.ref.Kind, lv.ref.ID, id, p.by(), s.Now()); err != nil {
		s.Log.Warn("people API: couldn't withdraw an invite that wasn't sent", "invite", id, "err", err)
	}
}

// apiPeopleWithdraw is DELETE /api/v1/levels/people/invites/{id}?…:
// withdraw an open invite link. An Admin or Owner of the level may
// withdraw any (it only takes access away).
func (s *Server) apiPeopleWithdraw(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, peopleInviteIDText, nil)
		return
	}
	mine, _, ok := s.peopleRole(w, r, p, lv, access.GrantMembers, true)
	if !ok {
		return
	}
	if !access.Allows(mine, access.GrantMembers) {
		writeProblem(w, http.StatusForbidden, s.askWho(ctx, p, lv, access.Member), nil)
		return
	}
	inv, found, err := p.db.WithdrawInvite(ctx, lv.ref.Kind, lv.ref.ID, id, p.by(), s.Now())
	switch {
	case err != nil:
		s.peopleFailed(w, "withdraw an invite", err, peopleSaveText)
		return
	case !found:
		writeProblem(w, http.StatusNotFound, peopleNoInviteText, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"level": levelRefOf(lv.ref), "invite": inviteOf(inv, nil), "withdrawn": true})
}

// apiInviteAccept is POST /api/v1/invites/accept: the signed-in person
// accepts an invite link and gets its role, once.
func (s *Server) apiInviteAccept(w http.ResponseWriter, r *http.Request, p peopleCaller) {
	token, ok := readInviteToken(w, r)
	if !ok {
		return
	}
	host := ""
	if s.GitHub != nil {
		host = s.GitHub.Host()
	}
	if host == "" {
		writeProblem(w, http.StatusServiceUnavailable, peopleSaveText, nil)
		return
	}
	inv, _, err := p.db.AcceptInvite(r.Context(), token, store.InviteAccept{Account: p.u.AccountID, CodeHost: host,
		CodeHostUserID: strconv.FormatInt(p.u.ID, 10), Login: p.u.Login, At: s.Now()})
	if errors.Is(err, store.ErrInviteHigherRole) {
		writeProblem(w, http.StatusConflict, err.Error(), nil)
		return
	}
	if s.inviteRefused(w, err, "accept an invite", peopleSaveText) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"level": levelRefOut{Level: string(inv.Level), ID: inv.LevelID, Name: inv.LevelName},
		"role":  inv.Role,
	})
}

// readInviteToken reads an invite call's body, {"token": "mpi_…"}, and
// answers for it when the token is missing.
func readInviteToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Token string `json:"token"`
	}
	if !readPeopleBody(w, r, &body, `{"token": "mpi_…"}`) {
		return "", false
	}
	token := strings.TrimSpace(body.Token)
	if token == "" {
		writeProblem(w, http.StatusBadRequest, peopleTokenText, nil)
		return "", false
	}
	return token, true
}

// inviteRefused answers err from the store about an invite link, when it
// isn't nil: a link nobody made (404), one used, withdrawn or expired
// (410), each in the store's own words that say to ask for a new one, or
// anything else in failed's words (the error itself goes to the log).
func (s *Server) inviteRefused(w http.ResponseWriter, err error, what, failed string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrInviteUnknown):
		writeProblem(w, http.StatusNotFound, err.Error(), nil)
	case errors.Is(err, store.ErrInviteUsed), errors.Is(err, store.ErrInviteWithdrawn), errors.Is(err, store.ErrInviteExpired):
		writeProblem(w, http.StatusGone, err.Error(), nil)
	default:
		s.peopleFailed(w, what, err, failed)
	}
	return true
}

// apiInvitePreview is POST /api/v1/invites/preview: what an open invite
// link gives, for the invite page to name before Join (access design,
// "Invite links"). It needs the token, as accepting does, and the same
// sign-in, and shows only what accepting would give: the level, the role
// and how many repositories the role shows. It changes nothing and is
// refused as accepting would be for a link that isn't open. The token is
// in the body, never the address, so no log holds it.
func (s *Server) apiInvitePreview(w http.ResponseWriter, r *http.Request, p peopleCaller) {
	token, ok := readInviteToken(w, r)
	if !ok {
		return
	}
	pv, err := p.db.PreviewInvite(r.Context(), token, s.Now())
	if s.inviteRefused(w, err, "look at an invite", peopleReadText) {
		return
	}
	inv := pv.Invite
	name := inv.LevelName
	if name == "" {
		name = "this workspace"
	}
	out := map[string]any{
		"level":   levelRefOut{Level: string(inv.Level), ID: inv.LevelID, Name: inv.LevelName},
		"role":    inv.Role,
		"expires": inv.Expires,
		"join":    "Join " + name + " as " + roleName(inv.Role),
		"sees":    "You'll see settings, stats and task titles of its repositories.",
	}
	// A count only when it is known: 0 never stands for "can't tell".
	if pv.ReposKnown {
		out["repos"] = pv.Repos
		out["sees"] = "You'll see settings, stats and task titles of " + plural(pv.Repos, "repository", "repositories") + "."
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// ---- What each person owns here (#5315, part 4 of #1030) ----

// What a person owns at a level, for "A person leaving": the launchers they
// added, the access keys they made and the connections they added, at this
// level and in its repositories only (the code account's own, and those of
// the repositories under its login). Never a secret or a key: a launcher comes without its
// secret, a key by its ID, a connection without its values. Mergepace knows
// nothing of schedules on a vendor's side, so none are listed.

// ownsOut is what one person owns at the level, with the totals: each list
// has at most store.MaxOwnedList entries, and More says how many more there
// may be beyond what was read.
type ownsOut struct {
	Launchers       []ownedLauncherOut   `json:"launchers"`
	LaunchersMore   int                  `json:"launchers_more,omitempty"`
	Keys            []ownedKeyOut        `json:"keys"`
	KeysMore        int                  `json:"keys_more,omitempty"`
	Connections     []ownedConnectionOut `json:"connections"`
	ConnectionsMore int                  `json:"connections_more,omitempty"`
}

// ownedLauncherOut is a launcher the person added.
type ownedLauncherOut struct {
	ID    string   `json:"id"`
	Kind  string   `json:"kind"`
	Roles []string `json:"roles"`
	// Where is the level or repository it is set at.
	Where string `json:"where"`
	// Repo is the repository's name at a repository's level, "" otherwise.
	Repo string `json:"repo,omitempty"`
}

// ownedKeyOut is an access key the person made, by its ID, never the key.
type ownedKeyOut struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Name      string    `json:"name,omitempty"`
	Made      time.Time `json:"made"`
	RepoOwned bool      `json:"repo_owned,omitempty"`
}

// ownedConnectionOut is a connection the person added, without its values.
type ownedConnectionOut struct {
	ID          string `json:"id"`
	Integration string `json:"integration"`
	Where       string `json:"where"`
	Repo        string `json:"repo,omitempty"`
}

// ownsAt returns a function that reads what one person owns at lv: one
// OwnedBy per person (never per item). The login of a launcher saved before Mergepace
// kept who added it isn't counted (it needs the code host's word for each
// person: those launchers show on the person's own account page).
func (s *Server) ownsAt(ctx context.Context, db PeopleStore, lv *peopleLevel) func(store.Account) (*ownsOut, bool) {
	in := func(repo string) bool { // a repository of the organization
		owner, _, _ := strings.Cut(repo, "/")
		return strings.EqualFold(owner, lv.org)
	}
	orgKey := store.OrgKey(lv.call.orgHost, lv.call.orgOwnerID)
	// A launcher shared by repositories (a project's, moved to them, #806)
	// is listed on its organization, as one set there is: a project holds
	// none.
	here := func(level, key string) bool {
		return (level == launcher.LevelOrg || level == launcher.LevelShared) && key == orgKey
	}
	where := "the workspace"
	return func(a store.Account) (*ownsOut, bool) {
		got, err := db.OwnedBy(ctx, a, false)
		if err != nil {
			s.Log.Warn("people API: reading what a person owns", "err", err)
			return nil, true
		}
		out := &ownsOut{Launchers: []ownedLauncherOut{}, Keys: []ownedKeyOut{}, Connections: []ownedConnectionOut{}}
		for _, l := range got.Launchers {
			o := ownedLauncherOut{ID: l.ID, Kind: l.Kind, Roles: launcherRoleNames(l), Where: where}
			switch {
			case l.Shared():
				if !here(l.Level, l.LevelKey) {
					continue
				}
			case in(l.Repo):
				o.Where, o.Repo = l.Repo, l.Repo
			default:
				continue
			}
			out.Launchers = append(out.Launchers, o)
		}
		for _, k := range got.Keys {
			if in(k.Repo) {
				out.Keys = append(out.Keys, ownedKeyOut{ID: k.ID, Repo: k.Repo, Name: k.Name, Made: k.Made, RepoOwned: k.RepoOwned})
			}
		}
		for _, c := range got.Connections {
			o := ownedConnectionOut{ID: c.ID, Integration: c.Integration, Where: where}
			switch {
			case c.Level == "org":
				if !here(launcher.LevelOrg, c.LevelID) {
					continue
				}
			case c.Level == "repo" && in(c.Repo):
				o.Where, o.Repo = c.Repo, c.Repo
			default:
				continue
			}
			out.Connections = append(out.Connections, o)
		}
		out.LaunchersMore = max(0, got.LaunchersTotal-len(got.Launchers))
		out.KeysMore = max(0, got.KeysTotal-len(got.Keys))
		out.ConnectionsMore = max(0, got.ConnectionsTotal-len(got.Connections))
		return out, false
	}
}

// launcherRoleNames are the roles a launcher serves, as words.
func launcherRoleNames(l launcher.Launcher) []string {
	roles := l.Roles
	if len(roles) == 0 {
		roles = []launcher.Role{l.Role}
	}
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		out = append(out, string(r))
	}
	return out
}

// ---- Who has access from the code hosts ----

// hostPeopleStore is what the list of who has access from the code hosts
// needs (store.DB).
type hostPeopleStore interface {
	hostpeople.Store
	HostPeopleChanged(ctx context.Context, host, ownerID string, at time.Time) error
	WorkspaceOfAccount(ctx context.Context, host, ownerID string) (workspaces.Workspace, bool, error)
	WorkspaceAccounts(ctx context.Context, id string) ([]workspaces.Account, error)
	WorkspaceRepoNames(ctx context.Context, id string) ([]string, error)
	LeftCompany(ctx context.Context, workspace string) (map[string]bool, error)
}

var _ hostPeopleStore = (*store.DB)(nil)

// hostPersonOut is someone whose access comes from a code host: never given or
// changed in Mergepace.
type hostPersonOut struct {
	Name string `json:"name"`
	Host string `json:"host"`
	// Role is owner for an owner of a connected account, member otherwise:
	// what they may do in a repository is still what the host says there.
	Role string `json:"role"`
	Why  string `json:"why"`
	// Left: their company turned them off, and they still have this access.
	Left bool `json:"left_company,omitempty"`
}

// hostPeopleOut is the list, as it was last read.
type hostPeopleOut struct {
	People []hostPersonOut `json:"people"`
	// OwnersUnread are the accounts whose owners the host doesn't tell.
	OwnersUnread []string   `json:"owners_unread,omitempty"`
	Repos        int        `json:"repos"`
	Of           int        `json:"of"`
	Read         *time.Time `json:"read,omitempty"`
	// Reading: it is being read (again) now.
	Reading bool            `json:"reading,omitempty"`
	left    map[string]bool // LeftCompany
}

// hostPeopleOf is who has access to lv's workspace from its code hosts, from
// what is saved (hostpeople.Lister); nil when that can't be told. It never
// waits for a code host.
func hostPeopleOf(ctx context.Context, s *Server, db PeopleStore, lv *peopleLevel) ([]hostpeople.Person, *hostPeopleOut) {
	st, ok := db.(hostPeopleStore)
	if !ok {
		return nil, nil
	}
	failed := func(err error) {
		s.Log.Warn("people: couldn't read who has access on the code hosts", "workspace", lv.ref.ID, "err", err)
	}
	o, linked, err := st.WorkspaceOfAccount(ctx, lv.call.orgHost, lv.call.orgOwnerID)
	if err != nil || !linked {
		if err != nil {
			failed(err)
		}
		return nil, nil
	}
	accounts, err := st.WorkspaceAccounts(ctx, o.ID)
	if err != nil {
		failed(err)
		return nil, nil
	}
	connected := make([]hostpeople.Account, 0, len(accounts))
	for _, a := range accounts {
		connected = append(connected, hostpeople.Account(a))
	}
	l, reading, err := hostpeople.Lister{Store: st, Now: s.Now, Failed: failed,
		Behind: func(f func()) { s.goBackground("who has access on the code hosts", f) },
		Host: github.PeopleHosts{
			Names:  func(ctx context.Context) ([]string, error) { return st.WorkspaceRepoNames(ctx, o.ID) },
			IsMain: func(host string) bool { return onMainHost(s, host) },
			Main:   s.GitHub,
			Away: func(repo string) github.PeopleAway {
				a, _ := sourceElsewhere(s.Router, repo).(github.PeopleAway)
				return a
			},
		}}.Of(ctx, o.ID, connected)
	if err != nil {
		failed(err)
		return nil, nil
	}
	out := &hostPeopleOut{People: []hostPersonOut{}, OwnersUnread: l.Unread, Repos: l.Repos, Of: l.Of, Reading: reading}
	if !l.Read.IsZero() {
		out.Read = &l.Read
	}
	if out.left, err = st.LeftCompany(ctx, o.ID); err != nil {
		failed(err)
	}
	return l.People, out
}

// joinHostPeople adds from, the people with access from a code host, to out;
// one who has a role given here too stays one row of people, with the higher
// role and both reasons (hostpeople.Join). grants are people's, in order.
func joinHostPeople(s *Server, people []personOut, grants []store.Grant, from []hostpeople.Person, out *hostPeopleOut) {
	given := make([]hostpeople.Given, len(grants))
	for i, g := range grants {
		given[i] = hostpeople.Given{Host: g.CodeHost, ID: g.CodeHostUserID, Group: g.GranteeKind != store.GranteeAccount}
	}
	sameHost := func(a, b string) bool { return a == b || onMainHost(s, a) && onMainHost(s, b) }
	title := func(host string) string { return hostTitle(s, host) }
	left := func(p hostpeople.Person) bool { return onMainHost(s, p.Host) && out.left[p.ID] }
	for _, row := range hostpeople.Join(from, given, sameHost, title, left) {
		role := row.Role()
		if i := row.Given; i >= 0 {
			people[i].Why += "; " + row.Why
			if roleOfGrant(role) > roleOfGrant(people[i].Role) {
				people[i].HostRole = role
			}
			continue
		}
		out.People = append(out.People, hostPersonOut{Name: row.Login, Host: row.Host, Role: role, Why: row.Why, Left: row.Left})
	}
}

// hostTitle is the name of host as people read it: "GitHub".
func hostTitle(s *Server, host string) string {
	if onMainHost(s, host) {
		return hostName
	}
	if g := s.MoreSignIns.Groups; g != nil {
		for _, h := range g.Hosts {
			if h.ID == host {
				return h.Title
			}
		}
	}
	return host
}

// hostPeopleEvent marks the list of the workspace the code account ownerID is
// in: its host said that someone's access changed. The next visit to People
// reads it again.
func hostPeopleEvent(ctx context.Context, s *Server, ownerID int64) {
	st, ok := s.People.(hostPeopleStore)
	if !ok || ownerID <= 0 || s.GitHub == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessFactWait)
	defer cancel()
	if err := st.HostPeopleChanged(ctx, s.GitHub.Host(), strconv.FormatInt(ownerID, 10), s.Now()); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("people: couldn't note a change of access; the list is read again within a day", "err", err)
	}
}
