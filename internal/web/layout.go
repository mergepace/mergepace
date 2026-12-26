package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// header is what the shared header and its two menus show (#32).
type header struct {
	// Who and How fill the account menu; Who is "" when nobody signs in
	// (no account button then).
	Who, How string
	// Initial is the first letter shown on the round account button.
	Initial string
	// InstallURL is "Add a repository on GitHub"; "" leaves the link out.
	InstallURL string
	// SettingsURL is the account menu's outside link (its Help link is
	// the screen's guide page, pageData.Help).
	SettingsURL string
	// Commit is the running build's commit ("unknown" when not known);
	// CommitShort is its first 7 characters and CommitURL the page for it
	// on the code host ("" when the commit is not known, or when
	// MERGEPACE_DOCS_URL isn't set: #1881).
	Commit, CommitShort, CommitURL string
	// Bell links to the person's notifications; nil: none here (no
	// sign-in with GitHub, or no database).
	Bell *bell
	// Report is the "Report a problem" link ("" leaves it out).
	Report string
	// Orgs: the server has a database, so it lists its organizations at
	// /admin; the header links there for server admins (pageData.Admin).
	Orgs bool
	// RepoOwner ("acme/") and RepoShort ("app") split the repository's name
	// for the picker, which shows only the short name on a phone (#2934).
	RepoOwner, RepoShort string
	// Labels is each listed repository's status label in the repository
	// menu, by name (menuStatus); a repository without one is absent.
	Labels map[string]menuLabel
	// Path is "owner › project › repository" as links for the page you are
	// on: the repository itself is the repository menu's button, so Path
	// holds only the parts before it (the project part is left out when
	// the project holds only this repository). Empty on pages that belong
	// to no owner (docs, sign-in).
	Path []crumb
	// Owners lists the person's owners for the switcher, each linking to
	// its page; NewProject opens the projects page of the owner you are
	// in ("" with no owner to put it in).
	Owners []crumb
	// Projects are the projects of the owner you are in, for the switcher.
	Projects []crumb
	// NewProject is the switcher's New project: the projects page of the
	// workspace you are in, or the first run (/start) with none; "" on a
	// page of no workspace when the person has several (#654: it must not
	// guess one). NewOrg is New workspace (newOrgPath), only for someone
	// signed in ("" leaves it out).
	NewProject, NewOrg string
	// Groups are the switcher's workspaces with their repositories under
	// each (menuGroups), the one you are in first.
	Groups []menuGroup
	// Panel is the side panel the address names (?open=), nil for none
	// (panelroutes.go).
	Panel *ui.Panel
	// TaskPanels: a link to a task or a pull request opens its panel here
	// (tasksOpenOn; app.js).
	TaskPanels bool
}

// menuGroup is one workspace in the switcher: its page, its projects (of
// the workspace you are in) and its repositories, by full name.
type menuGroup struct {
	Name, Link string
	Projects   []crumb
	Repos      []string
}

// Short is repo's name without its owner, as shown under its workspace.
func (menuGroup) Short(repo string) string { return repo[strings.IndexByte(repo, '/')+1:] }

// menuGroups puts the first menuLimit of repos under their workspaces, in
// owners' order with the one at the page here first. places is each
// lower-cased owner's workspace; two owners of one workspace are one entry. A workspace with no
// repository yet is listed too; none is folded (docs/design/workspace,
// "Amendment (owner, 2026-12-23)").
func menuGroups(owners []crumb, places map[string]crumb, repos []string, projects []crumb, here string) []menuGroup {
	var out []menuGroup
	at := map[string]int{} // a workspace's page -> its place in out
	for _, o := range owners {
		at[o.Link] = len(out)
		out = append(out, menuGroup{Name: o.Text, Link: o.Link})
	}
	for _, repo := range repos[:min(menuLimit, len(repos))] {
		owner, _, _ := strings.Cut(repo, "/")
		p, ok := places[strings.ToLower(owner)]
		if !ok {
			p = crumb{owner, orgPageOf("", owner)}
		}
		i, ok := at[p.Link]
		if !ok { // past headerOrgsMax: its repositories are still listed
			i = len(out)
			at[p.Link] = i
			out = append(out, menuGroup{Name: p.Text, Link: p.Link})
		}
		out[i].Repos = append(out[i].Repos, repo)
	}
	if i, ok := at[here]; ok {
		g := out[i]
		g.Projects = projects
		out = slices.Insert(slices.Delete(out, i, i+1), 0, g)
	}
	return out
}

// crumb is one link of the header's path or switcher.
type crumb struct{ Text, Link string }

// headerOwner is the owner (organization) the page is about: its
// repository's, the /w/{owner} address's, or the first of the person's
// repositories on the home page; "" when there is none.
func headerOwner(r *http.Request, repo string, repos []string) string {
	if repo != "" {
		o, _, _ := strings.Cut(repo, "/")
		return o
	}
	if o := r.PathValue("owner"); o != "" && validRepo(o+"/x") {
		return o
	}
	if len(repos) > 0 {
		o, _, _ := strings.Cut(repos[0], "/")
		return o
	}
	return ""
}

// headerPlaces fills the header's path and switcher for the page d (#5091,
// organizations design, "Getting around"): the owners among the person's
// repositories, the owner and project of this page, and New project, which
// and New organization are always there (New organization for someone
// signed in), with one repository too.
func (s *Server) headerPlaces(r *http.Request, d pageData, h *header) {
	places := map[string]crumb{} // lower-cased owner -> its workspace
	defer func() {
		here := ""
		if len(h.Path) > 0 {
			here = h.Path[0].Link
		}
		h.Groups = menuGroups(h.Owners, places, d.Repos, h.Projects, here)
	}()
	repo := pageRepo(r, d)
	h.NewProject = "/start"
	if h.Who != "" {
		h.NewOrg = newOrgPath
	}
	// Each owner's workspace, from the chain kept in memory (#5917, #5505),
	// for the owners listed only. Two code accounts of one workspace are one.
	seen, listed := map[string]bool{}, map[string]bool{}
	var firsts []string // the first repository of each owner
	for _, name := range d.Repos {
		o, _, _ := strings.Cut(name, "/")
		if k := strings.ToLower(o); !seen[k] {
			seen[k] = true
			firsts = append(firsts, name)
		}
	}
	slices.SortFunc(firsts, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	for _, name := range firsts[:min(headerOrgsMax, len(firsts))] {
		o, _, _ := strings.Cut(name, "/")
		p := workspaceKept(r.Context(), s, name)
		places[strings.ToLower(o)] = p
		if !listed[p.Link] {
			listed[p.Link] = true
			h.Owners = append(h.Owners, p)
		}
	}
	s.headerMadeOrgs(r, h, listed)
	slices.SortFunc(h.Owners, func(a, b crumb) int { return strings.Compare(strings.ToLower(a.Text), strings.ToLower(b.Text)) })
	h.Owners = h.Owners[:min(headerOrgsMax, len(h.Owners))]
	owner := headerOwner(r, repo, d.Repos)
	if owner == "" {
		return
	}
	// Any repository of the owner tells which organization's projects to
	// list; the page's own is the first choice.
	from := repo
	if from == "" {
		for _, name := range d.Repos {
			if o, _, _ := strings.Cut(name, "/"); strings.EqualFold(o, owner) {
				from = name
				break
			}
		}
	}
	// A workspace's own page is at its slug, which a rename parts from its
	// code account's login (#682).
	if from == "" {
		for _, name := range d.Repos {
			if o, _, _ := strings.Cut(name, "/"); places[strings.ToLower(o)].Link == orgPageOf("", owner) {
				from = name
				break
			}
		}
	}
	// The organization's page comes from its slug in the chain kept in
	// memory (#5505), never from the login.
	place := crumb{owner, orgPageOf("", owner)}
	if from != "" {
		place = workspaceKept(r.Context(), s, from)
	}
	org := place.Link
	h.NewProject = org + "/projects"
	onProject := r.PathValue("project")
	if repo == "" && r.PathValue("owner") == "" {
		// The home page: no place to name yet, and with several workspaces
		// none to put a project in either (#654).
		if slices.ContainsFunc(h.Owners, func(o crumb) bool { return o.Link != org }) {
			h.NewProject = ""
		}
		return
	}
	h.Path = []crumb{place}
	pdb, ok := projectsStoreOf(s.levelsStore())
	if !ok {
		return
	}
	if from == "" {
		return
	}
	// A page never waits on the git host (#3404): only the IDs and owners
	// kept in memory are used; with none kept the project part and list
	// are left out.
	ctx, cancel := context.WithTimeout(keptIDsOnly(r.Context()), pageWait(levelsReadWait))
	defer cancel()
	sr, err := s.levelsRepo(ctx, from, s.readRepoID(ctx, from))
	if err != nil {
		return
	}
	list, err := pdb.Projects(ctx, sr.Host, sr.OwnerID)
	if err != nil {
		return
	}
	for _, p := range list {
		if len(h.Projects) < headerProjectsMax {
			h.Projects = append(h.Projects, crumb{p.Name, org + "/p/" + url.PathEscape(p.ID)})
		}
		if onProject != "" && strings.EqualFold(p.ID, onProject) {
			// A project's own page: the project is the place you are at.
			h.Path = append(h.Path, crumb{p.Name, org + "/p/" + url.PathEscape(p.ID)})
		}
	}
	if repo == "" {
		return
	}
	id, name := s.repoProject(ctx, repo)
	if id == "" {
		return
	}
	if repos, err := pdb.ProjectRepos(ctx, id); err != nil || len(repos) <= 1 {
		return // the project holds only this repository: it is the project
	}
	h.Path = append(h.Path, crumb{name, org + "/p/" + url.PathEscape(id)})
}

// headerMadeOrgs adds to the switcher the organizations the person made
// with New organization that have no code account yet (no repository
// leads to them), up to headerOrgsMax. listed holds the pages
// already listed. A failed read leaves them out: the switcher never
// waits on it.
func (s *Server) headerMadeOrgs(r *http.Request, h *header, listed map[string]bool) {
	u := s.orgRoleUser(r, false)
	ostore, ok := workspacesStoreOf(s.levelsStore())
	if u == nil || !ok {
		return
	}
	lister, ok := ostore.(orgsMadeStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(levelsReadWait))
	defer cancel()
	list, err := lister.WorkspacesMadeWithNoAccount(ctx, strconv.FormatInt(u.ID, 10), headerOrgsMax)
	if err != nil {
		return
	}
	for _, o := range list {
		if p := workspaceSlugPath(o.Slug); !listed[p] {
			listed[p] = true
			h.Owners = append(h.Owners, crumb{o.Name, p})
		}
	}
}

// headerOrgsMax is the most organizations the switcher lists.
const headerOrgsMax = 50

// headerProjectsMax is the most projects the switcher lists (a longer list
// is found through the organization's Projects page).
const headerProjectsMax = 50

// commit is the running build's commit, or "unknown".
func (s *Server) commit() string {
	c := strings.TrimSpace(s.Commit)
	if c == "" || strings.ContainsAny(c, " \t\r\n") {
		return "unknown"
	}
	return c
}

// commitURLBase links Mergepace's own repository, which is on github.com
// whatever code host this server uses.
const commitURLBase = "https://github.com/mergepace/mergepace/commit/"

// appSettingsURL is where the GitHub App's installations are managed, on
// the code host's own web address (github.com unless the server uses
// another, such as GitHub Enterprise Server).
func (s *Server) appSettingsURL() string {
	return s.hostPage(codehost.PageInstall, "", s.webBase()+"/settings/installations")
}

// appInstallURL is the page that installs the App named slug on more
// repositories, on the code host's web address; "" without a slug.
func (s *Server) appInstallURL(slug string) string {
	if slug == "" {
		return ""
	}
	return s.webBase() + "/apps/" + url.PathEscape(slug) + "/installations/new"
}

// headerFor works out the header for r: GitHub sign-in names the login,
// the server's password says only that you are signed in, and neither
// (local, no password) leaves the account button out.
func (s *Server) headerFor(r *http.Request) header {
	h := s.publicHeader()
	h.SettingsURL = s.appSettingsURL()
	h.Orgs = s.orgListStore() != nil
	switch {
	case s.Auth != nil:
		if u := s.user(r); u != "" {
			h.Who, h.How = u, "Signed in with GitHub"
			h.Initial = firstLetter(u)
			h.Bell = s.bellFor(r)
		}
	case s.UIToken != "":
		h.Who, h.How, h.Initial = "Signed in", "With this server's password", "S"
	}
	repo := pageRepo(r, pageData{})
	if repo != "" {
		if i := strings.LastIndex(repo, "/"); i >= 0 {
			h.RepoOwner, h.RepoShort = repo[:i+1], repo[i+1:]
		}
	}
	if s.App != nil && repo != "" { // the install link shows only in the repository menu
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		h.InstallURL = s.appInstallURL(s.App.Slug(ctx))
	}
	return h
}

// isHex says s is a non-empty hexadecimal string (a commit ID).
func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return s != ""
}

// firstLetter is the first character of a login, upper case.
func firstLetter(login string) string {
	for _, c := range login {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		return string(c)
	}
	return "?"
}

// menuLimit is how many repositories the repository menu lists.
const menuLimit = 200

// menuLabels is the status label of each of the first menuLimit of repos, the
// ones the repository menu lists.
func (s *Server) menuLabels(r *http.Request, repos []string) map[string]menuLabel {
	out := map[string]menuLabel{}
	looser := map[string]int{} // the person's, read once for all
	for _, it := range s.looserRows(r.Context(), r, func(notify.Item) bool { return true }) {
		looser[strings.ToLower(it.Repo)]++
	}
	for _, repo := range repos[:min(menuLimit, len(repos))] {
		if l := s.menuStatus(r, repo, looser[strings.ToLower(repo)]); l.Text != "" {
			out[repo] = l
		}
	}
	return out
}
