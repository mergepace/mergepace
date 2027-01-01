package route

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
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
	if r.keptFor(repo, active) == "" {
		return 0
	}
	return 1
}

// keptFor is the task of the fix a place is kept for (fixSlots), "" for none.
func (r *Router) keptFor(repo string, active []lease.Lease) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.ready[strings.ToLower(repo)]
	if !ok || r.now().Sub(w.at) > fixersWaitingFor {
		return ""
	}
	for _, task := range w.tasks {
		if !slices.ContainsFunc(active, func(l lease.Lease) bool { return strings.EqualFold(l.Task, task) }) {
			return task
		}
	}
	return ""
}

// byHand reports whether a person started agent themselves: a run Mergepace
// started ends its name with its start ID.
func byHand(agent string) bool {
	_, _, started := launcher.StartIDFromAgent(agent)
	return !started
}

// slotsFor is the places agent leaves free for fixes (fixSlots) when it asks
// for new work: none for a person's own agent, since the place is kept from
// what Mergepace starts itself. lends says that it takes the kept one then:
// its claim is noted (lend), so the fix still gets in.
func (r *Router) slotsFor(repo, agent string, active []lease.Lease) (reserve int, lends bool) {
	reserve = r.fixSlots(repo, active)
	if reserve > 0 && byHand(agent) {
		return 0, true
	}
	return reserve, false
}

// lend notes that claim id took the place kept for a fix in repo.
func (r *Router) lend(repo, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keepNote(&r.lent, repo, id == "", id)
}

// lentTo is 1 while task is a fix a place was kept for and a person's own
// agent works in that place (lend): the fix may start one above the target,
// so its run, started for a place that was free, isn't wasted. Else 0.
func (r *Router) lentTo(repo, task string, active []lease.Lease) int {
	if !strings.EqualFold(r.keptFor(repo, active), task) {
		return 0
	}
	r.mu.Lock()
	id := r.lent[strings.ToLower(repo)]
	r.mu.Unlock()
	if id == "" || !slices.ContainsFunc(active, func(l lease.Lease) bool { return l.ID == id }) {
		return 0
	}
	return 1
}

// keptReason says which fix the next free place is kept for.
func (r *Router) keptReason(repo string, snap *snapshot, active []lease.Lease) string {
	fix := "a fix for an open pull request"
	if pr := pullOf(snap, r.keptFor(repo, active)); pr > 0 {
		fix = "the fix of pull request #" + strconv.Itoa(pr)
	}
	return "The next free place is kept for " + fix + ": new work starts once it has one. For more places, raise Most agents at once on Agents › How much."
}

// pullOf is the open pull request that does task (it closes it, or its
// branch is the task), 0 for none.
func pullOf(snap *snapshot, task string) int {
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.fork || task == "" {
			continue
		}
		if strings.EqualFold(f.Branch, task) || slices.Contains(f.closes, issueNumber(task)) {
			return f.PR
		}
	}
	return 0
}
