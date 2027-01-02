package web

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// mainGreenUpdateMax is how many pull requests one main_green pass updates
// in a repository (#6025): a burst of failed pull requests is brought back
// a few at a time, never one call each at once. The rest are left to the
// dispatcher's own catch-up, as before.
const mainGreenUpdateMax = 3

// redLeadIn is how long before main's main_red a failed run still counts as
// failed because of main (#6494): main's own run takes as long as the pull
// request's, so a pull request that fails on the same broken main usually
// finishes just before main_red is recorded, and the exact window missed it.
const redLeadIn = 30 * time.Minute

// updateAfterMainGreen runs when main_green is recorded (#6025, part of
// #6024): each open agent pull request whose latest CI failed while main
// was red (the failed run finished between the newest main_red before this
// green and the green itself) gets its branch updated with the same call
// and head check as updateMovedBranch, so its tests run on a main that
// passes. No builder, no claim, no timer: it runs from the event.
//
// It is the same opt-out as branch updates (branch_updates and
// branchUpdatesAllowed); settings that can't be read update nothing (fail
// closed). A pull request with changes asked on its head is left alone
// (changesAskedKept, #1996). A head is updated once: the pr_rerun_after_main event is saved
// (events log, and the database's event-once keys), so a repeated
// main_green, a restart or another server copy doesn't update it again.
func (s *Server) updateAfterMainGreen(ctx context.Context, repo string, green events.Event) {
	if green.Kind != events.MainGreen || s.Router == nil || s.Events == nil {
		return
	}
	if green.At.IsZero() {
		green.At = s.Now()
	}
	failed := s.failedWhileMainRed(repo, green)
	if len(failed) == 0 {
		return
	}
	cfg, err := s.repoConfigChecked(ctx, repo)
	if settingsStop(err) || !cfg.BranchUpdatesOn() || !s.branchUpdatesAllowed(repo) {
		return
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		s.Log.Warn("main is green again: couldn't read the open pull requests; they are brought up to date by the next dispatch", "repo", repo, "err", err)
		return
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return
	}
	s.Events.SharedKnown(repo) // what another server copy recorded counts
	done := s.rerunsAfterMain(repo)
	tried := 0
	for _, p := range open {
		if tried >= mainGreenUpdateMax || ctx.Err() != nil {
			return
		}
		if !failed[p.Number] || p.Draft || p.FromFork || p.HeadSHA == "" || !s.agentPull(ctx, repo, p, cfg) {
			continue
		}
		head := head12(p.HeadSHA)
		if slices.Contains(done[p.Number], head) {
			continue
		}
		if changesAskedKept(s, repo, p.Number, p.HeadSHA) {
			continue // its builder fixes what was asked first (#1996)
		}
		tried++
		if !s.updateMovedBranch(ctx, repo, owner, name, p.Number, p.HeadSHA) {
			continue
		}
		key := "pr_rerun_after_main:" + strings.ToLower(repo) + ":" + head + ":" + strconv.Itoa(p.Number)
		if s.firstEventOnce(repo, key) {
			s.Events.AddOnce(events.Event{At: s.Now(), Repo: repo, Kind: events.PRRerunAfterMain, PR: p.Number, Detail: head}, key, time.Time{})
		}
	}
}

// failedWhileMainRed is the pull requests whose newest test result in the
// event log is a failure that finished while main was red: after the main_red
// before green (less redLeadIn) and before green itself, with no passing result or push
// since. Nothing is read from the code host.
func (s *Server) failedWhileMainRed(repo string, green events.Event) map[int]bool {
	var red time.Time
	for _, t := range mainTurns(s.Events, repo) { // newest first
		if t.Kind == events.MainRed && !t.At.After(green.At) {
			red = t.At
			break
		}
		if t.Kind == events.MainGreen && t.At.Before(green.At) {
			break // main was green before: no red window for this green
		}
	}
	if red.IsZero() {
		return nil
	}
	newest := map[int]events.Event{}
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) { // newest first
		if e.PR <= 0 || e.At.After(green.At) {
			continue
		}
		switch e.Kind {
		case events.CIFailed, events.CIPassed, events.PRPushed, events.PRRerunAfterMain:
			if _, seen := newest[e.PR]; !seen {
				newest[e.PR] = e
			}
		}
	}
	out := map[int]bool{}
	for n, e := range newest {
		if e.Kind == events.CIFailed && !e.At.Before(red.Add(-redLeadIn)) {
			out[n] = true
		}
	}
	return out
}

// rerunsAfterMain is the heads (12 characters) already updated by
// updateAfterMainGreen, per pull request, from the kept events.
func (s *Server) rerunsAfterMain(repo string) map[int][]string {
	out := map[int][]string{}
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if e.Kind == events.PRRerunAfterMain {
				out[e.PR] = append(out[e.PR], e.Detail)
			}
		}
	}
	return out
}

// redWindow is a time main was red: from the main_red event to the next
// main_green (to is zero while main is still red).
type redWindow struct{ from, to time.Time }

func (w redWindow) has(t time.Time) bool {
	return !t.Before(w.from) && (w.to.IsZero() || t.Before(w.to))
}

// redWindows is repo's red windows from the saved main_red and main_green
// events, oldest first. Nothing is read from the code host.
func (s *Server) redWindows(repo string) []redWindow {
	if s.Events == nil {
		return nil
	}
	var out []redWindow
	turns := mainTurns(s.Events, repo) // newest first
	for i := len(turns) - 1; i >= 0; i-- {
		switch t := turns[i]; t.Kind {
		case events.MainRed:
			if n := len(out); n == 0 || !out[n-1].to.IsZero() {
				out = append(out, redWindow{from: t.At})
			}
		case events.MainGreen:
			if n := len(out); n > 0 && out[n-1].to.IsZero() {
				out[n-1].to = t.At
			}
		}
	}
	return out
}

func inRedWindow(ws []redWindow, t time.Time) bool {
	return slices.ContainsFunc(ws, func(w redWindow) bool { return w.has(t) })
}

// ciFailuresSincePush is the times pull request pr's CI failed since its
// last push or passing run, from the saved events (#6026), split by whether
// main was red when each one finished.
func (s *Server) ciFailuresSincePush(repo string, pr int) (red, other int) {
	if s.Events == nil {
		return 0, 0
	}
	ws := s.redWindows(repo)
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) { // newest first
		if e.PR != pr {
			continue
		}
		if e.Kind == events.CIPassed || e.Kind == events.PRPushed {
			break
		}
		if e.Kind == events.CIFailed {
			if inRedWindow(ws, e.At) {
				red++
			} else {
				other++
			}
		}
	}
	return red, other
}

// waitsForMainOnly reports whether pr's CI failed, since its last push, only
// while main was red.
func (s *Server) waitsForMainOnly(repo string, pr int) bool {
	red, other := s.ciFailuresSincePush(repo, pr)
	return red > 0 && other == 0
}

// waitsForMainLine is the held line for an agent pull request whose only
// failures came while main was red.
func waitsForMainLine(pr int) string {
	return fmt.Sprintf("#%d waits for main to be fixed: its tests failed only while main's tests were failing, so no builder is started for it.", pr)
}

// holdForMain takes out of f.CIFailing, while main is red, each pull request
// whose failures all came in that window (no builder is started for it and
// the watchdog doesn't say "No fixer is coming"), and holds it with
// waitsForMainLine. The fix-main pull request stays.
func (s *Server) holdForMain(repo string, f *dispatch.RepoFacts) {
	if !f.MainRed || len(f.CIFailing) == 0 {
		return
	}
	kept := f.CIFailing[:0:0]
	for _, c := range f.CIFailing {
		if !c.FixMain && !c.TaskHeld && s.waitsForMainOnly(repo, c.PR) {
			f.WatchdogHolds = append(f.WatchdogHolds, waitsForMainLine(c.PR))
			continue
		}
		kept = append(kept, c)
	}
	f.CIFailing = kept
}
