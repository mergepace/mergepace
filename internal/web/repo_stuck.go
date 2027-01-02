package web

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/wording"
)

// ClaimEvent turns a claim starting or ending (lease.Store.OnEvent) into an
// event. A takeover (lease.Store.TakeOver) says so in Detail on both
// claims: the new one is claim_granted with Detail "from <old session>"
// (several, comma-separated), and the old one is claim_released with Detail
// "takeover" rather than a plain give-back.
func (s *Server) ClaimEvent(kind string, l lease.Lease) {
	k := map[string]string{"granted": events.ClaimGranted, "released": events.ClaimReleased, "taken_over": events.ClaimReleased, route.SilentStartKind: events.ClaimReleased, route.RunEndedKind: events.ClaimReleased, lease.StalledKind: events.ClaimReleased, lease.ComputerQuietKind: events.ClaimReleased, "done": events.ClaimDone, "expired": events.ClaimExpired}[kind]
	at := s.Now()
	var detail string
	if kind == "expired" {
		// A claim ends the claim length after its agent's last news.
		at = l.Expires
		detail = fmt.Sprintf("quiet %d", int(l.Expires.Sub(l.LastNews())/time.Minute))
	}
	switch {
	case kind == "granted" && l.From != "":
		detail = "from " + l.From
	case kind == "taken_over":
		detail = "takeover"
	case kind == route.SilentStartKind:
		detail = route.SilentStartKind
	case kind == route.RunEndedKind:
		detail = route.RunEndedKind
	case kind == lease.StalledKind:
		detail = route.StalledReason
	case kind == lease.ComputerQuietKind:
		detail = route.ComputerQuietReason
	case kind == "released" && s.Router != nil:
		// The agent's own words with release_claim (#82), noted just
		// before the claim ended: shown on the "gave back" line.
		if why := s.Router.PeekGiveBackWhy(l.Repo, l.Task); why != "" {
			detail = route.GiveBackWhyPrefix + why
		}
	}
	if kind == "granted" && s.Router != nil {
		// A fix-main claim records the branch Mergepace named for it, so the
		// merge brake still knows its pull request after the claim is given
		// back (route.MainState).
		detail = s.Router.FixMainDetail(l, detail)
	}
	e := events.Event{At: at, Repo: l.Repo, Kind: k, Agent: l.Agent, Task: l.Task, Detail: detail}
	if kind == "granted" {
		e.MakerID, e.Maker = s.holderMaker(l)
		e.Holder = s.heldHolderKey(l.Holder)
		// The program its agent runs (#1800), shown with the agent's
		// name; outside text, cut again here.
		e.Program = agentname.Program(l.Program)
		// The files it covers (#1634): a pull request's builders are found
		// by them too (prBuildersOf).
		e.Paths = events.ClaimPaths(l.Paths)
	}
	s.Events.Add(e)
	if why, ok := map[string]string{"expired": interrupted.WhyQuiet, lease.StalledKind: interrupted.WhyStalled, lease.ComputerQuietKind: interrupted.WhyComputerQuiet}[kind]; ok {
		// Its run stopped without a word: what it pushed is saved for the
		// next builder, and its task is interrupted (handoff_ended.go).
		saveBranchesOf(s, []lease.Lease{l}, why, func() {})
	}
}

// holderMaker is who made the key behind claim l (#481): an access, worker
// or start key's maker (GitHub account ID and login), or a connector
// session's own account. 0 and "" when unknown: the server-wide access key, a key
// this copy doesn't hold in memory, or no holder. It reads memory only
// (Registry.Held), never the database: it is called for each claim granted
// (ClaimEvent), and the key claiming was just checked on this copy, which
// read it into memory.
func (s *Server) holderMaker(l lease.Lease) (int64, string) {
	switch {
	case strings.HasPrefix(l.Holder, "token:"):
		if s.Issued == nil {
			return 0, ""
		}
		if t, ok := s.Issued.Held(strings.TrimPrefix(l.Holder, "token:")); ok {
			return t.MakerID, t.By
		}
	case strings.HasPrefix(l.Holder, "account:"):
		id, err := strconv.ParseInt(strings.TrimPrefix(l.Holder, "account:"), 10, 64)
		if err == nil && id > 0 {
			return id, lease.Owner(l.Agent)
		}
	}
	return 0, ""
}

// holderKey is the key the self-review rule counts the key behind holder h
// (see lease.Lease.Holder) as (agenttoken.Issued.SelfKey; tokenBinding,
// #520, #654): its setup group when it has one, otherwise an access or
// worker key's own nonce, a start key's worker key (its Parent, "ci:…" for
// a CI job's). A connector session's holder ("account:<id>") and the
// server-wide access key's ("shared", approvals.SharedToken) are their own
// key (#1633): every connector session of one account is one identity, as
// is the server-wide key, whatever agent names they send. "" for no
// holder. A start key Mergepace no longer holds counts by its own nonce.
func (s *Server) holderKey(h string) string {
	return s.holderKeyFrom(h, s.Issued.Get)
}

// heldHolderKey is holderKey reading memory only (Registry.Held), for
// ClaimEvent: the key of a claim just granted was checked on this copy,
// which read it into memory, so no database read is needed. A key memory
// doesn't hold counts by its own nonce, as in ownKey.
func (s *Server) heldHolderKey(h string) string {
	return s.holderKeyFrom(h, s.Issued.Held)
}

// holderKeyFrom is holderKey with the key read through get.
func (s *Server) holderKeyFrom(h string, get func(nonce string) (agenttoken.Issued, bool)) string {
	if h == approvals.SharedToken {
		return h
	}
	if _, ok := accountHolderID(h); ok {
		return h
	}
	nonce, ok := strings.CutPrefix(h, "token:")
	if !ok || strings.TrimSpace(nonce) == "" {
		return ""
	}
	return s.ownKey(nonce, get)
}

// ownKey is holderKey for a key's nonce. A key Mergepace doesn't hold
// (any more) counts by its own nonce. That can't be made stricter here,
// since nothing else says which group such a key was in, and it doesn't
// loosen the rule (#1067): worker and start keys, the only ones with a
// group or a worker key behind them, work only while Mergepace holds them
// (agenttoken.Registry), so when a claim is granted (ClaimEvent records
// this key with it) their key is always known; an access key has neither,
// so its nonce is its self-review key anyway. Only a claim that outlived
// its start key reads as the nonce here, and keyClaimedIn still finds its
// grant, recorded with the right key, in the event log (failing closed
// when the saved log can't be read).
func (s *Server) ownKey(nonce string, get func(nonce string) (agenttoken.Issued, bool)) string {
	if s.Issued != nil {
		if t, ok := get(nonce); ok {
			if k := t.SelfKey(); k != "" {
				return k
			}
		}
	}
	return nonce
}

// questionTitleMax is the most characters of a question in a title.
const questionTitleMax = 90

// questionTitle is question q as a title: one line, cut at a whole word. The
// pages, the email, the digest and the comment on the code host all show it
// this way (Item.Why quotes it).
func questionTitle(q string) string { return wording.AtWord(q, questionTitleMax) }

// askedOf is a question waiting for an answer as Stuck now reads it, with
// its options read from its whole line (route.ParseOptions; none when they
// can't be read, so no button is guessed: #5269). The line and options are
// outside text: shown as text only.
func askedOf(a route.Question) stuck.Asked {
	opts, rec := route.ParseOptions(a.FullLine)
	return stuck.Asked{Ref: a.Ref, Since: a.At, Line: questionTitle(cmp.Or(route.QuestionText(a.FullLine), route.QuestionText(a.Line), a.Line)), Link: a.URL, Settled: a.Settled, NotTask: a.NotTask,
		Options: opts, Recommended: rec}
}

// stuckNow lists what is stuck in repo, most urgent first (stuck.Find). It
// is gathered only from what Mergepace already holds: the event log, the
// claims, the merge decisions and review reads the check and the
// dispatcher kept, and the router's view st and q, which the caller read
// (from the router's cache). The one read from the git host is bounded and
// cached (github.Client.EarlyFailures, for failing pull requests only). q may be
// nil when the tasks couldn't be read; then no item about tasks is shown.
func (s *Server) stuckNow(ctx context.Context, repo string, st route.Status, q *route.Queue) []stuck.Item {
	return s.stuckNowAsked(ctx, repo, st, q, true)
}

// stuckNowAsked is stuckNow; with readAsked false the questions waiting
// for an answer come only from the last kept read
// (plannerLists.AskedKept), so nothing is read for them: for the
// dispatcher's runs, which mustn't refresh them on their own pace
// ("Events first"; stuckLists).
func (s *Server) stuckNowAsked(ctx context.Context, repo string, st route.Status, q *route.Queue, readAsked bool) []stuck.Item {
	now := s.Now()
	evs := s.Events.Recent(repo, events.KeepPerRepo)
	f := stuck.Facts{Now: now, Host: s.hostTitle(), BillingHint: s.hostBillingHint(), Repo: repo, Events: withFlaky(evs, s.Events.KeptLonger(repo)), PRs: s.stuckPRs(ctx, repo, st, evs), CICleared: s.ciCleared(repo, evs), Paused: s.pauseNow(repo)}
	for _, d := range st.DoneElsewhere {
		f.Done = append(f.Done, stuck.DoneElsewhere{PR: d.PR, Issue: d.Issue, By: d.By, Since: d.Opened})
	}
	for _, l := range s.Router.Leases.Active(repo, now) {
		f.Claims = append(f.Claims, stuck.Claim{Task: l.Task, Agent: l.Agent, LastNews: l.LastNews()})
	}
	if q != nil {
		for _, d := range q.IssuesDoneElsewhere {
			f.IssuesDone = append(f.IssuesDone, stuck.IssueDone{Issue: d.Issue, By: d.By, Since: d.Merged})
		}
		// Every task in the queue carries the task label: one that waits
		// for its files or for other tasks isn't "waiting, though done".
		for range q.Ready {
			f.Tasks = append(f.Tasks, stuckTask("", true, true, nil))
		}
		f.ReadySince = q.ReadySince
		// Task issues waiting for an answer (#504): no longer handed out,
		// so nothing else shows them. Read through the task sources, at
		// most once a minute; one that can't be read shows nothing now.
		var asked []route.Question
		if readAsked {
			asked, _ = questionsOf(s).Asked(ctx, repo)
		} else {
			asked, _ = questionsOf(s).AskedKept(repo)
		}
		for _, a := range asked {
			f.Asked = append(f.Asked, askedOf(a))
		}
		if cfg, err := s.Router.ConfigOf(repo); err == nil {
			f.QuestionLabel = cfg.Tasks.QuestionLabel
		}
		// Ready tasks held because their Paths line can't be read (#3391),
		// from the cached task list; unreadable shows nothing.
		for _, u := range s.Router.PathsUnread(ctx, repo) {
			f.Unread = append(f.Unread, stuck.UnreadPaths{Ref: u.Ref, Entry: u.Entry, Fix: u.Fix, After: u.After, Both: u.Both, Since: u.Since})
		}
		// Tasks that wait only for open issues that aren't tasks (#4394):
		// from the same cached lists, no extra reads.
		for _, w := range s.Router.NotTaskWaits(ctx, repo) {
			f.NotTask = append(f.NotTask, stuck.NotTaskWait{Ref: w.Ref, On: w.On, Since: w.Since})
		}
		f.Blocking = s.personPullsBlocking(repo, q, evs)
		f.SetAside = q.SetAside // from the saved rounds, not the last run's holds (#4763)
	}
	f.NoReviewer = nothingStartsReviewers(ctx, s, repo, now)
	f.FlakyTasks = flakyTasksOf(s.Router, repo) // saved list, no host call (#67)
	f.Merges = stuck.MergeTimes(s.Events.KeptLonger(repo))
	if _, at := (setupcheck.LogEvents{Log: s.Events}).LastAgent(repo); !at.IsZero() {
		f.LastAsked = at
	}
	f.MainTests = stuck.TestsPassing
	if red := mainRedSeen.since(repo, st.MainRed, cmp.Or(st.At, now)); !red.IsZero() {
		f.MainTests, f.MainTestsSince = stuck.TestsFailing, red
		// Main failed only because CI runners were lost (#852): the fix
		// is a re-run, with the run's link when it is known.
		f.MainRunnerLost = st.MainRunnerLost.Ref()
	}
	if s.Launch.Held != nil {
		f.Starting = true // the dispatcher is on
		for _, h := range s.Launch.Held(repo) {
			if n, ok := notMineHold(h); ok { // its own item (#6258)
				f.NotMine = append(f.NotMine, n)
				continue
			}
			hr := stuck.HeldReason{Why: h.Why, Since: h.Since, Code: string(h.Code), Role: string(h.Role), Task: h.Task, Until: h.Resets}
			if h.PR > 0 {
				hr.PR = "#" + strconv.Itoa(h.PR)
			}
			f.Held = append(f.Held, hr)
		}
	}
	// Whether Mergepace re-runs a stopped run once: the server's settings or
	// the repository's own file, unreadable counts as off.
	f.RerunStoppedOn = s.Router.RerunStoppedOnFor(ctx, repo, s.RerunStoppedOnPulls)
	f.Handoffs = s.pendingHandoffs(ctx, repo, now)        // saved rows, no host call (#6264)
	for _, b := range s.Router.RunnerBlocked(repo, now) { // the last read of the saved job times, no call
		f.Blocked = append(f.Blocked, stuck.RunnerBlock{Labels: b.Labels(), Jobs: b.Jobs, Since: b.Since})
	}
	items := stuck.Find(f)
	if it, ok := trainStuckItem(ctx, s, repo, now); ok { // a train testing too long (#1999)
		items = append(items, it)
	}
	if items == nil {
		items = []stuck.Item{} // "stuck": [] in JSON
	}
	return items
}

// nothingStartsReviewers says that no reviewer can come to repo by itself: no
// connection of it (its own, or a level's that reaches it) has the role, and
// no reviewer session waits for work. False when the connections can't be
// told from saved data: then nothing is said about them.
func nothingStartsReviewers(ctx context.Context, s *Server, repo string, now time.Time) bool {
	if s.Launch.Store == nil {
		return false
	}
	ls, err := s.launchersOf(ctx, repo, false)
	if err != nil || slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return l.ServesRole(launcher.RoleReviewer) }) {
		return false
	}
	reviewer := string(launcher.RoleReviewer)
	waiting, held := s.hub.connected(repo, now)
	return held[reviewer].n == 0 && !slices.ContainsFunc(waiting, func(a agentplan.Agent) bool { return a.Role == reviewer })
}

// personPullsBlocking lists the people's open pull requests with passing
// tests whose files tasks wait for (#2480), from the queue's own view (q.PullBlocks,
// whose opener comes from the git host's open pull requests, not from the
// kept events, #4087) and the kept decisions and events: no call to the code
// host. Since is when tests last passed on the current head: a passing run
// before the newest push doesn't count, and a merge check run again doesn't
// move it. A pull request whose opener isn't known isn't listed. When its pass has
// left the newest events, Since is the push kept longer (or the decision's
// time): a saved time, so the longest-blocking requests stay listed.
func (s *Server) personPullsBlocking(repo string, q *route.Queue, evs []events.Event) []stuck.PullBlocks {
	if len(q.PullBlocks) == 0 {
		return nil
	}
	pushed := map[int]time.Time{} // newest push (or open) of each pull request
	for _, e := range evs {       // newest first
		switch e.Kind {
		case events.PRPushed, events.PROpened, events.PRReopened:
			if e.PR > 0 && pushed[e.PR].IsZero() {
				pushed[e.PR] = e.At
			}
		}
	}
	// If the newest push has left the kept events, pushed is zero and an
	// older head's pass counts: the item is still listed, the safe side.
	passed := map[int]time.Time{} // newest passing run since that push
	for _, e := range evs {
		if e.Kind == events.CIPassed && e.PR > 0 && passed[e.PR].IsZero() && !e.At.Before(pushed[e.PR]) {
			passed[e.PR] = e.At
		}
	}
	var kept []events.Event // read once, only if a pass has left evs
	var out []stuck.PullBlocks
	for _, b := range q.PullBlocks {
		if b.Author == "" || b.Agent {
			continue
		}
		ans, at, ok := s.keptDecision(repo, b.PR)
		if !ok || ans.Draft || testsState(ans.CI) != stuck.TestsPassing {
			continue
		}
		since := passed[b.PR]
		if since.IsZero() {
			// Its pass (and push) left the newest events, which the busiest
			// pull requests outlast: the longest-blocking ones would drop
			// off. The kept decision says tests pass now; since when comes
			// from the push kept longer, else from the decision's own time.
			if !pushed[b.PR].IsZero() {
				continue // pushed since, and no pass yet on that head
			}
			if kept == nil {
				kept = s.Events.KeptLonger(repo)
			}
			since = at
			for _, e := range kept { // newest first
				if e.PR == b.PR && (e.Kind == events.PRPushed || e.Kind == events.PROpened) {
					since = e.At
					break
				}
			}
			if since.IsZero() {
				continue
			}
		}
		out = append(out, stuck.PullBlocks{PR: b.PR, Tasks: b.Tasks, Since: since})
	}
	return out
}

// ciCleared is when CI was last seen moving on the repository (a run
// passed) or a person pressed "CI is fixed", from evs (newest first) and
// the events kept longer (ci_fixed and ci_hold_cleared, which the busy
// kinds can't push out); zero when none is known.
func (s *Server) ciCleared(repo string, evs []events.Event) time.Time {
	return events.ReadCIHold(s.Events.KeptLonger(repo), evs).Cleared
}

// stuckTask is one task for stuck.Find. What it waits for (after) counts
// only when the task is missing the task label (labelled false): a
// labelled task that is taken or whose files are busy isn't ready either,
// and "Add the task label back" would be wrong for it.
func stuckTask(ref string, labelled, ready bool, after []stuck.Dep) stuck.Task {
	t := stuck.Task{Ref: ref, Ready: ready}
	if !labelled {
		t.After = after
	}
	return t
}

// soFar reads the approvals counted so far from a decision's Needs
// ("… (1 so far).").
var soFar = regexp.MustCompile(`\((\d+) so far\)`)

// stuckPRs are repo's open pull requests (from the router's view) that
// have a kept merge decision, as stuck.Find reads them. A pull request
// with none (lost on a restart or a deploy while its head stays the same)
// is given to the merge check to decide again (rebuildDecision), so a merge
// conflict on it is listed from the next read on (#2829). Pull requests people opened are
// left out: what stuck suggests is for agents' work.
// Since when each state holds comes from the event log; a state with no
// event behind it has no time and isn't reported.
func (s *Server) stuckPRs(ctx context.Context, repo string, st route.Status, evs []events.Event) []stuck.PR {
	type seen struct {
		opened             bool // the newest opened or reopened event was read
		person             bool
		passed             time.Time // tests last passed
		ciFailed           time.Time // tests last failed
		task               string    // the issue the newest opened event says it closes
		checked, mergeable bool      // the newest merge check, and whether it was green
		changed            time.Time // when the merge check last changed verdict
		asked, yes         bool      // the newest can_merge answer change, and whether it was yes
		yesAt              time.Time
		mergeFailed        bool      // the newest merge_failed was read
		failedAt           time.Time // when, and on which head (12 characters) with what answer
		failedHead, failed string
		approved           time.Time // newest approval through Mergepace
		approvedHead       string    // and its commit
	}
	per := map[int]*seen{}
	for _, e := range evs { // newest first
		if e.PR <= 0 {
			continue
		}
		p := per[e.PR]
		if p == nil {
			p = &seen{}
			per[e.PR] = p
		}
		switch e.Kind {
		case events.PROpened, events.PRReopened:
			if !p.opened {
				p.opened, p.person, p.task = true, stats.PersonPR(e), e.Task
			}
		case events.CIPassed:
			if p.passed.IsZero() {
				p.passed = e.At
			}
		case events.CIFailed:
			if p.ciFailed.IsZero() {
				p.ciFailed = e.At
			}
		case events.MergeCheck:
			if !p.checked {
				p.checked, p.mergeable, p.changed = true, e.Detail == "success", e.At
			}
		case events.CanMerge:
			if !p.asked {
				p.asked, p.yes, p.yesAt = true, canMergeYes(e.Detail), e.At
			}
		case events.Approved:
			if p.approved.IsZero() {
				p.approved, p.approvedHead = e.At, e.Detail
			}
		case events.MergeFailed:
			if !p.mergeFailed {
				head, rest, _ := strings.Cut(e.Detail, " ")
				_, answer, _ := strings.Cut(rest, " ")
				p.mergeFailed, p.failedAt, p.failedHead, p.failed = true, e.At, head, answer
			}
		}
	}
	// Heads a reviewer was started for or handed (#664): the dispatcher
	// records its reviewer starts as hand-outs too.
	kept := s.Events.KeptLonger(repo)
	handed := dispatch.HandedHeads(kept)
	var updated map[int]time.Time // open pull requests' updated_at, read once when needed
	updatedAt := func(pr int) time.Time {
		if updated == nil {
			updated = map[int]time.Time{}
			open, _ := s.Router.OpenPulls(ctx, repo) // the cached snapshot; unread, the timeline is read
			for _, o := range open {
				updated[o.Number] = o.Updated
			}
		}
		return updated[pr]
	}
	claimFor := 2 * time.Hour // how long a claim lasts: a draft quiet for that long is abandoned (#4285)
	buildersOn := false       // the conflicts setting: off, or unreadable, starts no builder (fail closed)
	if cfg, err := s.Router.ConfigOf(repo); err == nil {
		buildersOn = cfg.ConflictsOn()
		if cfg.Leases.TTLMinutes > 0 {
			claimFor = time.Duration(cfg.Leases.TTLMinutes) * time.Minute
		}
	}
	// The tasks agents hold now (lower case): a failing pull request whose
	// task is held has an agent on it (#965).
	held := map[string]bool{}
	for _, l := range s.Router.Leases.Active(repo, s.Now()) {
		held[strings.ToLower(l.Task)] = true
	}
	var out []stuck.PR
	unknown := map[int]string{}    // waiting for a reviewer with no hand-out found: pull request → head
	failing := map[int]string{}    // tests failing with no agent on it: pull request → head
	conflicted := map[int]string{} // a merge conflict with no agent on it: pull request → head
	startHeld := map[int]bool{}    // pull requests the dispatcher's last run held for a start_approved reason
	if s.Launch.Held != nil {
		for _, h := range s.Launch.Held(repo) {
			if h.Code == dispatch.HeldStartApproved && h.PR > 0 {
				startHeld[h.PR] = true
			}
		}
	}
	var authors map[int]bool // pull request → its author is a person's account (#2904), read once if needed
	for _, fl := range st.InFlight {
		if fl.PR <= 0 {
			continue
		}
		ev := per[fl.PR]
		if ev == nil {
			ev = &seen{}
		}
		if ev.person {
			continue
		}
		ans, _, ok := s.keptDecision(repo, fl.PR)
		if !ok || ans.Head == "" {
			s.rebuildDecision(repo, fl.PR)
			continue
		}
		p := stuck.PR{Number: fl.PR, Draft: ans.Draft, Tests: testsState(ans.CI), MergeAllowed: ans.Allowed}
		p.ChangesAsked = s.changesAskedOn(ans)
		p.ChangesUnchecked = !p.ChangesAsked.IsZero() && s.changesUnchecked(ans)
		// The rules allow it but a hold (the merges-per-hour brake) keeps the
		// kept decision from saying so: it still counts as allowed, from when
		// the rules first allowed it (#1683). A head changes were asked on isn't.
		if !ans.Allowed && !ans.allowedAt.IsZero() && p.ChangesAsked.IsZero() && !ans.Draft {
			p.MergeAllowed = true
		}
		switch {
		case ans.ChecksOnly:
			// Its approvals are in and it waits only for its agent
			// checks (#154): no reviewer or person is missing, so it
			// isn't waiting for a review.
			p.Needs = stuck.NeedsNothing
		case ans.Outcome.Kind == mergerule.AgentMerges:
			p.Needs = stuck.NeedsNothing
		case ans.Outcome.Kind == mergerule.ReviewerAgent:
			p.Needs, p.Needed = stuck.NeedsReviewer, ans.Outcome.ReviewersNeeded()
			p.ReviewerOn = handed[dispatch.HeadKey(fl.PR, ans.Head)]
			if !p.ReviewerOn {
				unknown[fl.PR] = ans.Head
			}
		case ans.Outcome.Kind == mergerule.People:
			p.Needs, p.Needed = stuck.NeedsPeople, ans.Outcome.People
		default:
			p.Needs = stuck.NeedsNever
		}
		if m := soFar.FindStringSubmatch(ans.Needs); m != nil {
			p.Approvals, _ = strconv.Atoi(m[1])
		}
		if ans.rulesWait {
			// A rule waits for a reviewer agent's answer, whatever the merge
			// rules ask (#1520): that comes first. A person who must approve
			// too is asked where the pull request's own row says so.
			p.Needs, p.Needed, p.Approvals, p.RulesWait = stuck.NeedsReviewer, 1, 0, true
			if p.ReviewerOn = handed[dispatch.HeadKey(fl.PR, ans.Head)]; !p.ReviewerOn {
				unknown[fl.PR] = ans.Head
			}
		}
		if p.Needs == stuck.NeedsReviewer && p.Tests == stuck.TestsPassing && !ans.Draft {
			// A reviewer Mergepace started already approved this head: no
			// other of its launcher is started, whatever the dispatcher's
			// last run held (#2881). Read as the dispatcher and the agent
			// plan read it (reviewNeedOn): only once such an approval is
			// found, the open pull requests (for their updated_at, so the
			// dispatcher's kept timeline read is reused) and, if need be,
			// the timeline. A run of another launcher on it is a reviewer
			// at work (#4323).
			need := s.reviewNeedOn(ctx, repo, kept, fl.PR, ans.Head, "stuck", func() time.Time { return updatedAt(fl.PR) }, nil)
			p.StartApproved = need.Held()
			if need.Reviewing {
				p.ReviewerOn = true
				delete(unknown, fl.PR)
				delete(startHeld, fl.PR)
			}
		}
		if p.Needs == stuck.NeedsReviewer && p.Tests == stuck.TestsPassing && (p.StartApproved || startHeld[fl.PR]) {
			// Who opened it, from the open pull requests (the cached
			// snapshot, nothing new is read): a person's account can't
			// approve its own pull request (#2904); unknown keeps the words
			// that fit any author.
			if authors == nil {
				authors = map[int]bool{}
				open, _ := s.Router.OpenPulls(ctx, repo)
				for _, o := range open {
					authors[o.Number] = o.AuthorIsPerson()
				}
			}
			p.AuthorPerson = authors[fl.PR]
		}
		if p.Tests == stuck.TestsPassing {
			// Waiting since its tests last passed, or since the check last
			// changed its verdict, whichever is later.
			p.TestsSince = laterOf(ev.passed, ev.changed)
			if p.Needs == stuck.NeedsReviewer && !ans.Draft {
				p.ApprovalRefused, p.ApprovalReviewed, p.ApprovalUnanswered = approvalRefusedSince(kept, fl.PR, p.TestsSince)
			}
		}
		if p.Tests == stuck.TestsPassing && !ans.Draft && checksNotReported(ans) && !s.agentOnPR(repo, fl, ans.Head, ev.task, held, st.Running) {
			// Approved, tests passing, waiting only for agent checks nobody
			// reported, no agent on it (#5606): from the later of the tests
			// passing and the last approval of this head. Read from the kept
			// decision: nothing is read from the code host.
			p.ChecksMissing, p.ChecksMissingSince = true, laterOf(laterOf(ev.passed, ev.changed), approvedFor(ev.approved, ev.approvedHead, ans.Head))
		}
		if p.Tests == stuck.TestsFailing && !ans.Draft {
			// Failing since tests last failed, or since the check last
			// changed its verdict, whichever is later.
			p.TestsSince = laterOf(ev.ciFailed, ev.changed)
			p.FixerOn = s.agentOnPR(repo, fl, ans.Head, ev.task, held, st.Running)
			if !p.FixerOn {
				failing[fl.PR] = ans.Head
			}
			// Failed only in a clean-up step, as the dispatcher last read
			// it (noteCleanup): no builder comes, only a re-run helps.
			if kind := s.cleanupHead(repo, fl.PR, ans.Head); kind != needsNothing {
				p.CleanupOnly = kind == cleanupStep
				p.NoRunner = kind == noRunner
				if kind == setupFailed {
					// The setup step it stopped in, as the dispatcher read
					// it (#816); re-run once already, as a stopped run?
					p.SetupStep = cleanupApp(s.queue(), repo, fl.PR, ans.Head, setupFailed)
					p.RerunDone = s.stoppedRerunDone(ctx, repo, ans.Head)
				}
				if p.NotFinished = kind == notFinished; p.NotFinished {
					// Re-run once already (saved; unreadable counts as done)?
					p.RerunDone = s.stoppedRerunDone(ctx, repo, ans.Head)
				}
				p.OtherApp = s.otherAppHead(repo, fl.PR, ans.Head)
				p.ChecksURL = linksOf(s).Checks(repo, fl.PR)
			}
		}
		if p.Tests == stuck.TestsNone && !ans.Draft {
			// No check has run on the head: dated from when the merge
			// check last changed its verdict, else from the pull request's
			// last update (later, so it shows no sooner than it should).
			// Nothing is read from the code host (#170).
			p.NeedsNoTests = ans.noTests
			if p.TestsSince = ev.changed; p.TestsSince.IsZero() {
				p.TestsSince = updatedAt(fl.PR)
			}
		}
		if p.Tests == stuck.TestsRunning && !ans.Draft {
			// Only checks from other apps still run, long after the
			// head's own CI finished, as the dispatcher last read it
			// (otherAppPendingHead): nothing is read here (#1733).
			if apps, since := s.otherAppPendingHead(repo, fl.PR, ans.Head); apps != "" {
				p.OtherApp, p.TestsSince = apps, since
				p.ChecksURL = linksOf(s).Checks(repo, fl.PR)
			} else if p.MissingChecks = missingChecks(s.GitHub, repo, ans.Head); len(p.MissingChecks) > 0 {
				// Only required checks that never reported are left (#1358):
				// waiting since the merge check last changed its verdict.
				if p.TestsSince = ev.changed; p.TestsSince.IsZero() {
					p.TestsSince = updatedAt(fl.PR)
				}
			}
		}
		if p.Tests == stuck.TestsStopped {
			// Stopped since Mergepace first saw it stopped on the head;
			// when that isn't known, since the merge check last changed
			// its verdict (the stop is first seen as the check turns to
			// waiting). Stuck counts from the head's push when that is
			// later.
			p.TestsSince = ans.ciStoppedAt
			if p.TestsSince.IsZero() {
				p.TestsSince = ev.changed
			}
			p.ChecksURL = linksOf(s).Checks(repo, fl.PR)
			// Already re-run once (saved, so every copy and restart
			// agrees; unreadable counts as done): Stuck says "Run it
			// again.", never that Mergepace will.
			p.RerunDone = s.stoppedRerunDone(ctx, repo, ans.Head)
		}
		if p.MergeAllowed {
			// Mergepace doesn't merge it itself: Stuck says to merge it on the git
			// host (#1622).
			p.OthersMerge = !s.mergesItself(ctx, ans)
			// Held because main moved (or can't be read yet): Stuck says
			// what the check says (#3822).
			if r, ok := s.freshHeldSeen(repo, fl.PR, ans.Head); ok {
				p.HoldWhy, p.HoldFix, p.HoldSince = r.why, r.needs, r.since
				if r.behind > 0 {
					// Two or more behind one holder show as one row.
					p.HeldBehind = fmt.Sprintf("#%d", r.behind)
				}
			}
			s.behindMainFacts(ctx, repo, &p, ans)
			// Held by Mergepace's own merge (a question, settings or claim
			// history that can't be read, a refusal's wait): the kept
			// answer's words say what it waits for.
			p.MergeHeld = ans.mergeHeld
			if run, ok := s.trainKnownOf(repo); ok && trainMoves(run, ans) {
				p.Train, p.TrainSince, p.TrainBranch = run.Number, run.Started, run.Branch
			}
			// Mergepace's own update of the branch was refused or gave up, so
			// only a builder can merge main into it (#4285).
			if since, gaveUp := s.branchGivenUp(repo, fl.PR, ans.Head); gaveUp && p.HoldWhy == "" {
				p.HoldWhy = "The base branch moved under it and Mergepace couldn't merge it into the branch."
				p.HoldFix = "Press Update branch on the pull request, or merge the base branch into it."
				if buildersOn {
					p.HoldFix = "A builder is started to merge the base branch into it. Or press Update branch on the pull request."
				}
				if s.branchNoPermissionFor(repo, fl.PR, ans.Head) {
					p.HoldWhy = "The base branch moved under it and the GitHub App can't update branches: it lacks Contents: Read and write."
					p.HoldFix = "Give the GitHub App Contents: Read and write (see docs/github-app.md), or press Update branch on the pull request."
					if buildersOn {
						p.HoldFix = "Give the GitHub App Contents: Read and write (see docs/github-app.md). Until then a builder is started to merge the base branch into it, or press Update branch on the pull request."
					}
				}
				p.HoldSince = since
			}
			if ev.checked && ev.mergeable {
				p.AllowedSince = ev.changed
			}
			if ev.asked && ev.yes {
				p.AllowedSince = laterOf(p.AllowedSince, ev.yesAt)
			}
			if p.AllowedSince.IsZero() {
				// No event dates it (the brake holds it, so no green merge check or
				// can_merge "yes" came): from when the kept decision first allowed it.
				p.AllowedSince = ans.allowedAt
			}
			// Waits for an answer to a question (or whether it does can't
			// be read: fail closed), whoever merges it: the same words as
			// can_merge, from the cached tasks, no new read (#4492).
			if p.HoldWhy == "" && p.MergeHeld == "" && len(ans.closes) > 0 {
				qctx, cancel := context.WithTimeout(ctx, brakeReadFor)
				task, label, unread := s.questionWait(qctx, ans)
				cancel()
				switch {
				case unread:
					p.HoldWhy, p.HoldFix = questionUnreadWhy(task), "Try again in a minute. If it stays this way, check that Mergepace can read "+task+"."
				case task != "":
					p.HoldWhy, p.HoldFix = questionWhy(task, label), "Answer the question on "+task+" and remove the "+label+" label."
				}
				if p.HoldWhy != "" {
					p.HoldSince = p.AllowedSince
					if p.HoldSince.IsZero() {
						p.HoldSince = s.Now()
					}
				}
			}
		}
		if ans.Draft && !s.agentOnPR(repo, fl, ans.Head, ev.task, held, st.Running) {
			// An agent's draft nobody works on: its task is handed out again
			// to continue it (#4285).
			if at := updatedAt(fl.PR); !at.IsZero() && s.Now().Sub(at) >= claimFor {
				p.AbandonedSince, p.AbandonedNoBuilder = at, !buildersOn
			}
		}
		if ans.conflict && !ans.Draft {
			p.Conflict, p.Base = ans.conflictAt, ans.base
			if !s.agentOnPR(repo, fl, ans.Head, ev.task, held, st.Running) {
				conflicted[fl.PR] = ans.Head
			}
		}
		p.CIQueued = ans.ciQueued
		p.FailedJob, p.FailedURL = failedJob(ans.ciFailed, ans.ciFailedMore)
		if p.Tests == stuck.TestsFailing && s.GitHub != nil && !ans.Draft {
			// Bounded read (github.Client.EarlyFailures); an error only
			// means no early failure is known.
			owner, name, _ := strings.Cut(repo, "/")
			if n, since, err := s.GitHub.EarlyFailures(ctx, owner, name, ans.Head); err == nil {
				p.FailedEarly, p.FailedEarlySince = n, since
			}
		}
		// Mergepace's own merge of this head was refused (merge_failed
		// replaces approved_not_merged).
		if ev.mergeFailed && ev.failedHead != "" && strings.HasPrefix(ans.Head, ev.failedHead) {
			p.MergeFailed, p.MergeAnswer = ev.failedAt, ev.failed
		}
		out = append(out, p)
	}
	on, tried, left := s.startedOn(ctx, repo, unknown, failing, conflicted)
	for i := range out {
		if on[out[i].Number] {
			out[i].ReviewerOn = true
		}
		if at, ok := tried[out[i].Number]; ok {
			out[i].FixerTried = at
		}
		if at, ok := left[out[i].Number]; ok {
			out[i].ConflictFixerLeft = at
		}
	}
	fillWaitsFor(out, st.InFlight)
	return out
}

// checksNotReported says ans waits only for agent checks (ChecksOnly) and
// none has been reported on its head yet (not failed, not unread).
func checksNotReported(ans mergeAnswer) bool {
	return ans.ChecksOnly && len(ans.AgentChecks) == 0 && strings.HasPrefix(ans.Needs, "Waiting for the agent to report the checks")
}

// approvedFor is when an approval of commit approvedHead counts for head:
// zero when it was of another commit.
func approvedFor(at time.Time, approvedHead, head string) time.Time {
	if approvedHead == "" || !strings.HasPrefix(head, approvedHead) && !strings.HasPrefix(approvedHead, head) {
		return time.Time{}
	}
	return at
}

// rebuildDecision asks the merge check to decide pull request pr again
// when it has no kept decision (lost on a restart or a deploy, its head
// unchanged): the check keeps the new one (keepAnswer), so the stuck list
// sees it on its next read. Nothing is read here; a check already queued or
// running isn't queued again. Without the check, the dispatcher decides the
// open agent pull requests itself (prDecision).
func (s *Server) rebuildDecision(repo string, pr int) {
	if !s.checksOn() || s.checkOff(repo) || s.checkWaiting(repo, pr) {
		return
	}
	s.queueCheck(repo, pr)
}

// agentOnPR reports whether an agent is on the pull request fl at head
// now: one holds its task (held, lower case: the issue it closes, as the
// dispatcher or its opened event read it, its branch, or "PR #N"), or a
// builder run started for it is still going (running).
func (s *Server) agentOnPR(repo string, fl route.InFlight, head, opened string, held map[string]bool, running []route.RunningAgent) bool {
	for _, a := range running {
		if a.PR == fl.PR && a.Role != string(launcher.RoleReviewer) {
			return true
		}
	}
	tasks := []string{opened, fl.Branch, fmt.Sprintf("PR #%d", fl.PR)}
	q := s.queue()
	q.mu.Lock()
	if t, ok := q.dispatch.tasks.get(checkKey(repo, fl.PR)); ok && t.head == head {
		tasks = append(tasks, t.task)
	}
	q.mu.Unlock()
	for _, t := range tasks {
		if t != "" && held[strings.ToLower(t)] {
			return true
		}
	}
	return false
}

// headStarter finds a repository's starts by the heads they were made for
// (*store.DB is one; the dispatcher's rule 3 reads them the same way).
type headStarter interface {
	HeadStarts(ctx context.Context, repo string, heads []string) ([]launcher.Start, error)
}

// startedOn reads, from the starts table, which pull requests in review
// (pull request → head) a reviewer was started for at that head, and when
// the newest builder was started to fix the failing tests of each one in
// failing (pull request → head, #965). A reviewer start the event log has
// no hand-out for (the hand-out dropped from memory, or the start made
// before hand-outs were recorded) still counts, so Stuck now doesn't show
// review_not_started for a head with a reviewer. A start the launcher
// refused or limited doesn't count. One read, only when some head is
// asked about; when the starts can't be read, nothing more counts.
// left is, for each pull request in conflicted (a merge conflict with no
// agent on it now: pull request → head), when the builder Mergepace
// started to fix that head's conflict was started: it came and left
// without a push (refused its claim, or ended), and Mergepace starts one
// per head (#2829).
func (s *Server) startedOn(ctx context.Context, repo string, review, failing, conflicted map[int]string) (on map[int]bool, tried, left map[int]time.Time) {
	db, ok := s.Launch.Store.(headStarter)
	if len(review)+len(failing)+len(conflicted) == 0 || !ok {
		return nil, nil, nil
	}
	want := make([]string, 0, len(review)+len(failing)+len(conflicted))
	for _, h := range review {
		want = append(want, h)
	}
	for _, h := range failing {
		want = append(want, h)
	}
	for _, h := range conflicted {
		want = append(want, h)
	}
	slices.Sort(want)
	want = slices.Compact(want)
	starts, err := db.HeadStarts(ctx, repo, want)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("stuck: couldn't read the starts by head", "repo", repo, "err", err)
		}
		return nil, nil, nil
	}
	on, tried, left = map[int]bool{}, map[int]time.Time{}, map[int]time.Time{}
	for _, st := range starts {
		if st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited {
			continue
		}
		switch {
		case st.Role == launcher.RoleReviewer && st.Rule == string(dispatch.RuleReview):
			if h, ok := review[st.PR]; ok && h == st.Head {
				on[st.PR] = true
			}
		case st.Role == launcher.RoleBuilder && st.Rule == string(dispatch.RuleCIFailing):
			newestStart(st, failing, tried)
		case st.Role == launcher.RoleBuilder && st.Rule == string(dispatch.RuleConflict):
			newestStart(st, conflicted, left)
		}
	}
	return on, tried, left
}

// newestStart keeps in at, for st's pull request, when st was started,
// when st was started at the head heads asks about and later than the
// start kept so far.
func newestStart(st launcher.Start, heads map[int]string, at map[int]time.Time) {
	if h, ok := heads[st.PR]; ok && h == st.Head && st.At.After(at[st.PR]) {
		at[st.PR] = st.At
	}
}

// changesAskedOn is when the newest review verdict on ans's head asked for
// changes; zero when none did. It is the dispatcher's reading when the
// dispatcher has read that head, except that the merge check's reading
// wins when the dispatcher found nothing asked but read the head before
// the check did, or read it from a full comment list (reviewSeen.full:
// not known, so the check's request stands, as in changesStand).
// Otherwise it is the merge check's, kept with ans (it is for that head
// only, so a newer push clears it).
func (s *Server) changesAskedOn(ans mergeAnswer) time.Time {
	if r, ok := s.reviewSeenOn(ans); ok {
		if r.change == nil {
			// Nothing asked when the dispatcher read the head; the merge
			// check's later reading (kept with ans) may have found a verdict.
			if ans.changesAsked && (r.read.Before(ans.Checked) || r.full) {
				return ans.changesAskedAt
			}
			return time.Time{}
		}
		return r.change.ReviewAt
	}
	if !ans.changesAsked {
		return time.Time{}
	}
	return ans.changesAskedAt
}

// changesUnchecked reports whether the changes asked on ans's head hold it
// only because an outsider's request couldn't be looked up yet
// (reviewSeen.unchecked): no builder starts for it, so Stuck must not say
// one should.
func (s *Server) changesUnchecked(ans mergeAnswer) bool {
	r, ok := s.reviewSeenOn(ans)
	return ok && r.change != nil && r.unchecked
}

// reviewSeenOn is the dispatcher's reading of ans's pull request when it was of
// ans's head; false when it has none or read another head.
func (s *Server) reviewSeenOn(ans mergeAnswer) (reviewSeen, bool) {
	q := s.queue()
	q.mu.Lock()
	r, ok := q.dispatch.seen.get(checkKey(ans.Repo, ans.PR))
	q.mu.Unlock()
	if !ok || r.head != ans.Head {
		return reviewSeen{}, false
	}
	return r, true
}

// testsState turns a merge decision's tests state into stuck's.
func testsState(ci string) string {
	switch ci {
	case github.ChecksPassing:
		return stuck.TestsPassing
	case github.ChecksFailing:
		return stuck.TestsFailing
	case github.ChecksPending:
		return stuck.TestsRunning
	case github.ChecksStopped:
		return stuck.TestsStopped
	}
	return stuck.TestsNone
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// mainRedSeen remembers since when this server has seen tests failing on
// each repository's main branch (the router only says whether they fail
// now). It starts again after a restart, so "since" is never earlier than
// the truth. Bounded like the other per-repository caches.
var mainRedSeen = newRedTracker(maxRedRepos)

type redTracker struct {
	mu sync.Mutex                        // keeps since's read and write together
	at *listcache.LRU[string, time.Time] // lower-case repo → first seen failing
}

// newRedTracker is a tracker of at most total repositories. When full, the
// organization with the most gives up its least recently used one, never
// another organization's (#3508).
func newRedTracker(total int) *redTracker {
	return &redTracker{at: listcache.NewLRU[string, time.Time](total, total, redOwner)}
}

// redOwner is the organization of a lower-case repository ("owner/name").
func redOwner(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

// maxRedRepos caps the repositories redTracker remembers.
const maxRedRepos = 10000

// since records whether main is red in repo as of at, and returns since
// when it has been red (zero when it isn't).
func (t *redTracker) since(repo string, red bool, at time.Time) time.Time {
	k := strings.ToLower(repo)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !red {
		t.at.Delete(k)
		return time.Time{}
	}
	if first, ok := t.at.Get(k); ok {
		return first
	}
	t.at.Put(k, at)
	return at
}

// missingChecks names the required checks that never reported on head,
// when they are all its CI waits for, from the last CI read of head
// (HeadSuite.Missing): no other read is made. Nil when the head wasn't
// read here lately.
func missingChecks(gh *github.Client, repo, head string) []string {
	if gh == nil || head == "" {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	hs, _ := gh.HeadSuites(owner, name, head)
	return hs.Missing
}
