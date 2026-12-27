package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/wording"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// Who may change the organization and project levels (docs/design/projects,
// "Who may change what"): the owner's admins, asked of the code host
// adapter (github.Client.IsOwnerAdmin) by account ID.

// ownerAdminYes and ownerAdminNo are what isOwnerAdmin keeps for an
// answer; orgRoleNoMembers is kept for "can't tell" (the App's "Members:
// read" not accepted), so forgetNoMembersRead drops it with orgRole's.
const (
	ownerAdminYes = "owner-admin"
	ownerAdminNo  = "not-owner-admin"
)

// ownerAdminKey is where isOwnerAdmin keeps an answer in s.perms. It starts
// with "orgrole|" and ends with "|" and the owner's login, as orgRoleKey's
// do, so forgetNoMembersRead drops its "can't tell" answers when the
// owner's installation changes; "owner-admin" is never an account ID, so it
// can't be one of orgRoleKey's, and no permKey, flightKey or refusedKey
// starts with "orgrole|".
func ownerAdminKey(userID int64, login string, ownerID int64, owner string) string {
	return strings.ToLower("orgrole|owner-admin|" + strconv.FormatInt(userID, 10) + "|" + login + "|" +
		strconv.FormatInt(ownerID, 10) + "|" + owner)
}

// isOwnerAdmin says whether the signed-in person (account ID userID,
// login) administers the owner account ownerID, through repo, one of the
// owner's repositories (owner/name): github.Client.IsOwnerAdmin. Showing a
// page uses an answer up to permTTL old, kept with the permission answers
// in s.perms (so it is capped and evicted with them); fresh, for every
// write, asks the code host again and replaces it. A read that fails is
// never kept and is no.
//
// It fails closed. Without the GitHub App only a person's own account is
// yes. When the App's "Members: read" isn't accepted on the
// organization, the answer is no with a noMembersReadError (errors.Is
// errNoMembersRead), carrying the installation's page on the code host
// when it can be read, which pages turn into noMembersReadText and its
// link. Any other error is no.
func (s *Server) isOwnerAdmin(ctx context.Context, userID int64, login string, ownerID int64, repo string, fresh bool) (bool, error) {
	if s.GitHub == nil || userID <= 0 || ownerID <= 0 {
		return false, nil
	}
	// Without the GitHub App (a GITHUB_TOKEN instead) nobody is read as an
	// organization's admin, as on Stop using (docs/github-app.md); a
	// person's own account needs no read.
	if s.App == nil && userID != ownerID {
		return false, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	key := ownerAdminKey(userID, login, ownerID, owner)
	now := s.Now()
	if !fresh {
		s.permMu.Lock()
		e, ok := s.permsCache().Get(key)
		s.permMu.Unlock()
		if ok && !now.Before(e.at) && now.Sub(e.at) < permTTL {
			switch e.perm {
			case ownerAdminYes:
				return true, nil
			case orgRoleNoMembers:
				return false, s.noMembersRead(ctx, owner, name)
			}
			return false, nil
		}
	}
	yes, err := s.GitHub.IsOwnerAdmin(ctx, userID, login, ownerID, owner, name)
	keep := ownerAdminNo
	link := ""
	if errors.Is(err, github.ErrNoMembersRead) && s.App != nil {
		// The code host refuses the membership read for other reasons too
		// (single sign-on, an IP allow-list): only when the installation
		// says "Members: read" isn't accepted does the page send people to
		// accept it, as orgAdminOf does. Either way the answer is no.
		var accepted bool
		if accepted, link = s.membersRead(ctx, owner, name); accepted {
			s.Log.Warn("organization admins: the code host refused the membership read though \"Members: read\" is accepted; refused", "owner", owner)
			return false, errMembershipRefused
		}
	}
	switch {
	case errors.Is(err, github.ErrNoMembersRead):
		yes, keep = false, orgRoleNoMembers
	case err != nil:
		s.Log.Warn("organization admins: couldn't check who administers the owner; refused", "owner", owner, "err", err)
		return false, err
	case yes:
		keep = ownerAdminYes
	}
	s.permMu.Lock()
	// Keep only an answer newer than the kept one.
	if e, ok := s.permsCache().Get(key); !ok || !now.Before(e.at) {
		s.permsCache().Put(key, permEntry{perm: keep, at: now})
	}
	s.permMu.Unlock()
	if keep == orgRoleNoMembers {
		if link != "" {
			return false, noMembersReadError{url: link}
		}
		return false, s.noMembersRead(ctx, owner, name)
	}
	return yes, nil
}

// errMembershipRefused is isOwnerAdmin's error when the code host refuses
// the membership read although the installation has "Members: read"
// accepted (single sign-on, an IP allow-list): no, never kept, and not the
// "Members: read" hint.
var errMembershipRefused = errors.New("the code host refused to say who administers the account")

// noMembersRead is the "can't tell" error for owner's organization, with
// the installation's page on the code host where its owners accept
// "Members: read" ("" when there's no App or it can't be read).
func (s *Server) noMembersRead(ctx context.Context, owner, name string) error {
	link := ""
	if s.App != nil {
		if a, err := s.App.Access(ctx, owner, name); err == nil {
			link = a.URL
		}
	}
	return noMembersReadError{url: link}
}

// Who may change each level, and how (docs/design/projects, "Who may change
// what" and "Only people change settings"). Every change of settings comes
// from a person on the web pages: with sign-in, the browser's sign-in
// cookie and a same-origin request (s.ui and sameOrigin); never a bearer
// token. Then the level's own check: a repository's admins for the
// repository, the owner's admins (isOwnerAdmin, by account ID, read fresh
// for every change) for its organization and projects, and nobody on the
// pages for the server's own settings.

// msgAgentsCantChangeSettings is the refusal of a change of settings sent
// with a bearer token: an agent access key (mpt_…), the shared
// MERGEPACE_API_TOKEN or the /mcp sign-in token. They prove an agent, not
// a person at a screen; they may still read settings.
const msgAgentsCantChangeSettings = "Agents can't change settings. Ask an admin to change them on the repository's Merging page (or on its Agents page, under How much)."

// levelsNeedSignInText is shown on organization and project settings on a
// server without sign-in with GitHub (sign-in off, or the web password):
// nobody can be checked as the owner's admin there, so they are read-only,
// and the values and locks already saved there keep applying.
const levelsNeedSignInText = "Workspace settings can't be changed without sign-in with GitHub. Whoever runs this server turns it on (docs/github-app.md)."

// Where a level's controls would be, for a person who may not change it.
const (
	serverLevelText     = "These come from this server's .mergepace.yml. Whoever runs the server changes them there."
	repoAdminsOnlyText  = "Only the repository's admins can change them."
	levelUnknownText    = "Mergepace can't tell who may change these settings yet, so they can't be changed. Try again in a minute."
	signInToChangeText  = "Sign in with GitHub to change them."
	ownerAdminsOnlyText = "Only the admins of %s on %s can change them."
)

// agentCall reports whether r carries a token rather than a person's web
// sign-in: any Authorization header but the web password's Basic one
// (which only a server without sign-in with GitHub accepts, as today).
// Agent access keys, the shared MERGEPACE_API_TOKEN and the /mcp sign-in
// token are all sent as Bearer.
func agentCall(r *http.Request) bool {
	a := strings.TrimSpace(r.Header.Get("Authorization"))
	if a == "" {
		return false
	}
	scheme, _, _ := strings.Cut(a, " ")
	return !strings.EqualFold(scheme, "Basic")
}

// settingsUI is s.ui for a page form that changes settings: a request sent
// with a token is refused (403, msgAgentsCantChangeSettings) before
// anything else, so an agent is told why, rather than to sign in; every
// other request goes through s.ui (the sign-in cookie and a same-origin
// request). Reading stays as it is. updateHeld refuses the same requests
// again (heldBy.agent), so a route that misses this wrapper still saves
// nothing.
func (s *Server) settingsUI(h http.HandlerFunc) http.Handler {
	ui := s.ui(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && agentCall(r) {
			http.Error(w, msgAgentsCantChangeSettings, http.StatusForbidden)
			return
		}
		ui.ServeHTTP(w, r)
	})
}

// levelTarget is a level a person asks to change, with what checking it
// needs: for an organization or a project, the owner's login and account
// ID and one of its repositories (owner/name) the code host is asked
// through; for a repository, the repository.
type levelTarget struct {
	Kind    levels.Kind
	Owner   string
	OwnerID int64
	Repo    string
	// Host and OwnerKey are the code account (its host and owner ID as
	// stored) whose organization the level is in, and ProjectID the
	// project at a project's level: for the check through the
	// organization (orgWideEdit). Without them the code account counts
	// alone, as before organizations were made in Mergepace.
	Host, OwnerKey string
	ProjectID      string
}

// levelEdit is canEditLevel's answer. Why is what the page shows where
// the controls would be ("" when OK); URL goes with it ("How ↗" to
// accept "Members: read"; "" when none). Failed: the check couldn't be
// made just now (refused all the same), so a change answers 503.
type levelEdit struct {
	OK     bool
	Why    string
	URL    string
	Failed bool
}

// canEditLevel says whether the person on r may change level t:
// values, locks, unlocks, restores and, for an organization, making,
// renaming and deleting projects and moving repositories. fresh asks the
// code host again (every change); pages may use an answer up to permTTL
// old. It fails closed: a token, a level it doesn't know, a missing owner
// ID or repository, or a check that fails is no.
//
//   - the server: nobody on the pages (its file);
//   - a repository: as today (editAccess: anyone without sign-in, else
//     the repository's admins), still under the locks above it;
//   - an organization or a project: off without sign-in with GitHub
//     (levelsNeedSignInText); else the owner's admins (isOwnerAdmin).
func (s *Server) canEditLevel(ctx context.Context, r *http.Request, t levelTarget, fresh bool) levelEdit {
	if agentCall(r) {
		return levelEdit{Why: msgAgentsCantChangeSettings}
	}
	switch t.Kind {
	case levels.Server:
		return levelEdit{Why: serverLevelText}
	case levels.Repo:
		if !validRepo(t.Repo) {
			return levelEdit{Why: levelUnknownText}
		}
		ok, err := s.editAccess(ctx, r, t.Repo, fresh)
		switch {
		case err != nil:
			return levelEdit{Why: accessProblem(err), Failed: true}
		case !ok:
			return levelEdit{Why: repoAdminsOnlyText}
		}
		return levelEdit{OK: true}
	case levels.Org, levels.Group:
		return s.canEditOwnerLevel(ctx, r, t, fresh)
	}
	return levelEdit{Why: levelUnknownText}
}

// canEditOwnerLevel is canEditLevel for an organization or a project.
func (s *Server) canEditOwnerLevel(ctx context.Context, r *http.Request, t levelTarget, fresh bool) levelEdit {
	if s.Auth == nil {
		// Sign-in off or the web password: nobody can be checked as the
		// owner's admin. What is saved there keeps applying.
		return levelEdit{Why: levelsNeedSignInText}
	}
	if s.companyUser(r) != nil {
		// A session signed in only with a company changes nothing here
		// (#5376): signing in with GitHub is what lets someone change
		// these, not trying again later.
		return levelEdit{Why: signInToChangeText}
	}
	u := s.Auth.Current(r)
	if !onMainHost(s, t.Host) {
		if u == nil || u.ID <= 0 {
			return levelEdit{Why: signInToChangeText}
		}
		yes, checking, err := ownsElsewhereKnown(ctx, s, r, t.Host, t.OwnerKey, fresh)
		if err != nil {
			return levelEdit{Why: accessCheckFailed, Failed: true}
		}
		if checking {
			return levelEdit{Why: stillCheckingHostText}
		}
		return s.orgWideEdit(ctx, r, u, t, yes, fresh)
	}
	owner, _, _ := strings.Cut(t.Repo, "/")
	if t.OwnerID <= 0 || !validRepo(t.Repo) || !strings.EqualFold(owner, t.Owner) {
		return levelEdit{Why: levelUnknownText}
	}
	if u == nil || u.ID <= 0 {
		return levelEdit{Why: signInToChangeText}
	}
	yes, err := s.isOwnerAdmin(ctx, u.ID, u.Login, t.OwnerID, t.Repo, fresh)
	switch {
	case errors.Is(err, errNoMembersRead):
		var e noMembersReadError
		errors.As(err, &e)
		link := e.url
		if link == "" {
			link = s.noMembersReadView(t.Repo, err).MembersURL
		}
		return levelEdit{Why: noMembersReadText(t.Owner), URL: link}
	case err != nil:
		return levelEdit{Why: accessCheckFailed, Failed: true}
	}
	return s.orgWideEdit(ctx, r, u, t, yes, fresh)
}

// ---- Through the organization (docs/design/orgs, "Roles"; #5093) ----
//
// A workspace may hold several code accounts, on
// any host, and a change at it or at one of its projects reaches every
// repository below. Anything a person may do with canEditLevel there can
// make rules looser ("same as looser" in the access design), so it needs
// admin from its host on every repository it applies to, read fresh for
// a change (workspaces.MayLoosen): owning a repository's code account counts
// as admin on all of it, with one read per code account, so a person who
// owns the only code account (every organization moved from today's
// data) is asked once, as before. At an organization or a project with
// no repository yet, its Owner (its maker, or an owner of a linked code
// account) may. Stricter changes follow the roles (settingsAccess).

// maxOrgListed is the most code accounts orgWideEdit reads through: a
// change at an organization with more is refused, unless its only code
// account is the one the page names and the person owns it (fail
// closed).
const maxOrgListed = 20

// workspacesStoreOf is db's organizations' store (store.DB, under keptChains),
// if it has one.
func workspacesStoreOf(db LevelsStore) (workspaces.Store, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	o, ok := db.(workspaces.Store)
	return o, ok
}

// onMainHost is whether host, as a code account's or a repository's record
// names it, is the one people sign in with here ("" is a record from before
// hosts were kept: the main one). The IDs of any other host are other
// people's and accounts', so they are never compared with a main host's.
// GitHub's own name is always a main host's: the server's file can't list it
// as another host.
func onMainHost(s *Server, host string) bool {
	return host == "" || host == github.PublicHost || s.GitHub != nil && host == s.GitHub.Host()
}

// ownsElsewhere is whether the person signed in on r owns the code account
// ownerID on host, a host other than the main one: asked of that host with
// their own sign-in there (groupconnect.Handler.Owns). Someone who isn't
// signed in with it owns nothing.
func ownsElsewhere(ctx context.Context, s *Server, r *http.Request, host, ownerID string, fresh bool) (bool, error) {
	yes, _, err := ownsElsewhereKnown(ctx, s, r, host, ownerID, fresh)
	return yes, err
}

// ownsElsewhereKnown is ownsElsewhere that also says checking: with fresh
// false it only uses the kept answer and never waits for the other host; a
// missing or old one is read again behind the page (one read for many
// visits), and with none kept yet the person counts as no owner for now
// (checking true). With fresh true the host is asked right now, and one
// that can't answer is refused.
func ownsElsewhereKnown(ctx context.Context, s *Server, r *http.Request, host, ownerID string, fresh bool) (yes, checking bool, err error) {
	if s.Auth == nil {
		return false, false, nil
	}
	g := s.MoreSignIns.Groups
	session := s.Auth.SessionHash(r)
	if !fresh {
		yes, known, stale := g.Kept(session, host, ownerID)
		if !known || stale {
			g.Refresh(s.goBackground, session, host, ownerID, ownsElsewhereWait)
		}
		return yes, !known, nil
	}
	ctx, cancel := context.WithTimeout(ctx, ownsElsewhereWait)
	defer cancel()
	yes, err = g.Owns(ctx, session, host, ownerID, true)
	if err != nil {
		s.Log.Warn("workspace: couldn't ask a code host who owns an account; refused", "host", host, "err", err)
	}
	return yes, false, err
}

// stillCheckingHostText is what a page says while another code host's
// answer is being read behind it.
const stillCheckingHostText = "Still checking with the other code host. Reload this page in a moment."

// ownsElsewhereWait is how long another code host has to say who owns an
// account; after it, the answer is no.
const ownsElsewhereWait = 5 * time.Second

// webHostRoles is workspaces.HostRoles for the person signed in on r. On the
// main host a code account's owners are read by isOwnerAdmin, asked through
// one of its repositories (via); on another, by ownsElsewhere. A
// repository's admins are read by editAccess, on the main host only. One
// that can't be asked about is no role (fail closed). known holds answers
// already read in this request.
type webHostRoles struct {
	s     *Server
	r     *http.Request
	u     *auth.User
	via   map[workspaces.Account]string
	known map[workspaces.Account]bool
}

func accountKey(a workspaces.Account) workspaces.Account {
	return workspaces.Account{Host: a.Host, OwnerID: a.OwnerID}
}

func (h webHostRoles) AccountRole(ctx context.Context, a workspaces.Account, _ workspaces.Person, fresh bool) (codehost.Role, error) {
	k := accountKey(a)
	if yes, ok := h.known[k]; ok {
		if yes {
			return codehost.RoleOwner, nil
		}
		return codehost.RoleNone, nil
	}
	yes, asked, err := h.owns(ctx, a, h.via[k], fresh)
	if err != nil || !asked {
		return codehost.RoleNone, err
	}
	h.known[k] = yes
	if yes {
		return codehost.RoleOwner, nil
	}
	return codehost.RoleNone, nil
}

// owns asks a's own host whether the person owns a; asked is false when
// there is nothing to ask it through.
func (h webHostRoles) owns(ctx context.Context, a workspaces.Account, repo string, fresh bool) (yes, asked bool, err error) {
	if !onMainHost(h.s, a.Host) {
		yes, err = ownsElsewhere(ctx, h.s, h.r, a.Host, a.OwnerID, fresh)
		return yes, err == nil, err
	}
	id, err := strconv.ParseInt(a.OwnerID, 10, 64)
	if err != nil || id <= 0 || repo == "" {
		return false, false, nil
	}
	yes, err = h.s.isOwnerAdmin(ctx, h.u.ID, h.u.Login, id, repo, fresh)
	return yes, err == nil, err
}

func (h webHostRoles) RepoRole(ctx context.Context, r workspaces.Repo, _ workspaces.Person, fresh bool) (codehost.Role, error) {
	if !onMainHost(h.s, r.Account.Host) || !validRepo(r.Path) {
		return codehost.RoleNone, nil
	}
	ok, err := h.s.editAccess(ctx, h.r, r.Path, fresh)
	switch {
	case err != nil:
		return codehost.RoleNone, err
	case ok:
		return codehost.RoleAdmin, nil
	}
	return codehost.RoleNone, nil
}

// orgWideEdit is canEditOwnerLevel's answer through the organization the
// level is in, for the person u, who is (ownsTarget) or isn't admin of
// the code account t names. Without the organizations' store or t's
// code account (Host, OwnerKey), or for a code account linked to no
// organization, that code account counts alone, as before.
func (s *Server) orgWideEdit(ctx context.Context, r *http.Request, u *auth.User, t levelTarget, ownsTarget, fresh bool) levelEdit {
	only := levelEdit{Why: fmt.Sprintf(ownerAdminsOnlyText, t.Owner, hostName)}
	alone := func() levelEdit {
		if ownsTarget {
			return levelEdit{OK: true}
		}
		return only
	}
	ostore, ok := workspacesStoreOf(s.levelsStore())
	if !ok || t.Host == "" || t.OwnerKey == "" {
		return alone()
	}
	svc := workspaces.Service{Store: ostore}
	o, linked, err := svc.ForRepo(ctx, t.Host, t.OwnerKey)
	switch {
	case err != nil:
		s.Log.Warn("organization: couldn't read the code account's organization; refused", "err", err)
		return levelEdit{Why: accessCheckFailed, Failed: true}
	case !linked:
		return alone()
	}
	target := workspaces.Account{Host: t.Host, OwnerID: t.OwnerKey, Login: t.Owner}
	h := webHostRoles{s: s, r: r, u: u,
		via:   map[workspaces.Account]string{accountKey(target): t.Repo},
		known: map[workspaces.Account]bool{accountKey(target): ownsTarget}}
	var repos []workspaces.Repo
	switch t.Kind {
	case levels.Org:
		accounts, err := svc.Accounts(ctx, o.ID)
		if err != nil {
			s.Log.Warn("organization: couldn't list its code accounts; refused", "err", err)
			return levelEdit{Why: accessCheckFailed, Failed: true}
		}
		if ownsTarget && len(accounts) == 1 && accountKey(accounts[0]) == accountKey(target) {
			// Its only code account, owned: every repository is covered.
			return levelEdit{OK: true}
		}
		if len(accounts) > maxOrgListed {
			return levelEdit{Why: workspaces.ErrTooManyRepos.Error()}
		}
		repos = s.orgLevelRepos(ctx, accounts, target, t.Repo, h.via)
	case levels.Group:
		pdb, ok := projectsStoreOf(s.levelsStore())
		if !ok || t.ProjectID == "" {
			return alone()
		}
		list, err := pdb.ProjectRepos(ctx, t.ProjectID)
		if err != nil {
			s.Log.Warn("project: couldn't list its repositories; refused", "err", err)
			return levelEdit{Why: accessCheckFailed, Failed: true}
		}
		for _, sr := range list {
			a := workspaces.Account{Host: sr.Host, OwnerID: sr.OwnerID, Login: sr.OwnerLogin}
			if _, ok := h.via[accountKey(a)]; !ok {
				h.via[accountKey(a)] = sr.Name
			}
			repos = append(repos, workspaces.Repo{Account: a, ID: sr.RepoID, Path: sr.Name})
		}
	default:
		return levelEdit{Why: levelUnknownText}
	}
	who := workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}
	role := access.None
	if ownsTarget || workspaces.IsMaker(o, who) {
		role = access.Owner
	}
	err = workspaces.MayLoosen(ctx, repos, role, who, h)
	var na *workspaces.NotAdminError
	switch {
	case err == nil:
		return levelEdit{OK: true}
	case errors.As(err, &na), errors.Is(err, workspaces.ErrTooManyRepos):
		return levelEdit{Why: err.Error()}
	}
	return only
}

// orgLevelRepos is the repositories an organization's level applies to, for
// orgWideEdit: for each code account linked to it, its repositories in
// the GitHub App's list (the repositories this server serves), recording
// one of each for asking who owns the code account (via); repo, the one
// the page names, is target's at least. A code account whose
// repositories can't be listed (another host, no App, a list that can't
// be read) stands as one repository nobody can be read as admin of,
// named "the repositories of <login>", so the check fails closed and
// names it.
func (s *Server) orgLevelRepos(ctx context.Context, accounts []workspaces.Account, target workspaces.Account, repo string, via map[workspaces.Account]string) []workspaces.Repo {
	var installed []string
	listed := false
	if s.App != nil {
		all, err := s.App.InstalledRepos(ctx)
		if err != nil {
			s.Log.Warn("organization: couldn't list the app's repositories", "err", err)
		} else {
			installed, listed = all, true
		}
	}
	var out []workspaces.Repo
	for _, a := range accounts {
		k := accountKey(a)
		isTarget := k == accountKey(target)
		if a.Login == "" && isTarget {
			a.Login = target.Login
		}
		if !listed || a.Host != target.Host || a.Login == "" {
			if isTarget && validRepo(repo) && !listed {
				out = append(out, workspaces.Repo{Account: a, Path: repo})
				continue
			}
			out = append(out, workspaces.Repo{Account: a, Path: "the repositories of " + cmp.Or(a.Login, a.Host+" "+a.OwnerID)})
			continue
		}
		n := 0
		for _, full := range installed {
			if o, _, _ := strings.Cut(full, "/"); strings.EqualFold(o, a.Login) {
				if _, ok := via[k]; !ok {
					via[k] = full
				}
				out = append(out, workspaces.Repo{Account: a, Path: full})
				n++
			}
		}
		if n == 0 && isTarget && validRepo(repo) {
			out = append(out, workspaces.Repo{Account: a, Path: repo})
		}
	}
	return out
}

// mayEditLevel is canEditLevel for making a change: asked fresh, and only
// from a person's web sign-in. With sign-in, a session the database
// confirms (s.Auth.Check, as s.ui does for every form); the request's
// origin is checked by s.ui (sameOrigin) before a handler runs.
func (s *Server) mayEditLevel(ctx context.Context, r *http.Request, t levelTarget) levelEdit {
	if agentCall(r) {
		return levelEdit{Why: msgAgentsCantChangeSettings}
	}
	if s.Auth != nil {
		if u, _ := s.Auth.Check(r); u == nil {
			return levelEdit{Why: signInToChangeText}
		}
	}
	return s.canEditLevel(ctx, r, t, true)
}

// levelRepos is the repositories of an organization or a project (repos)
// that the person on r can see, for its pages and totals: with sign-in,
// those in myRepos; without, everyone who got past the web password sees
// every one (as canSee). Empty means the level's pages don't show to them.
// A list that can't be read is empty (fail closed).
func (s *Server) levelRepos(r *http.Request, repos []string) []string {
	if s.Auth == nil {
		return slices.Clone(repos)
	}
	mine := map[string]bool{}
	for _, m := range s.myReposNow(r) {
		mine[strings.ToLower(m)] = true
	}
	var out []string
	for _, repo := range repos {
		if mine[strings.ToLower(repo)] {
			out = append(out, repo)
		}
	}
	return out
}

// ---- Roles given in Mergepace (docs/design/access, "What each source
// allows"; #4366) ----
//
// A grant at an organization or a project reaches down to its projects and
// repositories. On the settings API an Admin grant makes a setting with a
// stricter direction stricter (its value, a lock, "Use the [parent]
// value", a restore), only when Mergepace can show, exactly, that no
// repository below gets looser (grantValueCheck, grantLockCheck). Anything
// else still needs the code host role, as before; a Viewer or Member grant
// changes nothing, so the level stays read-only to them.
//
// Grants count only for a person's own web sign-in with a Mergepace
// account, never for a token, and only through the one access check
// (internal/access), read from the database on every change. Pages and
// every other change keep canEditLevel's answer: the code host role.

// Sentences of grant refusals; each %s is who has the code host role
// (codeHostRoleWho).
const (
	grantNeedsRoleText  = "Only %s can make this change."
	grantUnsureText     = "Mergepace can't tell whether these rules are stricter. Only %s can save them."
	grantLooserText     = "This change makes %s looser, so only %s can make it."
	grantLockLooserText = "Locking this makes %s looser: %s. Only %s can make this change."
	// grantLockNames is the most lower levels a lock's refusal names.
	grantLockNames = 5
)

// grantUser is the person on r as grants count them: their own web
// sign-in (fresh: a session the database confirms, as for every change)
// with a code host account ID and a Mergepace account, on a server with
// sign-in with GitHub and the grants' store. nil when no grant can count.
func (s *Server) grantUser(r *http.Request, fresh bool) *auth.User {
	if agentCall(r) || s.Auth == nil || s.People == nil {
		return nil
	}
	u := s.Auth.Current(r)
	if fresh {
		u, _ = s.Auth.Check(r)
	}
	if u == nil || u.ID <= 0 || u.AccountID <= 0 {
		return nil
	}
	return u
}

// orgRoleSource is the access check's code host source for grantCan:
// the code host role at the level was already asked by the edit check,
// so here only the roles a workspace adds count
// (docs/design/orgs, "Roles"): its maker, and an owner of any of its
// linked code accounts on its host, is Owner there. A level whose
// organization can't be read gives no role (and grants still count).
type orgRoleSource struct {
	s *Server
	r *http.Request
	u *auth.User
	// via is a repository of the level's code account (owner/name) to ask
	// its owners through; "" when none is known.
	via string
}

func (o orgRoleSource) Role(ctx context.Context, _ access.Who, level access.Level, fresh bool) (access.Role, error) {
	if level.Kind != access.Organization {
		return access.None, nil
	}
	i := strings.LastIndexByte(level.ID, ':')
	ostore, ok := workspacesStoreOf(o.s.levelsStore())
	if i <= 0 || i == len(level.ID)-1 || !ok {
		return access.None, nil
	}
	svc := workspaces.Service{Store: ostore}
	org, linked, err := svc.ForRepo(ctx, level.ID[:i], level.ID[i+1:])
	if err != nil || !linked {
		return access.None, nil
	}
	who := workspaces.Person{ID: strconv.FormatInt(o.u.ID, 10), Login: o.u.Login}
	if workspaces.IsMaker(org, who) {
		return access.Owner, nil
	}
	accounts, err := svc.Accounts(ctx, org.ID)
	if err != nil || len(accounts) > maxOrgListed {
		return access.None, nil
	}
	target := workspaces.Account{Host: level.ID[:i], OwnerID: level.ID[i+1:]}
	h := webHostRoles{s: o.s, r: o.r, u: o.u, via: map[workspaces.Account]string{}, known: map[workspaces.Account]bool{}}
	if validRepo(o.via) {
		h.via[target] = o.via
	}
	if len(accounts) > 1 {
		// Only for one repository of each other code account to ask
		// through.
		o.s.orgLevelRepos(ctx, accounts, target, o.via, h.via)
	}
	return workspaces.Role(ctx, org, accounts, nil, who, h, fresh), nil
}

// grantCan is whether the person on r may do action at level through a
// grant alone, or a role a workspace gives
// (orgRoleSource; via is a repository of the level's code account to ask
// its owners through): the one access check, the grants read from the
// database, the session confirmed for an action that writes. Grants count
// only as grantUser says; the organization's roles for a person's own web
// sign-in with a code host account. It fails closed: no such person, or a
// level the check doesn't know, is no; a read that fails is its error.
func (s *Server) grantCan(ctx context.Context, r *http.Request, level access.Level, action access.Action, via string) (bool, error) {
	check := access.Checker{Requires: s.CompanyRequired}
	u := s.grantUser(r, action.Writes())
	if u != nil {
		check = grantChecker(s.People, u, s.CompanyRequired)
	} else if u = s.orgRoleUser(r, action.Writes()); u == nil {
		return s.companyCan(ctx, r, level, action)
	}
	check.Roles = orgRoleSource{s: s, r: r, u: u, via: via}
	who := access.Who{Login: u.Login, AccountID: u.ID, Via: access.ViaWeb, Session: s.grantSession(ctx, u, orgOfLevel(level))}
	ok, why := check.Can(ctx, who, action, level)
	if !ok && why.Reason == access.NotAnswered {
		return false, why.Err
	}
	return ok, nil
}

// ---- A session signed in only with a company (docs/design/access, "An
// organization's provider vouches only for that organization"; #5376) ----
//
// Such a session has no code host sign-in: no GitHub token, no code host
// role and no repository list. It opens its own organization's levels
// through the organization's saved record (orgs) and the grants there, to
// read them (See); changing anything, and every action only a code host
// role allows, stays refused here.

// companyUser is the person on r when their web session was signed in only
// through an organization's own sign-in (a Mergepace account, no code host
// sign-in), on a server with the grants' store. nil for a token, a session
// with GitHub, or anyone else.
func (s *Server) companyUser(r *http.Request) *auth.User {
	if agentCall(r) || s.Auth == nil || s.People == nil {
		return nil
	}
	u := s.Auth.Account(r)
	if u == nil || u.ID > 0 || u.AccountID <= 0 || u.Session == nil || u.Session.CodeHost {
		return nil
	}
	return u
}

// companyAccounts is the code accounts of the organization (orgs record)
// org, when u signed in through that organization's own sign-in; none
// otherwise, and none when the organization has more than maxOrgListed
// (fail closed).
func (s *Server) companyAccounts(ctx context.Context, svc workspaces.Service, u *auth.User, orgID string) []workspaces.Account {
	if !slices.ContainsFunc(u.Session.SignIns, func(si access.SignIn) bool {
		return si.Provider != "" && si.Org.Kind == access.Organization && si.Org.ID == orgID
	}) {
		return nil
	}
	accounts, err := svc.Accounts(ctx, orgID)
	if err != nil {
		s.Log.Warn("company sign-in: couldn't list the organization's code accounts", "err", err)
		return nil
	}
	if len(accounts) > maxOrgListed {
		return nil
	}
	return accounts
}

// companyAccount is the first code account, of the organizations u signed
// in through, that accept takes. A read that fails is none.
func (s *Server) companyAccount(ctx context.Context, u *auth.User, accept func(workspaces.Account) bool) (workspaces.Account, bool) {
	ostore, ok := workspacesStoreOf(s.levelsStore())
	if !ok {
		return workspaces.Account{}, false
	}
	svc := workspaces.Service{Store: ostore, Now: s.Now}
	seen := map[string]bool{}
	for i, si := range u.Session.SignIns {
		if i >= access.MaxSignIns {
			break
		}
		id := si.Org.ID
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		for _, a := range s.companyAccounts(ctx, svc, u, id) {
			if accept(a) {
				return a, true
			}
		}
	}
	return workspaces.Account{}, false
}

// companyCan is grantCan for a session signed in only with a company: it
// reads (an action that doesn't write) through the account's grants at the
// organization the sign-in vouches for, and nothing else. The organization
// is read from the saved record of the level's code account; its sign-ins
// are named by that code account's key, as grants are, only when they are
// through that organization. No code host role is asked.
func (s *Server) companyCan(ctx context.Context, r *http.Request, level access.Level, action access.Action) (bool, error) {
	u := s.companyUser(r)
	if u == nil || action.Writes() {
		return false, nil
	}
	scoped := s.companyScope(ctx, u, orgOfLevel(level))
	if scoped == nil {
		return false, nil
	}
	check := grantChecker(s.People, scoped, s.CompanyRequired)
	ok, why := check.Can(ctx, scoped.Who(), action, level)
	if !ok && why.Reason == access.NotAnswered {
		return false, why.Err
	}
	return ok, nil
}

// orgOfLevel is the organization level a level is in (itself for one).
func orgOfLevel(level access.Level) access.Level {
	if n := len(level.Within); n > 0 {
		return level.Within[n-1]
	}
	return level
}

// grantSession is the session of u, signed in with the code host, as the
// access check reads it at organization level org: its sign-ins through
// that organization's own sign-in, named as org is (by the organization's
// ID in Mergepace, or by its code account's key: companyScope), so
// "Require this sign-in" and group grants see them; sign-ins through any
// other organization are left out. nil (a code host sign-in alone) when u
// has no other sign-in, or none through org.
func (s *Server) grantSession(ctx context.Context, u *auth.User, org access.Level) *access.Session {
	if u.Session == nil || len(u.Session.SignIns) == 0 {
		return nil
	}
	var signIns []access.SignIn
	for _, si := range u.Session.SignIns {
		if si.Provider != "" && si.Org.Kind == access.Organization && si.Org.ID != "" && si.Org.ID == org.ID {
			signIns = append(signIns, si)
		}
	}
	if scoped := s.companyScope(ctx, u, org); scoped != nil {
		signIns = append(signIns, scoped.Session.SignIns...)
	}
	if len(signIns) == 0 {
		return nil
	}
	if len(signIns) > access.MaxSignIns {
		signIns = signIns[:access.MaxSignIns]
	}
	return &access.Session{SignIns: signIns, CodeHost: true}
}

// companyScope is u as the access check names a company-only session at
// the organization level org (its key is a code account's, as grants name
// it): u with its sign-ins through that code account's organization
// (orgs record) named by org's key, nil when the level's code account is
// linked to no organization u signed in through, or can't be read (fail
// closed).
func (s *Server) companyScope(ctx context.Context, u *auth.User, org access.Level) *auth.User {
	i := strings.LastIndexByte(org.ID, ':')
	ostore, ok := workspacesStoreOf(s.levelsStore())
	if org.Kind != access.Organization || i <= 0 || i == len(org.ID)-1 || !ok {
		return nil
	}
	svc := workspaces.Service{Store: ostore, Now: s.Now}
	o, linked, err := svc.ForRepo(ctx, org.ID[:i], org.ID[i+1:])
	if err != nil {
		s.Log.Warn("company sign-in: couldn't read the organization of the code account", "err", err)
		return nil
	}
	if !linked {
		return nil
	}
	return companyScoped(u, o.ID, s.companyAccounts(ctx, svc, u, o.ID))
}

// companyScoped is u with the sign-ins through the organization orgID named
// by each of its code accounts' keys (how its levels are named in grants).
// Sign-ins through any other organization are left out: they vouch for
// nothing here. nil when there is none.
func companyScoped(u *auth.User, orgID string, accounts []workspaces.Account) *auth.User {
	var signIns []access.SignIn
	for _, si := range u.Session.SignIns {
		if si.Provider == "" || si.Org.Kind != access.Organization || si.Org.ID != orgID {
			continue
		}
		for _, a := range accounts {
			c := si
			c.Org = access.Org(store.OrgKey(a.Host, a.OwnerID), a.Login)
			signIns = append(signIns, c)
		}
	}
	if len(signIns) == 0 {
		return nil
	}
	if len(signIns) > access.MaxSignIns {
		signIns = signIns[:access.MaxSignIns]
	}
	c := *u
	c.Session = &access.Session{SignIns: signIns}
	return &c
}

// orgRoleUser is the person on r as an organization's roles count them:
// their own web sign-in (fresh: a session the database confirms) with a
// code host account ID, on a server with sign-in with GitHub. nil for a
// token or anyone else.
func (s *Server) orgRoleUser(r *http.Request, fresh bool) *auth.User {
	if agentCall(r) || s.Auth == nil {
		return nil
	}
	u := s.Auth.Current(r)
	if fresh {
		u, _ = s.Auth.Check(r)
	}
	if u == nil || u.ID <= 0 {
		return nil
	}
	return u
}

// grantLevel is c's level for the access check, with the levels above it
// whose grants reach it: an organization, a project in its organization,
// or a repository in its project (if any) and its organization. ok is
// false when the organization's key or login isn't known (no grant counts).
func grantLevel(c *levelCall) (access.Level, bool) {
	orgID, login := "", c.target.Owner
	if c.chain.Org != nil {
		orgID = c.chain.Org.Level.Ref.ID
	}
	switch {
	case orgID != "":
	case c.orgHost != "" && c.orgOwnerID != "":
		orgID = store.OrgKey(c.orgHost, c.orgOwnerID)
	case c.sr.Host != "" && c.sr.OwnerID != "":
		orgID = store.OrgKey(c.sr.Host, c.sr.OwnerID)
	}
	if c.ref.Kind == levels.Repo {
		login, _, _ = strings.Cut(c.repo, "/")
	}
	if orgID == "" || login == "" {
		return access.Level{}, false
	}
	org := access.Org(orgID, login)
	switch c.ref.Kind {
	case levels.Org:
		return org, true
	case levels.Group:
		return access.ProjectIn(c.ref.ID, cmp.Or(c.ref.Name, c.ref.ID), org), true
	case levels.Repo:
		var above []access.Level
		if p := c.chain.Project; p != nil && p.ID != "" {
			ref := p.Ref()
			above = append(above, access.Level{Kind: access.Project, ID: ref.ID, Name: cmp.Or(ref.Name, ref.ID)})
		}
		return access.Repo(c.repo).In(append(above, org)...), true
	}
	return access.Level{}, false
}

// settingsAccess is mayEditLevel for a change of settings (a value, "Use
// the [parent] value", a lock or a restore), on the API and on the pages:
// the code host role as always (grant false), or else an Admin grant at
// the level or above (grant true, ed.OK), which allows only a change that
// is stricter on every repository below: the caller then checks it
// (grantValueCheck, grantLockCheck) before saving. Otherwise ed is the
// edit check's refusal; a grants read that fails is a refusal too (fail
// closed).
func (s *Server) settingsAccess(ctx context.Context, r *http.Request, c *levelCall) (grant bool, ed levelEdit) {
	ed = s.mayEditLevel(ctx, r, c.target)
	if ed.OK {
		return false, ed
	}
	if level, known := grantLevel(c); known && c.target.Kind != levels.Server {
		yes, err := s.grantCan(ctx, r, level, access.TightenSettings, c.target.Repo)
		switch {
		case err != nil:
			s.Log.Warn("settings: couldn't read the roles given in Mergepace", "level", c.ref.Kind, "err", err)
			return false, levelEdit{Why: levelReadFailedText, Failed: true}
		case yes:
			s.noteCodeAccounts(ctx, c)
			return true, levelEdit{OK: true}
		}
	}
	return false, ed
}

// mayChangeSettings is settingsAccess for the settings API: it answers the
// call itself with the refusal (ok false).
func (s *Server) mayChangeSettings(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall) (grant, ok bool) {
	grant, ed := s.settingsAccess(ctx, r, c)
	if !ed.OK {
		writeEditRefused(w, ed)
		return false, false
	}
	return grant, true
}

// grantPageText is what a level's page says where the controls are for a
// person whose only role that changes settings here is an Admin grant;
// %s is codeHostRoleWho.
const grantPageText = "You can make these rules stricter. Making them looser needs %s."

// stricterByGrant is whether the page offers Change to the person on r
// only through an Admin grant at c's level or above (the code host role
// already said no): rows with a stricter direction, each change checked
// again when it is saved (settingsAccess). A grants read that fails is no.
func (s *Server) stricterByGrant(ctx context.Context, r *http.Request, c *levelCall) bool {
	level, known := grantLevel(c)
	if !known || c.target.Kind == levels.Server {
		return false
	}
	yes, err := s.grantCan(ctx, r, level, access.TightenSettings, c.target.Repo)
	if err != nil {
		s.Log.Warn("level page: couldn't read the roles given in Mergepace", "level", c.ref.Kind, "err", err)
		return false
	}
	if yes {
		s.noteCodeAccounts(ctx, c)
	}
	return yes
}

// seenByGrant is whether the person on r has a role given in Mergepace
// (any: Viewer and up) at c's level or above, so they see it read-only
// though they can open none of its repositories on the code host. A
// grants read that fails is no.
func (s *Server) seenByGrant(ctx context.Context, r *http.Request, c *levelCall) bool {
	level, known := grantLevel(c)
	if !known {
		return false
	}
	yes, err := s.grantCan(ctx, r, level, access.See, c.target.Repo)
	if err != nil {
		s.Log.Warn("level: couldn't read the roles given in Mergepace", "level", c.ref.Kind, "err", err)
		return false
	}
	return yes
}

// appOwnerRepos is owner's repositories in the GitHub App's list (every
// owner's when owner is ""), for a person whose grants may count
// (grantUser) though they can open none of them on the code host: what
// they see is decided by their grant (seenByGrant) once the level is
// read. nil without the App, for anyone else, or when the list can't be
// read (fail closed).
func (s *Server) appOwnerRepos(ctx context.Context, r *http.Request, owner string) []string {
	if s.App == nil || s.grantUser(r, false) == nil {
		return nil
	}
	all, err := s.App.InstalledRepos(ctx)
	if err != nil {
		s.Log.Warn("level: couldn't list the app's repositories", "owner", owner, "err", err)
		return nil
	}
	var out []string
	for _, repo := range all {
		if o, _, _ := strings.Cut(repo, "/"); owner == "" || strings.EqualFold(o, owner) {
			out = append(out, repo)
		}
	}
	return out
}

// codeHostRoleWho is who has the code host role a change a grant can't make
// needs: the code host's owners of the organization, for an organization
// or a project; the repository's admins, for a repository.
//
// With several code accounts linked to the organization, one owner of one
// of them isn't enough (docs/design/orgs, "The organization's page"): it
// is an admin of every repository the change applies to
// (c.severalAccounts).
func codeHostRoleWho(c *levelCall) string {
	if c.ref.Kind == levels.Repo {
		return fmt.Sprintf("an admin of %s on %s", c.repo, hostName)
	}
	if c.severalAccounts {
		return "an admin of every repository it applies to"
	}
	return fmt.Sprintf("an owner of %s on %s", c.target.Owner, hostName)
}

// noteCodeAccounts sets c.severalAccounts for an organization's or a
// project's level: whether the organization has more than one code
// account linked. A read that fails counts as several (the stricter
// sentence, fail closed). One account, or no organizations' store, leaves
// the sentence as it was.
func (s *Server) noteCodeAccounts(ctx context.Context, c *levelCall) {
	if c.ref.Kind == levels.Repo || c.orgHost == "" || c.orgOwnerID == "" {
		return
	}
	ostore, ok := workspacesStoreOf(s.levelsStore())
	if !ok {
		return
	}
	o, linked, err := ostore.WorkspaceOfAccount(ctx, c.orgHost, c.orgOwnerID)
	if err != nil {
		s.Log.Warn("organization: couldn't read the code account's organization", "err", err)
		c.severalAccounts = true
		return
	}
	if !linked {
		return
	}
	accounts, err := ostore.WorkspaceAccounts(ctx, o.ID)
	if err != nil {
		s.Log.Warn("organization: couldn't list its code accounts", "err", err)
		c.severalAccounts = true
		return
	}
	c.severalAccounts = len(accounts) > 1
}

// grantProblem is a grant's refusal: 403 with text, each %s filled in.
func grantProblem(text string, args ...any) *levelProblem {
	return &levelProblem{code: http.StatusForbidden, detail: fmt.Sprintf(text, args...)}
}

// grantSetting is whether a grant may make d stricter at all: a setting
// with a stricter direction, but never trusted reviewer accounts or which
// pull requests come from agents, which steer merges (docs/design/access,
// "Every action … on trusted reviewers, which pull requests come from
// agents").
func grantSetting(d levels.Def) bool {
	return d.CanBeStricter() && d.Setting != levels.Reviewers && d.Setting != levels.AgentDetection
}

// grantCompare compares two values of setting st for a grant: looser is
// whether to is looser than from, and sure whether that is known exactly
// ("Stricter only when sure, for grants"). Merge rules are exact only when
// both read back as the three questions; usage budgets, which add up
// across levels, and a value missing on either side that
// levels.LooserThan can't compare, are never sure.
func grantCompare(st levels.Setting, from, to any) (looser, sure bool) {
	switch st {
	case levels.Merge:
		fp, fok := from.(mergerule.Policy)
		tp, tok := to.(mergerule.Policy)
		if !fok || !tok {
			return true, false
		}
		was, _, wok := mergerule.ReadBack(fp)
		now, _, nok := mergerule.ReadBack(tp)
		if !wok || !nok {
			return true, false
		}
		return len(mergerule.Looser(was, now, "")) > 0, true
	case levels.UsageBudgets:
		return true, false
	}
	if !levels.LooserThan(st, from, to) {
		return false, true
	}
	// LooserThan counts a value it can't use or compare as looser.
	return true, from != nil && to != nil && levels.ValidValue(st, from) && levels.ValidValue(st, to)
}

// grantValueCheck refuses, for a person whose only role at c's level is a
// grant, a change of d's value there (set, "Use the [parent] value" or a
// restore) unless it is stricter on every repository below. A value at a
// level reaches the repositories below it only as the value they inherit,
// as a floor ("only stricter") or under its lock, and in each a value that
// isn't looser leaves none looser; so the value in force at the level and
// the level's own value, before and after, must each compare exactly as
// not looser (grantCompare). nil: the change may be saved.
func (s *Server) grantValueCheck(c *levelCall, d levels.Def, ck *checkedChange) *levelProblem {
	change := ck.change
	who := codeHostRoleWho(c)
	if !grantSetting(d) || (change.Op != store.SetValue && change.Op != store.UseParent) {
		return grantProblem(grantNeedsRoleText, who)
	}
	after, ok := chainWith(c, d, change)
	if !ok {
		return grantProblem(grantNeedsRoleText, who)
	}
	server, _ := s.serverLevel()
	was, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		return grantProblem(grantUnsureText, who)
	}
	now, err := levels.Resolve(after, server)
	if err != nil {
		return grantProblem(grantUnsureText, who)
	}
	type pair struct{ from, to any }
	pairs := []pair{{was.Get(d.Setting).Value, now.Get(d.Setting).Value}}
	ownWas := c.own.Level.Settings[d.Setting].Value
	if ownWas != nil && change.Op == store.SetValue {
		pairs = append(pairs, pair{ownWas, change.Value})
	}
	for _, p := range pairs {
		looser, sure := grantCompare(d.Setting, p.from, p.to)
		switch {
		case !sure:
			return grantProblem(grantUnsureText, who)
		case looser:
			lines, _ := levels.SettingLooser(d.Setting, chainTo(c), after, server)
			return grantLooserProblem(c, lines)
		}
	}
	// Any "Looser:" line the checks or How much's limits made (more agents
	// kept working, a longer claim) is looser too: a grant never confirms
	// one.
	if lines := looserOnce(ck.allLooser(), s.howMuchLooser(c, d, change)); len(lines) > 0 {
		return grantLooserProblem(c, lines)
	}
	return nil
}

// grantLooserProblem is a grant's refusal of a change that makes the
// repositories below looser, with its "Looser:" lines.
func grantLooserProblem(c *levelCall, lines []string) *levelProblem {
	detail := strings.Join(append([]string{fmt.Sprintf(grantLooserText, grantBelow(c.ref.Kind), codeHostRoleWho(c))}, lines...), "\n")
	return &levelProblem{code: http.StatusForbidden, detail: detail, ext: map[string]any{"looser": lines}}
}

// grantBelow is the repositories a change at a level of kind k reaches.
func grantBelow(k levels.Kind) string {
	if k == levels.Repo {
		return "this repository"
	}
	return "the repositories in " + levelThis(k)
}

// grantLockCheck refuses, for a person whose only role at c's level is a
// grant, a lock change unless it is stricter on every repository below:
// unlocking (to open, or from locked to "only stricter") never is;
// "only stricter" only adds a floor; locking hides the values the levels
// below set themselves, so the locked value must compare exactly as not
// looser than each of them (grantCompare), all of them listed and
// readable. A setting a grant can't change (grantSetting) is refused
// whatever the lock. nil: the change may be saved.
func (s *Server) grantLockCheck(c *levelCall, d levels.Def, plan lockPlan) *levelProblem {
	who := codeHostRoleWho(c)
	if !grantSetting(d) {
		return grantProblem(grantNeedsRoleText, who)
	}
	was, now := grantLockRank(ownLock(c, d.Setting)), grantLockRank(plan.to)
	switch {
	case now < was:
		return grantProblem(grantNeedsRoleText, who)
	case now == was || plan.to == levels.Stricter:
		// The same lock is no change (planLock makes it one that saves
		// nothing; the page answers it as unchanged before asking): if that
		// ever changes, this must check it as a lock.
		return nil
	}
	if plan.below.More > 0 || plan.value == nil {
		return grantProblem(grantUnsureText, who)
	}
	var names []string
	for _, b := range plan.below.Values {
		if b.Unreadable {
			return grantProblem(grantUnsureText, who)
		}
		looser, sure := grantCompare(d.Setting, b.Value, plan.value)
		switch {
		case !sure:
			return grantProblem(grantUnsureText, who)
		case looser:
			names = append(names, levelName(b.Level))
		}
	}
	if len(names) == 0 {
		return nil
	}
	n := len(names)
	if n > grantLockNames {
		names = append(names[:grantLockNames], fmt.Sprintf("and %d more", n-grantLockNames))
	}
	return grantProblem(grantLockLooserText, wording.Count(n, "repository", "repositories"), strings.Join(names, ", "), who)
}

// grantLockRank orders locks from the loosest: open, then "only
// stricter", then locked; a lock it doesn't know ranks as locked, so
// leaving it counts as unlocking (fail closed).
func grantLockRank(l levels.Lock) int {
	switch l {
	case "", levels.Open:
		return 0
	case levels.Stricter:
		return 1
	}
	return 2
}
