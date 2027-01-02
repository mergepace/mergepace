package web

// The Agents screen's top and "Add agents" (docs/design/launch/README.md,
// "The agents you need, set up in one step", "Screens"; #642): what the
// repository needs from the agent plan with an Add for each gap, then
// where the agents run (a computer or server, or CI, equal), which agent,
// the choices filled in from the plan, and the one line to copy with its
// Approve step (the setup code, setupcode.go). Other ways are listed from
// the launcher registry's Specs, so a new kind adds itself.

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/team"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// agentAnyCommand is the "Which agent?" value for any command.
const agentAnyCommand = "any"

// Where the agents run.
const (
	whereComputer = "computer"
	whereCI       = "ci"
)

// planLine is one line of "What this repository needs".
type planLine struct {
	Text string
	// Gap: something is missing; Add is the address that opens "Add
	// agents" with this gap's choices.
	Gap bool
	Add string
}

// tierBox is one tier's checkbox.
type tierBox struct {
	Name string
	On   bool
}

// setupRowsOf is the data the setup rows template takes, for the Agents
// screen: rows, and where Approve comes back to.
func setupRowsOf(rows []setupCodeRow, failed bool, back string) setupCodePage {
	return setupCodePage{Rows: rows, ReadFailed: failed, Back: back}
}

// agentChoice is one entry of "Which agent?".
type agentChoice struct{ Value, Title string }

// otherWay is one launcher kind in "Other ways".
type otherWay struct{ Title, Docs, Line string }

// otherWayLines say in one line what a launcher kind in "Other ways" does,
// for the kinds whose title alone doesn't.
var otherWayLines = map[string]string{
	launcher.KindIssueLabel: "Mergepace adds a label to a free task, and your agent starts when it sees the label.",
}

// addAgentsData is the Agents screen's "Add agents" and its top.
type addAgentsData struct {
	// Plan is the lines of "What this repository needs"; PlanOK false
	// when the plan can't be made (no router).
	Plan   []planLine
	PlanOK bool
	// PlanLoading: a fresh read of the repository is still under way, so
	// the card shows the last plan known (PlanOK) or a placeholder, and
	// asks for itself again (the needs part, agentsNeedsPart), which waits
	// for that read.
	PlanLoading bool
	// planWait is how long agentsAdd waits for that read: 0 is a page's
	// short wait (agentsPlan).
	planWait time.Duration
	// Everything is true when no line misses an agent.
	Everything bool
	// SetupReq and SetupOptional are the Setup steps left, as Today counts
	// them (setupStateFor): those that need a person, and those that don't.
	SetupReq, SetupOptional int
	// SetupNames are the optional ones by name.
	SetupNames *setupNames
	// Where is whereComputer or whereCI; the links keep the choices.
	Where string
	// Agents is "Which agent?", and CIAgents those of them that can sign in
	// in CI, with a key.
	Agents, CIAgents []agentChoice
	// The choices, filled in from the plan (or the Add link).
	Builder, Reviewer bool
	Tiers             []string
	TierBoxes         []tierBox
	Slots, MaxSlots   int
	// Rows are the person's setup codes (the line, Approve, status).
	Rows []setupCodeRow
	// RowsFailed: reading the saved codes failed.
	RowsFailed bool
	// Back is this screen's address for the code forms.
	Back string
	// Other are the launcher kinds not shown above, with their docs.
	Other []otherWay
	// Planner is true while the repository's planner setting is on: new
	// routines and webhooks then serve the planner role too (#2389), and
	// "Other ways" says so. False when the setting can't be read.
	Planner bool
	// Improver is the same for the improver setting (#2511): new launchers
	// serve the improver role too. False when the setting can't be read.
	Improver bool
	// RoutineLine is the one setup line for a routine, and RoutineRoles the
	// roles that routine serves, from the team answer in force (so nobody
	// types roles): the lead of "Add an agent".
	RoutineLine  string
	RoutineRoles []string
	// RoutineServes is RoutineRoles in plain words: "builders and reviewers".
	RoutineServes string
	// ModelKeyHref is where a key for the AI helper is added (the
	// workspace's model-key page), "" when the repository isn't known.
	ModelKeyHref string
	// FromStart is set when the panel was opened from the first setup
	// (?from=start): the steps to go back to, and on to once an agent is
	// connected (firstRunBack).
	FromStart *firstRunBack
	// OtherOpen is true when the page was opened for one of the other ways
	// (a link with where, role or the CI choices), so its steps show.
	OtherOpen bool
	// Names is "Which agent?" and Named the one picked (nil: none yet, so no
	// steps show). Ways is "Where does it run?", nil when that changes
	// nothing for the one picked, and How the way picked, whose steps show
	// alone. Names is nil when there is no routine to lead with.
	Names *uiChoices
	Named *namedAgent
	Ways  *uiChoices
	How   string
	// Short are the steps of an agent the app has no form for, and Seen the
	// last step: whether it has connected.
	Short *shortSteps
	Seen  addSeen
	// Focus: the agent was just picked, so its steps come into view.
	Focus bool
	// FocusWays: the question "Where does it run?" is asked next, so it, not
	// the steps below it, takes the focus (Focus is then off).
	FocusWays bool
	// For is the job the agent is added for (?role=), "" for none. Alone: it
	// is one that may have no other (the issue sorter).
	For   string
	Alone bool
	// CIDocs and CIStartDocs are the CI pages.
	CIDocs, CIStartDocs string
	CIRoles             string
	// CI is "Add agents › CI" for an admin: the workflow file and the
	// settings line (agentsci.go); nil for others or the computer choice.
	CI *ciFileView
	// Routine is the form under "One routine for every role" that connects
	// the routine (#2990); nil when no launcher kind starts one.
	Routine *routineForm
	// Forms are the other kinds added with a form, such as a webhook
	// (#3086), each from its Spec.
	Forms []*routineForm
	// Events is "Start it on GitHub events" under Other ways (#3090); nil
	// when tasks aren't handed out on this server.
	Events *eventsView
	// Saved is the "Saved." notice after a form's Save; "" otherwise.
	Saved string
	// Made is the secret Mergepace just made for the launcher saved, shown
	// on this page only; nil otherwise.
	Made *madeSecret
	// Before is what the picked agent needs on the computer first (#1798):
	// its own sign-in and install commands; nil when no agent is picked.
	Before *beforeStart
}

// beforeStart is "Before you start" on a computer: the picked agent's own
// commands, from its adapter's Setup, each with Copy.
type beforeStart struct {
	Title, SignIn, Install string
}

// beforeStartOf is what the agent adapter named preset needs on the
// computer first; nil when Mergepace knows no such agent, or it says
// neither command.
func beforeStartOf(preset string) *beforeStart {
	a, ok := agentpkg.For(preset)
	if !ok {
		return nil
	}
	su := a.Setup()
	if su.SignIn == "" && su.Install == "" {
		return nil
	}
	return &beforeStart{Title: a.Spec().Title, SignIn: su.SignIn, Install: su.Install}
}

// eventsView is the steps for tasks started by GitHub events instead of by
// Mergepace. Those runs have no start ID, so the one setup line would stop
// them at once: each task holds its own role text instead.
type eventsView struct {
	Label             string // the repository's task label
	Builder, Reviewer string // the role texts to paste, as start_info gives them
}

// agentChoices is "Which agent?" for a computer, and for CI: there only an
// agent that signs in with a key can run. Those in off aren't offered.
func agentChoices(off map[string]agentswitch.Off) (all, inCI []agentChoice) {
	for _, ad := range agentpkg.All() {
		if _, is := off[ad.Name()]; is {
			continue
		}
		c := agentChoice{ad.Name(), ad.Spec().Title}
		all = append(all, c)
		if ad.Setup().KeyEnv != "" {
			inCI = append(inCI, c)
		}
	}
	command := agentChoice{agentAnyCommand, "Any command"}
	return append(all, command), append(inCI, command)
}

// agentsOff is the agents turned off on this server, by name. While they
// can't be read it is none: the page then offers every agent, and adding one
// says why it can't be now (agentStopped).
func agentsOff(ctx context.Context, s *Server) map[string]agentswitch.Off {
	off, _ := s.Launch.Agents.All(ctx)
	return off
}

// agentsAdd fills d's top and "Add agents" parts.
func (s *Server) agentsAdd(r *http.Request, d *pageData) {
	a := &d.Add
	q := r.URL.Query()
	a.Where = whereComputer
	if q.Get("where") == whereCI || q.Get("how") == howCI {
		a.Where = whereCI
	}
	a.For = q.Get("role")
	if owner, _, ok := strings.Cut(d.Repo, "/"); ok && owner != "" {
		a.ModelKeyHref = modelKeyPage(url.PathEscape(owner))
	}
	if st, _ := r.Context().Value(routineStateKey{}).(*routineState); st != nil {
		a.For = st.Values["role"]
	}
	a.MaxSlots = setupSlotsMax
	a.Back = repoPath(d.Repo) + "/agents"
	a.Agents, a.CIAgents = agentChoices(agentsOff(r.Context(), s))

	var plan agentplan.Plan
	if s.Router != nil {
		// The last plan known when a fresh read takes long (#3173):
		// after Pause or Resume the router reads the repository again,
		// and the page doesn't wait for it.
		plan, a.PlanOK, a.PlanLoading = s.agentsPlan(r.Context(), d.Repo, a.planWait)
	}
	// Pre-fill from the plan: the roles and tiers that miss an agent, and
	// as many slots as the biggest gap.
	tiers := map[string]bool{}
	slots := 1
	var builderGap, reviewerGap bool
	for _, l := range plan.Lines() {
		if !a.PlanOK {
			break
		}
		gap := l.Missing > 0
		a.Plan = append(a.Plan, planLine{Text: l.Text, Gap: gap, Add: addLink(d.Repo, l)})
		if !gap {
			continue
		}
		switch l.Role {
		case agentplan.RoleBuilder:
			builderGap = true
		case agentplan.RoleReviewer:
			reviewerGap = true
		}
		for t := range l.MissingTiers {
			tiers[t] = true
		}
		slots = max(slots, l.Missing)
	}
	a.Everything = a.PlanOK && !plan.Gap
	st := s.setupStateFor(r.Context(), d.Repo)
	a.SetupReq, a.SetupOptional, a.SetupNames = st.Req, max(st.Todo-st.Req, 0), st.Optional
	a.Builder, a.Reviewer = startRoles(a.Where, builderGap, reviewerGap)
	for _, t := range agentpkg.Tiers {
		if tiers[t] {
			a.Tiers = append(a.Tiers, t)
		}
	}
	a.Slots = min(slots, setupSlotsMax)
	// An Add link says what it wants; it wins over the plan.
	if role := q.Get("role"); role != "" {
		a.Builder, a.Reviewer = role == agentplan.RoleBuilder, role == agentplan.RoleReviewer
		a.Tiers = nil
		for _, t := range q["tier"] {
			if slices.Contains(agentpkg.Tiers, t) && !slices.Contains(a.Tiers, t) {
				a.Tiers = append(a.Tiers, t)
			}
		}
		if n, err := strconv.Atoi(q.Get("slots")); err == nil && n >= 1 && n <= setupSlotsMax {
			a.Slots = n
		}
	}
	if len(a.Tiers) == 0 {
		a.Tiers = []string{agentplan.TierStandard}
	}
	for _, t := range agentpkg.Tiers {
		a.TierBoxes = append(a.TierBoxes, tierBox{t, slices.Contains(a.Tiers, t)})
	}

	// Links to docs outside the guide only when MERGEPACE_DOCS_URL is set
	// (#1881): "" leaves the link out.
	docs := s.docsOutside()
	if docs != "" {
		a.CIDocs, a.CIStartDocs = docs+"/launchers/github-actions.md", docs+"/launchers/start-event.md"
	}
	var roles []string
	if a.Builder {
		roles = append(roles, "builder")
	}
	if a.Reviewer {
		roles = append(roles, "reviewer")
	}
	a.CIRoles = strings.Join(roles, " and ")

	if a.Where == whereComputer && s.Tokens != nil {
		a.Rows, a.RowsFailed = s.setupRows(r, s.setupOwner(nil, r, false))
	}
	a.Planner = d.Repo != "" && s.plannerOn(d.Repo)
	a.Improver = d.Repo != "" && s.improverOn(d.Repo)
	a.RoutineLine = prompts.SetupLine
	var known bool
	if a.RoutineRoles, known = s.addRoles(d.Repo, a.For); !known {
		a.For, a.RoutineRoles = "", s.routineRoles(d.Repo)
	}
	a.Alone = a.For == string(launcher.RoleTriage)
	a.RoutineServes = servesText(a.RoutineRoles)
	a.Routine = s.routineFormOf(r, d)
	a.Forms = s.otherFormsOf(r, d)
	for _, k := range []string{"where", "role", "slots", "tier", "ci_agent"} {
		a.OtherOpen = a.OtherOpen || q.Has(k)
	}
	s.addNames(r, d, a, q)
	if a.Where == whereCI && d.CanAdmin && d.Repo != "" {
		if a.Named != nil && a.Named.Preset != "" {
			q.Set("ci_agent", a.Named.Preset) // already picked by its name
		}
		s.ciFile(r.Context(), d.Repo, q, a)
	}
	// Other ways: every launcher kind but the ones made above (waiting
	// workers) and the start event (the CI choice), each with its docs.
	for _, name := range launcher.Kinds() {
		if name == launcher.KindWorker || name == launcher.KindStartEvent {
			continue
		}
		k, ok := launcher.KindFor(name)
		if !ok {
			continue
		}
		sp, ok := k.(interface{ Spec() integration.Spec })
		if !ok {
			continue
		}
		spec := sp.Spec()
		// Its page in the in-app Help, on every server (#2990).
		a.Other = append(a.Other, otherWay{Title: spec.Title, Docs: s.guideDocs(spec.Docs), Line: otherWayLines[name]})
	}
	if s.apiOn() && d.Repo != "" {
		label, err := s.taskLabel(r.Context(), d.Repo)
		if err != nil || label == "" {
			label = "agent-ready"
		}
		a.Events = &eventsView{Label: label,
			Builder:  s.builderText(r.Context(), d.Repo),
			Reviewer: s.reviewerText(r.Context(), d.Repo)}
	}
}

// The ways an agent can run that aren't a launcher form's.
const (
	howConnector = "connector" // a chat app's connector
	howSignIn    = "signin"    // the agent signs in to Mergepace itself
	howAssign    = "assign"    // a person assigns it a task on the code host
	howComputer  = whereComputer
	howCI        = whereCI
)

// agentOther is "Another agent", the last name of "Which agent?".
const agentOther = "other"

// namedAgent is one name of "Which agent?".
type namedAgent struct {
	Value, Title string
	// Preset is its agent adapter's name, which the worker and CI steps then
	// don't ask for; "" for none.
	Preset string
	// Docs is its page in docs/launchers or docs/agents.
	Docs string
	// Ways are where it can run, the recommended one first.
	Ways []uiChoice
}

// has reports whether n can run the way how.
func (n namedAgent) has(how string) bool {
	return slices.ContainsFunc(n.Ways, func(w uiChoice) bool { return w.Value == how })
}

// namedAgents are the agents "Which agent?" names, in its order, each with
// the ways to run it that this server has: one with none isn't named, nor is
// one that is turned off here (off).
func (s *Server) namedAgents(d *pageData, a *addAgentsData, off map[string]agentswitch.Off) []namedAgent {
	return slices.DeleteFunc(s.allNamedAgents(d, a), func(n namedAgent) bool {
		_, is := off[n.Value]
		return is || len(n.Ways) == 0
	})
}

// switchedAgents are the agents whoever runs the server can turn off: those
// "Which agent?" names, without "Another agent", which names none.
func switchedAgents(s *Server) []agentswitch.Agent {
	var out []agentswitch.Agent
	for _, n := range s.allNamedAgents(&pageData{}, &addAgentsData{Routine: &routineForm{}}) {
		if n.Value != agentOther {
			out = append(out, agentswitch.Agent{Name: n.Value, Title: n.Title})
		}
	}
	return out
}

// allNamedAgents is every agent namedAgents may name.
func (s *Server) allNamedAgents(d *pageData, a *addAgentsData) []namedAgent {
	routine := uiChoice{Value: a.Routine.ID, Title: "A routine on claude.ai", Line: a.Routine.Tile() + ": started when there is work.", Icon: "clock"}
	var machine, signIn []uiChoice
	// An agent a person signs in acts as their account, which their builders
	// use too: its review of their work doesn't count, so it isn't offered.
	reviews, does := a.For == string(launcher.RoleReviewer), "takes tasks"
	if reviews {
		does = "reviews changes"
	}
	if d.TokensOn && !a.Alone {
		machine = []uiChoice{
			{Value: howComputer, Title: "A computer or server", Line: "A worker that keeps running and " + does + ".", Icon: "server"},
			{Value: howCI, Title: "Your CI", Line: "A workflow file starts the agent on each event.", Icon: "ci"},
		}
	}
	other := namedAgent{Value: agentOther, Title: "Another agent", Docs: "docs/agents/your-own-agent.md"}
	if d.ConnectorURL != "" && !a.Alone && !reviews {
		signIn = []uiChoice{{Value: howSignIn, Title: "Where you work with it", Line: "It signs in to Mergepace, and you tell it to take a task.", Icon: "chat"}}
		other.Ways = []uiChoice{{Value: howConnector, Title: "A chat app", Line: "An app that takes connectors.", Icon: "chat"}}
	}
	other.Ways = append(other.Ways, machine...)
	for _, f := range a.Forms {
		way := uiChoice{Value: f.ID, Title: f.Tile(), Line: "Another service starts the agent when Mergepace calls it.", Icon: "link"}
		if f.Kind == launcher.KindIssueLabel {
			way.Line = "Your agent starts when Mergepace adds its label to a task."
		}
		other.Ways = append(other.Ways, way)
	}
	// It works on the main code host only: a task there is assigned to it.
	copilot := namedAgent{Value: "copilot", Title: hostName + " Copilot", Docs: "docs/launchers/copilot.md"}
	if !a.Alone && !reviews && hostInfo(s.Router, d.Repo) == nil {
		copilot.Ways = []uiChoice{{Value: howAssign, Title: "On " + hostName, Line: "You assign it a task there.", Icon: "chat"}}
		if d.TokensOn {
			copilot.Ways = append(copilot.Ways, machine[0])
		}
	}
	return []namedAgent{
		{Value: "claude", Title: "Claude Code", Preset: "claude", Docs: "docs/launchers/claude-code.md", Ways: append([]uiChoice{routine}, machine...)},
		{Value: "codex", Title: "Codex", Preset: "codex", Docs: "docs/launchers/codex.md", Ways: slices.Concat(signIn, machine)},
		{Value: "cursor", Title: "Cursor", Docs: "docs/launchers/cursor.md", Ways: signIn},
		copilot,
		{Value: "opencode", Title: "OpenCode", Preset: "opencode", Docs: "docs/agents/opencode.md", Ways: machine},
		// No CI: its docs give no way to sign in to its plan there.
		{Value: "antigravity", Title: "Google Antigravity", Preset: "antigravity", Docs: "docs/launchers/antigravity.md", Ways: slices.Concat(signIn, machine[:min(1, len(machine))])},
		other,
	}
}

// pickNamed is the agent picked and the way it runs: ?agent= and ?how=, or
// what a link from before the names says (?how=, ?where=, ?add=, ?ci_agent=).
// nil when nothing is picked yet. form is the launcher form to show whatever
// the address says (a refused Save, Set up again), and made the agent of the
// newest setup code, which the address after making one doesn't say.
func pickNamed(names []namedAgent, q url.Values, form, made string) (*namedAgent, string) {
	how := cmp.Or(form, q.Get("how"), q.Get("where"))
	named := func(ok func(namedAgent) bool) *namedAgent {
		if i := slices.IndexFunc(names, ok); i >= 0 {
			return &names[i]
		}
		return nil
	}
	n := named(func(n namedAgent) bool { return n.Value == q.Get("agent") && (form == "" || n.has(form)) })
	if n == nil {
		preset := ""
		switch {
		case how == howCI || how == "" && q.Has("ci_agent"):
			how, preset = howCI, q.Get("ci_agent")
		case how == howComputer:
			preset = made
		case how == "" && q.Has("add") && len(names) > 0: // the old links to the routine
			how = names[0].Ways[0].Value
		}
		if preset != "" {
			n = named(func(n namedAgent) bool { return n.Preset == preset && n.has(how) })
		}
		if n == nil && (how == howCI || how == howComputer) {
			n = named(func(n namedAgent) bool { return n.Value == agentOther })
		}
		if n == nil && how != "" {
			n = named(func(n namedAgent) bool { return n.has(how) })
		}
	}
	if n == nil {
		return nil, ""
	}
	if !n.has(how) {
		how = n.Ways[0].Value
	}
	return n, how
}

// addNames fills a's "Which agent?", the one picked, where it runs and the
// steps that aren't a form's.
func (s *Server) addNames(r *http.Request, d *pageData, a *addAgentsData, q url.Values) {
	a.FromStart = firstRunBackFor(s, r, d.Repo, q)
	if a.Routine == nil {
		return
	}
	names, form, made := s.namedAgents(d, a, agentsOff(r.Context(), s)), "", ""
	// A refused Save, or Set up again, shows its own form.
	for _, f := range append([]*routineForm{a.Routine}, a.Forms...) {
		if form == "" && (f.Err != "" || f.Replaces != "") {
			form = f.ID
		}
	}
	if len(a.Rows) > 0 {
		made = a.Rows[0].Choice.Agent
	}
	a.Named, a.How = pickNamed(names, q, form, made)
	a.Names = &uiChoices{Name: "agent", Label: "Which agent?"}
	for _, n := range names {
		a.Names.Items = append(a.Names.Items, uiChoice{Value: n.Value, Title: n.Title, On: a.Named != nil && a.Named.Value == n.Value})
	}
	if a.Named == nil {
		return
	}
	a.Focus = isHX(r) && q.Has("agent")
	if a.How == howCI {
		a.Where = whereCI
	}
	if len(a.Named.Ways) > 1 {
		a.Ways = &uiChoices{Name: "how", Label: "Where does it run?", Items: slices.Clone(a.Named.Ways)}
		for i := range a.Ways.Items {
			a.Ways.Items[i].On = a.Ways.Items[i].Value == a.How
		}
		if a.Focus && !q.Has("how") {
			a.Focus, a.FocusWays = false, true
		}
	}
	a.Short = s.shortStepsOf(d, *a.Named, a.How)
	a.Seen = s.addSeenOf(r, d, *a.Named, a.How, s.Now())
	a.Before = beforeStartOf(a.Named.Preset)
}

// shortSteps are the guide's steps, in short, for an agent the app has no
// form for, with the guide's page ("" when this server shows none).
type shortSteps struct {
	Steps []sheetStep
	Docs  string
	// IfNot is what to do when a step didn't work, shown folded under "If it
	// doesn't work"; nil when there is nothing to add.
	IfNot *sheetStep
}

// sayLine is the sentence a person says to their agent to give it work: the
// same one on the page and in the guides, with the repository's name.
func sayLine(repo string) string { return "Get your next task from Mergepace in " + repo + "." }

// shortStepsOf are n's steps when it runs the way how; nil when the app has
// its own. The commands are those of docs/launchers and docs/agents.
func (s *Server) shortStepsOf(d *pageData, n namedAgent, how string) *shortSteps {
	out := &shortSteps{Docs: s.guideDocs(n.Docs)}
	add := func(title, text, label, value string) {
		st := sheetStep{N: len(out.Steps) + 1, Title: title, Text: text}
		if value != "" {
			st.Copy = &sheetCopy{ID: "short-copy-" + strconv.Itoa(st.N), Label: label, Value: value}
		}
		out.Steps = append(out.Steps, st)
	}
	give := func(more string) {
		add("Give it work", "Say this to it."+more, "What to tell your agent", sayLine(d.Repo))
	}
	switch {
	case how == howSignIn && n.Value == "codex":
		add("Add Mergepace to Codex", "Run this in a terminal. It opens "+hostName+" sign-in: allow Mergepace once.", "Command to run",
			"codex mcp add mergepace --url "+d.ConnectorURL)
		add("Give it work", "In your copy of the repository, say this to Codex. The ChatGPT desktop app has a form for the same thing: add the address there instead. Codex asks before it makes a branch and before it pushes. Say yes, for this repository.",
			"What to tell your agent", sayLine(d.Repo))
		out.IfNot = &sheetStep{Title: "If it doesn't work", Text: "If the sign-in didn't open or didn't finish, run this, then try again.",
			Copy: &sheetCopy{ID: "short-copy-login", Label: "Command to sign in", Value: "codex mcp login mergepace"}}
	case how == howSignIn && n.Value == "cursor":
		address, _ := json.Marshal(d.ConnectorURL) // a string always marshals
		add("Add Mergepace to Cursor", "In Cursor's settings, add a new MCP server and paste this into the file it opens. Sign in with "+hostName+" when Cursor asks.", "Text for Cursor's settings",
			"{\n  \"mcpServers\": {\n    \"mergepace\": { \"url\": "+string(address)+" }\n  }\n}")
		give(" For Cursor's cloud agents, a team admin adds the server in Cursor's dashboard instead.")
	case how == howSignIn && n.Value == "antigravity":
		add("Add Mergepace to Antigravity", "In Antigravity, open Plugins, then Installed. Next to MCP Servers, press +, then Custom, and paste this address. Then press Authenticate and sign in with "+hostName+".", "Address to paste", d.ConnectorURL)
		give(" When it asks, allow Mergepace's tools.")
	case how == howAssign:
		add("Check that Copilot can work here", "It is on by default with Copilot Pro and Pro+. On Copilot Business or Enterprise, an organization admin turns it on.", "", "")
		add("Hand it a task", "Open a ready issue on "+hostName+" and assign it to Copilot. Mergepace counts the task as taken once it's assigned.", "", "")
		add("Let its tests run", "Press Approve and run workflows on its pull requests, unless you turned that off in Copilot's settings for this repository.", "", "")
		add("Merge its work", "Copilot doesn't ask Mergepace, so a person merges its pull requests when your rules allow.", "", "")
	case how == howComputer && n.Value == "copilot":
		out.Docs = s.guideDocs("docs/agents/your-own-agent.md")
		login := "mergepace login"
		if server := strings.TrimSpace(s.PublicURL); server != "" {
			login += " --server " + server
		}
		add("Install Copilot's command line and sign in", "Run these on the computer.", "Commands to run", "npm install -g @github/copilot\ncopilot login")
		add("Sign the computer in to Mergepace", "This needs the mergepace program on it.", "Command to sign in", login)
		add("Start the worker", "Copilot can then run any command in its folder without asking, so use a computer or container of its own.", "Command to start it",
			`mergepace work --agent "copilot --no-ask-user --allow-tool=write --allow-tool=shell" --clone "`+s.webBase()+`/{repo}.git"`)
	default:
		return nil
	}
	return out
}

// addSeen is the last step of Add an agent: whether the agent has connected.
type addSeen struct {
	// Who is connected, "" while nobody is; Wait then names what is waited
	// for. Text, when set, is what to say instead.
	Who, Wait, Text string
	// At is when Who last asked for a task ("15:04 UTC"; "" when unknown).
	At string
	// Signed is the agent's name once it signed in and hasn't asked for work
	// yet; Say is then what to say to it (with Copy). Slow is set after
	// slowAfter of waiting with neither: the step then says what to check.
	Signed string
	Say    *sheetCopy
	Slow   bool
	// Ask is the address the step asks again; "" when nothing will change.
	Ask string
}

// slowAfter is how long the last step waits before it says what to check.
const slowAfter = 3 * time.Minute

// sayCopy is the sentence to say to an agent, with its Copy button.
func sayCopy(repo string) *sheetCopy {
	return &sheetCopy{ID: "add-seen-say", Label: "What to tell your agent", Value: sayLine(repo)}
}

// addSeenOf says from what Mergepace saved whether n, running the way how,
// has connected to d.Repo: its connection's status, the person's worker, or
// an agent that asked for work under n's name or for the first time since the
// steps were opened.
func (s *Server) addSeenOf(r *http.Request, d *pageData, n namedAgent, how string, since time.Time) addSeen {
	if how == howAssign {
		return addSeen{Text: n.Title + " never asks Mergepace for work, so there is nothing to connect. A task you assign to it shows as taken."}
	}
	out := addSeen{Wait: n.Title}
	if n.Value == agentOther {
		out.Wait = "your agent"
	}
	out.Slow = s.Now().Sub(since) >= slowAfter
	out.Ask = repoPath(d.Repo) + "/agents/seen?" + url.Values{"agent": {n.Value}, "how": {how}, "since": {strconv.FormatInt(since.Unix(), 10)}}.Encode()
	login, _ := s.userID(r)
	kind := ""
	for _, f := range append([]*routineForm{d.Add.Routine}, d.Add.Forms...) {
		if f != nil && f.ID == how {
			kind = f.Kind
		}
	}
	if how == howCI {
		kind = launcher.KindStartEvent
	}
	if kind != "" && d.AgentsPage != nil {
		for _, l := range d.AgentsPage.Launchers {
			i := slices.IndexFunc(d.AgentRows, func(row agentRow) bool { return row.IsLauncher && row.Name == l.ID })
			if l.Kind != kind || i < 0 {
				continue
			}
			switch row := d.AgentRows[i]; row.Status {
			case statusConnected, statusWorking, statusQuiet, statusStartedAgain:
				return addSeen{Who: cmp.Or(row.Label, n.Title)}
			default:
				out.Text = "Added, and not connected yet. Under Connections it says: " + row.Status
			}
		}
		return out
	}
	if how == howComputer && n.Preset+n.Value != "copilot" {
		for _, row := range d.Add.Rows {
			if row.State != setupDone || !slices.Contains(row.Choice.Repos, d.Repo) || n.Preset != "" && n.Preset != row.Choice.Agent {
				continue
			}
			workers := s.waitingWorkers(d.Repo)
			// A computer that left (Left) isn't connected now, whatever its
			// last wait said.
			i := slices.IndexFunc(workers, func(w workerLine) bool { return !w.Left && login != "" && strings.EqualFold(w.By, login) })
			if i < 0 {
				continue
			}
			who := cmp.Or(workers[i].Name, "The worker on "+cmp.Or(row.Machine, "your computer"))
			if why := workers[i].Agent; why != "" {
				// The computer is there, its agent can't work: what to do,
				// and the step goes on asking.
				out.Text = who + ": " + why
				if run := workers[i].Run; run != "" {
					out.Text += " On that computer, run " + run + "."
				}
				return out
			}
			return addSeen{Who: who}
		}
	}
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(r.Context(), agentsSeenWait)
	defer cancel()
	list, err := s.SeenAgents.Listed(ctx, d.Repo, s.Now)
	if err != nil {
		return out // it asks again
	}
	connector := how == howConnector || how == howSignIn
	for _, a := range list {
		if connector != (a.Via == agents.ViaConnector) || connector && !strings.EqualFold(a.Login, login) {
			continue
		}
		if strings.Contains(strings.ToLower(a.Name), n.Value) || how == howConnector || !a.FirstSeen.Before(since) {
			return addSeen{Who: a.Name, At: a.LastSeen.UTC().Format("15:04") + " UTC"}
		}
	}
	if connector && signedInSince(s.Auth, r, n, since) {
		out.Signed, out.Say = cmp.Or(out.Wait, n.Title), sayCopy(d.Repo)
		out.Slow = false
	}
	if out.Slow && out.Signed == "" {
		out.Say = sayCopy(d.Repo)
	}
	return out
}

// signedInSince reports whether this person signed an agent app in to
// Mergepace (their connector sign-ins, saved by internal/oauth): one named
// like n, or any since the steps were opened. Nobody else's count.
func signedInSince(sessions *auth.Sessions, r *http.Request, n namedAgent, since time.Time) bool {
	if sessions == nil {
		return false
	}
	list, err := sessions.SignIns(r.Context(), r)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(si auth.SignIn) bool {
		return si.Connector && (n.Value != agentOther && strings.Contains(strings.ToLower(si.Where), n.Value) || !si.Created.Before(since))
	})
}

// agentsSeenPart is GET /r/{owner}/{name}/agents/seen: the last step of Add
// an agent, which asks for itself every 8 s until the agent has connected.
// Whoever may open the page may open it (pathRepo); without htmx it goes to
// the page.
func (s *Server) agentsSeenPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, agentsPath(repo), http.StatusSeeOther)
		return
	}
	q := r.URL.Query()
	since := s.Now()
	if at, err := strconv.ParseInt(q.Get("since"), 10, 64); err == nil {
		since = time.Unix(at, 0)
	}
	d := agentsLook(s, r, repo, agentspage.Add)
	d.TokensOn = s.Tokens != nil && s.Router != nil
	if s.mcpOn() {
		d.ConnectorURL = s.OAuth.Resource()
	}
	a := &d.Add
	a.Routine, a.Forms = s.routineFormOf(r, &d), s.otherFormsOf(r, &d)
	if q.Get("how") == howComputer {
		a.Rows, _ = s.setupRows(r, s.setupOwner(nil, r, false))
	}
	if a.Routine != nil {
		if n, how := pickNamed(s.namedAgents(&d, a, agentsOff(r.Context(), s)), q, "", ""); n != nil {
			a.Seen = s.addSeenOf(r, &d, *n, how, since)
		}
	}
	s.renderHX(w, r, "agents", "add-seen", a.Seen)
}

// addSaved is what the page says after a form's Save (addKindPage).
func addSaved(r *http.Request) string {
	switch r.URL.Query().Get("saved") {
	case "tested":
		return savedTested
	case "untested":
		return savedUntested
	case "level":
		return savedAtLevel
	}
	return ""
}

// startRoles is what "What they do" starts with, from the plan's gaps (an
// Add link's role wins over it). On a computer, a reviewer set up with the
// builder can read the builder's keys, so its approvals don't count: the
// form starts with Build only, and with Review only when a reviewer is the
// only gap (#2995). In CI each start runs on its own, so it starts with the
// roles that miss an agent, or both when none does.
func startRoles(where string, builderGap, reviewerGap bool) (builder, reviewer bool) {
	if where == whereComputer {
		return !reviewerGap || builderGap, reviewerGap && !builderGap
	}
	if !builderGap && !reviewerGap {
		return true, true
	}
	return builderGap, reviewerGap
}

// addLink is the address that opens "Add an agent" at the routine, the
// recommended way (one routine serves every role and tier, so the link
// carries no choices), "" when line l misses nothing.
func addLink(repo string, l agentplan.Line) string {
	if l.Missing <= 0 {
		return ""
	}
	return agentsAt(repo, agentspage.Add)
}

// routineRoles are the roles one routine serves for repo: the roles the
// team answer in force needs (builder, reviewer, and planner and improver
// when on). With settings that match no answer (Custom) or that can't be
// read: builder and reviewer, plus the planner when its setting is on and
// the improver when it is, so a person never types them.
func (s *Server) routineRoles(repo string) []string {
	var roles []launcher.Role
	cfg, ok := s.plannerSettingOf(repo)
	if ok && repo != "" {
		roles = team.Roles(team.InForce(cfg))
		// The answer sets roles only, so the merge rules decide whether a
		// reviewer is needed: any reviewer-agent answer (or rules Mergepace
		// can't read, the strictest) adds it.
		if len(roles) > 0 && !slices.Contains(roles, launcher.RoleReviewer) && needsReviewer(cfg.Merge) {
			roles = slices.Insert(roles, 1, launcher.RoleReviewer)
		}
	}
	if len(roles) == 0 {
		roles = []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}
		if ok && config.PlannerRank(cfg.PlannerLevel()) >= config.PlannerRank(config.PlannerQuestions) {
			roles = append(roles, launcher.RolePlanner)
		}
		if ok && cfg.ImproverLevel() != config.ImproverOff { // improverOn
			roles = append(roles, launcher.RoleImprover)
		}
	}
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = string(r)
	}
	return out
}

// addRoles are the roles an agent added for role gets: the issue sorter's
// alone, as it reads text from strangers; another role's beside the ones every
// new agent gets (routineRoles), which are all of them for "". ok is false for
// a role nobody adds here.
func (s *Server) addRoles(repo, role string) (roles []string, ok bool) {
	roles = s.routineRoles(repo)
	switch r := launcher.Role(role); {
	case role == "":
	case !r.Valid():
		return nil, false
	case r == launcher.RoleTriage:
		return []string{role}, true
	case !slices.Contains(roles, role):
		roles = append(roles, role)
	}
	return roles, true
}

// needsReviewer reports whether merge rules p ask a reviewer agent to
// approve something, or can't be read (counted as strictest).
func needsReviewer(p mergerule.Policy) bool {
	a, _, ok := mergerule.ReadBack(p)
	return !ok || a.Rest.Kind == mergerule.ReviewerAgent || a.Risky.Kind == mergerule.ReviewerAgent
}

// servesText says which roles a routine serves in plain words: builders and
// reviewers are plural, the planner and improver are named once, and "and"
// comes before the last: "builders, reviewers and the improver".
func servesText(roles []string) string {
	words := make([]string, len(roles))
	for i, r := range roles {
		switch r {
		case string(launcher.RoleBuilder), string(launcher.RoleReviewer):
			words[i] = r + "s"
		default:
			words[i] = connRoleGroup(launcher.Role(r))
		}
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// formKind is a launcher kind the Agents page adds with a form made from
// its Spec (formKindOf says which): the person gives its address and, for
// a kind that takes one, pastes its token. No vendor is named here.
type formKind interface {
	launcher.Kind
	Spec() integration.Spec
}

// routineKind is a launcher kind that starts the routine "One routine for
// every role" sets up (claudecode.Kind is one): its form leads "Add an
// agent".
type routineKind interface {
	formKind
	Routine() bool
}

// formKindOf is k as a kind the Agents page can add with a form: it has a
// Spec whose one option is the launcher's address or, for a kind that
// starts by a label, that label (what addLauncherBy keeps) and at most one secret, and it isn't a waiting worker's or one
// that starts agents through the code host (those are set up under "Other
// ways"). Any other kind is added through the API, with its docs.
func formKindOf(k launcher.Kind) (formKind, bool) {
	if k == nil || k.Name() == launcher.KindWorker {
		return nil, false
	}
	if _, onHost := k.(launcher.CodeHostKind); onHost {
		return nil, false
	}
	fk, ok := k.(formKind)
	if !ok {
		return nil, false
	}
	spec := fk.Spec()
	if len(spec.Options) != 1 || (spec.Options[0].Kind != integration.OptionURL && spec.Options[0].Kind != integration.OptionText) || len(spec.Secrets) > 1 {
		return nil, false
	}
	// A pasted secret is asked for, a made one shown once: the Spec must
	// say the same as the kind.
	for _, sec := range spec.Secrets {
		if sec.Made == k.PastedSecret() {
			return nil, false
		}
	}
	return fk, true
}

// isRoutine says whether k starts the routine.
func isRoutine(k launcher.Kind) bool {
	rk, ok := k.(routineKind)
	return ok && rk.Routine()
}

// routineField is one field of a launcher form, from its kind's Spec.
type routineField struct {
	// Name is the form field's name: the Spec option's or secret's key.
	Name, Label, Help string
	// Secret: a pasted secret, never filled in again.
	Secret bool
	// Plain: any text (a label), not an address.
	Plain bool
	// Value is what was typed, shown again after a refusal; never a
	// secret's.
	Value string
}

// routineForm is a launcher form on the Agents page: the routine's (#2990)
// or another kind's, such as a webhook's (#3086).
type routineForm struct {
	// Kind is the launcher kind's name and Title its Spec's title; ID is
	// what the form's element IDs start with.
	Kind, Title, ID string
	// Tagline is the Spec's short tile line; "" for none (Tile).
	Tagline string
	// Action is where Save sends the form.
	Action string
	// Fields are the Spec's option, then its pasted secret.
	Fields []routineField
	// Made are the secrets Mergepace makes and shows once after Save.
	Made []routineField
	// Tiers are the task sizes to pick from, and Tier the one picked:
	// the strongest the repository misses an agent for, standard when it
	// misses none.
	Tiers []string
	Tier  string
	// Docs is the kind's page in the in-app Help (guideDocs); "" when
	// there is none.
	Docs string
	// CanAdd: the person is a repository admin, signed in, and this
	// server keeps launchers, so the form shows.
	CanAdd bool
	// Note says why the form doesn't show to an admin (sign-in off, no
	// database or sealing key), with what to do instead; "" otherwise.
	Note string
	// RunsAs is the signed-in login the launcher's runs will use.
	RunsAs string
	// For is the job it is added for (addAgentsData.For).
	For string
	// Err is why the last Save was refused, with what to fix.
	Err string
	// Steps are the Spec's setup steps, resolved for this page, in order
	// (sheetStepsOf); empty for a kind whose Spec has none.
	Steps []sheetStep
	// Serves is the roles the launcher starts, in plain words.
	Serves string
	// Replaces is the stopped launcher this form sets up again
	// (handover.go), sent back with Save; "" for an add.
	Replaces string
	// NoTest: the form saves a launcher at an organization or project,
	// which has no Test from one repository, so its button says Save.
	NoTest bool
}

// sheetStep is one step of the Add an agent sheet, a Spec's integration.Step
// resolved for the page: what to copy is filled in, the fields it asks for
// are the form's, and the choices are picked, not typed.
type sheetStep struct {
	N           int
	Title, Text string
	// Acts are the step's acts, one a line, with the repository filled in.
	Acts []string
	// Address is the connector's address a status step shows ("" when
	// this server has none).
	Address string
	// Seen is the login whose connector Mergepace has seen call here ("" when
	// none): the step then says "Connector added ✓ as <login>".
	Seen string
	// Copy is the text to copy, with its button; nil for none.
	Copy *sheetCopy
	// Open is the page at the vendor the step links to.
	Open *integration.Link
	// Fields are the Spec's options and pasted secrets this step fills.
	Fields []routineField
	// RunsAs, Serves and Tier are the choices this step offers: the
	// signed-in login, the roles from Who works here, and the task size.
	RunsAs, Serves string
	Tier           bool
	// Once is the label of the secret Mergepace makes and shows once.
	Once string
	// Test is what the step's test says; set on the step that saves.
	Test *integration.TestTexts
}

// sheetCopy is a text with its copy button.
type sheetCopy struct{ ID, Label, Value string }

// Rows is how many lines the copy box has: enough for the whole text, so
// nothing is cut off (a long prompt shows whole, up to a screenful, and
// then scrolls).
func (c sheetCopy) Rows() int {
	if len(c.Value) <= 240 && !strings.Contains(c.Value, "\n") {
		return 0 // one short line, in a box of one line
	}
	n := 0
	for _, l := range strings.Split(c.Value, "\n") {
		n += max(1, (len(l)+59)/60)
	}
	return min(max(n, 1), 16)
}

// The states of a step's test (integration.TestTexts), and "" before it
// runs.
const (
	testStateTesting    = "testing"
	testStateConnected  = "connected"
	testStateFailed     = "failed"
	testStateNoCallBack = "nocallback"
)

// TestLine is what the step's test shows before it runs (testLine).
func (s sheetStep) TestLine() string { return testLine(s.Test, "") }

// testLine is the one line a step's test shows now: the text of its state,
// never several at once. Before the test runs ("") it says what will show,
// in order.
func testLine(t *integration.TestTexts, state string) string {
	if t == nil {
		return ""
	}
	switch state {
	case testStateTesting:
		return t.Testing
	case testStateConnected:
		return t.Connected
	case testStateFailed:
		return t.Failed
	case testStateNoCallBack:
		return t.NoCallBack
	}
	return "After you save, this shows " + t.Testing + " and then " + t.Connected + ", or what to fix."
}

// defaultSteps are the steps of a kind whose Spec has none: one that asks
// for what its Spec lists, the choices every launcher has, then Save and
// test.
func defaultSteps(spec integration.Spec) []integration.Step {
	fill := integration.Step{Title: "Give its details", Picks: []integration.PickKey{integration.PickRunsAs, integration.PickRoles, integration.PickTier}}
	for _, o := range spec.Options {
		fill.Fills = append(fill.Fills, o.Key)
	}
	for _, sec := range spec.Secrets {
		if !sec.Made {
			fill.Fills = append(fill.Fills, sec.Key)
		}
	}
	save := integration.Step{Title: "Save and test", Test: &integration.TestTexts{
		Testing: "Testing…", Connected: "Connected",
		Failed:     "Test failed: it refused the start. Check what you gave it and save again",
		NoCallBack: "No call-back after 5 min: check that it starts an agent with the text it's sent",
	}}
	for _, sec := range spec.Secrets {
		if sec.Made {
			save.Text = "Mergepace makes the " + sec.Label + " and shows it once, after you save."
			save.ShowsOnce = sec.Key
		}
	}
	return []integration.Step{fill, save}
}

// connectorSeenAs is login when an agent has called repo through that
// person's connector (agents.ViaConnector), else "": the one fact that shows
// the connector is added. It reads the saved agents, so nothing is asked of
// anyone; a store that can't answer says "" (the step then shows the address).
func (s *Server) connectorSeenAs(ctx context.Context, repo, login string) string {
	if login == "" || repo == "" || s.SeenAgents == nil || s.SeenAgents.Store == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, agentsSeenWait)
	defer cancel()
	seen, err := s.SeenAgents.Store.AgentsSeen(ctx, repo)
	if err != nil {
		return ""
	}
	for _, a := range seen {
		if a.Via == agents.ViaConnector && strings.EqualFold(a.Login, login) {
			return login
		}
	}
	return ""
}

// sheetStepsOf resolves k's Spec steps for f: nothing is typed that
// Mergepace can pass itself, and no kind is named, only the keys a Spec
// uses (integration.CopyKey, PickKey, StatusKey).
func (s *Server) sheetStepsOf(ctx context.Context, d *pageData, k formKind, f *routineForm) []sheetStep {
	spec := k.Spec()
	steps := spec.Steps
	if len(steps) == 0 {
		steps = defaultSteps(spec)
	}
	var out []sheetStep
	for i, st := range steps {
		ss := sheetStep{N: i + 1, Title: st.Title, Text: st.Text, Open: st.Open, Test: st.Test}
		for _, a := range st.Acts {
			ss.Acts = append(ss.Acts, strings.ReplaceAll(a, "{repo}", cmp.Or(d.Repo, "your repository")))
		}
		if f.NoTest && st.Title == "Save and test" {
			// The form saves a launcher at an organization or project and
			// has no test, as its button says (#6306).
			ss.Title = "Save"
		}
		if st.Status == integration.StatusConnector {
			ss.Address = d.ConnectorURL
			ss.Seen = s.connectorSeenAs(ctx, d.Repo, f.RunsAs)
		}
		id := f.ID + "-copy-" + strconv.Itoa(i+1)
		switch st.Copy {
		case integration.CopyConnectorAddress:
			if d.ConnectorURL != "" {
				ss.Copy = &sheetCopy{ID: id, Label: cmp.Or(st.CopyLabel, "Copy"), Value: d.ConnectorURL}
			}
		case integration.CopyPrompt:
			ss.Copy = &sheetCopy{ID: id, Label: cmp.Or(st.CopyLabel, "Copy"), Value: prompts.SetupLine}
		}
		for _, key := range st.Fills {
			for _, fd := range f.Fields {
				if fd.Name == key {
					ss.Fields = append(ss.Fields, fd)
				}
			}
		}
		for _, p := range st.Picks {
			switch p {
			case integration.PickRunsAs:
				ss.RunsAs = f.RunsAs
			case integration.PickRoles:
				ss.Serves = f.Serves
			case integration.PickTier:
				ss.Tier = true
			}
		}
		for _, m := range f.Made {
			if m.Name == st.ShowsOnce {
				ss.Once = m.Label
			}
		}
		out = append(out, ss)
	}
	return out
}

// madeSecret is the secret Mergepace made for the launcher just saved,
// shown once on the page that answers the Save, never again.
type madeSecret struct {
	Title, Label, Help, Secret string
	// Tested: a test run was sent. AtLevel: it is set at the organization
	// or project (Set up again, #6272), so its row has no Test: the
	// dispatcher starts it on its next run.
	Tested, AtLevel bool
}

// Messages of the launcher forms.
const (
	routineNoStore = "This server can't keep launchers yet. Ask whoever runs Mergepace to set DATABASE_URL and MERGEPACE_TOKEN_KEY."
	routineNoKind  = "This server has no routine to connect. Reload Agents."
	launcherNoKind = "This kind of agent can't be added on this page. Reload Agents and pick one from Add an agent."
	// savedTested and savedUntested are the "Saved." notices after a
	// Save that added a launcher.
	savedTested   = "Saved. Mergepace sent it a test run: its row under Connections shows Testing…, then Connected or what to fix."
	savedUntested = "Saved. Press Test on its row under Connections to try it."
	// savedAtLevel is the notice after Set up again saved a launcher at
	// the organization or project: its row has no Test.
	savedAtLevel = "Saved. Mergepace starts agents with it on its next run."
)

// noun is how the messages name what a form of kind k connects: "routine"
// for the routine, else its Spec's title in lower case ("webhook").
func noun(k formKind) string {
	if isRoutine(k) {
		return "routine"
	}
	return strings.ToLower(k.Spec().Title)
}

func routineNoSignIn(noun string) string {
	return "Connecting it here needs sign-in with GitHub on this server, so Mergepace knows which account the " + noun + " runs as. Ask whoever runs Mergepace to turn sign-in on, or to add it for you with the guide's steps."
}

func routineSignIn(noun string) string { return "Sign in with GitHub to connect the " + noun + "." }

// routineAlready is the refusal for a launcher of the same kind and
// address as one the repository has.
func routineAlready(k formKind) string {
	n := noun(k)
	if k.PastedSecret() {
		return "This " + n + " is already connected: it's under Connections. To use a new token, remove that connection first, then connect the " + n + " again."
	}
	return "This " + n + " is already connected: it's under Connections. To get a new secret, remove that connection first, then connect the " + n + " again."
}

// routineAdminsOnly is the refusal for someone who isn't an admin of repo.
func routineAdminsOnly(repo, noun string) string {
	return "Only the admins of " + repo + " can connect its " + noun + ". Ask one of them."
}

// routineKindOf is the first launcher kind (by name) that starts the
// routine and can be added with a form, from the server's kinds.
func (s *Server) routineKindOf() (formKind, bool) {
	for _, name := range s.Launch.kinds() {
		k, ok := s.Launch.kindFor(name)
		if !ok || !isRoutine(k) {
			continue
		}
		if fk, ok := formKindOf(k); ok {
			return fk, true
		}
	}
	return nil, false
}

// otherFormKinds are the server's kinds, by name, that the Agents page
// adds with a form of their own: every form kind but the routine's.
func (s *Server) otherFormKinds() []formKind {
	var out []formKind
	for _, name := range s.Launch.kinds() {
		k, ok := s.Launch.kindFor(name)
		if !ok || isRoutine(k) {
			continue
		}
		if fk, ok := formKindOf(k); ok {
			out = append(out, fk)
		}
	}
	return out
}

// guideDocs is a kind's page (its Spec's Docs, e.g.
// docs/launchers/claude-code.md) in the in-app Help: the guide page
// how-to/<the same file name>, when the guide has it, on every server.
// Without one, the page under MERGEPACE_DOCS_URL, or "" when that isn't
// set either.
func (s *Server) guideDocs(docs string) string {
	if docs == "" {
		return ""
	}
	name := "how-to/" + strings.TrimSuffix(path.Base(docs), ".md")
	if s.docsSite != nil && s.docsSite.pages[name] != nil {
		return "/docs/" + name
	}
	if out := s.docsOutside(); out != "" {
		return out + "/" + strings.TrimPrefix(docs, "docs/")
	}
	return ""
}

// routineStateKey carries a refused Save's state from addKindPage to the
// Agents page it shows again.
type routineStateKey struct{}

// madeSecretKey carries the secret Mergepace just made from addKindPage
// to the Agents page that shows it once.
type madeSecretKey struct{}

// routineState is a refused Save: which kind's form, why, and the values
// typed (never the secret).
type routineState struct {
	Kind   string
	Err    string
	Values map[string]string
	// Replaces is the stopped launcher Set up again replaces (handover.go),
	// and Roles its roles, which the new one serves; "" and nil for an add.
	Replaces string
	Roles    []string
	// AtLevel: the stopped launcher is set at an organization or project,
	// so the form it fills in has no Test (routineForm.NoTest).
	AtLevel bool
}

// strongestTier is the strongest of tiers (agentpkg.Tiers order),
// standard when there is none.
func strongestTier(tiers []string) string {
	t := agentplan.TierStandard
	for _, have := range agentpkg.Tiers {
		if slices.Contains(tiers, have) {
			t = have
		}
	}
	return t
}

// Tile is what the form's tile on the "How should agents start?" row
// shows: the Spec's tagline, else its title.
func (f *routineForm) Tile() string {
	if f.Tagline != "" {
		return f.Tagline
	}
	return f.Title
}

// formOf is kind k's form for d's repository and the person on r: every
// field for an admin who may add it, only "Ask an admin" (the template's)
// for others. tier is the task size picked at first.
func (s *Server) formOf(r *http.Request, d *pageData, k formKind, action, tier string) *routineForm {
	spec := k.Spec()
	f := &routineForm{Kind: k.Name(), Title: spec.Title, Tagline: spec.Tagline, ID: formID(k), Action: action,
		Docs: s.guideDocs(spec.Docs), Tiers: agentpkg.Tiers, Tier: tier}
	st, _ := r.Context().Value(routineStateKey{}).(*routineState)
	if st != nil && st.Kind != k.Name() {
		st = nil // another form's refusal
	}
	if st != nil {
		f.Err = st.Err
		if t := st.Values["tier"]; slices.Contains(agentpkg.Tiers, t) {
			f.Tier = t
		}
	}
	for _, o := range spec.Options {
		fd := routineField{Name: o.Key, Label: o.Label, Help: o.Help, Value: o.Default, Plain: o.Kind == integration.OptionText}
		if st != nil {
			fd.Value = st.Values[o.Key]
		}
		f.Fields = append(f.Fields, fd)
	}
	for _, sec := range spec.Secrets {
		fd := routineField{Name: sec.Key, Label: sec.Label, Help: sec.Help, Secret: true}
		if sec.Made {
			f.Made = append(f.Made, fd)
			continue
		}
		f.Fields = append(f.Fields, fd)
	}
	f.Serves = servesText(d.Add.RoutineRoles)
	f.For = d.Add.For
	if st != nil && st.Replaces != "" {
		f.Replaces, f.Serves, f.NoTest = st.Replaces, servesText(st.Roles), st.AtLevel
	}
	if !d.CanAdmin {
		f.Steps = s.sheetStepsOf(r.Context(), d, k, f)
		return f
	}
	defer func() { f.Steps = s.sheetStepsOf(r.Context(), d, k, f) }()
	login, _ := s.userID(r)
	switch {
	case s.Launch.Store == nil || s.Launch.Sealer == nil:
		f.Note = routineNoStore
	case s.Auth == nil:
		f.Note = routineNoSignIn(noun(k))
	case login != "":
		f.CanAdd, f.RunsAs = true, login
	}
	return f
}

// formID is what kind k's form's element IDs start with, and its place
// on the page: "routine" for the routine's, "launcher-<kind>" otherwise.
func formID(k formKind) string {
	if isRoutine(k) {
		return "routine"
	}
	return "launcher-" + k.Name()
}

// routineFormOf is the routine's form for d's repository; nil when no
// launcher kind starts one.
func (s *Server) routineFormOf(r *http.Request, d *pageData) *routineForm {
	k, ok := s.routineKindOf()
	if !ok || d.Repo == "" {
		return nil
	}
	return s.formOf(r, d, k, repoPath(d.Repo)+"/agents/routine", strongestTier(d.Add.Tiers))
}

// otherFormsOf are the forms of the other kinds added on the Agents page
// (a webhook's), by kind name.
func (s *Server) otherFormsOf(r *http.Request, d *pageData) []*routineForm {
	if d.Repo == "" {
		return nil
	}
	var out []*routineForm
	for _, k := range s.otherFormKinds() {
		out = append(out, s.formOf(r, d, k, repoPath(d.Repo)+"/agents/launcher-new", strongestTier(d.Add.Tiers)))
	}
	return out
}

// addRoutinePage is POST /r/{owner}/{name}/agents/routine: "One routine
// for every role"'s form (#2990), added by addKindPage.
func (s *Server) addRoutinePage(w http.ResponseWriter, r *http.Request) {
	s.addKindPage(w, r, func(*http.Request) (formKind, bool) { return s.routineKindOf() }, routineNoKind)
}

// addLauncherPage is POST /r/{owner}/{name}/agents/launcher-new with the
// form field "kind": the form of another kind added on the Agents page,
// such as a webhook (#3086), added by addKindPage. A kind the page has no
// form for is refused.
func (s *Server) addLauncherPage(w http.ResponseWriter, r *http.Request) {
	s.addKindPage(w, r, func(r *http.Request) (formKind, bool) {
		k, ok := s.Launch.kindFor(strings.TrimSpace(r.PostFormValue("kind")))
		if !ok || isRoutine(k) {
			return nil, false
		}
		return formKindOf(k)
	}, launcherNoKind)
}

// addKindPage adds a launcher from one of the Agents page's forms. A
// repository admin, signed in and asked fresh, gives what the kind asks
// for (its Spec: the address, and the token for a kind that takes one)
// and picks the task size; the roles come from Your team (routineRoles)
// and runs_as is their own login, so nothing else is typed. It adds the
// launcher with every check of POST /api/v1/launchers (addLauncherBy:
// address pattern, sealing, the audit entry), then sends the same test
// run as the launcher row's Test. For a kind whose secret Mergepace makes
// (a webhook), the page that answers shows that secret once, never
// again; otherwise it goes back to the Agents page with "Saved.", where
// the new launcher shows "Testing…", then "Connected" or why not. A
// refusal shows on the page again with what to fix; a pasted token is
// never shown again, logged or put in a message. Keys can't: this is a
// page form. kindOf picks the kind from the form; noKind is the refusal
// when it gives none.
func (s *Server) addKindPage(w http.ResponseWriter, r *http.Request, kindOf func(*http.Request) (formKind, bool), noKind string) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Add the agent on Agents.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	k, ok := kindOf(r)
	if !ok {
		http.Error(w, noKind, http.StatusNotFound)
		return
	}
	spec := k.Spec()
	n := noun(k)
	st := &routineState{Kind: k.Name(), Values: map[string]string{}, Replaces: strings.TrimSpace(r.PostFormValue("replaces"))}
	back := func(status int, msg string) {
		st.Err = msg
		w.WriteHeader(status)
		s.renderAgents(w, r.WithContext(context.WithValue(r.Context(), routineStateKey{}, st)), repo, nil)
	}
	tier := strings.TrimSpace(r.PostFormValue("tier"))
	// Kept from here on, so a refusal opens the form for the same job.
	st.Values["tier"], st.Values["role"] = tier, strings.TrimSpace(r.PostFormValue("role"))
	if s.Auth == nil {
		back(http.StatusForbidden, routineNoSignIn(n))
		return
	}
	login, _ := s.userID(r)
	if login == "" {
		back(http.StatusForbidden, routineSignIn(n))
		return
	}
	ctx := r.Context()
	may, problem := s.mayEdit(ctx, r, repo)
	switch {
	case problem != "":
		back(http.StatusServiceUnavailable, problem)
		return
	case !may:
		back(http.StatusForbidden, routineAdminsOnly(repo, n))
		return
	}
	if s.Launch.Store == nil || s.Launch.Sealer == nil {
		back(http.StatusServiceUnavailable, routineNoStore)
		return
	}
	roles, ok := s.addRoles(repo, st.Values["role"])
	if !ok {
		st.Values["role"] = ""
		back(http.StatusUnprocessableEntity, "Pick what the new agent does again, from its row on Agents.")
		return
	}
	req := addLauncherRequest{Repo: repo, Kind: k.Name(), Roles: roles, RunsAs: login, Tier: tier}
	// Set up again (handover.go): only a launcher stopped for its adder's
	// access, of this form's kind, and one set at the organization or
	// project only by an admin of it, asked fresh (setUpAgainFor); the new
	// one serves its roles, is saved at its level and is added by this
	// admin, by account ID too.
	var old launcher.Launcher
	if st.Replaces != "" {
		var fail *launcherFail
		if old, fail = s.setUpAgainFor(r, repo, st.Replaces, true); fail != nil {
			if fail.retry {
				w.Header().Set("Retry-After", "60")
			}
			back(fail.status, fail.msg)
			return
		}
		if old.Kind != k.Name() {
			back(http.StatusConflict, setUpAgainOtherKind)
			return
		}
		st.Roles, st.AtLevel = roleNames(old), old.Shared()
		_, req.byID = s.userID(r)
		req.Roles, req.at = st.Roles, atLevelOf(old)
	}
	for _, o := range spec.Options {
		v := strings.TrimSpace(r.PostFormValue(o.Key))
		st.Values[o.Key] = v
		if v == "" {
			back(http.StatusUnprocessableEntity, "Paste the "+o.Label+". "+o.Help)
			return
		}
		if o.Validate != nil {
			if err := o.Validate(v); err != nil {
				back(http.StatusUnprocessableEntity, "This "+o.Label+" can't be used. "+err.Error())
				return
			}
		}
		if (o.Kind == integration.OptionURL || o.Kind == integration.OptionText) && req.URL == "" {
			req.URL = v
		}
	}
	// The task size is one of the list, or none (standard): anything
	// else is refused, never taken for another size.
	if tier != "" && !slices.Contains(agentpkg.Tiers, tier) {
		back(http.StatusUnprocessableEntity, "Pick the task size again: "+strings.Join(agentpkg.Tiers, ", ")+".")
		return
	}
	var madeSpec *integration.SecretSpec
	for i, sec := range spec.Secrets {
		if sec.Made {
			madeSpec = &spec.Secrets[i]
			continue
		}
		v := strings.TrimSpace(r.PostFormValue(sec.Key))
		if v == "" || strings.ContainsFunc(v, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
			// Empty, or a space or line break inside: what was pasted is
			// never repeated.
			back(http.StatusUnprocessableEntity, "Paste the "+sec.Label+" again, on one line. "+sec.Help)
			return
		}
		if req.Secret == "" {
			req.Secret = v
		}
	}
	// The same launcher twice would start agents twice for each piece of
	// work.
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		f := s.storeFail(err, "launcher form", launchersCantRead)
		if f.retry {
			w.Header().Set("Retry-After", "60")
		}
		back(f.status, f.msg)
		return
	}
	for _, have := range ls {
		if have.ID != old.ID && have.Kind == k.Name() && have.URL == req.URL && strings.EqualFold(have.Repo, repo) {
			back(http.StatusConflict, routineAlready(k))
			return
		}
	}
	// The store makes the same checks again with the insert, so two admins
	// at once can't both add: a second Set up again finds the old launcher
	// gone, a second add finds the first.
	req.checked, req.replaces = true, old.ID
	var l launcher.Launcher
	var made string
	var fail *launcherFail
	if old.ID == "" {
		l, made, fail = s.addLauncherBy(ctx, req, login)
	} else {
		l, made, fail = s.saveNewLauncher(ctx, req, login)
	}
	req.Secret = ""
	if fail != nil && fail.msg == launcherDuplicate {
		fail.msg = routineAlready(k)
	}
	if fail != nil {
		if fail.retry {
			w.Header().Set("Retry-After", "60")
		}
		back(fail.status, fail.msg)
		return
	}
	keptOld := old.ID != "" && s.handOver(ctx, repo, old, l, login)
	// The same test run as the row's Test (launcherTestPage), sent before
	// the page shows again, so the row says "Testing…" at once, then
	// "Connected" or why not. When none could be sent (starts paused, or
	// the test couldn't start), "Saved." asks for Test instead: the
	// launcher is saved either way, so the form isn't shown filled in.
	tested := false
	// One at the organization or project has no Test here (its starts are
	// every repository's): the dispatcher starts it on its next run.
	if s.startsAllowed(repo) && !l.Shared() {
		if _, _, terr := s.startTest(ctx, l, l.Role); terr != nil {
			s.Log.Warn("launchers: a new launcher's test start", "repo", repo, "launcher", l.ID, "status", terr.status)
		} else {
			tested = true
		}
	}
	if made != "" {
		// Shown once, on this answer only: never in an address, a cookie
		// or a log, and the page isn't kept by a cache (renderAgents).
		ms := &madeSecret{Title: spec.Title, Label: "secret", Secret: made, Tested: tested, AtLevel: l.Shared()}
		made = ""
		if madeSpec != nil {
			ms.Label, ms.Help = madeSpec.Label, madeSpec.Help
		}
		if keptOld {
			ctx = context.WithValue(ctx, keptOldKey{}, true)
		}
		s.renderAgents(w, r.WithContext(context.WithValue(ctx, madeSecretKey{}, ms)), repo, nil)
		return
	}
	saved := "untested"
	switch {
	case tested:
		saved = "tested"
	case l.Shared():
		saved = "level"
	}
	to := agentsAt(repo, agentspage.Connections) + "&saved=" + saved
	if keptOld {
		to += "&" + keptOldQuery + "=1"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// launcherFormCtx is what the "launcherform" template takes: the form,
// whether the person is an admin, and the roles it serves in plain words.
type launcherFormCtx struct {
	Form     *routineForm
	CanAdmin bool
	Serves   string
}

// launcherFormOf is form f with the page's access and roles, for the
// "launcherform" template.
func launcherFormOf(d pageData, f *routineForm) launcherFormCtx {
	return launcherFormCtx{Form: f, CanAdmin: d.CanAdmin, Serves: d.Add.RoutineServes}
}
