package web

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// prDecision is pull request p's merge decision for its current head.
//
// With the merge rules check running, the check's kept decision for the
// current head is used however old it is: a webhook, an approval or the
// check's sweep replaces it, and the sweep leaves failing, draft and
// refused pull requests alone on purpose, so asking again on a timer would
// only add reads. Only when there is none for the current head (after a
// restart, or when the rules changed) does it ask the check to look and
// work the decision out here too (one read per head, at most
// dispatchDecides per run, #3611). While a check is queued or running, the
// kept decision may be older than what changed, so it isn't used.
//
// When the check isn't running, nothing else refreshes the decision, so it
// is used while younger than dispatchFreshFor and then made again here, for
// at most dispatchDecides pull requests per run.
func (s *Server) prDecision(ctx context.Context, repo string, p codehost.Change, decides *int) (mergeAnswer, bool) {
	ans, at, ok := s.keptDecision(repo, p.Number)
	ok = ok && ans.Head == p.HeadSHA
	if s.checksOn() && !s.checkOff(repo) {
		if s.checkWaiting(repo, p.Number) {
			return mergeAnswer{}, false
		}
		if ok {
			return ans, true
		}
		// None kept for this head (a restart, or the rules changed): the
		// check is asked to look, and the decision is worked out here too,
		// as can_merge does, so a green pull request waiting for a reviewer
		// isn't skipped until the check has run (#3611).
		s.queueCheck(repo, p.Number)
	}
	if ok && s.Now().Sub(at) < dispatchFreshFor {
		return ans, true
	}
	if *decides >= dispatchDecides {
		return mergeAnswer{}, false
	}
	*decides++
	ans, err := s.decideMerge(ctx, repo, p.Number)
	if err != nil {
		// Not decided until something on it changes (undecidable) is no
		// failure to warn about: its check says why (#2029).
		if !errors.Is(err, errClosed) && !undecidable(err) && ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't decide a pull request; trying next time", "repo", repo, "pr", p.Number, "err", err)
		}
		return mergeAnswer{}, false
	}
	s.savedRulesWait(ctx, &ans)
	s.keepAnswer(ans)
	return ans, ans.Head == p.HeadSHA
}

// maxStartsRead is the most starts the store's RecentStarts answers with.
const maxStartsRead = launcher.MaxStartsRead

// failingTask is prTask read once per head: for a pull request whose CI
// failed or that has a merge conflict, or one waiting for a review while
// claims exist.
func (s *Server) failingTask(ctx context.Context, repo, owner, name string, p codehost.Change) (string, error) {
	key := checkKey(repo, p.Number)
	q := s.queue()
	q.mu.Lock()
	if t, ok := q.dispatch.tasks.get(key); ok && t.head == p.HeadSHA {
		q.mu.Unlock()
		return t.task, nil
	}
	q.mu.Unlock()
	task, d, err := s.prTaskRead(ctx, owner, name, p)
	if err != nil {
		return "", err
	}
	q.mu.Lock()
	q.dispatch.tasks.put(key, taskSeen{head: p.HeadSHA, task: task})
	// The same read says whether the head changes no files (#1135): kept, so
	// noChangesPRs doesn't read the pull request again.
	if d != nil {
		q.dispatch.empty.put(key, emptySeen{head: p.HeadSHA, empty: emptyRead(*d, p.HeadSHA)})
	}
	q.mu.Unlock()
	return task, nil
}

// noChangesPRs lists the pull requests among those f would start a fixer
// for (failing CI or requested changes, nobody holding the task) whose
// current head changes no files: the code host says 0 changed files (#1135).
// It reads each head once (cached): only while read is true, else only what
// was kept. A count that can't be read, or an answer that isn't for this
// head, leaves the pull request out, so a builder starts as before.
func (s *Server) noChangesPRs(ctx context.Context, repo, owner, name string, f dispatch.RepoFacts, open []codehost.Change, read bool) map[int]bool {
	heads := map[int]string{}
	for _, p := range open {
		heads[p.Number] = p.HeadSHA
	}
	prs := map[int]string{}
	for _, c := range f.CIFailing {
		if !c.TaskHeld {
			prs[c.PR] = heads[c.PR]
		}
	}
	for _, c := range f.ChangesRequested {
		if !c.TaskHeld {
			prs[c.PR] = heads[c.PR]
		}
	}
	getter, _ := s.Router.SrcOf(repo).(pullGetter)
	var out map[int]bool
	for pr, head := range prs {
		if head == "" {
			continue
		}
		key := checkKey(repo, pr)
		q := s.queue()
		q.mu.Lock()
		e, ok := q.dispatch.empty.get(key)
		q.mu.Unlock()
		if !ok || e.head != head {
			if !read || getter == nil || ctx.Err() != nil {
				continue
			}
			d, err := getter.GetPull(ctx, owner, name, pr)
			if err != nil {
				if ctx.Err() == nil {
					s.Log.Warn("dispatch: couldn't read a pull request's changed files; builders start as before", "repo", repo, "pr", pr, "err", err)
				}
				continue
			}
			// An answer that doesn't name this head isn't about it (or
			// the host sent no counts): unknown, not empty.
			e = emptySeen{head: head, empty: emptyRead(d, head)}
			q.mu.Lock()
			q.dispatch.empty.put(key, e)
			q.mu.Unlock()
		}
		if e.empty {
			if out == nil {
				out = map[int]bool{}
			}
			out[pr] = true
		}
	}
	return out
}

// forgetSeen drops cached review reads of repo's pull requests that are no
// longer open. (The bounded empty and follow-up marks aren't walked: they
// age out per organization.)
func (s *Server) forgetSeen(repo string, open []codehost.Change) {
	keep := map[string]bool{}
	for _, p := range open {
		keep[checkKey(repo, p.Number)] = true
	}
	prefix := strings.ToLower(repo) + "#"
	q := s.queue()
	q.mu.Lock()
	stale := func(k string) bool { return strings.HasPrefix(k, prefix) && !keep[k] }
	q.dispatch.seen.deleteFunc(stale)
	q.dispatch.tasks.deleteFunc(stale)
	q.dispatch.cleanup.deleteFunc(stale)
	q.mu.Unlock()
}

// ciPassedAt maps each pull request to when its tests last passed, from
// the newest ci_passed event (evs newest first). A pull request with no
// such event in the kept log is missing (zero: not known).
func ciPassedAt(evs []events.Event) map[int]time.Time {
	out := map[int]time.Time{}
	for _, e := range evs {
		if e.Kind != events.CIPassed || e.PR <= 0 {
			continue
		}
		if _, ok := out[e.PR]; !ok {
			out[e.PR] = e.At
		}
	}
	return out
}

// lastMerge is when repo's last pull request merged: the newest pr_merged
// event, else the git host's recently merged pull requests (last 7 days,
// reused for dispatchMergedFor). Zero if none is known.
func (s *Server) lastMerge(ctx context.Context, repo string) (time.Time, error) {
	for _, e := range s.Events.Recent(repo, 1000) { // newest first
		if e.Kind == events.PRMerged {
			return e.At, nil
		}
	}
	now := s.Now()
	key := strings.ToLower(repo)
	q := s.queue()
	q.mu.Lock()
	m, ok := q.dispatch.merged.get(key)
	q.mu.Unlock()
	if ok && now.Sub(m.at) < dispatchMergedFor {
		return m.last, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	recent, err := s.Router.SrcOf(repo).ChangesActiveSince(ctx, owner, name, now.Add(-7*24*time.Hour))
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for _, p := range recent {
		if !p.Merged.IsZero() && p.Merged.After(last) {
			last = p.Merged
		}
	}
	q.mu.Lock()
	q.dispatch.merged.put(key, mergedSeen{at: now, last: last})
	q.mu.Unlock()
	return last, nil
}

// fixCandidates are the pull requests a fixer may be started for, by
// number, with their task: those with requested changes, failing CI, a
// principle that sends them back (#3471, #4032) or a conflict, whose task
// no agent holds.
func fixCandidates(f dispatch.RepoFacts) map[int]string {
	fixes := map[int]string{}
	for _, c := range f.ChangesRequested {
		if !c.TaskHeld {
			fixes[c.PR] = c.Task
		}
	}
	for _, c := range f.CIFailing {
		if !c.TaskHeld {
			fixes[c.PR] = c.Task
		}
	}
	for _, b := range f.SendBack {
		if !b.TaskHeld {
			fixes[b.PR] = b.Task
		}
	}
	for _, c := range f.Conflicts {
		if !c.TaskHeld {
			fixes[c.PR] = c.Task
		}
	}
	for _, c := range f.ChecksMissing {
		if !c.TaskHeld {
			fixes[c.PR] = c.Task
		}
	}
	return fixes
}

// forPerson is RepoFacts.ForPerson: which tasks of the pull requests a
// fixer may be started for are held for a person now (#4393), from the
// router's cached task list. nil when that can't be read (logged): then a
// fixer refused for that waits (fail closed).
func (s *Server) forPerson(ctx context.Context, repo string, f dispatch.RepoFacts) map[string]bool {
	var tasks []string
	for _, task := range fixCandidates(f) {
		if task != "" {
			tasks = append(tasks, task)
		}
	}
	got, err := s.Router.HeldForPerson(ctx, repo, tasks)
	if err != nil {
		s.Log.Warn("dispatch: couldn't read which tasks are held for a person; their fixers refused for that wait", "repo", repo, "err", err)
		return nil
	}
	return got
}

// filesHeld asks the router (route.Router.FixClaimsHeld: the checks
// claim_task makes) which of the pull requests f lists for a fixer would
// have their builder refused its claim for what another claim or pull
// request holds: their files (#973), or a saved wait for another open pull
// request (#4032), by pull request. unread lists the pull requests for
// which that couldn't be read (fail closed: no fixer starts for them this
// run); the others are still read, so one failed read holds only its own
// pull request.
func (s *Server) filesHeld(ctx context.Context, repo string, f dispatch.RepoFacts) (held map[int]string, unread map[int]bool) {
	fixes := fixCandidates(f)
	// A conflicted pull request, or one held only because main moved, also
	// needs a fixer while its own task's files are held by an older pull
	// request: it goes on the waiting list either way, so the older one's
	// claim isn't refused for the newer one's files while the newer one
	// waits for it (#3855). Only the ones whose task isn't held are read
	// for held files below: the others wait for their task.
	waiting := map[int]bool{}
	for pr := range fixes {
		waiting[pr] = true
	}
	for _, c := range f.Conflicts {
		waiting[c.PR] = true
	}
	s.Router.NoteFixersWaiting(repo, waiting)
	holds, errs := s.Router.FixClaimsHeld(ctx, repo, fixes, waiting)
	for pr, h := range holds {
		if held == nil {
			held = map[int]string{}
		}
		held[pr] = h.By
	}
	for pr, err := range errs {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read which files are held; trying next time", "repo", repo, "pr", pr, "err", err)
		}
		if unread == nil {
			unread = map[int]bool{}
		}
		unread[pr] = true
	}
	return held, unread
}
