package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/settings"
)

// budgetView is a repository's daily start budget as the API shows it.
type budgetView struct {
	// StartBudget is the starts allowed in any 24 hours ("Agent starts a day").
	StartBudget  int  `json:"start_budget"`
	StartsPaused bool `json:"starts_paused"`
	// StartsPausedWhy says why starts are paused (StartsPausedWhy), left
	// out when they aren't. While the repository's settings can't be read
	// (its ID unknown) StartBudget is 0, and this says why, not a budget.
	StartsPausedWhy string `json:"starts_paused_why,omitempty"`
	// StartsHeld tells what holds the starts apart, as the dispatcher's
	// start_held does: "watch_only" when it is the repository's mode
	// (Watch only), "paused" for any pause, or while the settings can't be
	// read; left out when starts aren't held.
	StartsHeld string `json:"starts_held,omitempty"`
	// StartsToday counts the starts of the last 24 hours that use the
	// budget; BudgetLeft is what remains of it.
	StartsToday int `json:"starts_today"`
	BudgetLeft  int `json:"budget_left"`
}

// StartsHold says what holds repo's starts, from one read of its pause and
// settings: why, in plain words (StartsPausedWhy's), and the dispatcher's hold
// code, dispatch.HoldWatchOnly when it is the repository's mode (Watch
// only: its mode can be read, it is Watch only and nothing is paused) and
// dispatch.HoldPaused for anything else (a pause, the older switch, or a
// pause that can't be read: fail closed). Both are "" when nothing holds
// them. It is the dispatcher's dispatch.Runner.Hold.
func (s *Server) StartsHold(repo string) (why string, code dispatch.HoldCode) {
	if why, code = s.settingsHold(repo); code != "" {
		return why, code
	}
	// Its organization's cap of repositories refused it at the last run:
	// the refusal's words say what to do next.
	if w := s.orgRefusal(repo); w != "" {
		return "No agents start for " + repo + ": " + w, dispatch.HoldPaused
	}
	return "", ""
}

// settingsHold is StartsHold's part read from the repository's pause and
// settings.
func (s *Server) settingsHold(repo string) (why string, code dispatch.HoldCode) {
	if s.Settings == nil {
		return "", ""
	}
	if !s.settingsReady() {
		return "Saved settings are still loading, so Mergepace can't tell yet whether starting agents is paused for " + repo + ".", dispatch.HoldPaused
	}
	p, st, err := s.pauseChecked(repo)
	switch {
	case err != nil:
		return "No agents start for " + repo + ": " + err.Error(), dispatch.HoldPaused
	case p != nil:
		return pauseWords(repo, p), dispatch.HoldPaused
	case st.ModeNow() == settings.ModeWatch:
		return watchWords(repo) + " " + modeTurnOn, dispatch.HoldWatchOnly
	case st.StartsPaused:
		if from := s.startsPausedAbove(repo); from != "" {
			return "Starting agents is paused for " + repo + ", from " + from + ".", dispatch.HoldPaused
		}
		return "Starting agents is paused for " + repo + ".", dispatch.HoldPaused
	}
	return "", ""
}

// StartsPaused reports whether starting agents is paused for repo: there
// is a reason in StartsPausedWhy. While saved settings are still loading
// (or failed to load) a pause can't be read, so it counts as paused: it
// fails closed.
func (s *Server) StartsPaused(repo string) bool {
	return s.StartsPausedWhy(repo) != ""
}

// startBudget is repo's daily start budget in force: its "Agent starts a day",
// else the server's, else dispatch.DefaultBudget (as the dispatcher reads
// it). The settings are those of the repository with its current ID
// (repoConfigSaved: no found entries, which it doesn't read; once this copy
// reads levels, the budget in force at levels, the lowest winning under
// "only stricter", as effectiveConfig gives the dispatcher): a replaced
// repository has the server's; when the ID can't be checked it is 0, as no
// agent starts then (StartsPausedWhy).
func (s *Server) startBudget(ctx context.Context, repo string) int {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) {
		return 0
	}
	n := cfg.Pace.DailyStarts
	if n <= 0 {
		n = dispatch.DefaultBudget
	}
	return n
}

// budgetOf is repo's budget view. starts are its starts since at least 24
// hours ago, launchers its launchers (to know which start only a waiting
// worker).
func (s *Server) budgetOf(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start) budgetView {
	since := s.Now().Add(-dispatch.BudgetWindow)
	var today []launcher.Start
	for _, st := range starts {
		// dispatch.StartsUsed leaves Test starts out (#2584).
		if !st.At.Before(since) {
			today = append(today, st)
		}
	}
	waiting := map[string]bool{}
	for _, l := range launchers {
		if k, ok := s.Launch.kindFor(l.Kind); ok {
			if _, ok := k.(launcher.Availability); ok {
				waiting[l.ID] = true
			}
		}
	}
	why, held := s.StartsHold(repo) // one read: the words and the code agree
	v := budgetView{StartBudget: s.startBudget(ctx, repo), StartsPaused: why != "", StartsPausedWhy: why,
		StartsHeld: string(held)}
	// Counted in the database when the list was cut (a limit above 1,000);
	// when that can't be read the day's starts show as used up, as they
	// hold (fail closed).
	n, _, err := dispatch.UsedToday(ctx, s.Launch.Store, repo, since, today, waiting)
	if err != nil {
		s.Log.Warn("launchers: counting the day's starts", "repo", repo, "err", err)
		n = v.StartBudget
	}
	v.StartsToday = n
	v.BudgetLeft = max(v.StartBudget-v.StartsToday, 0)
	return v
}

// budgetAnswer answers a change with repo's budget view.
func (s *Server) budgetAnswer(w http.ResponseWriter, r *http.Request, repo string) {
	launchers, err := s.Launch.Store.RepoLaunchers(r.Context(), repo)
	var starts []launcher.Start
	if err == nil {
		starts, err = s.Launch.Store.RecentStarts(r.Context(), repo, s.Now().Add(-dispatch.BudgetWindow))
	}
	if err != nil {
		// Saved already: answer without today's starts rather than fail.
		s.Log.Warn("launchers: reading starts after a change", "repo", repo, "err", err)
	}
	writeJSON(w, http.StatusOK, struct {
		Repo string `json:"repo"`
		budgetView
	}{repo, s.budgetOf(r.Context(), repo, launchers, starts)})
}

// setStartBudget is POST /api/v1/launchers/settings. It used to change
// repo's daily start budget ("Agent starts a day" on Agents › How much); it
// is refused now (403), whoever sends it and whatever it asks: the call
// takes only a token, and no token changes settings (projects design,
// "Only people change settings"). Nothing is read or written. The route
// stays so a client is told why and what to do instead.
func (s *Server) setStartBudget(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusForbidden, msgAgentsCantChangeSettings+` The start budget is "Agent starts a day" on Agents › How much.`)
}

// writePauseErr answers a refused pause or resume: what was refused, then
// why and what to do next. The code host not answering (no repository ID)
// or the server being full isn't about the repository's settings; any
// other refusal is a setting that needs fixing (a pause alone skips only
// the check against the server's settings, so it can be refused too):
// the repository's saved ones, or the server's defaults when it has none
// saved (saved false).
func writePauseErr(w http.ResponseWriter, paused, saved bool, err error) {
	what := "Starts weren't resumed: "
	if paused {
		what = "Starts weren't paused: "
	}
	var held *heldSaveError
	switch {
	case errors.As(err, &held):
		// Refused at levels (paused above, or they can't be read).
		writeErr(w, held.code, what+held.msg)
	case errors.Is(err, settings.ErrRepoIDUnknown):
		writeErr(w, http.StatusServiceUnavailable, what+err.Error())
	case errors.Is(err, settings.ErrFull):
		writeErr(w, http.StatusUnprocessableEntity, what+err.Error())
	case !saved:
		writeErr(w, http.StatusUnprocessableEntity, what+pauseDefaultsBroken+err.Error())
	default:
		writeErr(w, http.StatusUnprocessableEntity, what+"the repository's saved settings need fixing first. "+err.Error())
	}
}

// pauseAllStarts is POST /api/v1/launchers/pause-all (paused true) or
// /resume-all (false) with {"repo": "owner/name"}: no agent is started
// for the repository while paused; its launchers keep their own paused
// state. Asking for the state it is already in changes nothing and records
// nothing.
func (s *Server) pauseAllStarts(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !launcherAdmin(w, r) {
			return
		}
		var req struct {
			Repo string `json:"repo"`
		}
		if !readLauncherReq(w, r, &req, `"repo"`) {
			return
		}
		repo, ok := launcherRepo(w, r, req.Repo)
		if !ok || !s.settingsWritable(w) {
			return
		}
		if _, err := s.setStartsPaused(repo, launcherBy, paused); err != nil {
			writePauseErr(w, paused, s.savedOwn(r.Context(), repo), err)
			return
		}
		s.budgetAnswer(w, r, repo)
	}
}

// setStartsPaused pauses (paused true) or resumes starting agents for repo,
// in who's name; the caller has checked access and that saved settings
// are loaded. Asking for the state it is already in changes nothing and
// records nothing (changed false).
//
// Pausing writes the saved row alone, whatever is locked above: pausing is
// never blocked. Resuming also takes the repository's own pause off its
// level (resumeAtLevels), and is refused (a *heldSaveError, nothing
// changed) while a level above pauses starts, or while the levels can't
// be read once this copy reads them (fail closed).
func (s *Server) setStartsPaused(repo, who string, paused bool) (changed bool, err error) {
	var cleared bool
	if !paused {
		if cleared, err = s.resumeAtLevels(repo, who); err != nil {
			return false, err
		}
	}
	before, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
		if st.StartsPaused != paused {
			st.StartsPaused, st.UpdatedBy, st.UpdatedAt = paused, who, s.Now().UTC()
		}
	})
	if err == nil && cleared && before.StartsPaused == after.StartsPaused {
		// Only the level paused starts: resumed there.
		s.Events.Add(events.Event{Repo: repo, Kind: events.LaunchResumed, Agent: who})
		s.afterSettings(repo)
		s.Launch.kick(repo)
		return true, nil
	}
	if err != nil || before.StartsPaused == after.StartsPaused {
		return false, err
	}
	kind := events.LaunchResumed
	if paused {
		kind = events.LaunchPaused
	}
	s.Events.Add(events.Event{Repo: repo, Kind: kind, Agent: who})
	s.afterSettings(repo)
	if !paused {
		s.Launch.kick(repo)
	}
	return true, nil
}

// clearsHold reports whether a hand-out or approval through Mergepace
// recorded with holder (events.Event.Holder) clears start st's reviewer
// hold (ReviewersCantApprove). Start IDs are public, so only the start's
// own run clears it (#2015): through the connector, its run's account
// (account: startAccount, as the hold itself requires; 0 for none);
// through an
// access key, the worker key st was answered to (launcher.Start.Holder),
// or a start key under it, counted as their self-review key (ownKey: the
// worker key, or its setup group); through the start's own approval key
// (#2375), the start's launcher ("launcher:<id>", #2383), and no other.
// own is that key, "" when st went to no worker key: then no other access
// key clears it (fail closed). One recorded
// before its holder was kept ("") clears it as it did then.
func clearsHold(holder, own string, account int64, st launcher.Start) bool {
	switch {
	case holder == "":
		return true
	case strings.HasPrefix(holder, "account:"):
		return account > 0 && holder == lease.AccountHolder(account)
	case strings.HasPrefix(holder, agenttoken.LauncherParentPrefix):
		// The start's own approval key (#2375, #2383): it is bound to its
		// launcher and usable only under its start's name, so it clears
		// that start's hold and no other launcher's.
		return st.LauncherID != "" && holder == agenttoken.LauncherParentPrefix+st.LauncherID
	}
	return own != "" && holder == own
}
