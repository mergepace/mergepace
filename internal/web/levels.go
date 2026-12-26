package web

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// The settings API (docs/design/projects/README.md, "API and MCP"; #215):
//
//   - GET /api/v1/settings?repo={owner}/{name}: every setting in force for a
//     repository, with where it comes from (from), the level that locks it
//     (locked_by) and the "only stricter" levels above it (floors);
//   - GET|PUT|DELETE /api/v1/levels/settings/{setting}?project={id} (or
//     ?repo={owner}/{name}; an organization's is in orgsapi.go): one
//     setting's own value at one level, read, set or removed ("Use the [parent] value"), each change
//     against the version it was read at;
//   - POST /api/v1/levels/settings/{setting}/lock/preview?… and PUT
//     /api/v1/levels/settings/{setting}/lock?… (#216): the lock question at
//     an organization or a project (open, locked or stricter), first the
//     confirmation's lines with the versions they used, then the change
//     with those versions;
//   - PUT /api/v1/levels/settings/{setting}/restore?… (#216): "Restore the
//     previous version" and "Undo the restore", from history.
//
// Reading takes read access: a person's web sign-in (or the web password),
// or an access key for its own repository. Changes are accepted only from
// a person's web sign-in with a same-origin request (settingsUI and
// mayEditLevel, #214); any token is refused. An Admin role given in
// Mergepace (People) counts for stricter changes only (mayChangeSettings,
// #4366). Refusals are RFC 9457 problem
// details whose detail is the sentence the screen shows.

// Limits of the settings API.
const (
	// levelBodyMax bounds a PUT's body: the largest value (merge rules,
	// instructions) fits well inside it.
	levelBodyMax = 256 << 10
	// levelOwnerTries bounds the repositories read from the code host to
	// find an organization's or a project's owner among the person's.
	levelOwnerTries = 20
)

// Errors of the settings pages and API: the shared sentences of the messages design.
var (
	levelReadFailedText = message.CouldntRead("these settings").Text()
	levelSaveFailedText = message.CouldntSave("this change").Text()
)

// Sentences of the settings API.
const (
	levelsOffText  = "Workspace and project settings aren't in use on this server yet. Change this repository's settings on its Merging page."
	levelsNoDBText = "Workspace and project settings need a database. Whoever runs this server sets DATABASE_URL."
	// levelsNoReposText: without sign-in with GitHub and without the GitHub
	// App, Mergepace has no list of the repositories a person can open, so
	// it can't find any organization or project (#2902).
	levelsNoReposText = "Workspace and project settings need sign-in with GitHub or the GitHub App on this server, so Mergepace knows which repositories you can open. Whoever runs this server sets one of them up. Until then, change settings one repository at a time: ?repo={owner}/{name}."
	levelQueryText    = "Name a workspace, project or repository: ?org={owner}, ?project={project id} or ?repo={owner}/{name}."
	levelKeyOrgText   = "Access keys read only their own repository's settings. Use ?repo={owner}/{name}."
	levelSignInText   = "Sign in to Mergepace in your browser to see these settings."
	levelVersionText  = "Send the version you read (version, from GET on the same address), so a change made meanwhile isn't overwritten."
)

// levelCall is one call of the settings API, with its level read.
type levelCall struct {
	// ref is the level asked about; kind org, project or repo.
	ref levels.Ref
	// target is the level for the edit check (mayEditLevel).
	target levelTarget
	// repo is the repository's owner/name at a repository's level.
	repo string
	// chain is the level and those above it (below the server), read
	// fresh; own is the level itself in it.
	chain store.StoredChain
	own   *store.StoredLevel
	db    LevelsStore
	// token: the call came with a token (reads only).
	token bool
	// sr is the repository at a repository's level, with its IDs.
	sr store.Repository
	// orgHost and orgOwnerID are the organization's code host and owner ID
	// at an organization's or a project's level; project is the project
	// at a project's level.
	orgHost, orgOwnerID string
	project             store.Project
	// grant: the person's only role here that changes settings is an
	// Admin grant (settingsAccess, stricterByGrant), so the pages offer
	// and save only changes that are stricter on every repository below.
	grant bool
	// severalAccounts: more than one code account is linked to the
	// organization (or one can't be read), so who may make a change a grant
	// can't is named as admins of every repository it applies to
	// (codeHostRoleWho). Set where grant is (noteCodeAccounts).
	severalAccounts bool
}

// ownerLevelsStore reads an organization's or a project's own level
// (store.DB).
type ownerLevelsStore interface {
	ReadOrgChain(ctx context.Context, host, ownerID, ownerLogin string) (store.StoredChain, error)
	ReadProjectChain(ctx context.Context, id string) (store.StoredChain, store.Project, error)
}

// levelsRoutes adds the settings API.
func (s *Server) levelsRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/settings", s.levelsAPI(false, s.apiEffectiveSettings))
	// One setting's own value at a level, by ?org=, ?project= or ?repo=.
	// An organization's moved to /api/v1/orgs/{slug}/settings (orgsapi.go,
	// #5558): with ?org= these answer workspaceMoved's redirect or refusal.
	// With ?project= they answer 410: projects hold no settings (#326).
	for _, rt := range levelSettingRoutes {
		mux.Handle(rt.method+" /api/v1/levels/settings/{setting}"+rt.tail, projectSettingsGone(s.levelsAPI(rt.write, s.workspaceMoved(rt.handler(s)))))
	}
	s.workspacesAPIRoutes(mux)
	s.projectsRoutes(mux)
	s.ciStatusesRoutes(mux) // the Rules page's form for ci.trusted_statuses (rules_ci.go)
}

// projectSettingsGone answers 410 to a settings call that names a project
// (?project=), before anything is read: a project's settings, rules for
// agents and pauses were copied onto its repositories when projects became
// groups (migration 0216), and a project takes no new one
// (docs/design/workspace/README.md, "API and MCP").
func projectSettingsGone(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, there := r.URL.Query()[string(levels.Group)]; there {
			writeProblem(w, http.StatusGone, store.ErrProjectNoSettings.Error(), nil)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// levelSettingRoute is one route of a setting at one level: its method,
// what follows /settings/{setting} and its handler. The same routes are
// under /api/v1/levels (by query) and /api/v1/orgs/{slug} (orgsapi.go).
type levelSettingRoute struct {
	method, tail string
	write        bool
	h            func(*Server, http.ResponseWriter, *http.Request, *levelCall)
}

// handler is rt's handler on s.
func (rt levelSettingRoute) handler(s *Server) func(http.ResponseWriter, *http.Request, *levelCall) {
	return func(w http.ResponseWriter, r *http.Request, c *levelCall) { rt.h(s, w, r, c) }
}

// levelSettingRoutes are the routes of one setting at one level.
var levelSettingRoutes = []levelSettingRoute{
	{http.MethodGet, "", false, (*Server).apiLevelSetting},
	{http.MethodPut, "", true, (*Server).apiLevelSet},
	{http.MethodDelete, "", true, (*Server).apiLevelUseParent},
	{http.MethodPost, "/lock/preview", true, (*Server).apiLevelLockPreview},
	{http.MethodPut, "/lock", true, (*Server).apiLevelLock},
	{http.MethodPut, "/restore", true, (*Server).apiLevelRestore},
}

// levelsAPI wraps a settings API handler (levelsGate), with the level
// named and read (readLevelCall) before h.
func (s *Server) levelsAPI(write bool, h func(http.ResponseWriter, *http.Request, *levelCall)) http.Handler {
	return s.levelsGate(write, func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.readLevelCall(w, r)
		if ok {
			h(w, r, c)
		}
	})
}

// levelsGate wraps a settings API handler: a call with a token goes
// through the API's checks (s.auth) and may only read; any other through
// the pages' (s.ui: the sign-in cookie, a same-origin request for a
// change). A session signed in only with a company may read.
func (s *Server) levelsGate(write bool, inner http.HandlerFunc) http.Handler {
	token := s.auth(apiCaller(inner))
	page := s.ui(inner)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if agentCall(r) {
			if write {
				// Only people on the web pages change settings (#214).
				writeProblem(w, http.StatusForbidden, msgAgentsCantChangeSettings, nil)
				return
			}
			token.ServeHTTP(w, r)
			return
		}
		if s.Auth != nil && s.Auth.Current(r) == nil {
			if !write && s.companyUser(r) != nil {
				// A session signed in only with a company reads what its
				// grants show (readLevelCall); it never changes anything.
				inner(w, r.WithContext(integration.WithCaller(r.Context(), "page")))
				return
			}
			// An API answer, not the sign-in page's redirect.
			writeProblem(w, http.StatusUnauthorized, levelSignInText, nil)
			return
		}
		page.ServeHTTP(w, r.WithContext(integration.WithCaller(r.Context(), "page")))
	})
}

// levelQuery is the one level the query names: its kind and the value
// given. ok is false unless exactly one of org, project and repo is given,
// once and not empty.
func levelQuery(q url.Values) (kind levels.Kind, value string, ok bool) {
	for _, k := range []levels.Kind{levels.Org, levels.Group, levels.Repo} {
		vs, there := q[string(k)]
		if !there {
			continue
		}
		if kind != "" || len(vs) != 1 || strings.TrimSpace(vs[0]) == "" {
			return "", "", false
		}
		kind, value = k, strings.TrimSpace(vs[0])
	}
	return kind, value, kind != ""
}

// readLevelCall names the level the call asks about and reads it, with the
// levels above it: fresh, never from the cache decisions use. It answers
// the call itself (ok false) when the level can't be named, seen or read.
// A level the caller can't see is answered as missing.
func (s *Server) readLevelCall(w http.ResponseWriter, r *http.Request) (*levelCall, bool) {
	ctx := r.Context()
	db, ok := s.levelsReady(w, ctx)
	if !ok {
		return nil, false
	}
	kind, value, ok := levelQuery(r.URL.Query())
	if !ok {
		writeProblem(w, http.StatusBadRequest, levelQueryText, nil)
		return nil, false
	}
	c := &levelCall{db: db, token: agentCall(r)}
	if c.token && kind != levels.Repo {
		writeProblem(w, http.StatusForbidden, levelKeyOrgText, nil)
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	var err error
	switch kind {
	case levels.Repo:
		err = s.readRepoLevel(ctx, r, c, value)
	case levels.Org:
		err = s.readOrgLevel(ctx, r, c, value)
	case levels.Group:
		err = s.readProjectLevel(ctx, r, c, value)
	}
	if err != nil {
		var p *levelProblem
		if !errors.As(err, &p) {
			s.Log.Warn("settings API: couldn't read the level", "kind", kind, "err", err)
			p = &levelProblem{code: http.StatusServiceUnavailable, detail: levelReadFailedText}
		}
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		writeProblem(w, p.code, p.detail, p.ext)
		return nil, false
	}
	return c, true
}

// levelsReady is the settings store, when settings at levels are in use
// and it can be read; otherwise it answers the call (ok false).
func (s *Server) levelsReady(w http.ResponseWriter, ctx context.Context) (LevelsStore, bool) {
	if !s.levelsOn(ctx) {
		if s.LevelsDB == nil {
			writeProblem(w, http.StatusServiceUnavailable, levelsNoDBText, nil)
			return nil, false
		}
		writeProblem(w, http.StatusServiceUnavailable, levelsOffText, nil)
		return nil, false
	}
	db := s.levelsStore()
	if db == nil {
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, levelReadFailedText, nil)
		return nil, false
	}
	return db, true
}

// levelProblem is a call refused with a problem detail.
type levelProblem struct {
	code   int
	detail string
	ext    map[string]any
}

func (p *levelProblem) Error() string { return p.detail }

func notFoundProblem(detail string) *levelProblem {
	return &levelProblem{code: http.StatusNotFound, detail: detail}
}

// readRepoLevel reads a repository's level (?repo=): one the caller can
// see (an access key: its own).
func (s *Server) readRepoLevel(ctx context.Context, r *http.Request, c *levelCall, repo string) error {
	if !validRepo(repo) {
		return notFoundProblem("Type the repository as owner/name, for example acme/app.")
	}
	if c.token {
		if sc := scope(r); sc != "" && !strings.EqualFold(sc, repo) {
			return &levelProblem{code: http.StatusForbidden, detail: "This access key works only on " + sc + "."}
		}
	} else if u := s.companyUser(r); u != nil {
		return s.readCompanyRepoLevel(ctx, r, c, u, repo)
	} else if len(s.levelRepos(r, []string{repo})) == 0 {
		return readRepoLevelByRole(ctx, s, r, c, repo)
	}
	return s.loadRepoLevel(ctx, c, repo)
}

// readRepoLevelByRole is readRepoLevel for someone who can't open the
// repository on its code host: shown only by their role in its workspace
// (seenByGrant), as for a session signed in only with a company, and only for
// a repository the GitHub App lists.
func readRepoLevelByRole(ctx context.Context, s *Server, r *http.Request, c *levelCall, repo string) error {
	missing := notFoundProblem("Mergepace can't find " + repo + " among the repositories you can open. Check the name.")
	owner, _, _ := strings.Cut(repo, "/")
	if !slices.ContainsFunc(s.appOwnerRepos(ctx, r, owner), func(x string) bool { return strings.EqualFold(x, repo) }) {
		return missing
	}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return err
	}
	if !s.seenByGrant(ctx, r, c) {
		*c = levelCall{db: c.db}
		return missing
	}
	return nil
}

// readCompanyRepoLevel reads a repository's level for a session signed in
// only with a company: a repository of one of its organization's code
// accounts, shown only by a grant there (seenByGrant), never by the
// person's repository list, which it has none of.
func (s *Server) readCompanyRepoLevel(ctx context.Context, r *http.Request, c *levelCall, u *auth.User, repo string) error {
	missing := notFoundProblem("Mergepace can't find " + repo + " among the repositories you can open. Check the name.")
	owner, _, _ := strings.Cut(repo, "/")
	if _, ok := s.companyAccount(ctx, u, func(a workspaces.Account) bool { return a.Login != "" && strings.EqualFold(a.Login, owner) }); !ok {
		return missing
	}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return err
	}
	if !s.seenByGrant(ctx, r, c) {
		*c = levelCall{db: c.db}
		return missing
	}
	return nil
}

// loadRepoLevel reads the repository's level and those above it into c,
// once the caller has checked that the person may open the repository.
func (s *Server) loadRepoLevel(ctx context.Context, c *levelCall, repo string) error {
	missing := notFoundProblem("Mergepace can't find " + repo + " among the repositories you can open. Check the name.")
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		var ge *github.Error
		if errors.As(err, &ge) && (ge.Status == http.StatusNotFound || ge.Status == http.StatusGone) {
			return missing
		}
		return err
	}
	chain, err := c.db.ReadChain(ctx, sr)
	var kept *keptError
	if errors.As(err, &kept) {
		// A given-up row that can't be used: read without it; changes are
		// refused below (chain.Kept).
		if k, ok := c.db.(keptChains); ok {
			chain, err = k.LevelsStore.ReadChain(ctx, sr)
			if err == nil && chain.Kept == nil {
				err = kept
			}
		}
	}
	if err != nil {
		return err
	}
	ensureRepoLevel(&chain.Repo, sr)
	c.repo, c.chain, c.own, c.sr = repo, chain, chain.Repo, sr
	c.ref = chain.Repo.Level.Ref
	c.target = levelTarget{Kind: levels.Repo, Repo: repo}
	return nil
}

// ownerRepo finds one repository of the owner the person on r can see
// (accept tells which, from its IDs), for the owner's IDs and for asking
// the code host who administers it. Those named owner/… are tried first;
// at most levelOwnerTries are read.
func (s *Server) ownerRepo(ctx context.Context, r *http.Request, owner string, accept func(store.Repository) bool) (string, store.Repository, bool) {
	return s.firstRepo(ctx, s.levelRepos(r, s.myRepos(r)), owner, accept)
}

// firstRepo is ownerRepo's search in the list mine (reordered): the first
// one accept takes, those named owner/… tried first, at most
// levelOwnerTries read.
func (s *Server) firstRepo(ctx context.Context, mine []string, owner string, accept func(store.Repository) bool) (string, store.Repository, bool) {
	slices.SortStableFunc(mine, func(a, b string) int {
		ao, _, _ := strings.Cut(a, "/")
		bo, _, _ := strings.Cut(b, "/")
		am, bm := owner != "" && strings.EqualFold(ao, owner), owner != "" && strings.EqualFold(bo, owner)
		switch {
		case am && !bm:
			return -1
		case bm && !am:
			return 1
		}
		return 0
	})
	for i, repo := range mine {
		if i >= levelOwnerTries {
			break
		}
		sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil {
			continue
		}
		if accept(sr) {
			return repo, sr, true
		}
	}
	return "", store.Repository{}, false
}

// readOrgLevel reads an organization's level (?org=): one with a
// repository the person can see.
func (s *Server) readOrgLevel(ctx context.Context, r *http.Request, c *levelCall, owner string) error {
	missing := notFoundProblem("Mergepace can't find the workspace " + owner + " among the repositories you can open. Check the name.")
	if !github.ValidRepo(owner, "x") {
		return missing
	}
	odb, ok := ownerStoreOf(c.db)
	if !ok {
		return &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoDBText}
	}
	if u := s.companyUser(r); u != nil {
		return s.readCompanyOrgLevel(ctx, r, c, u, odb, owner)
	}
	if s.noRepoList() {
		return &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoReposText}
	}
	accept := func(sr store.Repository) bool { return strings.EqualFold(sr.OwnerLogin, owner) }
	repo, sr, ok := s.ownerRepo(ctx, r, owner, accept)
	byGrant := false
	if !ok {
		// A role given in Mergepace shows the level to someone who can
		// open none of its repositories (seenByGrant, below).
		repo, sr, ok = s.firstRepo(ctx, s.appOwnerRepos(ctx, r, owner), owner, accept)
		byGrant = ok
	}
	if !ok {
		return missing
	}
	chain, err := odb.ReadOrgChain(ctx, sr.Host, sr.OwnerID, sr.OwnerLogin)
	if err != nil {
		return err
	}
	c.chain, c.own, c.ref = chain, chain.Org, chain.Org.Level.Ref
	c.orgHost, c.orgOwnerID = sr.Host, sr.OwnerID
	c.target = levelTarget{Kind: levels.Org, Owner: sr.OwnerLogin, OwnerID: ownerIDOf(s, sr), Repo: repo, Host: sr.Host, OwnerKey: sr.OwnerID}
	if byGrant && !s.seenByGrant(ctx, r, c) {
		return missing
	}
	return nil
}

// companyTarget is the level target of a code account a session signed in
// only with a company reads: no repository to ask the code host through,
// so nothing is changed through it (canEditLevel refuses).
func companyTarget(kind levels.Kind, a workspaces.Account, projectID string) levelTarget {
	return levelTarget{Kind: kind, Owner: a.Login, Host: a.Host, OwnerKey: a.OwnerID, ProjectID: projectID}
}

// readCompanyOrgLevel reads an organization's level (?org=, a code
// account's login) for a session signed in only with a company: one of
// its organization's code accounts, from the organization's saved record,
// shown only by a grant there (seenByGrant).
func (s *Server) readCompanyOrgLevel(ctx context.Context, r *http.Request, c *levelCall, u *auth.User, odb ownerLevelsStore, owner string) error {
	missing := notFoundProblem("Mergepace can't find the workspace " + owner + " among the repositories you can open. Check the name.")
	a, ok := s.companyAccount(ctx, u, func(a workspaces.Account) bool { return a.Login != "" && strings.EqualFold(a.Login, owner) })
	if !ok {
		return missing
	}
	chain, err := odb.ReadOrgChain(ctx, a.Host, a.OwnerID, a.Login)
	if err != nil {
		return err
	}
	c.chain, c.own, c.ref = chain, chain.Org, chain.Org.Level.Ref
	c.orgHost, c.orgOwnerID = a.Host, a.OwnerID
	c.target = companyTarget(levels.Org, a, "")
	if !s.seenByGrant(ctx, r, c) {
		return missing
	}
	return nil
}

// projectOwnLevel is a project's own level on its pages: it holds no
// settings (#327), so it is always empty.
func projectOwnLevel(p store.Project) *store.StoredLevel {
	return &store.StoredLevel{Level: levels.Level{Ref: p.Ref()}}
}

// readCompanyProjectLevel is readCompanyOrgLevel for a project (?project=).
func (s *Server) readCompanyProjectLevel(ctx context.Context, r *http.Request, c *levelCall, u *auth.User, chain store.StoredChain, p store.Project) error {
	missing := notFoundProblem(store.ErrProjectNotFound.Error())
	a, ok := s.companyAccount(ctx, u, func(a workspaces.Account) bool { return a.Host == p.Host && a.OwnerID == p.OwnerID && a.Login != "" })
	if !ok {
		return missing
	}
	if chain.Org.Level.Ref.Name == "" {
		chain.Org.Level.Ref.Name = a.Login
	}
	c.chain, c.own, c.ref = chain, projectOwnLevel(p), p.Ref()
	c.orgHost, c.orgOwnerID, c.project = p.Host, p.OwnerID, p
	c.target = companyTarget(levels.Group, a, p.ID)
	if !s.seenByGrant(ctx, r, c) {
		return missing
	}
	return nil
}

// readProjectLevel reads a project's level (?project=): one of an
// organization with a repository the person can see. A project the person
// can't see is answered as missing, as one that doesn't exist.
func (s *Server) readProjectLevel(ctx context.Context, r *http.Request, c *levelCall, id string) error {
	missing := notFoundProblem(store.ErrProjectNotFound.Error())
	odb, ok := ownerStoreOf(c.db)
	if !ok {
		return &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoDBText}
	}
	if s.companyUser(r) == nil && s.noRepoList() {
		return &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoReposText}
	}
	chain, p, err := odb.ReadProjectChain(ctx, id)
	if errors.Is(err, store.ErrProjectNotFound) {
		return missing
	}
	if err != nil {
		return err
	}
	if u := s.companyUser(r); u != nil {
		return s.readCompanyProjectLevel(ctx, r, c, u, chain, p)
	}
	// Read through any repository of its workspace the person can open: a
	// project holds those of every connected account.
	in, err := workspaceHolds(ctx, c.db, p.Host, p.OwnerID)
	if err != nil {
		return err
	}
	accept := func(sr store.Repository) bool { return in(sr.Host, sr.OwnerID) }
	owner := chain.Org.Level.Ref.Name
	repo, sr, ok := s.ownerRepo(ctx, r, owner, accept)
	byGrant := false
	if !ok {
		// As for an organization: a role given in Mergepace here or at
		// its organization shows the project (seenByGrant, below).
		repo, sr, ok = s.firstRepo(ctx, s.appOwnerRepos(ctx, r, owner), owner, accept)
		byGrant = ok
	}
	if !ok {
		return missing
	}
	if chain.Org.Level.Ref.Name == "" {
		chain.Org.Level.Ref.Name = sr.OwnerLogin
	}
	c.chain, c.own, c.ref = chain, projectOwnLevel(p), p.Ref()
	c.orgHost, c.orgOwnerID, c.project = p.Host, p.OwnerID, p
	c.target = levelTarget{Kind: levels.Group, Owner: sr.OwnerLogin, OwnerID: ownerIDOf(s, sr), Repo: repo, Host: sr.Host, OwnerKey: sr.OwnerID, ProjectID: p.ID}
	if byGrant && !s.seenByGrant(ctx, r, c) {
		return missing
	}
	return nil
}

// noRepoList reports whether Mergepace has no way to list the repositories
// a person can open (myRepos): neither sign-in with GitHub nor the GitHub
// App is set up.
func (s *Server) noRepoList() bool { return s.Auth == nil && s.App == nil }

// ownerStoreOf is db's ownerLevelsStore (under keptChains), if it has one.
func ownerStoreOf(db LevelsStore) (ownerLevelsStore, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	o, ok := db.(ownerLevelsStore)
	return o, ok
}

// ownerIDOf is sr's owner ID as a number, for asking the main host about it:
// 0, which every check refuses, when it isn't one and for an owner on
// another host, whose IDs are other people's here.
func ownerIDOf(s *Server, sr store.Repository) int64 {
	if !onMainHost(s, sr.Host) {
		return 0
	}
	id, err := strconv.ParseInt(sr.OwnerID, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// ---- Answers ----

// levelRefOut is a level in an answer: {"level": "project", "id": "…",
// "name": "Mobile app"}.
type levelRefOut struct {
	Level string `json:"level"`
	ID    string `json:"id"`
	Name  string `json:"name"`
}

func levelRefOf(r levels.Ref) levelRefOut {
	return levelRefOut{Level: string(r.Kind), ID: r.ID, Name: r.Name}
}

// lockedByOut is the level that locks a setting, and who can unlock it.
type lockedByOut struct {
	levelRefOut
	CanUnlock string `json:"can_unlock"`
}

func lockedByOf(r *levels.Ref) *lockedByOut {
	if r == nil {
		return nil
	}
	return &lockedByOut{levelRefOut: levelRefOf(*r), CanUnlock: canUnlock(r.Kind)}
}

// canUnlock says who can unlock a lock made at a level of kind k.
func canUnlock(k levels.Kind) string {
	switch k {
	case levels.Server:
		return "whoever runs the server"
	case levels.Org, levels.Group:
		return "workspace admins"
	}
	return "repository admins"
}

// floorOut is an "only stricter" level above the value in force, with its
// value.
type floorOut struct {
	levelRefOut
	Value any `json:"value"`
}

// inForceOut is one setting in force: its value, where it comes from, the
// level that locks it and the floors above it.
type inForceOut struct {
	Setting  string       `json:"setting"`
	Name     string       `json:"name"`
	Set      bool         `json:"set"`
	Value    any          `json:"value,omitempty"`
	From     *levelRefOut `json:"from,omitempty"`
	LockedBy *lockedByOut `json:"locked_by,omitempty"`
	Floors   []floorOut   `json:"floors,omitempty"`
}

func inForceOf(d levels.Def, res levels.Resolved) inForceOut {
	out := inForceOut{Setting: string(d.Setting), Name: d.Name, Set: res.Set, Value: res.Value, LockedBy: lockedByOf(res.LockedBy)}
	if res.Set {
		from := levelRefOf(res.From)
		out.From = &from
	}
	for _, f := range res.Floors {
		out.Floors = append(out.Floors, floorOut{levelRefOut: levelRefOf(f.Level), Value: f.Value})
	}
	return out
}

// apiEffectiveSettings is GET /api/v1/settings?repo=: every setting in
// force for the repository, as decisions read them.
func (s *Server) apiEffectiveSettings(w http.ResponseWriter, r *http.Request, c *levelCall) {
	if c.ref.Kind != levels.Repo {
		writeProblem(w, http.StatusBadRequest, "Settings in force are a repository's: use ?repo={owner}/{name}. For a workspace's own values, use /api/v1/levels/settings/{setting}.", nil)
		return
	}
	eff, err := s.resolveCall(c)
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, err.Error(), nil)
		return
	}
	list := make([]inForceOut, 0, len(levels.Defs()))
	for _, d := range levels.Defs() {
		list = append(list, inForceOf(d, eff.Get(d.Setting)))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo":     c.repo,
		"level":    levelRefOf(c.ref),
		"settings": list,
	})
}

// resolveCall is what is in force at the call's level, from the levels
// read with it and the server's.
func (s *Server) resolveCall(c *levelCall) (levels.Effective, error) {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(c.chain.Chain(), server)
	if err != nil {
		return levels.Effective{}, &levelsUnusableError{err: err}
	}
	return eff, nil
}

// levelSettingOut is one setting at one level: its own value (set false:
// the level follows the one above), its lock, its version and what is in
// force there.
type levelSettingOut struct {
	Setting string      `json:"setting"`
	Name    string      `json:"name"`
	Level   levelRefOut `json:"level"`
	Set     bool        `json:"set"`
	Value   any         `json:"value,omitempty"`
	Lock    string      `json:"lock"`
	// Version is the setting's version at the level (0: never set), to
	// send back with a change.
	Version int64      `json:"version"`
	InForce inForceOut `json:"in_force"`
	// Message and Looser are a change's answer: "Saved." and what
	// follows, and the "Looser:" lines that may apply.
	Message string   `json:"message,omitempty"`
	Looser  []string `json:"looser,omitempty"`
}

// settingOut is the call's setting as it is at its level now.
func (s *Server) settingOut(c *levelCall, d levels.Def) (levelSettingOut, error) {
	eff, err := s.resolveCall(c)
	if err != nil {
		return levelSettingOut{}, err
	}
	e := c.own.Level.Settings[d.Setting]
	lock := e.Lock
	if lock == "" {
		lock = levels.Open
	}
	return levelSettingOut{Setting: string(d.Setting), Name: d.Name, Level: levelRefOf(c.ref), Set: e.IsSet(), Value: e.Value,
		Lock: string(lock), Version: c.own.Version(d.Setting), InForce: inForceOf(d, eff.Get(d.Setting))}, nil
}

// settingOf is the {setting} the call names, or answers 404.
func settingOf(w http.ResponseWriter, r *http.Request) (levels.Def, bool) {
	d, ok := levels.Lookup(levels.Setting(r.PathValue("setting")))
	if !ok {
		names := make([]string, 0, len(levels.Defs()))
		for _, d := range levels.Defs() {
			names = append(names, string(d.Setting))
		}
		writeProblem(w, http.StatusNotFound, "There's no setting by that name. Known settings: "+strings.Join(names, ", ")+".", nil)
	}
	return d, ok
}

// apiLevelSetting is GET /api/v1/levels/settings/{setting}?…: the
// setting's own value at the level, its lock and version, and what is in
// force there.
func (s *Server) apiLevelSetting(w http.ResponseWriter, r *http.Request, c *levelCall) {
	d, ok := settingOf(w, r)
	if !ok {
		return
	}
	out, err := s.settingOut(c, d)
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- Problem details (RFC 9457) ----

// problemOut is a refusal as an RFC 9457 problem detail. Detail is the
// sentence the screen shows; Error repeats it, as every other API answer
// carries its sentence there.
type problemOut struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Error  string `json:"error"`
}

// writeProblem answers code with detail as a problem detail, with ext's
// members added (looser, locked_by, …).
func writeProblem(w http.ResponseWriter, code int, detail string, ext map[string]any) {
	body := map[string]any{}
	for k, v := range ext {
		body[k] = v
	}
	p := problemOut{Type: "about:blank", Title: http.StatusText(code), Status: code, Detail: detail, Error: detail}
	b, _ := json.Marshal(p)
	var base map[string]any
	_ = json.Unmarshal(b, &base)
	for k, v := range base {
		body[k] = v
	}
	if help := troubleshootingFor(detail); help != "" {
		body["help"] = help
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(body)
}
