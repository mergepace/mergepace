package web

// Deleting a project and undoing the delete (#218, #3029).

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// commitDelete deletes project id as plan (a planDelete) worked it out.
func (s *Server) commitDelete(ctx context.Context, r *http.Request, pdb projectsStore, id string, plan movePlan) error {
	return pdb.DeleteProjectChecked(ctx, id, s.whoOn(r), plan.repos, auditLines(plan.preview.Lines), plan.versions)
}

// commitUndo brings back the deleted project uc as plan (a planUndo)
// worked it out.
func (s *Server) commitUndo(ctx context.Context, r *http.Request, pdb projectsStore, uc *undoCall, plan movePlan) (store.Project, error) {
	u := store.ProjectUndo{ID: uc.d.ID, DeletedAt: uc.d.DeletedAt, Who: s.whoOn(r), Repos: plan.repos,
		Note: auditLines(plan.preview.Lines), Versions: plan.versions}
	return pdb.UndoProjectDelete(ctx, u)
}

// apiDeleteProject is DELETE /api/v1/projects/{id} with {"versions": […]}.
func (s *Server) apiDeleteProject(w http.ResponseWriter, r *http.Request, c *levelCall) {
	sent, ok := readVersions(w, r)
	if !ok {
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
	plan, p := s.planDelete(ctx, r, c)
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		writeProblem(w, http.StatusConflict, levelPreviewMovedText, map[string]any{"preview": plan.preview})
		return
	}
	if err := s.commitDelete(ctx, r, pdb, c.ref.ID, plan); err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			s.previewMoved(w, func() (movePlan, *levelProblem) { return s.planDelete(ctx, r, c) })
			return
		}
		s.projectSaveErr(w, "delete", err)
		return
	}
	s.LevelsChanged()
	writeJSON(w, http.StatusOK, projectDoneOut{Message: "Deleted project " + c.ref.Name + ". It is kept 30 days, so the delete can be undone.",
		Lines: plan.preview.Lines, Looser: plan.preview.Looser})
}

// previewMoved answers a change the store found stale: "Something changed
// since this preview. Here is the new one.", with the new preview when it
// can be worked out.
func (s *Server) previewMoved(w http.ResponseWriter, again func() (movePlan, *levelProblem)) {
	var ext map[string]any
	if plan, p := again(); p == nil {
		ext = map[string]any{"preview": plan.preview}
	}
	writeProblem(w, http.StatusConflict, levelPreviewMovedText, ext)
}

// auditLines are a preview's lines for the audit entry: without the last
// line ("Nothing changes until you move it."), which is for the screen.
func auditLines(lines []string) string {
	if n := len(lines); n > 0 && strings.HasPrefix(lines[n-1], "Nothing changes until") {
		lines = lines[:n-1]
	}
	return strings.Join(lines, " ")
}

// deletedVersionLevel is the level of the version an undo's preview names
// for the delete itself: a delete after the preview (the project brought
// back and deleted again) is a change too.
const deletedVersionLevel = "deleted_project"

// undoCall is "Undo the delete" of one deleted project, with who may.
type undoCall struct {
	d   store.DeletedProject
	org *store.StoredLevel
	// orgLogin is the organization's login, for the repositories' names.
	orgLogin string
}

// readDeleted reads the deleted project id for an undo and checks, fresh,
// that the person on r may bring it back: a member of its workspace (mayGroup),
// one with a repository they can open (else it is answered as gone, as
// one that doesn't exist).
func (s *Server) readDeleted(ctx context.Context, r *http.Request, db LevelsStore, id string) (*undoCall, *levelProblem) {
	pdb, ok := projectsStoreOf(db)
	odb, ok2 := ownerStoreOf(db)
	if !ok || !ok2 {
		return nil, &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoDBText}
	}
	if s.noRepoList() {
		return nil, &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoReposText}
	}
	missing := notFoundProblem(store.ErrDeletedProjectNotFound.Error())
	d, err := pdb.DeletedProject(ctx, id)
	if errors.Is(err, store.ErrDeletedProjectNotFound) {
		return nil, missing
	}
	if err != nil {
		return nil, problemOf(s, err)
	}
	chain, err := odb.ReadOrgChain(ctx, d.Host, d.OwnerID, "")
	if err != nil {
		return nil, problemOf(s, err)
	}
	in, err := workspaceHolds(ctx, db, d.Host, d.OwnerID)
	if err != nil {
		return nil, problemOf(s, err)
	}
	repo, sr, ok := s.ownerRepo(ctx, r, chain.Org.Level.Ref.Name, func(sr store.Repository) bool { return in(sr.Host, sr.OwnerID) })
	if !ok {
		return nil, missing
	}
	if chain.Org.Level.Ref.Name == "" {
		chain.Org.Level.Ref.Name = sr.OwnerLogin
	}
	c := &levelCall{db: db, orgHost: d.Host, orgOwnerID: d.OwnerID, ref: levels.Ref{Kind: levels.Org},
		target: levelTarget{Kind: levels.Org, Owner: sr.OwnerLogin, OwnerID: ownerIDOf(s, sr), Repo: repo, Host: sr.Host, OwnerKey: sr.OwnerID}}
	if ed := mayGroup(ctx, s, r, c); !ed.OK {
		p := &levelProblem{code: http.StatusForbidden, detail: ed.Why}
		if ed.Failed {
			p.code = http.StatusServiceUnavailable
		}
		if ed.URL != "" {
			p.ext = map[string]any{"url": ed.URL}
		}
		return nil, p
	}
	return &undoCall{d: d, org: chain.Org, orgLogin: sr.OwnerLogin}, nil
}

// planUndo works out "Undo the delete": the project comes back (without
// settings: projects hold none), and each repository of its list that is in no
// project now moves into it; those in another project now stay there.
func (s *Server) planUndo(ctx context.Context, db LevelsStore, uc *undoCall) (movePlan, *levelProblem) {
	var plan movePlan
	d := uc.d
	server, _ := s.serverLevel()
	seen := map[string]bool{}
	vs := versionsOf(nil, seen, uc.org)
	vs = append(vs, moveVersion{Level: deletedVersionLevel, ID: d.ID, Version: d.DeletedAt.UnixMicro()})
	plan.versions = storedVersions(uc.org)
	plan.repos = []string{}
	var stay, blocks []string
	looser, listed, back := false, 0, 0
	for _, r := range d.Repos {
		key := store.RepoKey(r.Host, r.RepoID)
		if e, ok := d.Elsewhere[strings.ToLower(key)]; ok {
			stay = append(stay, r.Name+" stays in project "+e.Name+", where it is now.")
			continue
		}
		back++
		plan.repos = append(plan.repos, key)
		if listed >= projectPreviewRepos {
			// Not read one by one, but their presence still counts.
			vs = append(vs, moveVersion{Level: string(levels.Repo), ID: key})
			continue
		}
		listed++
		sr := store.Repository{Host: r.Host, OwnerID: d.OwnerID, RepoID: r.RepoID, OwnerLogin: uc.orgLogin, Name: r.Name}
		before, err := db.ReadChain(ctx, sr)
		if err != nil {
			return plan, problemOf(s, err)
		}
		if before.Project != nil {
			// It went into a project since the list was read.
			return plan, &levelProblem{code: http.StatusConflict, detail: levelPreviewMovedText}
		}
		pv, err := levels.MovePreview(levels.Move{Repo: r.Name, Before: before.Chain(), After: before.Chain(), ToProject: d.Name}, server)
		if err != nil {
			return plan, &levelProblem{code: http.StatusServiceUnavailable,
				detail: "Mergepace can't tell what undoing this delete changes just now (" + err.Error() + "), so nothing was changed."}
		}
		// Its own lines, without MovePreview's first ("Moving … changes:")
		// and last ("Nothing changes until you move it.").
		blocks = append(blocks, r.Name+" changes:")
		blocks = append(blocks, pv.Lines[1:len(pv.Lines)-1]...)
		looser = looser || pv.Looser
		vs = versionsOf(vs, seen, before.Repo)
		plan.versions = append(plan.versions, storedVersions(before.Repo)...)
	}
	// Its settings don't come back: projects hold none since they became
	// groups (#326).
	head := "Undoing the delete brings back project " + d.Name
	switch had := len(d.Repos); {
	case had == 0:
		head += ". It had no repositories."
	case back == 0:
		head += ". Its repositories are in other projects now, so they stay there."
	case back == had && had == 1:
		head += " and its 1 repository."
	case back == had:
		head += " and its " + strconv.Itoa(had) + " repositories."
	default:
		head += " and " + strconv.Itoa(back) + " of its " + strconv.Itoa(had) + " repositories."
	}
	lines := append([]string{head}, stay...)
	lines = append(lines, blocks...)
	if more := back - listed; more > 0 {
		lines = append(lines, "And "+strconv.Itoa(more)+" more repositories, not listed here.")
	}
	lines = append(lines, "Nothing changes until you undo the delete.")
	plan.preview = projectPreviewOut{Lines: lines, Looser: looser, Versions: vs}
	return plan, nil
}

// apiUndoPreview is POST /api/v1/projects/{id}/undo/preview: what "Undo
// the delete" changes, changing nothing. Only for people who may undo it.
func (s *Server) apiUndoPreview(w http.ResponseWriter, r *http.Request, _ *levelCall) {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	db := s.levelsStore()
	if db == nil {
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, levelReadFailedText, nil)
		return
	}
	uc, p := s.readDeleted(ctx, r, db, r.PathValue("id"))
	if p == nil {
		var plan movePlan
		if plan, p = s.planUndo(ctx, db, uc); p == nil {
			writeJSON(w, http.StatusOK, plan.preview)
			return
		}
	}
	writeLevelProblem(w, p)
}

// apiUndoDelete is POST /api/v1/projects/{id}/undo with {"versions":
// […]}: the deleted project comes back, after its preview.
func (s *Server) apiUndoDelete(w http.ResponseWriter, r *http.Request, _ *levelCall) {
	sent, ok := readVersions(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	db := s.levelsStore()
	if db == nil {
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, levelReadFailedText, nil)
		return
	}
	pdb, ok := s.projectsDB(w, db)
	if !ok {
		return
	}
	id := r.PathValue("id")
	uc, p := s.readDeleted(ctx, r, db, id)
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	plan, p := s.planUndo(ctx, db, uc)
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		writeProblem(w, http.StatusConflict, levelPreviewMovedText, map[string]any{"preview": plan.preview})
		return
	}
	got, err := s.commitUndo(ctx, r, pdb, uc, plan)
	if err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			s.previewMoved(w, func() (movePlan, *levelProblem) {
				again, p := s.readDeleted(ctx, r, db, id)
				if p != nil {
					return movePlan{}, p
				}
				return s.planUndo(ctx, db, again)
			})
			return
		}
		s.projectSaveErr(w, "undo", err)
		return
	}
	s.LevelsChanged()
	writeJSON(w, http.StatusOK, projectDoneOut{Project: &projectOut{ID: got.ID, Name: got.Name, Org: levelRefOf(uc.org.Level.Ref)},
		Message: "Brought back project " + got.Name + ".", Lines: plan.preview.Lines, Looser: plan.preview.Looser})
}
