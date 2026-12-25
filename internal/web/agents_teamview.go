package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/message"
)

// A row's button over htmx (#2979): the Agents tab's Pause, Resume, Test
// and Stop this run swap only that agent's row (the block "agentslothx"),
// as the post does without script (post, then redirect to the page). A
// problem is said inside the row, with a 200: htmx swaps in only a 2xx
// answer.

// agentSlot is what "agentslothx" shows: a row, with what just happened
// above it.
type agentSlot struct {
	Row             agentRowCtx
	Problem, Notice string
	// Poll: the row's launcher is being tested, so it asks for the list
	// again until the test run calls in.
	Poll bool
}

// agentSlotData is the Agents tab's rows as read now, with the row that
// match picks as an agentSlot; ok is false when no row matches.
func (s *Server) agentSlotData(r *http.Request, repo string, match func(agentRow) bool) (agentSlot, bool) {
	// Only the rows and who may press: not the whole Team page (the
	// stats, budgets, add-an-agent and the menu), which took seconds (#844).
	d := pageData{Repo: repo, Tab: tabAgents}
	s.agentsListData(r, &d, false)
	for _, a := range d.AgentRows {
		if match(a) {
			if a.IsLauncher {
				d.RepoPage.Budget = s.agentsBudget(r, repo, d.CanWrite)
			}
			return agentSlot{Row: agentRowOf(d, a), Poll: a.Status == statusTesting}, true
		}
	}
	return agentSlot{}, false
}

// rowHX answers an htmx post with the row match picks (and problem or
// notice above it). It reports false, and writes nothing, for any other
// request. When the row isn't there (gone since the page was shown) it
// answers HX-Redirect to the Agents page with query (what happened, as
// renderAgents reads it), so the page shows it instead of a page inside
// the row or nothing.
func (s *Server) rowHX(w http.ResponseWriter, r *http.Request, repo string, match func(agentRow) bool, problem, notice, query string) bool {
	if !isHX(r) {
		return false
	}
	sl, ok := s.agentSlotData(r, repo, match)
	if !ok {
		to := teamPath(repo)
		if query != "" {
			to += "?" + query
		}
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusOK)
		return true
	}
	sl.Problem, sl.Notice = problem, notice
	return s.renderHX(w, r, "agents", "agentslothx", sl)
}

// rowDone answers a row's button that worked: over htmx the row, with
// notice above it; false for any other request. query is what the Agents
// page needs to show the notice if the row is gone ("" for none).
func (s *Server) rowDone(w http.ResponseWriter, r *http.Request, repo string, match func(agentRow) bool, notice, query string) bool {
	return s.rowHX(w, r, repo, match, "", notice, query)
}

// rowFail answers a row's button that didn't work: over htmx the row,
// with problem above it (or, with the row gone, the Agents page with a
// fixed key for the reason, rowFailKey); otherwise as http.Error, with code.
func (s *Server) rowFail(w http.ResponseWriter, r *http.Request, repo string, match func(agentRow) bool, problem string, code int) {
	if s.rowHX(w, r, repo, match, problem, "", "rowfail="+rowFailKey(code)) {
		return
	}
	http.Error(w, problem, code)
}

// rowFailKey is the fixed word the Agents page's address carries for why a
// row button failed: never text from the address (rowFailText).
func rowFailKey(code int) string {
	switch code {
	case http.StatusForbidden:
		return "denied"
	case http.StatusNotFound:
		return "gone"
	}
	return "later"
}

// rowFailText is the plain words for a rowFailKey ("" for any other value).
func rowFailText(key string) string {
	switch key {
	case "denied":
		return "You can't do that on this repository. Ask someone with access to do it."
	case "gone":
		return "That row isn't here any more: it was removed since this page was shown. Pick again from the list."
	case "later":
		return tryAgainText("That didn't work", "Nothing changed")
	}
	return ""
}

// rowPauseErr is rowFail for a pauseErr (writePagePauseErr's words).
func (s *Server) rowPauseErr(w http.ResponseWriter, r *http.Request, repo string, match func(agentRow) bool, err error) {
	var pe *pauseErr
	if errors.As(err, &pe) {
		s.rowFail(w, r, repo, match, pe.msg, pe.code)
		return
	}
	s.rowFail(w, r, repo, match, err.Error(), http.StatusInternalServerError)
}

// HeldByAgent reports whether the row is a connection paused by an
// agent's pause (launcherStatuses' "Paused with <agent> · Resume the
// agent"): its row has no Resume, since only resuming that agent starts
// it again (#3056).
func (r agentRow) HeldByAgent() bool {
	if !r.IsLauncher || !r.Paused {
		return false
	}
	if strings.HasPrefix(r.Detail, launcherHeldPrefix) {
		return true
	}
	return slices.ContainsFunc(r.Also, func(l string) bool { return strings.HasPrefix(l, launcherHeldPrefix) })
}

// Testing reports whether the row is a connection whose test run may
// still call back: its Test button waits (#3072).
func (r agentRow) Testing() bool { return r.IsLauncher && r.Status == statusTesting }

// ConnName is a connection row's name for its buttons: its role and task
// size ("Builder · standard"), never its ID (#3072); a row without them
// is named by Name.
func (r agentRow) ConnName() string {
	if r.Slot == "" {
		return r.Name
	}
	return upperFirst(r.Slot)
}

// teamPath is the repository's Team page (the Agents tab's new name).
// Addresses under /agents stay for the buttons that post there and for old
// links; a plain GET of /agents is teamMoved.
func teamPath(repo string) string { return repoPath(repo) + "/team" }

// teamMoved is GET /r/{owner}/{name}/agents: the old address of the Team
// page. It sends the browser on with the query, and the browser keeps the
// #section, so an old link lands on the same part of the page.
func (s *Server) teamMoved(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	to := teamPath(repo)
	if q := r.URL.RawQuery; q != "" {
		to += "?" + q
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// RoleGroups is the Team page's "Agents by role": the agents under their
// role, without launchers (those are under "How agents start") and without
// the older ones (More › Older agents).
func (d pageData) RoleGroups() []agentGroup {
	var out []agentGroup
	for _, g := range d.Groups() {
		g.Rows = slices.DeleteFunc(slices.Clone(g.Rows), func(r agentRow) bool { return r.IsLauncher || r.Older || r.Paused })
		if len(g.Rows) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// PausedRows are the paused agents (not launchers, not older ones), folded
// under More with their Resume.
func (d pageData) PausedRows() []agentRow {
	var out []agentRow
	for _, r := range d.AgentRows {
		if r.Paused && !r.IsLauncher && !r.Older {
			out = append(out, r)
		}
	}
	return out
}

// roleNeed is what a role needs and has: the plan's line for it, for the
// need/have line over its agents.
type roleNeed struct {
	Role              string
	Need, Have, Short int
}

// roleNeedText says in plain words how many of a role are working and
// whether another would help: "3 working; 1 more would help", "2 working;
// enough for now". Working is what the plan counts (Have), the same runs
// Today and Team's counts show.
func roleNeedText(n roleNeed) string {
	working := strconv.Itoa(n.Have) + " working"
	if n.Have == 0 {
		working = "none working"
	}
	if more := n.Need - n.Have; more > 0 {
		return working + "; " + strconv.Itoa(more) + " more would help"
	}
	return working + "; enough for now"
}

// roleSection is one role of "Agents by role": its agents under the line
// that says what the role needs and has, and Add where one is missing.
type roleSection struct {
	Title string
	// Line is "1 working; 1 more would help · 1 missing".
	Line string
	Rows []agentRow
	// Add opens "Add an agent" for a missing one ("" when none is).
	Add      string
	AddLabel string
}

// RoleSections is "Agents by role": a section for each role that has
// agents or is missing one, with its need/have line (from the plan) and
// "Add a builder" where one is missing.
func (d pageData) RoleSections() []roleSection {
	var out []roleSection
	at := map[string]int{} // titled section → place in out
	for _, g := range d.RoleGroups() {
		if g.Title != "" {
			at[g.Title] = len(out)
		}
		out = append(out, roleSection{Title: g.Title, Rows: g.Rows})
	}
	for _, n := range d.Add.Roles {
		title := agentGroupTitle(n.Role)
		i, ok := at[title]
		if !ok {
			if n.Short == 0 || title == otherGroupTitle {
				continue
			}
			i = len(out)
			at[title] = i
			out = append(out, roleSection{Title: title})
		}
		var parts []string
		if n.Need > 0 || n.Have > 0 {
			parts = append(parts, roleNeedText(n))
		}
		if n.Short > 0 {
			parts = append(parts, strconv.Itoa(n.Short)+" missing")
			out[i].Add, out[i].AddLabel = repoPath(d.Repo)+"/team?add=routine#add", "Add a "+n.Role
		}
		out[i].Line = strings.Join(parts, " · ")
	}
	// Who is here: how many agents the heading covers, when more than one.
	for i := range out {
		if len(out[i].Rows) > 1 {
			out[i].Line = strings.Join(slices.DeleteFunc([]string{strconv.Itoa(len(out[i].Rows)) + " agents", out[i].Line}, func(s string) bool { return s == "" }), " · ")
		}
	}
	// The roles in the page's order; untitled rows keep their places.
	slices.SortStableFunc(out, func(a, b roleSection) int {
		if a.Title == "" || b.Title == "" {
			return 0
		}
		return cmp.Compare(slices.Index(agentGroupTitles, a.Title), slices.Index(agentGroupTitles, b.Title))
	})
	return out
}

// TeamStatus is the status card that opens the Team page ("statuscard" in
// layout.html): who is working, the first thing to fix, Add an agent.
func (d pageData) TeamStatus() *uiStatus {
	c := d.TeamCard()
	st := &uiStatus{ID: "team-answer", Text: c.Problem, Action: &uiAction{Label: "Add an agent", Href: "#add", Primary: true}}
	if !d.Add.Open {
		st.Action.Href = repoPath(d.Repo) + "/team?add=1#add"
	}
	switch {
	case c.Counts != "":
		st.Title = c.Counts
	case c.Empty:
		st.Title = "No agent yet"
		if st.Text == "" {
			st.Text = "Add one and it takes the next task nobody else is working on."
		}
	default:
		st.Title = "Agents are starting"
	}
	if c.Problem != "" {
		st.Tone = toneWarn
	}
	return st
}

// NeedsRows are the lines of "Needs you": the roles with no agent and the
// team's missing roles, each with its Add.
func (d pageData) NeedsRows() []uiRow {
	var out []uiRow
	add := func(l planLine) {
		if !l.Gap && l.Add == "" {
			return // nothing for a person to do
		}
		row := uiRow{Title: l.Text, Pill: &uiPill{Text: "Needs you", Tone: toneWarn}}
		if l.Add != "" {
			// The button beside it adds one, on this very tab.
			row.Title = strings.TrimSuffix(l.Text, ": add one on the Team tab")
			row.Action = &uiAction{Label: "Add", Href: l.Add}
		}
		out = append(out, row)
	}
	if !d.Add.Everything {
		for _, l := range d.Add.Plan {
			add(l)
		}
	}
	if d.Usage != nil && d.Usage.Team != nil {
		for _, l := range d.Usage.Team.Missing {
			add(l)
		}
	}
	return out
}

// HasAgents: some row is a real agent that has called in. Launchers aren't
// agents, so a repository with only launchers still shows the empty hint.
func (d pageData) HasAgents() bool { return calledIn(d.AgentRows) }

// StartRows are the launchers' rows, "How agents start".
func (d pageData) StartRows() []agentRow {
	var out []agentRow
	for _, r := range d.AgentRows {
		if r.IsLauncher {
			out = append(out, r)
		}
	}
	return out
}

// teamCard is the Team page's answer card: one line on who is working,
// and the one thing that needs a person first, if any.
type teamCard struct {
	// Counts (runs, not accounts, for working) is "2 working, 2 waiting, 5 quiet", "" with no agent yet.
	Counts string
	// Problem says what is wrong first ("" when nothing): a launcher that
	// stopped, or what is missing.
	Problem string
	// Empty: no agent has asked for work and none is starting.
	Empty bool
}

// TeamCard works the answer card out from the rows and the plan: only
// agents that aren't older count; launchers are not agents here.
func (d pageData) TeamCard() teamCard {
	var working, waiting, quiet int
	var a teamCard
	for _, r := range d.AgentRows {
		switch {
		case r.IsLauncher:
			if a.Problem == "" && r.Class == "bad" {
				name := r.Label
				if name == "" {
					name = r.Name
				}
				a.Problem = name + ": " + strings.ToLower(r.Status[:1]) + r.Status[1:] + "."
			}
		case r.Older:
		case r.Status == statusWorking:
			working += max(1, r.Runs)
		case r.Status == statusWaiting:
			waiting++
		default:
			quiet++
		}
	}
	var parts []string
	for _, p := range []struct {
		n    int
		word string
	}{{working, "working"}, {waiting, "waiting"}, {quiet, "quiet"}} {
		if p.n > 0 {
			parts = append(parts, strconv.Itoa(p.n)+" "+p.word)
		}
	}
	a.Counts = strings.Join(parts, ", ")
	if m := d.Usage; a.Problem == "" && m != nil && m.Team != nil && len(m.Team.Missing) > 0 {
		a.Problem = m.Team.Missing[0].Text
	}
	a.Empty = len(parts) == 0 && d.AgentsStarting == 0
	return a
}

// teamPeopleView is the Team page's People section: who has which role on
// this repository and where it comes from, read-only. Changes are made on
// the People tab of the level the role comes from, which Links names.
type teamPeopleView struct {
	Rows  []uiRow
	Links []*uiAction
	// Given counts the rows given in Mergepace (not the code host's).
	Given int
}

// teamPeople reads the People section from the People API (the same lists
// the organization's and the project's People tabs show, with the same
// access check and no new reads from the code host). It is nil, so the
// section is left out, when the organization's list can't be read for this
// person (no sign-in with GitHub, no database, no access): the People tab
// says why.
func (s *Server) teamPeople(r *http.Request, repo string) *teamPeopleView {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || !s.levelsOn(r.Context()) {
		return nil
	}
	spots := []levelSpot{{owner: owner}}
	names := []string{"organization " + owner}
	if id, name := s.repoProject(r.Context(), repo); id != "" {
		spots = append(spots, levelSpot{owner: owner, project: id})
		names = append(names, "project "+name)
	}
	v := &teamPeopleView{}
	for i, sp := range spots {
		code, raw := s.peopleViaAPI(r, s.peopleAPI(s.apiPeople), http.MethodGet, "/api/v1/levels/people", peopleSpot(sp), nil, "")
		var a peopleAnswer
		if err := json.Unmarshal(raw, &a); err != nil || code != http.StatusOK {
			if i == 0 {
				return nil
			}
			continue
		}
		if i == 0 && a.CodeHost.Who != "" {
			v.Rows = append(v.Rows, uiRow{Title: a.CodeHost.Who, Line: "Owner, from " + hostName, Pill: &uiPill{Text: "Owner"}})
		}
		v.Given += len(a.People)
		for _, p := range a.People {
			who := p.Name
			if who == "" {
				who = "A group of the organization's sign-in"
			}
			v.Rows = append(v.Rows, uiRow{Title: who, Line: p.Why + ", at " + names[i], Pill: &uiPill{Text: roleName(p.Role)}})
		}
		v.Links = append(v.Links, &uiAction{Label: "Change who has a role at " + names[i], Href: sp.base() + "/people"})
	}
	return v
}

// teamPeopleAhead starts teamPeople beside the rest of a visit to Team and
// gives what waits for it. It asks the code host who the person is at the
// organization, which nothing else on the page needs, and first: the list
// needs the person's repositories too, whose read is under way. nil when it
// broke.
func teamPeopleAhead(s *Server, r *http.Request, repo string) func() *teamPeopleView {
	var v *teamPeopleView
	done := make(chan struct{})
	s.goBackground("team people", func() {
		defer close(done)
		if login, id := s.userID(r); id > 0 {
			ctx := r.Context()
			if o, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo)); err == nil {
				ownerID, _ := strconv.ParseInt(o.OwnerID, 10, 64)
				_, _ = s.isOwnerAdmin(ctx, id, login, ownerID, repo, false) // kept for the list to use
			}
		}
		v = s.teamPeople(r, repo)
	})
	return func() *teamPeopleView { <-done; return v }
}

// repoProject is the ID and name of the project repo is in, or "" when it
// is in none or the levels can't be read (the section then shows the
// organization only).
func (s *Server) repoProject(ctx context.Context, repo string) (id, name string) {
	db := s.levelsStore()
	if db == nil {
		return "", ""
	}
	rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
	defer cancel()
	r, err := s.levelsRepo(rctx, repo, s.readRepoID(rctx, repo))
	if err != nil {
		return "", ""
	}
	chain, err := db.ReadChain(rctx, r)
	if err != nil || chain.Project == nil {
		return "", ""
	}
	return chain.Project.Level.Ref.ID, chain.Project.Level.Ref.Name
}

// waitsForWork is true when l's kind is a worker that waits for work: the
// run holds no failed answer of it back (dispatch.WaitsForWork).
func (s *Server) waitsForWork(l launcher.Launcher) bool {
	k, ok := s.Launch.kindFor(l.Kind)
	return ok && dispatch.WaitsForWork(k)
}

// tryAgainText is a press on Team that didn't work and can be pressed
// again: what didn't work ("Couldn't read this connection"), the state
// things are in ("Nothing changed", or a "Nothing was paused: " prefix),
// then "Try again in 1 minute."
func tryAgainText(what, state string) string {
	state = strings.TrimSuffix(strings.TrimSpace(state), ":")
	return message.Message{What: what, Why: state, Next: message.TryAgain}.Text()
}

// launcherGone is the answer to a press on a connection that was removed
// since the page was shown.
func launcherGone(repo string) string {
	return message.Changed("The list of " + repo + "'s connections").Text()
}

// Team's People section loads behind the page (#846). Who has a role asks
// the code host (the person's place in the organization and their
// repositories), which took seconds on a first visit; the page now draws a
// "Reading…" frame at once (teampeople-loading) and this part fills it in.

// teamPeoplePartHandler is GET /r/{owner}/{name}/agents/people: the People
// section alone. Whoever may open the page may open it (pathRepo); without
// htmx it goes to Team. A section that can't be made is left out, as on
// the page before.
func teamPeoplePartHandler(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		if !isHX(r) {
			http.Redirect(w, r, teamPath(repo)+"#people", http.StatusSeeOther)
			return
		}
		d := pageData{Repo: repo, Tab: tabAgents, Usage: &usageView{People: teamPeopleAhead(s, r, repo)()}}
		w.Header().Set("Cache-Control", "no-store")
		s.renderHX(w, r, "agents", "peoplepart", d)
	}
}
