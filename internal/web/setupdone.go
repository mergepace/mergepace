package web

import (
	"context"
	"html/template"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/yoursettings"
)

// Set up leaves the tabs when done (#3357; docs/design/ui, "Layout
// (amendment, 2026-11-20)" › "After launch" › Set up): once every required
// step of the 9 (setFlow, #3356) is done, the repository's tabs leave Setup
// out and the account menu has "Set up" for the repository instead. A check
// that is to do while the steps are done (one that broke later) is one
// Needs-you item on the repository's first tab, with one action that opens
// it on Setup, and the bell counts it as it counts every Needs-you item.
// While a required step isn't done, the tab stays.

// setupState is what the repository's pages show of Setup.
type setupState struct {
	// Count is the one count of what is left (setupData.Count), the same on
	// every page. Todo is all of it, Req what counts as "needs you" on
	// Today: an optional step shows as a quiet suggestion instead.
	Count     yoursettings.SetupLeft
	Todo, Req int
	// PutOff: a step the plan blocks was put off ("Not now").
	PutOff bool
	// Done: every needed step is done.
	Done bool
	// Unread: Setup was never checked here yet, so the numbers above say
	// nothing, not that nothing is left.
	Unread bool
	// Need is the Needs-you item for the checks to look at while Done; nil
	// when there are none (or a step isn't done: "Finish setup" then).
	Need *setupNeed
	// Optional are the optional steps left, by name, for Today's suggestion.
	Optional *setupNames
}

// setupNeed is one Needs-you item: what is to do and its one action.
type setupNeed struct {
	Text, Action, Href string
	// Agents: it is that no agent can start for some work, which the state
	// card then leaves to it.
	Agents bool
}

// setupNames are the optional steps left, each a link to its step on Setup.
type setupNames struct{ Steps []setupNeed }

// Line is the suggestion on Today and Agents: it names each step.
func (n *setupNames) Line() template.HTML {
	links := make([]string, len(n.Steps))
	for i, st := range n.Steps {
		links[i] = `<a href="` + template.HTMLEscapeString(st.Href) + `">` + template.HTMLEscapeString(st.Text) + `</a>`
	}
	return template.HTML("Optional, when you like: " + strings.Join(links, ", ") + ".")
}

// setupStateFor works out repo's setupState from what Setup already holds:
// no read of the code host of its own.
func (s *Server) setupStateFor(ctx context.Context, repo string) setupState {
	d, putOff := s.setupCounted(ctx, repo)
	st := setupState{Count: d.Count, Todo: d.Count.Left(), Req: d.Count.Req(), Done: d.Count.Done(), PutOff: putOff}
	// Without rows setupCounted gives nothing at all. Another host's
	// repositories are never checked.
	st.Unread = d.Repo == "" && s.Setup != nil && hostInfo(s.Router, repo) == nil
	for _, step := range d.Flow {
		if step.Optional && !step.Done && !step.Unread {
			if st.Optional == nil {
				st.Optional = &setupNames{}
			}
			st.Optional.Steps = append(st.Optional.Steps, setupNeed{Text: step.Title, Href: setupAt(repo) + "#setup-step-" + strconv.Itoa(step.N)})
		}
	}
	if st.Done {
		var broken []setupcheck.Row
		for _, r := range d.Todo {
			if r.State == setupcheck.Problem {
				broken = append(broken, r.Row)
			}
		}
		st.Need = setupNeedOf(repo, broken, d.Count.Checks)
	} else if row := d.quietAgents(); row != nil && st.Req == 1 {
		// All that is left: the same words and button as Today and Work.
		st.Need = &setupNeed{Text: row.Title, Action: connectAgent, Href: agentsAt(repo, agentspage.Add), Agents: true}
	}
	return st
}

// setupStepsDone says whether every needed step of repo's Setup is done.
// Anything not known counts as not done.
func (s *Server) setupStepsDone(ctx context.Context, repo string) bool {
	d, _ := s.setupCounted(ctx, repo)
	if d.quietAgents() != nil { // connected once: it isn't being set up any more
		d.Count.NeedDone++
	}
	return d.Count.Done()
}

// problemQuietAgents is the agents step's problem while tasks wait, nothing
// starts an agent and none has asked for work for a day (askedSince).
const problemQuietAgents = "quiet_agents"

// connectAgent is the button that opens Add an agent.
const connectAgent = "Connect an agent"

// withQuietAgents is rows with the agents step to do again while the pages say
// that no agent has asked for work, from Today's cards as kept. The caller
// owns rows.
func (s *Server) withQuietAgents(ctx context.Context, repo string, rows []setupcheck.Row) []setupcheck.Row {
	i := slices.IndexFunc(rows, func(r setupcheck.Row) bool { return r.Key == setupcheck.KeyAgent && r.State == setupcheck.Done })
	if i < 0 {
		return rows
	}
	// The cards this copy holds, never read here: Today's read counts Setup.
	s.live.Mu.Lock()
	var d liveData
	if kept := s.live.M[strings.ToLower(repo)]; kept != nil && kept.Has && !kept.Unreadable {
		d = kept.D
	}
	s.live.Mu.Unlock()
	if s.askedSince(&d) == "" {
		return rows
	}
	if r := s.startersOf(ctx, &d); r.Since != "" {
		rows[i] = setupcheck.Row{Key: setupcheck.KeyAgent, State: setupcheck.Problem, Problem: problemQuietAgents, Title: r.Title(), Detail: r.Line()}
	}
	return rows
}

// quietAgents is the agents step's row while no agent asks for work
// (withQuietAgents), else nil.
func (d *setupData) quietAgents() *setupRow {
	for _, st := range d.Flow {
		if st.Row != nil && st.Row.Problem == problemQuietAgents {
			return st.Row
		}
	}
	return nil
}

// setupCounted is repo's Setup worked out as its page does (setupRead,
// setFlow), from what this copy and the database hold: the same rows and
// facts, so every page counts the same. Empty before the first check.
// putOff: a step the plan blocks was put off.
func (s *Server) setupCounted(ctx context.Context, repo string) (d setupData, putOff bool) {
	if s.Setup == nil {
		return d, false
	}
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return d, false
	}
	if s.setupIDStop(ctx, repo) != nil {
		// The checker looked for a label that may not be the repository's.
		// Under keptIDsOnly (Your repositories) the ID is the one kept in
		// memory, never read from the code host.
		rows = withoutLabelRow(rows)
	}
	rows = s.withQuietAgents(ctx, repo, slices.Clone(s.withUsageRow(ctx, repo, rows)))
	add := func(r setupcheck.Row, ok bool) {
		if ok {
			rows = append(rows, r)
		}
	}
	add(s.agentPlanRow(repo))
	held, _, reviewersHeld := s.reviewersHeldRow(ctx, repo)
	add(held, reviewersHeld)
	if !reviewersHeld {
		add(setupcheck.ReviewersRow(s.setupReviewers(ctx, repo)))
	}
	add(plannerAgentRow, s.plannerAgentNeeded(ctx, repo))
	// What was read of the issue templates (#1753): nothing is read here.
	rows = append(rows, s.issueTemplateRows(ctx, repo, false)...)
	// "Add the connection" and the status issue, as last seen here.
	add(setupcheck.Row{Key: keyCILauncher, State: setupcheck.Problem, Title: "Add the connection"}, s.ciOfferFailed(repo))
	add(setupcheck.Row{Key: setupcheck.KeyStatusIssue, State: setupcheck.Problem}, s.statusIssueProblem(repo))
	add(s.mergeQueueRow(ctx, repo))
	add(s.trainRow(ctx, repo))
	add(s.rerunRow(ctx, repo))
	add(s.droppedStatusRow(ctx, repo))
	add(s.saveWorkRow(ctx, repo, false))
	off := s.putOff(ctx, repo)
	add(s.agentsTakeTasksRow(ctx, repo, off))
	putOff = slices.ContainsFunc(rows, func(r setupcheck.Row) bool { return hiddenPutOff(r, off) })

	d = setupRows(s.webBase(), repo, "", rows, setupCan{}, off)
	d.Repo, d.NoModes = repo, s.Settings == nil
	d.MergeSaved = s.mergeSaved(ctx, repo)
	fr := firstRunSeenDone
	if !s.firstRunSeenDone(repo) {
		fr = nil
		if s.firstRunOn() {
			fr = s.firstRunSteps(s.firstRunFacts(ctx, repo), "")
		}
		d.Worked, d.Team = s.setupActivity(ctx, repo)
	}
	d.Landing, d.Merged = s.landingNow(ctx, repo) != "", setupMerged(s.Events, repo)
	d.setFlow(fr, false)
	return d, putOff
}

// firstRunSeenDone is the first run once it was seen done: an agent took a
// first task, so it connected and tasks are on (firstRunSteps).
var firstRunSeenDone = &firstRun{Done: true, AgentDone: true, TasksOn: true, Took: true}

// gapPaused reports whether the agent plan's row r is about connections that
// are only paused (agentplan's Sentence ends with it).
func gapPaused(r setupcheck.Row) bool { return strings.HasSuffix(r.Title, " paused") }

// setupNeedOf is the one Needs-you item for todo checks to do after the
// steps are done: one check names itself and opens its card on Setup;
// more than one (or one Setup counts without a card of its own) says how
// many and opens Setup.
func setupNeedOf(repo string, problems []setupcheck.Row, todo int) *setupNeed {
	if todo <= 0 {
		return nil
	}
	if todo == 1 && len(problems) == 1 && problems[0].Title != "" {
		r := problems[0]
		if r.Key == keyAgentPlan {
			if gapPaused(r) {
				return &setupNeed{Text: upperFirst(strings.TrimPrefix(r.Title, "Agents: ")), Action: "Resume", Href: agentsAt(repo, agentspage.Connections), Agents: true}
			}
			return &setupNeed{Text: upperFirst(strings.TrimPrefix(r.Title, "Agents: ")), Action: connectAgent, Href: agentsAt(repo, agentspage.Add), Agents: true}
		}
		anchor := "setup-" + r.Key
		if r.Key == keyAgentsTakeTasks {
			anchor = agentsTakeTasksAnchor
		}
		return &setupNeed{Text: r.Title, Action: "Fix it", Href: setupAt(repo) + "#" + anchor}
	}
	return &setupNeed{Text: plural(todo, "Setup check needs you", "Setup checks need you"), Action: "Open Setup", Href: setupAt(repo)}
}
