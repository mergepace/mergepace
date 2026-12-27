package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/find"
)

// Find (docs/design/lean, rule 9): the box in the app bar's menu. The menu
// itself lists the repositories and workspaces and filters them as somebody
// types (app.js); GET /find?q= adds the features they mean and the tasks,
// pull requests and people by that name. For htmx it answers with the menu's
// part, otherwise with a page, which is what the box opens without script.
//
// It answers from what is kept or saved: nothing here waits for the code
// host. So it goes by the person's list of repositories as this copy last
// read it, as the app bar's own numbers do, and while that list isn't
// confirmed it looks through no repository's work (bellFor).

const (
	// findWait bounds the reads of one search.
	findWait = 2 * time.Second
	// findReposMax and findPlacesMax are how many repositories' work and how
	// many workspaces' people one search looks through, the page's own first.
	findReposMax, findPlacesMax = 50, 5
)

// findCall is one search by the person on r.
type findCall struct {
	s   *Server
	r   *http.Request
	ctx context.Context
	// repos are the repositories the person may open; sure is false while
	// that is only their saved list.
	repos []string
	sure  bool
	// repo is the one features open in, "" for none.
	repo string
	// place is its workspace.
	place crumb
}

// findRoute is s.ui, but for a session signed in only with a company: it
// reads its workspace's pages, so typing in their box must not lead to the
// code host's sign-in.
func findRoute(s *Server) http.Handler {
	h := findPage(s)
	gated := s.ui(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.companyPageUser(r) != nil {
			h(w, r)
			return
		}
		gated.ServeHTTP(w, r)
	})
}

func findPage(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(withKeptHost(keptIDsOnly(r.Context())), pageWait(findWait))
		defer cancel()
		q := find.Clean(r.URL.Query().Get("q"))
		if s.companyPageUser(r) != nil {
			v := find.View{Query: q, Note: "Find looks through what you can open with " + hostName + ", and this sign-in is only your company's."}
			if !s.renderHX(w, r, "find", "find-results", v) {
				s.render(w, "find", "layout.html", s.page(r, pageData{Title: "Find", Find: &v}))
			}
			return
		}
		c := newFindCall(ctx, s, r, r.URL.Query().Get("in"))
		if isHX(r) {
			v := find.View{Query: q}
			if q != "" {
				v = c.answer(q)
				// The menu's own list is filtered in the page.
				v.Groups = slices.DeleteFunc(v.Groups, func(g find.Group) bool { return g.ID == "places" })
				if len(c.repos) > menuLimit {
					v.Groups = slices.Insert(v.Groups, 0, find.Group{ID: "more", Name: "More repositories", Things: c.repoThings(find.Repos(q, c.repos[menuLimit:]))})
				}
			}
			s.renderHX(w, r, "find", "find-results", v)
			return
		}
		v := c.places()
		if q != "" {
			v = c.answer(q)
		}
		v.Repo = c.repo
		s.render(w, "find", "layout.html", s.page(r, pageData{Title: "Find", Find: &v}))
	}
}

// newFindCall is a search from a page about the repository in ("" for none).
func newFindCall(ctx context.Context, s *Server, r *http.Request, in string) *findCall {
	c := &findCall{s: s, r: r, ctx: ctx}
	l := repoListNow(s, r)
	c.sure = !l.saved && !l.reading
	c.repos = slices.DeleteFunc(l.repos, func(repo string) bool { return accessLostSince(s, r, repo, l.at) })
	if i := slices.IndexFunc(c.repos, func(repo string) bool { return strings.EqualFold(repo, in) }); i >= 0 {
		c.repo = c.repos[i]
	} else if s.Auth == nil && validRepo(in) {
		c.repo = in // everyone who got past the web password may open it
	} else if c.repo = s.lastRepo(r, c.repos); c.repo == "" && len(c.repos) > 0 {
		c.repo = c.repos[0]
	}
	if c.repo != "" {
		c.repos = slices.Insert(slices.DeleteFunc(c.repos, func(repo string) bool { return strings.EqualFold(repo, c.repo) }), 0, c.repo)
		c.place = workspaceKept(ctx, s, c.repo)
	}
	return c
}

// accessLostSince says a live check of repo said no to the person on r, or
// didn't answer, after at, when their list of repositories was read, and none
// has said yes since.
func accessLostSince(s *Server, r *http.Request, repo string, at time.Time) bool {
	key, ok := s.accessKey(r, repo)
	if !ok {
		return false
	}
	a := &s.accessSeen
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entryLocked(key, false)
	return e != nil && e.no.After(at) && !e.yes.After(e.no)
}

// places is the answer to nothing: where one can go.
func (c *findCall) places() find.View {
	var v find.View
	v.Add("repositories", "Repositories", c.repoThings(c.repos[:min(menuLimit, len(c.repos))]))
	var ws []find.Thing
	for _, p := range c.workspaces() {
		ws = append(ws, find.Thing{Title: p.at.Text, Line: "Workspace", Href: p.at.Link})
	}
	v.Add("workspaces", "Workspaces", ws)
	if c.repo != "" {
		v.Add("report", "This week", []find.Thing{{Title: "Report", Line: c.repo, Href: repoPath(c.repo) + "/report"}})
	}
	return v
}

// answer is what q finds.
func (c *findCall) answer(q string) find.View {
	v := find.View{Query: q}
	places := c.repoThings(find.Repos(q, c.repos))
	for _, p := range c.workspaces() {
		if len(find.Things(q, []find.Thing{{Title: p.at.Text}}, 1)) > 0 {
			places = append(places, find.Thing{Title: p.at.Text, Line: "Workspace", Href: p.at.Link})
		}
	}
	v.Add("places", "Repositories and workspaces", places)
	v.Add("features", "What Mergepace does", c.features(q))
	if !c.sure {
		v.Note = "Your repositories are still being read. Tasks and people show here in a minute."
		return v
	}
	v.Add("work", "Tasks and pull requests", find.Things(q, c.work(), find.ThingsMax))
	v.Add("people", "People", c.people(q))
	return v
}

func (c *findCall) repoThings(names []string) []find.Thing {
	var out []find.Thing
	for _, name := range names {
		out = append(out, find.Thing{Title: name, Line: "Repository", Href: repoPath(name)})
	}
	return out
}

// features are the features q means, each where it is for this person: in the
// repository, in its workspace, or about them. One whose page they can't open
// isn't found (panelSpot.feature).
func (c *findCall) features(q string) []find.Thing {
	var spots []panelSpot
	if c.repo != "" {
		owner, _, _ := strings.Cut(c.repo, "/")
		spots = append(spots, panelSpot{repo: c.repo, base: repoPath(c.repo)}, panelSpot{owner: owner, base: c.place.Link})
	}
	spots = append(spots, panelSpot{})
	operator := operatorKept(c.s, c.r)
	type place struct {
		sp panelSpot
		ok bool
	}
	found := map[string]place{} // each is looked up once
	look := func(f featurelist.Feature) (panelSpot, bool) {
		for _, sp := range spots {
			if _, ok := sp.feature(c.ctx, c.s, f.ID); ok {
				return sp, true
			}
		}
		return panelSpot{}, false
	}
	spotOf := func(f featurelist.Feature) (panelSpot, bool) {
		at, seen := found[f.ID]
		if !seen {
			at.sp, at.ok = look(f)
			found[f.ID] = at
		}
		return at.sp, at.ok
	}
	names := (&panelValues{s: c.s}).Names()
	var out []find.Thing
	for _, f := range names.Find(q, func(f featurelist.Feature) bool {
		if f.Page == featurelist.Cases {
			return operator && operatorPlaces[f.ID] != ""
		}
		_, ok := spotOf(f)
		return ok
	}) {
		if f.Page == featurelist.Cases {
			out = append(out, find.Thing{Title: f.Name, Line: "Operator", Href: operatorPlaces[f.ID]})
			continue
		}
		sp, _ := spotOf(f)
		where := string(f.Page)
		if of, ok := featurelist.ByID(f.Of); ok {
			where += " › " + of.For(names).Name
		}
		if when := f.When("", false); when != "" {
			where += " · " + when
		}
		switch {
		case sp.repo != "":
			where += " · " + sp.repo
		case sp.owner != "":
			where += " · " + c.place.Text
		}
		out = append(out, find.Thing{Title: f.Name, Line: where, Href: sp.at(f).Open(f.ID)})
	}
	return out
}

// operatorKept is serverAdmin where the server's own settings answer it. The
// App's owner on the code host is asked there, which a search never waits for:
// they have Cases in the app bar.
func operatorKept(s *Server, r *http.Request) bool {
	login, _ := s.userID(r)
	return s.orgListStore() != nil && (s.Auth == nil && !s.Hosted || s.Auth != nil && s.listedAdmin(login))
}

// operatorPlaces are the operator's page and the panels over it.
var operatorPlaces = map[string]string{"o1": "/admin", "o2": "/admin/workspaces", "o3": "/admin/log", "o4": "/admin/people",
	"o5": "/admin/weak-spots", "o6": "/admin/server"}

// work is every task and pull request on the boards of the person's
// repositories, from the cards kept (buildWorkBoard shows the same ones).
func (c *findCall) work() []find.Thing {
	var out []find.Thing
	for _, repo := range c.repos[:min(findReposMax, len(c.repos))] {
		if c.ctx.Err() != nil {
			break
		}
		seen := map[string]bool{}
		add := func(kind, ref, title, href string) {
			if ref == "" || seen[ref] {
				return
			}
			seen[ref] = true
			line := kind + " " + ref + " · " + repo
			if todayline.Titled(title, ref) == "" {
				line = kind + " · " + repo // the title says the number
			}
			title = todayline.TaskTitle(title, ref)
			out = append(out, find.Thing{Title: title, Line: line, Ref: ref, Href: href})
		}
		task := func(ref, title string) { add("Task", ref, title, whyTaskPath(repo, ref)) }
		if b := c.s.ownList(); b != nil && repo == c.repo && c.s.taskListOn(repo) {
			// Added a moment ago, it isn't in the cards yet. The whole list is
			// read for the page's own repository only.
			if own, err := b.Store.OpenOwnTasks(c.ctx, repo, taskPageOpenMax); err == nil {
				for _, t := range own {
					task(t.Ref, t.Title)
				}
			}
		}
		d, ok := todaySnap.held(c.s, repo)
		if !ok || d.Removed {
			continue
		}
		for _, w := range d.Working {
			task(w.Task, w.Title)
		}
		for _, t := range d.Queue {
			task(t.Ref, t.Title)
		}
		for _, t := range d.Status.Taken {
			task(t.Task, t.Title)
		}
		for _, p := range d.Over.Pulls {
			add("Pull request", "#"+strconv.Itoa(p.Number), p.Title, whyPRPath(repo, p.Number))
		}
		for _, m := range d.Merges {
			add("Merged pull request", "#"+strconv.Itoa(m.PR), m.Title, whyPRPath(repo, m.PR))
		}
	}
	return out
}

// findPlace is a workspace by one of its code accounts.
type findPlace struct {
	at   crumb
	repo string // a repository of the account the person may open
}

// accounts are the code accounts of the person's repositories with their
// workspaces, the page's own first; workspaces are those, each once.
func (c *findCall) accounts() []findPlace {
	var out []findPlace
	seen := map[string]bool{}
	for _, repo := range c.repos {
		owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
		if seen[owner] || len(out) == headerOrgsMax || c.ctx.Err() != nil {
			continue
		}
		seen[owner] = true
		out = append(out, findPlace{at: workspaceKept(c.ctx, c.s, repo), repo: repo})
	}
	return out
}

func (c *findCall) workspaces() []findPlace {
	seen := map[string]bool{}
	return slices.DeleteFunc(c.accounts(), func(p findPlace) bool {
		was := seen[p.at.Link]
		seen[p.at.Link] = true
		return was
	})
}

// people are those with a role given in Mergepace in the workspaces whose People page the
// person may open: whoever is signed in and may open a repository of its
// account sees it (apiPeople).
func (c *findCall) people(q string) []find.Thing {
	if c.s.grantUser(c.r, false) == nil || len([]rune(q)) < 2 || !c.s.levelsOn(c.ctx) {
		return nil
	}
	db, ok := ownerStoreOf(c.s.levelsStore())
	if !ok {
		return nil
	}
	var all []find.Thing
	places := c.accounts()
	for _, p := range places[:min(findPlacesMax, len(places))] {
		o, err := c.s.levelsRepo(c.ctx, p.repo, c.s.readRepoID(c.ctx, p.repo))
		if err != nil || o.Host == "" || o.OwnerID == "" {
			continue
		}
		chain, err := db.ReadOrgChain(c.ctx, o.Host, o.OwnerID, o.OwnerLogin)
		if err != nil {
			continue
		}
		id := store.OrgKey(o.Host, o.OwnerID)
		if chain.Org != nil {
			id = cmp.Or(chain.Org.Level.Ref.ID, id)
		}
		all = append(all, peopleAt(c, id, p.at)...)
	}
	return find.Things(q, all, find.PeopleMax)
}

// peopleAt are the people with a role at the workspace level id, whose page is
// at. A list that can't be read is nobody.
func peopleAt(c *findCall, id string, at crumb) []find.Thing {
	grants, err := c.s.People.LevelGrants(c.ctx, levels.Org, id)
	if err != nil {
		return nil
	}
	roles, ids := map[int64]string{}, []int64{}
	for _, g := range grants {
		if n, err := strconv.ParseInt(g.Grantee, 10, 64); err == nil && g.GranteeKind == store.GranteeAccount {
			roles[n], ids = g.Role, append(ids, n)
		}
	}
	names := map[int64]string{}
	for part := range slices.Chunk(ids, store.MaxAccountNames) {
		some, err := c.s.People.AccountNames(c.ctx, part)
		if err != nil {
			return nil
		}
		for n, name := range some {
			names[n] = name
		}
	}
	var out []find.Thing
	for _, n := range ids {
		if name := names[n]; name != "" {
			out = append(out, find.Thing{Title: name, Line: roleName(roles[n]) + " · " + at.Text, Href: at.Link + "/people"})
		}
	}
	return out
}
