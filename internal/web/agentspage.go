package web

import (
	"cmp"
	"context"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/tierread"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The Agents page (docs/design/lean, "Pages"): who works here, and how much
// may they do? A row for each job, limit and way to start, each opening its
// side panel. What the rows say is worked out in internal/web/agentspage;
// this file reads the saved facts, draws the panels that list agents and
// connections, and gives an agent its job in the save that turns it on.

// agentsPath is a repository's Agents page; agentsAt is it with panel id open.
func agentsPath(repo string) string   { return repoPath(repo) + "/agents" }
func agentsAt(repo, id string) string { return agentsPath(repo) + "?open=" + id }

// agentsPageView is the page, and what its panels list.
type agentsPageView struct {
	Head     ui.PageHead
	Sections []ui.Features
	// Differs says which workspace defaults this repository changes.
	Differs *repoDiffers
	// First is the one thing there is to do while no agent is connected.
	First *ui.Action
	// Now is who works now, with the button to add an agent; Working are the
	// rows of who works on what (from Today's saved cards).
	Now     agentspage.Now
	Working []uiRow
	// OffJobs are the jobs that are off, folded under OffTitle.
	OffJobs  ui.Features
	OffTitle string
	// Nobody is said over the rows while no connection can start an agent,
	// with the one press that helps.
	Nobody *ui.Notice
	// Of is the feature whose agents and connections are listed.
	Of string
	// Launchers are the connections in force, with their roles.
	Launchers []launcher.Launcher
	Facts     agentspage.Facts
	// Parts is where each #part of the page as it was before leads, for app.js.
	Parts string
	// Posted: a form of the page as it was before, sent without script, is
	// answered with the block it came from.
	Posted bool
}

// agentsPage is GET /r/{owner}/{name}/agents.
func (s *Server) agentsPage(w http.ResponseWriter, r *http.Request) {
	if repo, ok := s.pathRepo(w, r); ok {
		// A page opened before the lean pages posts without script and comes
		// back with ?usage=saved: it gets its line with Undo.
		s.renderAgents(w, r, repo, usageStateOf(r, nil))
	}
}

// teamMovedCookie names, for 10 seconds, the address teamMoved sent the browser
// to.
const teamMovedCookie = "mergepace_team_moved"

// teamMoved is GET /r/{owner}/{name}/team, the page's address before: it
// sends the browser on with the query, and the browser keeps the #part.
func (s *Server) teamMoved(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	to := agentsPath(repo)
	if q := r.URL.RawQuery; q != "" {
		to += "?" + q
	}
	// The version before this one sends /agents here. While copies of both
	// run, a browser sent on moments ago can come back: it gets the page.
	if c, err := r.Cookie(teamMovedCookie); err == nil && c.Value == shortHash(to) {
		if at, err := url.ParseRequestURI(to); err == nil {
			page := r.Clone(r.Context())
			page.URL, page.RequestURI = at, to
			s.agentsPage(w, page)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: teamMovedCookie, Value: shortHash(to), Path: "/", MaxAge: 10, HttpOnly: true, Secure: s.Auth != nil && s.Auth.Secure(), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, to, http.StatusFound)
}

// agentsOpen is the panel an address of the page asks for: ?open=, or what a
// link from before says (?add=, ?where=, ?team=), or a pick of the ready-made
// team (?answer=), "" for none.
func agentsOpen(r *http.Request) string {
	q := r.URL.Query()
	switch id := q.Get("open"); {
	case id == "paused-agents" || id == "older-agents":
		return agentspage.Builders
	case id != "":
		return id
	}
	if st, _ := r.Context().Value(routineStateKey{}).(*routineState); st != nil {
		return agentspage.Add
	}
	for _, k := range []string{"add", "agent", "how", "where", "role", "slots", "tier", "ci_agent", setUpAgainQuery} {
		if q.Has(k) {
			return agentspage.Add
		}
	}
	if q.Has("team") || q.Has("answer") {
		return agentspage.ReadyMade
	}
	return ""
}

// agentsBaseKey carries what a press left for the panel the page is drawn
// with: a key just made, what a form answers.
type agentsBaseKey struct{}

// drawAgents draws the page, with d's notices and panel open (none for "").
func drawAgents(s *Server, w http.ResponseWriter, r *http.Request, d pageData, open string) {
	look := agentsLook(s, r, d.Repo, "")
	v := look.AgentsPage
	v.Head = ui.PageHead{Title: "Agents", Line: "Who works here, and how much may they do?"}
	v.Posted = d.Usage != nil
	v.Parts = agentspage.PartLinks(agentsPath(d.Repo), v.Launchers)
	d.AgentsPage = v
	d.Add.Made, _ = r.Context().Value(madeSecretKey{}).(*madeSecret)
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	v.fillNow(s, r, d.Repo)
	if v.Facts.Nobody() && look.AgentsErr == "" && look.AgentsStarting == 0 {
		v.First = &ui.Action{Label: "Connect an agent", Href: agentsAt(d.Repo, agentspage.Add), Get: repoPath(d.Repo) + "/panel/" + agentspage.Add, Target: "#panel", Primary: true}
		// The settings stay below it, folded, so limits can be set first.
		s.agentsRows(ctx, r, d.Repo, v)
	} else {
		v.Facts.NoReview = noReviewer(ctx, s, d.Repo, v)
		s.agentsRows(ctx, r, d.Repo, v)
		v.Nobody = nobodyStarts(v.Facts.Ready, repoPath(d.Repo), s.canEdit(ctx, r, d.Repo))
		if v.Nobody != nil && v.Nobody.Action.Href != "" {
			a := v.Nobody.Action
			a.Get, a.Target = repoPath(d.Repo)+"/panel/"+strings.TrimPrefix(a.Href, agentsAt(d.Repo, "")), "#panel"
		}
	}
	if d.Error == "" {
		d.Error = look.AgentsErr
	}
	at := r.Clone(context.WithValue(r.Context(), agentsBaseKey{}, d))
	at.Method = http.MethodGet
	at.URL.Path = agentsPath(d.Repo)
	q := at.URL.Query()
	q.Set("open", open)
	at.URL.RawQuery = q.Encode()
	err := d.Error
	d.Error = "" // a page with a problem to say still opens its panel
	d = s.connectPage(at, d)
	d.Error = err
	s.render(w, "agents", "layout.html", d)
}

// agentsRows fills the page's sections.
func (s *Server) agentsRows(ctx context.Context, r *http.Request, repo string, v *agentsPageView) {
	sp := panelSpot{repo: repo, base: repoPath(repo)}
	vals := readPanelValues(ctx, s, r, sp)
	v.Facts.Keys = len(s.withTokenList(r, pageData{Repo: repo, Tab: tabAgents, TokensOn: s.Tokens != nil && s.Router != nil, Repos: []string{repo}}).TokenList)
	v.Facts.Used = agentsUsed(ctx, s, r, repo)
	if s.Router != nil {
		if e, has := s.liveEntryFor(r, repo); has && !e.unreadable && !e.d.Status.TargetUnknown && e.d.Status.Target < e.d.Most {
			v.Facts.Now, v.Facts.Fewer = e.d.Status.Target, agentspage.Fewer(e.d.Status.Target, e.d.Most, e.d.Status.PaceReason)
		}
	}
	v.Differs = s.repoDiffersOf(ctx, repo, teamSettings())
	for _, sec := range featurelist.Sections(featurelist.Agents) {
		sec.Features = slices.DeleteFunc(sec.Features, func(f featurelist.Feature) bool { return !panelOffered(ctx, s, sp, f) })
		rows := panels.Rows(sec, vals, sp.at(sec.Features[0]))
		for i, f := range sec.Features {
			v.Facts.Say(f.ID, &rows.Rows[i])
			didRow(vals, f, &rows.Rows[i])
		}
		rows = v.foldOffJobs(sec.Features, rows)
		v.Sections = append(v.Sections, rows)
	}
	v.OffTitle = agentspage.OffJobs(len(v.OffJobs.Rows))
	v.OffJobs.ID, v.OffJobs.Title = "offjobs", "Jobs that are off"
}

// foldOffJobs moves the jobs that are off out of rows into the fold.
func (v *agentsPageView) foldOffJobs(fs []featurelist.Feature, rows ui.Features) ui.Features {
	var keep []ui.Row
	for i, row := range rows.Rows {
		if agentspage.IsOff(fs[i].ID, row.Value) {
			v.OffJobs.Rows = append(v.OffJobs.Rows, row)
		} else {
			keep = append(keep, row)
		}
	}
	rows.Rows = keep
	return rows
}

// fillNow sets the first block from the saved Today cards (the same agents
// Today counts), never waiting for the code host.
func (v *agentsPageView) fillNow(s *Server, r *http.Request, repo string) {
	in := agentspage.NowIn{Read: v.Facts.Read, Connected: v.Facts.Connected, Paused: v.Facts.Paused}
	if live := s.liveFirstPaint(r, repo); live != nil {
		in.Agents, in.Last, in.LastAgo = live.Status.Agents, live.LastAgent, live.LastAgo
		v.Working = live.WorkingRows()
	}
	v.Now = in.Block()
}

// agentsUsed is what repo's agents used in the last 7 days, for those who may
// see it.
func agentsUsed(ctx context.Context, s *Server, r *http.Request, repo string) string {
	if may, _, _ := s.pageAccess(ctx, r, repo, false); !s.teamUsageShown(r, repo, may) {
		return ""
	}
	_, _, used := s.budgetPicks(ctx, repo)
	return used
}

// agentsLook reads repo's agents and connections, for the page (of "") or for
// feature of's panel.
func agentsLook(s *Server, r *http.Request, repo, of string) pageData {
	d := pageData{Repo: repo, Tab: tabAgents, Admin: s.serverAdmin(r)}
	s.agentsListData(r, &d, of == agentspage.Builders)
	v := &agentsPageView{Of: of}
	v.Launchers, v.Facts.Read = s.teamLaunchers(r.Context(), repo)
	for _, in := range s.inheritedLaunchers(r.Context(), repo) {
		v.Launchers = append(v.Launchers, in.l)
	}
	// Has is what a start finds: a job Mergepace starts agents for needs a
	// connection that starts it, and an agent seen before does nothing for it.
	// Builders and reviewers also come by themselves.
	v.Facts.Ready = agentspage.ReadyOf(v.Launchers, v.Facts.Read && s.Launch.Store != nil)
	v.Facts.Working, v.Facts.NoNews, v.Facts.Has = map[launcher.Role]int{}, map[launcher.Role]int{}, map[launcher.Role]bool{}
	v.Facts.Starts, v.Facts.Waits = map[launcher.Role]bool{}, map[launcher.Role]bool{}
	for _, l := range v.Launchers {
		v.Facts.Connected++
		if l.Paused {
			v.Facts.Paused++
		}
		for _, role := range l.Serves() {
			if agentspage.Starts(l, role) {
				v.Facts.Has[role], v.Facts.Starts[role] = true, true
			}
			v.Facts.Waits[role] = v.Facts.Waits[role] || l.Paused
		}
	}
	for _, a := range d.AgentRows {
		switch role := launcher.Role(cmp.Or(a.RoleWord(), string(launcher.RoleBuilder))); {
		case a.IsLauncher && a.StatusClass() == "bad":
			v.Facts.Stopped++
		case a.IsLauncher || a.Older || !role.Valid():
		default:
			v.Facts.Seen = true
			if role == launcher.RoleBuilder || role == launcher.RoleReviewer {
				v.Facts.Has[role] = v.Facts.Has[role] || !a.Paused
			}
			switch a.Status {
			case statusWorking:
				v.Facts.Working[role] += max(1, a.Runs)
			case statusNoNews:
				v.Facts.NoNews[role] += max(1, a.Runs)
			}
		}
	}
	v.Facts.Ready.ByHand = v.Facts.Seen
	d.AgentsPage = v
	return d
}

// nobodyStarts is said on a page of the repository at base while no connection
// can start an agent, nil while one can. admin: the viewer may resume one.
func nobodyStarts(r agentspage.Ready, base string, admin bool) *ui.Notice {
	if !r.Nobody() {
		return nil
	}
	return &ui.Notice{Tone: ui.ToneWarn, Text: r.Title() + ". " + r.Line(), Action: r.Action(base, admin)}
}

// readyFor is whether Mergepace can start an agent in repo, from its
// connections and those of its workspace, never waiting for the code host.
func (s *Server) readyFor(ctx context.Context, repo string) agentspage.Ready {
	ctx, cancel := context.WithTimeout(withKeptHost(keptIDsOnly(ctx)), pageWait(heldSaveWait))
	defer cancel()
	ls, ok := s.teamLaunchers(ctx, repo)
	for _, in := range s.inheritedLaunchers(ctx, repo) {
		ls = append(ls, in.l)
	}
	return agentspage.ReadyOf(ls, ok && s.Launch.Store != nil)
}

// noReviewer is why no code change can merge in repo while its rules ask for
// an agent's review and v's agents and connections give none, "" otherwise.
func noReviewer(ctx context.Context, s *Server, repo string, v *agentsPageView) string {
	policy, err := s.policyChecked(ctx, repo)
	if mode, known := s.modeShown(ctx, repo); err != nil || known && mode == settings.ModeWatch {
		return "" // Watch only holds nothing
	}
	return v.Facts.Ready.Reviews(asksReviewer(policy), v.Launchers, v.Facts.Has[launcher.RoleReviewer])
}

// ListAgents are the agents the open panel lists: those that do its job, the
// ones at work first, and every agent of no other job under Builders.
func (d pageData) ListAgents() []agentRow {
	return d.listAgents(func(a agentRow) bool { return !a.Older && !a.Past })
}

// ListOlder are those that haven't been seen for a while, except the
// finished sessions, which ListPast lists.
func (d pageData) ListOlder() []agentRow {
	return d.listAgents(func(a agentRow) bool { return a.Older && !a.Past })
}

// ListPast are the finished connector sessions (agentPast), listed apart
// under "Past sessions".
func (d pageData) ListPast() []agentRow {
	return d.listAgents(func(a agentRow) bool { return a.Past })
}

func (d pageData) listAgents(keep func(agentRow) bool) []agentRow {
	of, ok := agentspage.Job(d.AgentsPage.Of)
	if !ok {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(d.AgentRows), func(a agentRow) bool {
		role := launcher.Role(a.RoleWord())
		if !role.Valid() {
			role = launcher.RoleBuilder
		}
		return a.IsLauncher || role != of || !keep(a)
	})
}

// ListConnections are the connections the open panel lists: all of them under
// Connections, else those that start its job.
func (d pageData) ListConnections() []agentRow {
	of, job := agentspage.Job(d.AgentsPage.Of)
	return slices.DeleteFunc(slices.Clone(d.AgentRows), func(a agentRow) bool {
		return !a.IsLauncher || job && !slices.ContainsFunc(d.AgentsPage.Launchers, func(l launcher.Launcher) bool { return l.ID == a.Name && l.ServesRole(of) })
	})
}

// agentsPanel fills p, the panel of a feature of the Agents page, with what
// isn't a question: its agents and connections, the ways to add one, the keys.
// r's address may carry choices of those (which way to add, which team).
func agentsPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, res panels.Result, p *ui.Panel) {
	if reviewkindsui.Is(f.ID) {
		kindPanel(ctx, s, r, sp, f, res, p)
		return
	}
	_, job := agentspage.Job(f.ID)
	base, _ := r.Context().Value(agentsBaseKey{}).(pageData)
	body, updated := "", base.TeamUpdated
	if teamFactsOf(r.Context()) == nil && r.Method == http.MethodGet {
		r, updated = withSavedTeam(s, r, sp.repo)
		ctx = context.WithValue(ctx, teamFactsKey{}, teamFactsOf(r.Context()))
	}
	if f.ID == "docs" || f.ID == "helper" {
		agentspage.Facts{}.Say(f.ID, p.Row) // its colour, as on the page
	}
	var d pageData
	switch {
	case job || f.ID == agentspage.Connections:
		d, body = agentsLook(s, r, sp.repo, f.ID), "yours"
		d.RepoPage.Budget = s.agentsBudget(r, sp.repo, d.CanWrite)
		d.APIOn = s.apiOn()
		if f.ID == agentspage.Builders {
			d.TeamUpdated = updated
			buildersList(ctx, s, r, &d)
		}
		if f.ID == agentspage.Connections && d.CanAdmin {
			d.Workers = computersOf(ctx, s, sp.repo)
		}
		d.AgentsPage.Facts.Say(f.ID, p.Row)
		if f.ID == agentspage.Builders || f.ID == agentspage.Connections {
			p.Save = addAgentLink(sp.repo, "")
			d.Add.Saved = addSaved(r)
		} else {
			jobPanel(ctx, s, r, sp, f, d, res, p)
		}
		p.Rare = slices.DeleteFunc(p.Rare, func(row ui.Row) bool { return row.ID == "feature-"+agentspage.Add })
	case f.ID == agentspage.Add:
		d, body = agentsLook(s, r, sp.repo, f.ID), "add-steps"
		d.APIOn, d.TokensOn = s.apiOn(), s.Tokens != nil && s.Router != nil
		if s.mcpOn() {
			d.ConnectorURL = s.OAuth.Resource()
		}
		s.agentsAdd(r, &d)
		if r.URL.Query().Get("team") == teamSaved {
			// Saving a ready-made team goes on here while one of its jobs has
			// no agent: what was saved, with Undo, comes along.
			d.Usage = s.usageForm(r, sp.repo, usageBackAgents, nil)
		}
	case f.ID == agentspage.Keys:
		d, body = base, "keys"
		d.Repo, d.Tab, d.Error, d.Notice = sp.repo, tabAgents, "", ""
		d = s.keysData(r, d)
		p.Row.Value = ""
		agentspage.Facts{Keys: len(d.TokenList)}.Say(f.ID, p.Row)
	case f.ID == agentspage.ReadyMade:
		var state *usageState
		if base.Usage == nil {
			state = usageStateOf(r, nil)
			base.Usage = s.usageForm(r, sp.repo, usageBackAgents, state)
		}
		if base.Usage != nil && base.Usage.Team != nil {
			p.Body, _ = s.partial("agents", "team", base.Usage.Team)
		}
		return
	case f.ID == agentspage.Known:
		v := s.seenOn(r, sp.repo)
		if v.OnlyKnown && v.Admin && r.URL.Query().Get("off") == "1" && s.SeenAgents != nil && s.SeenAgents.Store != nil {
			list, err := s.SeenAgents.Store.AgentsSeen(ctx, sp.repo)
			if err != nil {
				p.Problem = tryAgainText("Couldn't read the agents waiting to be accepted", "It stays on")
			} else if v.Ask = onlyKnownAsk(list, sp.repo, ""); v.Ask != nil {
				v.Ask.Use.Target, v.Ask.Use.Plain = "#panel", false
				v.Ask.Use.Fields = append(v.Ask.Use.Fields, ui.Field{Name: panelField, Value: sp.at(f).Self})
				v.Ask.Keep = &ui.Action{Label: v.Ask.Keep.Label, Href: sp.at(f).Open(f.ID), Get: sp.at(f).Self, Target: "#panel"}
				p.Looser = v.Ask
			}
		}
		p.Groups, p.Fields = nil, nil
		p.Now = "No"
		if v.OnlyKnown {
			p.Now = "Yes"
		}
		p.Locked = ""
		p.Body, _ = s.partial("agents", "known-agents", v)
		return
	case f.ID == "budget":
		used := agentsUsed(ctx, s, r, sp.repo)
		agentspage.Facts{Used: used}.Say(f.ID, p.Row)
		if used != "" {
			p.About = p.Row.Line
		}
		may, _, _ := s.pageAccess(ctx, r, sp.repo, false)
		p.Body, _ = s.partial("agents", "budgetblock", s.agentsBudget(r, sp.repo, may))
		return
	case f.ID == "helper":
		helperPanel(ctx, s, r, sp, p)
		return
	default:
		return
	}
	html, err := s.partial("agents", body, d)
	if err != nil {
		s.Log.Error("drawing a panel of agents", "panel", f.ID, "err", err)
		p.Problem = tryAgainText("Couldn't read the agents", "Nothing changed")
		return
	}
	p.Body = html
	if f.ID == agentspage.Builders || f.ID == "reviewers" {
		kindsBlock(ctx, s, r, sp, p)
	}
}

// withSavedTeam is r answering from the last saved facts of repo's agents, so
// a look never waits for the code host, and how old they are.
func withSavedTeam(s *Server, r *http.Request, repo string) (*http.Request, string) {
	facts, updated := s.teamFactsFor(r, repo)
	return r.WithContext(context.WithValue(r.Context(), teamFactsKey{}, facts)), updated
}

// buildersList adds to d what the Builders panel lists beside its agents.
func buildersList(ctx context.Context, s *Server, r *http.Request, d *pageData) {
	d.Lighter = s.lighterSuggestion(ctx, d.Repo)
	d.Add.planWait = 0
	s.agentsAdd(r, d)
	addMissingJobs(s, r, d)
}

// addMissingJobs adds the jobs that are on with no agent to what "Are there
// enough?" lists, so it never says all is connected while one is missing.
func addMissingJobs(s *Server, r *http.Request, d *pageData) {
	cfg, _, _, ok := s.usageNowFrom(r.Context(), d.Repo)
	ls, read := s.teamLaunchers(r.Context(), d.Repo)
	if !ok || !read {
		return
	}
	miss := slices.Concat(teamMissing(d.Repo, cfg, ls), s.qaMissing(r.Context(), d.Repo, cfg, ls), securityMissing(d.Repo, cfg, ls), triageMissing(d.Repo, cfg, ls))
	if len(miss) > 0 {
		d.Add.Plan, d.Add.Everything = append(d.Add.Plan, miss...), false
	}
}

// helperPanel adds the way to the workspace's own model key, for its admins.
func helperPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, p *ui.Panel) {
	owner, _, _ := strings.Cut(sp.repo, "/")
	if !orgAdminKnown(s, r, sp.repo) {
		panelLive(s, r, sp.base+"/panel/"+p.ID, p)
	}
	if p.Second == nil && p.Looser == nil && s.viewerOrgAdmin(firstLook(ctx, r), r, sp.repo) {
		p.Second = &ui.Action{Label: "Use my own model key", Href: "/w/" + url.PathEscape(owner) + "/model-key"}
	}
}

// addAgentLink opens Add an agent, for a role when one is named.
func addAgentLink(repo, role string) *ui.Action {
	a := &ui.Action{Label: "Add an agent", Href: agentsAt(repo, agentspage.Add), Get: repoPath(repo) + "/panel/" + agentspage.Add, Target: "#panel"}
	if role != "" {
		a.Href += "&role=" + url.QueryEscape(role)
		a.Get += "?role=" + url.QueryEscape(role)
	}
	return a
}

// whoField is the question "Who runs it?" of a job that gives an agent the
// job when it is turned on; whoAlready its answer for an agent that does it
// already and can't be changed here.
const (
	whoField   = "who"
	whoAlready = "already"
)

// whoNobody is why a job can't be turned on while no agent may take it.
const whoNobody = "no connected agent can take this job yet. Add an agent first, then turn it on."

// jobPanel adds to a job's panel who does it: the question where turning it on
// gives an agent the job, and what is missing.
func jobPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, d pageData, res panels.Result, p *ui.Panel) {
	role, _ := agentspage.Job(f.ID)
	has := d.AgentsPage.Facts.Has[role]
	if f.ID == "qa" {
		qaAddressHint(ctx, s, sp.repo, p)
	}
	if has || p.Looser != nil || !d.AgentsPage.Facts.Read || s.Launch.Store == nil {
		p.Needs = ""
	}
	if s.Launch.Store == nil || !d.AgentsPage.Facts.Read || p.Save == nil {
		return
	}
	if f.ID == agentspage.Sorter && !has {
		p.Save = addAgentLink(sp.repo, string(role))
		p.Save.Label, p.Save.Primary = "Add a read-only agent", true
		p.Groups = nil
		return
	}
	if !agentspage.Gives(f.ID) {
		if !has && p.Second == nil {
			p.Second = addAgentLink(sp.repo, string(role))
		}
		return
	}
	may := agentspage.MayTake(d.AgentsPage.Launchers, sp.repo, role)
	if len(may) == 0 && !has {
		p.Save, p.Groups, p.Fields = addAgentLink(sp.repo, string(role)), nil, nil
		p.Save.Primary = true
		return
	}
	q := ui.Choices{Name: whoField, Label: "Who runs it?"}
	pick := res.Posted.Get(whoField)
	if has && (len(may) == 0 || !may[0].ServesRole(role)) {
		q.Items = append(q.Items, ui.Choice{Value: whoAlready, Title: "The agent that does it now", Line: "It isn't changed here."})
	}
	for _, l := range may {
		c := ui.Choice{Value: l.ID, Title: connName(l), Line: "It keeps its other work: " + servesText(roleNames(l)) + "."}
		if l.ServesRole(role) {
			c.Line = "It does it already."
		}
		q.Items = append(q.Items, c)
	}
	for i, c := range q.Items { // two of the same name: their IDs tell them apart
		if slices.ContainsFunc(q.Items, func(x ui.Choice) bool { return x.Title == c.Title && x.Value != c.Value }) {
			q.Items[i].Line += " ID " + c.Value + "."
		}
	}
	on := max(0, slices.IndexFunc(q.Items, func(c ui.Choice) bool { return c.Value == pick }))
	q.Items[on].On = true
	p.Groups = append(p.Groups, q)
}

// qaAddressHint says which address the QA tester opens, or that it needs one.
func qaAddressHint(ctx context.Context, s *Server, repo string, p *ui.Panel) {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return
	}
	addr, _, err := s.qaAddressOf(ctx, repo, cfg)
	for i := range p.Fields {
		if p.Fields[i].Name != "qa_url" || err != nil {
			continue
		}
		switch {
		case addr == "":
			p.Fields[i].Hint = "It needs one: your deploys don't say where the app is."
		case cfg.QAAddress() == "":
			p.Fields[i].Hint = "Empty, it uses your deploys' address: " + addr
		}
	}
}

// jobChange is a connection getting a job, or losing one again (Undo), in the
// save of the setting that turns the job on.
type jobChange struct {
	was, now launcher.Launcher
	all      []launcher.Launcher
}

// lines are its "Looser:" lines, those of the connection's own Change form.
func (j *jobChange) lines() []string {
	if j == nil {
		return nil
	}
	return connLooser(j.was, j.now, j.all)
}

// jobFor is the connection a save of the panel gives its job to: nil when it
// turns the job off, when the one picked does it already, or when the panel
// has no such question. why and code refuse the save.
func (p *panelSave) jobFor(form url.Values, changes []panels.Change) (job *jobChange, why string, code int) {
	role, _ := agentspage.Job(p.f.ID)
	if p.sp.repo == "" || form.Get(panels.TurnField) != "" || p.s.Launch.Store == nil || !agentspage.Gives(p.f.ID) && p.f.ID != agentspage.Sorter {
		return nil, "", 0
	}
	ls, ok := p.s.teamLaunchers(p.ctx, p.sp.repo)
	if !ok {
		return nil, "Mergepace couldn't read this repository's agents. Try again in 1 minute.", http.StatusServiceUnavailable
	}
	all := slices.Clone(ls)
	for _, in := range p.s.inheritedLaunchers(p.ctx, p.sp.repo) {
		all = append(all, in.l)
	}
	has := slices.ContainsFunc(all, func(l launcher.Launcher) bool { return agentspage.Starts(l, role) })
	who := strings.TrimSpace(form.Get(whoField))
	switch {
	case has && (who == "" || who == whoAlready):
		return nil, "", 0
	case p.f.ID == agentspage.Sorter && who == "":
		if len(changes) == 0 {
			return nil, "", 0
		}
		return nil, agentspage.OwnAgent, http.StatusUnprocessableEntity
	}
	may := agentspage.MayTake(ls, p.sp.repo, role)
	i := slices.IndexFunc(may, func(l launcher.Launcher) bool { return l.ID == who })
	switch {
	case p.f.ID == agentspage.Sorter && (i < 0 || !may[i].TriageOnly()):
		return nil, agentspage.OwnAgent, http.StatusUnprocessableEntity
	case len(may) == 0:
		return nil, whoNobody, http.StatusUnprocessableEntity
	case i < 0:
		return nil, "pick who runs it again: the one you picked can't take this job, or isn't here any more.", http.StatusUnprocessableEntity
	case may[i].ServesRole(role):
		return nil, "", 0
	}
	// Who may change an agent's jobs is asked as its own Change form asks.
	switch ok, problem := p.s.mayEdit(p.ctx, p.r, p.sp.repo); {
	case problem != "":
		return nil, problem, http.StatusServiceUnavailable
	case !ok:
		return nil, "Only the admins of " + p.sp.repo + " can change its connections. Ask one of them.", http.StatusForbidden
	}
	job = &jobChange{was: may[i], now: agentspage.Give(may[i], role), all: ls}
	if job.now.Validate() != nil {
		return nil, connName(may[i]) + " can't take another job. Pick another one.", http.StatusUnprocessableEntity
	}
	return job, "", 0
}

// jobBack is the change that takes the panel's job from connection id again,
// for Undo; nil when it is gone or doesn't have it any more.
func (p *panelSave) jobBack(id string) (job *jobChange, why string, code int) {
	role, _ := agentspage.Job(p.f.ID)
	if !agentspage.Gives(p.f.ID) || p.sp.repo == "" {
		return nil, panelStale, http.StatusConflict
	}
	switch ok, problem := p.s.mayEdit(p.ctx, p.r, p.sp.repo); {
	case problem != "":
		return nil, problem, http.StatusServiceUnavailable
	case !ok:
		return nil, "Only the admins of " + p.sp.repo + " can change its connections. Ask one of them.", http.StatusForbidden
	}
	ls, ok := p.s.teamLaunchers(p.ctx, p.sp.repo)
	if !ok {
		return nil, "Mergepace couldn't read this repository's agents. Try again in 1 minute.", http.StatusServiceUnavailable
	}
	i := slices.IndexFunc(ls, func(l launcher.Launcher) bool {
		return l.ID == id && !l.Shared() && strings.EqualFold(l.Repo, p.sp.repo)
	})
	if i < 0 || !ls[i].MultiRole() || !ls[i].ServesRole(role) {
		return nil, "", 0
	}
	now := ls[i]
	now.Roles = slices.DeleteFunc(slices.Clone(now.Serves()), func(x launcher.Role) bool { return x == role })
	now.Role = now.Roles[0]
	return &jobChange{was: ls[i], now: now, all: ls}, "", 0
}

// setJob saves j's roles, only while the connection still has those it was
// read with. It comes before the setting: a job nobody turned on starts
// nothing, so stopping half way loosens nothing.
func (p *panelSave) setJob(j *jobChange) (panels.Result, int) {
	ok, err := p.s.Launch.Store.SetLauncherRoles(p.ctx, p.sp.repo, j.was.ID, j.was.Serves(), j.now.Serves())
	switch {
	case err != nil:
		f := p.s.storeFail(err, "job", launchersCantSave)
		return refusedPanel(f.status, f.msg)
	case !ok:
		return refusedPanel(http.StatusConflict, connName(j.was)+" changed since you opened this. Here it is as it is now: pick again who runs it.")
	}
	return panels.Result{}, 0
}

// keepJob makes a saved job count at once, and says so in What happened.
func (p *panelSave) keepJob(j *jobChange) {
	p.s.recordConnChange(j.was, j.now, j.all, pagePauseBy(p.s.user(p.r)), false, false, false)
	p.s.forgetSameAccount(p.sp.repo)
	p.s.Launch.kick(p.sp.repo)
}

// dropJob puts the roles back after the setting wasn't saved, and adds to res
// when it couldn't. It doesn't stop with the page.
func (p *panelSave) dropJob(j *jobChange, res *panels.Result) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), agentsSeenWait)
	defer cancel()
	ok, err := p.s.Launch.Store.SetLauncherRoles(ctx, p.sp.repo, j.was.ID, j.now.Serves(), j.was.Serves())
	if err == nil && ok {
		return
	}
	p.s.Log.Warn("a connection kept a job whose setting wasn't saved", "repo", p.sp.repo, "launcher", j.was.ID, "err", err)
	p.keepJob(j)
	res.Problem += " " + connName(j.was) + " has the job now, and it starts nothing while this is off. Try again, or change it under Connections."
}

// jobStays says which connections still have a job that was turned off.
func (p *panelSave) jobStays() string {
	role, job := agentspage.Job(p.f.ID)
	if !job || p.sp.repo == "" {
		return ""
	}
	ls, _ := p.s.teamLaunchers(p.ctx, p.sp.repo)
	for _, l := range ls {
		if l.ServesRole(role) {
			return "Mergepace starts it no more. " + connName(l) + " keeps the job for when you turn it on again. To take it away, change it under Connections."
		}
	}
	return ""
}

// lazyBody is a fold's body when it is open, and nothing while it is
// closed, so a closed fold costs no rendering. page is the template page
// the block is in ("agents", "rules").
func (s *Server) lazyBody(page string, open bool, block string, data any) (template.HTML, error) {
	if !open {
		return "", nil
	}
	return s.partial(page, block, data)
}

// Agents › Builders' one token suggestion (docs/design/simple, "Agents
// and tokens", point 2; #21): "Small tasks could run on a lighter model"
// once a week of usage exists and light tasks are at least a quarter of
// the week's builder starts (tierread.Suggest). It comes from saved
// starts and usage reports, read from the database when the page is
// drawn: no timer and no read of another service.

// tierSuggestStore is what the launcher store keeps for it (*store.DB has
// it, through the server's launcher store).
type tierSuggestStore interface {
	TierWeek(ctx context.Context, repo string, since time.Time) (tierread.Week, error)
	TierSuggestionDismissed(ctx context.Context, repo string) (time.Time, error)
	DismissTierSuggestion(ctx context.Context, repo, by string, until time.Time) error
}

// tiersReader reads the connection sizes read from usage reports
// (tierread.Reader).
type tiersReader interface {
	TiersRead(ctx context.Context, ids []string) (map[string]string, error)
}

// lighterDismissPath is the suggestion's Dismiss, under the repository.
const lighterDismissPath = "/team/lighter/dismiss"

// lighterWait is how long the page waits for the saved numbers before it
// is drawn without the suggestion.
const lighterWait = 2 * time.Second

// lighterSuggestion is the suggestion's row, or nil when there is none to
// make or what it needs can't be read (then it isn't shown: it only
// suggests, so leaving it out loosens nothing).
func (s *Server) lighterSuggestion(ctx context.Context, repo string) *uiRow {
	st, ok := s.Launch.Store.(tierSuggestStore)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(lighterWait))
	defer cancel()
	ls, err := s.launchersOf(ctx, repo, false)
	if err != nil {
		return nil
	}
	reader, _ := s.Launch.Store.(tiersReader)
	if ls, err = tierread.Read(ctx, reader, ls); err != nil {
		return nil
	}
	var builders []string
	for _, l := range ls {
		if l.ServesRole(launcher.RoleBuilder) && !l.Paused && l.Broken == "" {
			builders = append(builders, launcher.TierOf(l))
		}
	}
	if len(builders) == 0 {
		return nil
	}
	now := s.Now()
	until, err := st.TierSuggestionDismissed(ctx, repo)
	if err != nil {
		return nil
	}
	week, err := st.TierWeek(ctx, repo, now.Add(-tierread.WeekLong))
	if err != nil {
		return nil
	}
	sg, ok := tierread.Suggest(week, builders, until, now)
	if !ok {
		return nil
	}
	return lighterRow(repo, sg)
}

// lighterRow is the suggestion as a row: its one button opens Add an
// agent with a light builder picked; Dismiss hides it for 30 days.
func lighterRow(repo string, sg tierread.Suggestion) *uiRow {
	dismiss := uiPostAction("Dismiss", repoPath(repo)+lighterDismissPath)
	dismiss.Plain, dismiss.Quiet = true, true
	return &uiRow{ID: "lighter-suggestion", Title: sg.Line(),
		Line:   "Add a light connection for them: other tasks stay where they run now.",
		Action: &uiAction{Label: "Add a light connection", Href: repoPath(repo) + "/agents?open=addagent&role=builder&tier=light", Primary: true},
		Also:   []*uiAction{dismiss}}
}

// dismissLighter is POST /r/{owner}/{name}/team/lighter/dismiss: hides the
// suggestion for 30 days (tierread.DismissFor). Anyone who may change the
// repository's agents may; it changes no rule.
func (s *Server) dismissLighter(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if r.Header.Get("Authorization") != "" || agentCall(r) {
		http.Error(w, "Only a person signed in on this page can dismiss a suggestion. Open the Agents page and press Dismiss there.", http.StatusForbidden)
		return
	}
	switch may, problem := s.mayEdit(r.Context(), r, repo); {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	case !may:
		http.Error(w, "Only someone with write access can dismiss this suggestion. Ask them, or leave it: it changes nothing.", http.StatusForbidden)
		return
	}
	st, ok := s.Launch.Store.(tierSuggestStore)
	if !ok {
		http.Error(w, "This server keeps no usage, so there is no suggestion to dismiss. Whoever runs it sets DATABASE_URL.", http.StatusServiceUnavailable)
		return
	}
	login, _ := s.userID(r)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := st.DismissTierSuggestion(ctx, repo, login, s.Now().Add(tierread.DismissFor)); err != nil {
		s.Log.Warn("team: dismissing the lighter model suggestion", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Couldn't save the dismissal. Go back to Agents and press Dismiss again in a minute.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, agentsAt(repo, agentspage.Builders), http.StatusSeeOther)
}
