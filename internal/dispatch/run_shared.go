package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// launchersFor is the launchers repo's run starts agents through: those in
// force for it when the Store is a LevelStore, else its own. A launcher
// set at a level is labelled with repo for this run (it keeps the
// organization's login as its Repo when stored), so its starts, events
// and Test starts are repo's, as an own launcher's are.
func (r *Runner) launchersFor(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	ls, ok := r.Store.(LevelStore)
	if !ok {
		return r.Store.RepoLaunchers(ctx, repo)
	}
	launchers, err := ls.LaunchersInForce(ctx, repo)
	if err != nil {
		return nil, err
	}
	for i := range launchers {
		if launchers[i].Shared() {
			launchers[i].Repo = repo
		}
	}
	return launchers, nil
}

// withSharedStarts is starts with those of launchers' launchers at a level
// replaced by their starts since since in every repository (this one's
// among them), so their hourly limit, their holds and their broken state
// are counted over every repository using them. starts is returned as is
// when none of launchers is at a level.
func (r *Runner) withSharedStarts(ctx context.Context, launchers []launcher.Launcher, starts []launcher.Start, since time.Time) ([]launcher.Start, error) {
	shared := map[string]bool{}
	var ids []string
	for _, l := range launchers {
		if l.Shared() && !shared[l.ID] {
			shared[l.ID] = true
			ids = append(ids, l.ID)
		}
	}
	ls, ok := r.Store.(LevelStore)
	if len(ids) == 0 || !ok {
		return starts, nil
	}
	all, err := ls.SharedStarts(ctx, ids, since)
	if err != nil {
		return nil, err
	}
	out := make([]launcher.Start, 0, len(starts)+len(all))
	for _, st := range starts {
		if !shared[st.LauncherID] {
			out = append(out, st)
		}
	}
	for _, st := range all {
		if shared[st.LauncherID] {
			out = append(out, st)
		}
	}
	return out, nil
}

// sharedCodeHostLimits holds each launcher at a level whose run, in any
// repository, reported the code host's API limit until its reset, so it
// waits in every repository using it (CodeHostLimits reads this
// repository's own reports only). Nothing without a store that has them.
func (r *Runner) sharedCodeHostLimits(ctx context.Context, p *pool, launchers []launcher.Launcher, since time.Time) error {
	if r.CodeHostLimits == nil {
		return nil
	}
	ls, ok := r.Store.(SharedLimitStore)
	if !ok {
		return nil
	}
	var ids []string
	for _, l := range launchers {
		if l.Shared() && l.Kind != launcher.KindWorker {
			ids = append(ids, l.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	limits, err := ls.SharedCodeHostLimits(ctx, ids, since)
	if err != nil {
		return err
	}
	for _, s := range p.slots {
		if until, ok := limits[s.l.ID]; ok && s.l.Shared() && until.After(s.codeHostUntil) {
			s.codeHostUntil = until
		}
	}
	return nil
}

// sharedRoom re-checks, with launcher s's lock held, that it still has
// room under its hourly limit counting its starts in every repository as
// they are now: another repository may have started it since this run read
// them. It keeps the run's own count (s.hour) in step, and says false, with
// nothing to record, when there is no room or the starts can't be read
// (fail closed: the next run tries again).
func (r *Runner) sharedRoom(ctx context.Context, repo string, s *slot, ls LevelStore, now time.Time) bool {
	all, err := ls.SharedStarts(ctx, []string{s.l.ID}, now.Add(-time.Hour))
	if err != nil {
		r.log().Warn("dispatch: not started: the starts of a connection shared with other repositories can't be read now; the next run tries again", "repo", repo, "launcher", s.l.ID, "err", err)
		return false
	}
	hourAgo := now.Add(-time.Hour)
	n := 0
	for _, st := range all {
		if st.LauncherID == s.l.ID && st.At.After(hourAgo) && (st.Result == launcher.ResultSent || st.Result == launcher.ResultPending) {
			n++
		}
	}
	// s.hour counts the start about to be made (pickFor).
	if limit := s.kind.HourlyLimit(); limit > 0 && n >= limit-NearLimit {
		s.hour = max(s.hour, n)
		return false
	}
	s.hour = max(s.hour, n+1)
	return true
}

// sharedHealth marks each of launchers set at a level broken when its last
// starts, in every repository (starts, from withSharedStarts), never
// called in (launcher.Broken), and working again once its newest start is
// a Test start that called in (launcher.FixedByTest), for every repository
// using it. A repository's own launchers are left to the call-in checks
// (web.Server.CheckLaunchers), as before; so is a worker launcher, which
// is never at a level. Only the server copy whose save changed the
// launcher records the event. launchers is updated in place, so this run
// skips one it just found broken. A save that fails is logged and tried
// again by the next run.
func (r *Runner) sharedHealth(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start, now time.Time) {
	ls, ok := r.Store.(LevelStore)
	if !ok {
		return
	}
	for i := range launchers {
		l := &launchers[i]
		if !l.Shared() || l.Kind == launcher.KindWorker {
			continue
		}
		var mine []launcher.Start
		for _, st := range starts {
			if st.LauncherID == l.ID {
				mine = append(mine, st)
			}
		}
		reason, kind := "", events.LauncherFixed
		if l.Broken == "" {
			broken, why := launcher.Broken(mine, now)
			if !broken {
				continue
			}
			reason, kind = why, events.LauncherBroken
		} else if !launcher.FixedByTest(mine, l.Broken) {
			continue
		}
		changed, err := ls.SetSharedBroken(ctx, l.ID, reason)
		if err != nil {
			r.log().Warn("dispatch: couldn't save whether a shared connection works", "repo", repo, "launcher", l.ID, "err", err)
			continue
		}
		l.Broken = reason
		if !changed {
			continue
		}
		detail := fmt.Sprintf("%s (%s): ", l.ID, levelWords(l.Level))
		if reason != "" {
			detail += reason
		} else {
			detail += "its Test start called Mergepace."
		}
		r.log().Info("dispatch: a shared connection changed state", "repo", repo, "launcher", l.ID, "broken", reason != "")
		if r.Events != nil {
			r.Events.Add(events.Event{Repo: repo, Kind: kind, Agent: "Mergepace", Launcher: l.ID, Detail: detail})
		}
	}
}

// levelWords is where a launcher at a level is set, as people read it.
func levelWords(level string) string {
	if level == launcher.LevelShared {
		return "shared by several repositories, for each of them"
	}
	return "set at the organization, for every repository using it"
}
