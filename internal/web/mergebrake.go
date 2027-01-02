package web

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergecount"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
)

// The brake on merging (trust design, section 3; #1014), on top of what
// the merge rules allow:
//
//   - No merging while main is red (mainHold): while tests fail on the
//     default branch, or that can't be read (fail closed), nothing merges
//     except the fix for main, recognised only from Mergepace's records
//     (route.MainState.FixPulls: the pull request of a claimed fix-main
//     task; and the revert Mergepace opened by itself for this break,
//     mainStateFor, #5308). The merge rules check says so ("Waiting: tests are failing on
//     main (since 14:10)"), can_merge says no and Mergepace doesn't merge.
//   - Merges per hour (merge.max_per_hour): once that many agent pull
//     requests merged in the last hour, can_merge says no and Mergepace
//     doesn't merge until the hour has room.
//     The count comes from pr_merged webhook events, and GitHub doesn't
//     send a delivery again that Mergepace dropped as busy: for an hour
//     after a signed delivery for a repository was dropped, the brake
//     counts that repository as at its cap (deliveryHold; fail closed,
//     #1629). The hold is saved in the database (Server.MergeHolds), so
//     every server copy and a restart see it (#3378); a saved hold that
//     can't be read counts as held. It ends sooner once the code host said
//     which pull requests merged in the last hour, which are then counted
//     (readMissedMerges, internal/mergecount, #510).
//   - Stop after a bad merge (merge.stop_after_break): when an agent pull
//     request's merge is followed by red main within 30 minutes, can_merge
//     says no and Mergepace doesn't merge until a person resumes merging or
//     (until_green) main is green again for 30 minutes (from main_green
//     events, or from main read green when none was made, #3925). The stop is kept
//     in the repository's saved settings (settings.MergeStop), so it
//     survives a restart.
//
// Neither the cap nor the stop holds the fix for main (fixForMain, #1265),
// recognised as for main red: otherwise main couldn't turn green while the
// stop waits for it to, and the fix couldn't merge until it did.
//
// The cap and the stop hold Mergepace's merges and agents', never people's:
// the merge rules check isn't changed by them, as for a pause (section 5,
// "Never lock people out").

const (
	// brakeReadFor bounds reading main for a can_merge answer.
	brakeReadFor = 20 * time.Second
	// brakeRecheckEvery is how often pull requests the brake held are
	// looked at again, so they are checked (and merged) soon after it lifts.
	brakeRecheckEvery = time.Minute
	// brakeHeldRepos and brakeHeldPerRepo bound the held pull requests
	// remembered for that; past brakeHeldRepos the least recently used
	// repository of the organization with the most goes first.
	brakeHeldRepos   = 1000
	brakeHeldPerRepo = 200
	// brakeOwnRepos bounds the repositories whose own merges are counted
	// in memory (each keeps at most an hour of them, at most
	// mergerule.MaxMaxPerHour).
	brakeOwnRepos = 5000
	// brakeStopsMax bounds the stops kept in memory when there are no
	// saved settings, and the bad-merge decisions kept; past it the least
	// recently used repository of the organization with the most goes
	// first.
	brakeStopsMax = 5000
	// brakeDropsMax bounds the repositories whose dropped deliveries are
	// remembered (deliveryHold); past it every repository is held.
	brakeDropsMax = 5000
	// dropHeldFor is how long a dropped delivery holds its repository at
	// the cap: the hour the cap counts.
	dropHeldFor = time.Hour
	// dropReadFor bounds reading or saving a hold in the database
	// (Server.MergeHolds).
	dropReadFor = 5 * time.Second
	// missedReadsMost bounds the repositories whose merges one brake sweep
	// reads after a missed update (readMissedMerges); the rest wait a
	// minute for the next.
	missedReadsMost = 10
	// unnamedShownFor is how long a page read reuses a "not bad" for a
	// red that names no pull request (badMergeKept): pages read the stop
	// every few seconds, and finding it means looking through the
	// repository's merges. Merge decisions never reuse it.
	unnamedShownFor = 30 * time.Second
)

// brakeState is a server copy's memory for the brake (in checkQueue).
type brakeState struct {
	// own: Mergepace's own merges in the last hour, per lower-case
	// repository, oldest first: counted until their pr_merged event shows.
	own map[string][]ownMerge
	// held: pull requests the brake held, per lower-case repository, with
	// the repository's name as spelled and since when each was held. At
	// most brakeHeldRepos repositories, evicted per organization (#5567):
	// an evicted one is only not looked at again early; its pull requests
	// are still checked on their next event.
	held *listcache.LRU[string, *heldRepo]
	// stops: stops after a bad merge, per lower-case repository, when
	// there are no saved settings to keep them in. At most brakeStopsMax,
	// evicted per organization (#5567): an evicted stop is worked out again
	// from the event log by the next merge decision (stopNow), as after a
	// restart.
	stops *listcache.LRU[string, *settings.MergeStop]
	// bad: per lower-case repository, whether its newest main_red counted
	// as a bad merge, decided once (badMergeOnce). At most brakeStopsMax,
	// evicted per organization: an evicted one is decided again, which
	// can only find more agent merges (fail closed).
	bad *listcache.LRU[string, badDecision]
	// unnamed: per lower-case repository, a "not bad" for its newest
	// main_red that names no pull request, and until when page reads may
	// reuse it (unnamedShownFor). At most brakeStopsMax repositories,
	// evicted per organization.
	unnamed *listcache.LRU[string, unnamedDecision]
	// dropped: per lower-case repository, when Mergepace last dropped a
	// signed delivery for it as busy (noteDroppedDelivery); droppedAll,
	// when one was dropped while dropped was full, holds every
	// repository. Entries older than dropHeldFor are pruned when full.
	dropped    map[string]time.Time
	droppedAll time.Time
	// missed keeps the reads that end those holds, when there is no
	// database (holdReads).
	missed mergecount.Memory
	// fresh: per lower-case repository, the pull requests the fresh-base
	// rule let through lately (freshTake, #3757), when there is no
	// database (Server.FreshPasses keeps them otherwise, #3807). At most
	// freshReposMax repositories, freshPerRepoMax each.
	fresh map[string][]freshPass
	// freshHeld: per lower-case repository, the pull requests the
	// fresh-base rule holds now and its words, for Stuck (freshHeldOf), as
	// this copy made or read them (they are saved too, #3807). At most
	// freshReposMax repositories, freshPerRepoMax each.
	freshHeld map[string]map[int]freshHeldRec
	// nextToMerge: per lower-case repository, the pull request holding its
	// "next to merge" slot (nextToMerge, #5117), when there is no database
	// (Server.FreshPasses keeps it otherwise). At most freshReposMax
	// repositories.
	nextToMerge map[string]nextSlot
	// rechecking: brakeRecheck's sweep of every repository is running.
	rechecking bool
	// recheckBusy: per lower-case repository, a brakeRecheck run is on
	// it, and whether another asked meanwhile to look again. Bounded by
	// the runs going at once.
	recheckBusy map[string]bool
}

// badDecision is badMerge's answer for one main_red event.
type badDecision struct {
	at  time.Time
	pr  int
	bad bool
}

// heldRepo is one repository's pull requests the brake held (brakeState.held).
type heldRepo struct {
	name string            // as spelled
	prs  map[int]time.Time // since when each was held
}

// heldPRs is the pull requests the brake holds in the repository k (lower
// case) and since when, or nil; q.mu is held.
func (b *brakeState) heldPRs(k string) map[int]time.Time {
	if h, ok := b.held.Get(k); ok {
		return h.prs
	}
	return nil
}

type unnamedDecision struct {
	at    time.Time
	until time.Time
}

// ownMerge is a place Mergepace took in an hour's merges for its own merge
// of pr, at at (reserveMerge). Every place counts for the hourly cap; only
// a merged one (the code host answered Mergepace's merge without an error,
// confirmMerge) frees the pull request's folders for the fresh-base rule
// (mergedLocked, #1887). One still merging, or in the code host's merge
// queue, keeps them until the code host's answer or its pr_merged event.
type ownMerge struct {
	pr     int
	at     time.Time
	merged bool
}

// mergeLogLimits are a server's limits on the merge brake's and
// Mergepace's merging's log lines (Server.mergeLogs), each one line a
// minute per repository (#2224).
type mergeLogLimits struct {
	once sync.Once
	// brake: the brake's log lines.
	brake *warnLimiter
	// claims: "claim history unavailable" for Mergepace's merging
	// (mergeby.go).
	claims *warnLimiter
}

// mergeLogLimits is s's mergeLogLimits, made on first use; they go away
// with the Server, so servers in one process don't share them.
func (s *Server) mergeLogLimits() *mergeLogLimits {
	l := &s.mergeLogs
	l.once.Do(func() {
		l.brake = &warnLimiter{every: time.Minute, max: maxHistoryWarnings}
		l.claims = &warnLimiter{every: time.Minute, max: maxHistoryWarnings}
	})
	return l
}

// ---- No merging while main is red -------------------------------------------

// mainHold holds ans while tests fail on main, or whether they do can't be
// read, unless ans's pull request is the fix for main. It reports whether
// it held ans. Without a router (no API) there is nothing to read main
// with, and nothing is held.
func (s *Server) mainHold(ctx context.Context, ans *mergeAnswer) bool {
	return s.mainHoldPaused(ctx, ans, false)
}

// mainHoldPaused is mainHold for an answer pauseMerge may have held first
// (paused): then the pause's words come first (holdAnswer).
func (s *Server) mainHoldPaused(ctx context.Context, ans *mergeAnswer, paused bool) bool {
	if s.Router == nil || ans.Head == "" {
		return false
	}
	ms, err := s.mainStateFor(ctx, ans.Repo, ans.PR)
	return s.mainHoldState(ans, paused, ms, err)
}

// mainHoldState is mainHoldPaused with main already read (ms, err), so a
// caller that needs it again (brakeHold) reads it once. It records on ans
// whether its pull request is the fix for main (fixMain), for
// mergeAllowed.
func (s *Server) mainHoldState(ans *mergeAnswer, paused bool, ms route.MainState, err error) bool {
	ans.fixMain = isFixForMain(ms, err, ans.PR)
	var title, why, needs string
	var words checkmsg.Hold
	switch {
	case err != nil || !ms.Known:
		title = "Waiting: can't tell yet whether tests pass on main"
		why = "Mergepace couldn't read whether tests pass on main just now, so nothing merges until it can."
		needs = "Nothing to do: Mergepace reads main again within a minute."
		words = checkmsg.MainUnread
	case !ms.Red || slices.Contains(ms.FixPulls, ans.PR):
		return false
	default:
		since := sinceText(s.mainRedSince(ans.Repo), s.Now())
		w := mainFailingWords(ms.Failing)
		title = "Waiting: " + w.what + " on main (since " + since + ")"
		why = w.What + " on main (since " + since + "), so nothing merges but the fix for main."
		needs = w.again + w.hint + " Meanwhile only the pull request of the claimed fix-main task may merge."
		words = checkmsg.MainRed(w.What, since, false)
		if slices.Contains(ms.Unrecognised, ans.PR) {
			// It says it fixes main, but Mergepace's records don't make it
			// the fix (#3061): say why it waits, and what would let it go.
			needs = w.again + " This pull request says it fixes main, but it isn't on the branch Mergepace gave the fix-main task, so it waits like any other: move its change to that branch, or close it."
			words = checkmsg.MainRed(w.What, since, true)
		}
	}
	ans.brake, ans.hold = title, words
	holdAnswerBy(ans, why, needs, paused, s.mergesItselfFor(ans))
	s.noteHeld(ans.Repo, ans.PR)
	return true
}

// failingWords is how the main-red hold names what fails on main
// (mainFailingWords): what (lower case, for the check's title), What (for a
// sentence's start), passes ("tests pass", "\"deploy\" passes"), again
// (what lets merges go on) and hint (what to do when no code change can
// fix it; empty when nothing is named).
type failingWords struct{ what, What, passes, again, hint string }

// mainFailingWords names main's failing workflows (route.MainState.Failing)
// in the main-red hold (#270) and on Today (#309): a failing deploy says
// "deploy" failed on main, not that tests fail, so a person can tell the
// two apart. Mergepace can't tell a test run from any other run on main,
// so the hint never calls a run a test or not one: it fits a failing
// test and a failing deploy alike. With no names (an older saved read, or
// runs without names) it says what it always said. Wording only: the hold
// starts and ends as before.
func mainFailingWords(names []string) failingWords {
	if len(names) == 0 {
		return failingWords{what: "tests are failing", What: "Tests are failing", passes: "tests pass", again: "Tests pass on main again."}
	}
	list := route.FailingList(names)
	w := failingWords{what: list + " failed", What: list + " failed", passes: list + " passes",
		hint: " If no code change can fix it (a deploy's settings, say), fix what made it fail and re-run it on main."}
	if len(names) > 1 {
		w.passes = list + " pass"
		w.hint = " If no code change can fix one (a deploy's settings, say), fix what made it fail and re-run it on main."
	}
	w.again = w.passes + " on main again."
	return w
}

// fixForMain says whether pr is the fix for main's current break in repo:
// main is red and pr is the pull request of a fix-main task claimed for it
// (route.MainState.FixPulls), as mainHold lets it merge. Only Mergepace's
// own records count, never what the pull request says or its labels.
// Without a router, or when main can't be read, nothing is (fail closed).
func (s *Server) fixForMain(ctx context.Context, repo string, pr int) bool {
	if s.Router == nil || pr <= 0 {
		return false
	}
	ms, err := s.mainStateFor(ctx, repo, pr)
	return isFixForMain(ms, err, pr)
}

// mainStateFor is the router's MainState of repo for pull request pr's
// merge decision. While main is red, pr is in FixPulls too when it is the
// revert Mergepace opened by itself for this break (ownRevertFixesMain,
// #5308): the undo of the merge that broke main is the fix for main, so
// neither the main-red hold nor the stop and the cap keep it from merging.
// It still goes through the merge rules like any change. Nothing else
// changes: every other pull request is held as before.
func (s *Server) mainStateFor(ctx context.Context, repo string, pr int) (route.MainState, error) {
	ms, err := s.Router.MainState(ctx, repo)
	if err == nil && ms.Known && ms.Red && pr > 0 && !slices.Contains(ms.FixPulls, pr) && s.ownRevertFixesMain(ctx, repo, pr) {
		ms.FixPulls = append(slices.Clone(ms.FixPulls), pr)
	}
	return ms, err
}

// isFixForMain is fixForMain with main already read (ms, err).
func isFixForMain(ms route.MainState, err error, pr int) bool {
	return pr > 0 && err == nil && ms.Known && ms.Red && slices.Contains(ms.FixPulls, pr)
}

// mainRedSince is since when main has been red in repo: the newest
// main_red when no main_green came after it, otherwise since this server
// first saw it red (mainRedSeen).
func (s *Server) mainRedSince(repo string) time.Time {
	if ts := mainTurns(s.Events, repo); len(ts) > 0 && ts[0].Kind == events.MainRed {
		return ts[0].At
	}
	return mainRedSeen.since(repo, true, s.Now())
}

// mainTurns is repo's main_red and main_green events, newest first. They
// are kept longer (events.KeptLonger), so a busy repository's other events
// don't push them out; Recent is read too, each event once.
func mainTurns(log *events.Log, repo string) []events.Event {
	type key struct {
		kind, detail string
		at           time.Time
		pr           int
	}
	seen := map[key]bool{}
	var out []events.Event
	for _, list := range [][]events.Event{log.KeptLonger(repo), log.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			k := key{e.Kind, e.Detail, e.At, e.PR}
			if (e.Kind == events.MainRed || e.Kind == events.MainGreen) && !seen[k] {
				seen[k] = true
				out = append(out, e)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// sinceText is t for "since …": the time alone on the same day (UTC),
// else the day and time.
func sinceText(t, now time.Time) string {
	if t.UTC().Format(time.DateOnly) == now.UTC().Format(time.DateOnly) {
		return t.UTC().Format("15:04") + " UTC"
	}
	return whenText(t)
}

// holdAnswer makes ans "not now" for why: the rules' own words follow, and
// what they still need after needs. An allowed answer says who merges it
// once the hold ends without promising Mergepace does (holdAnswerBy with
// own false): the brake's holds (brakeHold) say it from mergesItself.
func holdAnswer(ans *mergeAnswer, why, needs string, paused bool) {
	holdAnswerBy(ans, why, needs, paused, func() bool { return false })
}

// Who merges an allowed pull request once a hold ends (#1622): "it merges
// once this ends" only when Mergepace itself merges it (mergesItself);
// otherwise nobody does by themselves, so the answer names who must.
const (
	holdEndsOwn    = "The merge rules allow it, so it merges once this ends."
	holdEndsOthers = "The merge rules allow it; once this ends, the agent or a person with write access merges it."
	// sharedUnknownNeeds is what an answer sharedHeld holds needs.
	sharedUnknownNeeds = "Nothing to do: ask again in a minute."
)

// holdAnswerBy is holdAnswer, with own saying whether Mergepace itself
// merges ans's pull request once the hold ends. own is asked only for an
// allowed answer that isn't paused, the one place its words show.
func holdAnswerBy(ans *mergeAnswer, why, needs string, paused bool, own func() bool) {
	ans.wasAllowed = ans.wasAllowed || ans.Allowed
	switch {
	case paused:
		// pauseMerge held the answer first: the pause's words and its next
		// action come first, as holdChanges does, since nothing merges
		// before the resume. Then the brake's.
		ans.Why = strings.TrimSpace(ans.Why + " " + why)
		if strings.TrimSpace(ans.Needs) == "" {
			ans.Needs = needs
		} else {
			ans.Needs += " Then: " + needs
		}
	case ans.Allowed:
		rule := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(ans.Why), "It can be merged now."))
		ends := holdEndsOthers
		if own() {
			ends = holdEndsOwn
		}
		ans.Why = strings.TrimSpace(why + " " + rule + " " + ends)
		ans.Needs = needs
	default:
		ans.Why = strings.TrimSpace(why + " " + ans.Why)
		if strings.TrimSpace(ans.Needs) != "" {
			needs += " Then: " + ans.Needs
		}
		ans.Needs = needs
	}
	ans.Allowed, ans.MergeWith = false, ""
}

// mergesItselfFor is mergesItself for a held answer, read within
// brakeReadFor, as holdAnswerBy asks it.
func (s *Server) mergesItselfFor(ans *mergeAnswer) func() bool {
	return func() bool {
		ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
		defer cancel()
		return s.mergesItself(ctx, *ans)
	}
}

// ---- Merges per hour ---------------------------------------------------------

// mergesLastHourLocked counts the agent pull requests merged in repo in the
// hour before now, each once: pr_merged events of agent pull requests (by
// Mergepace, or by an agent after can_merge), Mergepace's own merges whose
// event hasn't come yet, and those read after a missed update (read). The
// caller holds the check queue's lock (b is its brakeLocked).
func (s *Server) mergesLastHourLocked(b *brakeState, repo string, now time.Time, read []mergecount.Merge) int {
	k := strings.ToLower(repo)
	own := b.own[k][:0:0]
	var merges []mergecount.Merge
	for _, m := range b.own[k] {
		if now.Sub(m.at) < time.Hour {
			own = append(own, m)
			merges = append(merges, mergecount.Merge{PR: m.pr, At: m.at})
		}
	}
	if len(own) == 0 {
		delete(b.own, k)
	} else {
		b.own[k] = own
	}
	return mergecount.LastHour(now, merges, read, s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo))
}

// capFull says whether repo merged as many agent pull requests in the last
// hour as policy allows (merge.max_per_hour), with that count and the cap.
// While a dropped delivery holds repo (deliveryHold) the count is at least
// the cap.
func (s *Server) capFull(repo string, policy mergerule.Policy) (full bool, n, most int) {
	saved := s.savedDropHold(repo)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	most = policy.MergesPerHour()
	now := s.Now()
	n = s.mergesLastHourLocked(b, repo, now, saved.read.Merges)
	if _, held := droppedLocked(b, repo, now, saved); held {
		n = max(n, most)
	}
	return n >= most, n, most
}

// noteDroppedDelivery notes that a signed delivery for repo was dropped as
// busy now: its pr_merged event may never come, so the cap counts repo as
// full for dropHeldFor (deliveryHold), or until the merges of the last hour
// were read (readMissedMerges). The hold is kept in this copy's
// memory and saved in the database (MergeHolds), so the other copies and a
// restart hold repo too (#3378). A delivery naming no repository holds
// none.
func (s *Server) noteDroppedDelivery(repo string) {
	if repo == "" {
		return
	}
	// Microseconds, as the database keeps them: the hold's time is the key
	// of the read that ends it (mergecount.Read).
	now := s.Now().Truncate(time.Microsecond)
	s.noteDroppedMemory(repo, now)
	if s.MergeHolds == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dropReadFor)
	defer cancel()
	if err := s.MergeHolds.NoteMergeHold(ctx, repo, now, now.Add(-dropHeldFor)); err != nil && s.mergeLogLimits().brake.allow(repo, now) {
		// This copy still holds repo from its memory.
		s.Log.Warn("merge brake: couldn't save the hold after a dropped delivery; other server copies may not hold merges here", "repo", repo, "err", err)
	}
}

// noteDroppedMemory is noteDroppedDelivery in this copy's memory.
func (s *Server) noteDroppedMemory(repo string, now time.Time) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	k := strings.ToLower(repo)
	if _, ok := b.dropped[k]; !ok && len(b.dropped) >= brakeDropsMax {
		for r, at := range b.dropped {
			if now.Sub(at) >= dropHeldFor {
				delete(b.dropped, r)
			}
		}
		if len(b.dropped) >= brakeDropsMax {
			// Forgetting one would let its merges through: hold all.
			b.droppedAll = now
			return
		}
	}
	b.dropped[k] = now
}

// deliveryHold says until when a dropped delivery holds repo at its cap,
// if one does now: one this copy dropped, or one saved by any copy
// (MergeHolds). While the saved holds can't be read, repo is held for
// dropHeldFor from now (fail closed).
func (s *Server) deliveryHold(repo string) (until time.Time, held bool) {
	until, held, _ = s.deliveryHoldRead(repo)
	return until, held
}

// deliveryHoldRead is deliveryHold, with why the saved holds couldn't be
// read (then it holds).
func (s *Server) deliveryHoldRead(repo string) (until time.Time, held bool, err error) {
	saved := s.savedDropHold(repo)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	until, held = droppedLocked(q.brakeLocked(), repo, s.Now(), saved)
	return until, held, saved.err
}

// savedDrop is what is saved about repo's holds after dropped deliveries.
type savedDrop struct {
	// at is when the newest saved hold began; zero for none.
	at time.Time
	// read is the newest read of repo's merges made for a hold, here or on
	// another copy; read only while a hold is under dropHeldFor old.
	read mergecount.Read
	// err is why one of them couldn't be read: repo is held (fail closed).
	err error
}

// savedDropHold reads what is saved about repo's holds (MergeHolds,
// holdReads) that began within dropHeldFor of now. It reads outside the
// check queue's lock.
func (s *Server) savedDropHold(repo string) (d savedDrop) {
	ctx, cancel := context.WithTimeout(context.Background(), dropReadFor)
	defer cancel()
	if s.MergeHolds != nil {
		if d.at, d.err = s.MergeHolds.MergeHold(ctx, repo, s.Now().Add(-dropHeldFor)); d.err != nil {
			return d
		}
	}
	q := s.queue()
	q.mu.Lock()
	at := dropAtLocked(q.brakeLocked(), repo, s.Now(), d.at)
	q.mu.Unlock()
	if !at.IsZero() {
		d.read, d.err = holdReads(s).HoldRead(ctx, repo)
	}
	return d
}

// holdReads is where the reads that end a hold are kept: with the saved
// holds, else in this copy's memory.
func holdReads(s *Server) mergecount.Store {
	if st, ok := s.MergeHolds.(mergecount.Store); ok {
		return st
	}
	return &s.queue().brake.missed
}

// dropAtLocked is when repo's newest hold after a dropped delivery began,
// here or as saved, within dropHeldFor of now; zero for none. The check
// queue's lock is held.
func dropAtLocked(b *brakeState, repo string, now, saved time.Time) time.Time {
	k := strings.ToLower(repo)
	at, ok := b.dropped[k]
	if ok && now.Sub(at) >= dropHeldFor {
		delete(b.dropped, k)
		at = time.Time{}
	}
	if b.droppedAll.After(at) {
		at = b.droppedAll
	}
	if saved.After(at) {
		at = saved
	}
	if at.IsZero() || now.Sub(at) >= dropHeldFor {
		return time.Time{}
	}
	return at
}

// droppedLocked is deliveryHold, given what is saved (savedDropHold): a
// hold no read ended (mergecount.Read.Ends), or saved holds that couldn't be
// read (fail closed). The check queue's lock is held.
func droppedLocked(b *brakeState, repo string, now time.Time, saved savedDrop) (until time.Time, held bool) {
	if saved.err != nil {
		return now.Add(dropHeldFor), true
	}
	at := dropAtLocked(b, repo, now, saved.at)
	if at.IsZero() || saved.read.Ends(at) {
		return time.Time{}, false
	}
	return at.Add(dropHeldFor), true
}

// readMissedMerges reads the last hour's merges at the code host for the
// repositories a dropped delivery holds, among repos and those this copy
// dropped one for (dropped), and checks again the pull requests held where
// that ended the hold (#510). mergecount.Run says when a read is due: once
// for each hold across server copies, and a few more times if it fails, so
// with nothing dropped nothing is read.
func (s *Server) readMissedMerges(ctx context.Context, dropped, repos []string) {
	seen, reads := map[string]bool{}, 0
	for _, repo := range slices.Concat(repos, dropped) {
		k := strings.ToLower(repo)
		if seen[k] {
			continue
		}
		seen[k] = true
		if reads >= missedReadsMost || ctx.Err() != nil {
			return
		}
		read, ended := readMissed(ctx, s, repo)
		if read {
			reads++
		}
		if ended {
			s.brakeRecheckRepo(ctx, repo)
		}
	}
}

// mergedReader is a code host that lists every merge since a time, and says
// whether the list reaches back that far.
type mergedReader interface {
	AllMergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, bool, error)
}

// readMissed is readMissedMerges for repo: whether it read the code host,
// and whether that ended the hold.
func readMissed(ctx context.Context, s *Server, repo string) (read, ended bool) {
	until, held, err := s.deliveryHoldRead(repo)
	if !held || err != nil || s.Router == nil {
		return false, false
	}
	src, ok := s.Router.SrcOf(repo).(mergedReader)
	if !ok {
		return false, false // the hold ends after its hour
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(ctx, "merge brake"), brakeReadFor)
	defer cancel()
	ended, err = mergecount.Run(ctx, holdReads(s), func(ctx context.Context, since time.Time) ([]mergecount.Merge, bool, error) {
		read = true
		owner, name, _ := strings.Cut(repo, "/")
		list, complete, err := src.AllMergedChanges(ctx, owner, name, since)
		merges := make([]mergecount.Merge, 0, len(list))
		for _, p := range list {
			if !p.Merged.IsZero() {
				merges = append(merges, mergecount.Merge{PR: p.Number, At: p.Merged})
			}
		}
		return merges, complete, err
	}, repo, until.Add(-dropHeldFor), s.Now())
	switch {
	case err != nil:
		s.Log.Warn("merge brake: couldn't read the last hour's merges after a missed update; merges here stay held", "repo", repo, "err", err)
	case ended:
		s.Log.Info("merge brake: read the last hour's merges after a missed update; merges here go on", "repo", repo)
	}
	return read, ended
}

// reserveMerge counts Mergepace's merge of pr in repo now, if the hour has
// room under policy's cap or pr is the fix for main (fixForMain, read only
// when the hour is full), and reports whether it was counted. A merge that
// then fails is given back (unreserveMerge).
func (s *Server) reserveMerge(ctx context.Context, repo string, pr int, policy mergerule.Policy) bool {
	if s.reserveMergeCapped(repo, pr, policy, true) {
		return true
	}
	return s.fixForMain(ctx, repo, pr) && s.reserveMergeCapped(repo, pr, policy, false)
}

// reserveMergeCapped is reserveMerge, keeping to the cap when capped.
func (s *Server) reserveMergeCapped(repo string, pr int, policy mergerule.Policy, capped bool) bool {
	var saved savedDrop
	if capped {
		saved = s.savedDropHold(repo)
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	now := s.Now()
	if capped {
		if _, held := droppedLocked(b, repo, now, saved); held || s.mergesLastHourLocked(b, repo, now, saved.read.Merges) >= policy.MergesPerHour() {
			return false
		}
	}
	k := strings.ToLower(repo)
	if _, ok := b.own[k]; !ok && len(b.own) >= brakeOwnRepos {
		b.own = map[string][]ownMerge{}
	}
	if len(b.own[k]) < mergerule.MaxMaxPerHour {
		b.own[k] = append(b.own[k], ownMerge{pr: pr, at: now})
	}
	return true
}

// unreserveMerge gives back the merge of pr reserveMerge counted.
func (s *Server) unreserveMerge(repo string, pr int) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	k := strings.ToLower(repo)
	list := b.own[k]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].pr == pr {
			b.own[k] = append(list[:i:i], list[i+1:]...)
			return
		}
	}
}

// confirmMerge marks the merge of pr reserveMerge counted as done: the code
// host answered Mergepace's own merge without an error (#1887). Never for
// an add to the code host's merge queue: the queue merges it later, and
// its pr_merged event says so.
func (s *Server) confirmMerge(repo string, pr int) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	list := q.brakeLocked().own[strings.ToLower(repo)]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].pr == pr {
			list[i].merged = true
			return
		}
	}
}

// mergedByMergepace says whether Mergepace itself merged pr in repo in the
// last hour (this server copy).
func (s *Server) mergedByMergepace(repo string, pr int) (time.Time, bool) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, m := range q.brakeLocked().own[strings.ToLower(repo)] {
		if m.pr == pr {
			return m.at, true
		}
	}
	return time.Time{}, false
}

// ---- Stop after a bad merge ------------------------------------------------

// mergeStop is repo's stop after a bad merge in force under policy, or nil.
// It brings the saved stop up to date first: a new break after an agent
// pull request's merge starts one, main green since when is noted, and
// with until_green a stop ends once main has been green for 30 minutes.
// known is false while saved settings load: then merges wait, as for a
// pause. Only the merge decisions call it; a page reads the stop with
// mergeStopShown.
func (s *Server) mergeStop(repo string, policy mergerule.Policy) (stop *settings.MergeStop, known bool) {
	return s.mergeStopKeep(repo, policy, true)
}

// mergeStopShown is mergeStop for a page: the same answer, but nothing is
// saved, so a page read (the Overview every 10 seconds) never writes the
// settings. The next merge decision saves it.
func (s *Server) mergeStopShown(repo string, policy mergerule.Policy) (stop *settings.MergeStop, known bool) {
	return s.mergeStopKeep(repo, policy, false)
}

func (s *Server) mergeStopKeep(repo string, policy mergerule.Policy, save bool) (stop *settings.MergeStop, known bool) {
	if policy.StopAfter() == mergerule.StopOff {
		return nil, true
	}
	if s.Settings != nil && !s.settingsReady() {
		return nil, false
	}
	saved := s.savedStop(repo)
	want := s.stopNow(repo, policy, saved, !save)
	if save && !reflect.DeepEqual(want, saved) {
		s.saveStop(repo, saved, want)
	}
	if !want.On() {
		return nil, true
	}
	return want, true
}

// savedStop is repo's kept stop (a copy), or nil.
func (s *Server) savedStop(repo string) *settings.MergeStop {
	var m *settings.MergeStop
	if s.Settings != nil {
		if st, ok := s.Settings.Get(repo); ok {
			m = st.MergeStop
		}
	} else {
		q := s.queue()
		q.mu.Lock()
		m, _ = q.brakeLocked().stops.Get(strings.ToLower(repo))
		q.mu.Unlock()
	}
	if m == nil {
		return nil
	}
	c := *m
	return &c
}

// stopNow is what repo's stop should be now, from saved and the event log.
// shown is true for a page read (badMergeKept).
func (s *Server) stopNow(repo string, policy mergerule.Policy, saved *settings.MergeStop, shown bool) *settings.MergeStop {
	// The newest main_red or main_green, the newest main_red, and the
	// oldest main_green after it (main green since then).
	var newest, red, green events.Event
	turns := mainTurns(s.Events, repo)
	for _, e := range turns {
		if newest.Kind == "" {
			newest = e
		}
		if e.Kind == events.MainRed {
			red = e
			break
		}
		green = e
	}
	want := saved
	if red.Kind != "" && (saved == nil || red.At.After(saved.Since)) && !saved.CheckedNotBad(red.At, red.PR) {
		if s.badMergeKept(repo, red, shown) {
			want = &settings.MergeStop{PR: red.PR, Commit: red.Detail, Since: red.At}
		} else if red.PR > 0 && s.ownStopKept(repo, saved) {
			// Kept with the stop, so a restart or another server copy
			// doesn't decide it again. With no stop before, an ended
			// record that holds nothing. A repository with no saved
			// settings keeps it in memory only (badMergeKept): saving it
			// would write the repository its own settings, and server
			// settings changed later would no longer reach it.
			c := settings.MergeStop{Ended: red.At}
			if saved != nil {
				c = *saved
			}
			c.Checked, c.CheckedPR = red.At, red.PR
			want = &c
		}
	}
	if !want.On() {
		return want
	}
	c := *want
	switch {
	case newest.Kind == events.MainGreen && newest.At.After(c.Since):
		// Green since the first green after the newest red: a red between
		// calls (red, then green again) starts the 30 minutes again.
		if c.GreenSince.IsZero() || red.Kind != "" && !red.At.Before(c.GreenSince) {
			c.GreenSince = green.At
		}
	case newest.Kind == events.MainRed && newest.At.After(c.Since):
		c.GreenSince = time.Time{} // red again
	}
	now := s.Now()
	if policy.StopAfter() != mergerule.StopUntilGreen {
		return &c
	}
	// main_green is made only when a server copy sees main turn from red
	// to green, so after a restart or on another copy there may be none
	// for a main that is green again (#3925). Main's state as read now
	// counts too: known and green with no green noted yet, green since
	// this check (saved with the stop, so every copy shares it); red, not
	// green (red again, its event missed); unknown, the stop doesn't end
	// now (fail closed). Without a router only the events count. A green
	// read from before the newest red the stop knows of (the router's kept
	// view, not yet read again after it) says nothing about main now, so it
	// counts as unknown (#4000).
	redAt := c.Since
	if red.Kind != "" && red.At.After(redAt) {
		redAt = red.At
	}
	switch s.mainStateForStop(repo, redAt) {
	case stopMainGreen:
		if c.GreenSince.IsZero() {
			c.GreenSince = now
		}
	case stopMainRed:
		c.GreenSince = time.Time{}
	case stopMainUnknown:
		return &c
	}
	if !c.GreenSince.IsZero() && (now.Sub(c.GreenSince) >= mergerule.BreakGreenFor || stopFalseRed(turns, c)) {
		c.Ended, c.EndedBy = now, ""
	}
	return &c
}

// stopFalseRed says whether stop, with until_green, ends at once because
// main's failure wasn't real (#1167): the newest of turns (repo's main_red
// and main_green events, newest first) is a main_green after the stop
// began, the main_green right after the newest main_red is on the commit
// the stop's own main_red failed on, and no other commit failed on main
// since then (mergerule.FalseRed). A green only read (mainStateForStop),
// with no event, doesn't count, nor does a stop whose own main_red is no
// longer among turns: what can't be read keeps the 30 minutes (fail
// closed). Times compare at the database's precision (the microsecond, as
// events read back), so the stop's own red still counts after a restart
// or on another server copy.
func stopFalseRed(turns []events.Event, stop settings.MergeStop) bool {
	since := stop.Since.Truncate(time.Microsecond)
	if len(turns) == 0 || turns[0].Kind != events.MainGreen || !turns[0].At.Truncate(time.Microsecond).After(since) {
		return false
	}
	var green string // the main_green right after the newest main_red
	var others []string
	own, redSeen := false, false
	for _, e := range turns {
		at := e.At.Truncate(time.Microsecond)
		if at.Before(since) {
			break
		}
		switch {
		case e.Kind == events.MainGreen:
			if !redSeen {
				green = e.Detail
			}
		case e.Detail != stop.Commit:
			redSeen = true
			others = append(others, e.Detail)
		default:
			redSeen = true
			own = own || at.Equal(since)
		}
	}
	return own && mergerule.FalseRed(stop.Commit, green, others)
}

// endedFalseRed says whether stop ended by itself before main had been
// green for 30 minutes: only a false red (stopFalseRed) ends it so. It is
// read from the saved stop, so nothing more needs saving.
func endedFalseRed(stop *settings.MergeStop) bool {
	return stop != nil && !stop.On() && stop.EndedBy == "" && !stop.GreenSince.IsZero() &&
		stop.Ended.Sub(stop.GreenSince) < mergerule.BreakGreenFor
}

// stopMain is main's state as the stop after a bad merge reads it
// (mainStateForStop).
type stopMain int

const (
	stopMainNoRouter stopMain = iota // no router: the events alone count
	stopMainGreen                    // read: known and green
	stopMainRed                      // read: known and red
	stopMainUnknown                  // couldn't be read, or not known
)

// mainStateForStop reads repo's main for stopNow, within brakeReadFor.
// The router answers from its kept view of the repository, as the merge
// decision's own read of main does (mainHold), so this costs no extra
// call to the git host while that view is fresh. A green read is trusted
// only when it was read after redAt (the newest main_red the stop knows
// of): one read at or before it, or with no read time, is unknown (fail
// closed, #4000). A red read counts whenever it was read.
func (s *Server) mainStateForStop(repo string, redAt time.Time) stopMain {
	if s.Router == nil {
		return stopMainNoRouter
	}
	ctx, cancel := context.WithTimeout(context.Background(), brakeReadFor)
	defer cancel()
	ms, err := s.Router.MainState(ctx, repo)
	switch {
	case err != nil || !ms.Known:
		return stopMainUnknown
	case ms.Red:
		return stopMainRed
	case !ms.ReadAt.After(redAt):
		return stopMainUnknown // read before main turned red: stale
	}
	return stopMainGreen
}

// ownStopKept says whether repo's stop is kept where a "not bad" record
// can be saved with it: in memory (no saved settings on this server), or
// on the repository's own saved settings.
func (s *Server) ownStopKept(repo string, saved *settings.MergeStop) bool {
	if s.Settings == nil || saved != nil {
		return true
	}
	_, ok := s.Settings.Get(repo)
	return ok
}

// badMerge says whether red, a main_red event, followed an agent pull
// request's merge within mergerule.BreakWithin: the merge of red.PR (the
// pull request merged as the failing commit) by Mergepace, or a pr_merged
// event of an agent pull request. When the merge can't be found (its
// event was missed or is gone), it counts as one (fail closed). A person's
// pull request doesn't. When red names no pull request (the failing
// commit's pull request couldn't be looked up, or there is none), it counts
// as one when any agent pull request was merged within BreakWithin before
// it (anyAgentMerge).
func (s *Server) badMerge(repo string, red events.Event) bool {
	if red.PR <= 0 {
		return s.anyAgentMerge(repo, red.At)
	}
	at, agent := s.mergedByMergepace(repo, red.PR)
	if !agent {
		var found bool
		for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
			for _, e := range list {
				if e.Kind == events.PRMerged && e.PR == red.PR && !e.At.After(red.At) {
					found, at, agent = true, e.At, agentMerge(e)
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			return true
		}
	}
	return agent && red.At.Sub(at) <= mergerule.BreakWithin
}

// badMergeOnce is badMerge for red, decided once per repository's newest
// main_red: while main stays red, the merge's pr_merged event can be
// pushed out of the log while main_red stays, and deciding again would
// then count a person's merge as an agent's. Kept in memory (at most
// brakeStopsMax repositories); a "not bad" for a red that names a pull
// request is also saved with the stop (MergeStop.Checked, by stopNow) of a
// repository with its own saved settings, so a restart or another server
// copy doesn't decide it again. With no saved settings for the repository,
// or when they can't be read, it is decided again, which can only find more
// agent merges (fail closed). A "not bad" for a red that names no pull
// request isn't kept: an agent's pr_merged event that arrives late (from
// before red) would make it bad, and deciding that again can only find
// more agent merges, never fewer (fail closed).
func (s *Server) badMergeOnce(repo string, red events.Event) bool {
	return s.badMergeKept(repo, red, false)
}

// badMergeKept is badMergeOnce; with shown (a page read, which saves
// nothing) a "not bad" for a red that names no pull request is reused for
// unnamedShownFor, so a page read every few seconds doesn't look through
// the repository's merges each time. A merge decision (shown false) always
// looks again, and so finds a late agent merge at once (fail closed).
func (s *Server) badMergeKept(repo string, red events.Event, shown bool) bool {
	k := strings.ToLower(repo)
	now := s.Now()
	q := s.queue()
	q.mu.Lock()
	b := q.brakeLocked()
	d, ok := b.bad.Get(k)
	u, unnamed := b.unnamed.Get(k)
	q.mu.Unlock()
	if ok && d.at.Equal(red.At) && d.pr == red.PR {
		return d.bad
	}
	if shown && red.PR <= 0 && unnamed && u.at.Equal(red.At) && now.Before(u.until) {
		return false
	}
	bad := s.badMerge(repo, red)
	if !bad && red.PR <= 0 {
		q.mu.Lock()
		q.brakeLocked().unnamed.Put(k, unnamedDecision{at: red.At, until: now.Add(unnamedShownFor)})
		q.mu.Unlock()
		return false
	}
	q.mu.Lock()
	q.brakeLocked().bad.Put(k, badDecision{at: red.At, pr: red.PR, bad: bad})
	q.mu.Unlock()
	return bad
}

// agentMerge says whether e, a pr_merged event, counts as an agent pull
// request's merge for the brake: every one not marked a person's
// (stats.PersonPR, which the stats read too). Fails closed: one recorded
// while the repository's lists couldn't be read has no mark, and an older
// event with another Detail (written before the "agent "/"person " mark,
// or by another server version) has none either; both count as an agent's
// merge.
func agentMerge(e events.Event) bool {
	return !stats.PersonPR(e)
}

// anyAgentMerge says whether an agent pull request was merged in repo
// within mergerule.BreakWithin before (or at) at: by Mergepace (this server
// copy's own merges), or as a pr_merged event not marked a person's (agentMerge).
func (s *Server) anyAgentMerge(repo string, at time.Time) bool {
	within := func(t time.Time) bool {
		return !t.After(at) && at.Sub(t) <= mergerule.BreakWithin
	}
	q := s.queue()
	q.mu.Lock()
	for _, m := range q.brakeLocked().own[strings.ToLower(repo)] {
		if within(m.at) {
			q.mu.Unlock()
			return true
		}
	}
	q.mu.Unlock()
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if e.Kind == events.PRMerged && agentMerge(e) && within(e.At) {
				return true
			}
		}
	}
	return false
}

// saveStop keeps want as repo's stop, unless what is kept changed since
// saved was read (another server copy kept it first: the next call reads
// that). A stop that can't be saved still holds merges here: the next call
// tries again.
func (s *Server) saveStop(repo string, saved, want *settings.MergeStop) {
	started := want.On() && (saved == nil || !saved.Since.Equal(want.Since))
	ended := saved.On() && !want.On()
	if s.Settings == nil {
		q := s.queue()
		q.mu.Lock()
		b := q.brakeLocked()
		k := strings.ToLower(repo)
		if cur, _ := b.stops.Get(k); !reflect.DeepEqual(cur, saved) {
			q.mu.Unlock()
			return
		}
		b.stops.Put(k, want)
		q.mu.Unlock()
	} else {
		edit := func(st *settings.Settings) {
			if reflect.DeepEqual(st.MergeStop, saved) {
				st.MergeStop = want
			}
		}
		var after settings.Settings
		var err error
		if saved == nil && !want.On() {
			// Only a "not bad" record: saved onto the repository's own
			// settings, never as a new row (ownStopKept), so it keeps
			// following the server's settings.
			var ok bool
			if _, after, ok, err = s.Settings.UpdateSaved(repo, edit); err == nil && !ok {
				return
			}
		} else {
			_, after, err = s.Settings.Update(repo, edit)
		}
		if err != nil || !reflect.DeepEqual(after.MergeStop, want) {
			if err != nil && s.mergeLogLimits().brake.allow(repo, s.Now()) {
				switch {
				case want.On():
					s.Log.Warn("merge brake: couldn't keep the stop after a bad merge; merges here wait and it is tried again", "repo", repo, "err", err)
				case saved.On():
					s.Log.Warn("merge brake: couldn't save that the stop after a bad merge ended; merges here wait and it is tried again", "repo", repo, "err", err)
				default:
					s.Log.Warn("merge brake: couldn't save that tests failing on main didn't follow an agent's merge; it is decided again later", "repo", repo, "err", err)
				}
			}
			return
		}
	}
	switch {
	case started:
		s.Log.Warn("merge brake: tests failed on main after a merge, so Mergepace stops merging here", "repo", repo, "pr", want.PR, "commit", want.Commit)
		// Saved, so the hours nothing could merge stay out of the time to
		// merge after a restart too (#5623).
		s.addHold(repo, events.MergeHoldStarted, want.PR)
	case ended && endedFalseRed(want):
		s.Log.Info("merge brake: main's failure passed when it was run again, so merging goes on", "repo", repo, "pr", want.PR, "commit", want.Commit)
		s.addHold(repo, events.MergeHoldEnded, want.PR)
		// Today says so: unlike the hold's own events, this one is shown.
		if s.Events != nil {
			s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: events.MergeFalseRed, PR: want.PR, Detail: want.Commit})
		}
		s.afterBrake(repo)
	case ended:
		s.Log.Info("merge brake: main was green for 30 minutes, so merging goes on", "repo", repo, "pr", want.PR)
		s.addHold(repo, events.MergeHoldEnded, want.PR)
		s.afterBrake(repo)
	}
}

// resumeMerging ends repo's stop after a bad merge under policy, as a
// person (by) asked. It gives when the stop ended, or zero when there was
// none to end. The stop is brought up to date and saved first (mergeStop):
// a page shows the stop without saving it (mergeStopShown), so the stop
// the person saw may not be saved yet, and this press must end it too.
func (s *Server) resumeMerging(repo, by string, policy mergerule.Policy) (time.Time, error) {
	s.mergeStop(repo, policy)
	now := s.Now()
	end := func(m *settings.MergeStop) *settings.MergeStop {
		c := *m
		c.Ended, c.EndedBy = now, by
		return &c
	}
	ended, stopPR := false, 0
	if s.Settings == nil {
		q := s.queue()
		q.mu.Lock()
		b := q.brakeLocked()
		k := strings.ToLower(repo)
		if m, _ := b.stops.Get(k); m.On() {
			stopPR = m.PR
			b.stops.Put(k, end(m))
			ended = true
		}
		q.mu.Unlock()
	} else {
		before, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
			if st.MergeStop.On() {
				st.MergeStop = end(st.MergeStop)
			}
		})
		if err != nil {
			return time.Time{}, err
		}
		ended = before.MergeStop.On() && !after.MergeStop.On()
		if ended {
			stopPR = before.MergeStop.PR
		}
	}
	if !ended {
		return time.Time{}, nil
	}
	s.Log.Info("merge brake: merging resumed by a person", "repo", repo, "by", by)
	s.addAudit(repo, events.MergeResumed, pagePauseBy(by), prDetail(stopPR))
	s.afterBrake(repo)
	// Today's cards still show the stop: read them again (#3927).
	s.liveStale(repo)
	return now, nil
}

// prDetail is an event's Detail naming pull request pr ("#812"), or empty
// when it isn't known.
func prDetail(pr int) string {
	if pr <= 0 {
		return ""
	}
	return "#" + strconv.Itoa(pr)
}

// addHold saves that Mergepace itself began or ended holding merges after a
// bad merge (no person is behind it), for the time to merge (#5623).
func (s *Server) addHold(repo, kind string, pr int) {
	if s.Events != nil {
		s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: kind, PR: pr})
	}
}

// afterBrake is what follows the brake lifting in repo: cached decisions
// are dropped and its open pull requests checked again.
func (s *Server) afterBrake(repo string) {
	s.forgetMerge(repo)
	s.queueRepoChecks(repo)
}

// ---- Holding can_merge and Mergepace's merges --------------------------------

// mergeYourself is what people can do while a stop after a bad merge
// holds Mergepace's merges.
const mergeYourself = "Meanwhile a person with write access can merge pull requests on GitHub: the stop holds only Mergepace's own merges, and Mergepace still merges the fix for main."

// mergeBrakeWhy is why the stop or the cap holds pr's merge in repo under
// policy now, with what it needs, or "" when neither does. Neither holds
// the fix for main (fixForMain, read only when one would hold); pr 0 asks
// for any pull request.
func (s *Server) mergeBrakeWhy(ctx context.Context, repo string, pr int, policy mergerule.Policy) (why, needs string) {
	why, needs = s.mergeBrakeWhyAny(repo, policy)
	if why != "" && s.fixForMain(ctx, repo, pr) {
		return "", ""
	}
	return why, needs
}

// stopWords is the sentence that says why the stop holds in repo, around the
// pull request whose merge it followed: before, "#N", after. Three places
// say it (can_merge, Today's line, the Rules card), so it is built here once.
// When main's only failing runs lost their CI runner (the router's
// MainRunnerLost) it says so, not a test failure, and names the run to
// re-run. When that can't be read it says what it always said (fail
// closed). Wording only: the stop starts and ends as before.
func (s *Server) stopWords(repo string, stop *settings.MergeStop) (before, after string) {
	since := sinceText(stop.Since, s.Now())
	if lost := s.mainRunnerLost(repo); lost != nil {
		return fmt.Sprintf("main's CI runner was lost (since %s) right after ", since),
			fmt.Sprintf(" merged, not a test failure. Re-run main's run (%s) and check the runner.", lost.Ref())
	}
	return fmt.Sprintf("tests started failing on main (since %s) right after ", since), " merged."
}

// stopEnds is when stop ends by itself under policy if main stays green, or
// the zero time while no such time is known: main isn't green, or only a
// person ends it.
func stopEnds(stop *settings.MergeStop, policy mergerule.Policy) time.Time {
	if policy.StopAfter() != mergerule.StopUntilGreen || stop.GreenSince.IsZero() {
		return time.Time{}
	}
	return stop.GreenSince.Add(mergerule.BreakGreenFor)
}

// stopLine is Today's line about stop: what is true now, then how it ends.
// Once main is green again it says until when, never that tests fail.
func (s *Server) stopLine(repo string, stop *settings.MergeStop, policy mergerule.Policy) *brakeLine {
	l := &brakeLine{PR: stop.PR, URL: pullURL(linksOf(s), repo, stop.PR), Rules: true}
	now := s.Now()
	if ends := stopEnds(stop, policy); !ends.IsZero() {
		if !ends.After(now) {
			// The time is over and the stop isn't: main can't be read
			// (stopNow holds, fail closed).
			l.Before = "Merging is paused until Mergepace can read main's tests again. They failed right after "
			l.After = " merged."
			return l
		}
		l.Before = "Merging is paused until about " + sinceText(ends, now) + ". Tests failed on main right after "
		l.After = " merged, and pass again (since " + sinceText(stop.GreenSince, now) + "). Merging starts again by itself if they keep passing."
		return l
	}
	before, after := s.stopWords(repo, stop)
	l.Before, l.After = "Mergepace stopped merging here: "+before, after
	switch {
	case policy.StopAfter() == mergerule.StopUntilGreen:
		l.After += " Merging starts again by itself once tests have passed on main for 30 minutes."
	case s.Settings == nil:
		l.After += " It stays stopped until the server restarts."
	default:
		l.After += " It stays stopped until an admin resumes it."
	}
	return l
}

// mainRunnerLost is the newest failing run on repo's main when main is red
// only because CI lost its runners, or nil: also when main is green, the
// router is missing or main can't be read (a page's read: the last
// snapshot, never a long wait).
func (s *Server) mainRunnerLost(repo string) *route.LostRun {
	if s.Router == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(route.ShowLast(context.Background()), 5*time.Second)
	defer cancel()
	st, err := s.Router.Status(ctx, repo)
	if err != nil || !st.MainRed {
		return nil
	}
	return st.MainRunnerLost
}

// mergeBrakeWhyAny is mergeBrakeWhy for any pull request but the fix for
// main.
func (s *Server) mergeBrakeWhyAny(repo string, policy mergerule.Policy) (why, needs string) {
	stop, known := s.mergeStop(repo, policy)
	switch {
	case !known:
		return "Saved settings are still loading, so Mergepace can't tell yet whether merging is stopped here.", "Nothing to do: ask again in a minute."
	case stop != nil:
		before, after := s.stopWords(repo, stop)
		why = fmt.Sprintf("Mergepace stopped merging here: %s#%d%s", before, stop.PR, after)
		// The stop holds only Mergepace's own merges, not the merge rules
		// check people merge by.
		if policy.StopAfter() == mergerule.StopUntilGreen {
			return why, "Mergepace merges again by itself once main has been green for 30 minutes. " + mergeYourself
		}
		if s.Settings == nil {
			// No saved settings: there is no Resume merging button.
			return why, mergeYourself + " Mergepace's own merging stays stopped until the server restarts."
		}
		return why, mergeYourself + " Mergepace's own merging stays stopped until an admin presses Resume merging on the Merging page."
	}
	if until, held, err := s.deliveryHoldRead(repo); err != nil {
		if s.mergeLogLimits().brake.allow(repo, s.Now()) {
			s.Log.Warn("merge brake: couldn't read the holds after dropped deliveries; merges here wait", "repo", repo, "err", err)
		}
		return "Mergepace can't read right now whether an update from GitHub it was too busy to take holds merging here, so merges wait until it can.",
			"Nothing to do: ask again in a few minutes."
	} else if held {
		return fmt.Sprintf("Mergepace was too busy to take an update from GitHub about this repository, so it can't be sure how many pull requests merged here in the last hour. It merges again from %s.", sinceText(until, s.Now())),
			"Nothing to do: Mergepace is asking GitHub how many merged, and merges again as soon as it knows, or at that time at the latest."
	}
	if full, n, most := s.capFull(repo, policy); full {
		return fmt.Sprintf("Mergepace merges at most %d pull requests an hour here, and %d merged in the last hour.", most, n),
			"Nothing to do: it can merge once the last hour has room."
	}
	return "", ""
}

// brakeWhyChecked is mergeBrakeWhy for any pull request but the fix for
// main under the merge rules of the repository with its current ID
// (policyChecked). While those can't be read the brake holds, with why
// they can't (fail closed).
func (s *Server) brakeWhyChecked(ctx context.Context, repo string) (why, needs string) {
	return s.brakeWhyCheckedFix(ctx, repo, false)
}

// brakeWhyCheckedFix is brakeWhyChecked for a pull request, with whether
// it is the fix for main already known (fix, isFixForMain): the fix isn't
// held, and main isn't read again.
func (s *Server) brakeWhyCheckedFix(ctx context.Context, repo string, fix bool) (why, needs string) {
	policy, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		return err.Error(), "Nothing to do: ask again in a few minutes."
	}
	if why, needs = s.mergeBrakeWhyAny(repo, policy); why != "" && fix {
		return "", ""
	}
	return why, needs
}

// brakeHold applies the whole brake to a can_merge answer: main red (read
// within brakeReadFor), then the stop after a bad merge and the cap; none
// of them holds the fix for main (fixForMain). An allowed answer whose
// other copies' records can't be read (sharedHeld) is held here too, so
// its words say who merges it (holdAnswerBy). It
// reports whether it held an answer that allowed merging: that head needs
// no reviewer then (it is approved), so none is handed it.
func (s *Server) brakeHold(ans *mergeAnswer, paused bool) bool {
	if ans.Head == "" {
		return false
	}
	allowed := ans.Allowed
	// Main is read once, for both the red hold and whether the pull
	// request is the fix for main the stop and the cap let through.
	var ms route.MainState
	var msErr error
	held := false
	if s.Router != nil {
		ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
		ms, msErr = s.mainStateFor(ctx, ans.Repo, ans.PR)
		cancel()
		held = s.mainHoldState(ans, paused, ms, msErr)
	}
	if !held {
		ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
		why, needs := s.brakeWhyCheckedFix(ctx, ans.Repo, s.Router != nil && isFixForMain(ms, msErr, ans.PR))
		cancel()
		if why != "" {
			holdAnswerBy(ans, why, needs, paused, s.mergesItselfFor(ans))
			s.noteHeld(ans.Repo, ans.PR)
			held = true
		}
	}
	if !held && !ans.sharedHeld && s.freshHold(ans, paused) {
		// The base branch moved under it, or another pull request in its
		// folders merges first (freshbase.go, #3757).
		held = true
	}
	if !held && ans.sharedHeld && ans.Allowed {
		// What the other copies recorded can't be read (#919): held as
		// holdChangesPaused would hold it, here so the answer says who
		// merges it once this ends (mergesItself). It was noted for a
		// check again when it was decided.
		holdAnswerBy(ans, sharedUnknownWhy, sharedUnknownNeeds, paused, s.mergesItselfFor(ans))
		held = true
	}
	if held {
		// Not "once CI is green": the brake decides first.
		ans.WaitsForCI = false
	}
	return held && allowed
}

// ---- Looking again once the brake lifts --------------------------------------

// noteHeld remembers that the brake held pr in repo, so it is checked again
// soon after the brake lifts (brakeRecheck).
func (s *Server) noteHeld(repo string, pr int) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	k := strings.ToLower(repo)
	h, ok := b.held.Get(k)
	if !ok {
		h = &heldRepo{name: repo, prs: map[int]time.Time{}}
		b.held.Put(k, h)
	}
	if _, ok := h.prs[pr]; !ok && len(h.prs) < brakeHeldPerRepo {
		h.prs[pr] = s.Now()
	}
}

// brakeRecheck checks again, oldest held first, the pull requests of each
// repository whose brake no longer holds merges (only those of repo
// when repo isn't ""). One sweep of every repository runs at a time, and
// each repository is looked at by one run at a time: a run that finds its
// repository busy (main turned there while the sweep is on it) leaves it
// to the run already on it, which looks once more when it ends, so the
// same pull requests aren't checked twice and the later turn isn't lost.
// The merges themselves still go through every check (reserveMerge keeps
// to the cap).
func (s *Server) brakeRecheck(ctx context.Context, repo string) {
	q := s.queue()
	q.mu.Lock()
	b := q.brakeLocked()
	var repos []string
	if repo != "" {
		repos = []string{repo}
	} else {
		if b.rechecking || b.held.Len() == 0 && len(b.dropped) == 0 {
			q.mu.Unlock()
			return
		}
		b.rechecking = true
		b.held.Range(func(_ string, h *heldRepo) bool {
			repos = append(repos, h.name)
			return true
		})
		defer func() {
			q.mu.Lock()
			b.rechecking = false
			q.mu.Unlock()
		}()
		// Last: slow reads never keep the others waiting to be checked.
		dropped := slices.Collect(maps.Keys(b.dropped))
		defer func() { s.readMissedMerges(ctx, dropped, repos) }()
	}
	q.mu.Unlock()
	for _, r := range repos {
		if ctx.Err() != nil {
			return
		}
		s.brakeRecheckRepo(ctx, r)
	}
}

// brakeRecheckRepo is brakeRecheck for one repository, unless another run
// is on it: that run then looks again when it ends.
func (s *Server) brakeRecheckRepo(ctx context.Context, repo string) {
	q := s.queue()
	k := strings.ToLower(repo)
	q.mu.Lock()
	b := q.brakeLocked()
	if _, busy := b.recheckBusy[k]; busy {
		b.recheckBusy[k] = true // look again once the run on it ends
		q.mu.Unlock()
		return
	}
	b.recheckBusy[k] = false // marked under the same lock as the look
	q.mu.Unlock()
	done := false
	defer func() {
		if !done { // a panic (safe.Go recovers it) doesn't leave it busy
			q.mu.Lock()
			delete(b.recheckBusy, k)
			q.mu.Unlock()
		}
	}()
	for {
		q.mu.Lock()
		b.recheckBusy[k] = false
		held := maps.Clone(b.heldPRs(k))
		q.mu.Unlock()
		if len(held) > 0 && ctx.Err() == nil {
			s.brakeRecheckHeld(ctx, repo, held)
		}
		q.mu.Lock()
		if !b.recheckBusy[k] || ctx.Err() != nil {
			delete(b.recheckBusy, k) // under the lock that read it: no ask is lost
			done = true
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
	}
}

// brakeRecheckHeld checks again held, repo's pull requests the brake held
// and since when, if its brake no longer holds merges.
func (s *Server) brakeRecheckHeld(ctx context.Context, repo string, held map[int]time.Time) {
	if s.brakeHolds(ctx, repo) {
		return
	}
	q := s.queue()
	prs := make([]int, 0, len(held))
	q.mu.Lock()
	b := q.brakeLocked()
	k := strings.ToLower(repo)
	h, kept := b.held.Get(k)
	for pr, at := range held {
		prs = append(prs, pr)
		if !kept {
			continue
		}
		if cur, ok := h.prs[pr]; ok && cur.Equal(at) {
			delete(h.prs, pr) // otherwise held again since: kept
		}
	}
	if kept && len(h.prs) == 0 {
		b.held.Delete(k)
	}
	q.mu.Unlock()
	// The merge line's order (#1166), from the router's kept view: no new
	// read of the code host. When it can't be read the order is the merge
	// wait, then oldest held first.
	now := s.Now()
	line := lineFactsOf(ctx, s, repo)
	since := make(map[int]time.Time, len(prs))
	for _, pr := range prs {
		since[pr] = lineSinceOf(ctx, s, repo, pr, held[pr])
	}
	lineSort(prs, func(pr int) mergequeue.Place { return line.place(pr, false, since[pr]) }, now, s.mergeWait(repo))
	// One train takes those that are ready once all were checked, not the
	// first two checked (#932: trainGatherChecked).
	trainGatherStart(ctx, s, repo, prs, now.Add(time.Duration(len(prs)-1)*time.Second))
	for i, pr := range prs {
		s.forgetPR(repo, pr)
		s.schedule(checkJob{repo: repo, pr: pr, at: now.Add(time.Duration(i) * time.Second)})
	}
}

// brakeHolds says whether repo's brake holds every merge now: main red or
// unreadable (only fixes merge then), merging stopped, or the cap reached.
func (s *Server) brakeHolds(ctx context.Context, repo string) bool {
	if why, _ := s.brakeWhyChecked(ctx, repo); why != "" {
		return true
	}
	if s.Router != nil {
		ms, err := s.Router.MainState(ctx, repo)
		if err != nil || !ms.Known || ms.Red {
			return true
		}
	}
	return false
}

// brakeLocked is the brake's memory, made on first use; q.mu is held.
func (q *checkQueue) brakeLocked() *brakeState {
	b := &q.brake
	if b.own == nil {
		b.own = map[string][]ownMerge{}
		b.held = listcache.NewLRU[string, *heldRepo](brakeHeldRepos, brakeHeldRepos, ownerOf)
		b.stops = listcache.NewLRU[string, *settings.MergeStop](brakeStopsMax, brakeStopsMax, ownerOf)
		b.bad = listcache.NewLRU[string, badDecision](brakeStopsMax, brakeStopsMax, ownerOf)
		b.unnamed = listcache.NewLRU[string, unnamedDecision](brakeStopsMax, brakeStopsMax, ownerOf)
		b.recheckBusy = map[string]bool{}
		b.dropped = map[string]time.Time{}
		b.fresh = map[string][]freshPass{}
		b.freshHeld = map[string]map[int]freshHeldRec{}
		b.nextToMerge = map[string]nextSlot{}
	}
	return b
}
