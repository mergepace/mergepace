package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	landlabel "github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Mergepace merges (config.Config.Merging, on by default; each repository can
// turn it off on its Settings page, and a server for all its repositories):
// when the merge rules check finds an agent's pull request allowed, Mergepace merges
// exactly the head commit the decision is about. Agents' own tools may
// refuse to merge (docs/launchers/claude-code.md), so the rules alone
// decide, and nobody has to press the button.

const (
	// mergeRetryAfter is how long Mergepace waits before trying the same
	// commit again after GitHub didn't merge it.
	mergeRetryAfter = 10 * time.Minute
	// mergeTriedMax bounds mergeTried; it starts over when full, keeping
	// only the repositories' "off" pauses that still run and the heads
	// still in the merge queue (keepOffPauses, mergeOffMax of each).
	mergeTriedMax = 2000
	// mergeOffMax bounds the "off" pauses kept when mergeTried starts
	// over, so starting over never ends a repository's pause early and the
	// pauses can't fill the map themselves.
	mergeOffMax = 500
	// mergeOffFor is how long a repository's merges wait after GitHub
	// refused one for a missing permission.
	mergeOffFor = 30 * time.Minute
	// mergeSoon is when a commit GitHub called "not mergeable" is checked
	// and tried again: right after a push GitHub often hasn't worked out
	// yet whether it can merge, so the first refusal is usually brief.
	// Only the first such refusal of a commit gets this early try.
	mergeSoon = time.Minute
)

// mergeRaceBackoff is how long Mergepace waits before each quick retry when
// GitHub answers "Base branch was modified": another merge landed a moment
// ago, so trying again within seconds is usually enough. Only when these
// fail does the merge wait for the next check.
var mergeRaceBackoff = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

// waitMerge waits d, or until ctx ends. Tests swap it out (mergeSleep).
func (s *Server) waitMerge(ctx context.Context, d time.Duration) {
	if s.mergeSleep != nil {
		s.mergeSleep(d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// mergingOn reports whether repo lets Mergepace merge, from the settings
// of the repository with its current ID (repoConfigSaved): a replaced
// repository has the server's defaults, and one whose ID can't be checked
// merges nothing (fail closed).
func (s *Server) mergingOn(ctx context.Context, repo string) bool {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) {
		return false
	}
	return cfg.Merging.Enabled
}

// mergeAllowed merges ans's pull request at exactly ans.Head when the
// repository turned merging on, the rules allow it, CI passed on that head
// (or "Needs no tests" counted it: testsPass), it isn't a draft, no review that counts asks for changes on that head
// (changesHeld: what can_merge holds), and it is the agents' work
// (agentsWork: an agent opened it and an agent claimed one of its tasks
// through Mergepace, or its own author claimed one, #3331). GitHub refuses the merge if the
// pull request moved on since. In this server copy each commit is tried at
// most once per mergeRetryAfter, so repeated checks don't hammer GitHub; a
// second copy may try the same commit too, and GitHub refuses the second
// merge, which changes nothing. After a missing-permission refusal the
// repository's merges wait mergeOffFor. With merge.queue naming one of
// the server's merge queues, the same commit is added to that queue
// instead (enqueueAllowed, mergequeue.go), after the same holds.
//
// The decision is read fresh (a "yes" is never cached) just before, but
// an approval withdrawn or a label added in the seconds between the read
// and the merge isn't seen: the same holds for an agent merging on
// can_merge's answer.
func (s *Server) mergeAllowed(ctx context.Context, ans mergeAnswer) {
	mode := mergeAlone
	if until, waits := waitsForTrain(ctx, s, ans); waits {
		// It could merge by itself, but a train is testing: it goes in the
		// next one, so the base branch stays still (#513). Checked again when
		// the train ends (trainWake), and by then at the latest.
		if s.mergeOwn(ctx, ans, mergeJoinTrain) == nil {
			s.scheduleRetry(checkJob{repo: ans.Repo, pr: ans.PR, at: until})
		}
		return
	}
	if !ans.Allowed && s.trainCandidate(ctx, ans) {
		// Held only because its base branch moved (the fresh-base rule):
		// with a merge train on, it joins the train after the same holds,
		// and merges only once the train's CI passed (mergetrain.go).
		mode = mergeJoinTrain
	}
	_ = s.mergeOwn(ctx, ans, mode)
}

// ownMergeWay is how mergeOwn ends once every hold passed.
type ownMergeWay int

const (
	// mergeAlone merges the pull request by itself (or adds it to the
	// code host's merge queue).
	mergeAlone ownMergeWay = iota
	// mergeJoinTrain adds it to the repository's merge train instead: its
	// answer was held only by the fresh-base rule (trainCandidate).
	mergeJoinTrain
	// mergeInTrain merges it as part of a green train (landPull): the
	// train's CI tested it on the base branch.
	mergeInTrain
)

// errOwnHeld is mergeOwn's answer when a hold kept it from merging: the
// hold's words are on the pull request (holdMerge).
var errOwnHeld = errors.New("Mergepace's own merge of this pull request waits: its merge rules check says why")

// mergeOwn is mergeAllowed's work: every hold Mergepace's own merge has,
// then the merge (or the add to the code host's queue, or to the train, as
// mode says). It answers nil when it merged, or added it, and else why not.
func (s *Server) mergeOwn(ctx context.Context, ans mergeAnswer, mode ownMergeWay) error {
	if !s.checksOn() || !(ans.Allowed || mode == mergeJoinTrain) || ans.Draft || !ans.testsPass() || ans.Head == "" {
		return errOwnHeld
	}
	// The repository's ID is read once, for both whether it lets
	// Mergepace merge (mergingOn) and its merge rules: a replaced
	// repository has the server's defaults, and one whose ID can't be
	// checked merges nothing (fail closed). Without saved settings there
	// is nothing to read it for.
	var rid repoIDRead
	if s.Settings != nil {
		rid = s.readRepoID(ctx, ans.Repo)
	}
	cfg, err := s.repoConfigIn(ctx, ans.Repo, rid)
	if settingsStop(err) {
		// No event says when they can be read again: checked again soon
		// (holdMerge).
		s.holdMergeSoon(ans, heldSettingsWhy)
		return errOwnHeld
	}
	if !cfg.Merging.Enabled {
		return errOwnHeld
	}
	// Paused (or a pause not readable yet): nothing merges (#724). The
	// next check after the resume merges it.
	if s.mergesPausedHold(ans) {
		return errOwnHeld
	}
	// What the other server copies recorded lately (their merges, for
	// the merges-per-hour cap) couldn't be read when the rules decided
	// (decideMerge's sharedHeld, #919): nothing merges, as can_merge
	// says. The pull request is checked again soon (noteHeld).
	if ans.sharedHeld {
		s.noteHeld(ans.Repo, ans.PR)
		s.holdMerge(ans, sharedUnknownWhy, time.Time{})
		return errOwnHeld
	}
	// The merge brake (mergebrake.go, #1014): merging stopped after a bad
	// merge, or the merges-per-hour cap reached; neither holds the fix
	// for main (#1265). Main red was applied to ans before (mainHold),
	// which also recorded whether it is the fix for main (fixMain), so
	// main isn't read again here; an answer mainHold never saw counts as
	// not the fix (fail closed). The pull request is checked again once
	// the brake lifts (brakeRecheck).
	if why, _ := s.mergeBrakeWhyAny(ans.Repo, cfg.Merge); why != "" && !ans.fixMain {
		s.noteHeld(ans.Repo, ans.PR)
		s.noteAuthorClaimed(ctx, ans)
		s.holdMerge(ans, s.brakeHeldWhy(ans.Repo, why, cfg.Merge), time.Time{})
		return errOwnHeld
	}
	// Changes asked on this head (changesHeld, as can_merge holds it,
	// #881): only a new commit merges, or the request withdrawn on this
	// head. A reading that couldn't tell whether changes are asked
	// (changesKnown false: the comments couldn't be read, a lookup failed
	// or was past the cap, or the comment list is full) doesn't merge
	// either: it fails closed. Nothing is marked tried; that reading is
	// checked again soon (holdMerge), since no event may come for it.
	if s.changesHeld(ans) {
		return errOwnHeld
	}
	if !ans.changesKnown {
		s.holdMergeSoon(ans, heldChangesWhy)
		return errOwnHeld
	}
	// The mode (mode.go, #1015): in Watch only Mergepace records that it
	// would have merged (an agent claimed nothing through it then, so the
	// claim isn't asked for, and only an agent the repository names
	// counts); in Hand out work people merge. A mode that can't be read
	// merges nothing.
	if !s.modeHold(ctx, ans, true) {
		return errOwnHeld
	}
	key := checkKey(ans.Repo, ans.PR) + "@" + ans.Head
	off := mergeOffPrefix + strings.ToLower(ans.Repo)
	now := s.Now()
	// waits says until when this commit, or the repository (off), waits
	// after an earlier try; zero when it doesn't. Call with s.mu held.
	waits := func() (until time.Time, isOff bool) {
		if s.mergeTried == nil || len(s.mergeTried) >= mergeTriedMax {
			s.mergeTried = keepOffPauses(s.mergeTried, now)
		}
		if at, ok := s.mergeTried[off]; ok && now.Sub(at) < mergeOffFor {
			return at.Add(mergeOffFor), true
		}
		if at, ok := s.mergeTried[key]; ok && now.Sub(at) < mergeRetryAfter {
			return at.Add(mergeRetryAfter), false
		}
		return time.Time{}, false
	}
	// Added to the merge queue already: it waits there (#723).
	if s.queuedHold(ans, key, now) {
		return errOwnHeld
	}
	s.mu.Lock()
	until, isOff := waits()
	s.mu.Unlock()
	if !until.IsZero() {
		// Checked again when the wait ends, not only at the next event.
		why := fmt.Sprintf("GitHub didn't merge this commit when Mergepace tried; Mergepace tries again from %s.", sinceText(until, now))
		if _, queue := mergeQueueIn(cfg.Merge); queue {
			why = fmt.Sprintf("The merge queue didn't merge this commit when Mergepace added it; Mergepace adds it again from %s.", sinceText(until, now))
		}
		if isOff {
			why = fmt.Sprintf("GitHub refused Mergepace's last merge here: give the app Contents and Pull requests: Read and write. Mergepace tries again from %s.", sinceText(until, now))
		}
		s.holdMerge(ans, why, until)
		return errOwnHeld
	}
	// Only the work of a task an agent claimed through Mergepace (#500):
	// a branch named like an agent's isn't enough, and a branch named
	// otherwise counts only when its own author claimed the task
	// (agentsWork, #3331). Without the claim history (or the pull
	// request's author) it doesn't merge, and nothing is marked tried, so
	// it is checked again soon (holdMerge).
	// Its landing label counts only while the settings read above still
	// name it (#1563).
	if !strings.EqualFold(ans.landLabel, s.landLabelOf(ctx, ans.Repo, cfg)) {
		ans.landLabel = ""
	}
	claimed, err := s.agentsWork(ctx, ans)
	if err != nil {
		if s.mergeLogLimits().claims.allow(ans.Repo, now) {
			s.Log.Warn("Mergepace merges: claim history unavailable, so it doesn't merge until it can read which tasks agents claimed; check the database", "repo", ans.Repo, "pr", ans.PR, "err", err)
		}
		s.holdMergeSoon(ans, heldClaimsWhy)
		return errOwnHeld
	}
	if !claimed {
		s.Log.Debug("Mergepace merges: no agent claimed this pull request's task through Mergepace, so it isn't merged", "repo", ans.Repo, "pr", ans.PR)
		// Say why, but only for an agent's pull request or one whose author
		// made a key behind a claim here (#5172). Nothing is marked tried:
		// once the description names a claimed task, the next check merges.
		if s.unclaimedAgentPull(ctx, ans) {
			s.holdMerge(ans, cmpOr(unclaimedNamedWhy(ans.tasks), unclaimedWhyFor(ctx, s.Router, ans.Repo))+s.landNext(ctx, ans.Repo, cfg), time.Time{})
		}
		return errOwnHeld
	}
	// A task it closes waits for an answer to a question (the question
	// label, #2152): a person can still merge it, Mergepace doesn't. A
	// label that can't be read holds it too (fail closed). Nothing is
	// marked tried, so once the label is removed the next check merges it.
	if s.questionHeld(ctx, ans) {
		return errOwnHeld
	}
	// Asked again after the claim read: a pause that came meanwhile holds
	// this merge too.
	if s.mergesPausedHold(ans) {
		return errOwnHeld
	}
	// The mode too: a switch away from Full meanwhile holds it (#1015).
	if !s.modeHold(ctx, ans, false) {
		return errOwnHeld
	}
	// Into the merge train: it merges once the train's CI passed, then
	// with these holds again (mergeInTrain), so no place is taken now.
	if mode == mergeJoinTrain {
		s.trainJoin(ctx, ans)
		return nil
	}
	// The check that decided this may have taken minutes: only the copy
	// that still leads the repository merges. Another one that took the
	// lead since decides again by itself.
	if !leadConfirmed(ctx) {
		s.Log.Warn("Mergepace merges: this server copy lost the repository before it merged; the copy that took it decides", "repo", ans.Repo, "pr", ans.PR)
		return errOwnHeld
	}
	// A place in this hour's merges, taken now so two checks at once
	// can't both pass the cap (the fix for main passes it); given back
	// if this doesn't merge.
	if !s.reserveMerge(ctx, ans.Repo, ans.PR, cfg.Merge) {
		s.noteHeld(ans.Repo, ans.PR)
		s.noteAuthorClaimed(ctx, ans)
		why, _ := s.mergeBrakeWhyAny(ans.Repo, cfg.Merge)
		if why == "" {
			why = fmt.Sprintf("Mergepace merges at most %d pull requests an hour here, and the last hour is full.", cfg.Merge.MergesPerHour())
		}
		s.holdMerge(ans, s.brakeHeldWhy(ans.Repo, why, cfg.Merge), time.Time{})
		return errOwnHeld
	}
	s.mu.Lock()
	if until, _ := waits(); !until.IsZero() {
		s.mu.Unlock()
		s.unreserveMerge(ans.Repo, ans.PR)
		return errOwnHeld // another check took this commit meanwhile
	}
	s.mergeTried[key] = now
	s.mu.Unlock()

	// With the code host's merge queue on (merge.queue, #723), the same
	// commit goes to the queue instead, after the same holds.
	if mq, ok := mergeQueueIn(cfg.Merge); ok {
		if mode == mergeInTrain {
			// The queue was turned on since the train was built: the
			// train stops, and the queue takes the pull request.
			s.unreserveMerge(ans.Repo, ans.PR)
			s.mu.Lock()
			delete(s.mergeTried, key)
			s.mu.Unlock()
			return errTrainQueueOn
		}
		s.enqueueAllowed(ctx, ans, mq, key, now)
		return nil
	}

	// Merging is a merge check's last step: urgent, so it goes on while the
	// git host's budget is kept for merge checks (#573).
	merge := func() error {
		if acts, elsewhere, err := actsElsewhere(s, ans.Repo); elsewhere {
			if err == nil {
				err = acts.Merge(integration.WithPriority(integration.WithCaller(ctx, "merge check"), integration.Urgent), ans.PR, ans.Head)
			}
			return err
		}
		return codehost.MergeByPath(integration.WithPriority(integration.WithCaller(ctx, "merge check"), integration.Urgent), s.revertHost(), ans.PR, ans.Head,
			func(ctx context.Context, reread bool) (string, error) { return s.checkRepoID(ctx, ans.Repo, reread) })
	}
	err = merge()
	// Another merge landed first. Try the same commit again within seconds
	// before leaving it to the timer.
	for _, d := range mergeRaceBackoff {
		if r, ok := codehost.RefusedMerge(err); !ok || r.Why != codehost.MergeBaseMoved || ctx.Err() != nil {
			break
		}
		s.waitMerge(ctx, d)
		err = merge()
	}
	if err != nil {
		s.unreserveMerge(ans.Repo, ans.PR)
	}
	refusal, refused := codehost.RefusedMerge(err)
	if refused {
		// Stuck now shows merge_failed for this head, with the answer.
		s.mergeFailed(ans, refusal)
	}
	switch {
	case err == nil:
		// Merged: its folders are free for the fresh-base rule now, not
		// when its place was taken (#1887).
		s.queue().confirmMerge(ans.Repo, ans.PR)
		s.mergeUnheld(ans)
		// Its changed files are kept for suggested files, from the read
		// this decision made (mergedfiles.go).
		s.saveMerged(ans.Repo, ans.PR, ans.Head, now)
		s.Log.Info("merged by Mergepace: the merge rules allow it", "repo", ans.Repo, "pr", ans.PR, "head", ans.Head)
	case refused && refusal.Why == codehost.MergeNoPermission:
		s.mu.Lock()
		s.mergeTried[off] = now
		s.mu.Unlock()
		s.Log.Warn("Mergepace merges: GitHub refused; give the app Contents and Pull requests: Read and write. Trying again in 30 minutes", "repo", ans.Repo, "pr", ans.PR)
		// No check is queued for then: Stuck now shows the refusal
		// (merge_failed), and the next check after it tries again.
		s.holdMerge(ans, fmt.Sprintf("GitHub refused Mergepace's merge: give the app Contents and Pull requests: Read and write. Mergepace tries again with the next check after %s.", sinceText(now.Add(mergeOffFor), now)), time.Time{})
	case refused:
		// Not mergeable (conflicts, branch protection, a newer push, no
		// merge method allowed): the next event or try decides again.
		// Nothing more is queued (Stuck now shows the refusal,
		// merge_failed), so a refusal that lasts isn't tried over and
		// over.
		s.Log.Info("Mergepace merges: GitHub didn't merge it", "repo", ans.Repo, "pr", ans.PR, "status", refusal.Status, "err", err)
		at := now.Add(mergeRetryAfter)
		if (refusal.Why == codehost.MergeNotReady || refusal.Why == codehost.MergeBaseMoved) && s.retrySoon(key, ans.Repo, ans.PR, now) {
			at = now.Add(mergeSoon)
		}
		s.holdMerge(ans, fmt.Sprintf("GitHub didn't merge this commit when Mergepace tried; Mergepace tries again with the next check after %s.", sinceText(at, now)), time.Time{})
	default:
		// A hiccup: let the next check try again at once, and queue one
		// soon in case no event comes (holdMerge).
		s.mu.Lock()
		delete(s.mergeTried, key)
		s.mu.Unlock()
		s.Log.Warn("Mergepace merges: couldn't reach GitHub; trying again with the next check", "repo", ans.Repo, "pr", ans.PR, "err", err)
		s.holdMergeSoon(ans, heldUnreachedWhy)
	}
	return err
}

// closedTasks is the tasks pd closes ("Closes #12", "Fixes #12"), as "#N":
// not those it is "Part of", whose partial work may merge before the task
// is done.
func closedTasks(pd github.PullDetail) []string {
	var out []string
	for _, n := range github.ClosedBy(pd.Body) {
		out = append(out, "#"+strconv.Itoa(n))
	}
	return out
}

// questionHeld says whether Mergepace's own merge of ans waits because a
// task it closes waits for an answer to a question, or whether one does
// can't be read (fail closed): questionWait, as can_merge reads it
// (questionHold). A task canceled in its task tool holds it too
// (canceledTask), and so does one another pull request did (doneByOther).
func (s *Server) questionHeld(ctx context.Context, ans mergeAnswer) bool {
	task, label, unread := s.questionWait(ctx, ans)
	switch {
	case unread:
		s.Log.Info("Mergepace merges: couldn't read which tasks wait for an answer, so it doesn't merge yet; the next check asks again", "repo", ans.Repo, "pr", ans.PR, "task", task)
		s.holdMergeSoon(ans, questionUnreadWhy(task))
		return true
	case task != "":
		s.Log.Info(questionWhy(task, label), "repo", ans.Repo, "pr", ans.PR)
		// Removing the label is an event: no check is queued for it.
		s.holdMerge(ans, questionWhy(task, label), time.Time{})
		return true
	}
	if issue, by := doneByOther(s, ans); by > 0 {
		why := stuck.NotNeeded(issue, by) + " " + stuck.NotNeededFix(ans.PR, issue)
		s.Log.Info("Mergepace merges: another pull request did this one's task", "repo", ans.Repo, "pr", ans.PR, "by", by)
		s.holdMergeSoon(ans, why)
		return true
	}
	// No event says that a task was opened again in its tool, or that the
	// tool answers again, so both are checked again by themselves.
	t, held := canceledTask(s, ans)
	if held {
		why, needs := canceledWords(t)
		s.Log.Info("Mergepace merges: a task it finishes was canceled in its task tool, or can't be read there", "repo", ans.Repo, "pr", ans.PR, "task", t.Ref, "state", t.State)
		s.holdMergeSoon(ans, why+" "+needs)
	}
	return held
}

// mergeAnswerMax bounds the code host's answer kept in a merge_failed
// event.
const mergeAnswerMax = 200

// mergeFailed records that the code host refused Mergepace's merge of
// ans's head (events.MergeFailed), with its status ("-" for none) and its
// answer, cut short and on one line.
func (s *Server) mergeFailed(ans mergeAnswer, r *codehost.MergeRefusal) {
	if s.Events == nil {
		return
	}
	head := ans.Head
	if len(head) > 12 {
		head = head[:12]
	}
	status := "-"
	if r.Status != 0 {
		status = strconv.Itoa(r.Status)
	}
	s.Events.Add(events.Event{At: s.Now(), Repo: ans.Repo, Kind: events.MergeFailed, PR: ans.PR,
		Detail: head + " " + status + " " + answerLine(r.Message)})
}

// answerLine is a code host's answer on one line and at most
// mergeAnswerMax bytes, cut at a character boundary.
func answerLine(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > mergeAnswerMax {
		cut := mergeAnswerMax
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "…"
	}
	return msg
}

// mergesItself says whether Mergepace itself merges ans's pull request
// once nothing holds it, as mergeAllowed decides: merge checks on, the
// repository lets Mergepace merge, the mode is Full, an agent opened it,
// it isn't a draft, CI passed on its head (testsPass) and it is the
// agents' work (agentsWork). It reads no rules: the caller knows they allow it.
// Anything it can't read is "no", so nobody is told to wait for a merge
// that doesn't come (#1622).
func (s *Server) mergesItself(ctx context.Context, ans mergeAnswer) bool {
	if ans.Draft || !ans.testsPass() || ans.Head == "" || !mergesHere(ctx, s, ans.Repo) {
		return false
	}
	claimed, err := s.agentsWork(ctx, ans)
	return err == nil && claimed
}

// mergesHere says whether Mergepace merges the agents' work in repo at
// all: checks on, merging turned on and the full mode. Anything it can't
// read says no.
func mergesHere(ctx context.Context, s *Server, repo string) bool {
	if !s.checksOn() || !s.mergingOn(ctx, repo) {
		return false
	}
	m, known := s.modeOf(repo)
	return known && m == settings.ModeFull
}

// agentsWork says whether ans's pull request is the agents' work, which
// Mergepace merges itself:
//   - an agent the repository names opened it (byAgent) and an agent
//     claimed one of its tasks through Mergepace (taskClaimed); or
//   - whatever its branch is called, it isn't from a fork and one of its
//     tasks was claimed through Mergepace with a key its own author made
//     (the claim's maker is the pull request's author's account, #3331):
//     a builder that claims through Mergepace and opens its pull request
//     on a fix/... or builder-... branch from that same account; or
//   - it is the revert Mergepace itself opened to undo a merge (ownUndo,
//     #1616), which names no task; or
//   - its landing label counts (ans.landLabel, #1563) and nobody took it off
//     since the decision, whatever its task, branch or author.
//
// The second reads the pull request (its author and where its branch
// is) only when such a claim exists, so a person's pull request with no
// claim costs no call to the code host. A claim with no known maker
// counts only for the first. Anything it can't read is an error, never
// "yes": the caller fails closed.
func (s *Server) agentsWork(ctx context.Context, ans mergeAnswer) (bool, error) {
	claimed, err := s.agentsClaimed(ctx, ans)
	if claimed && err == nil || s.ownUndo(ctx, ans.Repo, ans.PR) {
		return true, nil
	}
	if ans.landLabel == "" {
		return claimed, err
	}
	last, found, lerr := s.lastLandLabel(ctx, ans.Repo, ans.PR, ans.landLabel)
	return lerr == nil && found && last.Added, lerr
}

// lastLandLabel is the last change of label on pull request pr of repo:
// from the saved events and the ones kept in memory, never the code host.
// Only this repository's own count, never those of an older one with its name
// (#1573): while it isn't known since when it exists, that is an error.
func (s *Server) lastLandLabel(ctx context.Context, repo string, pr int, label string) (landlabel.Change, bool, error) {
	since, known := ownHistory(ctx, s, repo)
	if !known {
		return landlabel.Change{}, false, errors.New("when the repository was made isn't known yet")
	}
	evs := s.Events.Recent(repo, maxMergeClaimEvents)
	if s.Why != nil {
		ctx, cancel := context.WithTimeout(ctx, whyReadWait)
		defer cancel()
		saved, err := s.Why.WhyEventsForPR(ctx, repo, pr, s.Now())
		if err != nil {
			return landlabel.Change{}, false, err
		}
		evs = append(evs, saved...)
	}
	last, found := landlabel.Last(events.Since(evs, since), pr, label)
	return last, found, nil
}

// landLabelOf is the landing label in force for repo, whose settings are
// cfg: "" while Mergepace's merging is off, and what the levels above that
// bind the merge rules allow (mergeHold.landLabel).
func (s *Server) landLabelOf(ctx context.Context, repo string, cfg config.Config) string {
	if !cfg.Merging.Enabled || cfg.Merging.LandLabel == "" {
		return ""
	}
	server := s.Config
	if s.Settings != nil {
		server = s.Settings.Base
	}
	return s.mergeHoldOf(ctx, repo).landLabel(cfg.Merging.LandLabel, server.Merging.LandLabel)
}

// landLabel is the landing label in force for a repository whose own is own,
// the server's being server, with the same locks as standalone: locked, the
// server's; "only stricter", own when the server has that label too; while
// the levels can't be read, none (fail closed).
func (h mergeHold) landLabel(own, server string) string {
	switch {
	case h.unread:
		return ""
	case h.lock != nil:
		return server
	case h.stricter && !strings.EqualFold(own, server):
		return ""
	}
	return own
}

// landedPull is the landing label that lets Mergepace merge p of repo with
// no claimed task (#1563), "" when none does: p may land by it
// (landlabel.Candidate) and the account that put it on last has write access
// now, or is one of agents.authors (landlabel.Counts). An error means who put
// it on couldn't be read: it doesn't count.
func (s *Server) landedPull(ctx context.Context, repo string, p landlabel.Pull, cfg config.Config) (string, error) {
	if !landlabel.Candidate(cfg.Merging.LandLabel, p) {
		return "", nil
	}
	label := s.landLabelOf(ctx, repo, cfg)
	if !landlabel.Candidate(label, p) {
		return "", nil
	}
	last, found, err := s.lastLandLabel(ctx, repo, p.Number, label)
	if err != nil || !found {
		return "", err
	}
	if !landlabel.Counts(last, cfg.Agents.Authors, func(login string) (writer, ok bool) {
		writer, _, ok = s.writeAccess(ctx, repo, login)
		return writer, ok
	}) {
		return "", nil
	}
	return label, nil
}

// agentsClaimed is agentsWork by claims alone.
func (s *Server) agentsClaimed(ctx context.Context, ans mergeAnswer) (bool, error) {
	if ans.byAgent {
		return s.taskClaimed(ctx, ans.Repo, ans.tasks)
	}
	made, err := s.taskClaimedWhere(ctx, ans.Repo, ans.tasks, func(e events.Event) bool { return e.MakerID > 0 })
	if err != nil || !made {
		return false, err
	}
	if opened, elsewhere := openedElsewhere(ctx, s, ans); elsewhere {
		var unread error
		made, err = s.taskClaimedWhere(ctx, ans.Repo, ans.tasks, func(e events.Event) bool {
			ok, err := opened(e.MakerID)
			unread = cmp.Or(unread, err)
			return ok
		})
		return made, cmp.Or(err, unread)
	}
	owner, name, _ := strings.Cut(ans.Repo, "/")
	pd, err := s.GitHub.GetPull(integration.WithCaller(ctx, "merge check"), owner, name, ans.PR)
	if err != nil {
		return false, err
	}
	if pd.State != "open" || pd.Merged || pd.User.ID <= 0 || pullFromFork(pd) {
		return false, nil
	}
	return s.taskClaimedWhere(ctx, ans.Repo, ans.tasks, func(e events.Event) bool { return e.MakerID == pd.User.ID })
}

// openedElsewhere asks whether a person of the main host, by their number
// there, opened ans's change on another host, with the account they linked;
// elsewhere is false for a pull request of the main host. Each is asked about
// once.
func openedElsewhere(ctx context.Context, s *Server, ans mergeAnswer) (opened func(user int64) (bool, error), elsewhere bool) {
	acts, elsewhere, err := actsElsewhere(s, ans.Repo)
	if !elsewhere {
		return nil, false
	}
	known := map[int64]bool{}
	return func(user int64) (bool, error) {
		if err != nil {
			return false, err
		}
		if ok, asked := known[user]; asked {
			return ok, nil
		}
		ok, err := acts.OpenedBy(ctx, ans.PR, user)
		if err == nil {
			known[user] = ok
		}
		return ok, err
	}, true
}

// unclaimedWhy is what a hold says when an agent's pull request names no task
// an agent claimed through Mergepace (#5172); unclaimedTrackerWhy says it
// for a repository connected to a task tracker, naming the form of the
// tracker's tasks too (#874).
const (
	unclaimedWhy        = `Mergepace doesn't merge this pull request: it names no task an agent claimed. Write "Part of #N" or "Fixes #N" for its task in the description, or merge it yourself.`
	unclaimedTrackerWhy = `Mergepace doesn't merge this pull request: it names no task an agent claimed. Write "Part of #N", "Fixes #N" or, for a tracker's task, "Fixes LIN-482" for its task in the description, or merge it yourself.`
)

// unclaimedNamedStart starts what a hold says when the pull request names
// an issue as its task but no agent claimed it (unclaimedNamedWhy).
const unclaimedNamedStart = "Mergepace doesn't merge this pull request yet: it names "

// unclaimedNamedWhy is the unclaimed hold's wording for a pull request whose
// description names issues as its tasks (tasks, prTasks): what is missing
// is the claim, maybe after an Allow (#1084), not a task. "" when it names
// none: unclaimedWhy says to name one.
func unclaimedNamedWhy(tasks []string) string {
	var named []string
	for _, t := range tasks {
		if strings.HasPrefix(t, "#") && !slices.Contains(named, t) {
			named = append(named, t)
		}
	}
	if len(named) == 0 {
		return ""
	}
	these, that := strings.Join(named, ", "), "that task"
	if len(named) > 1 {
		that = "those tasks"
	}
	return unclaimedNamedStart + these + ", but no agent claimed " + that + " through Mergepace yet. If Today lists " + these + " under Needs you, allow it there first, then claim it; or merge the pull request yourself."
}

// isUnclaimedWhy says whether why is any wording of unclaimedWhy.
func isUnclaimedWhy(why string) bool {
	return strings.HasPrefix(why, unclaimedWhy) || strings.HasPrefix(why, unclaimedTrackerWhy) || strings.HasPrefix(why, unclaimedNamedStart)
}

// landNext is what the unclaimed hold says after any of its wordings: the
// landing label merges it with no task (#1564), or where to turn landing on
// while it is off. "" where neither can be done: merging is off, or the merge
// rules are locked above the repository.
func (s *Server) landNext(ctx context.Context, repo string, cfg config.Config) string {
	if _, elsewhere, _ := actsElsewhere(s, repo); elsewhere || !cfg.Merging.Enabled {
		return ""
	}
	if label := s.landLabelOf(ctx, repo, cfg); label != "" {
		return ` Or add the label "` + label + `", from an account with write access: Mergepace then merges it with no task.`
	}
	if h := s.mergeHoldOf(ctx, repo); s.Settings == nil || h.unread || h.lock != nil || h.stricter {
		return ""
	}
	return ` Or have an admin turn on "Land pull requests that have no task" (Merging, under Who merges): a label is then enough.`
}

// unclaimedWhyFor is the unclaimed hold's wording for repo: the tracker's
// form too when one of r's task sources, a tracker, is connected to it, or
// when that can't be looked up (it only adds a form to the advice).
func unclaimedWhyFor(ctx context.Context, r *route.Router, repo string) string {
	if r == nil {
		return unclaimedWhy
	}
	for _, src := range r.TaskSources {
		if c, ok := src.(route.ConnectedSource); ok {
			if on, err := c.Connected(ctx, repo); on || err != nil {
				return unclaimedTrackerWhy
			}
		}
	}
	return unclaimedWhy
}

// unclaimedAgentPull says whether ans's pull request is one an agent opened
// (byAgent), or one whose author made the key behind a claim in this
// repository, so a missing task is worth saying. The second looks only at
// the recent events and reads the pull request only when one of them has a
// maker, so a person's pull request in a repository with no such claim costs
// no call to the code host. Anything it can't read says nothing.
func (s *Server) unclaimedAgentPull(ctx context.Context, ans mergeAnswer) bool {
	if ans.byAgent {
		return true
	}
	if s.Events == nil {
		return false
	}
	makers := map[int64]bool{}
	for _, e := range s.Events.Recent(ans.Repo, maxMergeClaimEvents) {
		if e.Kind == events.ClaimGranted && e.MakerID > 0 {
			makers[e.MakerID] = true
		}
	}
	if len(makers) == 0 {
		return false
	}
	if opened, elsewhere := openedElsewhere(ctx, s, ans); elsewhere {
		for id := range makers {
			if ok, err := opened(id); ok && err == nil {
				return true
			}
		}
		return false
	}
	owner, name, _ := strings.Cut(ans.Repo, "/")
	pd, err := s.GitHub.GetPull(integration.WithCaller(ctx, "merge check"), owner, name, ans.PR)
	if err != nil || pd.State != "open" || pd.Merged || pullFromFork(pd) {
		return false
	}
	return makers[pd.User.ID]
}

// noteAuthorClaimed records on ans's kept decision that its pull request
// is merged through its author's claim (agentsWork, not byAgent), so the
// board's held reason counts it while the merge brake holds it
// (mergesWaiting). Only for a pull request no listed agent opened; a
// claim history or pull request that can't be read records nothing (not
// counted: it is a number to show, never a reason to merge).
func (s *Server) noteAuthorClaimed(ctx context.Context, ans mergeAnswer) {
	if ans.byAgent || ans.authorClaimed {
		return
	}
	if ok, err := s.agentsWork(ctx, ans); err != nil || !ok {
		return
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	a, ok := q.answers.get(ans.Repo, ans.PR)
	if !ok || a.ans.Head != ans.Head {
		return
	}
	a.ans.authorClaimed = true
	q.answers.put(ans.Repo, ans.PR, a)
}

// pullFromFork reports whether pd comes from another repository than the
// one it goes to, as github.PullRequest.FromFork does: either repository
// not known (or the fork deleted) counts as a fork, the stricter answer.
func pullFromFork(pd github.PullDetail) bool {
	base, head := pd.Base.Repo, pd.Head.Repo
	if base == nil || base.FullName == "" || head == nil || head.FullName == "" {
		return true
	}
	return !strings.EqualFold(head.FullName, base.FullName)
}

// mergeOffPrefix starts a repository's "off" pause key in mergeTried.
const mergeOffPrefix = "off "

// keepOffPauses is a fresh mergeTried holding only tried's "off" pauses that
// still run at now, at most mergeOffMax of them (the latest ones), so a full
// map starting over doesn't let a repository GitHub just refused try again
// before its mergeOffFor is up. It keeps the heads still marked as in the
// merge queue too (mergeQueuedSuffix, within mergeQueuedFor; at most
// mergeOffMax, the latest), so starting over doesn't add them again.
func keepOffPauses(tried map[string]time.Time, now time.Time) map[string]time.Time {
	type mark struct {
		key string
		at  time.Time
	}
	var pauses, queued []mark
	for k, at := range tried {
		switch {
		case strings.HasPrefix(k, mergeOffPrefix) && now.Sub(at) < mergeOffFor:
			pauses = append(pauses, mark{k, at})
		case strings.HasSuffix(k, mergeQueuedSuffix) && now.Sub(at) < mergeQueuedFor:
			queued = append(queued, mark{k, at})
		}
	}
	fresh := make(map[string]time.Time, len(pauses)+len(queued))
	for _, live := range [][]mark{pauses, queued} {
		if len(live) > mergeOffMax {
			sort.Slice(live, func(i, j int) bool { return live[i].at.After(live[j].at) })
			live = live[:mergeOffMax]
		}
		for _, m := range live {
			fresh[m.key] = m.at
		}
	}
	return fresh
}

// maxMergeClaimEvents bounds the recent events taskClaimed looks through
// before it asks the saved claim history (itself bounded by TaskClaims).
const maxMergeClaimEvents = 2000

// taskClaimed says whether an agent claimed one of tasks (prTasks: the
// pull request's branch, the issues it closes, the tasks it fixes) in repo
// through Mergepace: a claim_granted event for it, among the recent events
// (the log keeps events.KeepPerRepo per repository, and at most
// maxMergeClaimEvents are looked through) or in the saved claim history.
// No tasks (all empty after trimming) is "no" at once, without asking the
// history.
// A claim among the recent events is "yes" even without a database;
// otherwise, without the history (no database, an error) the answer is an
// error, never "no": the caller fails closed. Names compare trimmed and
// without case, as textBuilders does.
func (s *Server) taskClaimed(ctx context.Context, repo string, tasks []string) (bool, error) {
	return s.taskClaimedWhere(ctx, repo, tasks, nil)
}

// taskClaimedWhere is taskClaimed counting only the claims keep keeps (nil
// keeps every one).
func (s *Server) taskClaimedWhere(ctx context.Context, repo string, tasks []string, keep func(events.Event) bool) (bool, error) {
	is := map[string]bool{}
	for _, t := range tasks {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			is[t] = true
		}
	}
	if len(is) == 0 {
		return false, nil
	}
	claim := func(e events.Event) bool {
		return e.Kind == events.ClaimGranted && is[strings.ToLower(strings.TrimSpace(e.Task))] && (keep == nil || keep(e))
	}
	if s.Events != nil {
		for _, e := range s.Events.Recent(repo, maxMergeClaimEvents) {
			if claim(e) {
				return true, nil
			}
		}
	}
	if s.TaskClaims == nil {
		return false, errNoHistory
	}
	saved, err := s.TaskClaims(ctx, repo, tasks)
	if err != nil {
		return false, err
	}
	for _, e := range saved {
		if claim(e) {
			return true, nil
		}
	}
	return false, nil
}

// retrySoon makes a commit GitHub called "not mergeable" for the first time
// eligible again after mergeSoon (not mergeRetryAfter), and checks the pull
// request again then; it reports whether it did. A second refusal of the
// same commit waits the full mergeRetryAfter.
func (s *Server) retrySoon(key, repo string, pr int, now time.Time) bool {
	soon := key + " soon"
	s.mu.Lock()
	if _, again := s.mergeTried[soon]; again {
		s.mu.Unlock()
		return false
	}
	s.mergeTried[soon] = now
	s.mergeTried[key] = now.Add(mergeSoon - mergeRetryAfter)
	s.mu.Unlock()
	at := now.Add(mergeSoon)
	q := s.queue()
	q.mu.Lock()
	old, queued := q.due[checkKey(repo, pr)]
	q.mu.Unlock()
	if queued && !old.at.After(at) {
		return true // a check already comes sooner: don't push it back
	}
	s.schedule(checkJob{repo: repo, pr: pr, at: at})
	return true
}

// agentPull says whether p is an agent's pull request: replay.IsAgent
// (its branch, author or bot), or, for a pull request that isn't from a
// fork, one whose task (its branch, the issues it closes or is part of, the
// tasks it fixes, the refs of any source its description says it finishes,
// such as a connected tracker's "Fixes LIN-482", #976) an agent claimed
// through Mergepace, whatever its branch is called. It uses the same facts
// as the merge decision's "opened by" (merge.go: taskClaimed), so a
// builder's pull request on a fix/... branch gets a reviewer and counts as
// the agents' work. Without the saved claims
// the recent ones decide; any other read error counts as an agent's (fail
// closed), as in merge.go. replay.IsAgent itself is unchanged.
func (s *Server) agentPull(ctx context.Context, repo string, p codehost.Change, cfg config.Config) bool {
	if replay.IsAgent(p, cfg) {
		return true
	}
	if p.FromFork {
		return false
	}
	if s.landsByLabel(ctx, repo, p, cfg) {
		return true
	}
	return s.claimedTasks(ctx, repo, append(pullRequestTasks(p.Head, p.Closes, p.PartOf, p.Fixes), p.ClosingRefs...))
}

// landsByLabel says whether p's landing label counts (landedPull), so a
// pull request Mergepace merges by it waits for reviews and is brought up to
// date as an agent's. What can't be read doesn't count.
func (s *Server) landsByLabel(ctx context.Context, repo string, p codehost.Change, cfg config.Config) bool {
	l, err := s.landedPull(ctx, repo, landlabel.Pull{Number: p.Number, Branch: p.Head, Labels: p.Labels, Fork: p.FromFork, Draft: p.Draft}, cfg)
	return err == nil && l != ""
}

// AgentPull is agentPull for the router's board (route.Router.AgentPull), so
// the agent count and the unreviewed list agree with the dispatcher.
func (s *Server) AgentPull(ctx context.Context, repo string, p codehost.Change, cfg config.Config) bool {
	return s.agentPull(ctx, repo, p, cfg)
}

// claimedTasks says whether an agent claimed one of tasks through
// Mergepace, failing closed (see agentPull).
func (s *Server) claimedTasks(ctx context.Context, repo string, tasks []string) bool {
	claimed, err := s.taskClaimed(ctx, repo, tasks)
	return claimed || (err != nil && !errors.Is(err, errNoHistory))
}

// pullRequestTasks lists the tasks a pull request is for, as prTasks does
// for a pull request's details: its branch, "#N" for each issue it closes
// or is part of, and the Mergepace tasks it fixes.
func pullRequestTasks(branch string, closes, partOf []int, fixes []string) []string {
	var out []string
	if branch != "" {
		out = append(out, branch)
	}
	for _, n := range closes {
		out = append(out, "#"+strconv.Itoa(n))
	}
	for _, n := range partOf {
		out = append(out, "#"+strconv.Itoa(n))
	}
	return append(out, fixes...)
}

// ---- Saying why Mergepace's own merge waits (#3543) --------------------------

const (
	// mergeHeldSuffix marks, in mergeTried, since when an allowed head's
	// merge has waited on a hold no event lifts (heldRecheckAt).
	mergeHeldSuffix = " held"
	// mergeHeldRecheckFor is how long such a head is checked again by
	// itself; after that only an event or the sweep checks it.
	mergeHeldRecheckFor = 3 * time.Hour
	// mergeHeldLinesMax bounds repo_status's held lines about merges.
	mergeHeldLinesMax = 20
)

// What a hold of Mergepace's own merge says when no event lifts it: the
// pull request is checked again by itself (holdMergeSoon).
const (
	heldSettingsWhy  = "Mergepace can't read this repository's settings right now, so it doesn't merge until it can."
	heldPauseWhy     = "Saved settings are still loading, so Mergepace can't tell yet whether merging is paused here."
	heldModeWhy      = "Saved settings are still loading, so Mergepace can't tell yet whether it merges here."
	heldChangesWhy   = "Mergepace couldn't tell whether changes are asked on this commit, so it doesn't merge until it can."
	heldClaimsWhy    = "Mergepace couldn't read which tasks agents claimed, so it doesn't merge until it can."
	heldUnreachedWhy = "Mergepace couldn't reach GitHub to merge it."
)

// holdMerge notes on ans's kept decision why Mergepace's own merge of
// its allowed head waits (repo_status's held says it), and when recheck
// isn't zero queues a check of the pull request then, so a hold no event
// lifts doesn't leave it waiting for the next sweep. A check queued
// sooner keeps its time.
func (s *Server) holdMerge(ans mergeAnswer, why string, recheck time.Time) {
	s.setMergeHeld(ans, hostWords(ans.Repo, why))
	if !recheck.IsZero() {
		s.scheduleRetry(checkJob{repo: ans.Repo, pr: ans.PR, at: recheck})
	}
}

// holdMergeSoon is holdMerge for a hold no event lifts (something that
// couldn't be read): checked again at heldRecheckAt, which the words say.
func (s *Server) holdMergeSoon(ans mergeAnswer, why string) {
	now := s.Now()
	at := s.heldRecheckAt(ans, now)
	if !at.IsZero() {
		why += " Mergepace checks again at " + sinceText(at, now) + "."
	}
	s.holdMerge(ans, why, at)
}

// heldRecheckAt is when ans's head, held by something no event lifts, is
// checked again: as long after now as it has been held so far, at least a
// minute and at most mergeRetryAfter, so a short hiccup costs a check a
// minute later and a long one a check every mergeRetryAfter. After
// mergeHeldRecheckFor it is zero: only an event or the sweep checks it
// then.
func (s *Server) heldRecheckAt(ans mergeAnswer, now time.Time) time.Time {
	k := checkKey(ans.Repo, ans.PR) + "@" + ans.Head + mergeHeldSuffix
	s.mu.Lock()
	if s.mergeTried == nil || len(s.mergeTried) >= mergeTriedMax {
		s.mergeTried = keepOffPauses(s.mergeTried, now)
	}
	first, ok := s.mergeTried[k]
	if !ok {
		first = now
		s.mergeTried[k] = now
	}
	s.mu.Unlock()
	held := now.Sub(first)
	if held >= mergeHeldRecheckFor {
		return time.Time{}
	}
	return now.Add(min(max(held, mergeSoon), mergeRetryAfter))
}

// mergeUnheld is what follows Mergepace merging ans's head: nothing holds
// it any more.
func (s *Server) mergeUnheld(ans mergeAnswer) {
	s.mu.Lock()
	delete(s.mergeTried, checkKey(ans.Repo, ans.PR)+"@"+ans.Head+mergeHeldSuffix)
	s.mu.Unlock()
	s.setMergeHeld(ans, "")
}

// setMergeHeld sets why on the kept decision of ans's pull request when it
// is about ans's head (a newer decision is left alone).
func (s *Server) setMergeHeld(ans mergeAnswer, why string) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	a, ok := q.answers.get(ans.Repo, ans.PR)
	if !ok || a.ans.Head != ans.Head || a.ans.mergeHeld == why {
		return
	}
	a.ans.mergeHeld = why
	q.answers.put(ans.Repo, ans.PR, a)
}

// mergesPausedHold is mergesPaused (pauseOf: a pause that can't be read
// holds too) for Mergepace's own merge of ans, noting the hold
// (holdMerge): a pause that can't be read yet is checked again by itself;
// a pause in force waits for the resume, an event.
func (s *Server) mergesPausedHold(ans mergeAnswer) bool {
	p, _, err := s.pauseChecked(ans.Repo)
	switch {
	case errors.Is(err, errPauseLoading):
		s.holdMergeSoon(ans, heldPauseWhy)
		return true
	case err != nil:
		// The repository's ID can't be checked: its words, as can_merge's.
		s.holdMergeSoon(ans, err.Error()+" Nothing merges until then.")
		return true
	case p != nil:
		s.holdMerge(ans, pauseWords(ans.Repo, p)+" Nothing merges until it's resumed.", time.Time{})
		return true
	}
	return false
}

// modeHold says whether repo's mode lets Mergepace merge ans (Full). In
// Watch only, the first look (first) records that it would have merged an
// agent's pull request; a mode that can't be read yet holds it, noted and
// checked again by itself (holdMergeSoon). Hand out work isn't a hold:
// people merge there.
func (s *Server) modeHold(ctx context.Context, ans mergeAnswer, first bool) bool {
	m, known := s.modeOf(ans.Repo)
	switch {
	case !known:
		s.holdMergeSoon(ans, heldModeWhy)
		return false
	case m == settings.ModeWatch:
		// Not when Full would hold it for a question (questionHeld): the
		// Report must not say it would have merged what Full waits on.
		if first && ans.byAgent && !s.questionHeld(ctx, ans) {
			s.wouldMerge(ans)
		}
		return false
	}
	return m == settings.ModeFull
}

// brakeHeldWhy is why, the brake's words for repo (mergeBrakeWhyAny), with
// when the merges-per-hour cap has room again when that is what holds it
// (the hold after a dropped delivery says its own time).
func (s *Server) brakeHeldWhy(repo, why string, policy mergerule.Policy) string {
	if _, held := s.deliveryHold(repo); held {
		return why
	}
	full, _, most := s.capFull(repo, policy)
	if !full {
		return why
	}
	if at := s.capRoomAt(repo, most); !at.IsZero() {
		why += " It can merge again from " + sinceText(at, s.Now()) + "."
	}
	return why
}

// capRoomAt is when repo's last hour has room under a cap of most merges
// again, counting what the cap counts (mergesLastHourLocked: agents' merges
// in the last hour and Mergepace's own); zero when it has room now.
func (s *Server) capRoomAt(repo string, most int) time.Time {
	now := s.Now()
	last := map[int]time.Time{}
	note := func(pr int, at time.Time) {
		if now.Sub(at) < time.Hour && at.After(last[pr]) {
			last[pr] = at
		}
	}
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if e.Kind == events.PRMerged && e.PR > 0 && agentMerge(e) {
				note(e.PR, e.At)
			}
		}
	}
	q := s.queue()
	q.mu.Lock()
	for _, m := range q.brakeLocked().own[strings.ToLower(repo)] {
		note(m.pr, m.at)
	}
	q.mu.Unlock()
	if most <= 0 || len(last) < most {
		return time.Time{}
	}
	times := make([]time.Time, 0, len(last))
	for _, at := range last {
		times = append(times, at)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	// Room once all but most-1 of them are over an hour old.
	return times[len(times)-most].Add(time.Hour)
}

// mergeHeldLines is repo_status's held lines about Mergepace's own merges:
// for each open pull request (open) whose kept decision on its head says
// a hold stops Mergepace merging it (holdMerge), which hold and until
// when. At most mergeHeldLinesMax; it reads only this copy's memory.
func (s *Server) mergeHeldLines(repo string, open []codehost.Change) []string {
	var out []string
	for _, p := range open {
		if len(out) >= mergeHeldLinesMax {
			break
		}
		ans, _, ok := s.keptDecision(repo, p.Number)
		if !ok || ans.mergeHeld == "" || (p.HeadSHA != "" && p.HeadSHA != ans.Head) {
			continue
		}
		out = append(out, fmt.Sprintf("#%d can be merged, but Mergepace doesn't merge it yet: %s", p.Number, ans.mergeHeld))
	}
	return out
}
