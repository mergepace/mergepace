package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// listLaunchers is GET /api/v1/launchers?repo=owner/name. An access key
// may list its own repository's launchers.
func (s *Server) listLaunchers(w http.ResponseWriter, r *http.Request) {
	repo, ok := launcherRepo(w, r, r.URL.Query().Get("repo"))
	if !ok {
		return
	}
	mine, err := s.Launch.Store.RepoLaunchers(r.Context(), repo)
	if err != nil {
		s.storeErr(w, err, "list", launchersCantRead)
		return
	}
	starts, err := s.Launch.Store.RecentStarts(r.Context(), repo, s.Now().Add(-lastStartWindow))
	if err != nil {
		s.storeErr(w, err, "list starts", launchersCantRead)
		return
	}
	last := map[string]launcher.Start{} // launcher ID → newest start
	for _, st := range starts {
		if prev, ok := last[st.LauncherID]; !ok || st.At.After(prev.At) {
			last[st.LauncherID] = st
		}
	}
	out := []launcherView{}
	for _, l := range mine {
		v := viewOf(l)
		if st, ok := last[l.ID]; ok {
			v.LastStart = &startView{At: st.At, Result: string(st.Result)}
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b launcherView) int {
		return cmp.Or(a.Created.Compare(b.Created), strings.Compare(a.ID, b.ID))
	})
	writeJSON(w, http.StatusOK, launcherList{Repo: repo, budgetView: s.budgetOf(r.Context(), repo, mine, starts), Launchers: out})
}

// launcherID reads {id} from the address.
func launcherID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if id == "" || utf8.RuneCountInString(id) > launcher.MaxID || notPlain(id) {
		writeErr(w, http.StatusUnprocessableEntity, "The launcher ID in the address isn't valid. List the launchers to see their IDs.")
		return "", false
	}
	return id, true
}

func notALauncher(w http.ResponseWriter, repo, id string) {
	writeErr(w, http.StatusNotFound, fmt.Sprintf("%s has no launcher %s. List them with GET /api/v1/launchers?repo=%s.", repo, id, repo))
}

// removeLauncher is DELETE /api/v1/launchers/{id}?repo=owner/name. Its
// sealed secret goes with it; its starts are kept.
func (s *Server) removeLauncher(w http.ResponseWriter, r *http.Request) {
	if !launcherAdmin(w, r) {
		return
	}
	id, ok := launcherID(w, r)
	if !ok {
		return
	}
	repo, ok := launcherRepo(w, r, r.URL.Query().Get("repo"))
	if !ok {
		return
	}
	_, _, found, err := s.removeLauncherNow(r.Context(), repo, id, launcherBy, false, "")
	if err != nil {
		s.storeErr(w, err, "remove", launchersCantSave)
		return
	}
	if !found {
		notALauncher(w, repo, id)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed", "id": id})
}

// removeLauncherNow removes repo's launcher id, for a removal by who (the
// API's and the Agents page's Remove share it, so they cancel the same
// things): its sealed secret goes with it, its starts are kept. found is
// false when repo has no such launcher.
//
// A removal that makes reviewer approvals count as another reviewer's
// that didn't (connRemoveLooser: a builder on a reviewer's account goes)
// is judged as a roles change is (#4924). With ask (the page's Remove,
// which shows the "Looser:" lines first), it removes the launcher only
// when confirm is the value those lines confirm (connConfirm): otherwise
// nothing is removed and looser are the lines to ask about. Either way a
// removal that makes approvals count says so in its event (removedDetail),
// so Today › Needs you shows it.
func (s *Server) removeLauncherNow(ctx context.Context, repo, id, who string, ask bool, confirm string) (l launcher.Launcher, looser []string, found bool, err error) {
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return l, nil, false, err
	}
	i := slices.IndexFunc(all, func(o launcher.Launcher) bool { return o.ID == id && strings.EqualFold(o.Repo, repo) })
	if i < 0 {
		return l, nil, false, nil
	}
	l = all[i]
	lines := connRemoveLooser(l, all)
	if ask && len(lines) > 0 && confirm != connConfirm(lines) {
		return l, lines, true, nil
	}
	found, err = s.dropLauncher(ctx, l)
	if err != nil || !found {
		return l, nil, false, err
	}
	s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherRemoved, Agent: who, Launcher: l.ID, Detail: removedDetail(l, len(lines) > 0)})
	s.forgetSameAccount(l.Repo)     // a removed launcher holds nothing
	queueLauncherChecks(s, l, true) // the checks say no reviewer can start now
	return l, nil, true, nil
}

// dropLauncher deletes launcher l with its sealed secret (its starts are
// kept) and cancels the start keys CI jobs got through it, recording
// nothing: removeLauncherNow and Set up again (handover.go) each record
// their own event. found is false when it was already gone.
func (s *Server) dropLauncher(ctx context.Context, l launcher.Launcher) (found bool, err error) {
	id := l.ID
	found, err = s.Launch.Store.DeleteLauncher(ctx, l.Repo, id)
	if err != nil || !found {
		return false, err
	}
	s.cancelLauncherKeys(l)
	return true, nil
}

// cancelLauncherKeys cancels the start keys CI jobs got through the
// removed launcher l.
func (s *Server) cancelLauncherKeys(l launcher.Launcher) {
	id := l.ID
	// Start keys CI jobs already got through it stop working with it. When
	// the database can't be written right now, they stop on this copy at
	// once, and on the others within a few minutes: this copy's next read
	// of the keys (Registry.KeepFresh) cancels every copy's, its next save
	// writes that, and the others read it at their next read. Nothing is
	// left for the person to do.
	if _, err := s.Issued.CancelCIStarts(id, "launcher "+id+" removed", s.Now()); err != nil {
		s.Log.Warn("remove launcher: couldn't cancel its CI start keys in the database yet; they are cancelled at the next read of the keys, within a few minutes",
			"repo", l.Repo, "launcher", id, "err", err)
	}
}

// removedDetail is the Detail of a launcher_removed event for l: the
// launcher as describe says it, then, when removing it makes reviewer
// approvals count as another reviewer's (counts), the same ending a roles
// change has for that (rolesCountsOther). Today › Needs you reads it
// (removedChangeOf, #4924).
func removedDetail(l launcher.Launcher, counts bool) string {
	if counts {
		return describe(l) + rolesCountsOther
	}
	return describe(l)
}

// findLauncher returns repo's launcher id from the store.
func (s *Server) findLauncher(ctx context.Context, repo, id string) (launcher.Launcher, bool, error) {
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return launcher.Launcher{}, false, err
	}
	for _, l := range all {
		if l.ID == id && strings.EqualFold(l.Repo, repo) {
			return l, true, nil
		}
	}
	return launcher.Launcher{}, false, nil
}

// pauseLauncher is POST /api/v1/launchers/{id}/pause (paused true) or
// /resume (false), with {"repo": "owner/name"}. Asking for the state it is
// already in changes nothing and records nothing. It saves only the paused
// field (SetLauncherPaused), so it can't bring back a launcher removed at
// the same moment or clear a broken reason, in this server copy or another.
func (s *Server) pauseLauncher(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !launcherAdmin(w, r) {
			return
		}
		id, ok := launcherID(w, r)
		if !ok {
			return
		}
		var req struct {
			Repo string `json:"repo"`
		}
		if !readLauncherReq(w, r, &req, `"repo"`) {
			return
		}
		repo, ok := launcherRepo(w, r, req.Repo)
		if !ok {
			return
		}
		l, found, err := s.findLauncher(r.Context(), repo, id)
		changed := found && l.Paused != paused
		if err == nil && changed && !paused {
			if code, msg := s.launcherHeldRefusal(repo, id); msg != "" {
				writeErr(w, code, msg)
				return
			}
		}
		if err == nil && changed {
			l.Paused = paused
			found, err = s.Launch.Store.SetLauncherPaused(r.Context(), repo, id, paused)
		}
		if err != nil {
			s.storeErr(w, err, "pause", launchersCantSave)
			return
		}
		if !found {
			notALauncher(w, repo, id)
			return
		}
		if changed {
			kind := events.LauncherResumed
			if paused {
				kind = events.LauncherPaused
			}
			s.Events.Add(events.Event{Repo: l.Repo, Kind: kind, Agent: launcherBy, Launcher: l.ID, Detail: describe(l)})
			if !paused {
				s.forgetSameAccount(l.Repo) // a resume can clear a reviewer hold
				s.Launch.kick(l.Repo)
			}
		}
		writeJSON(w, http.StatusOK, viewOf(l))
	}
}

// launcherHeldRefusal is why launcher id can't be resumed in repo through
// the launcher API now ("" when it can): an agent paused on the Agents page
// holds it (#1493), so resuming it there would start runs the agent's row
// says are stopped. Settings that can't be read refuse too (fail closed).
func (s *Server) launcherHeldRefusal(repo, id string) (code int, msg string) {
	if s.Settings == nil {
		return 0, ""
	}
	if s.Settings.Fresh != nil && s.settingsReady() {
		s.Settings.Fresh(repo)
	}
	_, st, err := s.pauseChecked(repo)
	if err != nil {
		return http.StatusServiceUnavailable, tryAgainText("Couldn't read this repository's paused agents", "The connection stays paused")
	}
	if p := st.LauncherHolder(id); p != nil {
		return http.StatusConflict, "This connection is paused because the agent " + p.Name + " is paused. Resume the agent on Agents."
	}
	return 0, ""
}

// setLauncherTier changes a launcher's tier: {"repo": ..., "tier": ...}.
// Launchers added before tiers are standard until changed here.
func (s *Server) setLauncherTier(w http.ResponseWriter, r *http.Request) {
	if !launcherAdmin(w, r) {
		return
	}
	id, ok := launcherID(w, r)
	if !ok {
		return
	}
	var req struct {
		Repo string `json:"repo"`
		Tier string `json:"tier"`
	}
	if !readLauncherReq(w, r, &req, `"repo" and "tier"`) {
		return
	}
	repo, ok := launcherRepo(w, r, req.Repo)
	if !ok {
		return
	}
	tier := strings.ToLower(strings.TrimSpace(req.Tier))
	if tier == "" || !launcher.ValidTier(tier) {
		writeErr(w, http.StatusUnprocessableEntity, `"tier" must be "light", "standard" or "strong".`)
		return
	}
	l, found, err := s.findLauncher(r.Context(), repo, id)
	changed := found && launcher.TierOf(l) != tier
	if err == nil && changed {
		l.Tier = tier
		found, err = s.Launch.Store.SetLauncherTier(r.Context(), repo, id, tier)
	}
	if err != nil {
		s.storeErr(w, err, "change", launchersCantSave)
		return
	}
	if !found {
		notALauncher(w, repo, id)
		return
	}
	if changed {
		s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherTierChanged, Agent: launcherBy, Launcher: l.ID, Detail: describe(l) + ": now " + tier})
		s.forgetSameAccount(l.Repo) // a tier change can clear a reviewer hold
		s.Launch.kick(l.Repo)
	}
	writeJSON(w, http.StatusOK, viewOf(l))
}

// Messages of the budget and pause-all routes.
const (
	launchersNoSettings = "This server keeps no repository settings, so all starts can't be paused here: pause each launcher instead."
	launchersLoading    = "Saved settings are still loading. Try again in a minute."
	// pauseDefaultsBroken is a refusal for a repository with no saved
	// settings: the server's defaults fail the checks.
	pauseDefaultsBroken = "this repository has no saved settings, and the server's default settings (its .mergepace.yml) need fixing first: fix that file and restart the server, or ask whoever runs it. "
)

// settingsWritable answers 503 while repository settings can't be changed.
func (s *Server) settingsWritable(w http.ResponseWriter) bool {
	switch {
	case s.Settings == nil:
		writeErr(w, http.StatusServiceUnavailable, launchersNoSettings)
		return false
	case !s.settingsReady():
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, launchersLoading)
		return false
	}
	return true
}
