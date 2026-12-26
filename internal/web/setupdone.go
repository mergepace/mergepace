package web

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/web/agentspage"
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
	// Todo and PutOff are the tab's badge (setupTab).
	Todo   int
	PutOff bool
	// Req is Todo without the optional steps (optionalStep): what counts
	// as "needs you" on Today. An optional step shows as a quiet
	// suggestion instead.
	Req int
	// Done: every required step is done, so the tab is left out.
	Done bool
	// Need is the Needs-you item for what is to do while Done; nil when
	// nothing is (or the steps aren't all done: "Finish setup" then).
	Need *setupNeed
}

// setupNeed is one Needs-you item: what is to do and its one action.
type setupNeed struct {
	Text, Action, Href string
}

// setupStateFor works out repo's setupState from what Setup already holds:
// no read of the code host of its own.
func (s *Server) setupStateFor(ctx context.Context, repo string) setupState {
	var st setupState
	st.Todo, st.PutOff = s.setupTab(ctx, repo)
	st.Done = s.setupStepsDone(ctx, repo)
	st.Req = st.Todo
	if st.Todo > 0 && s.Setup != nil {
		var req []setupcheck.Row
		for _, r := range s.setupProblemRows(ctx, repo) {
			if optionalStep(r) {
				st.Req--
				continue
			}
			if st.Done && r.Key == setupcheck.KeyTaskLabel && !labelMissing(r) {
				// A first task was taken: an empty list is no step left.
				st.Todo--
				st.Req--
				continue
			}
			req = append(req, r)
		}
		if st.Done {
			if row, gap := s.agentPlanRow(repo); gap {
				req = append(req, row)
			}
			st.Need = setupNeedOf(repo, req, st.Req)
		}
	}
	return st
}

// setupStepsDone says whether every required step of repo's Set up is
// done, as the Setup page's 9 steps show them (setFlow). Anything not known
// counts as not done (the tab stays): no check yet, the first run off or
// not seen done, what Mergepace may do here unread.
func (s *Server) setupStepsDone(ctx context.Context, repo string) bool {
	if s.Setup == nil || !s.firstRunOn() {
		return false
	}
	// Turn tasks on, Who works here and Write a first task come from the
	// first run (firstRun.TasksOn, AgentDone, Took), done for good once seen done.
	if !s.firstLabels.wasDone(repo) && s.noted(repo).FirstRunDone.IsZero() {
		return false
	}
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return false
	}
	off := s.putOff(ctx, repo)
	if row, ok := s.agentsTakeTasksRow(ctx, repo, off); ok {
		rows = append(slices.Clone(rows), row)
	}
	return flowStepsDoneSaved(repo, s.webBase(), rows, off, firstRunSeenDone, s.mergeSaved(ctx, repo))
}

// firstRunSeenDone is the first run once it was seen done: an agent took a
// first task, so it connected and tasks are on (firstRunSteps).
var firstRunSeenDone = &firstRun{Done: true, AgentDone: true, TasksOn: true, Took: true}

// flowStepsDone says whether every step of the 9 that isn't optional is
// done, from Setup's rows and the first run: the same steps, worked out
// the same way, as the Setup page shows.
func flowStepsDone(repo, web string, rows []setupcheck.Row, putOff []string, fr *firstRun) bool {
	return flowStepsDoneSaved(repo, web, rows, putOff, fr, false)
}

// flowStepsDoneSaved is flowStepsDone with mergeSaved: the repository saved
// who may merge, which makes step 3 done without the required check (#3660).
func flowStepsDoneSaved(repo, web string, rows []setupcheck.Row, putOff []string, fr *firstRun, mergeSaved bool) bool {
	d := setupRows(web, repo, "", rows, setupCan{}, putOff)
	d.Repo = repo
	d.MergeSaved = mergeSaved
	d.setFlow(fr, false)
	return d.AllDone()
}

// setupProblemRows are repo's Setup checks that are to do, from the same
// rows the tab counts (setupTab): the checker's, usage, reviewers, issue
// templates and agents take tasks.
func (s *Server) setupProblemRows(ctx context.Context, repo string) []setupcheck.Row {
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return nil
	}
	off := s.putOff(ctx, repo)
	if s.setupIDStop(ctx, repo) != nil {
		rows = withoutLabelRow(rows)
	}
	rows = s.withUsageRow(ctx, repo, rows)
	if row, ok := setupcheck.ReviewersRow(s.setupReviewers(ctx, repo)); ok {
		rows = append(slices.Clone(rows), row)
	}
	if more := s.issueTemplateRows(ctx, repo, false); len(more) > 0 {
		rows = append(slices.Clone(rows), more...)
	}
	if row, ok := s.agentsTakeTasksRow(ctx, repo, off); ok {
		rows = append(slices.Clone(rows), row)
	}
	var out []setupcheck.Row
	for _, r := range rows {
		if r.State == setupcheck.Problem && !hiddenPutOff(r, off) && !planBlocked(r) {
			out = append(out, r)
		}
	}
	return out
}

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
			return &setupNeed{Text: upperFirst(strings.TrimPrefix(r.Title, "Agents: ")), Action: "Add an agent", Href: agentsAt(repo, agentspage.Add)}
		}
		anchor := "setup-" + r.Key
		if r.Key == keyAgentsTakeTasks {
			anchor = agentsTakeTasksAnchor
		}
		return &setupNeed{Text: r.Title, Action: "Fix it", Href: repoPath(repo) + "/setup#" + anchor}
	}
	return &setupNeed{Text: plural(todo, "Setup check needs you", "Setup checks need you"), Action: "Open Set up", Href: repoPath(repo) + "/setup"}
}
