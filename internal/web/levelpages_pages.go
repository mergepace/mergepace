package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// levelPagesRoutes adds the organization's page and its projects' pages.
func (s *Server) levelPagesRoutes(top *http.ServeMux) {
	// Every address under /w/ goes through workspaceAddress first: a
	// workspace's slug (#5094) is turned into the login of one of its
	// code accounts, which the pages below read the level through. The
	// old addresses under /o/ redirect here (oldOrgAddress, #231).
	mux := http.NewServeMux()
	top.Handle("/w/", s.workspaceAddress(mux))
	top.Handle("/o/", http.HandlerFunc(s.oldOrgAddress))
	top.Handle("GET "+invitePath, http.HandlerFunc(s.invitePage))
	top.Handle("GET "+newOrgPath, s.settingsUI(s.newWorkspacePage))
	top.Handle("POST "+newOrgPath, s.settingsUI(s.newWorkspacePost))
	top.Handle("POST "+joinPath, s.settingsUI(func(w http.ResponseWriter, r *http.Request) { installedJoinPost(s, w, r) })) // after installing (#756)
	mux.Handle("GET /w/{owner}", s.orgUI(s.ownerHome))
	s.modelKeyRoutes(mux) // Add a model key (team_modelkey.go)
	mux.Handle("GET /w/{owner}/"+orgTabDefaults, s.orgUI(defaultsPage(s)))
	mux.Handle("GET /w/{owner}/"+orgTabKnowledge, s.orgUI(s.ownerPage(orgTabKnowledge)))
	mux.Handle("GET /w/{owner}/"+orgTabKnowledge+"/add", s.orgUI(workspaceKnowledgeAdd(s)))
	mux.Handle("GET /w/{owner}"+levelPagesPath, s.orgUI(workspacePages(s)))
	mux.Handle("GET /w/{owner}/rules", s.orgUI(oldSettingsPage(s)))
	mux.Handle("GET /w/{owner}/team", s.orgUI(oldSettingsPage(s)))
	mux.Handle("GET /w/{owner}/projects", s.orgUI(oldProjectsPage(s)))
	mux.Handle("POST /w/{owner}/rules", s.settingsUI(s.levelRulesPost(false)))
	mux.Handle("GET /w/{owner}/p/{project}", s.orgUI(s.projectPage(orgTabHome)))
	// A project holds no settings (#326), so it has no Rules or How much
	// any more (#656): their addresses lead to its page.
	mux.Handle("GET /w/{owner}/p/{project}/rules", s.orgUI(s.projectPage(orgTabRules)))
	mux.Handle("GET /w/{owner}/p/{project}/team", s.orgUI(s.projectPage(orgTabHowMuch)))
	mux.Handle("POST /w/{owner}/p/{project}/rules", s.settingsUI(s.levelRulesPost(true)))
	s.orgPageRoutes(mux)
	s.orgDecisionsRoutes(mux)
	s.peoplePageRoutes(mux)
	s.projectsPageRoutes(mux)
	workspacePanelRoutes(s, mux)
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
	h = s.soon(s.oneSpelling(h))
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
// Addresses workspaceAddress turned into a login (workspaceAtKey) go on as they are.
func (s *Server) oneSpelling(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner := r.PathValue("owner")
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Context().Value(workspaceAtKey{}) == nil {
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
	a, ok := s.companyAccount(r.Context(), u, func(a workspaces.Account) bool { return a.Login != "" && strings.EqualFold(a.Login, owner) })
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

// workspaceSlugPath is the page of the organization with this slug. Never pass
// a code account's login: a login can later be another organization's
// slug (#5505); orgPageOf takes both.
func workspaceSlugPath(slug string) string { return "/w/" + slug }

// orgPageAt is the page of the organization r is at: built from its slug
// when workspaceAddress found the organization (workspaceAtKey), else from the owner
// in the address.
func orgPageAt(r *http.Request) string {
	slug := ""
	if o, ok := r.Context().Value(workspaceAtKey{}).(workspaces.Workspace); ok {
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
		return workspaceSlugPath(slug)
	}
	return "/w/" + owner
}

// orgPageKept is the page of repo's organization, built from the slug of
// the repository's chain (readLevels: kept in memory, read at most once
// until a setting changes, as every page that reads its settings does), or
// from the owner's login when the code account is linked to no
// organization or the chain can't be read (#5505). It never reads the git
// host on a page: only IDs already kept are used.
func (s *Server) orgPageKept(ctx context.Context, repo string) string {
	return workspaceKept(ctx, s, repo).Link
}

// workspaceKept is repo's workspace, its name and page, read as orgPageKept
// says; the owner's login stands for both when the code account is linked to
// no workspace or the chain can't be read.
func workspaceKept(ctx context.Context, s *Server, repo string) crumb {
	c, _ := workspaceKeptIn(ctx, s, repo)
	return c
}

// workspaceKeptIn is workspaceKept, and whether repo's code account is
// known to be in a workspace (false when it is in none, or that can't be
// read: the owner's login then stands for it).
func workspaceKeptIn(ctx context.Context, s *Server, repo string) (crumb, bool) {
	owner, _, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(keptIDsOnly(ctx), pageWait(levelsReadWait))
	defer cancel()
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return crumb{owner, orgPageOf("", owner)}, false
	}
	return crumb{cmp.Or(lv.workspace, owner), orgPageOf(lv.slug, owner)}, lv.slug != ""
}

// ownerPage shows the organization's page on tab.
func (s *Server) ownerPage(tab string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.renderOrgWith(w, r, r.PathValue("owner"), tab, http.StatusOK, "", nil)
	}
}

// ownerHome is /w/{owner}: the workspace's Home (#233), or Workspace for one
// with no code account linked yet (#5507), which has nothing to show there.
func (s *Server) ownerHome(w http.ResponseWriter, r *http.Request) {
	tab := orgTabHome
	if noCodeOrgOf(r) != nil {
		tab = orgTabLinked
	}
	s.ownerPage(tab)(w, r)
}

// projectPage shows a project's page (#656: its Home, narrowed to it). A
// project has no tabs: any other tab's address (Rules, How much, People:
// a project holds no settings and no roles) leads to the page, after the
// same checks, so the redirect never tells whether a project exists.
func (s *Server) projectPage(tab string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		seen := s.ownerSeen(r, r.PathValue("owner"))
		id := r.PathValue("project")
		if seen == "" || !projectIDShape(id) {
			s.notFound(w, r)
			return
		}
		if tab != orgTabHome {
			to := orgPageAt(r) + "/p/" + id
			if r.URL.RawQuery != "" {
				to += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, to, http.StatusMovedPermanently)
			return
		}
		s.renderLevel(w, r, levelSpot{owner: seen, project: id}, tab, http.StatusOK, nil, "")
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

// Every page shows something within a second or two (AGENTS.md), however
// slow the code host is. A page of soonPages is built as always, off to the
// side: done within soonWait, it is the answer, as before. If not, the
// person gets the page's frame with "Reading…" at once, which says nothing
// about the repository, and the frame asks for the same page again (app.js,
// data-page-soon): that request waits for the build under way, so nothing
// is read twice, and swaps the page in. Every check of who may see what
// runs in the build, unchanged.

const (
	// soonWait is how long a page may take before its frame answers.
	soonWait = 900 * time.Millisecond
	// soonAskWait is how long the frame's own request waits for the build.
	soonAskWait = 50 * time.Second
	// soonBuildFor bounds one build.
	soonBuildFor = 2 * time.Minute
	// soonKeep is how long a finished build waits for the frame that asked.
	soonKeep = 10 * time.Second
	// soonMost bounds the builds kept or running; past it a page is built
	// as it was before, with its reader waiting.
	soonMost = 300
	// soonHeader marks the frame's own request.
	soonHeader = "Mp-Page-Soon"
)

// soonSetupPage is the repository's own page (settingspage.go), which answers
// with a frame as the pages of soonPages do.
const soonSetupPage = "GET /r/{owner}/{name}/setup"

// soonPages are the pages that read the code host before they can answer.
var soonPages = map[string]bool{
	"GET /{$}":                            true,
	"GET /r/{owner}/{name}/today":         true,
	"GET /r/{owner}/{name}/tasks":         true,
	"GET /r/{owner}/{name}/task/{id}":     true,
	"GET /r/{owner}/{name}/pr/{n}":        true,
	"GET /r/{owner}/{name}/agents":        true,
	"GET /r/{owner}/{name}/merging":       true,
	"GET /r/{owner}/{name}/merging/rules": true,
	"GET /r/{owner}/{name}/knowledge":     true,
	"GET /r/{owner}/{name}/report":        true,
	"GET /r/{owner}/{name}/security":      true,
	"GET /settings":                       true,
	"GET /w/{owner}":                      true,
	"GET /w/{owner}/defaults":             true,
	"GET /w/{owner}/knowledge":            true,
	"GET /w/{owner}/people":               true,
	"GET /w/{owner}/settings":             true,
	"GET /w/{owner}/model-key":            true,
	"GET /w/{owner}/p/{project}":          true,
	"GET /w/{owner}/p/{project}/rules":    true,
	"GET /w/{owner}/p/{project}/team":     true,
	"GET /w/{owner}/p/{project}/people":   true,
}

// soonBuild is one page being built for one person.
type soonBuild struct {
	done chan struct{}
	fw   *flightWriter
	at   time.Time // when it finished; zero while it runs
}

// over says the build has finished.
func (b *soonBuild) over() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// soonSet is the builds, by address and credentials. The zero value is ready.
type soonSet struct {
	mu sync.Mutex
	m  map[string]*soonBuild
	// late, when set, says when the wait is over in place of soonWait and
	// soonAskWait (tests); nil is never.
	late func(asked bool) <-chan time.Time
}

// join is the build for key: the one there, or a new one the caller starts.
// It is nil when too many are kept.
func (b *soonSet) join(key string, now time.Time) (bd *soonBuild, start bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, x := range b.m {
		if !x.at.IsZero() && now.Sub(x.at) >= soonKeep {
			delete(b.m, k)
		}
	}
	if bd := b.m[key]; bd != nil {
		return bd, false
	}
	if len(b.m) >= soonMost {
		return nil, false
	}
	if b.m == nil {
		b.m = map[string]*soonBuild{}
	}
	bd = &soonBuild{done: make(chan struct{})}
	b.m[key] = bd
	return bd, true
}

// finish marks bd over at now.
func (b *soonSet) finish(bd *soonBuild, now time.Time) {
	b.mu.Lock()
	bd.at = now
	b.mu.Unlock()
	close(bd.done)
}

// take forgets bd: its page is handed over, once.
func (b *soonSet) take(key string, bd *soonBuild) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m[key] == bd {
		delete(b.m, key)
	}
}

type soonKey struct{}

// soon answers h's page within soonWait, or its frame. A page that says what
// a press left (panelResultKey) is that press's own: it joins no build.
func (s *Server) soon(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !(soonPages[r.Pattern] || r.Pattern == soonSetupPage) || isHX(r) || r.Context().Value(soonKey{}) != nil || r.Context().Value(panelResultKey{}) != nil {
			h(w, r)
			return
		}
		sum := sha256.Sum256([]byte(r.URL.RequestURI() + "\n" + r.Header.Get("Cookie") + "\n" + r.Header.Get("Authorization")))
		key := hex.EncodeToString(sum[:])
		bd, start := s.soons.join(key, s.Now())
		if bd == nil {
			h(w, r)
			return
		}
		if start {
			ctx, cancel := context.WithTimeout(onePageChains(context.WithValue(context.WithoutCancel(r.Context()), soonKey{}, true), s.Now), soonBuildFor)
			br := r.WithContext(ctx)
			s.goBackground("page", func() {
				defer cancel()
				fw := &flightWriter{h: http.Header{}}
				defer func() {
					if p := recover(); p != nil {
						s.Log.Error("page", "route", r.Pattern, "panic", p)
						fw = &flightWriter{h: http.Header{}, status: http.StatusInternalServerError}
						fw.b.WriteString("Something went wrong on this page. Reload it.")
					}
					if fw.status == 0 {
						fw.status = http.StatusOK
					}
					bd.fw = fw
					s.soons.finish(bd, s.Now())
				}()
				h(fw, br)
			})
		}
		asked := r.Header.Get(soonHeader) != ""
		wait := pageWait(soonWait)
		if asked {
			wait = pageWait(soonAskWait)
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		late := t.C
		if s.soons.late != nil {
			late = s.soons.late(asked)
		}
		if bd.over() {
			late = nil // the page is there: never its frame
		}
		select {
		case <-bd.done:
			s.soons.take(key, bd)
			for k, v := range bd.fw.h {
				w.Header()[k] = v
			}
			w.WriteHeader(bd.fw.status)
			_, _ = w.Write(bd.fw.b.Bytes())
		case <-late:
			w.Header().Set("Cache-Control", "no-store")
			if asked {
				w.WriteHeader(http.StatusAccepted) // still building: the frame asks again
				return
			}
			s.renderSoon(w, r)
		case <-r.Context().Done():
		}
	}
}

// renderSoon draws the frame: the app bar, the repository's tabs when the
// address names one (its name is all it says), and "Reading…". It reads
// nothing from the code host.
func (s *Server) renderSoon(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	settings := r.URL.Path == "/settings"
	if settings {
		repo = s.cleanRepo(r.URL.Query().Get("repo"))
	}
	d := s.page(r, pageData{Title: "Reading…", Repos: s.repoListOf(r, true).repos, Error: "reading"})
	d.Error, d.SSO, d.SSOURL = "", false, ""
	if validRepo(repo) {
		d.Title, d.Repo, d.Tab = repo, repo, firstPaintTabs[r.Pattern]
	}
	if settings || r.Pattern == soonSetupPage { // the bar and the tabs as on the page itself
		d.SettingsView = &settingsView{OfRepo: !settings}
	}
	d.Checking = r.URL.RequestURI()
	s.render(w, "soon", "layout.html", d)
}

// flightWriter takes a handler's answer, to be sent later.
type flightWriter struct {
	h      http.Header
	status int
	b      bytes.Buffer
}

func (w *flightWriter) Header() http.Header { return w.h }

func (w *flightWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *flightWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.b.Write(p)
}
