package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// apiProject2ID is a second project of acme, "Client X".
const apiProject2ID = "0190a1b2-0000-7000-8000-00000000000c"

// fakeProjects is apiLevels with projects that can be made, renamed,
// deleted and moved between: acme/app starts in Mobile app.
type fakeProjects struct {
	*apiLevels
	pmu            sync.Mutex
	projects       map[string]store.Project // by lower-case ID
	in             string                   // acme/app's project ID, "" none
	moves          []store.RepoMove
	deletes        []string                        // IDs deleted
	notes          []string                        // the delete's audit notes
	deleteVersions [][]store.LevelVersions         // the versions each delete carried
	deleted        map[string]store.DeletedProject // by lower-case ID
	undos          []store.ProjectUndo
	// webIn is acme/web's project ID ("" none), a second repository for the
	// moves of several; many are those moves, and made the projects made
	// with repositories.
	webIn string
	many  []store.RepoMoves
	made  []string
}

// apiWebRepo is acme/web, which only some tests list.
var apiWebRepo = levels.Ref{Kind: levels.Repo, ID: "github.com:10", Name: "acme/web"}

func newFakeProjects() *fakeProjects {
	return &fakeProjects{apiLevels: newAPILevels(), in: apiProjectID, deleted: map[string]store.DeletedProject{}, projects: map[string]store.Project{
		apiProjectID:  {ID: apiProjectID, Host: "github.com", OwnerID: "50", Name: "Mobile app"},
		apiProject2ID: {ID: apiProject2ID, Host: "github.com", OwnerID: "50", Name: "Client X"},
	}}
}

func (f *fakeProjects) ReadChain(_ context.Context, r store.Repository) (store.StoredChain, error) {
	f.pmu.Lock()
	in := f.in
	p := f.projects[in]
	f.pmu.Unlock()
	if r.OwnerID != "50" || (r.RepoID != "9" && r.RepoID != "10") {
		return store.StoredChain{}, store.ErrProjectNotFound
	}
	repo := apiRepo
	if r.RepoID == "10" {
		in = f.webIn
		p = f.projects[in]
		repo = apiWebRepo
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := store.StoredChain{Org: f.level(apiOrg), Repo: f.level(repo), SettingsVersion: f.counter}
	if in != "" {
		c.Project = &p
	}
	return c, nil
}

func (f *fakeProjects) ReadProjectChain(_ context.Context, id string) (store.StoredChain, store.Project, error) {
	f.pmu.Lock()
	p, ok := f.projects[strings.ToLower(id)]
	f.pmu.Unlock()
	if !ok {
		return store.StoredChain{}, store.Project{}, store.ErrProjectNotFound
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return store.StoredChain{Org: f.level(apiOrg), Project: &p, SettingsVersion: f.counter}, p, nil
}

func (f *fakeProjects) MakeProject(_ context.Context, host, ownerID, _, name string, _ store.Who) (store.Project, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > store.MaxProjectName {
		return store.Project{}, store.ErrProjectName
	}
	for _, p := range f.projects {
		if strings.EqualFold(p.Name, name) {
			return store.Project{}, &store.ProjectNameTakenError{Name: name}
		}
	}
	p := store.Project{ID: "0190a1b2-0000-7000-8000-0000000000" + string(rune('d'+len(f.projects))) + "0", Host: host, OwnerID: ownerID, Name: name}
	f.projects[p.ID] = p
	return p, nil
}

func (f *fakeProjects) MakeProjectWith(ctx context.Context, host, ownerID, orgName, name string, who store.Who, moves *store.RepoMoves) (store.Project, error) {
	f.pmu.Lock()
	n := len(f.many)
	f.pmu.Unlock()
	p, err := f.MakeProject(ctx, host, ownerID, orgName, name, who)
	if err != nil {
		return p, err
	}
	m := *moves
	m.To = p.ID
	if err := f.MoveProjectRepos(ctx, m); err != nil {
		f.pmu.Lock()
		delete(f.projects, p.ID) // all or none
		f.many = f.many[:n]
		f.pmu.Unlock()
		return store.Project{}, err
	}
	f.pmu.Lock()
	f.made = append(f.made, p.ID)
	f.pmu.Unlock()
	return p, nil
}

func (f *fakeProjects) MoveProjectRepos(_ context.Context, m store.RepoMoves) error {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	for _, r := range m.Repos {
		now := f.in
		if r.Repo.RepoID == "10" {
			now = f.webIn
		}
		if !strings.EqualFold(now, r.From) {
			return store.ErrProjectsChanged
		}
	}
	for _, r := range m.Repos {
		if r.Repo.RepoID == "10" {
			f.webIn = m.To
		} else {
			f.in = m.To
		}
	}
	f.many = append(f.many, m)
	return nil
}

func (f *fakeProjects) RenameProject(_ context.Context, id, name string, _ store.Who) error {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > store.MaxProjectName {
		return store.ErrProjectName
	}
	p, ok := f.projects[strings.ToLower(id)]
	if !ok {
		return store.ErrProjectNotFound
	}
	for _, o := range f.projects {
		if o.ID != p.ID && strings.EqualFold(o.Name, name) {
			return &store.ProjectNameTakenError{Name: name}
		}
	}
	p.Name = name
	f.projects[p.ID] = p
	return nil
}

func (f *fakeProjects) ProjectRepos(_ context.Context, id string) ([]store.Repository, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	if _, ok := f.projects[strings.ToLower(id)]; !ok {
		return nil, store.ErrProjectNotFound
	}
	var out []store.Repository
	if strings.EqualFold(f.in, id) {
		out = append(out, store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", Name: "acme/app"})
	}
	if f.webIn != "" && strings.EqualFold(f.webIn, id) {
		out = append(out, store.Repository{Host: "github.com", OwnerID: "50", RepoID: "10", Name: "acme/web"})
	}
	return out, nil
}

func (f *fakeProjects) DeleteProjectChecked(_ context.Context, id string, _ store.Who, repos []string, note string, versions []store.LevelVersions) error {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	var now []string
	if strings.EqualFold(f.in, id) {
		now = []string{"github.com:9"}
	}
	if !slices.Equal(repos, now) && !(len(repos) == 0 && len(now) == 0) {
		return store.ErrProjectsChanged
	}
	p := f.projects[strings.ToLower(id)]
	d := store.DeletedProject{Project: p, DeletedAt: fakeDeletedAt}
	delete(f.projects, strings.ToLower(id))
	if strings.EqualFold(f.in, id) {
		f.in = ""
		d.Repos = []store.Repository{{Host: "github.com", OwnerID: "50", RepoID: "9", Name: "acme/app"}}
	}
	f.deleted[strings.ToLower(id)] = d
	f.deletes = append(f.deletes, id)
	f.notes = append(f.notes, note)
	f.deleteVersions = append(f.deleteVersions, versions)
	return nil
}

// fakeDeletedAt is when fakeProjects deletes a project.
var fakeDeletedAt = fakeProjectsNow.Add(-time.Hour)

// fakeProjectsNow is the fake clock fakeProjects keeps deleted projects by.
var fakeProjectsNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// deletedKept says whether a deleted project is still in its keeping time.
func deletedKept(d store.DeletedProject) bool {
	return d.DeletedAt.Add(store.DeletedProjectKeep).After(fakeProjectsNow)
}

func (f *fakeProjects) DeletedProject(_ context.Context, id string) (store.DeletedProject, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	d, ok := f.deleted[strings.ToLower(id)]
	if !ok || !deletedKept(d) {
		return store.DeletedProject{}, store.ErrDeletedProjectNotFound
	}
	d.Elsewhere = map[string]store.Project{}
	if f.in != "" && len(d.Repos) > 0 {
		d.Elsewhere["github.com:9"] = f.projects[f.in]
	}
	return d, nil
}

func (f *fakeProjects) UndoProjectDelete(_ context.Context, u store.ProjectUndo) (store.Project, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	d, ok := f.deleted[strings.ToLower(u.ID)]
	if !ok || !deletedKept(d) {
		return store.Project{}, store.ErrDeletedProjectNotFound
	}
	if !u.DeletedAt.Equal(d.DeletedAt) {
		return store.Project{}, store.ErrProjectsChanged
	}
	for _, p := range f.projects {
		if strings.EqualFold(p.Name, d.Name) {
			return store.Project{}, &store.RefusedError{Msg: "This organization has another project named " + strconv.Quote(p.Name) + " now, so project " + d.Name + " can't come back. Rename that project first, then undo the delete."}
		}
	}
	back := []string{}
	if len(d.Repos) > 0 && f.in == "" {
		back = []string{"github.com:9"}
	}
	if !slices.Equal(u.Repos, back) {
		return store.Project{}, store.ErrProjectsChanged
	}
	f.projects[strings.ToLower(d.ID)] = d.Project
	if len(back) > 0 {
		f.in = d.ID
	}
	delete(f.deleted, strings.ToLower(d.ID))
	f.undos = append(f.undos, u)
	return d.Project, nil
}

func (f *fakeProjects) MoveProjectRepo(_ context.Context, m store.RepoMove) error {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	if !strings.EqualFold(f.in, m.From) {
		return store.ErrProjectsChanged
	}
	f.in = m.To
	f.moves = append(f.moves, m)
	return nil
}

func (f *fakeProjects) Projects(_ context.Context, host, ownerID string) ([]store.Project, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	var out []store.Project
	for _, p := range f.projects {
		if p.Host == host && p.OwnerID == ownerID {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b store.Project) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

func (f *fakeProjects) DeletedProjects(_ context.Context, host, ownerID string) ([]store.DeletedProject, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	var out []store.DeletedProject
	for _, d := range f.deleted {
		if d.Host == host && d.OwnerID == ownerID && deletedKept(d) {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b store.DeletedProject) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeProjects) state() (in string, moves []store.RepoMove, deletes, notes []string) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	return f.in, slices.Clone(f.moves), slices.Clone(f.deletes), slices.Clone(f.notes)
}

// permOf, in place of a login, has projectsApp's answer set what octo may do
// in acme/app on the code host ("read").
const permOf = "octo's access to acme/app"

// projectsSite is ownerLevelsSite with fakeProjects: octo signed in, an
// admin of acme unless answer says otherwise.
func projectsSite(t *testing.T) (http.Handler, *fakeProjects, func(login, body string, status int), func(*http.Request) *http.Request) {
	t.Helper()
	_, h, fp, answer, signedIn := projectsApp(t)
	return h, fp, answer, signedIn
}

// projectsApp is projectsSite with its Server.
func projectsApp(t *testing.T) (*Server, http.Handler, *fakeProjects, func(login, body string, status int), func(*http.Request) *http.Request) {
	t.Helper()
	app, _, signedIn := levelSite(t)
	var mu sync.Mutex
	role := struct {
		body   string
		status int
	}{acmeAdmin, http.StatusOK}
	perm := "admin"
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/orgs/acme/memberships/octo":
			mu.Lock()
			body, status := role.body, role.status
			mu.Unlock()
			w.WriteHeader(status)
			io.WriteString(w, body)
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":7,"account":{"login":"acme","id":50}}`)
		case "/repos/acme/app/collaborators/octo/permission":
			mu.Lock()
			p := perm
			mu.Unlock()
			io.WriteString(w, `{"permission":"`+p+`","user":{"login":"octo","id":1}}`)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = ghapp.New(1, testAppKey(t), gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	h, _ := levelsAPIServer(t, app)
	fp := newFakeProjects()
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fp })
	answer := func(login, body string, status int) {
		mu.Lock()
		defer mu.Unlock()
		if login == permOf {
			perm = body
			return
		}
		role.body, role.status = body, status
	}
	return app, h, fp, answer, signedIn
}

// orgsProjects is fakeProjects with organizations.
type orgsProjects struct {
	*fakeProjects
	*orgsFake
}

// A project holds only repositories of its organization's linked code
// accounts (docs/design/orgs, "The model"): once acme is unlinked from
// FABRIKAM, no project takes acme/app, and the preview says why.
func TestProjectsHoldOnlyTheirOrganizationsCode(t *testing.T) {
	t.Parallel()
	app, h, fp, _, signedIn := projectsApp(t)
	of := fabrikamOrgs("")
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return orgsProjects{fp, of} })
	previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": apiProject2ID})

	of.unlinkAll()
	code, out, hd := levelsCall(t, h, http.MethodPost, "/api/v1/projects/preview", jsonOf(t, map[string]any{"repo": "acme/app", "to": apiProject2ID}), signedIn)
	problemOK(t, "unlinked, preview", code, out, hd, http.StatusConflict, "acme/app: "+workspaces.ErrNotInWorkspace.Error())
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", `{"versions": []}`, signedIn)
	problemOK(t, "unlinked, move", code, out, hd, http.StatusConflict, "acme/app: "+workspaces.ErrNotInWorkspace.Error())
	if _, moves, _, _ := fp.state(); len(moves) != 0 {
		t.Fatalf("moved: %+v", moves)
	}
	// Taking it out of its project is still allowed.
	pv := previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": ""})
	if l := previewLines(pv); l[0] != `Moving acme/app from project Mobile app to "Not in a project" changes:` {
		t.Fatalf("remove preview: %q", l)
	}
}

// betaProjects is orgsProjects with beta/api, of a second account.
type betaProjects struct{ orgsProjects }

func (f betaProjects) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	if r.OwnerID == "60" {
		r.OwnerID, r.RepoID = "50", "10" // read as acme/web's
	}
	return f.orgsProjects.ReadChain(ctx, r)
}

// A project holds the repositories of every account connected to its
// workspace (#1432), and only those: beta/api joins acme's project while beta
// is in FABRIKAM, one by one or with others.
func TestProjectsHoldEveryConnectedAccount(t *testing.T) {
	t.Parallel()
	app, h, fp, _, signedIn := projectsApp(t)
	of := fabrikamOrgs("")
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return betaProjects{orgsProjects{fp, of}} })
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "beta/api"}, nil }
	was := app.levelsRepoOf
	app.levelsRepoOf = func(ctx context.Context, repo string, read repoIDRead) (store.Repository, error) {
		if repo == "beta/api" {
			return store.Repository{Host: "github.com", OwnerID: "60", RepoID: "77", OwnerLogin: "beta", Name: repo}, nil
		}
		return was(ctx, repo, read)
	}
	one := jsonOf(t, map[string]any{"repo": "beta/api", "to": apiProject2ID})
	both := jsonOf(t, map[string]any{"repos": []string{"acme/app", "beta/api"}, "to": apiProject2ID})
	for _, body := range []string{one, both} {
		if code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects/preview", body, signedIn); code != http.StatusConflict {
			t.Errorf("beta isn't connected: %d %v", code, out)
		}
	}
	of.link(workspaces.Account{Host: "github.com", OwnerID: "60", Login: "beta"})
	for _, body := range []string{one, both} {
		if code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects/preview", body, signedIn); code != http.StatusOK {
			t.Errorf("beta is connected: %d %v", code, out)
		}
	}
}

// Members group repositories (#1432): someone who can write to one on its
// code host, or was given Member, makes a project and moves a repository into
// it; someone who can only read, or was given Viewer, can't.
func TestMembersGroupRepositories(t *testing.T) {
	t.Parallel()
	_, h, fp, answer, signedIn := projectsApp(t)
	answer("octo", acmeMember, http.StatusOK)
	answer(permOf, "write", 0)
	code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", `{"name": "Website"}`, signedIn)
	if code != http.StatusCreated {
		t.Fatalf("a writer: %d %v", code, out)
	}
	pv := previewOf(t, h, signedIn, map[string]any{"repo": "acme/app", "to": apiProject2ID})
	if code, out, _ = levelsCall(t, h, http.MethodPut, "/api/v1/projects/"+apiProject2ID+"/repos?repo=acme/app", jsonOf(t, map[string]any{"versions": pv["versions"]}), signedIn); code != http.StatusOK {
		t.Fatalf("a writer moves: %d %v", code, out)
	}
	if in, _, _, _ := fp.state(); in != apiProject2ID {
		t.Errorf("acme/app is in %q", in)
	}
	answer(permOf, "read", 0)
	code, out, hd := levelsCall(t, h, http.MethodPost, "/api/v1/projects?org=acme", `{"name": "Another"}`, signedIn)
	problemOK(t, "a reader", code, out, hd, http.StatusForbidden, groupNeedsMemberText)
}

// A role given in Mergepace counts the same (#1432): Member groups, Viewer
// doesn't, for someone who can only read on the code host.
func TestGivenMembersGroupRepositories(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]int{store.GrantMember: http.StatusOK, store.GrantViewer: http.StatusForbidden} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			fp := newFakeProjects()
			ps := newPeopleSite(t, func(s *Server) {
				s.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fp })
			})
			if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"`+role+`"}`); code != http.StatusOK {
				t.Fatalf("give %s: %d %v", role, code, out)
			}
			ps.noWrite.Store("ana", true)
			code, out := ps.call("ana", http.MethodPatch, "/api/v1/projects/"+apiProjectID, `{"name":"Phone app"}`)
			if code != want {
				t.Errorf("a %s renames a project: %d %v, want %d", role, code, out, want)
			}
		})
	}
}

// jsonOf is v as a JSON body.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// previewOf asks for a preview and returns its answer.
func previewOf(t *testing.T, h http.Handler, signedIn func(*http.Request) *http.Request, body any) map[string]any {
	t.Helper()
	code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects/preview", jsonOf(t, body), signedIn)
	if code != http.StatusOK {
		t.Fatalf("preview %v: %d %v", body, code, out)
	}
	return out
}

// versionsFor is the versions the store was sent for one level (nil: none
// sent for it).
func versionsFor(list []store.LevelVersions, kind levels.Kind, id string) map[levels.Setting]int64 {
	for _, lv := range list {
		if lv.Level.Kind == kind && strings.EqualFold(lv.Level.ID, id) {
			return lv.Versions
		}
	}
	return nil
}

// undoPreviewOf asks for the preview of undoing a project's delete.
func undoPreviewOf(t *testing.T, h http.Handler, signedIn func(*http.Request) *http.Request, id string) map[string]any {
	t.Helper()
	code, out, _ := levelsCall(t, h, http.MethodPost, "/api/v1/projects/"+id+"/undo/preview", "", signedIn)
	if code != http.StatusOK {
		t.Fatalf("undo preview: %d %v", code, out)
	}
	return out
}

// deleteForUndo deletes Mobile app (with acme/app in it) through the API.
func deleteForUndo(t *testing.T, h http.Handler, signedIn func(*http.Request) *http.Request) {
	t.Helper()
	dv := previewOf(t, h, signedIn, map[string]any{"delete": apiProjectID})
	if code, out, _ := levelsCall(t, h, http.MethodDelete, "/api/v1/projects/"+apiProjectID, jsonOf(t, map[string]any{"versions": dv["versions"]}), signedIn); code != http.StatusOK {
		t.Fatalf("delete: %d %v", code, out)
	}
}

// projectsPageSite is the organization's page with fakeProjects behind it:
// octo, an admin of acme, sees acme/app (in project Mobile app); Client X
// is empty.
func projectsPageSite(t *testing.T) (*levelPageSite, *fakeProjects) {
	t.Helper()
	o := newLevelPageSite(t)
	fp := newFakeProjects()
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fp })
	return o, fp
}

var versionsField = regexp.MustCompile(`name="versions" value="(\[.*?\])"`)

func versionsOfPage(t *testing.T, page string) string {
	t.Helper()
	m := versionsField.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no preview on the page:\n%s", page)
	}
	return m[1]
}

// withWebRepo lists acme/web (not in a project) beside acme/app on o, for
// the moves of several repositories.
func withWebRepo(o *levelPageSite) {
	o.app.mu.Lock()
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "acme/web"}, nil }
	o.app.mu.Unlock()
	o.app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		switch strings.ToLower(repo) {
		case "acme/app":
			return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
		case "acme/web":
			return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "10", OwnerLogin: "acme", Name: "acme/web"}, nil
		}
		return store.Repository{}, store.ErrProjectNotFound
	}
}

// api is a call of the projects API as octo, signed in.
func (o *levelPageSite) api(method, target string, body any) (int, map[string]any, http.Header) {
	o.t.Helper()
	b := ""
	if body != nil {
		b = jsonOf(o.t, body)
	}
	return levelsCall(o.t, o.h, method, target, b, o.signedIn)
}

// sameDeleted answers every account with the same deleted projects, as two
// linked accounts would if both held one project.
type sameDeleted struct{ orgsProjects }

func (s sameDeleted) DeletedProjects(ctx context.Context, _, _ string) ([]store.DeletedProject, error) {
	return s.orgsProjects.fakeProjects.DeletedProjects(ctx, "github.com", "50")
}
