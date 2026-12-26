package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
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
	// Only the rows and who may press: not the whole Agents page (the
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
		to := agentsPath(repo)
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
			row.Title = strings.TrimSuffix(l.Text, ": add one on the Agents tab")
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
	return chain.Project.ID, chain.Project.Name
}

// waitsForWork is true when l's kind is a worker that waits for work: the
// run holds no failed answer of it back (dispatch.WaitsForWork).
func (s *Server) waitsForWork(l launcher.Launcher) bool {
	k, ok := s.Launch.kindFor(l.Kind)
	return ok && dispatch.WaitsForWork(k)
}

// tryAgainText is a press on Agents that didn't work and can be pressed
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
