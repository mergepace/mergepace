package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
)

// A recovery check opens on time (#138): when the oldest stuck thing
// hasn't lasted "Recover after" yet, the time it will have (recovery.Due)
// is kept, and the repository's dispatcher run is asked for then, so the
// check opens even if no other event arrives. Events come first: every run
// the dispatcher makes for another reason checks too, and this timer only
// covers the quiet between. It reads no other service: the run it asks
// for is the dispatcher's own.
//
//   - Requests mode (no timers): the time is saved on the due-work
//     scheduler (RecoveryDueJob, one pair per repository), so a
//     restart or another server copy keeps it, and the pair's run asks
//     the dispatcher for a run.
//   - Always mode: one timer per repository, in memory (bounded). A
//     restart forgets it, and the dispatcher's first run for the
//     repository sets it again from the same saved facts.
//
// Either way each dispatcher run sets it again from what that run read, so
// a changed setting or a thing that stopped being stuck never leaves a
// stale time behind: a run that finds nothing due only sets the next one.

// RecoveryJobName names the due-work job and its saved rows.
const RecoveryJobName = "recovery-due"

// recoveryTimers bounds the repositories with a timer on this copy; any
// other repository's check opens at its next dispatcher run, as before.
const recoveryTimers = 5000

// recoveryTimer is one repository's timer in always mode.
type recoveryTimer struct {
	at time.Time
	t  *time.Timer
}

// RecoveryDueJob is the due-work job for recovery's check times, over the
// repositories the dispatcher runs for (repos, from saved data, as the
// dispatcher's own jobs have). cmd/mergepace registers it with them, in
// requests mode. Its pair runs when WakeAt's time comes: it asks for the
// dispatcher's run and has nothing else due.
func (s *Server) RecoveryDueJob(repos func(context.Context) []string) duework.Job {
	return s.recoveryJob(dispatch.RepoList(repos))
}

// recoveryJob is the job over repos.
func (s *Server) recoveryJob(repos func(context.Context) ([]string, error)) duework.Job {
	return duework.Job{
		Name:  RecoveryJobName,
		Repos: repos,
		Run: func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
			// Its run may make the check that waits (recoveryNote), with
			// no request waiting for the helper.
			s.recoveryMemory().markDueRun(repo, s.Now())
			s.Launch.kick(repo)
			return time.Time{}, ctx.Err()
		},
	}
}

// recoveryDueAt keeps that a check for repo is due at at, so the
// dispatcher is run for it then (see the top of the file). A time that has
// passed, or none, keeps nothing.
func (s *Server) recoveryDueAt(ctx context.Context, repo string, at time.Time) {
	now := s.Now()
	if at.IsZero() || !at.After(now) {
		return
	}
	key := strings.ToLower(repo)
	m := s.recoveryMemory()
	m.mu.Lock()
	if cur, ok := m.armed[key]; ok && !cur.After(at) && cur.After(now) {
		// Saved or set already, or an earlier time is (recovery's and the
		// operator cases' differ): no write on every run. The run that
		// earlier time asks for sets the later one again.
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	if s.requestsMode() {
		if s.Due == nil {
			return
		}
		if err := s.Due.WakeAt(ctx, RecoveryJobName, key, at); err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("recovery: couldn't save when the check is due; the next run sets it again", "repo", repo, "err", err)
			}
			return
		}
		s.recoveryArmed(key, at)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.timers) >= recoveryTimers && m.timers[key] == nil {
		return
	}
	if cur := m.timers[key]; cur != nil {
		if !cur.at.After(at) && cur.at.After(now) {
			return // an earlier one is set: its run sets this one again
		}
		cur.t.Stop()
	}
	tm := &recoveryTimer{at: at}
	tm.t = time.AfterFunc(at.Sub(now), func() { s.recoveryFire(key, tm) })
	m.timers[key] = tm
	m.armedPut(key, at)
}

// recoveryArmed notes that at is saved for key.
func (s *Server) recoveryArmed(key string, at time.Time) {
	m := s.recoveryMemory()
	m.mu.Lock()
	m.armedPut(key, at)
	m.mu.Unlock()
}

// armedPut notes at for key, keeping the map bounded (m.mu held).
func (m *recoveryMem) armedPut(key string, at time.Time) {
	if len(m.armed) >= recoveryTimers {
		clear(m.armed) // forgotten: the next run sets its time again
	}
	m.armed[key] = at
}

// recoveryFire is a repository's timer ending: it asks for the
// dispatcher's run, whose check then opens.
func (s *Server) recoveryFire(key string, tm *recoveryTimer) {
	m := s.recoveryMemory()
	m.mu.Lock()
	if m.timers[key] == tm {
		delete(m.timers, key)
		delete(m.armed, key)
	}
	m.mu.Unlock()
	s.goBackground("recovery due", func() { s.Launch.kick(key) })
}
