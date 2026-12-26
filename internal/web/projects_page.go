package web

// The organization page's Projects tab (#223).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// ---- The organization page's Projects tab (#223) ----
//
// docs/design/projects/README.md, "Moving a repository, and changing
// projects" and "Getting around (amended 2026-11-01)"; mockup
// docs/design/ui/mockups/Levels.dc.html, page org. The forms post without
// script to /w/{owner}/projects. A move, a delete and an undo are two
// posts: the first shows the preview (changing nothing), the second, from
// its "Move it", "Delete it" or "Undo the delete", carries the versions the
// preview used and makes the change only if none changed since: else the
// new preview is shown, with "Something changed since this preview. Here
// is the new one.". Every post asks fresh whether the person may change
// the organization, as the API does, and goes through the same plans and
// store calls (planMove, planDelete, planUndo, commitMove, commitDelete,
// commitUndo).

// Acts of the Projects tab's forms.
const (
	projActMake          = "make"
	projActRename        = "rename"
	projActMovePreview   = "move-preview"
	projActMove          = "move"
	projActAddPreview    = "add-preview"
	projActAdd           = "add"
	projActDeletePreview = "delete-preview"
	projActDelete        = "delete"
	projActUndoPreview   = "undo-preview"
	projActUndo          = "undo"
)

// Words of the Projects tab.
const (
	projectsNoPick     = "Nothing changed: pick a project, or \"Not in a project\", to move it to."
	projectsNotHere    = "Nothing changed: that isn't a project or repository of this workspace. Reload the page."
	projectsNotInOrg   = "Nothing changed: that repository isn't in this workspace."
	projectsNotNamed   = "Nothing changed: type a name for the project."
	projectsNoneTicked = "Nothing changed: tick the repositories to move into the project."
	projectsBack       = "Not in a project"
	projectsPageRepos  = 300
	projectsMoreRepos  = "Showing the first 300 repositories. Move the others from their own pages or with the API."
	projectsPreviewEnd = "Nothing changes until you "
)

// projectsView is the Projects tab.
type projectsView struct {
	Post string
	// Groups are the projects with their repositories, then "Not in a
	// project".
	Groups  []projGroup
	Deleted []projDeleted
	CanEdit bool
	None    bool
	More    bool
	// Preview is the question a post left; Msg what it made; Problem why
	// nothing changed.
	Preview *projPreview
	Msg     string
	Problem string
	// MakeOpen keeps "Make a project" open, with MakeName typed in it.
	MakeOpen bool
	MakeName string
	// MakeRepos are the repositories ticked in it.
	MakeRepos []string
	// Pick is the checklist of the organization's repositories (the same
	// one in "Make a project" and each project's "Add repositories").
	Pick []projPick
}

// pickList is the checklist for the form of project skip ("" is "Make a
// project"): the repositories already in that project aren't in it.
type pickList struct {
	List []projPick
	Skip string
}

// PickFor is the checklist for a form of project skip.
func (v *projectsView) PickFor(skip string) pickList { return pickList{List: v.Pick, Skip: skip} }

// projPick is one repository of the checklist: where it is now, in words
// ("not in a project", "now in Client X"), and that project's ID.
type projPick struct {
	Name, Now, In string
	Ticked        bool
}

// projGroup is one project (ID "" for "Not in a project").
type projGroup struct {
	ID, Name, Count string
	Href            string
	Editable        bool
	Repos           []projRepo
}

// projRepo is one repository, with the choices of "Move to".
type projRepo struct {
	Name    string
	Options []projOption
}

type projOption struct {
	ID, Text string
	On       bool
}

// projDeleted is a project deleted less than 30 days ago.
type projDeleted struct{ ID, Name string }

// projPreview is a preview with its confirmation: the title, the lines
// ("Looser:" ones first), the closing line and the form that makes the
// change.
type projPreview struct {
	Title  string
	Lines  []projLine
	After  string
	Go     string
	Fields []levelField
	Moved  bool
}

type projLine struct {
	Text   string
	Looser bool
}

// askPreview is a plan's preview as the page shows it: its first line is
// the title and its last, when it says so, what happens only after the
// confirmation.
func askPreview(pv projectPreviewOut, goText string, moved bool, fields []levelField) *projPreview {
	out := &projPreview{Go: goText, Moved: moved}
	lines := pv.Lines
	if len(lines) > 0 {
		out.Title, lines = lines[0], lines[1:]
	}
	if n := len(lines); n > 0 && strings.HasPrefix(lines[n-1], projectsPreviewEnd) {
		out.After, lines = lines[n-1], lines[:n-1]
	}
	for _, l := range lines {
		out.Lines = append(out.Lines, projLine{Text: l, Looser: strings.HasPrefix(l, "Looser:")})
	}
	vs, _ := json.Marshal(pv.Versions)
	out.Fields = append(fields, levelField{Name: "versions", Value: string(vs)})
	return out
}

// projectsRoutes' page route (from levelPagesRoutes).
func (s *Server) projectsPageRoutes(mux *http.ServeMux) {
	mux.Handle("POST /w/{owner}/projects", s.settingsUI(s.orgProjectsPost))
}

// otherRepos heads the repositories in none of a workspace's projects: with
// no project there is nothing they are other than.
func otherRepos(projects int) string {
	if projects == 0 {
		return "Repositories"
	}
	return "Other repositories"
}

// buildProjectsView fills v with the organization's projects and the
// repositories the person can see, for the page (pr holds what a post
// left).
func (s *Server) buildProjectsView(ctx context.Context, r *http.Request, c *levelCall, canEdit bool, owner string, pr *projectsView) *projectsView {
	v := pr
	if v == nil {
		v = &projectsView{}
	}
	v.Post, v.CanEdit = orgPageOf(c.chain.Slug, owner)+"/projects", canEdit
	pdb, ok := projectsStoreOf(c.db)
	if !ok {
		v.Problem = levelsNoDBText
		return v
	}
	fail := func(err error) *projectsView {
		s.Log.Warn("organization page: couldn't read the projects", "owner", owner, "err", err)
		v.Problem = levelReadFailedText
		v.Groups, v.Deleted = nil, nil
		return v
	}
	// Every code account linked to the organization, not only the one the
	// page was opened by: home groups by the projects of each.
	accounts, err := s.orgCodeAccounts(ctx, c, owner)
	if err != nil {
		return fail(err)
	}
	logins := map[string]bool{strings.ToLower(owner): true}
	var projects []store.Project
	seenProject := map[string]bool{}
	for _, a := range accounts {
		if a.Login != "" {
			logins[strings.ToLower(a.Login)] = true
		}
		list, err := pdb.Projects(ctx, a.Host, a.OwnerID)
		if err != nil {
			return fail(err)
		}
		for _, p := range list {
			if !seenProject[strings.ToLower(p.ID)] {
				seenProject[strings.ToLower(p.ID)] = true
				projects = append(projects, p)
			}
		}
	}
	slices.SortStableFunc(projects, func(a, b store.Project) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	// "Move to" lists the projects by name; the groups go problems first.
	byName := slices.Clone(projects)
	visible, names := projectsVisible(ctx, s, r, c, logins)
	options := func(current string) []projOption {
		out := []projOption{{ID: "", Text: projectsBack, On: current == ""}}
		for _, p := range byName {
			out = append(out, projOption{ID: p.ID, Text: p.Name, On: strings.EqualFold(p.ID, current)})
		}
		return out
	}
	reposOf := make(map[string][]store.Repository, len(projects))
	for _, p := range projects {
		repos, err := pdb.ProjectRepos(ctx, p.ID)
		if err != nil {
			return fail(err)
		}
		reposOf[p.ID] = repos
	}
	s.projectsProblemsFirst(projects, reposOf, visible)
	placed := map[string]bool{}
	where := map[string]projPick{}
	shown := 0
	for _, p := range projects {
		g := projGroup{ID: p.ID, Name: p.Name, Editable: canEdit}
		for _, sr := range reposOf[p.ID] {
			key := strings.ToLower(sr.Name)
			placed[key] = true
			name, ok := visible[key]
			if !ok {
				continue
			}
			where[key] = projPick{Name: name, Now: "now in " + p.Name, In: p.ID}
			if shown++; shown > projectsPageRepos {
				v.More = true
				continue
			}
			g.Repos = append(g.Repos, projRepo{Name: name, Options: options(p.ID)})
		}
		slices.SortFunc(g.Repos, func(a, b projRepo) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
		g.Count = plural(len(g.Repos), "repository", "repositories")
		v.Groups = append(v.Groups, g)
	}
	if canEdit {
		ticked := map[string]bool{}
		for _, repo := range v.MakeRepos {
			ticked[strings.ToLower(repo)] = true
		}
		for i, name := range names {
			if i >= projectsPageRepos {
				break
			}
			pk, ok := where[strings.ToLower(name)]
			if !ok {
				pk = projPick{Name: name, Now: "not in a project"}
			}
			pk.Ticked = v.MakeOpen && ticked[strings.ToLower(name)]
			v.Pick = append(v.Pick, pk)
		}
	}
	out := projGroup{Name: otherRepos(len(projects))}
	for _, name := range names {
		if placed[strings.ToLower(name)] {
			continue
		}
		if shown++; shown > projectsPageRepos {
			v.More = true
			continue
		}
		out.Repos = append(out.Repos, projRepo{Name: name, Options: options("")})
	}
	out.Count = plural(len(out.Repos), "repository", "repositories")
	if len(out.Repos) > 0 {
		v.Groups = append(v.Groups, out)
	}
	v.None = len(projects) == 0
	if canEdit {
		if v.Deleted, err = projectsDeleted(ctx, pdb, accounts); err != nil {
			return fail(err)
		}
	}
	return v
}

// projectsVisible is the repositories the person on r can see on the
// projects page of c, whose code accounts' logins (lower case) are logins:
// by lower-case name, and their names in order.
func projectsVisible(ctx context.Context, s *Server, r *http.Request, c *levelCall, logins map[string]bool) (map[string]string, []string) {
	visible := map[string]string{}
	var names []string
	for _, repo := range s.levelRepos(r, s.myRepos(r)) {
		if o, _, _ := strings.Cut(repo, "/"); logins[strings.ToLower(o)] {
			visible[strings.ToLower(repo)] = repo
			names = append(names, repo)
		}
	}
	for _, repo := range reposByRole(ctx, s, r, c, names) {
		visible[strings.ToLower(repo)] = repo
		names = append(names, repo)
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return visible, names
}

// projectsDeleted is the projects deleted from accounts that can still be
// brought back, by name, each once.
func projectsDeleted(ctx context.Context, pdb projectsStore, accounts []workspaces.Account) ([]projDeleted, error) {
	var out []projDeleted
	seen := map[string]bool{}
	for _, a := range accounts {
		deleted, err := pdb.DeletedProjects(ctx, a.Host, a.OwnerID)
		if err != nil {
			return nil, err
		}
		for _, d := range deleted {
			if !seen[strings.ToLower(d.ID)] {
				seen[strings.ToLower(d.ID)] = true
				out = append(out, projDeleted{ID: d.ID, Name: d.Name})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b projDeleted) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

// projectsProblemsFirst orders projects (sorted by name) problems first,
// as home orders its groups: a project is as bad as its worst repository
// the person can see (visible, by lower-case name), tests failing on main
// first, then something needing a person, the most needing first; then
// by name. It reads nothing: each repository's state is the row All
// repositories and the repository menu keep for it (orgLast), and one
// without a kept row counts as no problem.
func (s *Server) projectsProblemsFirst(projects []store.Project, reposOf map[string][]store.Repository, visible map[string]string) {
	type rank struct{ worst, needs int }
	ranks := make(map[string]rank, len(projects))
	now := s.Now()
	for _, p := range projects {
		r := rank{worst: projectNoProblem}
		for _, sr := range reposOf[p.ID] {
			if _, ok := visible[strings.ToLower(sr.Name)]; !ok {
				continue
			}
			k, ok := s.orgLast.get(sr.Name, now)
			if !ok || !k.row.hasData {
				continue
			}
			n := orgNeedsOf(k.row)
			r.needs += n
			switch {
			case k.row.red:
				r.worst = 0
			case n > 0:
				r.worst = min(r.worst, 1)
			}
		}
		ranks[p.ID] = r
	}
	slices.SortStableFunc(projects, func(a, b store.Project) int {
		ra, rb := ranks[a.ID], ranks[b.ID]
		if ra.worst != rb.worst {
			return ra.worst - rb.worst
		}
		return rb.needs - ra.needs
	})
}

// projectNoProblem is projectsProblemsFirst's rank of a project with no
// problem known.
const projectNoProblem = 2

// orgCodeAccounts is the code accounts linked to the organization that c
// is the level of; with no organizations' store, or c's account linked to
// none, just c's own (with the login the page was opened by).
func (s *Server) orgCodeAccounts(ctx context.Context, c *levelCall, owner string) ([]workspaces.Account, error) {
	own := []workspaces.Account{{Host: c.orgHost, OwnerID: c.orgOwnerID, Login: owner}}
	ostore, ok := workspacesStoreOf(c.db)
	if !ok {
		return own, nil
	}
	o, linked, err := ostore.WorkspaceOfAccount(ctx, c.orgHost, c.orgOwnerID)
	if err != nil {
		return nil, err
	}
	if !linked {
		return own, nil
	}
	accounts, err := ostore.WorkspaceAccounts(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return own, nil
	}
	return accounts, nil
}

// orgProjectsPost is a form of the Projects tab.
func (s *Server) orgProjectsPost(w http.ResponseWriter, r *http.Request) {
	owner := r.PathValue("owner")
	r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	seen := s.ownerSeen(r, owner)
	if seen == "" {
		s.notFound(w, r)
		return
	}
	show := func(code int, v projectsView) { s.renderOrgWith(w, r, seen, orgTabProjects, code, nil, "", &v) }
	fail := func(code int, problem string) { show(code, projectsView{Problem: problem}) }
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c, state, missing := s.readOrgCall(ctx, r, seen)
	switch {
	case missing:
		s.notFound(w, r)
		return
	case state != nil:
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing changed: "+state.Text)
		return
	}
	if ed := mayGroup(ctx, s, r, c, r.PostForm["repo"]...); !ed.OK {
		code := http.StatusForbidden
		if ed.Failed {
			code = http.StatusServiceUnavailable
			w.Header().Set("Retry-After", "60")
		}
		fail(code, "Nothing changed. "+ed.Why)
		return
	}
	pdb, ok := projectsStoreOf(c.db)
	if !ok {
		fail(http.StatusServiceUnavailable, levelsNoDBText)
		return
	}
	pp := &projectsPost{s: s, w: w, r: r, ctx: ctx, c: c, pdb: pdb, show: show}
	switch act := r.PostFormValue("act"); act {
	case projActMake:
		pp.make()
	case projActRename:
		pp.rename()
	case projActMovePreview, projActMove:
		pp.move(act == projActMove)
	case projActAddPreview, projActAdd:
		pp.add(act == projActAdd)
	case projActDeletePreview, projActDelete:
		pp.delete(act == projActDelete)
	case projActUndoPreview, projActUndo:
		pp.undo(act == projActUndo)
	default:
		fail(http.StatusUnprocessableEntity, "Nothing changed: that isn't something this page does. Reload the page.")
	}
}

// projectsPost is one post of the Projects tab, after the checks every
// one needs.
type projectsPost struct {
	s    *Server
	w    http.ResponseWriter
	r    *http.Request
	ctx  context.Context
	c    *levelCall
	pdb  projectsStore
	show func(int, projectsView)
}

// problem shows why nothing changed.
func (p *projectsPost) problem(code int, text string) {
	if code == http.StatusServiceUnavailable {
		p.w.Header().Set("Retry-After", "60")
	}
	p.show(code, projectsView{Problem: text})
}

// levelProblem shows why a plan couldn't be made.
func (p *projectsPost) levelProblem(lp *levelProblem) {
	p.problem(lp.code, "Nothing changed. "+lp.detail)
}

// storeErr shows why the store refused a change.
func (p *projectsPost) storeErr(what string, err error) {
	code, text, _ := p.s.projectErrOf(what, err)
	p.problem(code, "Nothing changed. "+text)
}

// versions are the versions the person's preview used.
func (p *projectsPost) versions() ([]moveVersion, bool) {
	var vs []moveVersion
	raw := p.r.PostFormValue("versions")
	if raw == "" || json.Unmarshal([]byte(raw), &vs) != nil || vs == nil {
		return nil, false
	}
	return vs, true
}

// inOrg reports whether an account of host and ownerID is this
// workspace's; one that can't be read isn't.
func (p *projectsPost) inOrg(host, ownerID string) bool {
	in, err := workspaceHolds(p.ctx, p.c.db, p.c.orgHost, p.c.orgOwnerID)
	return err == nil && in(host, ownerID)
}

// ask shows plan's preview with the button that makes it.
func (p *projectsPost) ask(plan movePlan, goText string, moved bool, fields ...levelField) {
	code := http.StatusOK
	if moved {
		code = http.StatusConflict
	}
	p.show(code, projectsView{Preview: askPreview(plan.preview, goText, moved, fields)})
}

// repos are the repositories ticked in the form.
func (p *projectsPost) repos() []string {
	var out []string
	for _, r := range p.r.PostForm["repo"] {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// moveFields are the hidden fields that confirm a move of repos.
func moveFields(act string, repos []string, more ...levelField) []levelField {
	out := append([]levelField{{"act", act}}, more...)
	for _, r := range repos {
		out = append(out, levelField{"repo", r})
	}
	return out
}

// moves shows the preview of putting repos into a project (a new one named
// name when to is empty), or, once confirmed with that preview's versions,
// makes it. org is the organization's call. made is the sentence's start.
func (p *projectsPost) moves(confirmed bool, act, goText string, repos []string, to, name string, failed projectsView) {
	plan, lp := p.s.planMoves(p.ctx, p.r, p.c.db, repos, to, name, p.c)
	if lp != nil {
		failed.Problem = "Nothing changed. " + lp.detail
		p.show(lp.code, failed)
		return
	}
	fields := moveFields(act, repos)
	if to != "" {
		fields = append(fields, levelField{"project", to})
	} else {
		fields = append(fields, levelField{"name", name})
	}
	sent, ok := p.versions()
	if !confirmed || !ok {
		p.ask(plan, goText, false, fields...)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		p.ask(plan, goText, true, fields...)
		return
	}
	got, err := p.s.commitMoves(p.ctx, p.r, p.pdb, plan)
	if err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			again, lp := p.s.planMoves(p.ctx, p.r, p.c.db, repos, to, name, p.c)
			if lp != nil {
				p.levelProblem(lp)
				return
			}
			p.ask(again, goText, true, fields...)
			return
		}
		code, text, _ := p.s.projectErrOf("move", err)
		failed.Problem = "Nothing changed. " + text
		p.show(code, failed)
		return
	}
	p.s.LevelsChanged()
	label := got.Name
	if label == "" {
		label = p.projectName(to)
	}
	p.show(http.StatusOK, projectsView{Msg: movedWords(plan, label)})
}

// make makes a project: with no repository ticked, at once; with some, after
// one preview of them all.
func (p *projectsPost) make() {
	name := strings.TrimSpace(p.r.PostFormValue("name"))
	repos := p.repos()
	failed := projectsView{MakeOpen: true, MakeName: name, MakeRepos: repos}
	if name == "" {
		failed.Problem = projectsNotNamed
		p.show(http.StatusUnprocessableEntity, failed)
		return
	}
	if len(repos) > 0 {
		p.moves(true, projActMake, "Make it", repos, "", name, failed)
		return
	}
	made, err := p.pdb.MakeProject(p.ctx, p.c.orgHost, p.c.orgOwnerID, p.c.ref.Name, name, p.s.whoOn(p.r))
	if err != nil {
		code, text, _ := p.s.projectErrOf("make", err)
		failed.Problem = "Nothing changed. " + text
		p.show(code, failed)
		return
	}
	p.s.LevelsChanged()
	p.show(http.StatusOK, projectsView{Msg: "Made project " + made.Name + ". Move repositories into it next."})
}

// add puts the ticked repositories into a project ("Add repositories"),
// after one preview.
func (p *projectsPost) add(confirmed bool) {
	pc, ok := p.project(p.r.PostFormValue("project"))
	if !ok {
		return
	}
	repos := p.repos()
	if len(repos) == 0 {
		p.problem(http.StatusUnprocessableEntity, projectsNoneTicked)
		return
	}
	p.moves(confirmed, projActAdd, "Move here", repos, pc.ref.ID, "", projectsView{})
}

// project reads the project the form names, one of this organization.
func (p *projectsPost) project(id string) (*levelCall, bool) {
	pc := &levelCall{db: p.c.db}
	if err := p.s.readProjectLevel(p.ctx, p.r, pc, id); err != nil {
		p.levelProblem(problemOf(p.s, err))
		return nil, false
	}
	if !p.inOrg(pc.orgHost, pc.orgOwnerID) {
		p.problem(http.StatusNotFound, projectsNotHere)
		return nil, false
	}
	return pc, true
}

func (p *projectsPost) rename() {
	pc, ok := p.project(p.r.PostFormValue("project"))
	if !ok {
		return
	}
	name := strings.TrimSpace(p.r.PostFormValue("name"))
	if err := p.pdb.RenameProject(p.ctx, pc.ref.ID, name, p.s.whoOn(p.r)); err != nil {
		p.storeErr("rename", err)
		return
	}
	p.s.LevelsChanged()
	p.show(http.StatusOK, projectsView{Msg: "Renamed project " + pc.ref.Name + " to " + name + "."})
}

func (p *projectsPost) move(confirmed bool) {
	repo, to := strings.TrimSpace(p.r.PostFormValue("repo")), strings.TrimSpace(p.r.PostFormValue("to"))
	if _, set := p.r.PostForm["to"]; !set {
		p.problem(http.StatusUnprocessableEntity, projectsNoPick)
		return
	}
	plan, lp := p.s.planMove(p.ctx, p.r, p.c.db, repo, to, nil, false)
	if lp != nil {
		p.levelProblem(lp)
		return
	}
	if !p.inOrg(plan.repo.Host, plan.repo.OwnerID) {
		p.problem(http.StatusNotFound, projectsNotInOrg)
		return
	}
	fields := []levelField{{"act", projActMove}, {"repo", repo}, {"to", to}}
	sent, ok := p.versions()
	if !confirmed || !ok {
		p.ask(plan, "Move it", false, fields...)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		p.ask(plan, "Move it", true, fields...)
		return
	}
	if err := p.s.commitMove(p.ctx, p.r, p.pdb, plan); err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			again, lp := p.s.planMove(p.ctx, p.r, p.c.db, repo, to, nil, false)
			if lp != nil {
				p.levelProblem(lp)
				return
			}
			p.ask(again, "Move it", true, fields...)
			return
		}
		p.storeErr("move", err)
		return
	}
	p.s.LevelsChanged()
	msg := "Moved " + plan.repo.Name + " to project " + p.projectName(to) + "."
	if to == "" {
		msg = "Took " + plan.repo.Name + ` out of its project: it is now in "Not in a project".`
	}
	p.show(http.StatusOK, projectsView{Msg: msg})
}

// projectName is the name of project id, for a sentence.
func (p *projectsPost) projectName(id string) string {
	pc := &levelCall{db: p.c.db}
	if err := p.s.readProjectLevel(p.ctx, p.r, pc, id); err != nil {
		return "the project"
	}
	return pc.ref.Name
}

func (p *projectsPost) delete(confirmed bool) {
	id := p.r.PostFormValue("project")
	pc, ok := p.project(id)
	if !ok {
		return
	}
	plan, lp := p.s.planDelete(p.ctx, p.r, pc)
	if lp != nil {
		p.levelProblem(lp)
		return
	}
	fields := []levelField{{"act", projActDelete}, {"project", pc.ref.ID}}
	sent, ok := p.versions()
	if !confirmed || !ok {
		p.ask(plan, "Delete it", false, fields...)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		p.ask(plan, "Delete it", true, fields...)
		return
	}
	if err := p.s.commitDelete(p.ctx, p.r, p.pdb, pc.ref.ID, plan); err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			if again, lp := p.s.planDelete(p.ctx, p.r, pc); lp == nil {
				p.ask(again, "Delete it", true, fields...)
				return
			}
			p.problem(http.StatusConflict, levelPreviewMovedText)
			return
		}
		p.storeErr("delete", err)
		return
	}
	p.s.LevelsChanged()
	p.show(http.StatusOK, projectsView{Msg: "Deleted project " + pc.ref.Name + ". It is kept 30 days, so you can undo the delete."})
}

func (p *projectsPost) undo(confirmed bool) {
	id := p.r.PostFormValue("project")
	uc, lp := p.s.readDeleted(p.ctx, p.r, p.c.db, id)
	if lp != nil {
		p.levelProblem(lp)
		return
	}
	if !p.inOrg(uc.d.Host, uc.d.OwnerID) {
		p.problem(http.StatusNotFound, projectsNotHere)
		return
	}
	plan, lp := p.s.planUndo(p.ctx, p.c.db, uc)
	if lp != nil {
		p.levelProblem(lp)
		return
	}
	fields := []levelField{{"act", projActUndo}, {"project", uc.d.ID}}
	sent, ok := p.versions()
	if !confirmed || !ok {
		p.ask(plan, "Undo the delete", false, fields...)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		p.ask(plan, "Undo the delete", true, fields...)
		return
	}
	got, err := p.s.commitUndo(p.ctx, p.r, p.pdb, uc, plan)
	if err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			if again, lp := p.s.readDeleted(p.ctx, p.r, p.c.db, id); lp == nil {
				if np, lp := p.s.planUndo(p.ctx, p.c.db, again); lp == nil {
					p.ask(np, "Undo the delete", true, fields...)
					return
				}
			}
			p.problem(http.StatusConflict, levelPreviewMovedText)
			return
		}
		p.storeErr("undo", err)
		return
	}
	p.s.LevelsChanged()
	p.show(http.StatusOK, projectsView{Msg: "Brought back project " + got.Name + "."})
}
