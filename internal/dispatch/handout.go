package dispatch

// Review hand-outs (docs/design/launch/README.md, "Mergepace runs the
// team", part 3, "Reviewers per pull request"): a pull request head waiting
// for a reviewer agent is given to one reviewer at a time, either by a
// reviewer start made for it or by a reviewer run's can_merge on it. Each
// hand-out is an event in the repository's log (EventReviewHandedOut), which
// the database keeps, so the open ones are rebuilt from the log after a
// restart and seen the same by every server copy.

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// EventReviewHandedOut is the event kind of a review hand-out
// (events.ReviewHandedOut, which says what its fields hold). The event log
// keeps these, and the verdicts that end them, apart from its busy kinds
// (events.Log.KeptLonger), so they last as long as a hand-out can.
const EventReviewHandedOut = events.ReviewHandedOut

// HandoutIdle is how long a hand-out lasts with no verdict on its head (no
// approval through Mergepace, no review approving or asking for changes).
// After it, the head can be handed out, or started for, again.
const HandoutIdle = 30 * time.Minute

// ReviewParallel is how many reviewers may work on a repository's pull
// requests at once for the "Reviewers at once" setting n (review.parallel):
// 0 (not set) is the default, and so is a value outside the limits (fail
// closed: settings.Settings.Reviewers).
func ReviewParallel(n int) int {
	return settings.Settings{ReviewParallel: n}.Reviewers()
}

// Handout is a pull request head handed to one reviewer run.
type Handout struct {
	PR   int
	Head string
	// Agent is the run's agent name ("" for a start not called in yet);
	// StartID its start ID ("" for a run Mergepace didn't start).
	Agent   string
	StartID string
	At      time.Time
}

// HandoutEvent is the event that records h in repo.
func HandoutEvent(repo string, h Handout) events.Event {
	id := h.StartID
	if id == "" {
		id = "-"
	}
	return events.Event{At: h.At, Repo: repo, Kind: EventReviewHandedOut, PR: h.PR, Agent: h.Agent, Detail: h.Head + " " + id}
}

// holder is who a hand-out is for: its start, or else its agent name.
func (h Handout) holder() string {
	if h.StartID != "" {
		return "start " + h.StartID
	}
	return "agent " + strings.ToLower(strings.TrimSpace(h.Agent))
}

// parseHandout reads a hand-out event; ok is false for any other event or a
// malformed one.
func parseHandout(e events.Event) (Handout, bool) {
	if e.Kind != EventReviewHandedOut || e.PR <= 0 {
		return Handout{}, false
	}
	head, id, ok := strings.Cut(e.Detail, " ")
	if !ok || head == "" || id == "" {
		return Handout{}, false
	}
	if id == "-" {
		id = ""
	}
	return Handout{PR: e.PR, Head: head, Agent: e.Agent, StartID: id, At: e.At}, true
}

// ReviewCounts says whether a review by the git host account login on pull
// request pr counts as a verdict: the merge rules count only reviews from
// accounts with write access, so a drive-by review doesn't end a hand-out,
// and, when they count only another person's approval, none from who built
// pr (#2124). nil counts every review.
type ReviewCounts func(login string, pr int) bool

// verdictOn reports whether e is a verdict on pull request pr at head: an
// approval through Mergepace (Detail is the commit) or a review that
// approved or asked for changes (Detail is the verdict and the commit's
// first 12 characters) from an account counts accepts (nil: any).
func verdictOn(e events.Event, pr int, head string, counts ReviewCounts) bool {
	if e.PR != pr {
		return false
	}
	switch e.Kind {
	case events.Approved:
		return sameCommit(e.Detail, head)
	case events.Review:
		_, commit, _ := strings.Cut(e.Detail, " ")
		return sameCommit(commit, head) && (counts == nil || counts(strings.TrimSpace(e.Agent), e.PR))
	}
	return false
}

// prMoved reports whether e says pull request pr no longer waits at head:
// it was merged or closed, or pushed to (a new head).
func prMoved(e events.Event, pr int, head string) bool {
	if e.PR != pr {
		return false
	}
	switch e.Kind {
	case events.PRMerged, events.PRClosed:
		return true
	case events.PRPushed:
		return !sameCommit(e.Detail, head)
	}
	return false
}

// Why a hand-out ended early (HandoutEnd.Why).
const (
	EndRunEnded   = "run_ended"   // the run sent its final report
	EndNotStarted = "not_started" // the launcher refused or limited the start
)

// HandoutEnd ends a run's hand-outs before their time
// (events.ReviewHandoutEnded): the one of pull request PR at Head, or with
// PR 0 every one the run holds.
type HandoutEnd struct {
	PR   int
	Head string // "" with PR 0
	// StartID names the run when it has one; otherwise Agent does.
	Agent   string
	StartID string
	Why     string
	At      time.Time
}

// HandoutEndEvent is the event that records x in repo.
func HandoutEndEvent(repo string, x HandoutEnd) events.Event {
	head, id := x.Head, x.StartID
	if head == "" {
		head = "-"
	}
	if id == "" {
		id = "-"
	}
	return events.Event{At: x.At, Repo: repo, Kind: events.ReviewHandoutEnded, PR: x.PR, Agent: x.Agent, Detail: head + " " + id + " " + x.Why}
}

// parseHandoutEnd reads a hand-out end event; ok is false for any other
// event, or one that names no run.
func parseHandoutEnd(e events.Event) (HandoutEnd, bool) {
	if e.Kind != events.ReviewHandoutEnded || e.PR < 0 {
		return HandoutEnd{}, false
	}
	parts := strings.Fields(e.Detail)
	if len(parts) < 2 {
		return HandoutEnd{}, false
	}
	x := HandoutEnd{PR: e.PR, Head: parts[0], Agent: e.Agent, StartID: parts[1], At: e.At}
	if len(parts) > 2 {
		x.Why = parts[2]
	}
	if x.Head == "-" {
		x.Head = ""
	}
	if x.StartID == "-" {
		x.StartID = ""
	}
	if x.StartID == "" && strings.TrimSpace(x.Agent) == "" {
		return HandoutEnd{}, false
	}
	return x, true
}

// ends reports whether x ends hand-out h: the same run, the same pull
// request and head (or every one with PR 0), recorded at or after h.
func (x HandoutEnd) ends(h Handout) bool {
	if x.At.Before(h.At) || (x.PR != 0 && (x.PR != h.PR || !strings.EqualFold(x.Head, h.Head))) {
		return false
	}
	if x.StartID != "" {
		return strings.EqualFold(x.StartID, h.StartID)
	}
	return h.StartID == "" && strings.EqualFold(strings.TrimSpace(x.Agent), strings.TrimSpace(h.Agent))
}

// sameCommit reports whether short names commit head: equal, or its first
// 12 characters or more (as the event log keeps commits).
func sameCommit(short, head string) bool {
	short = strings.TrimSpace(short)
	return len(short) >= 7 && strings.HasPrefix(strings.ToLower(head), strings.ToLower(short))
}

// LiveHandouts are the hand-outs in evs (any order) still open at now: a
// hand-out is open for HandoutIdle, until a verdict on its head arrives,
// until its run ends (its final report) or its start is refused, until the
// pull request is merged, closed or pushed to, until its run is handed
// another head (reviewers take one at a time), or until the head is handed
// to another run. At most one is open per head and per run. evs is the
// repository's events of the kinds kept longer (events.Log.KeptLonger):
// its hand-outs and what ends them. Every review counts as a verdict; see
// LiveHandoutsCounting.
func LiveHandouts(evs []events.Event, now time.Time) []Handout {
	return LiveHandoutsCounting(evs, now, nil)
}

// LiveHandoutsCounting is LiveHandouts where a review ends a hand-out only
// when counts accepts its author (nil: every review).
func LiveHandoutsCounting(evs []events.Event, now time.Time, counts ReviewCounts) []Handout {
	var all []Handout
	var ends []HandoutEnd
	// What can end a hand-out (verdicts, the pull request moving), by pull
	// request: each hand-out reads only its own pull request's events, not
	// the whole log (#840).
	byPR := map[int][]events.Event{}
	for _, e := range evs {
		if h, ok := parseHandout(e); ok {
			all = append(all, h)
		} else if x, ok := parseHandoutEnd(e); ok {
			ends = append(ends, x)
		} else if endsHandouts[e.Kind] && e.PR > 0 {
			byPR[e.PR] = append(byPR[e.PR], e)
		}
	}
	// Newest first, so the first one seen per run and per head wins.
	sortNewestFirst(all)
	seenHolder := map[string]bool{}
	seenHead := map[string]bool{}
	var out []Handout
	for _, h := range all {
		holder, head := h.holder(), headKey(h.PR, h.Head)
		newer := seenHolder[holder] || seenHead[head]
		seenHolder[holder], seenHead[head] = true, true
		if newer || now.Sub(h.At) >= HandoutIdle || now.Before(h.At.Add(-time.Minute)) {
			continue
		}
		if !ended(h, byPR[h.PR], ends, counts) {
			out = append(out, h)
		}
	}
	return out
}

// endsHandouts are the event kinds verdictOn and prMoved read.
var endsHandouts = map[string]bool{events.Approved: true, events.Review: true, events.PRMerged: true, events.PRClosed: true, events.PRPushed: true}

// ended reports whether something in evs (h's pull request's events) or
// ends recorded at or after h ends it.
func ended(h Handout, evs []events.Event, ends []HandoutEnd, counts ReviewCounts) bool {
	for _, x := range ends {
		if x.ends(h) {
			return true
		}
	}
	for _, e := range evs {
		if e.At.Before(h.At) {
			continue
		}
		if prMoved(e, h.PR, h.Head) || verdictOn(e, h.PR, h.Head, counts) {
			return true
		}
	}
	return false
}

// EndedIn says which hand-outs recorded in evs are not in live: they were
// already ended (or replaced) when live was read from evs. A hand-out ended
// by a review stays ended, so a later check that counts no review can take
// this answer for the hand-outs it already knew. Hand-outs recorded after
// evs was read are never in it: the answer is false for them.
func EndedIn(evs []events.Event, live []Handout) func(Handout) bool {
	known := map[string]bool{}
	for _, e := range evs {
		if h, ok := parseHandout(e); ok {
			known[h.key()] = true
		}
	}
	for _, h := range live {
		delete(known, h.key())
	}
	return func(h Handout) bool { return known[h.key()] }
}

// key names one hand-out: its head, its run and when it was recorded.
func (h Handout) key() string {
	return headKey(h.PR, h.Head) + " " + h.holder() + " " + strconv.FormatInt(h.At.UnixNano(), 10)
}

// HeldBy is the open hand-out in live held by the run h names (its start,
// or for a run without one, its agent name), if any.
func HeldBy(live []Handout, h Handout) (Handout, bool) {
	for _, o := range live {
		if o.holder() == h.holder() {
			return o, true
		}
	}
	return Handout{}, false
}

// GaveVerdict reports whether the run h names (its start, or for a run
// without one, its agent name) already gave a verdict on pull request h.PR
// at h.Head in evs: an approval through Mergepace, or a review under the
// same name. Review events carry the git host login of the review's author,
// not an agent name, so in practice the approval is what matches. Such a
// run isn't handed that head again: when the rule needs more than one
// reviewer agent, the head is left to another reviewer. evs is
// events.Log.KeptLonger: an approval older than that tail is forgotten,
// which only lets the run be handed the head once more.
func GaveVerdict(evs []events.Event, h Handout) bool {
	return GaveVerdictCounting(evs, h, nil)
}

// GaveVerdictCounting is GaveVerdict where a review counts only when counts
// accepts its author (nil: every review), so a line that doesn't count for
// the merge rules isn't a verdict (#3102).
func GaveVerdictCounting(evs []events.Event, h Handout, counts ReviewCounts) bool {
	for _, e := range evs {
		if !verdictOn(e, h.PR, h.Head, counts) {
			continue
		}
		if h.StartID != "" {
			if _, id, ok := launcher.StartIDFromAgent(e.Agent); ok && strings.EqualFold(id, h.StartID) {
				return true
			}
			continue
		}
		if a := strings.TrimSpace(h.Agent); a != "" && strings.EqualFold(strings.TrimSpace(e.Agent), a) {
			return true
		}
	}
	return false
}

// HandoutFor is the open hand-out of pull request pr at head, if any.
func HandoutFor(live []Handout, pr int, head string) (Handout, bool) {
	for _, h := range live {
		if h.PR == pr && h.Head == head {
			return h, true
		}
	}
	return Handout{}, false
}

// HandedHeads are the heads (headKey) ever handed out in evs, open or not:
// a reviewer was started or handed them.
func HandedHeads(evs []events.Event) map[string]bool {
	out := map[string]bool{}
	for _, e := range evs {
		if h, ok := parseHandout(e); ok {
			out[headKey(h.PR, h.Head)] = true
		}
	}
	return out
}

// headKey names a pull request at one head.
func headKey(pr int, head string) string {
	return strings.ToLower(head) + "#" + strconv.Itoa(pr)
}

// HeadKey is headKey for callers outside the package.
func HeadKey(pr int, head string) string { return headKey(pr, head) }

func sortNewestFirst(hs []Handout) {
	slices.SortStableFunc(hs, func(a, b Handout) int { return b.At.Compare(a.At) })
}

// handoutLocks makes checking for an open hand-out and recording a new one
// a single step for each repository within a server copy: a reviewer's
// can_merge and the dispatcher's reviewer start take it, so the same head
// isn't handed to two runs, while repositories never wait on each other.
// Across server copies the newer hand-out wins (LiveHandouts) and the other
// run is told "taken" on its next call.
var handoutLocks repoLocks

// LockHandouts takes repo's hand-out lock and returns the function that
// gives it back. Hold it from reading the open hand-outs to recording a new
// one, and never across a call to a launcher or the code host.
func LockHandouts(repo string) (unlock func()) { return handoutLocks.lock(repo) }

// HandoutLockEntries is how many repositories have a hand-out lock entry
// (held or waited for), for tests.
func HandoutLockEntries() int { return handoutLocks.size() }

// repoLocks is one mutex per repository (by its lowercased owner/name). An
// entry lives only while someone holds or waits for it, so the map holds at
// most one entry per caller in progress: its size stays bounded however
// many repositories ask over time.
type repoLocks struct {
	mu    sync.Mutex
	locks map[string]*repoLock
}

type repoLock struct {
	mu    sync.Mutex
	users int // holders and waiters; the entry is dropped at 0
}

// lock takes repo's lock and returns the function that gives it back.
func (l *repoLocks) lock(repo string) (unlock func()) {
	key := strings.ToLower(strings.TrimSpace(repo))
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*repoLock{}
	}
	e := l.locks[key]
	if e == nil {
		e = &repoLock{}
		l.locks[key] = e
	}
	e.users++
	l.mu.Unlock()

	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		l.mu.Lock()
		e.users--
		if e.users == 0 {
			delete(l.locks, key)
		}
		l.mu.Unlock()
	}
}

// size is how many repositories have an entry.
func (l *repoLocks) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.locks)
}

// fixRules are the rules whose starts fix an existing pull request.
var fixRules = map[Rule]bool{RuleChanges: true, RuleCIFailing: true, RuleConflict: true, RuleChecks: true}

// recordFixerEvents adds what FixerEvents finds missing to log, only as far
// back as the kept events surely reach (events.KeepLongerFor) and each under
// its own key: older ones leave a busy repository's list, and looking
// further back recorded them again on every run.
func recordFixerEvents(log *events.Log, repo string, now time.Time, starts []Start) {
	for _, e := range FixerEvents(repo, now.Add(-events.KeepLongerFor), starts, log.KeptLonger(repo)) {
		log.AddOnce(e, e.Kind+" "+e.Detail, e.At)
	}
}

// FixerEvents are the history events that starts of fixers still lack in
// evs (the repository's kept events): fixer_started for each fixer start of
// a pull request, and fixer_ended for each whose run ended with no commit
// pushed to the pull request after it started. Recorded once per start: a
// start with an event of that kind already gets no second one. It reads
// only what is saved, so it makes no call to the code host.
//
// An event from before since is never returned: evs may not reach that far
// back, so a missing one there may be recorded already. The caller passes a
// since that evs covers (events.KeepLongerFor), each event measured by its
// own time, not its start's.
func FixerEvents(repo string, since time.Time, starts []Start, evs []events.Event) []events.Event {
	have := map[string]bool{}
	pushed := map[int][]time.Time{}
	for _, e := range evs {
		switch e.Kind {
		case events.FixerStarted, events.FixerEnded:
			id, _ := events.ParseFixerDetail(e.Detail)
			have[e.Kind+" "+id] = true
		case events.PRPushed:
			pushed[e.PR] = append(pushed[e.PR], e.At)
		}
	}
	var out []events.Event
	for _, s := range starts {
		if s.Role != RoleBuilder || !fixRules[s.Rule] || s.PR <= 0 || s.ID == "" {
			continue
		}
		detail := events.FixerDetail(s.ID, string(s.Rule))
		if !s.At.Before(since) && !have[events.FixerStarted+" "+s.ID] {
			out = append(out, events.Event{At: s.At, Repo: repo, Kind: events.FixerStarted, Agent: "Mergepace", PR: s.PR, Task: s.Task, Detail: detail})
		}
		if !s.Ended || s.EndedAt.Before(since) || have[events.FixerEnded+" "+s.ID] {
			continue
		}
		if slices.ContainsFunc(pushed[s.PR], func(t time.Time) bool { return t.After(s.At) && !t.After(s.EndedAt) }) {
			continue
		}
		out = append(out, events.Event{At: s.EndedAt, Repo: repo, Kind: events.FixerEnded, Agent: "Mergepace", PR: s.PR, Task: s.Task, Detail: detail})
	}
	return out
}
