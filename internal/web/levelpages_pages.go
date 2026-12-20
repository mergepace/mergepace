package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/orgs"
)

// levelPagesRoutes adds the organization's page and its projects' pages.
func (s *Server) levelPagesRoutes(top *http.ServeMux) {
	// Every address under /o/ goes through orgAddress first: an
	// organization's slug (#5094) is turned into the login of one of its
	// code accounts, which the pages below read the level through.
	mux := http.NewServeMux()
	top.Handle("/o/", s.orgAddress(mux))
	top.Handle("GET "+invitePath, http.HandlerFunc(s.invitePage))
	top.Handle("GET "+newOrgPath, s.settingsUI(s.newOrgPage))
	top.Handle("POST "+newOrgPath, s.settingsUI(s.newOrgPost))
	mux.Handle("GET /o/{owner}", s.orgUI(s.ownerHome))
	s.modelKeyRoutes(mux) // Add a model key (team_modelkey.go)
	mux.Handle("GET /o/{owner}/rules", s.orgUI(s.ownerPage(orgTabRules)))
	mux.Handle("GET /o/{owner}/projects", s.orgUI(s.ownerPage(orgTabProjects)))
	mux.Handle("GET /o/{owner}/how-much", s.orgUI(s.ownerPage(orgTabHowMuch)))
	// The projects design's first address for these settings.
	mux.Handle("GET /o/{owner}/settings", s.orgUI(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, orgPageAt(r)+"/rules", http.StatusSeeOther)
	}))
	mux.Handle("POST /o/{owner}/rules", s.settingsUI(s.levelRulesPost(false)))
	mux.Handle("GET /o/{owner}/p/{project}", s.orgUI(s.projectPage(orgTabRules)))
	mux.Handle("GET /o/{owner}/p/{project}/rules", s.orgUI(s.projectPage(orgTabRules)))
	mux.Handle("GET /o/{owner}/p/{project}/how-much", s.orgUI(s.projectPage(orgTabHowMuch)))
	mux.Handle("GET /o/{owner}/p/{project}/settings", s.orgUI(func(w http.ResponseWriter, r *http.Request) {
		if !github.ValidRepo(r.PathValue("owner"), "x") || !projectIDShape(r.PathValue("project")) {
			s.notFound(w, r)
			return
		}
		http.Redirect(w, r, orgPageAt(r)+"/p/"+r.PathValue("project")+"/rules", http.StatusSeeOther)
	}))
	mux.Handle("POST /o/{owner}/p/{project}/rules", s.settingsUI(s.levelRulesPost(true)))
	s.orgPageRoutes(mux)
	s.orgDecisionsRoutes(mux)
	s.peoplePageRoutes(mux)
	s.projectsPageRoutes(mux)
}

// orgUI protects a page of an organization or a project to read, as ui
// does, and also opens it to a session signed in only with a company
// (companyPageUser; docs/design/access, "Company-only accounts"; #5583)
// at an address of a code account of the organization that sign-in is
// through (companyOwner): the page then shows what that person's roles
// given in Mergepace there allow (readOrgLevel, readProjectLevel), and
// nothing else. Anyone else, any other address, and every form go
// through ui as before (another organization's page asks to sign in).
func (s *Server) orgUI(h http.HandlerFunc) http.Handler {
	h = s.oneSpelling(h)
	gated := s.ui(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := s.companyPageUser(r); u != nil && s.companyOwner(r, u, r.PathValue("owner")) != "" {
			h(w, r)
			return
		}
		gated.ServeHTTP(w, r)
	})
}

// oneSpelling makes an organization's page answer at one address: a read
// (GET or HEAD) whose owner is spelled differently from the login the
// person's repositories (or company sign-in record) spell (ownerSeen) is
// redirected to the same address with that spelling, query kept. An owner
// the person can't see (ownerSeen is "") goes on to h and its not-found
// answer, so a redirect never tells whether an organization exists.
// Addresses orgAddress turned into a login (orgAtKey) go on as they are.
func (s *Server) oneSpelling(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner := r.PathValue("owner")
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Context().Value(orgAtKey{}) == nil {
			if seen := s.ownerSeen(r, owner); seen != "" && seen != owner {
				to := orgPageOf("", seen) + strings.TrimPrefix(r.URL.Path, orgPageOf("", owner))
				if r.URL.RawQuery != "" {
					to += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, to, http.StatusSeeOther)
				return
			}
		}
		h(w, r)
	}
}

// companyOwner is owner's login as the organization's record spells it
// when owner is a code account of an organization u signed in through
// with its company sign-in, "" otherwise (a read that fails is "").
func (s *Server) companyOwner(r *http.Request, u *auth.User, owner string) string {
	if !github.ValidRepo(owner, "x") {
		return ""
	}
	a, ok := s.companyAccount(r.Context(), u, func(a orgs.Account) bool { return a.Login != "" && strings.EqualFold(a.Login, owner) })
	if !ok {
		return ""
	}
	return a.Login
}

// companyPageUser is the person on r when r reads a page (GET or HEAD)
// with a session signed in only with a company (companyUser): nil for
// anything that changes something, a session with GitHub, or no session.
func (s *Server) companyPageUser(r *http.Request) *auth.User {
	if s.Auth == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) || s.Auth.Current(r) != nil {
		return nil
	}
	return s.companyUser(r)
}

// projectIDShape reports whether id may be a project's ID (letters,
// digits and -, as the store's IDs are), so nothing else reaches an
// address.
func projectIDShape(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
			return false
		}
	}
	return true
}

// orgSlugPath is the page of the organization with this slug. Never pass
// a code account's login: a login can later be another organization's
// slug (#5505); orgPageOf takes both.
func orgSlugPath(slug string) string { return "/o/" + slug }

// orgPageAt is the page of the organization r is at: built from its slug
// when orgAddress found the organization (orgAtKey), else from the owner
// in the address.
func orgPageAt(r *http.Request) string {
	slug := ""
	if o, ok := r.Context().Value(orgAtKey{}).(orgs.Org); ok {
		slug = o.Slug
	}
	return orgPageOf(slug, r.PathValue("owner"))
}

// orgPageOf is the organization's page, built from its slug (#5505): a
// code account's login can later be taken by another organization, so it
// is never the address of an organization that has a slug. owner (the
// code account's login) is used only when the code account is linked to no
// organization (slug ""), as before.
func orgPageOf(slug, owner string) string {
	if slug != "" {
		return orgSlugPath(slug)
	}
	return "/o/" + owner
}

// orgPageKept is the page of repo's organization, built from the slug of
// the repository's chain (readLevels: kept in memory, read at most once
// until a setting changes, as every page that reads its settings does), or
// from the owner's login when the code account is linked to no
// organization or the chain can't be read (#5505). It never reads the git
// host on a page: only IDs already kept are used.
func (s *Server) orgPageKept(ctx context.Context, repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(keptIDsOnly(ctx), pageWait(levelsReadWait))
	defer cancel()
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return orgPageOf("", owner)
	}
	return orgPageOf(lv.slug, owner)
}

// ownerPage shows the organization's page on tab.
func (s *Server) ownerPage(tab string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.renderOrg(w, r, r.PathValue("owner"), tab, http.StatusOK, nil, r.URL.Query().Get("change"))
	}
}

// ownerHome is /o/{owner}: the organization's page on Rules, or on
// Linked for one with no code account linked yet (#5507), which has no
// rules to show until it has.
func (s *Server) ownerHome(w http.ResponseWriter, r *http.Request) {
	tab := orgTabRules
	if noCodeOrgOf(r) != nil {
		tab = orgTabLinked
	}
	s.ownerPage(tab)(w, r)
}

// projectPage shows a project's page on tab.
func (s *Server) projectPage(tab string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		seen := s.ownerSeen(r, r.PathValue("owner"))
		id := r.PathValue("project")
		if seen == "" || !projectIDShape(id) {
			s.notFound(w, r)
			return
		}
		s.renderLevel(w, r, levelSpot{owner: seen, project: id}, tab, http.StatusOK, nil, r.URL.Query().Get("change"), nil)
	}
}

// ownerSeen is the owner's login as the person's repositories spell it,
// when they can see at least one repository of it ("" when none: the page
// doesn't show to them).
func (s *Server) ownerSeen(r *http.Request, owner string) string {
	if !github.ValidRepo(owner, "x") {
		return ""
	}
	if u := s.companyPageUser(r); u != nil {
		// No repository list: a code account of the organization the
		// company sign-in is through (readOrgLevel and readProjectLevel
		// then show the level only with a role given there).
		return s.companyOwner(r, u, owner)
	}
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		if o, _, _ := strings.Cut(repo, "/"); strings.EqualFold(o, owner) {
			return o
		}
	}
	// Someone with a role given in Mergepace may see the level without
	// any repository of it (readOrgLevel and readProjectLevel check the
	// role, and answer a level without one as missing).
	if list := s.appOwnerRepos(r.Context(), r, owner); len(list) > 0 {
		o, _, _ := strings.Cut(list[0], "/")
		return o
	}
	return ""
}

// ownerRepos is the owner's repositories that the person can see, by name.
func (s *Server) ownerRepos(r *http.Request, owner string) []string {
	var out []string
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		if o, _, _ := strings.Cut(repo, "/"); strings.EqualFold(o, owner) {
			out = append(out, repo)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return out
}

// readOrgCall reads the organization's level for the page: nil with the
// state the page shows instead when it can't be read, and missing when
// the person can see no repository of it.
func (s *Server) readOrgCall(ctx context.Context, r *http.Request, owner string) (c *levelCall, state *levelState, missing bool) {
	c, _, state, missing = s.readLevelPageCall(ctx, r, levelSpot{owner: owner})
	return c, state, missing
}

// readLevelPageCall reads sp's level for its page, as readOrgCall says,
// with the level's repositories the person can see. A project of another
// organization than the address's, or one the store doesn't know, is
// missing; so is one where the person can see none of its repositories (an
// empty one shows to its organization's admins only); and, with settings
// at levels off, any project (none can exist). A project whose
// repositories can't be read isn't shown (a state, no values).
func (s *Server) readLevelPageCall(ctx context.Context, r *http.Request, sp levelSpot) (c *levelCall, repos []string, state *levelState, missing bool) {
	c, state, missing = s.readLevelOf(ctx, r, sp)
	if c == nil {
		return nil, nil, state, missing
	}
	if sp.project == "" {
		return c, s.orgPageRepos(ctx, r, c), nil, false
	}
	repos, total, ok := s.projectRepos(ctx, r, c)
	switch {
	case !ok:
		return nil, nil, &levelState{Text: levelReadFailedText}, false
	case len(repos) == 0 && (total > 0 || !s.canEditLevel(ctx, r, c.target, false).OK) && !s.seenByGrant(ctx, r, c):
		// Nobody sees a project they can see no repository in, but
		// someone with a role given in Mergepace there.
		return nil, nil, nil, true
	}
	return c, repos, nil, false
}

// readLevelOf reads sp's level, as readLevelPageCall says, before the
// project's repositories are looked at.
func (s *Server) readLevelOf(ctx context.Context, r *http.Request, sp levelSpot) (c *levelCall, state *levelState, missing bool) {
	if !s.levelsOn(ctx) {
		if sp.project != "" {
			return nil, nil, true
		}
		if s.LevelsDB == nil {
			return nil, &levelState{Text: levelsNoDBText}, false
		}
		return nil, &levelState{Text: levelsPageOffText}, false
	}
	db := s.levelsStore()
	if db == nil {
		return nil, &levelState{Text: levelReadFailedText}, false
	}
	c = &levelCall{db: db}
	var err error
	if sp.project == "" {
		err = s.readOrgLevel(ctx, r, c, sp.owner)
	} else {
		err = s.readProjectLevel(ctx, r, c, sp.project)
	}
	if err != nil {
		var p *levelProblem
		if errors.As(err, &p) {
			if p.code == http.StatusNotFound {
				return nil, nil, true
			}
			return nil, &levelState{Text: p.detail}, false
		}
		s.Log.Warn("level page: couldn't read the settings", "owner", sp.owner, "project", sp.project, "err", err)
		return nil, &levelState{Text: levelReadFailedText}, false
	}
	if sp.project != "" && !strings.EqualFold(c.target.Owner, sp.owner) && !s.sameOrg(ctx, c, sp.owner) {
		return nil, nil, true
	}
	return c, nil, false
}

// projectRepos is the repositories of c's project that the person can
// see, by name, and how many it has in all; ok is false when the list
// can't be read.
func (s *Server) projectRepos(ctx context.Context, r *http.Request, c *levelCall) (names []string, total int, ok bool) {
	pdb, has := projectsStoreOf(c.db)
	if !has {
		return nil, 0, false
	}
	list, err := pdb.ProjectRepos(ctx, c.ref.ID)
	if err != nil {
		s.Log.Warn("project page: couldn't read the project's repositories", "project", c.ref.ID, "err", err)
		return nil, 0, false
	}
	all := make([]string, 0, len(list))
	for _, sr := range list {
		all = append(all, sr.Name)
	}
	names = s.levelRepos(r, all)
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return names, len(list), true
}
