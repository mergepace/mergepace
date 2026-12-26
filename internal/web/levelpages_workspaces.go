package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/improve"
	"github.com/mergepace/mergepace/internal/wording"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The workspace on its page (#5094;
// docs/design/orgs/README.md, "The organization's page"): its address
// /w/{slug} (the old one redirects for 90 days), and its Settings ›
// Workspace page (#235; docs/design/workspace, "Screens"): its name and
// address, changed in place by its Owner, its connected accounts (Connect
// another account and Disconnect, asked first), its plan, and Delete this
// workspace at the bottom.
// The pages under /w/ read a level through one code account's login
// (levelSpot.owner); workspaceAddress turns the slug into the login of one of
// the organization's code accounts the person can see, and the page
// lists the repositories of every code account linked to it.

// orgTabLinked is Settings › Workspace (/w/{slug}/settings): no tab, the
// app's Settings page for the workspace.
const orgTabLinked = "linked"

// Sentences of the organization's own forms.
const (
	orgOwnerOnlyText     = "Only an owner of this workspace can do this. Ask one of its owners."
	orgDeleteOwnsAllText = "Deleting a workspace deletes the data of each account connected to it, so only someone who owns every one of them on the code host can do it. Ask an owner of each, or disconnect the ones you don't own first."
	orgDeleteTypeText    = "Nothing was deleted: type the workspace's name exactly as it is shown, then press Delete workspace again."
	orgDeleteNoDBText    = "Deleting a workspace needs Mergepace's database, and this server can't delete one. Ask whoever runs it."
	orgChangeFailedText  = "Couldn't save this change. Nothing changed. Try again in 1 minute."
	orgAccountGoneText   = "That account isn't one Mergepace can connect here. Reload the page and pick it again."
)

// workspaceAtKey is the context key of the organization workspaceAddress found at
// the address.
type workspaceAtKey struct{}

// workspaceAddress resolves the first part of an address under /w/: the slug
// of a workspace is turned into the login of one
// of its code accounts the person can see (the pages read the level
// through it), and a slug the organization had before a rename, less
// than 90 days ago, redirects a page to its address now, for someone who
// can see it. Anything else
// (a code account's login, as before organizations had slugs) goes on as
// it is. A failed read goes on as it is too: the page then checks the
// login as before (nothing is shown that the login wouldn't show).
func (s *Server) workspaceAddress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seg, tail, hasTail := strings.Cut(strings.TrimPrefix(r.URL.Path, "/w/"), "/")
		ostore, ok := workspacesStoreOf(s.levelsStore())
		if seg == "" || !ok || !s.levelsOn(r.Context()) || workspaces.CheckSlug(strings.ToLower(seg)) != nil {
			next.ServeHTTP(w, r)
			return
		}
		svc := workspaces.Service{Store: ostore, Now: s.Now}
		o, moved, err := svc.BySlug(r.Context(), seg)
		if err != nil {
			if !errors.Is(err, workspaces.ErrNotFound) {
				s.Log.Warn("organization page: couldn't read the address", "err", err)
			}
			next.ServeHTTP(w, r)
			return
		}
		rest := ""
		if hasTail {
			rest = "/" + tail
		}
		accounts, err := svc.Accounts(r.Context(), o.ID)
		if err != nil {
			s.Log.Warn("organization page: couldn't list its code accounts", "err", err)
			next.ServeHTTP(w, r)
			return
		}
		if len(accounts) == 0 {
			s.noCodeWorkspaceAddress(w, r, next, &levelWorkspace{org: o, svc: svc}, seg, moved, rest)
			return
		}
		// Only for someone who can see it: nobody else learns that the
		// address is an organization's, or where it went.
		login := s.workspaceAnchorIn(r, accounts)
		if login == "" {
			next.ServeHTTP(w, r)
			return
		}
		if (moved || seg != o.Slug) && orgRead(r) {
			// An old slug, or this one in another letter case: one
			// address answers, the other redirects to it.
			workspaceMoved(w, r, o, rest)
			return
		}
		r2 := r.Clone(context.WithValue(r.Context(), workspaceAtKey{}, o))
		r2.URL.Path, r2.URL.RawPath = orgPageOf("", login)+rest, ""
		next.ServeHTTP(w, r2)
	})
}

// workspaceAnchor is the login of the first of o's code accounts the person on
// r can see (ownerSeen), "" when none.
func (s *Server) workspaceAnchor(r *http.Request, svc workspaces.Service, o workspaces.Workspace) string {
	accounts, err := svc.Accounts(r.Context(), o.ID)
	if err != nil {
		s.Log.Warn("organization page: couldn't list its code accounts", "err", err)
		return ""
	}
	return s.workspaceAnchorIn(r, accounts)
}

// workspaceAnchorIn is workspaceAnchor with the organization's code accounts read.
func (s *Server) workspaceAnchorIn(r *http.Request, accounts []workspaces.Account) string {
	mine := map[string]string{}
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		if owner, _, _ := strings.Cut(repo, "/"); mine[strings.ToLower(owner)] == "" {
			mine[strings.ToLower(owner)] = owner
		}
	}
	for _, a := range accounts {
		if login := mine[strings.ToLower(a.Login)]; login != "" {
			return login
		}
	}
	// A role given in Mergepace may show the level without any repository
	// of it (ownerSeen): only for the first few code accounts.
	for i, a := range accounts {
		if i >= maxOrgListed {
			break
		}
		if a.Login != "" {
			if login := s.ownerSeen(r, a.Login); login != "" {
				return login
			}
		}
	}
	return ""
}

// orgRead says whether r reads a page (GET or HEAD).
func orgRead(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// workspaceMoved redirects a page at an organization's old slug to the same
// page (rest, query kept) at its slug now.
func workspaceMoved(w http.ResponseWriter, r *http.Request, o workspaces.Workspace, rest string) {
	to := workspaceSlugPath(o.Slug) + rest
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	// Not permanent: after 90 days the old slug may be another
	// organization's.
	http.Redirect(w, r, to, http.StatusFound)
}

// An organization with no code account linked yet (#5507;
// docs/design/orgs, "First run and New project": New organization opens
// its Linked tab with Link code filled). It has no level to read through
// a code account and no code host to ask who may see it, so its page
// opens for its own members as internal/orgs records them (its maker, who
// is its Owner: orgPageRole with no level; without sign-in, whoever may
// edit repository settings, #5782), on the Linked tab; its other
// tabs say to link a code account first. For anyone else the address goes
// on as one no organization has (the answer is the same as today), so
// nobody learns it exists. Only its tabs and its own forms (Linked, its
// name, Delete organization) answer there: nothing reads or changes
// settings without a code account.

// noCodeOrgKey is the context key of the organization with no code
// account workspaceAddress opened for one of its members.
type noCodeOrgKey struct{}

// noCodeOrgOf is the organization with no code account at r's address,
// as workspaceAddress found it for one of its members; nil for any other.
func noCodeOrgOf(r *http.Request) *levelWorkspace {
	mo, _ := r.Context().Value(noCodeOrgKey{}).(*levelWorkspace)
	return mo
}

// noCodeOrgReads are the pages of an organization with no code account
// (what follows /w/{slug}; "" is the page itself), and noCodeOrgForms its
// forms.
var (
	noCodeOrgReads = []string{"", "/" + orgTabProjects, "/" + workspaceTabPath(orgTabLinked), "/" + orgTabPeople, "/" + orgTabRules, "/" + workspaceTabPath(orgTabHowMuch)}
	noCodeOrgForms = []string{"/" + workspaceTabPath(orgTabLinked), "/name", "/delete"}
)

// noCodeWorkspaceAddress is workspaceAddress for mo, an organization with no code
// account linked: for one of its members, its pages and forms go on to
// next with mo kept (noCodeOrgOf) and the address as it is, a page at an
// old slug redirects, and anything else under it is not found; for anyone
// else the address goes on as it is.
func (s *Server) noCodeWorkspaceAddress(w http.ResponseWriter, r *http.Request, next http.Handler, mo *levelWorkspace, seg string, moved bool, rest string) {
	if s.orgPageRole(r.Context(), r, nil, mo, false) == access.None {
		next.ServeHTTP(w, r)
		return
	}
	switch {
	case (moved || seg != mo.org.Slug) && orgRead(r):
		workspaceMoved(w, r, mo.org, rest)
		return
	case orgRead(r) && slices.Contains(noCodeOrgReads, rest), r.Method == http.MethodPost && slices.Contains(noCodeOrgForms, rest):
	default:
		s.notFound(w, r)
		return
	}
	ctx := context.WithValue(context.WithValue(r.Context(), workspaceAtKey{}, mo.org), noCodeOrgKey{}, mo)
	next.ServeHTTP(w, r.Clone(ctx))
}

// noCodeOrgText is what the tabs of a workspace with no connected account
// say.
const noCodeOrgText = "Its projects, people, rules and limits are for the repositories of its connected accounts, and none is connected yet."

// renderNoCodeOrg shows the page of mo, an organization with no code
// account, on tab with what a change to it did (res): Linked lists what
// Link code offers; every other tab says to link a code account first,
// with the one button that goes there.
func (s *Server) renderNoCodeOrg(w http.ResponseWriter, r *http.Request, mo *levelWorkspace, tab string, code int, res *orgResult) {
	ctx := r.Context()
	sp := levelSpot{owner: mo.org.Slug, slug: mo.org.Slug}
	v := &levelPage{Owner: mo.org.Name, Tab: tab, Nav: "Workspace", Heading: "Workspace: " + mo.org.Name, Place: "workspace " + mo.org.Name}
	v.Page, v.Post = sp.base()+"/rules", sp.base()+"/rules"
	if tab == orgTabLinked {
		settingsPageHead(v, mo)
		v.Linked = s.buildLinked(ctx, r, nil, mo, sp, res)
		v.Answer = settingsAnswer(mo)
	} else {
		v.Tabs = orgTabs(sp, tab)
		v.Answer = "Connect an account first"
		v.State = &levelState{Text: noCodeOrgText, Link: sp.base() + "/" + workspaceTabPath(orgTabLinked), LinkText: "Connect an account"}
	}
	s.fillOrgOwn(ctx, r, v, nil, mo, sp, tab, res)
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "levels", "layout.html", s.page(r, pageData{Title: v.Heading, Level: v}))
}

// renderOrgOwn answers a form of the organization itself (Linked, its
// name, Delete organization) with its page on tab and what it did (res).
func (s *Server) renderOrgOwn(w http.ResponseWriter, r *http.Request, mo *levelWorkspace, sp levelSpot, tab string, code int, res *orgResult) {
	if noCodeOrgOf(r) != nil {
		s.renderNoCodeOrg(w, r, mo, tab, code, res)
		return
	}
	s.renderLevelTab(w, r, sp, tab, code, nil, "", nil, nil, res)
}

// orgServed is the code host c's page reads through, or fallback with no
// level (an organization with no code account, #5507).
func orgServed(c *levelCall, fallback string) string {
	if c == nil {
		return fallback
	}
	return c.orgHost
}

// levelWorkspace is the workspace a page's level is in,
// with its code accounts.
type levelWorkspace struct {
	org      workspaces.Workspace
	accounts []workspaces.Account
	svc      workspaces.Service
}

// levelWorkspaceOf is the organization c's code account is linked to, nil when
// it is linked to none, there's no organizations' store, or it can't be
// read (the page then shows as before organizations were made in
// Mergepace, with nothing of the organization's own).
func (s *Server) levelWorkspaceOf(ctx context.Context, c *levelCall) *levelWorkspace {
	ostore, ok := workspacesStoreOf(c.db)
	if !ok || c.orgHost == "" || c.orgOwnerID == "" {
		return nil
	}
	svc := workspaces.Service{Store: ostore, Now: s.Now}
	o, linked, err := svc.ForRepo(ctx, c.orgHost, c.orgOwnerID)
	if err != nil {
		s.Log.Warn("organization page: couldn't read the organization", "err", err)
		return nil
	}
	if !linked {
		return nil
	}
	accounts, err := svc.Accounts(ctx, o.ID)
	if err != nil {
		s.Log.Warn("organization page: couldn't list its code accounts", "err", err)
		return nil
	}
	return &levelWorkspace{org: o, accounts: accounts, svc: svc}
}

// orgPageRepos is the repositories of c's organization the person can
// see: those of every code account linked to it (docs/design/orgs: one
// organization may hold several), or of c's own when it is linked to
// none.
func (s *Server) orgPageRepos(ctx context.Context, r *http.Request, c *levelCall) []string {
	mo := s.levelWorkspaceOf(ctx, c)
	if mo == nil || len(mo.accounts) < 2 {
		return s.ownerRepos(r, c.target.Owner)
	}
	logins := map[string]bool{strings.ToLower(c.target.Owner): true}
	for _, a := range mo.accounts {
		if a.Login != "" {
			logins[strings.ToLower(a.Login)] = true
		}
	}
	var out []string
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		if o, _, _ := strings.Cut(repo, "/"); logins[strings.ToLower(o)] {
			out = append(out, repo)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return slices.Compact(out)
}

// reposByRole is the repositories of c's workspace that the person on r can't
// open on their code host but sees through their role there (docs/design/access:
// a Viewer sees names, numbers and task titles, never code): by name, none for
// anyone else. shown are the ones they can open. It reads only the database
// and the role, never a repository.
func reposByRole(ctx context.Context, s *Server, r *http.Request, c *levelCall, shown []string) []string {
	mo := s.levelWorkspaceOf(ctx, c)
	db, ok := unkept(c.db).(interface {
		WorkspaceRepoNames(ctx context.Context, id string) ([]string, error)
	})
	if mo == nil || !ok || s.Auth == nil || agentCall(r) {
		return nil
	}
	all, err := db.WorkspaceRepoNames(ctx, mo.org.ID)
	if err != nil {
		s.Log.Warn("workspace: couldn't list its repositories", "org", mo.org.ID, "err", err)
		return nil
	}
	open := map[string]bool{}
	for _, repo := range shown {
		open[strings.ToLower(repo)] = true
	}
	all = slices.DeleteFunc(all, func(repo string) bool { return open[strings.ToLower(repo)] })
	if len(all) == 0 || !s.seenByGrant(ctx, r, c) {
		return nil
	}
	return all
}

var _ interface {
	WorkspaceRepoNames(ctx context.Context, id string) ([]string, error)
} = (*store.DB)(nil)

// sameOrg says whether owner is the login of a code account linked to
// the same organization as c's: a project of the organization is found
// under any of its code accounts' addresses.
func (s *Server) sameOrg(ctx context.Context, c *levelCall, owner string) bool {
	mo := s.levelWorkspaceOf(ctx, c)
	if mo == nil {
		return false
	}
	for _, a := range mo.accounts {
		if a.Login != "" && strings.EqualFold(a.Login, owner) {
			return true
		}
	}
	return false
}

// orgHostRoles is workspaces.HostRoles for the person u on r, through c's code
// account and one repository of each other code account of mo.
func (s *Server) orgHostRoles(ctx context.Context, r *http.Request, u *auth.User, c *levelCall, mo *levelWorkspace) webHostRoles {
	target := workspaces.Account{Host: c.orgHost, OwnerID: c.orgOwnerID, Login: c.target.Owner}
	h := webHostRoles{s: s, r: r, u: u, via: map[workspaces.Account]string{}, known: map[workspaces.Account]bool{}}
	if validRepo(c.target.Repo) {
		h.via[accountKey(target)] = c.target.Repo
	}
	if len(mo.accounts) > 1 && len(mo.accounts) <= maxOrgListed {
		s.orgLevelRepos(ctx, mo.accounts, target, c.target.Repo, h.via)
		// A code account the App's list gave no repository of is asked
		// through one of the person's own.
		var mine []string
		for _, a := range mo.accounts {
			if _, ok := h.via[accountKey(a)]; ok || a.Login == "" {
				continue
			}
			if mine == nil {
				mine = s.levelRepos(r, s.myRepos(r))
			}
			for _, repo := range mine {
				if o, _, _ := strings.Cut(repo, "/"); strings.EqualFold(o, a.Login) {
					h.via[accountKey(a)] = repo
					break
				}
			}
		}
	}
	return h
}

// orgPageRole is the person's role at mo (docs/design/orgs, "Roles"): its
// maker or an owner of a linked code account on its host is Owner, as is
// an Owner given in Mergepace; an Admin given in Mergepace, or someone
// who may change the level's settings (admin on every repository it
// applies to), is Admin. fresh asks the code host again, for a change.
// Anyone else, or a read that fails, is no role here (fail closed).
// With no level (c nil: no code account is linked, #5507) only its own
// members as internal/orgs records them have a role: its maker, Owner.
// Without sign-in nobody is its maker, so there whoever may edit
// repository settings (noSignInEditor) is its Owner (docs/design/orgs,
// "Server file": they may make organizations and link code accounts).
func (s *Server) orgPageRole(ctx context.Context, r *http.Request, c *levelCall, mo *levelWorkspace, fresh bool) access.Role {
	role := ungivenRole(ctx, s, r, c, mo, fresh)
	if role >= access.Owner || c == nil || s.orgRoleUser(r, fresh) == nil {
		return role
	}
	if level, known := grantLevel(c); known {
		if yes, err := s.grantCan(ctx, r, level, access.GrantAdmins, c.target.Repo); err == nil && yes {
			return access.Owner
		}
		if role < access.Admin {
			if yes, err := s.grantCan(ctx, r, level, access.GrantMembers, c.target.Repo); err == nil && yes {
				role = access.Admin
			}
		}
	}
	return role
}

// ungivenRole is orgPageRole without the roles given in Mergepace: what the
// person's own access on the code hosts, or having made the workspace, gives
// them. A change that makes rules looser needs it (docs/design/access, "What
// each source allows").
func ungivenRole(ctx context.Context, s *Server, r *http.Request, c *levelCall, mo *levelWorkspace, fresh bool) access.Role {
	if c == nil && s.noSignInEditor(ctx, r, fresh) {
		return access.Owner
	}
	u := s.orgRoleUser(r, fresh)
	if u == nil {
		return access.None
	}
	who := workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}
	if c == nil {
		return workspaces.Role(ctx, mo.org, nil, nil, who, nil, fresh)
	}
	role := access.None
	if len(mo.accounts) <= maxOrgListed {
		role = workspaces.Role(ctx, mo.org, mo.accounts, nil, who, s.orgHostRoles(ctx, r, u, c, mo), fresh)
	} else if workspaces.IsMaker(mo.org, who) {
		role = access.Owner
	}
	if role < access.Admin && s.canEditLevel(ctx, r, c.target, fresh).OK {
		role = access.Admin
	}
	return role
}

// noSignInEditor says whether, on a server without sign-in with GitHub,
// the person on r may edit repository settings (canEdit: whoever reaches
// its pages; never a call with an access key). With sign-in on it is
// false: the roles decide. fresh is as editAccess's.
func (s *Server) noSignInEditor(ctx context.Context, r *http.Request, fresh bool) bool {
	if s.Auth != nil || agentCall(r) {
		return false
	}
	ok, err := s.editAccess(ctx, r, "", fresh)
	return err == nil && ok
}

// orgPerson is u as internal/orgs records who made a change: nobody (the
// zero Person) without sign-in.
func orgPerson(u *auth.User) workspaces.Person {
	if u == nil {
		return workspaces.Person{}
	}
	return workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}
}

// ownsEveryAccount says whether the person on r owns every code account
// linked to mo on its host, asked fresh: what deleting the organization
// (which deletes each one's data) needs. One that can't be read is no.
func (s *Server) ownsEveryAccount(ctx context.Context, r *http.Request, c *levelCall, mo *levelWorkspace) bool {
	u := s.orgRoleUser(r, true)
	if u == nil || len(mo.accounts) > maxOrgListed {
		return false
	}
	if len(mo.accounts) == 0 {
		return true // none to own
	}
	who := workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}
	h := s.orgHostRoles(ctx, r, u, c, mo)
	for _, a := range mo.accounts {
		got, err := h.AccountRole(ctx, a, who, true)
		if err != nil || got != codehost.RoleOwner {
			return false
		}
	}
	return true
}

// accountWords is a code account as the page names it: the host's title
// and noun with its login ("GitHub organization acme"), "your GitHub
// account octo" for the person's own (docs/design/orgs, "Words on
// screen"). served is the code host this server serves (the host of the
// code account the page reads through); a code account of another host
// is named by its host.
func accountWords(a workspaces.Account, served string, userID int64) string {
	login := cmp.Or(a.Login, a.OwnerID)
	if a.Host != served {
		return a.Host + " account " + login
	}
	if userID > 0 && a.OwnerID == strconv.FormatInt(userID, 10) {
		return "your " + hostName + " account " + login
	}
	return hostName + " " + hostOrgNoun + " " + login
}

// orgResult is what a change to the organization itself did, for the
// page that answers it.
type orgResult struct {
	done, failed string
	// unlink is the question Unlink asks first: what unlinking does.
	unlink *orgUnlinkAsk
	// move is Move to another workspace's question, and link Connect's.
	move *moveAsk
	link *uiLooser
	// rename: failed is the rename's refusal, and name and slug what was
	// typed, shown again.
	rename     bool
	name, slug string
	// docs is what Documents' form posted, shown again when it was
	// refused; docsAsk is Disconnect's question (#1141).
	docs    *docsPosted
	docsAsk *uiLooser
}

// orgUnlinkAsk is Unlink's question.
type orgUnlinkAsk struct {
	Account workspaces.Account
	Title   string
	Lines   []string
}

// linkedView is Settings › Workspace (#235) but for its name and Delete
// (orgNameView, orgDeleteOwnView): its connected accounts and its plan.
type linkedView struct {
	Post string
	// Name is the workspace's name and address as text, with who may
	// change them, for anyone but its Owner (who gets the form).
	Name string
	// Accounts are the connected accounts, each with Disconnect for those
	// who may.
	Accounts []uiRow
	// Ask is Disconnect's question, or the move's, with its two buttons;
	// Move asks which workspace first, where there are several.
	Ask  *uiLooser
	Move *moveAsk
	// Link is Connect another account: the accounts of the person's
	// repositories not connected here, each with Connect to FABRIKAM for
	// its owners, or who to ask; Install is the link to install the app on
	// another one.
	Link []uiRow
	// Unlinked are the accounts disconnected in the last 30 days, each
	// saying how to connect it again; empty shows nothing.
	Unlinked  []uiRow
	LinkTitle string
	// LinkNone is what Connect another account says when it has no row.
	LinkNone string
	// LinkWhat says what Connect to <workspace> does and how to undo it,
	// above its buttons; empty when there's nothing to connect.
	LinkWhat    string
	Install     string
	InstallText string
	// Done and Failed are what the last change did.
	Done, Failed string
	// Work is the line about work sources.
	Work string
	// Plan is the workspace's plan row, leading to Settings › Plan, on a
	// server that sells plans (nil otherwise).
	Plan []uiRow
	// Improve is the "Help improve Mergepace" row, on a server that counts
	// every workspace's weak spots (nil otherwise).
	Improve []uiRow
	// Docs is Documents: the sources of pages for Rules the workspace
	// connects once (#1141); nil for a workspace with no connected account.
	Docs *docsView
}

// settingsPageHead is Settings › Workspace's head (#235): the path back to
// Settings, no tabs (its settings are no tab of the workspace).
func settingsPageHead(v *levelPage, mo *levelWorkspace) {
	v.Heading, v.Nav = "Workspace settings: "+mo.org.Name, "Workspace settings"
	v.Tabs = nil
	v.Crumbs = []levelCrumb{{Text: "Settings", Link: "/settings#workspace"}, {Text: "Workspace " + mo.org.Name}}
}

// settingsAnswer is Settings › Workspace's answer: how many accounts are
// connected.
func settingsAnswer(mo *levelWorkspace) string {
	if len(mo.accounts) == 0 {
		return mo.org.Name + " has no connected account yet."
	}
	return mo.org.Name + " holds the repositories of " + plural(len(mo.accounts), "connected account", "connected accounts") + "."
}

// orgNameView is the organization's name and address at the top of its
// page, for its Owner to change in place.
type orgNameView struct {
	// Name and Slug are the organization's, or what was typed when a
	// change was refused (Failed says why).
	Name, Slug, Post string
	Failed           string
}

// orgDeleteOwnView is "Delete this workspace" at the bottom of Settings ›
// Workspace, for the workspace's Owner.
type orgDeleteOwnView struct {
	Name, Post string
	// Lines are what goes, in the design's words.
	Lines  []string
	Failed string
}

// orgPageRoutes adds the organization's own tab and forms.
func (s *Server) orgPageRoutes(mux *http.ServeMux) {
	mux.Handle("GET /w/{owner}/settings", s.orgUI(s.ownerPage(orgTabLinked)))
	mux.Handle("POST /w/{owner}/settings", s.settingsUI(s.workspaceSettingsPost))
	mux.Handle("POST /w/{owner}/name", s.settingsUI(s.workspaceNamePost))
	mux.Handle("POST /w/{owner}/delete", s.settingsUI(s.workspaceDeletePost))
}

// fillOrgOwn fills, on Settings › Workspace, what only the workspace's
// Owner changes: its name and address, and Delete this workspace. Anyone
// else reads its name and address as text. c is nil for a workspace with
// no connected account (orgPageRole).
func (s *Server) fillOrgOwn(ctx context.Context, r *http.Request, v *levelPage, c *levelCall, mo *levelWorkspace, sp levelSpot, tab string, res *orgResult) {
	if tab != orgTabLinked {
		return
	}
	role := s.orgPageRole(ctx, r, c, mo, false)
	if role < access.Owner {
		if v.Linked != nil {
			v.Linked.Name = mo.org.Name + " · address " + workspaceSlugPath(mo.org.Slug) + ". " + orgOwnerOnlyText
		}
		return
	}
	n := &orgNameView{Name: mo.org.Name, Slug: mo.org.Slug, Post: sp.base() + "/name"}
	if res != nil && res.rename {
		n.Name, n.Slug, n.Failed = res.name, res.slug, res.failed
	}
	v.OrgName = n
	if s.Auth == nil {
		// Without sign-in nobody can be checked as owning every code
		// account linked to it, which deleting it needs.
		return
	}
	d := &orgDeleteOwnView{Name: mo.org.Name, Post: sp.base() + "/delete", Lines: []string{
		"Its projects, its settings and every setting below it, and their history",
		"Its people's roles, connections and launchers, and their secrets",
	}}
	if len(mo.accounts) > 0 {
		d.Lines = append(d.Lines, "What Mergepace keeps about the repositories of its "+plural(len(mo.accounts), "connected account", "connected accounts")+", which are disconnected")
	}
	if res != nil && !res.rename && res.failed != "" {
		d.Failed = res.failed
	}
	v.OrgDelete = d
}

// buildLinked is Settings › Workspace's connected accounts and plan; c is
// nil for a workspace with no connected account (#5507), which has none
// to list and nothing to count.
func (s *Server) buildLinked(ctx context.Context, r *http.Request, c *levelCall, mo *levelWorkspace, sp levelSpot, res *orgResult) *linkedView {
	lv := &linkedView{Post: sp.base() + "/" + workspaceTabPath(orgTabLinked)}
	if res != nil {
		lv.Done, lv.Failed = res.done, res.failed
	}
	_, uid := s.userID(r)
	role := s.orgPageRole(ctx, r, c, mo, false)
	u := s.orgRoleUser(r, false)
	var h webHostRoles
	if u != nil && c != nil {
		h = s.orgHostRoles(ctx, r, u, c, mo)
	}
	count := s.sourceRepoCounts(ctx, r, c, mo)
	linked := map[workspaces.Account]bool{}
	own := ungivenRole(ctx, s, r, c, mo, false)
	movable := u != nil && role >= access.Admin && len(moveTargetsOf(ctx, s, r, mo, false)) > 0
	for _, a := range mo.accounts {
		linked[accountKey(a)] = true
		row := uiRow{Title: accountWords(a, orgServed(c, a.Host), uid), Line: count(a)}
		may := own >= access.Admin
		if !may && u != nil {
			got, err := h.AccountRole(ctx, a, workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}, false)
			may = err == nil && got == codehost.RoleOwner
		}
		if may {
			row.Action = &uiAction{Label: "Disconnect", Post: lv.Post, Plain: true,
				Aria:   "Disconnect " + row.Title + " from " + mo.org.Name,
				Fields: []uiField{{Name: "act", Value: "unlink"}, {Name: "host", Value: a.Host}, {Name: "owner_id", Value: a.OwnerID}}}
		}
		if movable {
			row.Also = []*uiAction{{Label: "Move to another workspace", Post: lv.Post, Plain: true, Aria: "Move " + row.Title + " to another workspace",
				Fields: []uiField{{Name: "act", Value: "move"}, {Name: "host", Value: a.Host}, {Name: "owner_id", Value: a.OwnerID}}}}
		}
		lv.Accounts = append(lv.Accounts, row)
	}
	if res != nil && res.move != nil {
		lv.Move, lv.Ask = res.move, res.move.Ask
	}
	if res != nil && res.link != nil {
		lv.Ask = res.link
	}
	if res != nil && res.unlink != nil {
		a := res.unlink.Account
		fields := []uiField{{Name: "act", Value: "unlink"}, {Name: "host", Value: a.Host}, {Name: "owner_id", Value: a.OwnerID}, {Name: "confirm", Value: "yes"}}
		lv.Ask = &uiLooser{ID: "unlink", Title: res.unlink.Title, Lines: res.unlink.Lines,
			Use:  &uiAction{Label: "Disconnect", Post: lv.Post, Fields: fields, Plain: true, Primary: true},
			Keep: &uiAction{Label: "Keep it connected", Href: lv.Post}}
	}
	lv.Unlinked = s.unlinkedRows(ctx, mo)
	lv.LinkTitle = "Connect another account"
	lv.Link = s.linkCandidates(ctx, r, mo, role, linked, orgServed(c, ""), uid, lv.Post)
	if len(lv.Link) > 0 {
		lv.LinkWhat = "Connecting puts an account's repositories in " + mo.org.Name + ": they follow its rules, and its people see them. You see what changes first."
	}
	lv.LinkNone = "Every account of your repositories here is connected already."
	if len(mo.accounts) == 0 {
		lv.LinkNone = "Mergepace can't see a repository of yours yet."
		if s.GitHub != nil {
			lv.LinkNone += " Install it on a " + hostName + " account or organization of yours, then connect it here."
		}
	}
	if url := s.installURL(ctx); url != "" {
		lv.Install, lv.InstallText = url, "Install on another "+hostName+" account ↗"
	}
	if c != nil {
		lv.Docs = workspaceDocs(ctx, s, r, c, mo, role, lv.Post, res)
	}
	lv.Work = "Work sources (a Jira site, a Linear workspace) are connected on each repository for now; connecting them for the whole workspace comes later."
	lv.Improve = improveSwitch(s, mo).Row(ctx, role >= access.Admin, lv.Post)
	if s.Plans.Provider != nil {
		// One plan per workspace, with its count, on Settings › Plan.
		lv.Plan = []uiRow{{Title: "Plan", Line: "This workspace's plan and its merged agent pull requests this month.", Action: &uiAction{Label: "Open", Href: "/settings#plan"}}}
	}
	return lv
}

// WeakOffStore keeps which workspaces turned "Help improve Mergepace" off
// (store.DB).
type WeakOffStore interface {
	WeakOff(ctx context.Context, id string) (bool, error)
	SetWeakOff(ctx context.Context, id string, off bool, now time.Time) error
}

// improveSwitch is mo's "Help improve Mergepace" (internal/web/improve).
func improveSwitch(s *Server, mo *levelWorkspace) improve.Switch {
	db, _ := s.Launch.Store.(WeakOffStore)
	return improve.Switch{Store: db, Everyone: s.Config.WeakSpots.Everyone, ID: mo.org.ID, Name: mo.org.Name, Log: s.Log}
}

// sourceRepoCounts is how each connected account's row counts its
// repositories: those the person can see, from their kept list (the page
// never waits on the code host for a count), and how many are in
// projects. c is nil for a workspace with nothing connected.
func (s *Server) sourceRepoCounts(ctx context.Context, r *http.Request, c *levelCall, mo *levelWorkspace) func(workspaces.Account) string {
	inProjects := map[string]int{}
	if c != nil {
		if rc, ok := unkept(c.db).(orgRepoCounter); ok {
			if got, err := rc.WorkspaceProjectRepoCounts(ctx, mo.org.ID); err == nil {
				inProjects = got
			} else {
				s.Log.Warn("workspace settings: couldn't count the repositories in projects", "err", err)
			}
		}
	}
	seen := map[string]int{}
	for _, repo := range s.repoListOf(r, true).repos {
		if o, _, ok := strings.Cut(repo, "/"); ok {
			seen[strings.ToLower(o)]++
		}
	}
	return func(a workspaces.Account) string {
		login := strings.ToLower(a.Login)
		line := plural(seen[login], "repository", "repositories")
		if n := inProjects[login]; n > 0 {
			line += ", " + strconv.Itoa(n) + " in projects"
		}
		return line + "."
	}
}

// unlinkedRows is the code accounts unlinked from the organization in the
// last 30 days (docs/design/orgs, "On a shared server"), one row each in
// the audit entry's words, with the one next step. A list that can't be
// read shows nothing (the page works without it).
func (s *Server) unlinkedRows(ctx context.Context, mo *levelWorkspace) []uiRow {
	list, err := mo.svc.Unlinked(ctx, mo.org.ID)
	if err != nil {
		if !errors.Is(err, workspaces.ErrNoUnlinkedList) {
			s.Log.Warn("organization page: couldn't read the unlinked code accounts", "err", err)
		}
		return nil
	}
	rows := make([]uiRow, 0, len(list))
	for _, u := range list {
		title := u.Text
		if !u.ByCodeHost {
			title += " (" + u.At.UTC().Format("2 Jan 2006") + ")"
		}
		rows = append(rows, uiRow{Title: title, Line: "To connect it again, an owner of that account and an admin here connect it under Connect another account."})
	}
	return rows
}

// unkept is db without the server's settings kept with it (keptChains):
// the store itself, for what only it does.
func unkept(db LevelsStore) LevelsStore {
	if k, ok := db.(keptChains); ok {
		return k.LevelsStore
	}
	return db
}

// orgRepoCounter counts the repositories of an organization's projects
// by code account (store.DB).
type orgRepoCounter interface {
	WorkspaceProjectRepoCounts(ctx context.Context, id string) (map[string]int, error)
}

// maxLinkCandidates is the most code accounts Link code lists.
const maxLinkCandidates = 20

// linkCandidate is a code account Link code may offer, with one of the
// person's repositories under it to ask its owners through.
type linkCandidate struct {
	a    workspaces.Account
	repo string
}

// linkCandidatesOf is the code accounts of the person's repositories
// (as the level reads them) not linked to the organization yet, at most
// maxLinkCandidates, by login.
func (s *Server) linkCandidatesOf(ctx context.Context, r *http.Request, linked map[workspaces.Account]bool) []linkCandidate {
	seen := map[string]bool{}
	var out []linkCandidate
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		owner, _, _ := strings.Cut(repo, "/")
		if seen[strings.ToLower(owner)] || len(out) >= maxLinkCandidates {
			continue
		}
		seen[strings.ToLower(owner)] = true
		sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil || sr.Host == "" || sr.OwnerID == "" {
			continue
		}
		a := workspaces.Account{Host: sr.Host, OwnerID: sr.OwnerID, Login: cmp.Or(sr.OwnerLogin, owner)}
		if linked[accountKey(a)] {
			continue
		}
		out = append(out, linkCandidate{a: a, repo: repo})
	}
	slices.SortFunc(out, func(x, y linkCandidate) int {
		return strings.Compare(strings.ToLower(x.a.Login), strings.ToLower(y.a.Login))
	})
	return out
}

// linkCandidates is Link code's rows: each code account of the person's
// repositories not linked here, with Link to FABRIKAM for its owners who are
// Admin here, or the sentence saying who can (docs/design/orgs: "Ask an
// owner of GitHub organization acme to link it"); one linked to another
// organization says so, naming it only to its owners. served is the code
// host the page reads through; "" (no code account linked yet) names each
// by its own.
func (s *Server) linkCandidates(ctx context.Context, r *http.Request, mo *levelWorkspace, role access.Role, linked map[workspaces.Account]bool, served string, uid int64, post string) []uiRow {
	u := s.orgRoleUser(r, false)
	// Without sign-in, whoever may edit repository settings links them.
	noSignIn := u == nil && s.noSignInEditor(ctx, r, false)
	var rows []uiRow
	for _, lc := range s.linkCandidatesOf(ctx, r, linked) {
		name := accountWords(lc.a, cmp.Or(served, lc.a.Host), uid)
		row := uiRow{Title: name}
		owner := noSignIn
		if u != nil {
			h := webHostRoles{s: s, r: r, u: u, via: map[workspaces.Account]string{accountKey(lc.a): lc.repo}, known: map[workspaces.Account]bool{}}
			got, err := h.AccountRole(ctx, lc.a, workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}, false)
			owner = err == nil && got == codehost.RoleOwner
		}
		other, elsewhere, err := mo.svc.ForRepo(ctx, lc.a.Host, lc.a.OwnerID)
		switch {
		case err != nil:
			s.Log.Warn("organization page: couldn't read a code account's organization", "err", err)
			row.Line = orgChangeFailedText
		case elsewhere:
			row.Line = workspaces.LinkedElsewhereText(other.Name, owner)
		case !owner:
			row.Line = "Ask an owner of " + name + " to connect it."
		case role < access.Admin:
			row.Line = workspaces.ErrLinkNeedsAdmin.Error()
		default:
			row.Line = "Not in a workspace yet."
			row.Action = &uiAction{Label: "Connect to " + mo.org.Name, Post: post, Plain: true, Primary: true,
				Aria:   "Connect " + name + " to " + mo.org.Name,
				Fields: []uiField{{Name: "act", Value: "link"}, {Name: "host", Value: lc.a.Host}, {Name: "owner_id", Value: lc.a.OwnerID}}}
		}
		rows = append(rows, row)
	}
	return rows
}

// orgPost reads the level an organization's form posts to, as its page
// does: false, after answering, when it can't be read or isn't an
// workspace. An organization with no code account
// (#5507) has no level: c is nil and each form checks the role itself.
func (s *Server) orgPost(w http.ResponseWriter, r *http.Request) (*levelCall, *levelWorkspace, levelSpot, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "This form is too large to read.", http.StatusRequestEntityTooLarge)
		return nil, nil, levelSpot{}, false
	}
	if mo := noCodeOrgOf(r); mo != nil {
		return nil, mo, levelSpot{owner: mo.org.Slug, slug: mo.org.Slug}, true
	}
	seen := s.ownerSeen(r, r.PathValue("owner"))
	if seen == "" {
		s.notFound(w, r)
		return nil, nil, levelSpot{}, false
	}
	sp := levelSpot{owner: seen}
	c, _, state, missing := s.readLevelPageCall(r.Context(), r, sp)
	if missing {
		s.notFound(w, r)
		return nil, nil, sp, false
	}
	if c == nil {
		http.Error(w, state.Text, http.StatusServiceUnavailable)
		return nil, nil, sp, false
	}
	mo := s.levelWorkspaceOf(r.Context(), c)
	if mo == nil {
		s.notFound(w, r)
		return nil, nil, sp, false
	}
	sp.slug = mo.org.Slug
	return c, mo, sp, true
}

// workspaceSettingsPost is POST /w/{slug}/settings: Link to FABRIKAM (act=link) for an
// owner of the code account on its host who is Admin of the
// organization, both read fresh, asked first with what it changes and who
// will see it; Unlink (act=unlink) for either, asked
// first with what it does (confirm=yes then unlinks). The answer is the
// Linked tab with what happened.
func (s *Server) workspaceSettingsPost(w http.ResponseWriter, r *http.Request) {
	c, mo, sp, ok := s.orgPost(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	show := func(code int, res orgResult) {
		s.renderOrgOwn(w, r, mo, sp, orgTabLinked, code, &res)
	}
	u := s.orgRoleUser(r, true)
	// Without sign-in, whoever may edit repository settings links the
	// first code account of an organization with none (docs/design/orgs,
	// "Server file"; orgPageRole). One with a code account stays
	// read-only without sign-in, as levels are.
	noSignIn := u == nil && c == nil && s.noSignInEditor(ctx, r, true)
	if u == nil && !noSignIn {
		show(http.StatusForbidden, orgResult{failed: levelSignInText})
		return
	}
	if act := r.PostFormValue("act"); strings.HasPrefix(act, "docs-") {
		workspaceDocsPost(s, w, r, c, mo, sp, act)
		return
	}
	who := orgPerson(u)
	a := workspaces.Account{Host: r.PostFormValue("host"), OwnerID: r.PostFormValue("owner_id")}
	_, uid := s.userID(r)
	switch act := r.PostFormValue("act"); act {
	case improve.Off, improve.On:
		code, done, failed := improveSwitch(s, mo).Press(ctx, s.orgPageRole(ctx, r, c, mo, true) >= access.Admin, act == improve.Off, who.Login, s.Now())
		show(code, orgResult{done: done, failed: failed})
	case "move":
		moveSourcePost(ctx, s, w, r, c, mo, a, show)
	case "link":
		linkSourcePost(ctx, s, w, r, c, mo, sp, linkAsker{a: a, u: u, who: who, uid: uid, noSignIn: noSignIn}, show)
	case "unlink":
		unlinkSourcePost(ctx, s, w, r, c, mo, linkAsker{a: a, u: u, who: who, uid: uid}, show)
	default:
		show(http.StatusBadRequest, orgResult{failed: "Nothing was changed: press a button on one of the rows."})
	}
}

// linkAsker is who asks to connect or disconnect the code account a on
// Settings › Workspace: u signed in (who, uid), or nobody with noSignIn.
type linkAsker struct {
	a        workspaces.Account
	u        *auth.User
	who      workspaces.Person
	uid      int64
	noSignIn bool
}

// linkSourcePost is act=link on Settings › Workspace (workspaceSettingsPost).
func linkSourcePost(ctx context.Context, s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, mo *levelWorkspace, sp levelSpot, k linkAsker, show func(int, orgResult)) {
	a, u, who, uid, noSignIn := k.a, k.u, k.who, k.uid, k.noSignIn
	// Only a code account of the person's own repositories, as Link
	// code listed it: its login and a repository to ask its owners
	// through come from there, never from the form.
	var lc *linkCandidate
	linked := map[workspaces.Account]bool{}
	for _, l := range mo.accounts {
		linked[accountKey(l)] = true
	}
	for _, x := range s.linkCandidatesOf(ctx, r, linked) {
		if accountKey(x.a) == accountKey(a) {
			lc = &x
			break
		}
	}
	if lc == nil {
		show(http.StatusBadRequest, orgResult{failed: orgAccountGoneText})
		return
	}
	name := accountWords(lc.a, orgServed(c, lc.a.Host), uid)
	role := s.orgPageRole(ctx, r, c, mo, true)
	var may error
	switch {
	case noSignIn && role < access.Admin:
		may = workspaces.ErrLinkNeedsAdmin
	case noSignIn:
		// Nobody to ask the code host about: whoever may edit
		// repository settings links any code account listed.
	default:
		h := webHostRoles{s: s, r: r, u: u, via: map[workspaces.Account]string{accountKey(lc.a): lc.repo}, known: map[workspaces.Account]bool{}}
		may = workspaces.MayLink(ctx, lc.a, name, role, who, h)
	}
	if may != nil {
		show(http.StatusForbidden, orgResult{failed: may.Error()})
		return
	}
	// Asked first, with what it changes and who will see it.
	if !linkAsked(ctx, s, r, c, mo, sp, *lc, name, show) {
		return
	}
	err := mo.svc.Link(ctx, mo.org.ID, lc.a, who)
	switch {
	case errors.Is(err, workspaces.ErrLinkedElsewhere):
		other, _, _ := mo.svc.ForRepo(ctx, lc.a.Host, lc.a.OwnerID)
		show(http.StatusConflict, orgResult{failed: workspaces.LinkedElsewhereText(other.Name, true)})
		return
	case errors.Is(err, workspaces.ErrTooManyAccounts):
		show(http.StatusConflict, orgResult{failed: err.Error()})
		return
	case err != nil:
		s.Log.Warn("organization page: couldn't link a code account", "err", err)
		show(http.StatusServiceUnavailable, orgResult{failed: orgChangeFailedText})
		return
	}
	s.Log.Info("organization: code account linked", "org", mo.org.ID, "host", lc.a.Host, "owner_id", lc.a.OwnerID, "by", who.Login)
	if c == nil {
		// Its first code account: its page reads through it now, so
		// it opens again at the same address (Post/Redirect/Get).
		http.Redirect(w, r, sp.base()+"/"+workspaceTabPath(orgTabLinked), http.StatusSeeOther)
		return
	}
	show(http.StatusOK, orgResult{done: "Connected " + name + " to " + mo.org.Name + ". Its repositories take " + mo.org.Name + "'s rules now."})
}

// linkAsked is the connect preview's step of linkSourcePost: it reads what
// connecting lc changes and who will see it, and asks first. true: the
// person said yes to exactly that preview, so the account may be connected.
func linkAsked(ctx context.Context, s *Server, r *http.Request, c *levelCall, mo *levelWorkspace, sp levelSpot, lc linkCandidate, name string, show func(int, orgResult)) bool {
	other, elsewhere, err := mo.svc.ForRepo(ctx, lc.a.Host, lc.a.OwnerID)
	if err == nil && elsewhere && other.ID != mo.org.ID {
		show(http.StatusConflict, orgResult{failed: workspaces.LinkedElsewhereText(other.Name, true)})
		return false
	}
	pv, err := linkPreviewOf(ctx, s, r, c, mo, lc, name)
	if err != nil {
		s.Log.Warn("workspace settings: couldn't preview connecting an account", "org", mo.org.ID, "err", err)
		show(http.StatusServiceUnavailable, orgResult{failed: linkUnknownText})
		return false
	}
	if r.PostFormValue("confirm") != "yes" || r.PostFormValue("seen") != joinMark(pv) {
		show(http.StatusOK, orgResult{link: linkAsk(sp, mo, lc.a, name, pv)})
		return false
	}
	return true
}

// unlinkSourcePost is act=unlink on Settings › Workspace (workspaceSettingsPost).
func unlinkSourcePost(ctx context.Context, s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, mo *levelWorkspace, k linkAsker, show func(int, orgResult)) {
	a, u, who, uid := k.a, k.u, k.who, k.uid
	var held *workspaces.Account
	for _, l := range mo.accounts {
		if accountKey(l) == accountKey(a) {
			held = &l
			break
		}
	}
	if held == nil {
		show(http.StatusConflict, orgResult{failed: workspaces.ErrNotLinked.Error()})
		return
	}
	name := accountWords(*held, orgServed(c, held.Host), uid)
	h := s.orgHostRoles(ctx, r, u, c, mo)
	if err := workspaces.MayUnlink(ctx, *held, ungivenRole(ctx, s, r, c, mo, true), who, h); err != nil {
		show(http.StatusForbidden, orgResult{failed: err.Error()})
		return
	}
	if r.PostFormValue("confirm") != "yes" {
		// Asked first: its repositories stop taking the
		// organization's rules, which may make them looser.
		show(http.StatusOK, orgResult{unlink: &orgUnlinkAsk{Account: *held, Title: "Disconnect " + name + " from " + mo.org.Name + "?",
			Lines: []string{
				"Looser: its repositories stop taking the rules and limits of " + mo.org.Name + " and its projects; each keeps only its own and this server's.",
				"An owner of it and an admin of " + mo.org.Name + " can connect it again later.",
			}}})
		return
	}
	err := mo.svc.Unlink(ctx, mo.org.ID, *held, who)
	switch {
	case errors.Is(err, workspaces.ErrNotLinked):
		show(http.StatusConflict, orgResult{failed: err.Error()})
		return
	case err != nil:
		s.Log.Warn("organization page: couldn't unlink a code account", "err", err)
		show(http.StatusServiceUnavailable, orgResult{failed: orgChangeFailedText})
		return
	}
	s.Log.Info("organization: code account unlinked", "org", mo.org.ID, "host", held.Host, "owner_id", held.OwnerID, "by", who.Login)
	if len(mo.accounts) == 1 {
		// Its last code account: the page was read through it, so
		// nothing of the organization shows here any more.
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	show(http.StatusOK, orgResult{done: "Disconnected " + name + " from " + mo.org.Name + "."})
}

// linkUnknownText refuses connecting an account whose changes can't be told.
const linkUnknownText = "Mergepace can't tell what connecting it changes just now, so nothing was connected. Try again in 1 minute."

// workspaceSettingsStore says whether a workspace has settings of its own
// (store.DB), for one with no connected account to read them through.
type workspaceSettingsStore interface {
	WorkspaceHasSettings(ctx context.Context, id string) (bool, error)
}

var _ workspaceSettingsStore = (*store.DB)(nil)

// linkPreviewOf is what connecting lc's account (name on screen) to mo
// changes: how many repositories come in, their settings, "Looser:" lines
// first, and who will see them.
func linkPreviewOf(ctx context.Context, s *Server, r *http.Request, c *levelCall, mo *levelWorkspace, lc linkCandidate, name string) (levels.Preview, error) {
	t := joinTarget{mo: mo, c: c}
	from := joinFrom{a: lc.a, repo: lc.repo, name: name, svc: mo.svc}
	pv, err := sourcePreviewOf(ctx, s, r, from, t, levels.ConnectPreview)
	if err != nil {
		return pv, err
	}
	last := len(pv.Lines) - 1
	end := pv.Lines[last]
	pv.Lines = pv.Lines[:last:last]
	db := unkept(s.levelsStore())
	if ws, ok := db.(workspaceSettingsStore); c == nil && ok {
		has, err := ws.WorkspaceHasSettings(ctx, mo.org.ID)
		if err != nil {
			return pv, err
		}
		if has {
			pv.Looser = true
			pv.Lines = append(pv.Lines, "Looser, maybe: "+mo.org.Name+" has rules from before, which its repositories follow from then on. Mergepace can't compare them until an account is connected.")
		}
	}
	people, _ := db.(PeopleStore)
	sees, err := whoSees(ctx, people, t, "Sees them from now on: ")
	if err != nil {
		return pv, err
	}
	pv.Lines = append(pv.Lines, sees, end)
	return pv, nil
}

// linkAsk is Connect's question.
func linkAsk(sp levelSpot, mo *levelWorkspace, a workspaces.Account, name string, pv levels.Preview) *uiLooser {
	page := sp.base() + "/" + workspaceTabPath(orgTabLinked)
	return &uiLooser{ID: "link", Title: "Connect " + name + " to " + mo.org.Name + "?", Lines: pv.Lines,
		Use: &uiAction{Label: "Connect", Post: page, Plain: true, Primary: true,
			Fields: []uiField{{Name: "act", Value: "link"}, {Name: "host", Value: a.Host}, {Name: "owner_id", Value: a.OwnerID},
				{Name: "confirm", Value: "yes"}, {Name: "seen", Value: joinMark(pv)}}},
		Keep: &uiAction{Label: "Not now", Href: page}}
}

// workspaceNamePost is POST /w/{slug}/name: the organization's Owner changes
// its name and address in place. The old address redirects for 90 days
// (RenameWorkspace keeps it), and the answer goes to the new one.
func (s *Server) workspaceNamePost(w http.ResponseWriter, r *http.Request) {
	c, mo, sp, ok := s.orgPost(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	name, slug := strings.TrimSpace(r.PostFormValue("name")), strings.ToLower(strings.TrimSpace(r.PostFormValue("slug")))
	tab := r.PostFormValue("tab")
	if !slices.Contains([]string{orgTabHome, orgTabProjects, orgTabLinked, orgTabPeople, orgTabRules, orgTabHowMuch}, tab) {
		tab = orgTabLinked
	}
	refuse := func(code int, why string) {
		// The form is on Settings › Workspace: shown again there.
		s.renderOrgOwn(w, r, mo, sp, orgTabLinked, code, &orgResult{failed: why, rename: true, name: name, slug: r.PostFormValue("slug")})
	}
	// Without sign-in nobody is signed in: whoever may edit repository
	// settings is its Owner while it has no code account (orgPageRole).
	u := s.orgRoleUser(r, true)
	if s.orgPageRole(ctx, r, c, mo, true) < access.Owner {
		refuse(http.StatusForbidden, orgOwnerOnlyText)
		return
	}
	if slug == "" {
		slug = workspaces.SlugFrom(name)
	}
	if _, err := workspaces.CheckName(name); err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	if err := workspaces.CheckSlug(slug); err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	o, err := mo.svc.Store.RenameWorkspace(ctx, mo.org.ID, name, slug, orgPerson(u), s.Now())
	switch {
	case errors.Is(err, workspaces.ErrNameTaken), errors.Is(err, workspaces.ErrSlugTaken):
		refuse(http.StatusConflict, err.Error())
		return
	case err != nil:
		s.Log.Warn("organization page: couldn't rename the organization", "err", err)
		refuse(http.StatusServiceUnavailable, orgChangeFailedText)
		return
	}
	s.Log.Info("organization: renamed", "org", o.ID, "by", orgPerson(u).Login)
	// The page again at its new address (Post/Redirect/Get).
	to := levelSpot{owner: sp.owner, slug: o.Slug}.base()
	if tab != orgTabHome {
		to += "/" + workspaceTabPath(tab)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// orgDeleteStore is what Delete organization needs (store.DB).
type orgDeleteStore interface {
	DeleteWorkspaceWithData(ctx context.Context, id string, by workspaces.Person, now time.Time) ([]store.WorkspaceAccountDelete, error)
}

// workspaceDeletePost is POST /w/{slug}/delete: Delete organization, for its
// Owner who owns every code account linked to it on the code host (each
// one's data is deleted), read fresh with the session the database
// confirms, after typing its name. Its code accounts' data is deleted in
// batches as "Delete this organization's data" does; the organization
// itself goes at once. The answer is the home page.
func (s *Server) workspaceDeletePost(w http.ResponseWriter, r *http.Request) {
	c, mo, sp, ok := s.orgPost(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	refuse := func(code int, why string) {
		s.renderOrgOwn(w, r, mo, sp, orgTabLinked, code, &orgResult{failed: why})
	}
	u := s.orgRoleUser(r, true)
	if u == nil || s.orgPageRole(ctx, r, c, mo, true) < access.Owner {
		refuse(http.StatusForbidden, orgOwnerOnlyText)
		return
	}
	if !s.ownsEveryAccount(ctx, r, c, mo) {
		refuse(http.StatusForbidden, orgDeleteOwnsAllText)
		return
	}
	if strings.TrimSpace(r.PostFormValue("name")) != mo.org.Name {
		refuse(http.StatusBadRequest, orgDeleteTypeText)
		return
	}
	ldb := s.levelsStore()
	if c != nil {
		ldb = c.db
	}
	db, ok := unkept(ldb).(orgDeleteStore)
	if !ok {
		refuse(http.StatusServiceUnavailable, orgDeleteNoDBText)
		return
	}
	asked, err := db.DeleteWorkspaceWithData(ctx, mo.org.ID, workspaces.Person{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}, s.Now())
	switch {
	case errors.Is(err, store.ErrNoAccountLogin):
		refuse(http.StatusConflict, err.Error())
		return
	case err != nil:
		s.Log.Warn("organization page: couldn't delete the organization", "err", err)
		refuse(http.StatusServiceUnavailable, orgChangeFailedText)
		return
	}
	s.Log.Info("organization: deleted", "org", mo.org.ID, "accounts", len(asked), "by", u.Login)
	s.kickOrgDeletes()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// newOrgPath is New workspace (#5095, #681; docs/design/workspace, "New
// workspace"): its name and where its code is, on one page. It is not under /w/ so that no
// organization's address can take its place.
const newOrgPath = "/organizations/new"

// newOrgView is New organization's page.
type newOrgView struct {
	Answer, Post, Name, Failed string
	// CanMake is false when the person can't make one (Failed says what to
	// do), so the form is left out.
	CanMake bool
	// Code is "Where's the code?": the code accounts the person can take,
	// then Skip for now; nil when there is none to take. Install adds one
	// more on the code host ("" when it can't be offered), and Partly says
	// not every code account could be checked in time.
	Code    *uiChoices
	Install string
	Partly  bool
	// Ask is what connecting the account picked changes, asked before
	// anything is made; the form is then left out.
	Ask *uiLooser
}

// newOrgSkip is the choice of no code account yet.
const newOrgSkip = "skip"

const (
	newOrgAccountGoneText = "That account can't be used for a new workspace any more: it was set up in another one, or you don't own it. Pick again."
	newOrgNeedsSignInText = "Sign in to make a workspace."
	newOrgNotAllowedText  = "Only people who may change this server's settings can make a workspace here. Ask one of them to make it for you."
	newOrgOffText         = "Workspaces aren't on for this server yet. Ask whoever runs it to turn them on."
)

// newOrgMaker is who is making an organization on r (read fresh) and
// whether they may: a person signed in; without sign-in, whoever may
// edit repository settings (docs/design/orgs, "Server file, API and
// MCP"). Access keys never make one.
func (s *Server) newOrgMaker(r *http.Request) (workspaces.Person, bool) {
	if agentCall(r) {
		return workspaces.Person{}, false
	}
	if s.Auth == nil {
		return workspaces.Person{}, s.noSignInEditor(r.Context(), r, true)
	}
	u := s.orgRoleUser(r, true)
	return orgPerson(u), u != nil
}

// newOrgCodeWait bounds asking the code host which code accounts the
// person owns, while New workspace waits (pageWait).
const newOrgCodeWait = 2 * time.Second

// newWorkspaceStore is what New workspace needs to take the workspace
// Mergepace made by itself for a code account (store.DB).
type newWorkspaceStore interface {
	WorkspaceNotSetUp(ctx context.Context, id string) (bool, error)
	TakeNewWorkspace(ctx context.Context, a workspaces.Account, name, slug string, by workspaces.Person, now time.Time) (workspaces.Workspace, error)
}

// newOrgAccount is a code account New workspace offers.
type newOrgAccount struct {
	linkCandidate
	// own is the workspace Mergepace made for it, which nobody has set up
	// and the new one takes the place of; zero when it is in none.
	own workspaces.Workspace
}

// key is the account's value in the form.
func (a newOrgAccount) key() string { return a.a.Host + ":" + a.a.OwnerID }

// newOrgAccounts is the code accounts the person on r may start a new
// workspace with: of their own repositories, owned by them on the code
// host (asked again when fresh; without sign-in, any), and in no workspace
// or in one nobody has set up. One in a workspace people use is left out:
// moving it is #235. all is false when one couldn't be checked.
func newOrgAccounts(ctx context.Context, s *Server, r *http.Request, fresh bool) (out []newOrgAccount, all bool) {
	db := s.levelsStore()
	ostore, ok := workspacesStoreOf(db)
	if !ok {
		return nil, true
	}
	taker, _ := unkept(db).(newWorkspaceStore)
	svc := workspaces.Service{Store: ostore, Now: s.Now}
	u := s.orgRoleUser(r, fresh)
	noSignIn := u == nil && s.noSignInEditor(ctx, r, fresh)
	all = true
	for _, lc := range s.linkCandidatesOf(ctx, r, nil) {
		if !noSignIn {
			if u == nil {
				return nil, true
			}
			h := webHostRoles{s: s, r: r, u: u, via: map[workspaces.Account]string{accountKey(lc.a): lc.repo}, known: map[workspaces.Account]bool{}}
			got, err := h.AccountRole(ctx, lc.a, orgPerson(u), fresh)
			if err != nil {
				all = false
				continue
			}
			if got != codehost.RoleOwner {
				continue
			}
		}
		own, linked, err := svc.ForRepo(ctx, lc.a.Host, lc.a.OwnerID)
		if err == nil && linked {
			free := false
			if taker != nil {
				free, err = taker.WorkspaceNotSetUp(ctx, own.ID)
			}
			if err == nil && !free {
				continue
			}
		}
		if err != nil {
			all = false
			continue
		}
		out = append(out, newOrgAccount{linkCandidate: lc, own: own})
	}
	return out, all
}

// newOrgForm is New workspace's form with name typed and picked (an
// account's key; anything else is newOrgSkip) on: no account is picked in
// advance.
func newOrgForm(s *Server, r *http.Request, name, picked string) *newOrgView {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(newOrgCodeWait))
	defer cancel()
	v := &newOrgView{CanMake: true, Name: name, Install: s.installURLCached()}
	accounts, all := newOrgAccounts(ctx, s, r, false)
	v.Partly = !all
	if len(accounts) == 0 {
		return v
	}
	_, uid := s.userID(r)
	c := &uiChoices{Name: "code", Label: "Where's the code?"}
	on := false
	for _, a := range accounts {
		words := accountWords(a.a, a.a.Host, uid)
		item := uiChoice{Value: a.key(), Title: strings.ToUpper(words[:1]) + words[1:], On: a.key() == picked}
		if a.own.ID != "" {
			item.Line = "Now in workspace " + a.own.Name + ", which nobody has set up: it takes the new name"
		}
		on = on || item.On
		c.Items = append(c.Items, item)
	}
	c.Items = append(c.Items, uiChoice{Value: newOrgSkip, Title: "Skip for now", Line: "Link your code later", On: !on})
	v.Code = c
	return v
}

// renderNewOrg answers with New organization's page, code as its status.
func (s *Server) renderNewOrg(w http.ResponseWriter, r *http.Request, code int, v *newOrgView) {
	v.Post = newOrgPath
	if v.Answer == "" {
		v.Answer = "Name your workspace"
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "levels", "layout.html", s.page(r, pageData{Title: "New workspace", Level: &levelPage{NewOrg: v}}))
}

// newWorkspacePage is GET /organizations/new.
func (s *Server) newWorkspacePage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.newOrgMaker(r); !ok {
		text := newOrgNotAllowedText
		if s.Auth != nil && s.orgRoleUser(r, false) == nil {
			text = newOrgNeedsSignInText
		}
		s.renderNewOrg(w, r, http.StatusForbidden, &newOrgView{Failed: text})
		return
	}
	if _, ok := workspacesStoreOf(s.levelsStore()); !ok || !s.levelsOn(r.Context()) {
		s.renderNewOrg(w, r, http.StatusNotFound, &newOrgView{Failed: newOrgOffText})
		return
	}
	s.renderNewOrg(w, r, http.StatusOK, newOrgForm(s, r, "", ""))
}

// newWorkspacePost is POST /organizations/new: it makes the organization with
// the name (its address from the name; the daily cap and the cap per
// person apply, refused with what to do) and the code account picked,
// read fresh, and opens its page; with none picked, its Linked tab, where
// code is linked. A name that is empty or taken shows the form
// again with what to change.
func (s *Server) newWorkspacePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "This form is too large to read.", http.StatusRequestEntityTooLarge)
		return
	}
	by, ok := s.newOrgMaker(r)
	if !ok {
		s.renderNewOrg(w, r, http.StatusForbidden, &newOrgView{Failed: newOrgNotAllowedText})
		return
	}
	ostore, ok := workspacesStoreOf(s.levelsStore())
	if !ok || !s.levelsOn(r.Context()) {
		s.renderNewOrg(w, r, http.StatusNotFound, &newOrgView{Failed: newOrgOffText})
		return
	}
	name, picked := strings.TrimSpace(r.PostFormValue("name")), r.PostFormValue("code")
	refuse := func(code int, why string) {
		v := newOrgForm(s, r, name, picked)
		v.Failed = why
		s.renderNewOrg(w, r, code, v)
	}
	if _, err := workspaces.CheckName(name); err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	var from *newOrgAccount
	if picked != "" && picked != newOrgSkip {
		accounts, _ := newOrgAccounts(r.Context(), s, r, true)
		if i := slices.IndexFunc(accounts, func(a newOrgAccount) bool { return a.key() == picked }); i >= 0 {
			from = &accounts[i]
		} else {
			refuse(http.StatusConflict, newOrgAccountGoneText)
			return
		}
	}
	svc := workspaces.Service{Store: ostore, Now: s.Now}
	if from != nil && from.own.ID == "" {
		ask, err := newOrgAsk(r.Context(), s, r, name, *from)
		if err != nil {
			s.Log.Warn("new workspace: couldn't preview connecting an account", "err", err)
			refuse(http.StatusServiceUnavailable, linkUnknownText)
			return
		}
		if ask != nil {
			s.renderNewOrg(w, r, http.StatusOK, &newOrgView{Answer: "Nothing is made yet", Ask: ask})
			return
		}
	}
	var o workspaces.Workspace
	var err error
	if from != nil && from.own.ID != "" {
		o, err = unkept(s.levelsStore()).(newWorkspaceStore).TakeNewWorkspace(r.Context(), from.a, name, workspaces.SlugFrom(name), by, s.Now())
	} else {
		o, err = svc.Make(r.Context(), name, by)
	}
	var full *orglimits.FullError
	switch {
	case errors.Is(err, workspaces.ErrNameTaken), errors.Is(err, workspaces.ErrSlugTaken):
		refuse(http.StatusConflict, err.Error())
		return
	case errors.Is(err, workspaces.ErrLinkedElsewhere), errors.Is(err, workspaces.ErrNotLinked):
		refuse(http.StatusConflict, newOrgAccountGoneText)
		return
	case errors.As(err, &full):
		refuse(http.StatusTooManyRequests, full.Error())
		return
	case err != nil:
		s.Log.Warn("new organization: couldn't make the organization", "err", err)
		refuse(http.StatusServiceUnavailable, orgChangeFailedText)
		return
	}
	s.Log.Info("organization: made", "org", o.ID, "by", by.Login)
	var linkErr error
	if from != nil && from.own.ID == "" {
		// Made, but not linked: its Linked tab offers the account again.
		if linkErr = svc.Link(r.Context(), o.ID, from.a, by); linkErr != nil {
			s.Log.Warn("new workspace: couldn't link the code account", "org", o.ID, "err", linkErr)
		}
	}
	to := workspaceSlugPath(o.Slug)
	if from == nil || linkErr != nil {
		to += "/" + workspaceTabPath(orgTabLinked)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// newOrgAsk is the question before a workspace named name is made and from,
// an account in no workspace, connected to it: what that changes in its
// repositories. nil: the person said yes to exactly that. The new workspace
// has no rules or people of its own yet, so nothing else changes.
func newOrgAsk(ctx context.Context, s *Server, r *http.Request, name string, from newOrgAccount) (*uiLooser, error) {
	_, uid := s.userID(r)
	account := accountWords(from.a, from.a.Host, uid)
	pv, err := sourcePreviewOf(ctx, s, r, joinFrom{a: from.a, repo: from.repo, name: account},
		joinTarget{mo: &levelWorkspace{org: workspaces.Workspace{Name: name}}}, levels.ConnectPreview)
	if err != nil {
		return nil, err
	}
	if r.PostFormValue("confirm") == "yes" && r.PostFormValue("seen") == joinMark(pv) {
		return nil, nil
	}
	return &uiLooser{ID: "new-org-ask", Title: "Make workspace " + name + " and connect " + account + "?", Lines: pv.Lines,
		Use: &uiAction{Label: "Make and connect", Post: newOrgPath, Plain: true, Primary: true,
			Fields: []uiField{{Name: "name", Value: name}, {Name: "code", Value: from.key()}, {Name: "confirm", Value: "yes"}, {Name: "seen", Value: joinMark(pv)}}},
		Keep: &uiAction{Label: "Not now", Href: newOrgPath}}, nil
}

// After installing (#756; docs/design/workspace, "One person, a big
// organization"): installing Mergepace on a code account makes a workspace
// named after it at once. Someone who is already an Admin of a workspace
// people set up is asked one question first: "Add GitHub organization
// fabrikam to workspace Fabrikam, or make a new workspace?", with the
// existing one picked. Adding it moves the account out of the workspace
// just made for it (JoinWorkspace: only while nobody has set that one up)
// and under the rules of the one picked, which may be looser: then the
// "Looser:" list shows first and nothing moves without a yes. Making a new
// workspace keeps the one just made, now theirs, so the question isn't
// asked again.

// joinPath is where the question posts.
const joinPath = "/installed/workspace"

// joinNew is the choice of keeping the new workspace.
const joinNew = "new"

// joinTargetsMax bounds the workspaces the question offers, and
// joinPreviewMax the repositories its preview lists one by one.
const (
	joinTargetsMax = 10
	joinPreviewMax = 20
)

// joinWait bounds working out the question on the page that follows the
// install (pageWait): past it, the first run shows without it.
const joinWait = 2 * time.Second

const (
	joinGoneText     = "That workspace can't take it now: you're no longer an admin of it, or it was deleted. Pick again."
	joinUnknownText  = "Mergepace can't tell what adding it changes just now, so nothing was moved. Try again in 1 minute."
	joinSetUpText    = "Nothing was moved: the workspace Mergepace made for it was set up meanwhile. Open Settings › Workspace to see where it is."
	joinNotOwnerText = "Only an owner of this account on the code host can pick its workspace. Ask one of them to install Mergepace on it again."
)

// joinStore is what the question needs of the store (store.DB).
type joinStore interface {
	newWorkspaceStore
	JoinWorkspace(ctx context.Context, a workspaces.Account, to string, by workspaces.Person) (workspaces.Workspace, error)
}

var _ joinStore = (*store.DB)(nil)

// joinAsk is the question, on the first run's screen (template "join-ask").
type joinAsk struct {
	Post, Repo string
	Choices    *uiChoices
	// Looser asks before adding it where something gets looser; Failed
	// says why nothing changed.
	Looser *uiLooser
	Failed *uiNotice
}

// joinFrom is the code account just installed, while it is in the
// workspace Mergepace made for it that nobody has set up.
type joinFrom struct {
	a    workspaces.Account
	repo string // one of its repositories the person can see
	name string // as the screen names it ("GitHub organization fabrikam")
	own  workspaces.Workspace
	svc  workspaces.Service
	db   joinStore
}

// joinTarget is a workspace the person is Admin of that the account may
// join: c is nil for one with no code account yet.
type joinTarget struct {
	mo *levelWorkspace
	c  *levelCall
}

// joinSourceOf is repo's code account, when it is in the workspace
// Mergepace made for it and nobody has set up; false otherwise (or when
// it can't be read: then nothing is asked).
func joinSourceOf(ctx context.Context, s *Server, r *http.Request, repo string) (joinFrom, bool) {
	db := s.levelsStore()
	ostore, ok := workspacesStoreOf(db)
	js, ok2 := unkept(db).(joinStore)
	if !ok || !ok2 || !s.levelsOn(ctx) {
		return joinFrom{}, false
	}
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || sr.Host == "" || sr.OwnerID == "" {
		return joinFrom{}, false
	}
	owner, _, _ := strings.Cut(repo, "/")
	a := workspaces.Account{Host: sr.Host, OwnerID: sr.OwnerID, Login: cmp.Or(sr.OwnerLogin, owner)}
	svc := workspaces.Service{Store: ostore, Now: s.Now}
	own, linked, err := svc.ForRepo(ctx, a.Host, a.OwnerID)
	if err != nil || !linked {
		return joinFrom{}, false
	}
	if free, err := js.WorkspaceNotSetUp(ctx, own.ID); err != nil || !free {
		return joinFrom{}, false
	}
	_, uid := s.userID(r)
	return joinFrom{a: a, repo: repo, name: accountWords(a, a.Host, uid), own: own, svc: svc, db: js}, true
}

// joinTargetsOf is the workspaces people set up that the person on r is
// Admin of, other than from's own, by name: those of the code accounts of
// their repositories, then those they made with no code account yet. fresh
// reads their roles again (for a change).
func joinTargetsOf(ctx context.Context, s *Server, r *http.Request, from joinFrom, fresh bool) []joinTarget {
	return adminWorkspacesOf(ctx, s, r, from, false, fresh)
}

// adminWorkspacesOf is joinTargetsOf, with the workspaces Mergepace made by
// itself and nobody set up only when made says so.
func adminWorkspacesOf(ctx context.Context, s *Server, r *http.Request, from joinFrom, made, fresh bool) []joinTarget {
	u := s.orgRoleUser(r, fresh)
	if u == nil {
		return nil
	}
	seen := map[string]bool{from.own.ID: true}
	var out []joinTarget
	for _, lc := range s.linkCandidatesOf(ctx, r, nil) {
		if len(out) == joinTargetsMax {
			break
		}
		o, linked, err := from.svc.ForRepo(ctx, lc.a.Host, lc.a.OwnerID)
		if err != nil || !linked || seen[o.ID] {
			continue
		}
		seen[o.ID] = true
		if free, err := from.db.WorkspaceNotSetUp(ctx, o.ID); err != nil || free && !made {
			continue // one nobody set up is no workspace they have
		}
		c, _, _ := s.readLevelOf(ctx, r, levelSpot{owner: lc.a.Login})
		if c == nil {
			continue
		}
		mo := s.levelWorkspaceOf(ctx, c)
		if mo == nil || mo.org.ID != o.ID || s.orgPageRole(ctx, r, c, mo, fresh) < access.Admin {
			continue
		}
		out = append(out, joinTarget{mo: mo, c: c})
	}
	if lister, ok := from.svc.Store.(orgsMadeStore); ok && len(out) < joinTargetsMax {
		list, err := lister.WorkspacesMadeWithNoAccount(ctx, strconv.FormatInt(u.ID, 10), joinTargetsMax)
		if err == nil {
			for _, o := range list {
				mo := &levelWorkspace{org: o, svc: from.svc}
				if len(out) < joinTargetsMax && !seen[o.ID] && s.orgPageRole(ctx, r, nil, mo, fresh) >= access.Admin {
					seen[o.ID] = true
					out = append(out, joinTarget{mo: mo})
				}
			}
		}
	}
	slices.SortFunc(out, func(x, y joinTarget) int {
		return cmp.Compare(strings.ToLower(x.mo.org.Name), strings.ToLower(y.mo.org.Name))
	})
	return out
}

// joinQuestion is the question for repo just installed, nil when it isn't
// asked: its code account isn't in a workspace Mergepace just made, or the
// person is Admin of no other workspace.
func joinQuestion(ctx context.Context, s *Server, r *http.Request, repo string) (*joinAsk, string) {
	ctx, cancel := context.WithTimeout(ctx, pageWait(joinWait))
	defer cancel()
	from, ok := joinSourceOf(ctx, s, r, repo)
	if !ok {
		return nil, ""
	}
	targets := joinTargetsOf(ctx, s, r, from, false)
	if len(targets) == 0 {
		return nil, ""
	}
	return joinForm(from, targets, ""), joinTitle(from, targets)
}

// joinTitle is the question's words: the design's, with the workspace
// named when there is one to pick.
func joinTitle(from joinFrom, targets []joinTarget) string {
	if len(targets) == 1 {
		return "Add " + from.name + " to workspace " + targets[0].mo.org.Name + ", or make a new workspace?"
	}
	return "Add " + from.name + " to one of your workspaces, or make a new workspace?"
}

// joinForm is the question's choices, picked on (a workspace's ID, or
// joinNew; "" picks the first workspace).
func joinForm(from joinFrom, targets []joinTarget, picked string) *joinAsk {
	c := &uiChoices{Name: "to", Label: "Where " + from.name + " goes"}
	for i, t := range targets {
		name := t.mo.org.Name
		c.Items = append(c.Items, uiChoice{Value: t.mo.org.ID, Title: "Add it to " + name,
			Line: "Its repositories take " + name + "'s rules, and " + name + "'s people see them.",
			On:   picked == t.mo.org.ID || (picked == "" && i == 0)})
	}
	c.Items = append(c.Items, uiChoice{Value: joinNew, Title: "Make a new workspace",
		Line: "Named " + from.own.Name + ", with you as its owner. You can rename it in Settings.", On: picked == joinNew})
	if !slices.ContainsFunc(c.Items, func(x uiChoice) bool { return x.On }) {
		c.Items[0].On = true
	}
	return &joinAsk{Post: joinPath, Repo: from.repo, Choices: c}
}

// joinPreviewOf is what adding from's code account to t changes, in
// levels.LinkPreview's words: each of its repositories the person can see
// (at most joinPreviewMax; past that the rest count as looser, as
// Mergepace can't list them: fail closed). An error when a chain can't be
// read: the caller then moves nothing.
func joinPreviewOf(ctx context.Context, s *Server, r *http.Request, from joinFrom, t joinTarget) (levels.Preview, error) {
	return sourcePreviewOf(ctx, s, r, from, t, levels.LinkPreview)
}

// sourcePreviewOf is joinPreviewOf in the words of preview.
func sourcePreviewOf(ctx context.Context, s *Server, r *http.Request, from joinFrom, t joinTarget, preview func(account, org string, moves []levels.Move, server levels.Level) (levels.Preview, error)) (levels.Preview, error) {
	var repos []string
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		if owner, _, _ := strings.Cut(repo, "/"); strings.EqualFold(owner, from.a.Login) {
			repos = append(repos, repo)
		}
	}
	slices.SortFunc(repos, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	repos = slices.Compact(repos)
	var org *levels.Level
	if t.c != nil {
		org = t.c.chain.Chain().Org
	}
	var moves []levels.Move
	for _, repo := range repos[:min(len(repos), joinPreviewMax)] {
		rc := &levelCall{db: s.levelsStore()}
		if err := s.loadRepoLevel(ctx, rc, repo); err != nil {
			return levels.Preview{}, err
		}
		before := rc.chain.Chain()
		moves = append(moves, levels.Move{Repo: repo, Before: before, After: levels.Chain{Org: org, Repo: before.Repo}})
	}
	server, _ := s.serverLevel()
	pv, err := preview(from.name, t.mo.org.Name, moves, server)
	if err != nil {
		return levels.Preview{}, err
	}
	if more := len(repos) - len(moves); more > 0 {
		last := len(pv.Lines) - 1
		pv.Lines = slices.Insert(pv.Lines, last, "Looser, maybe: "+wording.Count(more, "more repository", "more repositories")+" of it aren't listed here, so Mergepace counts them as looser.")
		pv.Looser = true
	}
	return pv, nil
}

// joinMark is a short mark of a preview's lines: a yes counts only for the
// lines that were shown.
func joinMark(pv levels.Preview) string {
	h := sha256.Sum256([]byte(strings.Join(pv.Lines, "\n")))
	return hex.EncodeToString(h[:8])
}

// installedJoinPost is POST /installed/workspace: the answer to the
// question, for an owner of the code account on its host (read fresh).
// to=new keeps the workspace Mergepace made for it, now theirs; a
// workspace's ID adds it there, for its Admin (read fresh), after the
// "Looser:" list and a yes when anything gets looser. Then the first run
// goes on. Once the account's workspace is set up, there is nothing left
// to ask, and the first run goes on.
func installedJoinPost(s *Server, w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "This form is too large to read.", http.StatusRequestEntityTooLarge)
		return
	}
	ctx := r.Context()
	repo := r.PostFormValue("repo")
	if !slices.Contains(s.myReposNow(r), repo) {
		http.Error(w, "You can't open this repository. Go back and pick one of yours.", http.StatusNotFound)
		return
	}
	u := s.orgRoleUser(r, true)
	if u == nil {
		http.Error(w, levelSignInText, http.StatusForbidden)
		return
	}
	from, ok := joinSourceOf(ctx, s, r, repo)
	if !ok {
		joinGoOn(w, r, s, repo)
		return
	}
	who := orgPerson(u)
	to := r.PostFormValue("to")
	targets := joinTargetsOf(ctx, s, r, from, true)
	again := func(code int, failed string, looser *uiLooser) {
		q := joinForm(from, targets, to)
		if failed != "" {
			q.Failed = &uiNotice{Tone: toneBad, Text: failed}
		}
		q.Looser = looser
		renderJoin(w, r, s, code, q, joinTitle(from, targets))
	}
	h := webHostRoles{s: s, r: r, u: u, via: map[workspaces.Account]string{accountKey(from.a): from.repo}, known: map[workspaces.Account]bool{}}
	if got, err := h.AccountRole(ctx, from.a, who, true); err != nil || got != codehost.RoleOwner {
		again(http.StatusForbidden, joinNotOwnerText, nil)
		return
	}
	if to == joinNew {
		// Theirs now, under the name it has: never asked again.
		if _, err := from.db.TakeNewWorkspace(ctx, from.a, from.own.Name, from.own.Slug, who, s.Now()); err != nil {
			s.Log.Warn("after installing: couldn't keep the new workspace", "org", from.own.ID, "err", err)
		}
		joinGoOn(w, r, s, repo)
		return
	}
	i := slices.IndexFunc(targets, func(t joinTarget) bool { return t.mo.org.ID == to })
	if i < 0 {
		again(http.StatusConflict, joinGoneText, nil)
		return
	}
	t := targets[i]
	pv, err := joinPreviewOf(ctx, s, r, from, t)
	if err != nil {
		s.Log.Warn("after installing: couldn't preview adding the account", "err", err)
		again(http.StatusServiceUnavailable, joinUnknownText, nil)
		return
	}
	if pv.Looser && (r.PostFormValue("confirm") != "yes" || r.PostFormValue("seen") != joinMark(pv)) {
		fields := []uiField{{Name: "repo", Value: repo}, {Name: "to", Value: to}}
		again(http.StatusOK, "", &uiLooser{ID: "join", Title: "Add " + from.name + " to " + t.mo.org.Name + "?", Lines: pv.Lines,
			Use: &uiAction{Label: "Add it", Post: joinPath, Plain: true, Primary: true,
				Fields: append(slices.Clone(fields), uiField{Name: "confirm", Value: "yes"}, uiField{Name: "seen", Value: joinMark(pv)})},
			Keep: &uiAction{Label: "Make a new workspace instead", Post: joinPath, Plain: true,
				Fields: []uiField{{Name: "repo", Value: repo}, {Name: "to", Value: joinNew}}}})
		return
	}
	_, err = from.db.JoinWorkspace(ctx, from.a, t.mo.org.ID, who)
	switch {
	case errors.Is(err, workspaces.ErrLinkedElsewhere), errors.Is(err, workspaces.ErrNotLinked):
		again(http.StatusConflict, joinSetUpText, nil)
		return
	case errors.Is(err, workspaces.ErrNotFound):
		again(http.StatusConflict, joinGoneText, nil)
		return
	case errors.Is(err, workspaces.ErrTooManyAccounts):
		again(http.StatusConflict, err.Error(), nil)
		return
	case err != nil:
		s.Log.Warn("after installing: couldn't add the account", "err", err)
		again(http.StatusServiceUnavailable, orgChangeFailedText, nil)
		return
	}
	s.Log.Info("workspace: installed account added", "org", t.mo.org.ID, "host", from.a.Host, "owner_id", from.a.OwnerID, "by", who.Login)
	joinGoOn(w, r, s, repo)
}

// renderJoin answers with the first run for q's repository, the question
// on its screen.
func renderJoin(w http.ResponseWriter, r *http.Request, s *Server, code int, q *joinAsk, title string) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.page(r, pageData{Title: "Get started", Repos: s.myReposNow(r)})
	d.First = s.firstRunFor(r.Context(), r, q.Repo)
	d.First.ask(q, title)
	d.Repo = q.Repo
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "home", "layout.html", d)
}

// joinGoOn sends the person on to the first run's screen for repo.
func joinGoOn(w http.ResponseWriter, r *http.Request, s *Server, repo string) {
	fr := s.firstRunFor(r.Context(), r, repo)
	http.Redirect(w, r, firstRunHref(repo, cmp.Or(fr.Open, stepTour)), http.StatusSeeOther)
}

// Move to another workspace (#1199; docs/design/workspace, "Connected
// source"): on each connected account, for someone who is Admin of this
// workspace and of another one. Pressed, it asks which workspace where there
// are several, then shows what the move changes, "Looser:" lines first and who
// gains and loses access, and moves nothing without a yes to exactly those
// lines. Both roles are read fresh each time.

// Sentences of the move.
const (
	moveNoneText    = "Nothing was moved: you're an admin of no other workspace. Make one, or ask an admin of the one you want for the Admin role there."
	moveUnknownText = "Mergepace can't tell what moving it changes just now, so nothing was moved. Try again in 1 minute."
	moveGoneText    = "Nothing was moved: it isn't in this workspace any more. Reload the page."
)

// moveStore is what the move needs of the store (store.DB).
type moveStore interface {
	joinStore
	MoveWorkspaceSource(ctx context.Context, from, to string, a workspaces.Account, by workspaces.Person) (workspaces.Workspace, error)
	HostOrgRepoNames(ctx context.Context, host, ownerID string) ([]string, error)
}

var _ moveStore = (*store.DB)(nil)

// moveAsk is the move's question: which workspace (Choices), or, with one
// picked, what changes (Ask).
type moveAsk struct {
	Title   string
	Fields  []uiField
	Choices *uiChoices
	Ask     *uiLooser
}

// moveFrom is a, one of mo's connected accounts, as the first run's question
// names one; false on a store that can't move it.
func moveFrom(s *Server, r *http.Request, mo *levelWorkspace, a workspaces.Account) (joinFrom, moveStore, bool) {
	db, ok := unkept(s.levelsStore()).(moveStore)
	_, uid := s.userID(r)
	return joinFrom{a: a, name: accountWords(a, a.Host, uid), own: mo.org, svc: mo.svc, db: db}, db, ok
}

// moveTargetsOf is the workspaces the person on r may move an account of mo
// to: the others they are Admin of.
func moveTargetsOf(ctx context.Context, s *Server, r *http.Request, mo *levelWorkspace, fresh bool) []joinTarget {
	from, _, ok := moveFrom(s, r, mo, workspaces.Account{})
	if !ok {
		return nil
	}
	return adminWorkspacesOf(ctx, s, r, from, true, fresh)
}

// movePreviewOf is what moving from's account to t changes: the settings of
// its repositories, then its projects, its key and who sees it.
func movePreviewOf(ctx context.Context, s *Server, r *http.Request, db moveStore, from joinFrom, t joinTarget) (levels.Preview, error) {
	pv, err := sourcePreviewOf(ctx, s, r, from, t, levels.MoveSourcePreview)
	if err != nil {
		return pv, err
	}
	// A repository of it the person can't see is never named, but it changes
	// too: Mergepace can't show how, so it counts as looser.
	names, err := db.HostOrgRepoNames(ctx, from.a.Host, from.a.OwnerID)
	if err != nil {
		return pv, err
	}
	mine := s.levelRepos(r, s.myRepos(r))
	hidden := slices.ContainsFunc(names, func(n string) bool {
		return !slices.ContainsFunc(mine, func(m string) bool { return strings.EqualFold(m, n) })
	})
	last := len(pv.Lines) - 1
	end := pv.Lines[last]
	pv.Lines = pv.Lines[:last:last]
	if hidden {
		pv.Looser = true
		pv.Lines = append(pv.Lines, "Looser, maybe: it has repositories you can't see here, so Mergepace counts them as looser.")
	}
	people, _ := db.(PeopleStore)
	gain, err := whoSees(ctx, people, t, "Gains access: ")
	if err != nil {
		return pv, err
	}
	pv.Lines = append(pv.Lines, gain,
		"Loses access: everyone whose role is in "+from.own.Name+" only. People who can open its repositories on "+hostName+" keep that access.",
		"Its repositories leave the projects of "+from.own.Name+" and keep their own changes. Its key, its launchers and this month's counts move with it.",
		end)
	return pv, nil
}

// whoSees is levels.WhoSees for t, from the roles given in its workspace.
func whoSees(ctx context.Context, people PeopleStore, t joinTarget, lead string) (string, error) {
	name, connected := t.mo.org.Name, t.c != nil
	if people == nil {
		return levels.WhoSees(ctx, nil, name, levels.Seers{}, connected, lead)
	}
	grants, err := people.LevelGrants(ctx, levels.Org, t.mo.org.ID)
	if err != nil {
		return "", err
	}
	var seers levels.Seers
	for _, g := range grants {
		if g.GranteeKind == store.GranteeGroup {
			seers.Groups++
		} else if id, err := strconv.ParseInt(g.Grantee, 10, 64); err == nil {
			seers.Accounts = append(seers.Accounts, id)
		}
	}
	return levels.WhoSees(ctx, people, name, seers, connected, lead)
}

// moveSourcePost is act=move on Settings › Workspace, for mo's connected
// account a; show answers with the page.
func moveSourcePost(ctx context.Context, s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, mo *levelWorkspace, a workspaces.Account, show func(int, orgResult)) {
	fail := func(code int, why string) { show(code, orgResult{failed: why}) }
	i := slices.IndexFunc(mo.accounts, func(l workspaces.Account) bool { return accountKey(l) == accountKey(a) })
	if i < 0 || c == nil {
		fail(http.StatusConflict, moveGoneText)
		return
	}
	a = mo.accounts[i]
	from, db, ok := moveFrom(s, r, mo, a)
	u := s.orgRoleUser(r, true)
	if !ok || u == nil {
		fail(http.StatusServiceUnavailable, orgChangeFailedText)
		return
	}
	who, h := orgPerson(u), s.orgHostRoles(ctx, r, u, c, mo)
	role := s.orgPageRole(ctx, r, c, mo, true)
	if role < access.Admin {
		fail(http.StatusForbidden, workspaces.ErrMoveNeedsAdmin.Error())
		return
	}
	targets := moveTargetsOf(ctx, s, r, mo, true)
	to := r.PostFormValue("to")
	fields := []uiField{{Name: "act", Value: "move"}, {Name: "host", Value: a.Host}, {Name: "owner_id", Value: a.OwnerID}}
	switch {
	case len(targets) == 0:
		fail(http.StatusForbidden, moveNoneText)
		return
	case to == "" && len(targets) > 1:
		choices := &uiChoices{Name: "to", Label: "Workspace"}
		for i, t := range targets {
			choices.Items = append(choices.Items, uiChoice{Value: t.mo.org.ID, Title: t.mo.org.Name, On: i == 0})
		}
		show(http.StatusOK, orgResult{move: &moveAsk{Title: "Move " + from.name + " to which workspace?", Fields: fields, Choices: choices}})
		return
	case to == "":
		to = targets[0].mo.org.ID
	}
	i = slices.IndexFunc(targets, func(t joinTarget) bool { return t.mo.org.ID == to })
	if i < 0 {
		// Not one of theirs, or not any more: the same words either way.
		fail(http.StatusForbidden, workspaces.ErrMoveNeedsAdmin.Error())
		return
	}
	t := targets[i]
	pv, err := movePreviewOf(ctx, s, r, db, from, t)
	if err != nil {
		s.Log.Warn("workspace settings: couldn't preview moving an account", "org", mo.org.ID, "err", err)
		fail(http.StatusServiceUnavailable, moveUnknownText)
		return
	}
	// adminWorkspacesOf read the role in t fresh: Admin at least.
	if err := workspaces.MayMove(ctx, a, role, access.Admin, pv.Looser, who, h); err != nil {
		fail(http.StatusForbidden, err.Error())
		return
	}
	if r.PostFormValue("confirm") != "yes" || r.PostFormValue("seen") != joinMark(pv) {
		page := levelSpot{owner: mo.org.Slug, slug: mo.org.Slug}.base() + "/" + workspaceTabPath(orgTabLinked)
		show(http.StatusOK, orgResult{move: &moveAsk{Ask: &uiLooser{ID: "move", Title: "Move " + from.name + " to " + t.mo.org.Name + "?", Lines: pv.Lines,
			Use: &uiAction{Label: "Move it", Post: page, Plain: true, Primary: true,
				Fields: append(fields, uiField{Name: "to", Value: to}, uiField{Name: "confirm", Value: "yes"}, uiField{Name: "seen", Value: joinMark(pv)})},
			Keep: &uiAction{Label: "Keep it here", Href: page}}}})
		return
	}
	o, err := db.MoveWorkspaceSource(ctx, mo.org.ID, to, a, who)
	switch {
	case errors.Is(err, workspaces.ErrNotLinked), errors.Is(err, workspaces.ErrNotFound):
		fail(http.StatusConflict, moveGoneText)
		return
	case errors.Is(err, workspaces.ErrTooManyAccounts):
		fail(http.StatusConflict, err.Error())
		return
	case err != nil:
		s.Log.Warn("workspace settings: couldn't move an account", "org", mo.org.ID, "err", err)
		fail(http.StatusServiceUnavailable, orgChangeFailedText)
		return
	}
	s.Log.Info("workspace: account moved", "from", mo.org.ID, "to", o.ID, "host", a.Host, "owner_id", a.OwnerID, "by", who.Login)
	if len(mo.accounts) == 1 {
		// Its last account: this page was read through it. Its new
		// workspace shows it.
		http.Redirect(w, r, levelSpot{owner: o.Slug, slug: o.Slug}.base()+"/"+workspaceTabPath(orgTabLinked), http.StatusSeeOther)
		return
	}
	show(http.StatusOK, orgResult{done: "Moved " + from.name + " to " + o.Name + ". Its repositories take " + o.Name + "'s rules now."})
}

// Settings › Workspace › Documents (#1141; docs/design/access,
// "Connections" and "Screens"): each doc source that reads only through a
// workspace's connection (Confluence today), drawn from its Spec, with its
// state and one button for an admin of the workspace: Connect, or Change.
// Every press goes through the workspace's integrations API's own handler
// (callWorkspaceIntegration), so its checks are the API's: who may
// connect, change a connection in use or widen it, and which
// repositories it may serve. The section reads only the database and the
// kept repository list: it never waits on the code host or the source.

// Sentences of Documents.
const (
	docsWhat      = "Sources of pages that Rules can list, connected once for the whole workspace. Only the repositories you pick get what is read."
	docsOnlyAdmin = "Only an admin of this workspace can connect a source or change one. Ask one of them."
	docsCantRead  = "The saved connections can't be read just now. Reload the page in a minute."
	docsGone      = "Nothing was changed: that source can't be connected here. Reload the page and try again."
	docsNoRepo    = "None of your private repositories here can be picked yet. A public repository never gets private pages."
)

// docsView is Documents.
type docsView struct {
	What  string
	Rows  []uiRow
	Hint  string
	Ask   *uiLooser
	Form  *docsForm
	Done  string
	Fails string
}

// docsForm is the open Connect or Change form of one source.
type docsForm struct {
	ID, Name, Title, Post, Back string
	Fields                      integrationFieldsView
	// Account is "Use the same account as …" (docconnect.AccountOffers)
	// and "Use another account", picked from; nil when nothing is offered.
	Account *uiChoices
	Repos   []docconnect.RepoChoice
	NoRepo  string
	// Remove is Disconnect, once it is connected.
	Remove *uiAction
}

// docsPosted is what the form posted, to show it again when refused.
type docsPosted struct {
	name          string
	options, scop map[string]string
	repos         []string
	// account is the source whose account was picked, "" for another.
	account      string
	done, failed string
}

// docsSources are the sources a workspace connects, from the server's
// integrations: those its integrations API offers.
func docsSources(s *Server) []integration.Spec {
	at := integrationCall{level: docconnect.Level}
	var out []integration.Spec
	for _, k := range s.connectables().All() {
		if at.offers(k) {
			out = append(out, k.Spec())
		}
	}
	return out
}

// docsRepoChoices are the repositories offered for a connection: the
// workspace's account's in the person's kept list, each locked unless what
// is kept (the repository's kept visibility, or the person's list from
// sign-in) says it is private (fail closed), and the saved ones.
func docsRepoChoices(s *Server, r *http.Request, owner string, saved []string) []docconnect.RepoChoice {
	var names []string
	for _, repo := range s.myRepos(r) {
		if o, _, _ := strings.Cut(repo, "/"); strings.EqualFold(o, owner) {
			names = append(names, repo)
		}
	}
	private := func(repo string) bool {
		if p, ok := s.knownPrivate(repo); ok {
			return p
		}
		return s.Auth != nil && s.Auth.CanSeePrivate(r, repo)
	}
	return docconnect.RepoChoices(names, saved, private)
}

// workspaceDocs builds Documents for the workspace mo, read through c,
// for a person with role there, with what the last press did (res).
func workspaceDocs(ctx context.Context, s *Server, r *http.Request, c *levelCall, mo *levelWorkspace, role access.Role, post string, res *orgResult) *docsView {
	v := &docsView{What: docsWhat}
	byName := map[string]*store.Connection{}
	if db := s.connectionStore(); db != nil {
		saved, err := db.LevelConnections(ctx, docconnect.Level, c.ref.ID)
		if err != nil {
			s.Log.Warn("workspace settings: couldn't read the connections", "err", err)
			v.Fails = docsCantRead
		}
		for i := range saved {
			byName[saved[i].Integration] = &saved[i]
		}
	}
	admin := role >= access.Admin && s.Auth != nil
	switch {
	case s.Auth == nil:
		v.Hint = workspaceIntegrationsNoSign
	case !admin:
		v.Hint = docsOnlyAdmin
	}
	open := ""
	if r.Method == http.MethodGet {
		open = r.URL.Query().Get("connect")
	}
	if text, done, source := docsSignInSaid(s, r); text != "" {
		// Back from a sign-in: what it came to, and the form open to pick
		// the repositories once it worked.
		if done {
			v.Done, open = text, source
		} else {
			v.Fails = text
		}
	}
	var posted *docsPosted
	if res != nil {
		posted, v.Ask = res.docs, res.docsAsk
		if posted != nil {
			v.Done, v.Fails = posted.done, cmp.Or(posted.failed, v.Fails)
			if posted.failed != "" {
				open = posted.name
			}
		}
	}
	for _, spec := range docsSources(s) {
		conn := byName[spec.Name]
		line := docconnect.State(spec, conn, whenText)
		if conn != nil {
			line += " " + strings.Join(docconnect.Secrets(typedSecrets(spec), conn, whenText), " ")
		}
		row := uiRow{ID: "doc-" + spec.Name, Title: spec.Title, Line: line}
		if app, ok := s.DocSignIns.App(spec.Name); ok {
			// Connect with Google and its like: a button, no key.
			docsSignInRow(&row, app, conn, post, admin)
		} else if admin {
			label := "Connect"
			if conn != nil {
				label = "Change"
			}
			row.Action = &uiAction{Label: label, Href: post + "?connect=" + spec.Name + "#documents", Aria: label + " " + spec.Title}
		}
		v.Rows = append(v.Rows, row)
		if admin && open == spec.Name {
			v.Form = docsFormOf(s, r, c, spec, conn, post, posted)
			if conn == nil {
				v.Form.Account = docsAccountChoices(spec, docsSources(s), byName, posted)
			}
		}
	}
	return v
}

// docsFormOf is the Connect or Change form of spec, filled with what is
// saved (conn, nil when not connected) or what was posted when refused.
func docsFormOf(s *Server, r *http.Request, c *levelCall, spec integration.Spec, conn *store.Connection, post string, posted *docsPosted) *docsForm {
	f := &docsForm{ID: "documents-form", Name: spec.Name, Title: spec.Title, Post: post, Back: post + "#documents", NoRepo: docsNoRepo}
	shown := conn
	var saved []string
	if conn != nil {
		saved = conn.MayServe
		f.Remove = &uiAction{Label: "Disconnect", Danger: true, Post: post, Plain: true, Aria: "Disconnect " + spec.Title,
			Fields: []uiField{{Name: "act", Value: "docs-remove"}, {Name: "integration", Value: spec.Name}}}
	}
	if posted != nil && posted.name == spec.Name {
		typed := store.Connection{Options: posted.options, Scope: posted.scop}
		if conn != nil {
			typed.SealedSecret, typed.SecretsSet = conn.SealedSecret, conn.SecretsSet
		}
		shown = &typed
	}
	f.Fields = s.integrationFields(spec, shown)
	if _, ok := s.DocSignIns.App(spec.Name); ok {
		f.Fields.Secrets = nil // signed in with the button: no key to paste
	}
	f.Repos = docsRepoChoices(s, r, c.target.Owner, saved)
	if posted != nil && posted.name == spec.Name {
		for i := range f.Repos {
			f.Repos[i].Ticked = slices.ContainsFunc(posted.repos, func(x string) bool { return strings.EqualFold(x, f.Repos[i].Name) })
		}
	}
	return f
}

// docsAccount is the field of "Use the same account as …".
const docsAccount = "same_account_as"

// docsAccountChoices are the account choices of a new connection of spec:
// the same account as each source saved that shares one (picked first,
// so nothing is typed), and another account. nil when none is offered. A
// refused post keeps what was picked.
func docsAccountChoices(spec integration.Spec, specs []integration.Spec, saved map[string]*store.Connection, posted *docsPosted) *uiChoices {
	offers := docconnect.AccountOffers(spec, specs, saved)
	if len(offers) == 0 {
		return nil
	}
	picked := offers[0].Name
	if posted != nil && posted.name == spec.Name {
		picked = posted.account
	}
	ch := &uiChoices{Name: docsAccount, Label: "Which account " + spec.Title + " reads with"}
	for _, o := range offers {
		ch.Items = append(ch.Items, uiChoice{Value: o.Name, Title: "Use the same account as " + o.Title,
			Line: "Mergepace takes its sign-in over and never shows it. Nothing to type.", On: picked == o.Name})
	}
	ch.Items = append(ch.Items, uiChoice{Value: "", Title: "Use another account", Line: "Type its sign-in below.", On: picked == ""})
	return ch
}

// workspaceDocsPost is Documents' presses on POST /w/{slug}/settings:
// docs-save (Connect or Change: options, scope, the repositories that may
// use it, then a new secret when one was typed) and docs-remove
// (Disconnect: asked first with how many documents on Rules stop being
// read, then removed with confirm=yes). Each is one call of the
// workspace's integrations API, which checks who may.
func workspaceDocsPost(s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, mo *levelWorkspace, sp levelSpot, act string) {
	show := func(code int, res orgResult) { s.renderOrgOwn(w, r, mo, sp, orgTabLinked, code, &res) }
	name := r.PostFormValue("integration")
	i := slices.IndexFunc(docsSources(s), func(x integration.Spec) bool { return x.Name == name })
	if c == nil || i < 0 {
		show(http.StatusBadRequest, orgResult{failed: docsGone})
		return
	}
	spec := docsSources(s)[i]
	conn, found := docsSaved(r.Context(), s, c, name)
	switch act {
	case docsSignInAct:
		if _, ok := s.DocSignIns.App(name); !ok {
			show(http.StatusBadRequest, orgResult{failed: docsGone})
			return
		}
		docsSignInStart(s, w, r, c, mo.org.Slug, spec, docsSignInConn{conn: conn, found: found, post: sp.base() + "/" + workspaceTabPath(orgTabLinked)}, show)
	case "docs-save":
		p := &docsPosted{name: name, options: docconnect.FormValues(r.PostFormValue, "option", spec.Options),
			scop: docconnect.FormValues(r.PostFormValue, "scope", spec.Scope)}
		var kept []string
		if found {
			kept = conn.MayServe
		}
		p.repos = docconnect.Picked(r.PostForm["repo"], r.PostFormValue("all") == "1", docsRepoChoices(s, r, c.target.Owner, kept))
		body := map[string]any{"options": p.options, "scope": p.scop, "may_serve": p.repos}
		if p.account = strings.TrimSpace(r.PostFormValue(docsAccount)); p.account != "" {
			// The account is taken over on the server: what was typed
			// of it (a browser that shows the hidden fields) is dropped.
			p.options = nil
			body = map[string]any{"scope": p.scop, "may_serve": p.repos, docsAccount: p.account}
		}
		ans := callWorkspaceIntegration(s, r, mo.org.Slug, name, http.MethodPut, body, access.Connect, s.putIntegration)
		if ans.Code >= 300 {
			p.failed = "Nothing was saved. " + ans.Error
			show(ans.Code, orgResult{docs: p})
			return
		}
		secrets := docconnect.FormValues(r.PostFormValue, "secret", secretOptions(spec))
		if len(secrets) > 0 && p.account == "" {
			if ans := callWorkspaceIntegration(s, r, mo.org.Slug, name, http.MethodPut+" /secret", map[string]any{"secrets": secrets}, access.Connect, s.putIntegrationSecret); ans.Code >= 300 {
				p.failed = "The settings are saved, but the secret isn't. " + ans.Error
				show(ans.Code, orgResult{docs: p})
				return
			}
		}
		show(http.StatusOK, orgResult{docs: &docsPosted{name: name, done: "Saved " + spec.Title + " for " + mo.org.Name + "."}})
	case "docs-remove":
		if !found {
			show(http.StatusConflict, orgResult{docs: &docsPosted{name: name, failed: spec.Title + " isn't connected, so there's nothing to disconnect."}})
			return
		}
		if r.PostFormValue("confirm") != "yes" {
			show(http.StatusOK, orgResult{docsAsk: docsRemoveAsk(r.Context(), s, c, mo, spec, conn, sp.base()+"/"+workspaceTabPath(orgTabLinked))})
			return
		}
		if ans := callWorkspaceIntegration(s, r, mo.org.Slug, name, http.MethodDelete, nil, access.Connect, s.deleteIntegration); ans.Code >= 300 {
			show(ans.Code, orgResult{docs: &docsPosted{failed: "Nothing was disconnected. " + ans.Error}})
			return
		}
		show(http.StatusOK, orgResult{docs: &docsPosted{done: "Disconnected " + spec.Title + " from " + mo.org.Name + ". Its secret is deleted."}})
	default:
		show(http.StatusBadRequest, orgResult{failed: docsGone})
	}
}

// secretOptions are spec's secrets a person types (not those Mergepace
// makes), as options, for FormValues.
func secretOptions(spec integration.Spec) []integration.Option {
	var out []integration.Option
	for _, sec := range spec.Secrets {
		if !sec.Made && !sec.SignedIn {
			out = append(out, integration.Option{Key: sec.Key})
		}
	}
	return out
}

// docsSaved is the workspace's saved connection to name, read from the
// database; found is false without one or when it can't be read.
func docsSaved(ctx context.Context, s *Server, c *levelCall, name string) (store.Connection, bool) {
	db := s.connectionStore()
	if db == nil {
		return store.Connection{}, false
	}
	conn, found, err := db.LevelConnection(ctx, docconnect.Level, c.ref.ID, name)
	return conn, err == nil && found
}

// docsRemoveAsk is Disconnect's question: how many documents on Rules
// stop being read (the workspace's own and those of each repository it
// serves, read from the database), and the two buttons.
func docsRemoveAsk(ctx context.Context, s *Server, c *levelCall, mo *levelWorkspace, spec integration.Spec, conn store.Connection, post string) *uiLooser {
	line := "Mergepace can't count just now which documents on Rules read through it: any that do stop being read."
	if db := s.referenceStore(); db != nil {
		lists := make([][]store.StoredReference, 0, len(conn.MayServe)+1)
		own, err := db.References(ctx, store.RefLevelOrganization, store.RefAt(c.target.Owner, c.ref.ID))
		ok := err == nil
		lists = append(lists, own)
		for _, repo := range conn.MayServe {
			got, err := db.References(ctx, store.RefLevelRepository, repo)
			ok = ok && err == nil
			lists = append(lists, got)
		}
		if ok {
			switch n := docconnect.ReadThrough(spec.Name, lists...); n {
			case 0:
				line = "No document on Rules reads through it now."
			case 1:
				line = "1 document on Rules stops being read: agents no longer get it."
			default:
				line = plural(n, "document", "documents") + " on Rules stop being read: agents no longer get them."
			}
		}
	}
	return &uiLooser{ID: "docs-remove", Title: "Disconnect " + spec.Title + " from " + mo.org.Name + "?",
		Lines: []string{line, "Its secret is deleted. To connect it again, paste a new one."},
		Use: &uiAction{Label: "Disconnect", Danger: true, Post: post, Plain: true,
			Fields: []uiField{{Name: "act", Value: "docs-remove"}, {Name: "integration", Value: spec.Name}, {Name: "confirm", Value: "yes"}}},
		Keep: &uiAction{Label: "Keep it connected", Href: post + "#documents"}}
}

// Connect with Google and its like (#1256; internal/docsignin): the press
// that sends an admin to the source's sign-in and chooser, the way back's
// answer, and what the row says. Nothing here reads another service.

// docsSignInAct is the press that starts a sign-in.
const docsSignInAct = "docs-signin"

// docsSignInRoutes is the way back from the sources' sign-ins, when the
// server has any.
func docsSignInRoutes(s *Server, mux *http.ServeMux) {
	h := s.DocSignIns
	if h == nil || s.Auth == nil {
		return
	}
	h.Save = func(ctx context.Context, r *http.Request, p docsignin.Picked) docsignin.Outcome {
		return docsSignInSave(s, ctx, r, p)
	}
	h.Done = func(w http.ResponseWriter, r *http.Request, source, workspace string, o docsignin.Outcome) {
		if workspace == "" {
			text, _ := docsignin.Words(o, "it", "the button")
			http.Error(w, text, http.StatusBadRequest)
			return
		}
		q := url.Values{"signin": {string(o)}, "source": {source}}
		http.Redirect(w, r, orgPageOf(workspace, "")+"/"+workspaceTabPath(orgTabLinked)+"?"+q.Encode()+"#documents", http.StatusSeeOther)
	}
	mux.HandleFunc("GET "+docsignin.BackPath, h.Back)
}

// docsSignInStart is the press of Connect with Google (or Choose documents
// in Google) for spec: for a person who may change the workspace's
// settings, asked fresh (as its integrations API asks), it sends them to
// the sign-in; anyone else is refused, and nothing is sent.
func docsSignInStart(s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, slug string, spec integration.Spec, saved docsSignInConn, show func(code int, res orgResult)) {
	edit := s.mayEditLevel(r.Context(), r, c.target)
	switch {
	case edit.Failed:
		show(http.StatusServiceUnavailable, orgResult{docs: &docsPosted{failed: edit.Why}})
		return
	case !edit.OK:
		show(http.StatusForbidden, orgResult{docs: &docsPosted{failed: docsOnlyAdmin}})
		return
	}
	// With a key saved, Google replaces it: ask first, and go to Google only
	// after a yes. The key goes only once the new sign-in is saved.
	replace := saved.found && len(waysClash(spec, saved.conn, []string{spec.SignIn.Secret})) > 0
	if replace && r.PostFormValue("confirm") != "yes" {
		show(http.StatusOK, orgResult{docsAsk: docsSignInAsk(spec, saved.conn, saved.post)})
		return
	}
	if err := s.DocSignIns.StartReplacing(w, r, spec.Name, slug, replace); err != nil {
		show(http.StatusBadRequest, orgResult{docs: &docsPosted{failed: "Nothing was changed. " + err.Error()}})
	}
}

// docsSignInConn is the saved connection a sign-in press is about.
type docsSignInConn struct {
	conn  store.Connection
	found bool
	post  string
}

// docsSignInAsk is the question before a sign-in that replaces a saved key:
// what it replaces, and the two buttons.
func docsSignInAsk(spec integration.Spec, conn store.Connection, post string) *uiLooser {
	cur := "a key"
	if connectionWay(spec, &conn) != "key" {
		cur = "another way"
	}
	return &uiLooser{ID: "docs-signin", Title: spec.SignIn.Label + " instead of " + cur + "?",
		Lines: []string{spec.Title + " is connected with " + cur + " now. " + spec.SignIn.Label + " replaces it.",
			"The key is deleted only once the new sign-in is saved. If you stop on the way, nothing changes."},
		Use: &uiAction{Label: spec.SignIn.Label, Post: post, Plain: true,
			Fields: []uiField{{Name: "act", Value: docsSignInAct}, {Name: "integration", Value: spec.Name}, {Name: "confirm", Value: "yes"}}},
		Keep: &uiAction{Label: "Keep it as it is", Href: post + "#documents"}}
}

// docsSignInRow makes row the row of a source this server signs in to:
// whose account it reads with, and the button (Connect with Google, then
// Choose documents in Google beside Change) for an admin.
func docsSignInRow(row *uiRow, app docsignin.App, conn *store.Connection, post string, admin bool) {
	spec, si := app.Spec, app.Spec.SignIn
	if conn != nil {
		row.Line = docconnect.State(spec, conn, whenText)
		if set, ok := conn.SecretsSet[si.Secret]; ok && conn.SealedSecret != nil {
			if who, account, ok := docsignin.AccountOf(set.By); ok {
				row.Line += " Reads as " + account + ", connected by " + who + ", " + whenText(set.At) + "."
			}
		}
	}
	if !admin {
		return
	}
	label := si.Label
	if conn != nil {
		label = si.More
		row.Also = []*uiAction{{Label: "Change", Href: post + "?connect=" + spec.Name + "#documents", Aria: "Change " + spec.Title}}
	}
	row.Action = &uiAction{Label: label, Post: post,
		Fields: []uiField{{Name: "act", Value: docsSignInAct}, {Name: "integration", Value: spec.Name}}}
}

// docsSignInSaid is what Documents says of the way back the page's address
// names (?signin=…&source=…): only one of docsignin's fixed outcomes, for a
// source this server signs in to; "" for anything else.
func docsSignInSaid(s *Server, r *http.Request) (text string, done bool, source string) {
	q := r.URL.Query()
	app, ok := s.DocSignIns.App(q.Get("source"))
	if !ok || r.Method != http.MethodGet {
		return "", false, ""
	}
	text, done = docsignin.Words(docsignin.Outcome(q.Get("signin")), app.Spec.Title, app.Spec.SignIn.More)
	return text, done, app.Spec.Name
}
