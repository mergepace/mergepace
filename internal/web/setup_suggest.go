package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Setup's one button, "Read my repository and suggest settings" (#6200,
// launch design, "Setup suggestions"). Pressing it starts one improver run
// with rule setup, through the dispatcher's own start path
// (dispatch.Runner.StartSetup). Mergepace never starts it on its own: it
// spends the user's agent budget. What the run sends back are ordinary
// proposals, which stay Apply or Skip under Needs you.

const (
	suggestLabel   = "Read my repository and suggest settings"
	suggestWorking = "Reading your repository…"
)

// setupSuggestPath is the button's route.
func setupSuggestPath(repo string) string { return "/r/" + repo + "/setup-suggest" }

// setupSuggestCard is the card the Setup page shows (template funcs
// "setupSuggest"): nil, so no button and no new step, unless the person
// may change settings, the dispatcher can start the run, and a connection
// can take the improver role. While a setup run works, it says so and has
// no button.
func (s *Server) setupSuggestCard(repo string, canEdit bool) *uiStatus {
	if !canEdit || s.StartSetup == nil || s.Launch.Store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), pageWait(setupSuggestWait))
	defer cancel()
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil || !improverCapable(ls) {
		return nil
	}
	now := s.Now()
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
	if err != nil {
		return nil // fail closed: no button when the starts can't be read
	}
	if dispatch.SetupWorking(dispatch.DecideStarts(starts, nil), now) {
		return &uiStatus{ID: "setup-suggest", Title: suggestWorking,
			Text: "An agent is looking at the repository. Its suggestions show up under Needs you, each with Apply or Skip."}
	}
	return &uiStatus{ID: "setup-suggest", Title: "Want suggestions?",
		Text:   "One agent reads the repository and suggests settings. Nothing changes until you press Apply on a suggestion. It uses some of your agents' budget.",
		Action: &uiAction{Label: suggestLabel, Post: setupSuggestPath(repo), Plain: true, Primary: true}}
}

// setupSuggestWait is how long the page waits to read the connections and
// starts for the button.
const setupSuggestWait = 3 * time.Second

// improverCapable reports whether any of ls is working and serves the
// improver role.
func improverCapable(ls []launcher.Launcher) bool {
	for _, l := range ls {
		if l.Paused || l.Broken != "" {
			continue
		}
		for _, r := range l.Serves() {
			if r == launcher.RoleImprover {
				return true
			}
		}
	}
	return false
}

// setupSuggestPress is POST /r/{owner}/{name}/setup-suggest: a person who
// may change the repository's settings (asked fresh, as the other admin
// forms are; keys can't) starts one setup run, then goes back to Setup.
// Everything it refuses says what to do next.
func (s *Server) setupSuggestPress(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can start this: keys can't. An admin presses the button on the repository's Setup page.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	case !may:
		http.Error(w, "Only the admins of "+repo+" can start this. Ask one of them.", http.StatusForbidden)
		return
	case s.StartSetup == nil:
		http.Error(w, "This server isn't starting agents, so it can't read your repository for suggestions. Ask whoever runs it to turn the dispatcher on.", http.StatusServiceUnavailable)
		return
	}
	res, err := s.StartSetup(r.Context(), repo)
	if err != nil {
		s.Log.Warn("setup: starting the setup run", "repo", repo, "err", err)
		http.Error(w, "Mergepace can't start the run just now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	switch res.Status {
	case dispatch.SetupStarted, dispatch.SetupIsWorking:
		http.Redirect(w, r, setupAt(repo)+"#setup-suggest", http.StatusSeeOther)
	case dispatch.SetupBudget:
		msg := "The agent starts of the last 24 hours are used up, so nothing started."
		if !res.Next.IsZero() {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(res.Next.Sub(s.Now()).Seconds()))))
			msg = fmt.Sprintf("The agent starts of the last 24 hours are used up, so nothing started. The next start is allowed at %s. Press the button again then.", res.Next.UTC().Format("15:04 UTC on 2 Jan"))
		}
		http.Error(w, msg, http.StatusTooManyRequests)
	case dispatch.SetupNoConnection:
		http.Error(w, "No connection can take this work now. Turn on the improver role for a connection on Agents, then press the button again.", http.StatusConflict)
	case dispatch.SetupPaused:
		why := res.Detail
		if why == "" {
			why = "Starting agents is paused for " + repo + "."
		}
		http.Error(w, why+" So nothing started. Press the button again once starts are on.", http.StatusConflict)
	case dispatch.SetupBusy:
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Mergepace is busy starting agents for "+repo+". Press the button again in a minute.", http.StatusServiceUnavailable)
	default:
		msg := res.Detail
		if msg == "" {
			msg = "Nothing was started. Press the button again in a minute."
		}
		http.Error(w, msg, http.StatusBadGateway)
	}
}
