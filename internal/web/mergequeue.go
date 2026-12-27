package web

// The code host's own merge queue (merge.queue, #723; launch design,
// "Batching through the code host's own queue"): with it on, an agent's
// pull request the merge rules allow is added to the queue at exactly the
// decided commit instead of Mergepace merging it alone (enqueueAllowed,
// from mergeAllowed, after every hold a merge has). A pull request the
// queue takes out counts as a refused merge (noteDequeued), and the merge
// rules check also reports on the queue's own commits (mergeGroupCheck),
// so the queue doesn't wait for it forever. The code host's own names
// for the queue's events, branches and reasons are its adapter's
// (mergequeue.Queue): nothing here names them.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// mergeQueueIn is the merge queue p's merge.queue names among the server's
// (mergequeue.Queues), if any: not set, off, or a name the server has no
// queue for is none (Policy.QueueIn), and Mergepace merges itself.
func mergeQueueIn(p mergerule.Policy) (mergequeue.Queue, bool) {
	reg := mergequeue.Queues()
	name := p.QueueIn(func(n string) bool {
		_, ok := reg.Lookup(n)
		return ok
	})
	if name == "" {
		return nil, false
	}
	return reg.Lookup(name)
}

const (
	// mergeQueuedSuffix marks, in mergeTried, since when Mergepace's add
	// of an allowed head to the merge queue was taken: it isn't added again
	// while it waits there (queuedHold), until the queue takes it out
	// (noteDequeued) or mergeQueuedFor passes.
	mergeQueuedSuffix = " queued"
	// mergeQueuedFor is how long a head stays marked as in the queue
	// without word from the queue: longer than a queue takes, so a lost
	// delivery only means one more add after it.
	mergeQueuedFor = 6 * time.Hour
)

// MergeQueuedStore keeps the head Mergepace added to each pull request's
// merge queue (store.DB's SaveMergeQueued, MergeQueued and DropMergeQueued,
// #4839), so a restart or another server copy doesn't add it again and a
// merge the queue makes later counts as Mergepace's in the audit. The
// MergeHolds store keeps them too when it has these methods, as the
// database's does (cmd/mergepace); without them the mark is kept in this
// copy's memory only (mergeQueuedSuffix).
type MergeQueuedStore interface {
	SaveMergeQueued(ctx context.Context, repo string, pr int, head string, at time.Time) error
	MergeQueued(ctx context.Context, repo string, pr int) (head string, at time.Time, ok bool, err error)
	DropMergeQueued(ctx context.Context, repo string, prs []int) error
}

// How long reading or saving a queued head may take (#4839).
const (
	mergeQueuedReadFor = 2 * time.Second
	mergeQueuedSaveFor = 5 * time.Second
)

// mergeQueued is where queued heads are saved, nil when nowhere.
func (s *Server) mergeQueued() MergeQueuedStore {
	mq, _ := s.MergeHolds.(MergeQueuedStore)
	return mq
}

// savedQueued is when Mergepace added head of pull request pr to the merge
// queue, as saved (#4839): ok is false when no add of that head is saved,
// nothing is saved, or the saved add can't be read (logged: the caller
// then knows only this copy's memory mark, as before adds were saved).
func (s *Server) savedQueued(ctx context.Context, repo string, pr int, head string) (at time.Time, ok bool) {
	mq := s.mergeQueued()
	if mq == nil || head == "" {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, mergeQueuedReadFor)
	defer cancel()
	saved, at, ok, err := mq.MergeQueued(ctx, repo, pr)
	if err != nil {
		s.Log.Warn("couldn't read whether Mergepace added this pull request to the merge queue; only this copy's memory counts", "repo", repo, "pr", pr, "err", err)
		return time.Time{}, false
	}
	if !ok || saved != head {
		return time.Time{}, false
	}
	return at, true
}

// saveQueued saves that Mergepace added head of pull request pr to the
// merge queue at at. A save that fails is logged: a restart may then add
// it again, which the queue refuses, as before adds were saved.
func (s *Server) saveQueued(ctx context.Context, repo string, pr int, head string, at time.Time) {
	mq := s.mergeQueued()
	if mq == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeQueuedSaveFor)
	defer cancel()
	if err := mq.SaveMergeQueued(ctx, repo, pr, head, at); err != nil {
		s.Log.Warn("couldn't save that Mergepace added this pull request to the merge queue; a restart may add it again", "repo", repo, "pr", pr, "err", err)
	}
}

// dropQueued forgets pull request pr's saved queued head: the queue took
// it out. A drop that fails is logged; the saved head stays until the pull
// request merges, closes or moves on (cmd/mergepace drops it then).
func (s *Server) dropQueued(repo string, pr int) {
	mq := s.mergeQueued()
	if mq == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mergeQueuedSaveFor)
	defer cancel()
	if err := mq.DropMergeQueued(ctx, repo, []int{pr}); err != nil {
		s.Log.Warn("couldn't forget that Mergepace added this pull request to the merge queue", "repo", repo, "pr", pr, "err", err)
	}
}

// queuedWhy is the held line of a head in the merge queue since at.
func queuedWhy(at, now time.Time) string {
	return fmt.Sprintf("It's in the merge queue since %s; the queue merges it once its tests pass.", sinceText(at, now))
}

// queuedHold says whether ans's head (key) waits in the merge queue,
// where Mergepace added it: it isn't added, or merged, again meanwhile.
func (s *Server) queuedHold(ans mergeAnswer, key string, now time.Time) bool {
	s.mu.Lock()
	at, ok := s.mergeTried[key+mergeQueuedSuffix]
	s.mu.Unlock()
	if !ok || now.Sub(at) >= mergeQueuedFor {
		return false
	}
	s.setMergeHeld(ans, queuedWhy(at, now))
	return true
}

// heldQueueUnreachedWhy is the hold's words when the queue's host didn't
// answer in time.
const heldQueueUnreachedWhy = "Mergepace couldn't reach the code host to add it to the merge queue."

// enqueueAllowed adds ans's pull request to mq at exactly ans.Head, where
// mergeAllowed would merge it: every hold before it applied, the hour's
// place is reserved and the commit is marked tried (key, at now). The
// adapter adds nothing when the pull request moved on since the decision.
// Any refusal counts as a refused merge: recorded (merge_failed, so Stuck
// now shows the answer), the place given back, and the commit tried again
// with the next check after mergeRetryAfter. Only no answer in time is a
// hiccup, tried again soon.
//
// A head saved as added already (by this copy before a restart, or by
// another copy: savedQueued, #4839) isn't added again: it is marked as in
// the queue since then, as if this copy had added it.
func (s *Server) enqueueAllowed(ctx context.Context, ans mergeAnswer, mq mergequeue.Queue, key string, now time.Time) {
	if at, ok := s.savedQueued(ctx, ans.Repo, ans.PR, ans.Head); ok && now.Sub(at) < mergeQueuedFor {
		s.mu.Lock()
		s.mergeTried[key+mergeQueuedSuffix] = at
		s.mu.Unlock()
		s.mergeUnheld(ans)
		s.setMergeHeld(ans, queuedWhy(at, now))
		return
	}
	err := mq.Enqueue(integration.WithPriority(integration.WithCaller(ctx, "merge check"), integration.Urgent), ans.Repo, ans.PR, ans.Head)
	if err == nil {
		// The place in this hour's merges stays taken: the queue merges it.
		s.mu.Lock()
		s.mergeTried[key+mergeQueuedSuffix] = now
		s.mu.Unlock()
		s.saveQueued(ctx, ans.Repo, ans.PR, ans.Head, now)
		s.mergeUnheld(ans)
		s.setMergeHeld(ans, queuedWhy(now, now))
		s.Log.Info("added to the merge queue by Mergepace: the merge rules allow it", "repo", ans.Repo, "pr", ans.PR, "head", ans.Head, "queue", mq.Name())
		return
	}
	s.unreserveMerge(ans.Repo, ans.PR)
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		s.mu.Lock()
		delete(s.mergeTried, key)
		s.mu.Unlock()
		s.Log.Warn("Mergepace merges: couldn't reach the merge queue; trying again with the next check", "repo", ans.Repo, "pr", ans.PR, "err", err)
		s.holdMergeSoon(ans, heldQueueUnreachedWhy)
		return
	}
	text := answerLine(err.Error())
	s.queueFailed(ans.Repo, ans.PR, ans.Head, text)
	s.Log.Info("Mergepace merges: the merge queue didn't take it", "repo", ans.Repo, "pr", ans.PR, "queue", mq.Name(), "err", text)
	s.holdMerge(ans, fmt.Sprintf("The merge queue didn't take this commit when Mergepace added it: %s Mergepace tries again with the next check after %s.", endSentence(text), sinceText(now.Add(mergeRetryAfter), now)), time.Time{})
}

// queueFailed records that the merge queue refused, or took out, head of
// pull request pr (events.MergeFailed, as a refused merge): "-" stands
// for the status code a queue doesn't give.
func (s *Server) queueFailed(repo string, pr int, head, answer string) {
	if s.Events == nil {
		return
	}
	s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.MergeFailed, PR: pr,
		Detail: head12(head) + " - " + answer})
}

// endSentence is text ending with a full stop.
func endSentence(text string) string {
	if strings.HasSuffix(text, ".") {
		return text
	}
	return text + "."
}

// noteDequeued treats a pull request the merge queue took out as a refused
// merge, when Mergepace added that head to the queue (queuedHold's mark,
// or the saved add after a restart or from another copy, #4839):
// recorded with the reason (merge_failed, so Stuck now shows it), its
// place in this hour's merges given back, and added again only with a
// check after mergeRetryAfter from now, not at once (the check this
// delivery queues finds it tried). A pull request a person queued, or one
// that merged or closed, is left alone. mq says the reason in plain words
// (an unknown one is said generically: the payload's text is never shown).
func (s *Server) noteDequeued(mq mergequeue.Queue, repo string, pr *webhookPR, reason string) {
	if pr == nil || pr.Number <= 0 || pr.Head.SHA == "" || pr.Merged || pr.State == "closed" || !validRepo(repo) {
		return
	}
	words, merged := mq.DequeueReason(reason)
	if merged {
		return // the saved add stays for the merge's audit entry
	}
	key := checkKey(repo, pr.Number) + "@" + pr.Head.SHA
	now := s.Now()
	s.mu.Lock()
	_, tried := s.mergeTried[key+mergeQueuedSuffix]
	if tried {
		delete(s.mergeTried, key+mergeQueuedSuffix)
		s.mergeTried[key] = now
	}
	s.mu.Unlock()
	if !tried {
		// Only the saved add knows it (a restart, or another copy added
		// it); a second delivery this copy already handled finds its try
		// marked since the add, and records nothing again.
		if at, ok := s.savedQueued(context.Background(), repo, pr.Number, pr.Head.SHA); ok {
			s.mu.Lock()
			if last, again := s.mergeTried[key]; !again || last.Before(at) {
				if s.mergeTried == nil || len(s.mergeTried) >= mergeTriedMax {
					s.mergeTried = keepOffPauses(s.mergeTried, now)
				}
				s.mergeTried[key] = now
				tried = true
			}
			s.mu.Unlock()
		}
	}
	// Out of the queue, whoever added it: no saved add of any head stays.
	s.dropQueued(repo, pr.Number)
	if !tried {
		return
	}
	s.unreserveMerge(repo, pr.Number)
	if words == "" {
		words = "the queue gave no reason Mergepace knows"
	}
	text := "The merge queue took it out: " + words + "."
	s.queueFailed(repo, pr.Number, pr.Head.SHA, text)
	s.Log.Info("Mergepace merges: the merge queue took a pull request out", "repo", repo, "pr", pr.Number, "head", pr.Head.SHA)
	s.holdMerge(mergeAnswer{Repo: repo, PR: pr.Number, Head: pr.Head.SHA}, fmt.Sprintf("%s Mergepace adds it again with the next check after %s.", text, sinceText(now.Add(mergeRetryAfter), now)), time.Time{})
}

// webhookMergeGroup is the commit a merge queue tests, in its delivery,
// and its branch, which names the pull request and its head
// (Queue.QueuedPull).
type webhookMergeGroup struct {
	HeadSHA string `json:"head_sha"`
	HeadRef string `json:"head_ref"`
}

// queuedPull is the pull request and head commit branch names, when
// it's a branch one of the server's merge queues tests on.
func queuedPull(branch string) (pr int, head string, ok bool) {
	for _, mq := range mergequeue.Queues().All() {
		if pr, head, ok := mq.QueuedPull(branch); ok {
			return pr, head, true
		}
	}
	return 0, "", false
}

// Titles of the merge rules check on a merge queue's commit.
const (
	groupPassTitle    = "The merge rules allow it"
	groupWaitTitle    = "The merge rules don't allow it at this commit"
	groupStopTitle    = "Mergepace doesn't merge here now"
	groupUnknownTitle = "Mergepace couldn't tell which pull request this is"
)

// mergeGroupCheck posts the merge rules check on the commit merge queue
// mq tests (its delivery asks for checks, mergequeue.ChecksRequested), so
// a queue that requires the check doesn't wait for it forever. It reads nothing from
// the code host for the verdict (mergeGroupVerdict) and posts once; a
// post that fails is only logged: the queue then times the entry out and
// takes it out, which noteDequeued records.
func (s *Server) mergeGroupCheck(ctx context.Context, mq mergequeue.Queue, repo string, g *webhookMergeGroup) {
	if !s.checksOn() || s.GitHub == nil || g == nil || !mergequeue.FullSHA(g.HeadSHA) || !validRepo(repo) || s.offFor(repo) > 0 {
		return
	}
	conclusion, title, summary := s.mergeGroupVerdict(ctx, mq, repo, g.HeadRef)
	run := github.CheckRun{Name: CheckName, HeadSHA: g.HeadSHA, Status: "completed", Conclusion: conclusion}
	run.Output.Title, run.Output.Summary = title, summary
	err := s.postMergeCheck(ctx, repo, run, true)
	if err != nil {
		if checkRefused(err) {
			q := s.queue()
			q.mu.Lock()
			q.off[strings.ToLower(repo)] = s.Now()
			q.mu.Unlock()
		}
		s.Log.Warn("merge check: couldn't post the check on the merge queue's commit; the queue takes the entry out when it times out", "repo", repo, "head", g.HeadSHA, "err", err)
		return
	}
	s.Log.Info("merge check: posted on the merge queue's commit", "repo", repo, "head", g.HeadSHA, "conclusion", conclusion)
}

// mergeGroupVerdict is the merge rules check's verdict on a merge queue
// commit whose branch is ref (read by mq). It passes only when the check Mergepace
// last posted on the pull request the branch names (as saved, so a
// restart or another copy knows it) passed on exactly the head the branch
// names: the queue tests that commit with the ones ahead of it, which
// passed their own entries. Anything else fails (fail closed): a head the
// check didn't pass, a branch that names no pull request, and the agents'
// own pull requests while Mergepace's merges are stopped
// (ownMergesStoppedWhy), so turning merging off stops the queue too.
func (s *Server) mergeGroupVerdict(ctx context.Context, mq mergequeue.Queue, repo, ref string) (conclusion, title, summary string) {
	pr, head, ok := mq.QueuedPull(ref)
	if !ok {
		return "failure", groupUnknownTitle, "This merge queue entry's branch doesn't name a pull request and its commit, so Mergepace doesn't pass it. Take it out of the queue and add the pull request again."
	}
	ref12 := fmt.Sprintf("#%d's commit %s", pr, head12(head))
	if !s.postedPass(ctx, repo, pr, head) {
		return "failure", groupWaitTitle, fmt.Sprintf("Mergepace's check hasn't passed on %s, the commit this entry merges, so the queue shouldn't merge it. The check on the pull request says what it needs; once it passes, add the pull request to the queue again.", ref12)
	}
	if why := s.ownMergesStoppedWhy(ctx, repo); why != "" && s.agentsQueued(ctx, repo, pr, head) {
		return "failure", groupStopTitle, fmt.Sprintf("%s So #%d, the agents' work, doesn't merge through the merge queue either. Once Mergepace merges here again, it adds the pull request to the queue again.", why, pr)
	}
	return "success", groupPassTitle, fmt.Sprintf("Mergepace's check passed on %s, so the merge queue may merge it.", ref12)
}

// postedPass says whether the merge rules check Mergepace last posted on
// pull request pr of repo passed on exactly head (read back from the
// database after a restart). Anything else, nothing posted included,
// doesn't count.
func (s *Server) postedPass(ctx context.Context, repo string, pr int, head string) bool {
	key := checkKey(repo, pr)
	s.loadPostedCheck(ctx, key, repo, pr)
	q := s.queue()
	q.mu.Lock()
	l, found := q.last[key]
	q.mu.Unlock()
	return found && head != "" && l.head == head && l.status == "success"
}

// ownMergesStoppedWhy says, in plain words, why Mergepace's own merges are
// stopped in repo, or "" when they aren't: merging turned off on the
// Settings page (or settings that can't be read), or everything paused
// (or a pause that can't be read). No call to the code host.
func (s *Server) ownMergesStoppedWhy(ctx context.Context, repo string) string {
	if !s.mergingOn(ctx, repo) {
		return "Mergepace's merging is off for this repository on its Merging page, or Mergepace couldn't read that setting."
	}
	p, _, err := s.pauseChecked(repo)
	if err != nil {
		return "Mergepace couldn't read whether this repository is paused."
	}
	if p != nil {
		return "Everything is paused for this repository in Mergepace."
	}
	return ""
}

// agentsQueued says whether pull request pr at head is the agents' work,
// which Mergepace merges itself (agentsWork), from its kept decision on
// head, else a fresh one. Anything that can't be read is "yes" (fail
// closed: the caller then stops it).
func (s *Server) agentsQueued(ctx context.Context, repo string, pr int, head string) bool {
	ans, _, ok := s.keptDecision(repo, pr)
	if !ok || ans.Head != head {
		var err error
		if ans, err = s.decideMerge(ctx, repo, pr); err != nil {
			return true
		}
	}
	work, err := s.agentsWork(ctx, ans)
	return err != nil || work
}

// onQueueBranch says whether the run, or its check suite, is on a branch
// one of the server's merge queues tests on, or a merge train's (workflow
// runs and check suites name their branch; check runs name it on their
// suite).
func (c *checkEvent) onQueueBranch() bool {
	if onQueueOrTrain(c.HeadBranch) {
		return true
	}
	return c.CheckSuite != nil && onQueueOrTrain(c.CheckSuite.HeadBranch)
}

// onQueueOrTrain says whether branch is one a merge queue tests on, or a
// merge train's (mergetrain.go): no pull request has its commits as its
// head.
func onQueueOrTrain(branch string) bool {
	if _, _, ok := queuedPull(branch); ok {
		return true
	}
	return strings.HasPrefix(branch, mergequeue.TrainPrefix)
}

// noteMergeQueue acts on a merge queue's deliveries, as the server's
// queue whose delivery it is reads them (Queue.Delivery): a pull request
// taken out (noteDequeued) and a commit the queue asks checks for
// (mergeGroupCheck). Mergepace's own merge train reads them first
// (noteTrainEvent).
func (s *Server) noteMergeQueue(ctx context.Context, event string, p *webhookPayload) {
	s.noteTrainEvent(ctx, event, p)
	repo := repoName(p.Repository)
	for _, mq := range mergequeue.Queues().All() {
		switch mq.Delivery(event, p.Action) {
		case mergequeue.Dequeued:
			s.noteDequeued(mq, repo, p.PullRequest, p.Reason)
			return
		case mergequeue.ChecksRequested:
			s.mergeGroupCheck(ctx, mq, repo, p.MergeGroup)
			return
		}
	}
}
