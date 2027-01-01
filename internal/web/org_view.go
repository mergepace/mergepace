package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/wspages"
)

// orgLink is a link at the bottom of All repositories.
type orgLink struct{ Text, Href, Get string }

// The Show choices of All repositories (ui design: "Show: Needs you ·
// Slowest · All", default All).
const (
	orgShowNeeds   = "needs"
	orgShowSlowest = "slowest"
	orgShowAll     = "all"
)

// orgQueryMax bounds what Find a repository matches on.
const orgQueryMax = 100

// orgView is what the person asked All repositories to show: Q, the text a
// repository's name contains (any case); Show, one of the orgShow…
// choices; Page, from 1.
type orgView struct {
	Q    string
	Show string
	Page int
}

// orgViewOf is the view the request's address asks for (?q=, ?show=,
// ?page=); anything not understood is the default (every repository, the
// first page).
func orgViewOf(q url.Values) orgView {
	v := orgView{Q: strings.TrimSpace(q.Get("q")), Show: q.Get("show"), Page: 1}
	if r := []rune(v.Q); len(r) > orgQueryMax {
		v.Q = string(r[:orgQueryMax])
	}
	if v.Show != orgShowNeeds && v.Show != orgShowSlowest {
		v.Show = orgShowAll
	}
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 1 && n <= orgReposMax {
		v.Page = n
	}
	return v
}

// Filtered reports whether the view leaves some repositories out.
func (v orgView) Filtered() bool {
	return v.Q != "" || (v.Show != "" && v.Show != orgShowAll)
}

// Query is the view's address query ("q=web&show=needs&page=2"), without
// the defaults; "" for the default view.
func (v orgView) Query() string {
	q := url.Values{}
	if v.Q != "" {
		q.Set("q", v.Q)
	}
	if v.Show != orgShowAll && v.Show != "" {
		q.Set("show", v.Show)
	}
	if v.Page > 1 {
		q.Set("page", strconv.Itoa(v.Page))
	}
	return q.Encode()
}

// href is the view's address on All repositories.
func (v orgView) href() string {
	if q := v.Query(); q != "" {
		return "/?" + q
	}
	return "/"
}

// PartHref is the view's address of the page's numbers alone (homePart),
// for htmx.
func (v orgView) PartHref() string {
	if q := v.Query(); q != "" {
		return "/home/part?" + q
	}
	return "/home/part"
}

// ShowChoices are the Show radio group's choices (the shared choices
// partial), the view's checked.
func (d orgData) ShowChoices() *uiChoices {
	on := func(key string) bool { return key == d.View.Show || (d.View.Show == "" && key == orgShowAll) }
	return &uiChoices{Name: "show", Label: "Show", Items: []uiChoice{
		{Value: orgShowNeeds, Title: "Needs you", On: on(orgShowNeeds)},
		{Value: orgShowSlowest, Title: "Slowest", On: on(orgShowSlowest)},
		{Value: orgShowAll, Title: "All", On: on(orgShowAll)}}}
}

// matches reports whether r is in view v (the page aside).
func (v orgView) matches(r orgRow) bool {
	if v.Q != "" && !strings.Contains(strings.ToLower(r.Name), strings.ToLower(v.Q)) {
		return false
	}
	switch v.Show {
	case orgShowNeeds:
		return orgNeedsOf(r) > 0
	case orgShowSlowest:
		return r.mergeHours > 0 || r.waitSecs > 0
	}
	return true
}

// orgPick cuts d's groups to view v's page: the repositories that match, in
// the groups' order and each group's (slowest first), orgPageSize at a
// time, each group on the page keeping its heading. A page past the last
// shows the last.
func orgPick(d *orgData, v orgView) {
	type at struct{ g, r int }
	var list []at
	totals := make([]int, len(d.Groups))
	d.All = 0
	for gi, g := range d.Groups {
		d.All += len(g.Rows)
		for ri, r := range g.Rows {
			if v.matches(r) {
				list = append(list, at{gi, ri})
				totals[gi]++
			}
		}
	}
	d.Total = len(list)
	last := max(1, (d.Total+orgPageSize-1)/orgPageSize)
	v.Page = min(max(v.Page, 1), last)
	d.View = v
	from := (v.Page - 1) * orgPageSize
	list = list[from:min(from+orgPageSize, d.Total)]
	d.Shown = len(list)
	on := make([][]orgRow, len(d.Groups))
	for _, x := range list {
		on[x.g] = append(on[x.g], d.Groups[x.g].Rows[x.r])
	}
	var groups []orgGroup
	for gi, g := range d.Groups {
		if len(on[gi]) == 0 {
			continue
		}
		g.Rows, g.Total = on[gi], totals[gi]
		groups = append(groups, g)
	}
	for i := range groups {
		// What the person searched or picked is never behind a click.
		groups[i].Open = groups[i].Open || v.Filtered() || len(groups) == 1
	}
	d.Groups = groups
	d.Prev, d.Next = nil, nil
	if v.Page > 1 {
		p := v
		p.Page--
		d.Prev = &orgLink{Text: "Previous " + strconv.Itoa(orgPageSize), Href: p.href(), Get: p.PartHref()}
	}
	if v.Page < last {
		n := v
		n.Page++
		d.Next = &orgLink{Text: "Next " + strconv.Itoa(min(orgPageSize, d.Total-from-orgPageSize)), Href: n.href(), Get: n.PartHref()}
	}
}

// inWorkspaces makes the page Your workspaces when owners, the person's
// workspaces, are more than one: every group is named, and those with no
// repository are Bare (on the first page, when the view doesn't leave them
// out).
func (d *orgData) inWorkspaces(owners []crumb) {
	if len(owners) < 2 {
		return
	}
	d.Several = true
	for _, o := range owners {
		if !slices.ContainsFunc(d.places, func(p crumb) bool { return p.Link == o.Link }) {
			if d.View.Page <= 1 && (d.View.Show == "" || d.View.Show == orgShowAll) && strings.Contains(strings.ToLower(o.Text), strings.ToLower(d.View.Q)) {
				d.Bare = append(d.Bare, o)
			}
			continue
		}
		for i := range d.Groups {
			if g := &d.Groups[i]; g.Plain { // the only one with repositories
				g.Plain, g.Name, g.Link = false, o.Text, o.Link
			}
		}
	}
}

// orgShowFrom is from how many repositories Your workspaces offers Show:
// with fewer, everything is in sight.
const orgShowFrom = 10

// ShowPicks reports whether Your workspaces offers Show.
func (d orgData) ShowPicks() bool {
	return d.All > orgShowFrom || (d.View.Show != "" && d.View.Show != orgShowAll)
}

// Showing is the line under the list: "Showing 25 of 312", "Showing 26–50
// of 312" on a later page; "" when every repository is on the page and
// nothing is left out.
func (d orgData) Showing() string {
	if d.View.Page == 0 || (d.Total <= d.Shown && !d.View.Filtered()) {
		return ""
	}
	if d.View.Page > 1 && d.Shown > 1 {
		from := (d.View.Page-1)*orgPageSize + 1
		return "Showing " + strconv.Itoa(from) + "–" + strconv.Itoa(from+d.Shown-1) + " of " + strconv.Itoa(d.Total)
	}
	if d.View.Page > 1 && d.Shown == 1 {
		return "Showing " + strconv.Itoa(d.Total) + " of " + strconv.Itoa(d.Total)
	}
	return "Showing " + strconv.Itoa(d.Shown) + " of " + strconv.Itoa(d.Total)
}

// Empty is what the list says when no repository matches the view, with
// the way back to every repository; nil when some do.
func (d orgData) Empty() *uiEmpty {
	if d.View.Page == 0 || d.Total > 0 { // not cut to a page (orgPick), or some match
		return nil
	}
	e := &uiEmpty{Action: &uiAction{Label: "Show all repositories", Href: "/"}}
	switch {
	case d.View.Show == orgShowNeeds && d.View.Q == "":
		e.Text = "Nothing needs you in any repository."
	case d.View.Show == orgShowNeeds:
		e.Text = "Nothing needs you in the repositories named like “" + d.View.Q + "”."
	case d.View.Show == orgShowSlowest && d.View.Q == "":
		e.Text = "No times to merge yet. They show once agents' pull requests merge."
	case d.View.Show == orgShowSlowest:
		e.Text = "No times to merge yet in the repositories named like “" + d.View.Q + "”."
	case d.View.Q != "":
		e.Text = "No repository's name has “" + d.View.Q + "” in it."
	default:
		e.Text = "No repositories to show yet."
		e.Action = nil
	}
	return e
}

// MoreSummary is the summary line of the closed More fold at the bottom
// of All repositories (#3002; ui design, "Layout (amendment,
// 2026-11-20)", pattern 6): it names what the fold holds, with the number
// of suggestions when there are some.
func (d orgData) MoreSummary() string {
	var parts []string
	switch st := d.Stats; {
	case st.NoDatabase || st.Failed != "":
		parts = append(parts, "Wait times and suggestions")
	default:
		todo := "What to change"
		if st.Count > 0 {
			todo += " (" + strconv.Itoa(st.Count) + ")"
		}
		parts = append(parts, todo, "Where the time went")
		if !st.NoData {
			parts = append(parts, "Wasted work")
		}
	}
	if d.Usage != nil {
		parts = append(parts, "How usage is counted")
	}
	return strings.Join(parts, " · ")
}

// orgAnswer is the plain answer card at the top of All repositories (ui
// design, mockup Home.dc.html): Lead (bold) and Rest are its sentences,
// Still the line while some repositories haven't answered, OpenRepo and
// OpenLink the one filled button (empty when nothing needs anyone).
type orgAnswer struct {
	Lead, Rest, Still  string
	OpenRepo, OpenLink string
	// Need is how many repositories need the person.
	Need int
}

// orgNeedsOf is what one row's Needs you counts: what Today lists for the
// repository (pull requests waiting for a person, tests failing on main,
// held tasks, Setup steps, the person's unconfirmed Looser changes), plus
// its conflicts and its security alerts, one thing each (the person's own
// view: withAlerts counts none the person may not see). A row that counts
// Today's own lines (listed) has both in them already.
func orgNeedsOf(r orgRow) int {
	n := r.needs + r.looserN
	if !r.listed {
		n += findingsCount(r)
	}
	return n
}

// orgNeedsCell is the "Needs you" cell: the count, "—" when nothing needs
// anyone or the repository has no numbers yet.
func orgNeedsCell(r orgRow) string {
	if n := orgNeedsOf(r); n > 0 {
		return strconv.Itoa(n)
	}
	return goingNone
}

// orgAnswerFor words the answer from the rows on the page, in table order:
// how many repositories need the person and the one with the most. While
// some repositories haven't answered it says "at least" or "—" rather than
// a count that looks real.
func orgAnswerFor(d orgData, rows []orgRow) orgAnswer {
	var a orgAnswer
	var first orgRow
	n, most := 0, 0
	for _, r := range rows {
		if k := orgNeedsOf(r); k > 0 {
			n++
			if k > most {
				first, most = r, k
			}
		}
	}
	a.Need = n
	repos := func(n int) string {
		if n == 1 {
			return "1 repository needs you"
		}
		return strconv.Itoa(n) + " repositories need you"
	}
	switch {
	case n == 0 && d.Loading > 0:
		a.Lead = "Nothing needs you so far"
	case n == 0:
		a.Lead = "Nothing needs you"
	case d.Loading > 0:
		a.Lead = "At least " + repos(n)
	default:
		a.Lead = repos(n)
	}
	if d.Loading > 0 {
		a.Still = "Still getting numbers…"
	}
	if n > 0 {
		a.OpenRepo, a.OpenLink = first.Name, first.Link
		if first.setupTodo > 0 {
			a.OpenLink = first.SetupLink
		}
		a.Rest = first.Name + ": " + plural(most, "thing", "things") + "."
		if n == 1 && d.Loading == 0 {
			a.Rest += " The others run fine."
		}
	}
	return a
}

// A workspace's Home (docs/design/workspace, "Screens"; mockup
// Workspace.dc.html; #233): what needs the person, its repositories as
// cards under their projects, and the week. Everything comes from what All
// repositories and Today read, for the repositories the person can see.

// workspaceNeedsMax is how many "Needs you" lines show before "N more".
const workspaceNeedsMax = 3

// workspaceHome is a workspace's Home.
type workspaceHome struct {
	Answer string
	// Loading says some numbers are still being read; Refresh is in how many
	// seconds the page asks again (0: it doesn't), at Part.
	Loading string
	Refresh int
	Part    string
	// Limits are its lines at 80% or more of a cap this server sets.
	Limits []string
	// Caps are its lines about the monthly cap.
	Caps []*uiNotice
	// Needs are the first workspaceNeedsMax lines, More the others; NeedsN
	// counts them all.
	Needs, More []uiRow
	NeedsN      int
	Groups      []workspaceGroup
	// ByRole are the repositories the person sees only through their role
	// here, ByRoleMore how many more there are and ByRoleWhat what that shows.
	ByRole     []byRoleRepo
	ByRoleMore int
	ByRoleWhat string
	// Projects is how many groups there are.
	Projects int
	// Swap puts Home in the place of the one on the page.
	Swap bool
	// Note is a project page's line under its answer.
	Note string
	// Week is "This week"; nil without stored numbers.
	Week []weekTile
	// Showing, Prev and Next page a workspace with many repositories.
	Showing    string
	Prev, Next *orgLink
}

// workspaceGroup is a project with its repositories, or those in none. The
// last one also has the rows that make a group and a workspace.
type workspaceGroup struct {
	Name, Href string // Href is the project's page; "" for those in none
	Empty      string
	Rows       []ui.Row
}

// byRoleRepo is a repository someone sees only through their role in the
// workspace (reposByRole): its name, its numbers and the titles of its tasks,
// with no link and nothing of its code.
type byRoleRepo struct {
	Name, Line string
	Tasks      []string
	More       int // tasks not listed
}

const (
	roleReposShown = 60
	roleTasksShown = 5
	roleReposWhat  = "Your role here shows their names, numbers and task titles, never their code. To open one, ask its admin on its code host for access."
)

// fillByRole adds to h the repositories only the person's role shows (names),
// from what is saved: no read of a code host.
func fillByRole(ctx context.Context, s *Server, h *workspaceHome, names []string) {
	if len(names) == 0 {
		return
	}
	h.ByRoleWhat, h.ByRoleMore = roleReposWhat, max(len(names)-roleReposShown, 0)
	names = names[:min(len(names), roleReposShown)]
	week := workspaceWeekOf(ctx, s, names)
	now := s.Now()
	for _, name := range names {
		x := byRoleRepo{Name: name}
		var line []string
		if m, ok := week.repos[strings.ToLower(name)]; ok {
			line = append(line, strconv.Itoa(m.merged)+" merged in the last 7 days")
		}
		if k, ok := s.orgLast.get(name, now); ok && k.row.agents > 0 {
			line = append(line, plural(k.row.agents, "agent", "agents")+" working")
		}
		if s.Router != nil {
			tasks := s.Router.CachedTasks(name)
			if len(tasks) > 0 {
				line = append(line, plural(len(tasks), "task", "tasks")+" ready")
			}
			for _, t := range tasks[:min(len(tasks), roleTasksShown)] {
				x.Tasks = append(x.Tasks, strings.TrimSpace(t.Ref+" "+t.Title))
			}
			x.More = len(tasks) - len(x.Tasks)
		}
		x.Line = "No numbers yet."
		if len(line) > 0 {
			x.Line = strings.Join(line, " · ")
		}
		h.ByRole = append(h.ByRole, x)
	}
}

// byRoleAt is reposByRole for the page at sp: a project's own ones on its
// page.
func byRoleAt(ctx context.Context, s *Server, r *http.Request, c *levelCall, repos []string, sp levelSpot) []string {
	names := reposByRole(ctx, s, r, c, repos)
	if sp.project == "" || len(names) == 0 {
		return names
	}
	pdb, ok := projectsStoreOf(c.db)
	if !ok {
		return nil
	}
	list, err := pdb.ProjectRepos(ctx, c.ref.ID)
	if err != nil {
		s.Log.Warn("project page: couldn't read the project's repositories", "project", c.ref.ID, "err", err)
		return nil
	}
	in := map[string]bool{}
	for _, sr := range list {
		in[strings.ToLower(sr.Name)] = true
	}
	return slices.DeleteFunc(names, func(name string) bool { return !in[strings.ToLower(name)] })
}

// fillWorkspaceHome fills v's Home for c's workspace at sp, of repos (those
// the person can see).
func fillWorkspaceHome(ctx context.Context, s *Server, r *http.Request, v *levelPage, c *levelCall, repos []string, sp levelSpot) {
	h := &workspaceHome{Part: sp.base()}
	v.Home = h
	if sp.project == "" {
		defer func() { workspaceHomeRows(ctx, s, r, v) }()
	}
	byRole := byRoleAt(ctx, s, r, c, repos, sp)
	fillByRole(ctx, s, h, byRole)
	if len(repos) == 0 {
		h.Answer = "No repositories here yet."
		if len(byRole) > 0 {
			h.Answer = plural(len(byRole), "repository", "repositories") + ". You see them through your role here."
		}
		return
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(8*time.Second))
	defer cancel()
	page := orgViewOf(url.Values{"page": r.URL.Query()["page"]})
	rows := s.homeRowsFor(r)
	o := orgViewData(ctx, s, r, repos, page, rows.build)
	h.Limits, h.Caps = o.Limits, o.Caps
	h.Answer = workspaceAnswer(o)
	h.Loading, h.Refresh = o.LoadingText, o.Refresh
	if rows.updating.Load() > 0 && h.Refresh == 0 {
		h.Refresh = orgRefreshAfter
	}
	if o.View.Page > 1 {
		h.Part += "?" + o.View.Query()
	}
	needs := o.NeedsRows(append(slices.Clone(o.NeedsYou), o.NeedsMore...))
	h.Needs = needs[:min(len(needs), workspaceNeedsMax)]
	h.More, h.NeedsN = needs[len(h.Needs):], len(needs)
	h.Showing = o.Showing()
	turn := func(l *orgLink) *orgLink {
		if l == nil {
			return nil
		}
		_, q, _ := strings.Cut(l.Href, "?")
		to := sp.base()
		if q != "" {
			to += "?" + q
		}
		return &orgLink{Text: l.Text, Href: to}
	}
	h.Prev, h.Next = turn(o.Prev), turn(o.Next)

	week := workspaceWeekOf(ctx, s, repos)
	h.Week = week.tiles
	cards := map[string]ui.Row{}
	var order []string
	for _, g := range o.Groups {
		list := slices.Clone(g.Rows)
		slices.SortStableFunc(list, func(a, b orgRow) int {
			if a.red != b.red {
				return map[bool]int{true: -1, false: 1}[a.red]
			}
			return orgNeedsOf(b) - orgNeedsOf(a)
		})
		for _, row := range list {
			k := strings.ToLower(row.Name)
			order = append(order, k)
			cards[k] = workspaceRepoRow(row, week)
		}
	}
	add := func(g workspaceGroup, has func(string) bool) {
		for _, k := range order {
			if card, ok := cards[k]; ok && has(k) {
				g.Rows = append(g.Rows, card)
				delete(cards, k)
			}
		}
		if len(g.Rows) > 0 {
			h.Groups = append(h.Groups, g)
		}
	}
	if sp.project != "" {
		// A project's page: its own repositories, in one group.
		add(workspaceGroup{Name: "Repositories"}, func(string) bool { return true })
		return
	}
	projects := s.buildProjectsView(ctx, r, c, false, v.Owner, nil)
	for _, p := range projects.Groups {
		if p.ID == "" {
			continue // those in none come last, below
		}
		in := map[string]bool{}
		for _, repo := range p.Repos {
			in[strings.ToLower(repo.Name)] = true
		}
		add(workspaceGroup{Name: p.Name, Href: sp.base() + "/p/" + p.ID}, func(k string) bool { return in[k] })
	}
	h.Projects = len(h.Groups)
	add(workspaceGroup{Name: otherRepos(h.Projects)}, func(string) bool { return true })
}

// workspaceHomeRows adds, after the repositories, the rows that group them and make a
// workspace, for whoever may.
func workspaceHomeRows(ctx context.Context, s *Server, r *http.Request, v *levelPage) {
	h := v.Home
	var rows []ui.Row
	for _, sec := range workspaceRows(ctx, s, r, v, featurelist.Home) {
		rows = append(rows, sec.Rows...)
	}
	rows = slices.DeleteFunc(rows, func(row ui.Row) bool {
		return row.ID == "feature-group" && !v.CanGroup && h.Projects == 0 || row.ID == "feature-several" && !severalShown(ctx, s, v) || row.ID == "feature-newws" && s.Auth != nil && s.user(r) == ""
	})
	last := len(h.Groups) - 1
	if last < 0 || h.Groups[last].Href != "" {
		g := workspaceGroup{Name: "Groups and workspaces"} // every repository is in a group
		if len(h.Groups) == 0 {
			g.Name = otherRepos(0)
			g.Empty = "No repositories here yet. They come in by themselves once an account is connected."
		}
		h.Groups, last = append(h.Groups, g), last+1
	}
	h.Groups[last].Rows = append(h.Groups[last].Rows, rows...)
}

// projectNoSettingsText is what a project's page says about its rules.
const projectNoSettingsText = "A group puts repositories together. Their rules come from the workspace and each repository."

// projectHead is what a project's page offers its workspace's members
// (#656): Add repositories, a checklist of the workspace's repositories
// not in it yet, and Rename and Delete. Every form posts to the Projects
// tab's address, through its checks and previews (projects_page.go).
type projectHead struct {
	ID, Name, Post string
	Pick           pickList
	// CanAdd: some repository the person sees isn't in the project yet.
	CanAdd bool
}

// fillProjectHome makes v's Home (fillWorkspaceHome, with the project's
// repositories, repos) a project's page: what it says when it shows no
// repository, and for the workspace's admins Add repositories, Rename and
// Delete. It sets no setting and shows none: a project holds none (#326).
func fillProjectHome(ctx context.Context, s *Server, r *http.Request, v *levelPage, c *levelCall, repos []string) {
	h := v.Home
	h.Note = projectNoSettingsText
	if len(repos) == 0 && len(h.ByRole) == 0 {
		h.Answer = "No repository is in " + c.project.Name + " yet."
		if _, total, _ := s.projectRepos(ctx, r, c); total > 0 {
			// Repositories this person can't see aren't an empty project.
			h.Answer = "This group's repositories aren't shown to you. Ask an admin of the workspace for access."
		} else if v.CanGroup {
			h.Answer += " Add repositories to it here."
		}
	}
	if !v.CanGroup {
		return
	}
	pv := s.buildProjectsView(ctx, r, c, true, v.Owner, nil)
	if pv.Problem != "" {
		return
	}
	head := &projectHead{ID: c.project.ID, Name: c.project.Name, Post: pv.Post, Pick: pv.PickFor(c.project.ID)}
	head.CanAdd = slices.ContainsFunc(pv.Pick, func(p projPick) bool { return !strings.EqualFold(p.In, c.project.ID) })
	v.ProjectHead = head
}

// workspaceAnswer opens Home: how many repositories there are, and how many
// need the person.
func workspaceAnswer(o orgData) string {
	all := plural(o.All, "repository", "repositories") + ". "
	need := plural(o.Needs, "thing needs", "things need") + " you."
	switch {
	case o.Needs == 0 && o.Loading > 0:
		return all + "Nothing needs you so far."
	case o.Needs == 0:
		return all + "Nothing needs you."
	case o.Loading > 0:
		need = "At least " + need
	}
	return all + need
}

// workspaceRepoRow is a repository's row, with its merges from week.
func workspaceRepoRow(row orgRow, week workspaceWeek) ui.Row {
	x := wspages.Repo{Name: row.Name, Href: row.Link, Known: row.hasData, Red: row.red, Needs: orgNeedsOf(row), Agents: row.agents, Merged: -1}
	x.Setup = wspages.SetupButton{Page: setupAt(row.Name), Panel: repoPath(row.Name) + "/panel/setup", Left: -1}
	if row.hasData && !row.setupUnread {
		x.Setup.Left = row.setupTodo
	}
	switch {
	case row.red:
		x.State = goingRed
	case row.Going != goingOK:
		x.State = row.Going
	}
	if m, ok := week.repos[strings.ToLower(row.Name)]; ok && row.stats.has {
		x.Merged = m.merged
	}
	return x.Row()
}

// workspaceWeek is the last 7 days of a workspace's repositories, each
// (lower case) and together.
type workspaceWeek struct {
	repos map[string]workspaceMerged
	tiles []weekTile
}

type workspaceMerged struct {
	merged int
	days   []float64
}

// workspaceWeekOf reads the week of repos from the stored numbers only, and
// counts it as Today and the Report do (stats.Headline over the same days),
// so a repository shows the same number on each; nothing without them.
func workspaceWeekOf(ctx context.Context, s *Server, repos []string) workspaceWeek {
	w := workspaceWeek{repos: map[string]workspaceMerged{}}
	x := s.statsStore()
	if x == nil {
		return w
	}
	from, to := statsPeriod(weekDays, s.Now())
	end := to.AddDate(0, 0, 1)
	rows, err := x.StatsPulls(ctx, repos, from, to)
	if err != nil {
		s.Log.Warn("workspace home: couldn't read the week", "err", err)
		return w
	}
	pulls := headlinePulls(rows)
	each := map[string][]stats.Pull{}
	for _, p := range pulls {
		each[strings.ToLower(p.Repo)] = append(each[strings.ToLower(p.Repo)], p)
	}
	for _, repo := range repos {
		k := strings.ToLower(repo)
		m := workspaceMerged{merged: stats.Headline(stats.HeadlineInput{Pulls: each[k]}, from, end).This.Merged, days: make([]float64, weekDays)}
		for i := range m.days {
			day := from.AddDate(0, 0, i)
			m.days[i] = float64(stats.Headline(stats.HeadlineInput{Pulls: each[k]}, day, day.AddDate(0, 0, 1)).This.Merged)
		}
		w.repos[k] = m
	}
	all := stats.Headline(stats.HeadlineInput{Pulls: pulls}, from, end).This
	w.tiles = []weekTile{{Num: strconv.Itoa(all.Merged), Label: "merged"}}
	if all.Merged > 0 {
		w.tiles = append(w.tiles, weekTile{Num: stats.Duration(all.ReadyMedian), Label: "from start to merged"})
	}
	// Each repository's tests on main are read on their own, so only for as
	// many as one page shows.
	if s.Events != nil && len(repos) <= orgPageSize {
		green := 0.0
		for _, repo := range repos {
			in := stats.HeadlineInput{Episodes: mainEpisodes(ctx, s, repo, from)}
			green += stats.Headline(in, from, end).This.MainGreen
		}
		w.tiles = append(w.tiles, weekTile{Num: strconv.Itoa(int(100*green/float64(len(repos)))) + "%", Label: "of the time main was green"})
	}
	return w
}
