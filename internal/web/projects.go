package web

// The projects API (docs/design/projects/README.md, "API and MCP",
// "Moving a repository, and changing projects"; #218):
//
//   - POST /api/v1/projects?org={owner} with {"name": …}: make a project;
//   - PATCH /api/v1/projects/{id} with {"name": …}: rename it;
//   - POST /api/v1/projects/preview with {"repo": …, "to": …} (to: a
//     project ID, or "" for "Not in a project") or {"delete": id}: the
//     preview's lines and the versions they used, changing nothing;
//   - PUT /api/v1/projects/{id}/repos?repo={owner}/{name} with
//     {"versions": […]}: move the repository into the project;
//   - DELETE /api/v1/projects/{id}/repos?repo=… with {"versions": […]}:
//     take it out ("Not in a project");
//   - DELETE /api/v1/projects/{id} with {"versions": […]}: delete it (kept
//     30 days for "Undo the delete");
//   - POST /api/v1/projects/{id}/undo/preview: what "Undo the delete" of a
//     deleted project changes, changing nothing;
//   - POST /api/v1/projects/{id}/undo with {"versions": […]}: bring it
//     back, with those of its repositories that aren't in another project
//     now (#3029); projects hold no settings since they became groups
//     (#326), so none come back.
//
// Every one is for the organization's admins only, from a web sign-in
// with a same-origin request, as the settings API's changes (#214); any
// token is refused. A move or a delete carries the versions its preview
// used and is refused, with the new preview, when any changed; so does
// an undo. Each writes
// an audit entry (with the preview's lines, "Looser:" ones included) and
// queues rechecks; a move rebuilds the usage buckets of the projects with
// a budget of their own.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Sentences of the projects API.
const (
	projectNameBodyText    = `Send JSON: {"name": "Mobile app"}: 1 to 60 characters.`
	projectVersionsText    = `Send JSON: {"versions": […]}: the versions from the preview (POST /api/v1/projects/preview), so a change made since isn't missed.`
	projectPreviewBodyText = `Send JSON: {"repo": "owner/name", "to": "project ID"} ("to": "" takes it out of its project), {"repos": ["owner/name", …], "to": "project ID"}, {"name": "Mobile app", "repos": ["owner/name", …]} for a new project, or {"delete": "project ID"}.`
	projectReposText       = `Send the repositories to move as {"repos": ["owner/name", …]}.`
	projectNoTargetText    = "Name the project to move them to (to), or a name (name) to make a new one."
	projectMakeOrgText     = "Name the workspace to make the project in: ?org={owner}."
	projectRepoQueryText   = "Name the repository: ?repo={owner}/{name}."
)

// projectPreviewRepos is the most repositories a delete's preview reads
// and lists one by one; a bigger project's preview says how many more.
const projectPreviewRepos = 200

// projectsStore is what the projects API changes (store.DB).
type projectsStore interface {
	MakeProject(ctx context.Context, host, ownerID, orgName, name string, who store.Who) (store.Project, error)
	MakeProjectWith(ctx context.Context, host, ownerID, orgName, name string, who store.Who, moves *store.RepoMoves) (store.Project, error)
	RenameProject(ctx context.Context, id, name string, who store.Who) error
	DeleteProjectChecked(ctx context.Context, id string, who store.Who, repos []string, note string, versions []store.LevelVersions) error
	MoveProjectRepo(ctx context.Context, m store.RepoMove) error
	MoveProjectRepos(ctx context.Context, m store.RepoMoves) error
	ProjectRepos(ctx context.Context, id string) ([]store.Repository, error)
	DeletedProject(ctx context.Context, id string) (store.DeletedProject, error)
	UndoProjectDelete(ctx context.Context, u store.ProjectUndo) (store.Project, error)
	// The Projects tab's lists.
	Projects(ctx context.Context, host, ownerID string) ([]store.Project, error)
	DeletedProjects(ctx context.Context, host, ownerID string) ([]store.DeletedProject, error)
}

// projectsStoreOf is db's projectsStore (under keptChains), if it has one.
func projectsStoreOf(db LevelsStore) (projectsStore, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	p, ok := db.(projectsStore)
	return p, ok
}

// projectsRoutes adds the projects API (from levelsRoutes).
func (s *Server) projectsRoutes(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/projects", s.levelsAPI(true, s.apiMakeProject))
	mux.Handle("POST /api/v1/projects/preview", s.projectAPI(false, s.apiProjectPreview))
	mux.Handle("PATCH /api/v1/projects/{id}", s.projectAPI(true, s.apiRenameProject))
	mux.Handle("DELETE /api/v1/projects/{id}", s.projectAPI(true, s.apiDeleteProject))
	mux.Handle("PUT /api/v1/projects/{id}/repos", s.projectAPI(true, s.apiMoveProjectRepo))
	mux.Handle("DELETE /api/v1/projects/{id}/repos", s.projectAPI(true, s.apiRemoveProjectRepo))
	// A deleted project is no level any more: these name it by the path
	// and check who may themselves.
	mux.Handle("POST /api/v1/projects/{id}/undo/preview", s.levelsAPIFree(s.apiUndoPreview))
	mux.Handle("POST /api/v1/projects/{id}/undo", s.levelsAPIFree(s.apiUndoDelete))
}

// projectQueryKey carries the call's original query into a projectAPI
// handler: the level is named by the path's {id}.
type projectQueryKey struct{}

// projectAPI wraps a projects API handler as levelsAPI does a settings
// one (writes only from a person's web sign-in): with the path's {id} as
// the level (?project=) when byID, else with no level read (the handler
// reads the levels it needs; c is nil). The original query is in the
// request's context (projectQuery).
func (s *Server) projectAPI(byID bool, h func(http.ResponseWriter, *http.Request, *levelCall)) http.Handler {
	var inner http.Handler
	if byID {
		inner = s.levelsAPI(true, h)
	} else {
		// Same checks as levelsAPI, but no level is named by the query.
		inner = s.levelsAPIFree(h)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		r2 := r.WithContext(context.WithValue(r.Context(), projectQueryKey{}, q))
		if byID {
			u := *r.URL
			u.RawQuery = url.Values{"project": {r.PathValue("id")}}.Encode()
			r2.URL = &u
		}
		inner.ServeHTTP(w, r2)
	})
}

// levelsAPIFree is levelsAPI for a write that names its levels in its
// body: the same refusals of tokens and of people not signed in, then the
// pages' checks (a same-origin request), with no level read up front.
func (s *Server) levelsAPIFree(h func(http.ResponseWriter, *http.Request, *levelCall)) http.Handler {
	page := s.ui(func(w http.ResponseWriter, r *http.Request) {
		if !s.levelsOn(r.Context()) {
			if s.LevelsDB == nil {
				writeProblem(w, http.StatusServiceUnavailable, levelsNoDBText, nil)
				return
			}
			writeProblem(w, http.StatusServiceUnavailable, levelsOffText, nil)
			return
		}
		h(w, r, nil)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if agentCall(r) {
			writeProblem(w, http.StatusForbidden, msgAgentsCantChangeSettings, nil)
			return
		}
		if s.Auth != nil && s.Auth.Current(r) == nil {
			writeProblem(w, http.StatusUnauthorized, levelSignInText, nil)
			return
		}
		page.ServeHTTP(w, r)
	})
}

// projectQuery is the call's original query (projectAPI).
func projectQuery(r *http.Request) url.Values {
	if q, ok := r.Context().Value(projectQueryKey{}).(url.Values); ok {
		return q
	}
	return r.URL.Query()
}

// projectOut is a project in an answer.
type projectOut struct {
	ID   string      `json:"id"`
	Name string      `json:"name"`
	Org  levelRefOut `json:"org"`
}

// projectDoneOut is the answer to a change.
type projectDoneOut struct {
	Project *projectOut `json:"project,omitempty"`
	Message string      `json:"message"`
	// Lines are the preview's lines of a move or a delete.
	Lines  []string `json:"lines,omitempty"`
	Looser bool     `json:"looser,omitempty"`
}

// moveVersion is one version a move's or a delete's preview used: a
// setting's version at one level, or (no setting) that the level was in
// the chains at all, so a repository that changed projects since, or a
// project whose repositories changed, is a change too.
type moveVersion struct {
	Level   string `json:"level"`
	ID      string `json:"id"`
	Setting string `json:"setting,omitempty"`
	Version int64  `json:"version"`
}

// projectPreviewOut is a move's or a delete's preview.
type projectPreviewOut struct {
	Lines    []string      `json:"lines"`
	Looser   bool          `json:"looser"`
	Versions []moveVersion `json:"versions"`
}

// projectBody is the body of the projects API's calls.
type projectBody struct {
	Name     *string       `json:"name"`
	Versions []moveVersion `json:"versions"`
	Repo     string        `json:"repo"`
	Repos    []string      `json:"repos"`
	To       *string       `json:"to"`
	Delete   string        `json:"delete"`
}

// readProjectBody reads a call's JSON body; text is the refusal when it
// isn't one.
func readProjectBody(w http.ResponseWriter, r *http.Request, text string) (projectBody, bool) {
	var b projectBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, levelBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		writeProblem(w, http.StatusBadRequest, text, nil)
		return b, false
	}
	return b, true
}

// projectsDB is the call's projects store, or answers that there is none.
func (s *Server) projectsDB(w http.ResponseWriter, db LevelsStore) (projectsStore, bool) {
	p, ok := projectsStoreOf(db)
	if !ok {
		writeProblem(w, http.StatusServiceUnavailable, levelsNoDBText, nil)
	}
	return p, ok
}

// whoOn is the person on r as levels record a change.
func (s *Server) whoOn(r *http.Request) store.Who {
	login, id := s.userID(r)
	return heldBy{login: login, id: id}.who()
}

// projectErrOf is a store error as the status and sentence to answer with
// (retry: the call may be tried again in a minute).
func (s *Server) projectErrOf(what string, err error) (code int, text string, retry bool) {
	var taken *store.ProjectNameTakenError
	var refused *store.RefusedError
	switch {
	case errors.As(err, &taken):
		return http.StatusConflict, taken.Error(), false
	case errors.As(err, &refused):
		return http.StatusConflict, refused.Error(), false
	case errors.Is(err, store.ErrProjectName):
		return http.StatusUnprocessableEntity, err.Error(), false
	case errors.Is(err, store.ErrProjectNotFound), errors.Is(err, store.ErrDeletedProjectNotFound):
		return http.StatusNotFound, err.Error(), false
	}
	s.Log.Warn("projects API: couldn't save", "what", what, "err", err)
	return http.StatusServiceUnavailable, levelSaveFailedText, true
}

// projectSaveErr answers a change the store refused or couldn't make.
func (s *Server) projectSaveErr(w http.ResponseWriter, what string, err error) {
	code, text, retry := s.projectErrOf(what, err)
	if retry {
		w.Header().Set("Retry-After", "60")
	}
	writeProblem(w, code, text, nil)
}

// apiMakeProject is POST /api/v1/projects?org={owner} with {"name": …}.
func (s *Server) apiMakeProject(w http.ResponseWriter, r *http.Request, c *levelCall) {
	if c.ref.Kind != levels.Org {
		writeProblem(w, http.StatusBadRequest, projectMakeOrgText, nil)
		return
	}
	body, ok := readProjectBody(w, r, projectNameBodyText)
	if !ok || body.Name == nil {
		if ok {
			writeProblem(w, http.StatusBadRequest, projectNameBodyText, nil)
		}
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	if !mayGroupCall(ctx, s, w, r, c, body.Repos...) {
		return
	}
	pdb, ok := s.projectsDB(w, c.db)
	if !ok {
		return
	}
	if len(body.Repos) > 0 {
		s.makeProjectWithRepos(w, r, c, pdb, body)
		return
	}
	p, err := pdb.MakeProject(ctx, c.orgHost, c.orgOwnerID, c.ref.Name, *body.Name, s.whoOn(r))
	if err != nil {
		s.projectSaveErr(w, "make", err)
		return
	}
	s.LevelsChanged()
	writeJSON(w, http.StatusCreated, projectDoneOut{Project: &projectOut{ID: p.ID, Name: p.Name, Org: levelRefOf(c.ref)},
		Message: "Made project " + p.Name + ". Move repositories into it next."})
}

// makeProjectWithRepos is POST /api/v1/projects with "repos" and the
// "versions" of their preview: the project and its repositories are made in
// one step.
func (s *Server) makeProjectWithRepos(w http.ResponseWriter, r *http.Request, c *levelCall, pdb projectsStore, body projectBody) {
	if body.Versions == nil {
		writeProblem(w, http.StatusBadRequest, projectVersionsText, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	plan, p := s.planMoves(ctx, r, c.db, body.Repos, "", *body.Name, c)
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	if !sameMoveVersions(body.Versions, plan.preview.Versions) {
		writeProblem(w, http.StatusConflict, levelPreviewMovedText, map[string]any{"preview": plan.preview})
		return
	}
	made, err := s.commitMoves(ctx, r, pdb, plan)
	if err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			s.previewMoved(w, func() (movePlan, *levelProblem) { return s.planMoves(ctx, r, c.db, body.Repos, "", *body.Name, c) })
			return
		}
		s.projectSaveErr(w, "make", err)
		return
	}
	s.LevelsChanged()
	writeJSON(w, http.StatusCreated, projectDoneOut{Project: &projectOut{ID: made.ID, Name: made.Name, Org: levelRefOf(c.ref)},
		Message: movedWords(plan, made.Name), Lines: plan.preview.Lines, Looser: plan.preview.Looser})
}

// apiRenameProject is PATCH /api/v1/projects/{id} with {"name": …}.
func (s *Server) apiRenameProject(w http.ResponseWriter, r *http.Request, c *levelCall) {
	body, ok := readProjectBody(w, r, projectNameBodyText)
	if !ok || body.Name == nil {
		if ok {
			writeProblem(w, http.StatusBadRequest, projectNameBodyText, nil)
		}
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	if !mayGroupCall(ctx, s, w, r, c) {
		return
	}
	pdb, ok := s.projectsDB(w, c.db)
	if !ok {
		return
	}
	if err := pdb.RenameProject(ctx, c.ref.ID, *body.Name, s.whoOn(r)); err != nil {
		s.projectSaveErr(w, "rename", err)
		return
	}
	s.LevelsChanged()
	name := strings.TrimSpace(*body.Name)
	org := levels.Ref{Kind: levels.Org}
	if c.chain.Org != nil {
		org = c.chain.Org.Level.Ref
	}
	writeJSON(w, http.StatusOK, projectDoneOut{Project: &projectOut{ID: c.ref.ID, Name: name, Org: levelRefOf(org)},
		Message: "Renamed project " + c.ref.Name + " to " + name + "."})
}
