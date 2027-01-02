package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// undecidedError is an undecidable error with the head it is about, so the
// merge check can say why on that commit, and whether the pull request is a
// draft (read with the head), so Watch only skips it with no other read.
type undecidedError struct {
	head  string
	draft bool
	err   error
}

func (e *undecidedError) Error() string { return e.err.Error() }

func (e *undecidedError) Unwrap() error { return e.err }

// elsewhereWords says for a repository on another host what is said of the main
// one.
var elsewhereWords = strings.NewReplacer(
	"from GitHub", "from its code host",
	"reach GitHub", "reach its code host",
	"check with GitHub", "check with its code host",
	"give the app Contents and Pull requests: Read and write", "connect its group again, as someone who may merge there",
	"GitHub refused", "Its code host refused",
	"GitHub didn't merge", "Its code host didn't merge",
)

// hostWords is msg, which may name the main host, for repo.
func hostWords(repo, msg string) string {
	if !strings.Contains(repo, ":") { // hostconnect.RepoName: one on another host has its name in front
		return msg
	}
	return elsewhereWords.Replace(msg)
}

// hostInfo is what a repository's own host calls itself and its things; nil on
// the main host, whose words the pages are written in.
func hostInfo(rt *route.Router, repo string) *codehost.Info {
	src := sourceElsewhere(rt, repo)
	if src == nil {
		return nil
	}
	if r, ok := src.(interface{ Info() (codehost.Info, bool) }); ok {
		if info, ok := r.Info(); ok {
			return &info
		}
	}
	return &codehost.Info{Title: "its code host", Nouns: codehost.Nouns{Change: "change", ChangePrefix: "#"}}
}

// inWordsOf is text about a change, written for the main host, in host's words.
// Use it on Mergepace's own sentences only, never on a title or a comment.
func inWordsOf(host *codehost.Info, text string) string {
	if host == nil {
		return text
	}
	return strings.NewReplacer("GitHub", host.Title, "pull request", host.Nouns.Change, "Pull request", upperFirst(host.Nouns.Change)).Replace(text)
}

// changeRefOf writes a change's number as its code host does ("#12").
func changeRefOf(host *codehost.Info, number int) string {
	if host == nil {
		return "#" + strconv.Itoa(number)
	}
	return host.Nouns.ChangeRef(number)
}

// mergeFail says in words why a pull request couldn't be judged.
func mergeFail(err error) string {
	if msg, _, ok := limitText(err, time.Now()); ok {
		return msg
	}
	var ge *github.Error
	switch {
	case errors.Is(err, errClosed):
		return "That pull request is already merged or closed."
	case errors.Is(err, errSavedBranch):
		return "That pull request was opened from a saved branch, which holds a run's unfinished edits: it gets no review and never merges. Open one from the task's own branch, and close it."
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
		return "No pull request with that number in this repository."
	case errors.Is(err, settings.ErrRepoIDUnknown) || errors.Is(err, settings.ErrNoRepoID):
		// The rules in force can't be told: nothing may merge (policyChecked).
		return "Not decided: " + err.Error()
	case errors.Is(err, errNoDatabase):
		// review.other_person on a server without a database: waiting
		// can't help (#1991, #2124).
		return "Not decided: " + errNoDatabase.Error()
	case errors.Is(err, errNoHistory):
		// review.other_person needs who built it (prBuildersOf): nothing
		// is decided without it.
		return "Not decided: Mergepace can't read who built this pull request just now (the server's database isn't available), and Only another person needs that. Try again in a minute."
	case errors.Is(err, errTooManyClaims):
		// Too many claims in its window to read them all (#1634).
		return "Not decided: " + errTooManyClaims.Error()
	case errors.Is(err, github.ErrTooManyReviews):
		// The newest reviews can't be read (#1675): none count.
		return "Not decided: this pull request has more than 1,000 reviews, so Mergepace can't read the newest ones. Open a new pull request, or have someone who can bypass the branch's rules merge it by hand."
	}
	return "Couldn't read the pull request from GitHub just now. Try again in a minute."
}

// mergeFailIn is mergeFail for an answer to one caller about a pull request
// number in repo: the two refusals that a number in the wrong repository
// gets name the repository, so the caller sees where it looked (#614).
func mergeFailIn(repo string, err error) string {
	var ge *github.Error
	switch {
	case errors.Is(err, errClosed):
		return "That pull request in " + repo + " is already merged or closed."
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
		return "No pull request with that number in " + repo + "."
	}
	return hostWords(repo, mergeFail(err))
}

// ---- API -----------------------------------------------------------------

func (s *Server) apiCanMerge(w http.ResponseWriter, r *http.Request) {
	req, ok := readReq(w, r)
	if !ok {
		return
	}
	if !validRepo(req.Repo) || req.PR <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, `Send "repo" (owner/name) and "pr" (the pull request number).`)
		return
	}
	// agent is optional here: it names who asked, for the stats.
	if req.Agent != "" && (len(req.Agent) > maxAgentName || notPlain(req.Agent)) {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(`"agent" must be a name of 1 to %d characters, for example builder-1, or left out.`, maxAgentName))
		return
	}
	if !inScope(w, r, req.Repo) {
		return
	}
	// The merge check sweep's pace (#3628): any call for the repository,
	// with or without an agent name, refused or not.
	s.noteRepoActive(req.Repo)
	if !apiAgentOwner(w, r, req.Agent) {
		return
	}
	if req.Agent != "" {
		s.seen(r.Context(), req.Repo, req.Agent) // news, once the checks passed
	}
	ans, err := s.decideMerge(r.Context(), req.Repo, req.PR)
	if err != nil && writeLimit(w, err) {
		return // not yet: nothing is allowed while the limit is used up
	}
	if out, ok := s.closedStopFor(req.Repo, req.PR, err, req.Agent, func(e lease.End) bool { return ownsEnd(r, e) }); ok {
		writeJSON(w, http.StatusConflict, out) // asking again gets the same answer
		return
	}
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, errClosed) || undecidable(err) {
			code = http.StatusConflict // asking again gets the same answer
		}
		var ge *github.Error
		if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
			code = http.StatusNotFound
		}
		if errors.Is(err, settings.ErrRepoIDUnknown) || errors.Is(err, settings.ErrNoRepoID) {
			code = http.StatusServiceUnavailable
			w.Header().Set("Retry-After", "60")
		}
		if code == http.StatusBadGateway {
			s.Log.Warn("can merge", "repo", req.Repo, "pr", req.PR, "err", err)
		}
		writeErr(w, code, mergeFailIn(req.Repo, err))
		return
	}
	// The phase is the rules' decision (decideMerge's), recorded before the
	// pause and the holds below reword the answer: the merge check records
	// the same phase for the same head, so one decision is one event
	// whoever asked.
	s.notePhase(ans.Repo, ans.PR, ans.Head, ans.phase)
	// The principles on the head (#3470), as the merge rules check
	// applies them: a failing or unanswered Block-merge one holds it.
	prin := s.canMergePrinciples(r.Context(), &ans)
	paused := s.pauseMerge(&ans)
	held := s.holdChangesPaused(&ans, paused)
	s.noteCanMerge(ans, req.Agent, "")
	// A reviewer start is handed the head it asks about (#664). Through
	// the API only a name with a reviewer start's ID counts: a name alone
	// can't tell a reviewer from a builder. Nor is a run that couldn't
	// approve the head (apiHandOut). Nothing is handed out while paused,
	// in Watch only, or while the brake or changes asked hold the head
	// (handOutIf), nor to a name not accepted yet while "Only known
	// agents" is on (reviewerNotKnown).
	held = held || s.reviewerNotKnown(r.Context(), req.Repo, req.Agent)
	// The asking run's claim on this pull request's task ended a moment
	// ago (#2752): it stops, and isn't handed the head.
	stop, stopped := s.stopFor(&ans, req.Agent, func(e lease.End) bool { return ownsEnd(r, e) })
	writeJSON(w, http.StatusOK, canMergeRules{canMergeReply{mergeAnswer: ans, Review: s.apiHandOut(r, req.Agent, ans, paused || held || stopped)}, prin, s.rulesFor(r.Context(), req.Repo).unlessSent(req.RulesVersion), stop})
}

// canMergeRules is a can_merge answer with the rules for agents in force
// for its repository (rulesFor), so a reviewer agent of any vendor checks
// the pull request against them, and whether the asking run stops.
type canMergeRules struct {
	canMergeReply
	principlesPart
	rulesPart
	stopPart
}

// stopPart tells the run asking can_merge to stop (#2752): the reason's
// code (a lease.End reason) and its sentence. Empty otherwise.
type stopPart struct {
	Stop       string `json:"stop,omitempty"`
	StopReason string `json:"stop_reason,omitempty"`
}

// closedStop is can_merge's answer for a pull request already merged or
// closed (errClosed), as before an error (409), whose words now end with
// the stop sentence, and with stop and stop_reason beside it, so the run
// asking ends instead of working on (#2752). False for any other err.
func closedStop(repo string, pr int, err error) (map[string]any, bool) {
	var ce *closedError
	if !errors.As(err, &ce) {
		return nil, false
	}
	reason, words := lease.EndPRClosed, "closed without merging, so the work on it is no longer needed."
	if ce.merged {
		reason, words = lease.EndPRMerged, "merged, so the work on it is done."
	}
	sentence := "Pull request #" + strconv.Itoa(pr) + " was " + words + " " + stopNext
	return map[string]any{"error": mergeFailIn(repo, err) + " " + sentence, "repo": repo, "pr": pr,
		"stop": reason, "stop_reason": sentence}, true
}

// closedStopFor is closedStop for agent, the run asking can_merge as a
// caller that owns the claim records owns says: only an agent whose claim
// was on one of the pull request's tasks, or that was handed it to review,
// is told to stop (#3658). Any other caller, a reviewer going through the
// open pull requests that reaches one merged in the meantime, gets the
// plain 409 without stop, and goes on to the next one.
func (s *Server) closedStopFor(repo string, pr int, err error, agent string, owns func(e lease.End) bool) (map[string]any, bool) {
	out, ok := closedStop(repo, pr, err)
	if !ok {
		return nil, false
	}
	var ce *closedError
	errors.As(err, &ce)
	if s.hadHand(repo, pr, ce.tasks, agent, owns) {
		return out, true
	}
	return map[string]any{"error": mergeFailIn(repo, err), "repo": repo, "pr": pr}, true
}

// hadHand reports whether agent had a claim on one of tasks (held now, or
// ended with the pull request), or was handed pull request pr to review.
// Anything it can't read counts as no (the plain answer): a run that
// shouldn't have stopped goes on to its next task, at the cost of one more
// call.
func (s *Server) hadHand(repo string, pr int, tasks []string, agent string, owns func(e lease.End) bool) bool {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return false
	}
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind == dispatch.EventReviewHandedOut && e.PR == pr && lease.SameAgent(e.Agent, agent) {
			return true
		}
	}
	if s.Router == nil || s.Router.Leases == nil || len(tasks) == 0 {
		return false
	}
	now := s.Now()
	if ends, err := s.Router.Leases.ReadEnds(repo, now); err == nil {
		for _, e := range ends {
			if lease.SameAgent(e.Agent, agent) && slices.Contains(tasks, e.Task) && owns(e) {
				return true
			}
		}
	}
	if active, err := s.Router.Leases.ReadActive(repo, now); err == nil {
		for _, l := range active {
			if lease.SameAgent(l.Agent, agent) && slices.Contains(tasks, l.Task) && owns(lease.End{Repo: l.Repo, Agent: l.Agent, Holder: l.Holder}) {
				return true
			}
		}
	}
	return false
}

// stopFor reads whether agent, the run asking can_merge as a caller that
// owns the end records owns says, should stop working on ans (endedFor):
// then the answer says so and is never allowed (stricter only), and true.
func (s *Server) stopFor(ans *mergeAnswer, agent string, owns func(e lease.End) bool) (stopPart, bool) {
	e, ok := s.endedFor(*ans, agent, owns)
	if !ok {
		return stopPart{}, false
	}
	ans.Allowed, ans.MergeWith, ans.WaitsForCI = false, "", false
	return stopPart{Stop: e.Reason, StopReason: stopSentence(e.Reason, e.Task)}, true
}

// changesHeld reports whether a review that counts asks for changes on
// ans's head, as the dispatcher holds a head from reviewers (#845): the
// merge check's reading (changesStand), or the dispatcher's own reading of
// that head, when the newest verdict on it is from an account with write
// access and asks for changes. The dispatcher's reading is kept up to
// dispatchSeenFor, so, as in changesAskedOn, the merge check's reading wins
// when it is newer (made after the dispatcher's) and could tell that
// nothing asks for changes any more (changesKnown): the request was
// withdrawn on the same head. A reading that couldn't tell keeps the hold.
func (s *Server) changesHeld(ans mergeAnswer) bool {
	if s.changesStand(ans) {
		return true
	}
	q := s.queue()
	q.mu.Lock()
	r, ok := q.dispatch.seen.get(checkKey(ans.Repo, ans.PR))
	q.mu.Unlock()
	if !ok || r.head != ans.Head || r.change == nil || !r.change.Writer {
		return false
	}
	withdrawn := ans.changesKnown && !ans.changesAsked && r.read.Before(ans.Checked)
	return !withdrawn
}

// changesHeldBy is who asked for the changes that hold ans's head (changesHeld):
// the merge decision's reading's asker when that reading holds it (stand:
// changesStand), or else the dispatcher's reading of the head (r, when seen),
// its request's author. "" when it can't be told: a request no lookup could
// check (unchecked) names nobody, as who wrote it isn't known to write.
func changesHeldBy(ans mergeAnswer, stand bool, r reviewSeen, seen bool) string {
	switch {
	case stand:
		return ans.changesAskedBy
	case !seen || r.change == nil || r.unchecked:
		return ""
	}
	login, _, _ := strings.Cut(r.change.ReviewID, "@") // reviewID: login@time
	return login
}

// changesAskedWords are what can_merge says while changes are asked on
// head (why) and what lifts the hold (fix): a new commit, or an approval
// from by, who asked (#37: a request stands until its own author withdraws
// it, so naming them gives the next step). by "" (not known) names nobody.
func changesAskedWords(head, by string) (why, fix string) {
	if by == "" {
		return "Changes were asked on " + head12(head) + ": the builder pushes a fix first.",
			"A new commit that fixes what was asked."
	}
	return by + " asked for changes on " + head12(head) + ": the builder pushes a fix first.",
		"A new commit that fixes what was asked, or \"Review on " + head + ": Approve\" from " + by + "."
}

// holdChanges makes a can_merge answer say so while changes are asked on
// its head (changesHeld), and never allow merging then, whatever the rule
// says (#881): the rules themselves don't read it (Facts.ChangesAsked), so
// the merge check is unchanged. A "not yet" keeps the rule's words after
// this (and what it needs after the fix), so what the rule still needs once
// the fix is pushed stays visible. While paused (pauseMerge ran first and
// held the answer) the pause comes first and
// the fix after it ("Then:"). It reports whether it held the answer:
// then no reviewer is handed that head, as the dispatcher starts none for it
// (#845).
//
// It applies the merge brake first (brakeHold, #1014): main red, the stop
// after a bad merge and the merges-per-hour cap make the answer "not now"
// too; a head the brake holds though the rules allow it is approved, so it
// counts as held (no reviewer is handed it).
//
// The pause is read as pauseMerge reads it (pauseChecked): paused, or a
// pause that can't be read, so the holds and the hand-outs agree with the
// words pauseMerge puts in the answer.
func (s *Server) holdChanges(ans *mergeAnswer) bool {
	p, _, err := s.pauseChecked(ans.Repo)
	return s.holdChangesPaused(ans, err != nil || p != nil)
}

// holdChangesPaused is holdChanges with paused already read (pauseMerge's
// answer), so can_merge reads the pause once for the holds
// and the hand-out.
func (s *Server) holdChangesPaused(ans *mergeAnswer, paused bool) bool {
	if ans.levelsUnread {
		// Not decided (levelsNotYet): its words already say why, and the
		// brake can't be read on those settings either.
		return true
	}
	braked := s.brakeHold(ans, paused)
	if ans.sharedHeld {
		// The rules allow it, but other copies' events couldn't be read
		// (decideMerge, #919): not now. The head is approved, so it
		// counts as held: no reviewer is handed it either.
		if ans.Allowed {
			holdAnswer(ans, sharedUnknownWhy, "Nothing to do: ask again in a minute.", paused)
		}
		braked = true
	}
	// A task it closes waits for an answer (#3436): not now either.
	if s.questionHold(ans, paused) {
		braked = true
	}
	if ans.Head == "" || !s.changesHeld(*ans) {
		return braked
	}
	r, seen := s.reviewSeenOn(*ans)
	stand := s.changesStand(*ans)
	by := changesHeldBy(*ans, stand, r, seen)
	why, fix := changesAskedWords(ans.Head, by)
	if stand && ans.changesAskedNote != "" {
		// Asked on an earlier head, held over a merge of the base (#1996).
		why = changesAskedEarlierWords(by, ans.changesAskedNote)
	}
	switch {
	case paused:
		// While paused, agents are told to wait at their next call, so no
		// fix can come before the resume: the pause's words and its next
		// action (pauseMerge) come first, then the fix.
		ans.Why = strings.TrimSpace(ans.Why + " " + why)
		if strings.TrimSpace(ans.Needs) == "" {
			ans.Needs = fix
		} else {
			ans.Needs += " Then: " + fix
		}
	case ans.Allowed || strings.TrimSpace(ans.Why) == "":
		ans.Why, ans.Needs = why, fix
	case strings.TrimSpace(ans.Needs) == "":
		ans.Why, ans.Needs = why+" "+ans.Why, fix
	default:
		ans.Why, ans.Needs = why+" "+ans.Why, fix+" Then: "+ans.Needs
	}
	ans.Allowed, ans.MergeWith, ans.WaitsForCI = false, "", false
	return true
}

// questionWait reads whether a task ans's pull request closes (ans.closes,
// not those it is "Part of") waits for an answer to a question: the first
// such task and the question label it carries, read through the task
// sources as claim_task reads them (route.Router.TaskAsked, #2152). unread
// says it couldn't be read for task: the caller holds (fail closed).
// Without a router there are no task sources to read, and nothing waits,
// as for main (mainHold).
func (s *Server) questionWait(ctx context.Context, ans mergeAnswer) (task, label string, unread bool) {
	if s.Router == nil {
		return "", "", false
	}
	for _, t := range ans.closes {
		asked, unread, label := s.Router.TaskAsked(ctx, ans.Repo, t)
		if unread {
			return t, "", true
		}
		if asked {
			return t, label, false
		}
	}
	return "", "", false
}

// questionWhy is what can_merge and Mergepace's merge say while task waits
// for an answer to a question (its question label is label).
func questionWhy(task, label string) string {
	return fmt.Sprintf("Waits for the question on %s: answer it and remove the %s label, or merge it yourself.", task, label)
}

// questionUnreadWhy is what can_merge says while whether task waits for
// an answer can't be read.
func questionUnreadWhy(task string) string {
	return "Mergepace can't read right now whether " + task + " waits for an answer to a question, so it isn't merged yet."
}

// questionHold makes an allowed can_merge answer "not yet" while a task
// its pull request closes waits for an answer to a question, or while that
// can't be read (questionWait, fail closed), as Mergepace's own merge
// waits then (questionHeld, #3436): an agent following can_merge would
// otherwise merge what the question is about. Only an allowed answer is
// read: one the rules refuse is not allowed anyway. It reports whether it
// held the answer: the head is approved, so, as for the brake, no reviewer
// is handed it. A task canceled in its task tool holds it the same way
// (canceledTask), and so does one another pull request did (doneByOther).
func (s *Server) questionHold(ans *mergeAnswer, paused bool) bool {
	if issue, by := doneByOther(s, *ans); by > 0 {
		// Whatever the rules or a pause say, this is the whole answer, and
		// no reviewer is handed work nobody needs.
		ans.wasAllowed = ans.wasAllowed || ans.Allowed
		ans.Why, ans.Needs = stuck.NotNeeded(issue, by), stuck.NotNeededFix(ans.PR, issue)
		ans.Allowed, ans.MergeWith, ans.WaitsForCI = false, "", false
		return true
	}
	if !ans.Allowed {
		return false
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
	task, label, unread := s.questionWait(ctx, *ans)
	cancel()
	switch {
	case unread:
		holdAnswerBy(ans, questionUnreadWhy(task), sharedUnknownNeeds, paused, s.mergesItselfFor(ans))
	case task != "":
		holdAnswerBy(ans, questionWhy(task, label), "An answer to the question on "+task+", and the "+label+" label removed.", paused, s.mergesItselfFor(ans))
	default:
		t, held := canceledTask(s, *ans)
		if !held {
			return false
		}
		why, needs := canceledWords(t)
		holdAnswerBy(ans, why, needs, paused, s.mergesItselfFor(ans))
	}
	ans.WaitsForCI = false
	return true
}

// doneByOther is the task of ans's pull request that another merged pull
// request did, and which one (route.Router.DoneElsewhere): 0, 0 when none
// did, or when the code host can't be read, as before.
func doneByOther(s *Server, ans mergeAnswer) (issue, by int) {
	if s.Router == nil || len(ans.closes) == 0 {
		return 0, 0
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
	defer cancel()
	done, err := s.Router.DoneElsewhere(ctx, ans.Repo)
	if err != nil {
		s.Log.Debug("merge check: couldn't read whether another pull request did this one's task", "repo", ans.Repo, "pr", ans.PR, "err", err)
		return 0, 0
	}
	d := done[ans.PR]
	return d.Issue, d.By
}

// canceledTask looks in their task tools, now, at the tasks ans's pull
// request finishes: the first whose work isn't wanted any more (canceled,
// deleted, closed there), else the first that can't be read, which holds the
// merge too (fail closed). The claims on a task that ended end with it, so
// its agent is told to stop. Nothing is read for a pull request whose tasks
// are all the code host's.
func canceledTask(s *Server, ans mergeAnswer) (route.ToolTask, bool) {
	if s.Router == nil {
		return route.ToolTask{}, false
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
	defer cancel()
	var unread route.ToolTask
	for _, ref := range ans.tasks {
		t := s.Router.EndToolTask(ctx, ans.Repo, ref)
		if t.Ended() {
			return t, true
		}
		if t.State == route.ToolUnread && unread.Ref == "" {
			unread = t
		}
	}
	return unread, unread.Ref != ""
}

// canceledWords are what can_merge and Mergepace's merge say while t holds
// a pull request (why), and what lifts the hold (needs).
func canceledWords(t route.ToolTask) (why, needs string) {
	switch {
	case t.State == route.ToolUnread:
		return t.Why() + " It isn't merged until " + t.Tool + " answers.", "Nothing to do if " + t.Tool + " answers again soon. If it doesn't, check its key in Work › Tasks come from, or merge it yourself."
	case t.State == route.ToolGone:
		return t.Why() + " So this pull request isn't merged.", "Close it, or merge it yourself if the work is still wanted."
	}
	return t.Why() + " So this pull request isn't merged.", "Close it. If the work is still wanted, open " + t.Ref + " again in " + t.Tool + ", or merge it yourself."
}

// askedMax caps Server.asked. When it is reached, the busiest
// organization gives up its oldest answer, never another organization's
// (listcache.LRU).
const askedMax = 20000

// askedOwner is the group of an asked key ("repo#pr|agent"): the
// repository's owner, or "" when the key has no repository.
func askedOwner(k string) string {
	repo, _, _ := strings.Cut(k, "#")
	if !strings.Contains(repo, "/") {
		return ""
	}
	return ownerOf(repo)
}

// requiresMax caps Server.requires, grouped by the repository's owner.
const requiresMax = 5000

// noteCanMerge records an agent asking whether it may merge. agent is the
// name it asked with ("" if none); login is who signed in (connector), kept
// apart in Detail after the answer: "yes <login>" or "not_yet <login>".
// Only a changed answer (per pull request and agent) is recorded, so an
// agent asking every minute doesn't flood the log. The connector always
// passes a login and the API never does, so the key is prefixed by where
// the question came from ("mcp:", "api:"): an API name and a connector
// login that read the same are two askers.
func (s *Server) noteCanMerge(ans mergeAnswer, agent, login string) {
	d := "not_yet"
	if ans.Allowed {
		d = "yes"
	}
	src := "api:"
	if login != "" {
		src = "mcp:"
	}
	k := strings.ToLower(ans.Repo) + "#" + strconv.Itoa(ans.PR) + "|" + src + agent
	s.mu.Lock()
	if s.asked == nil {
		s.asked = listcache.NewLRU[string, string](askedMax, askedMax, askedOwner)
	}
	prev, _ := s.asked.Get(k)
	same := prev == d
	s.asked.Put(k, d)
	s.mu.Unlock()
	if !same {
		detail := d
		if login != "" {
			detail += " " + login
		}
		s.Events.Add(events.Event{Repo: ans.Repo, Kind: events.CanMerge, PR: ans.PR, Agent: agent, Detail: detail})
	}
}
