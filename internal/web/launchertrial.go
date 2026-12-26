package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// TryBrokenLaunchers gives each of repo's broken launchers whose trial is
// due (launcher.TrialDue) a Test start, as pressing Test would (#2448):
// when its run calls in, the launcher works again (launcherHealth). A
// paused launcher isn't tried (a person paused it), nor a worker pool
// (its health is per worker key), nor any while starts are paused for
// repo. The dispatcher calls it once per run under the repository's lock
// (dispatch.Runner.TryBroken), with the launchers and the recent starts
// it read, so two server copies don't both try one launcher.
func (s *Server) TryBrokenLaunchers(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start) {
	var broken []launcher.Launcher
	for _, l := range launchers {
		if l.Broken != "" && !l.Paused && l.Kind != launcher.KindWorker {
			broken = append(broken, l)
		}
	}
	if len(broken) == 0 || s.Launch.Store == nil || !s.startsAllowed(repo) {
		return
	}
	byLauncher := map[string][]launcher.Start{}
	for _, st := range starts {
		byLauncher[st.LauncherID] = append(byLauncher[st.LauncherID], st)
	}
	isTest := func(st launcher.Start) bool { return st.Rule == testRule }
	now := s.Now()
	// At most one trial start per run: each may wait for its launcher's
	// answer, and the run's own starts come after it. A launcher that
	// can't start at all (its kind missing, its secret unreadable, its
	// hourly limit reached) records no start, so the next due one is tried
	// in the same run instead.
	for _, l := range broken {
		if ctx.Err() != nil {
			return
		}
		if !launcher.TrialDue(l.ID, byLauncher[l.ID], isTest, now) {
			continue
		}
		if lk, ok := s.Launch.Store.(sharedTrialStore); ok && l.Shared() {
			// A launcher at an organization or a project is tried by one
			// repository at a time, counting every repository's starts
			// again once its lock is held.
			var tried bool
			err := lk.WithLauncherLock(ctx, l.ID, func(lctx context.Context) error {
				all, err := lk.SharedStarts(lctx, []string{l.ID}, now.Add(-dispatch.BudgetWindow))
				if err != nil {
					return err
				}
				if !launcher.TrialDue(l.ID, all, isTest, now) {
					return nil
				}
				if kind, ok := s.Launch.kindFor(l.Kind); ok {
					if _, _, limited := hourlyLimit(kind, l.ID, all); limited {
						return nil
					}
				}
				tried = s.tryBroken(lctx, repo, l)
				return nil
			})
			if err != nil {
				s.Log.Debug("launchers: a broken launcher shared with other repositories can't be tried again now", "launcher", l.ID, "repo", repo, "err", err.Error())
			}
			if tried {
				return
			}
			continue
		}
		if s.tryBroken(ctx, repo, l) {
			return
		}
	}
}

// sharedTrialStore is a LauncherStore that holds a launcher's lock, shared
// by every repository and server copy, and reads its starts in every
// repository (store.DB: WithLauncherLock, SharedStarts).
type sharedTrialStore interface {
	WithLauncherLock(ctx context.Context, id string, fn func(ctx context.Context) error) error
	SharedStarts(ctx context.Context, launcherIDs []string, since time.Time) ([]launcher.Start, error)
}

// tryBroken gives broken launcher l a Test start for repo, as pressing
// Test would, and reports whether a start was made.
func (s *Server) tryBroken(ctx context.Context, repo string, l launcher.Launcher) bool {
	st, out, terr := s.startTest(ctx, l, l.Role)
	if terr != nil {
		s.Log.Debug("launchers: a broken launcher can't be tried again now", "launcher", l.ID, "repo", repo, "err", terr.Error())
		return false
	}
	s.Log.Info("launchers: tried a broken launcher again", "launcher", l.ID, "repo", repo, "start", st.ID, "result", string(out.Result))
	return true
}

// startsAllowed says whether agents may start for repo now: no pause, not
// Watch only, starts not paused, and the pause could be read (fail
// closed), as testAllowed checks for Test.
func (s *Server) startsAllowed(repo string) bool {
	if s.Settings == nil {
		return true
	}
	p, st, err := s.pauseChecked(repo)
	return err == nil && p == nil && st.ModeNow() != settings.ModeWatch && !st.StartsPaused
}

// recordTested logs that who pressed Test on launcher l and a test run
// was sent (whatever the launcher answered), in What happened, as pause
// and resume are (#3247). Mergepace's own trials of a broken launcher
// (TryBrokenLaunchers) aren't logged: no one pressed anything.
func (s *Server) recordTested(l launcher.Launcher, who string) {
	s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherTested, Agent: who, Launcher: l.ID, Detail: describe(l)})
}

// testedNotice is the Agents page's note after a stopped connection's Test
// button sent a run; testedWorkingNotice after a working one's, which
// doesn't need starting again (#3072).
const (
	testedNotice        = "Mergepace sent a test run. The connection starts agents again once that run calls Mergepace, usually within a few minutes. Its row updates by itself."
	testedWorkingNotice = "Mergepace sent a test run. Its row shows Connected once that run calls Mergepace, usually within a few minutes, and updates by itself."
)

// launcherTestPage is POST /r/{owner}/{name}/agents/test with the form
// field "launcher" (a launcher's ID from the page): a repository admin
// (asked fresh, as other admin forms are) tests a stopped launcher, as the
// API's Test does (#1979), then goes back to the Agents page. Keys can't:
// this is a page form.
func (s *Server) launcherTestPage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Test a connection on Agents.", http.StatusForbidden)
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
	id := strings.TrimSpace(r.PostFormValue("launcher"))
	if id == "" || len(id) > 64 || notPlain(id) {
		http.Error(w, "Pick the connection to test from the list on Agents, then try again.", http.StatusUnprocessableEntity)
		return
	}
	match := func(a agentRow) bool { return a.Name == id && a.IsLauncher }
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.rowFail(w, r, repo, match, "Only the admins of "+repo+" can test its connections. Ask one of them.", http.StatusForbidden)
		return
	}
	if s.Launch.Store == nil {
		s.rowFail(w, r, repo, match, launchersNoDBNow, http.StatusServiceUnavailable)
		return
	}
	l, found, err := s.findLauncher(r.Context(), repo, id)
	switch {
	case err != nil:
		s.Log.Warn("launchers: reading a launcher to test", "repo", repo, "err", err)
		s.rowFail(w, r, repo, match, tryAgainText("Couldn't read this connection", "Nothing changed"), http.StatusServiceUnavailable)
		return
	case !found:
		s.rowFail(w, r, repo, match, launcherGone(repo), http.StatusNotFound)
		return
	}
	if !s.startsAllowed(repo) {
		why := s.StartsPausedWhy(repo)
		if why == "" {
			why = "Starting agents is paused for " + repo + "."
		}
		s.rowFail(w, r, repo, match, why+" So Test started nothing. Press Test again once starts are on.", http.StatusConflict)
		return
	}
	_, out, terr := s.startTest(r.Context(), l, l.Role)
	if terr != nil {
		msg, status := terr.msg, terr.status
		if terr.err != nil {
			s.Log.Warn("launchers: page test", "repo", repo, "err", terr.Error())
			msg, status = tryAgainText("Couldn't start the test", "Nothing changed"), http.StatusServiceUnavailable
		}
		s.rowFail(w, r, repo, match, msg, status)
		return
	}
	login, _ := s.userID(r)
	s.recordTested(l, pagePauseBy(login))
	if out.Result == launcher.ResultFailed || out.Result == launcher.ResultLimited {
		// The launcher refused the run: say so, with what it answered, so
		// no one waits for a call-in that won't come.
		msg := "The connection didn't start the test run"
		if d := launcher.CleanReason(out.Detail); d != "" {
			msg += ": " + d
		}
		s.rowFail(w, r, repo, match, strings.TrimRight(msg, ".")+". Fix what's wrong where it runs (an expired token, a turned-off task, a receiver that's down), then press Test again.", http.StatusBadGateway)
		return
	}
	if l.Broken == "" {
		// A working connection: nothing to start again (#3072). Without
		// script its row shows "Testing…", which says the same.
		if s.rowDone(w, r, repo, match, testedWorkingNotice, "") {
			return
		}
		http.Redirect(w, r, agentsAt(repo, agentspage.Connections), http.StatusSeeOther)
		return
	}
	if s.rowDone(w, r, repo, match, testedNotice, "tested=1") {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"/agents?tested=1", http.StatusSeeOther)
}
