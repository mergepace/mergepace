package web

// Moving and removing repositories between projects (#218): the plans, the checks and the commits.

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// movePlan is a move or a delete worked out: its preview, and what the
// store needs to make it.
type movePlan struct {
	preview projectPreviewOut
	// A move: the repository, where it is now and where it goes ("" is
	// "Not in a project").
	repo     store.Repository
	from, to string
	// Several repositories into one project (planMoves): each with where
	// it is now, and, for a new project, its name and organization.
	many                         []store.MovedRepo
	newName                      string
	orgHost, orgOwnerID, orgName string
	// A delete: the repositories the preview read.
	repos []string
	// The settings versions the preview read, as the store compares them
	// under its row locks.
	versions []store.LevelVersions
}

// storedVersions are the levels' settings versions for the store to compare
// (store.LevelVersions), one per level.
func storedVersions(ls ...*store.StoredLevel) []store.LevelVersions {
	var out []store.LevelVersions
	seen := map[string]bool{}
	for _, l := range ls {
		if l == nil {
			continue
		}
		ref := l.Level.Ref
		k := string(ref.Kind) + "|" + strings.ToLower(ref.ID)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, store.LevelVersions{Level: ref, Versions: maps.Clone(l.Versions)})
	}
	return out
}

// versionsOf adds each level's presence and its settings' versions.
func versionsOf(out []moveVersion, seen map[string]bool, ls ...*store.StoredLevel) []moveVersion {
	for _, l := range ls {
		if l == nil {
			continue
		}
		ref := l.Level.Ref
		k := string(ref.Kind) + "|" + strings.ToLower(ref.ID)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, moveVersion{Level: string(ref.Kind), ID: ref.ID})
		for _, set := range slices.Sorted(maps.Keys(l.Versions)) {
			out = append(out, moveVersion{Level: string(ref.Kind), ID: ref.ID, Setting: string(set), Version: l.Versions[set]})
		}
	}
	return out
}

// sameMoveVersions reports whether a move or a delete was sent with
// exactly the versions its preview reads now.
func sameMoveVersions(sent, now []moveVersion) bool {
	if len(sent) != len(now) {
		return false
	}
	key := func(v moveVersion) moveVersion {
		v.ID = strings.ToLower(v.ID)
		return v
	}
	want := make(map[moveVersion]int, len(now))
	for _, v := range now {
		want[key(v)]++
	}
	for _, v := range sent {
		k := key(v)
		if want[k] == 0 {
			return false
		}
		want[k]--
	}
	return true
}

// planMove works out moving repo to the project to ("" is "Not in a
// project"), checking that the person on r may: the repository must be
// one they can open, the project one of its workspace, and they a
// member of it (mayGroup; unless checked: the caller already asked, for the same
// project). from, when not nil, is the project the call names as where the
// repository is (taking it out of that project).
func (s *Server) planMove(ctx context.Context, r *http.Request, db LevelsStore, repo, to string, from *string, checked bool) (movePlan, *levelProblem) {
	var plan movePlan
	if strings.TrimSpace(repo) == "" {
		return plan, &levelProblem{code: http.StatusBadRequest, detail: projectRepoQueryText}
	}
	rc := &levelCall{db: db}
	if err := s.readRepoLevel(ctx, r, rc, repo); err != nil {
		return plan, problemOf(s, err)
	}
	before := rc.chain
	cur := ""
	if before.Project != nil {
		cur = before.Project.ID
	}
	if from != nil && !strings.EqualFold(cur, *from) {
		name := "that project"
		if pc := (&levelCall{db: db}); s.readProjectLevel(ctx, r, pc, *from) == nil {
			name = "project " + pc.ref.Name
		}
		return plan, &levelProblem{code: http.StatusConflict, detail: repo + " isn't in " + name + ", so there's nothing to take out. Reload the Projects tab."}
	}
	if strings.EqualFold(cur, to) {
		where := `"Not in a project"`
		if before.Project != nil {
			where = "project " + before.Project.Name
		}
		return plan, &levelProblem{code: http.StatusConflict, detail: repo + " is already in " + where + ", so nothing moves."}
	}
	// Who may: the members of the repository's workspace, asked through
	// a project of it (the one it goes to, else the one it leaves).
	authID := to
	if authID == "" {
		authID = cur
	}
	pc := &levelCall{db: db}
	if err := s.readProjectLevel(ctx, r, pc, authID); err != nil {
		return plan, problemOf(s, err)
	}
	// Any repository of the project's workspace, whichever account it is in.
	if in, err := workspaceHolds(ctx, db, pc.orgHost, pc.orgOwnerID); err != nil {
		return plan, problemOf(s, err)
	} else if !in(rc.sr.Host, rc.sr.OwnerID) {
		return plan, &levelProblem{code: http.StatusConflict,
			detail: repo + " isn't in project " + pc.ref.Name + "'s workspace. A project holds its own workspace's repositories only."}
	}
	if to != "" {
		if p := s.notHeld(ctx, db, pc, rc.sr); p != nil {
			return plan, p
		}
	}
	if !checked {
		if ed := mayGroup(ctx, s, r, pc, rc.repo); !ed.OK {
			p := &levelProblem{code: http.StatusForbidden, detail: ed.Why}
			if ed.Failed {
				p.code = http.StatusServiceUnavailable
			}
			if ed.URL != "" {
				p.ext = map[string]any{"url": ed.URL}
			}
			return plan, p
		}
	}
	// A project holds no settings: the repository's chain stays as it is.
	toName := ""
	if to != "" && pc.chain.Project != nil {
		toName = pc.chain.Project.Name
	}
	server, _ := s.serverLevel()
	pv, err := levels.MovePreview(levels.Move{Repo: rc.sr.Name, Before: before.Chain(), After: before.Chain(),
		FromProject: projectNameOf(before.Project), ToProject: toName}, server)
	if err != nil {
		return plan, &levelProblem{code: http.StatusServiceUnavailable,
			detail: "Mergepace can't tell what this move changes just now (" + err.Error() + "), so nothing was changed."}
	}
	seen := map[string]bool{}
	vs := versionsOf(nil, seen, before.Org, before.Repo)
	plan.preview = projectPreviewOut{Lines: pv.Lines, Looser: pv.Looser, Versions: vs}
	plan.repo, plan.from, plan.to = rc.sr, cur, to
	plan.versions = storedVersions(before.Org, before.Repo)
	return plan, nil
}

// workspaceHolds says which code accounts are in the same workspace as the
// account (host, ownerID), by host and owner ID: itself, and every other one
// connected to it.
func workspaceHolds(ctx context.Context, db LevelsStore, host, ownerID string) (func(host, ownerID string) bool, error) {
	in := map[workspaces.Account]bool{{Host: host, OwnerID: ownerID}: true}
	if ostore, ok := workspacesStoreOf(db); ok {
		svc := workspaces.Service{Store: ostore}
		o, linked, err := svc.ForRepo(ctx, host, ownerID)
		if err != nil {
			return nil, err
		}
		if linked {
			accounts, err := svc.Accounts(ctx, o.ID)
			if err != nil {
				return nil, err
			}
			for _, a := range accounts {
				in[accountKey(a)] = true
			}
		}
	}
	return func(host, ownerID string) bool { return in[workspaces.Account{Host: host, OwnerID: ownerID}] }, nil
}

// groupNeedsMemberText refuses grouping repositories to someone who isn't a
// member of the workspace.
const groupNeedsMemberText = "Only members of this workspace can group its repositories. Ask one of its admins for the Member role."

// mayGroup says whether the person on r may group the repositories of c's
// workspace (make, rename and delete projects, and choose what is in them):
// its members (access.GroupRepos), read fresh. That is whoever may change its
// settings, someone given Member or more in Mergepace, or someone who can
// write to one of its repositories: the one c was read through, or one of
// repos, which the change moves. A project holds no settings and no roles,
// so nothing gets looser by it. A read that fails is a refusal.
func mayGroup(ctx context.Context, s *Server, r *http.Request, c *levelCall, repos ...string) levelEdit {
	return groupEdit(ctx, s, r, c, s.mayEditLevel(ctx, r, c.target), true, repos)
}

// groupEdit is mayGroup with ed, the answer on the workspace's settings, read
// already. fresh asks the code host again; a page (not fresh) uses the
// answers kept before it asks for a given role.
func groupEdit(ctx context.Context, s *Server, r *http.Request, c *levelCall, ed levelEdit, fresh bool, repos []string) levelEdit {
	if ed.OK || s.Auth == nil || agentCall(r) {
		return ed
	}
	u := s.orgRoleUser(r, fresh)
	if u == nil {
		return ed
	}
	failed := ed.Failed
	given := func() bool {
		level, known := grantLevel(c)
		if !known {
			return false
		}
		yes, err := s.grantCan(ctx, r, level, access.GroupRepos, c.target.Repo)
		failed = failed || err != nil
		return yes
	}
	writes := func() bool {
		yes, err := writesOne(ctx, s, u, fresh, append([]string{c.target.Repo}, repos...))
		failed = failed || err != nil
		return yes
	}
	ways := []func() bool{writes, given}
	if fresh {
		ways = []func() bool{given, writes}
	}
	for _, may := range ways {
		if may() {
			return levelEdit{OK: true}
		}
	}
	if failed {
		return levelEdit{Why: accessCheckFailed, Failed: true}
	}
	return levelEdit{Why: groupNeedsMemberText}
}

// writesOne says whether u can write to one of the first groupReposAsked of
// repos on its code host.
func writesOne(ctx context.Context, s *Server, u *auth.User, fresh bool, repos []string) (bool, error) {
	check := s.accessCheck().Shown
	if fresh {
		check = s.accessCheck().Can
	}
	asked := map[string]bool{}
	var failed error
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if !validRepo(repo) || asked[key] {
			continue
		}
		if len(asked) == groupReposAsked {
			break
		}
		asked[key] = true
		ok, why := check(ctx, access.Who{Login: u.Login, AccountID: u.ID, Via: access.ViaWeb}, access.GroupRepos, access.Repo(repo))
		if ok {
			return true, nil
		}
		if why.Reason == access.NotAnswered {
			failed = cmp.Or(why.Err, errors.New("the code host didn't answer"))
		}
	}
	return false, failed
}

// groupReposAsked is the most repositories writesOne asks the code host about.
const groupReposAsked = 3

// mayGroupCall is mayGroup for the projects API: it answers the call itself
// (false) with the refusal.
func mayGroupCall(ctx context.Context, s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, repos ...string) bool {
	ed := mayGroup(ctx, s, r, c, repos...)
	if !ed.OK {
		writeEditRefused(w, ed)
	}
	return ed.OK
}

// projectNameOf is p's name, "" for none ("Not in a project").
func projectNameOf(p *store.Project) string {
	if p == nil {
		return ""
	}
	return p.Name
}

// notHeld refuses repo joining a project of the organization at level c
// (an organization's or a project's level call) unless its code account
// is linked to the same organization as c's code account
// (docs/design/orgs, "The model": a project holds only repositories of
// its organization's linked code accounts; an unlinked one gets none).
// The store refuses it again when the move is made; without the
// organizations' store this check is left to it.
func (s *Server) notHeld(ctx context.Context, db LevelsStore, c *levelCall, repo store.Repository) *levelProblem {
	ostore, ok := workspacesStoreOf(db)
	if !ok {
		return nil
	}
	svc := workspaces.Service{Store: ostore}
	o, linked, err := svc.ForRepo(ctx, c.orgHost, c.orgOwnerID)
	if err != nil {
		return problemOf(s, err)
	}
	if !linked {
		return &levelProblem{code: http.StatusConflict, detail: repo.Name + ": " + workspaces.ErrNotInWorkspace.Error()}
	}
	err = svc.Holds(ctx, o.ID, workspaces.Account{Host: repo.Host, OwnerID: repo.OwnerID})
	if errors.Is(err, workspaces.ErrNotInWorkspace) {
		return &levelProblem{code: http.StatusConflict, detail: repo.Name + ": " + err.Error()}
	}
	if err != nil {
		return problemOf(s, err)
	}
	return nil
}

// problemOf is err as a levelProblem: one already, or a read that failed.
func problemOf(s *Server, err error) *levelProblem {
	var p *levelProblem
	if errors.As(err, &p) {
		return p
	}
	s.Log.Warn("projects API: couldn't read the levels", "err", err)
	return &levelProblem{code: http.StatusServiceUnavailable, detail: levelReadFailedText}
}

// planMoves works out putting several repositories into the project to, or,
// when to is "", into a new project named newName. Every repository must be
// one the person can open, in the project's organization (org's, when the
// caller already asked who may change it: org is then that organization's
// call, and is where a new project is made; else it is read from the first
// repository, and the person must be an admin of it).
func (s *Server) planMoves(ctx context.Context, r *http.Request, db LevelsStore, repos []string, to, newName string, org *levelCall) (movePlan, *levelProblem) {
	var plan movePlan
	var names []string
	seen := map[string]bool{}
	for _, repo := range repos {
		if repo = strings.TrimSpace(repo); repo != "" && !seen[strings.ToLower(repo)] {
			seen[strings.ToLower(repo)] = true
			names = append(names, repo)
		}
	}
	newName = strings.TrimSpace(newName)
	switch {
	case len(names) == 0:
		return plan, &levelProblem{code: http.StatusBadRequest, detail: projectReposText}
	case len(names) > projectPreviewRepos:
		return plan, &levelProblem{code: http.StatusUnprocessableEntity,
			detail: "Pick at most " + strconv.Itoa(projectPreviewRepos) + " repositories at a time. Move the rest in another step."}
	case to == "" && newName == "":
		return plan, &levelProblem{code: http.StatusBadRequest, detail: projectNoTargetText}
	}
	type one struct {
		rc  *levelCall
		cur string
	}
	var list []one
	for _, repo := range names {
		rc := &levelCall{db: db}
		if err := s.readRepoLevel(ctx, r, rc, repo); err != nil {
			return plan, problemOf(s, err)
		}
		cur := ""
		if rc.chain.Project != nil {
			cur = rc.chain.Project.ID
		}
		if to != "" && strings.EqualFold(cur, to) {
			return plan, &levelProblem{code: http.StatusConflict, detail: repo + " is already in project " + rc.chain.Project.Name + ", so it doesn't move. Leave it out."}
		}
		list = append(list, one{rc, cur})
	}
	// The organization they go to, and who may change it.
	checked := org != nil
	target := org
	if to != "" {
		pc := &levelCall{db: db}
		if err := s.readProjectLevel(ctx, r, pc, to); err != nil {
			return plan, problemOf(s, err)
		}
		if org != nil {
			in, err := workspaceHolds(ctx, db, org.orgHost, org.orgOwnerID)
			if err != nil {
				return plan, problemOf(s, err)
			}
			if !in(pc.orgHost, pc.orgOwnerID) {
				return plan, notFoundProblem(projectsNotHere)
			}
		}
		target = pc
	} else if target == nil {
		target = &levelCall{db: db}
		owner, _, _ := strings.Cut(names[0], "/")
		if err := s.readOrgLevel(ctx, r, target, owner); err != nil {
			return plan, problemOf(s, err)
		}
	}
	in, err := workspaceHolds(ctx, db, target.orgHost, target.orgOwnerID)
	if err != nil {
		return plan, problemOf(s, err)
	}
	for _, o := range list {
		if !in(o.rc.sr.Host, o.rc.sr.OwnerID) {
			return plan, &levelProblem{code: http.StatusConflict,
				detail: o.rc.repo + " isn't in this workspace. A project holds its own workspace's repositories only."}
		}
		if p := s.notHeld(ctx, db, target, o.rc.sr); p != nil {
			return plan, p
		}
	}
	if !checked {
		if ed := mayGroup(ctx, s, r, target, names[0]); !ed.OK {
			p := &levelProblem{code: http.StatusForbidden, detail: ed.Why}
			if ed.Failed {
				p.code = http.StatusServiceUnavailable
			}
			if ed.URL != "" {
				p.ext = map[string]any{"url": ed.URL}
			}
			return plan, p
		}
	}
	label := newName
	if to != "" {
		label = target.ref.Name
	} else {
		if pdb, ok := projectsStoreOf(db); ok {
			existing, err := pdb.Projects(ctx, target.orgHost, target.orgOwnerID)
			if err != nil {
				return plan, problemOf(s, err)
			}
			for _, p := range existing {
				if strings.EqualFold(p.Name, newName) {
					return plan, &levelProblem{code: http.StatusConflict, detail: (&store.ProjectNameTakenError{Name: newName}).Error()}
				}
			}
		}
	}
	server, _ := s.serverLevel()
	seenV := map[string]bool{}
	var vs []moveVersion
	var stored []*store.StoredLevel
	var moves []levels.Move
	for _, o := range list {
		// A project holds no settings: each chain stays as it is.
		before := o.rc.chain
		moves = append(moves, levels.Move{Repo: o.rc.sr.Name, Before: before.Chain(), After: before.Chain(),
			FromProject: projectNameOf(before.Project), ToProject: label})
		vs = versionsOf(vs, seenV, before.Org, before.Repo)
		stored = append(stored, before.Org, before.Repo)
		plan.many = append(plan.many, store.MovedRepo{Repo: o.rc.sr, From: o.cur})
	}
	pv, err := levels.MovesPreview(label, to == "", moves, server)
	if err != nil {
		return plan, &levelProblem{code: http.StatusServiceUnavailable,
			detail: "Mergepace can't tell what this move changes just now (" + err.Error() + "), so nothing was changed."}
	}
	plan.preview = projectPreviewOut{Lines: pv.Lines, Looser: pv.Looser, Versions: vs}
	plan.versions = storedVersions(stored...)
	plan.to, plan.newName = to, newName
	if to != "" {
		plan.newName = ""
	}
	plan.orgHost, plan.orgOwnerID, plan.orgName = target.orgHost, target.orgOwnerID, target.chain.Org.Level.Ref.Name
	return plan, nil
}

// planDelete works out deleting the call's project: every repository in
// it moves to "Not in a project". Those the person on r can't open are
// counted, never named.
func (s *Server) planDelete(ctx context.Context, r *http.Request, c *levelCall) (movePlan, *levelProblem) {
	var plan movePlan
	pdb, ok := projectsStoreOf(c.db)
	if !ok {
		return plan, &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoDBText}
	}
	repos, err := pdb.ProjectRepos(ctx, c.ref.ID)
	if errors.Is(err, store.ErrProjectNotFound) {
		return plan, notFoundProblem(err.Error())
	}
	if err != nil {
		return plan, problemOf(s, err)
	}
	server, _ := s.serverLevel()
	seen := map[string]bool{}
	vs := versionsOf(nil, seen, c.chain.Org)
	plan.versions = storedVersions(c.chain.Org)
	names := make([]string, len(repos))
	for i, sr := range repos {
		names[i] = sr.Name
	}
	opens := map[string]bool{}
	for _, name := range s.levelRepos(r, names) {
		opens[strings.ToLower(name)] = true
	}
	var moves []levels.Move
	for _, sr := range repos {
		plan.repos = append(plan.repos, store.RepoKey(sr.Host, sr.RepoID))
		if len(moves) >= projectPreviewRepos || !opens[strings.ToLower(sr.Name)] {
			// Not read one by one, but their presence still counts.
			vs = append(vs, moveVersion{Level: string(levels.Repo), ID: store.RepoKey(sr.Host, sr.RepoID)})
			continue
		}
		before, err := c.db.ReadChain(ctx, sr)
		if err != nil {
			return plan, problemOf(s, err)
		}
		if before.Project == nil || !strings.EqualFold(before.Project.ID, c.ref.ID) {
			// It left the project since the list was read: the delete's
			// own check refuses a stale list; read the preview again.
			return plan, &levelProblem{code: http.StatusConflict, detail: levelPreviewMovedText}
		}
		moves = append(moves, levels.Move{Repo: sr.Name, Before: before.Chain(), After: before.Chain(), FromProject: c.ref.Name})
		vs = versionsOf(vs, seen, before.Repo)
		plan.versions = append(plan.versions, storedVersions(before.Repo)...)
	}
	pv, err := levels.DeletePreview(c.ref.Name, moves, server)
	if err != nil {
		return plan, &levelProblem{code: http.StatusServiceUnavailable,
			detail: "Mergepace can't tell what deleting this project changes just now (" + err.Error() + "), so nothing was changed."}
	}
	if more := len(repos) - len(moves); more > 0 {
		// DeletePreview counted only the repositories it was given.
		pv.Lines[0] = "Deleting project " + c.ref.Name + " moves its " + plural(len(repos), "repository", "repositories") + ` to "Not in a project".`
		// Before "Nothing changes until you delete it.".
		n := len(pv.Lines) - 1
		pv.Lines = append(pv.Lines[:n:n], "And "+plural(more, "more repository", "more repositories")+", not listed here.", pv.Lines[n])
	}
	plan.preview = projectPreviewOut{Lines: pv.Lines, Looser: pv.Looser, Versions: vs}
	return plan, nil
}

// apiProjectPreview is POST /api/v1/projects/preview with {"repo", "to"}
// or {"delete"}: the preview's lines and the versions they used, changing
// nothing. Only for people who may make the change.
func (s *Server) apiProjectPreview(w http.ResponseWriter, r *http.Request, _ *levelCall) {
	body, ok := readProjectBody(w, r, projectPreviewBodyText)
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
	var plan movePlan
	var p *levelProblem
	switch {
	case body.Delete != "" && body.Repo == "" && body.To == nil:
		c := &levelCall{db: db}
		if err := s.readProjectLevel(ctx, r, c, body.Delete); err != nil {
			p = problemOf(s, err)
			break
		}
		if !mayGroupCall(ctx, s, w, r, c) {
			return
		}
		plan, p = s.planDelete(ctx, r, c)
	case body.Delete == "" && body.Repo != "" && body.To != nil && len(body.Repos) == 0:
		plan, p = s.planMove(ctx, r, db, body.Repo, strings.TrimSpace(*body.To), nil, false)
	case body.Delete == "" && body.Repo == "" && len(body.Repos) > 0 && (body.To != nil) != (body.Name != nil):
		to, name := "", ""
		if body.To != nil {
			to = strings.TrimSpace(*body.To)
		} else {
			name = *body.Name
		}
		plan, p = s.planMoves(ctx, r, db, body.Repos, to, name, nil)
	default:
		p = &levelProblem{code: http.StatusBadRequest, detail: projectPreviewBodyText}
	}
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	writeJSON(w, http.StatusOK, plan.preview)
}

// writeLevelProblem answers p.
func writeLevelProblem(w http.ResponseWriter, p *levelProblem) {
	if p.code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	writeProblem(w, p.code, p.detail, p.ext)
}

// readVersions reads a move's or a delete's versions from its body.
func readVersions(w http.ResponseWriter, r *http.Request) ([]moveVersion, bool) {
	body, ok := readProjectBody(w, r, projectVersionsText)
	if ok && body.Versions == nil {
		writeProblem(w, http.StatusBadRequest, projectVersionsText, nil)
		return nil, false
	}
	return body.Versions, ok
}

// apiMoveProjectRepo is PUT /api/v1/projects/{id}/repos?repo=… with
// {"versions": […]}: the repository moves into the project, from wherever
// it is.
func (s *Server) apiMoveProjectRepo(w http.ResponseWriter, r *http.Request, c *levelCall) {
	s.moveProjectRepo(w, r, c, c.ref.ID, nil)
}

// apiRemoveProjectRepo is DELETE /api/v1/projects/{id}/repos?repo=… with
// {"versions": […]}: the repository leaves the project.
func (s *Server) apiRemoveProjectRepo(w http.ResponseWriter, r *http.Request, c *levelCall) {
	id := c.ref.ID
	s.moveProjectRepo(w, r, c, "", &id)
}

// moveProjectRepo moves the call's repository (?repo=), or the "repos" of
// its body, to to after its preview.
func (s *Server) moveProjectRepo(w http.ResponseWriter, r *http.Request, c *levelCall, to string, from *string) {
	repo := strings.TrimSpace(projectQuery(r).Get("repo"))
	body, ok := readProjectBody(w, r, projectVersionsText)
	if !ok {
		return
	}
	many := len(body.Repos) > 0
	switch {
	case repo == "" && !many, repo != "" && many, many && to == "":
		writeProblem(w, http.StatusBadRequest, projectRepoQueryText+` Or send {"repos": [...], "versions": [...]} to move several into the project.`, nil)
		return
	case body.Versions == nil:
		writeProblem(w, http.StatusBadRequest, projectVersionsText, nil)
		return
	}
	sent := body.Versions
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	if !mayGroupCall(ctx, s, w, r, c, append(slices.Clone(body.Repos), repo)...) {
		return
	}
	pdb, ok := s.projectsDB(w, c.db)
	if !ok {
		return
	}
	if many {
		s.moveProjectRepos(ctx, w, r, c, pdb, body.Repos, sent)
		return
	}
	plan, p := s.planMove(ctx, r, c.db, repo, to, from, true)
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		writeProblem(w, http.StatusConflict, levelPreviewMovedText, map[string]any{"preview": plan.preview})
		return
	}
	if err := s.commitMove(ctx, r, pdb, plan); err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			s.previewMoved(w, func() (movePlan, *levelProblem) { return s.planMove(ctx, r, c.db, repo, to, from, true) })
			return
		}
		s.projectSaveErr(w, "move", err)
		return
	}
	s.LevelsChanged()
	msg := "Moved " + plan.repo.Name + " to project " + c.ref.Name + "."
	if to == "" {
		msg = "Took " + plan.repo.Name + ` out of project ` + c.ref.Name + `: it is now in "Not in a project".`
	}
	writeJSON(w, http.StatusOK, projectDoneOut{Message: msg, Lines: plan.preview.Lines, Looser: plan.preview.Looser})
}

// moveProjectRepos is moveProjectRepo for several repositories.
func (s *Server) moveProjectRepos(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, pdb projectsStore, repos []string, sent []moveVersion) {
	plan, p := s.planMoves(ctx, r, c.db, repos, c.ref.ID, "", nil)
	if p != nil {
		writeLevelProblem(w, p)
		return
	}
	if !sameMoveVersions(sent, plan.preview.Versions) {
		writeProblem(w, http.StatusConflict, levelPreviewMovedText, map[string]any{"preview": plan.preview})
		return
	}
	if _, err := s.commitMoves(ctx, r, pdb, plan); err != nil {
		if errors.Is(err, store.ErrProjectsChanged) {
			s.previewMoved(w, func() (movePlan, *levelProblem) { return s.planMoves(ctx, r, c.db, repos, c.ref.ID, "", nil) })
			return
		}
		s.projectSaveErr(w, "move", err)
		return
	}
	s.LevelsChanged()
	writeJSON(w, http.StatusOK, projectDoneOut{Message: movedWords(plan, c.ref.Name), Lines: plan.preview.Lines, Looser: plan.preview.Looser})
}

// commitMove makes the move plan worked out (after its preview was
// confirmed): the store checks the versions again under its row locks.
func (s *Server) commitMove(ctx context.Context, r *http.Request, pdb projectsStore, plan movePlan) error {
	m := store.RepoMove{Repo: plan.repo, From: plan.from, To: plan.to, Who: s.whoOn(r), Summary: auditLines(plan.preview.Lines), Versions: plan.versions}
	return pdb.MoveProjectRepo(ctx, m)
}

// commitMoves makes the plan (a planMoves) worked out after its preview was
// confirmed: the repositories move into the project, or into a new one made
// in the same transaction. It returns the project they are in now.
func (s *Server) commitMoves(ctx context.Context, r *http.Request, pdb projectsStore, plan movePlan) (store.Project, error) {
	m := store.RepoMoves{Repos: plan.many, To: plan.to, Who: s.whoOn(r), Summary: auditLines(plan.preview.Lines), Versions: plan.versions}
	if plan.newName != "" {
		return pdb.MakeProjectWith(ctx, plan.orgHost, plan.orgOwnerID, plan.orgName, plan.newName, m.Who, &m)
	}
	return store.Project{ID: plan.to}, pdb.MoveProjectRepos(ctx, m)
}

// movedWords is what a confirmed move of plan says it did.
func movedWords(plan movePlan, project string) string {
	n := plural(len(plan.many), "repository", "repositories")
	if plan.newName != "" {
		return "Made project " + project + " with " + n + "."
	}
	return "Moved " + n + " to project " + project + "."
}
