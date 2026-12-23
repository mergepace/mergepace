package route

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// FilesBusy says whether the files pull request pr changes are held by
// something else right now: another agent's claim or another open pull
// request on a file pr doesn't change yet (firstClashOwn), so a builder
// started to fix pr would be refused its claim. It is the check claim_task
// makes (busyExcept and firstClash), so the dispatcher holds a fixer's
// start for the same reason and keeps no second copy of the rules (#973).
//
// busy is false when pr isn't in flight (its files aren't known) or
// nothing else touches its files. by names what holds them, as a person
// reads it ("PR #12", or "<agent> on <task>"), and blocker is its task ref
// when it has one. A read error is returned for the caller to fail
// closed.
func (r *Router) FilesBusy(ctx context.Context, repo string, pr int) (by, blocker string, busy bool, err error) {
	return r.FilesBusyAmong(ctx, repo, pr, nil)
}

// FilesBusyAmong is FilesBusy for a run that starts fixers for several pull
// requests at once: waiting lists the open pull requests that need a fixer
// too. Two of them that touch each other's files would each wait for the
// other and neither would ever be fixed (#3847), so the older one (the lower
// number) doesn't wait for the newer ones in waiting; the newer one still
// waits for it. A claim never lets go.
func (r *Router) FilesBusyAmong(ctx context.Context, repo string, pr int, waiting map[int]bool) (by, blocker string, busy bool, err error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return "", "", false, hostErr(err)
	}
	var own *InFlight
	for i := range snap.inFlight {
		if snap.inFlight[i].PR == pr {
			own = &snap.inFlight[i]
			break
		}
	}
	if own == nil || len(own.Paths) == 0 {
		return "", "", false, nil
	}
	active, err := r.Leases.ReadActive(repo, r.now())
	if err != nil {
		return "", "", false, err
	}
	// The new builder is nobody yet: no claim of its own to skip.
	skip := func(f InFlight) bool { return f.PR == pr || (f.PR > pr && waiting[f.PR]) }
	// A pull request whose task is set aside holds no files, as in
	// claim_task (#4831): the fixer's start and its claim give one answer.
	held := withoutAside(r.busyExcept(snap, active, "", "", "", skip), r.asideNow(ctx, repo, snap))
	s, clash := firstClashOwn(Task{Ref: "#" + strconv.Itoa(pr), Paths: own.Paths}, held, own.Paths)
	if !clash {
		return "", "", false, nil
	}
	if len(s.Blockers) > 0 {
		blocker = s.Blockers[0]
	}
	return s.With, blocker, true, nil
}

// fixersWaitingFor is how long a list from NoteFixersWaiting counts. The
// dispatcher writes it again every run; a copy of the server that never
// heard it (or one gone stale) holds as before, the stricter answer.
const fixersWaitingFor = 15 * time.Minute

type waitingFixers struct {
	prs map[int]bool
	at  time.Time
}

// NoteFixersWaiting records the open pull requests of repo that need a
// fixer right now, so a claim for the older of two that wait on each other
// isn't refused for the newer one's files (#3847), the same tie-break
// FilesBusyAmong makes. One short list per repository, replaced each run.
func (r *Router) NoteFixersWaiting(repo string, prs map[int]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keepNote(&r.fixers, repo, len(prs) == 0, waitingFixers{prs: maps.Clone(prs), at: r.now()})
}

func (r *Router) fixersWaiting(repo string) map[int]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.fixers[strings.ToLower(repo)]
	if !ok || r.now().Sub(w.at) > fixersWaitingFor {
		return nil
	}
	return w.prs
}

// readyFixers are the tasks of a repository's fixes that will take a place
// of the pace target as soon as they can, and when that was noted.
type readyFixers struct {
	tasks []string
	at    time.Time
}

// NoteFixersReady records the tasks of repo's fixes for open pull requests
// that wait for a place or are about to claim one, as the dispatcher decided
// (dispatch.Decision.FixWaits). New work leaves one place of the pace target
// for them (#5720): a fix takes the next free place before a new task, and
// adds no agent beyond the target. Replaced each dispatcher run; a copy that
// never heard it, or an old one, reserves nothing, so new work is never held
// by a stale list.
func (r *Router) NoteFixersReady(repo string, tasks []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keepNote(&r.ready, repo, len(tasks) == 0, readyFixers{tasks: slices.Clone(tasks), at: r.now()})
}

// keepNote replaces repo's note in *notes, or drops it when it is empty.
// Called with the notes' lock held.
func keepNote[N any](notes *map[string]N, repo string, empty bool, note N) {
	key := strings.ToLower(repo)
	if empty {
		delete(*notes, key)
		return
	}
	if *notes == nil {
		*notes = map[string]N{}
	}
	(*notes)[key] = note
}

// fixSlots is the places of the pace target kept for fixes: at most one,
// only while the dispatcher's note is fresh, and only for a fix none of the
// claims in active already does (it has its place then).
func (r *Router) fixSlots(repo string, active []lease.Lease) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.ready[strings.ToLower(repo)]
	if !ok || r.now().Sub(w.at) > fixersWaitingFor {
		return 0
	}
	for _, task := range w.tasks {
		if !slices.ContainsFunc(active, func(l lease.Lease) bool { return strings.EqualFold(l.Task, task) }) {
			return 1
		}
	}
	return 0
}
