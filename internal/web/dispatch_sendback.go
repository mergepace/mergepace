package web

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// startsUsedUp is repo's Agent starts a day when it is used up: the starts
// counted in the last day and the budget in force, the same numbers the
// Agents tab shows (budgetOf, as the dispatcher counts them). They are read
// from the database, so every server copy says the same, not only the one
// whose dispatcher ran the repository last (#3700). ok is false when some
// starts are left, or when they can't be read (no launchers' database, the
// repository's ID unknown).
func (s *Server) startsUsedUp(ctx context.Context, repo string) (used, limit int, ok bool) {
	used, limit, read := s.startsToday(ctx, repo)
	if !read || !startsAreUsedUp(used, limit) {
		return 0, 0, false
	}
	return used, limit, true
}

// startsAreUsedUp says whether used of a positive Agent starts a day limit
// leave none.
func startsAreUsedUp(used, limit int) bool {
	return limit > 0 && used >= limit
}

// startsToday is repo's agent starts counted in the last day and its Agent
// starts a day in force, read from the database (startsUsedUp). read is
// false when they can't be read (no launchers' database, a failed read).
func (s *Server) startsToday(ctx context.Context, repo string) (used, limit int, read bool) {
	if s.Launch.Store == nil {
		return 0, 0, false
	}
	launchers, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return 0, 0, false
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-dispatch.BudgetWindow))
	if err != nil {
		return 0, 0, false
	}
	b := s.budgetOf(ctx, repo, launchers, starts)
	return b.StartsToday, b.StartBudget, true
}

// startsUsedUpText says the day's agent starts are used up, with the fix:
// raise Agent starts a day on Team › How much agents may do, or, when it is already at its
// most, wait.
func startsUsedUpText(used, limit int) string {
	text := fmt.Sprintf("No more agent starts today: %d of %d used.", used, limit)
	if limit >= settings.MaxDailyStarts {
		return text + " " + mostReachedText(dispatch.HoldBudget)
	}
	return text + " Raise “Agent starts a day” on Team › How much agents may do."
}

// Send back (docs/design/projects/README.md, "Principles: rules that are
// checked", "Send back"; #3471). The merge check decides the principles on
// each head (principlecheck.go) and notes the failing Send-back ones here
// (noteSendBack), so the dispatcher sends a builder back through rule 5
// without reading the head again. Only the principle's id, title, level
// and the check's own reason (file and line) are kept: never the diff or a
// matched line, and a review's reason (outside text) isn't handed to the
// builder: the check and can_merge show it.

// keptSendBack is what a pull request's latest check found failing with
// Send back, on head.
type keptSendBack struct {
	head    string
	failing []dispatch.FailedPrinciple
	at      time.Time
}

// maxSendBackFailing bounds the principles kept per head.
const maxSendBackFailing = 20

// sendBackFails is the Send-back principles failing in rep, in its order.
// On a public repository an organization's or a project's principle is
// named only by where it is from, as the check shows it.
func sendBackFails(rep principleReport) []dispatch.FailedPrinciple {
	var out []dispatch.FailedPrinciple
	for _, l := range rep.Lines {
		if l.Result.Outcome != principles.Fail || agentrules.Strictness(l.Rule.WhenFails) < agentrules.Strictness(agentrules.SendBack) {
			continue
		}
		p := dispatch.FailedPrinciple{ID: l.Rule.ID, Title: l.Rule.Title, Why: l.Result.Reason}
		if l.Result.File != "" && l.Result.Line > 0 && !strings.Contains(p.Why, l.Result.File) {
			p.Why = strings.TrimSpace(fmt.Sprintf("%s (%s:%d)", p.Why, l.Result.File, l.Result.Line))
		}
		if l.Reviewer {
			p.Why = "a review fails it" // its reason is outside text: the check shows it
		}
		if rep.Public && countedOnly(l.Rule.From) {
			p.Title, p.Why = "", ""
			p.Level = strings.TrimSpace(l.Rule.From.Level + " " + l.Rule.From.Name)
		}
		out = append(out, p)
		if len(out) == maxSendBackFailing {
			break
		}
	}
	return out
}

// noteSendBack keeps what fails with Send back in rep on head, pull
// request pr's head in repo, for the dispatcher (sendBackOn). Nothing
// failing forgets it: a newer head that passes clears the send back.
func (s *Server) noteSendBack(repo string, pr int, head string, rep principleReport) {
	failing := sendBackFails(rep)
	q := s.queue()
	key := checkKey(repo, pr)
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(failing) == 0 || head == "" {
		delete(q.sendBack, key)
		return
	}
	s.keepSendBackLocked(q, key, head, failing)
}

// keepSendBackLocked keeps failing (possibly none: "read, nothing fails")
// for head under key; q.mu is held.
func (s *Server) keepSendBackLocked(q *checkQueue, key, head string, failing []dispatch.FailedPrinciple) {
	if _, ok := q.sendBack[key]; q.sendBack == nil || (!ok && len(q.sendBack) >= 10*checkQueued) { // bounded like answers
		q.sendBack = map[string]keptSendBack{}
	}
	q.sendBack[key] = keptSendBack{head: strings.ToLower(head), failing: failing, at: s.Now()}
}

// sendBackOn is the Send-back principles failing on head, pull request
// pr's current head in repo, as its latest check found them. When nothing
// is kept for that head (a restart, or another server copy ran the check),
// the principle results the merge check saved for the head are read once
// and kept (#4120): no code host reads. None when the kept check was about
// another head, nothing is saved, or the saved results can't be read (no
// builder is started on an unread fact; the next run reads them again).
func (s *Server) sendBackOn(ctx context.Context, repo string, pr int, head string) []dispatch.FailedPrinciple {
	if head == "" {
		return nil
	}
	q := s.queue()
	key := checkKey(repo, pr)
	q.mu.Lock()
	k, ok := q.sendBack[key]
	q.mu.Unlock()
	if ok && k.head == strings.ToLower(head) {
		return slices.Clone(k.failing)
	}
	failing, readOK := s.savedSendBack(ctx, repo, pr, head)
	if !readOK {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	// A check that ran meanwhile knows better than this read.
	if k, ok := q.sendBack[key]; ok && k.head == strings.ToLower(head) {
		return slices.Clone(k.failing)
	}
	s.keepSendBackLocked(q, key, head, failing)
	return slices.Clone(failing)
}

// sendBackRounds fills in each of list's round cap ("Most review rounds"
// in force) and the send-back rounds already started for it (Earlier).
// The dispatcher's own starts cover the last dispatch.BudgetWindow; for a
// pull request opened before that, the starts since the oldest one opened
// are read once (opened[i] is when list[i] was opened). Anything that
// can't be read starts no builder (EarlierUnread, fail closed); the cap
// that can't be read counts as 1.
func (s *Server) sendBackRounds(ctx context.Context, repo string, list []dispatch.SendBack, opened []time.Time) {
	if len(list) == 0 {
		return
	}
	rounds, unread := settings.DefaultReviewRounds, false
	if lim, err := s.TaskLimits(ctx, repo); err != nil {
		rounds, unread = 1, true
		s.Log.Warn("dispatch: couldn't read Most review rounds; no builder is sent back for a principle this run", "repo", repo, "err", err)
	} else {
		rounds = lim.ReviewRounds
	}
	now := s.Now()
	since := now.Add(-dispatch.BudgetWindow)
	for i := range list {
		if i < len(opened) && !opened[i].IsZero() && opened[i].Before(since) {
			since = opened[i]
		}
	}
	earlier := map[int][]string{}
	if since.Before(now.Add(-dispatch.BudgetWindow)) && s.Launch.Store != nil {
		starts, err := s.Launch.Store.RecentStarts(ctx, repo, since)
		if err != nil {
			unread = true
			s.Log.Warn("dispatch: couldn't read the starts of pull requests that fail a principle; trying next time", "repo", repo, "err", err)
		}
		for _, st := range starts {
			if st.Role == launcher.RoleBuilder && st.Rule == string(dispatch.RuleChanges) && strings.HasPrefix(st.ReviewID, dispatch.SendBackIDPrefix) &&
				st.HeldBy == 0 && !st.HeldMain {
				earlier[st.PR] = append(earlier[st.PR], st.ReviewID)
			}
		}
	}
	for i := range list {
		list[i].MaxRounds = rounds
		list[i].Earlier = earlier[list[i].PR]
		list[i].EarlierUnread = unread
	}
}

// NeedsPersonLabel is the label a task set aside after too many review
// rounds gets on its issue (#316; docs/design/usage/README.md, "Per
// task"), only where labels are switched on (tasks.create_label in the
// repository's own .mergepace.yml) and Mergepace has "Issues: write".
const NeedsPersonLabel = "agent-needs-person"

// reviewRounds saves each request for changes in list as a review round of
// its task (#316), asked on heads[i] (the pull request's head: more reviews
// on one head are one round, #4701), and fills in each one's rounds since the task was last
// handed out again and "Most review rounds" in force, so the dispatcher
// sets a task aside at the limit. A task that reaches it gets
// NeedsPersonLabel once, where labels are switched on. The fix-main task
// isn't counted: it is a new task each time main breaks. Without a
// database nothing is counted (MaxRounds stays 0). Rounds that can't be
// saved or read start no builder this run (RoundsUnread, fail closed).
func (s *Server) reviewRounds(ctx context.Context, repo string, list []dispatch.ChangeRequest, heads []string) {
	if len(list) == 0 || s.TaskRounds == nil {
		return
	}
	var rounds []store.TaskRound
	var tasks []string
	for i, c := range list {
		if c.FixMain || c.Task == "" || c.ReviewID == "" {
			continue
		}
		head := ""
		if i < len(heads) {
			head = heads[i]
		}
		at := c.ReviewAt
		if at.IsZero() {
			at = s.Now()
		}
		rounds = append(rounds, store.TaskRound{Task: c.Task, ReviewID: c.ReviewID, PR: c.PR, Head: head, At: at})
		tasks = append(tasks, c.Task)
	}
	if len(rounds) == 0 {
		return
	}
	lim, err := s.TaskLimits(ctx, repo)
	var states map[string]store.TaskRoundState
	if err == nil {
		err = s.TaskRounds.RecordTaskRounds(ctx, repo, rounds)
	}
	if err == nil {
		states, err = s.TaskRounds.TaskRounds(ctx, repo, tasks)
	}
	most := max(lim.ReviewRounds, 1)
	labelled := map[string]bool{}
	// Whether labels are on is read once, and only when a task is at the
	// limit: with labels off nothing is ever saved as labelled, so asking
	// per task would read .mergepace.yml again on every run.
	var labels, labelsRead bool
	for i, c := range list {
		if c.FixMain || c.Task == "" || c.ReviewID == "" {
			continue
		}
		if err != nil {
			list[i].RoundsUnread = true
			continue
		}
		st := states[c.Task]
		list[i].Rounds, list[i].MaxRounds = st.Rounds, most
		if st.Rounds >= most && !st.Labelled && !labelled[c.Task] {
			labelled[c.Task] = true
			if !labelsRead {
				labels, labelsRead = s.labelsOn(ctx, repo), true
			}
			if labels {
				s.labelSetAside(ctx, repo, c.Task)
			}
		}
	}
	if err != nil {
		s.Log.Warn("dispatch: couldn't save or read the tasks' review rounds; no builder is started for requested changes this run", "repo", repo, "err", err)
	}
}

// labelsOn says whether repo's own .mergepace.yml switches label writes on
// (tasks.create_label): anything that can't be read counts as off.
func (s *Server) labelsOn(ctx context.Context, repo string) bool {
	return s.repoAlertsFor(ctx, repo, statusIssueFresh).CreateLabel == setupcheck.Yes
}

// issueOf is the issue number of task ref ("#12"), 0 for a task that isn't
// a GitHub issue.
func issueOf(ref string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "#"))
	if !strings.HasPrefix(ref, "#") || err != nil || n < 1 {
		return 0
	}
	return n
}

// labelSetAside adds NeedsPersonLabel to task's issue, set aside after too
// many review rounds, and saves that it did, so it isn't added again until
// a person hands the task out again. The caller has checked that labels
// are on (labelsOn). Nothing is written for a task that isn't an issue or
// without the GitHub client; a
// refusal (no "Issues: write") is logged and tried again next time.
func (s *Server) labelSetAside(ctx context.Context, repo, task string) {
	n := issueOf(task)
	if n == 0 || s.GitHub == nil {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	if err := s.GitHub.AddIssueLabel(ctx, owner, name, n, NeedsPersonLabel); err != nil {
		s.Log.Warn("dispatch: couldn't add the needs-a-person label to a task set aside", "repo", repo, "task", task, "err", err)
		return
	}
	if err := s.TaskRounds.MarkTaskRoundsLabelled(ctx, repo, task, s.Now()); err != nil {
		s.Log.Warn("dispatch: couldn't save that a task set aside was labelled", "repo", repo, "task", task, "err", err)
	}
}

// personWaitsForReview says whether p, a pull request that isn't an agent's,
// waits for a reviewer agent: not a draft, not from a fork, CI passed on its
// current head, and the deciding merge rule asks for a reviewer agent that
// hasn't approved it yet (#1553). A rule that asks for something else starts
// nothing.
func (s *Server) personWaitsForReview(ctx context.Context, repo string, p github.PullRequest, decides *int) (mergeAnswer, bool) {
	if p.Draft || p.FromFork() {
		return mergeAnswer{}, false
	}
	ans, ok := s.prDecision(ctx, repo, p, decides)
	return ans, ok && ans.Head == p.Head.SHA && s.reviewWaits(ans)
}

// addPersonWaiting adds a person's pull request that personWaitsForReview
// found to f: waiting for a reviewer, or, when a run Mergepace started
// already approved this head, held as for an agent's pull request. Its
// decision is the one personWaitsForReview made, so nothing more is read.
func (s *Server) addPersonWaiting(ctx context.Context, repo string, f *dispatch.RepoFacts, p github.PullRequest, ans mergeAnswer, since time.Time, reads *baseChangeReads, fixMain bool) {
	need := s.reviewNeedOn(ctx, repo, f.ReviewEvents, p.Number, p.Head.SHA, "dispatch", func() time.Time { return p.UpdatedAt }, reads)
	if need.Reviewing {
		return // another launcher's run is reviewing this head (#4323)
	}
	if need.Approved() {
		f.StartApproved = append(f.StartApproved, dispatch.PRHead{PR: p.Number, Head: p.Head.SHA, FixMain: fixMain, Strong: ans.risky || ans.alerts, WaitingSince: since, AuthorPerson: true})
		// The launchers those runs came through let the decider start the
		// next reviewer through another (#2879, #4044).
		if len(need.Through) > 0 {
			if f.ApprovedThrough == nil {
				f.ApprovedThrough = map[int][]string{}
			}
			f.ApprovedThrough[p.Number] = need.Through
		}
		return
	}
	f.WaitingReview = append(f.WaitingReview, dispatch.PRHead{PR: p.Number, Head: p.Head.SHA, Strong: ans.risky || ans.alerts, WaitingSince: since, FixMain: fixMain, ChangesAsked: s.changesStand(ans)})
}

// abandonedDraft reports whether draft pull request p has had no news for
// the length of a claim (cfg.Leases.TTLMinutes): nobody pushed to it or
// wrote on it. updated_at moves with any news, so a draft people still
// talk about isn't taken over; at worst a quiet one waits a little longer.
func abandonedDraft(p github.PullRequest, now time.Time, cfg config.Config) bool {
	if !p.Draft || p.UpdatedAt.IsZero() {
		return false
	}
	ttl := time.Duration(cfg.Leases.TTLMinutes) * time.Minute
	return ttl > 0 && now.Sub(p.UpdatedAt) >= ttl
}

// pullsSharingFiles lists the open pull requests whose changed files
// overlap another open pull request's, from the files the router already
// holds (no reads). Such a pull request keeps the older-first order (#3847).
func pullsSharingFiles(open []route.InFlight) map[int]bool {
	out := map[int]bool{}
	for i, a := range open {
		if a.PR == 0 {
			continue
		}
		for _, b := range open[i+1:] {
			if b.PR != 0 && b.PR != a.PR && len(lease.OverlapAny(a.Paths, b.Paths)) > 0 {
				out[a.PR], out[b.PR] = true, true
			}
		}
	}
	return out
}
