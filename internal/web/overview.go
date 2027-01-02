package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/snap"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/whoseturn"
	"github.com/mergepace/mergepace/internal/wording"
)

// What the Overview and All repositories show about a repository's open
// pull requests, what waits for a person and main's red state (design,
// "UI work 12"). Nothing here is a page: the screens use it later.

// The states of a pull request that are not one of the stats phases: its
// merge check couldn't be read, or its head conflicts with its base branch
// (conflictPhase).
const (
	stateUnknown  = "unknown"
	stateConflict = "conflict"
)

// overviewStates are the states with their short labels, as the Overview
// mockup words them, in the order the Overview lists them: what can merge
// first, then what moves by itself, then what is stuck.
var overviewStates = []struct{ phase, label string }{
	{stats.PhaseReady, "Ready to merge"},
	{stats.PhaseReviewAgent, "Waiting for the reviewer"},
	{stats.PhaseReviewPeople, "Waiting for people"},
	{stats.PhaseChangesAsked, "Changes asked"},
	{stats.PhaseTestsFailed, "Tests failing"},
	{stateConflict, "Conflicts with its base branch"},
	{stats.PhaseTests, "Tests running"},
	{stats.PhaseHeld, "Held by the rules"},
	{stats.PhaseNoTests, "No tests ran"},
	{stats.PhaseDraft, "Draft"},
	{stateUnknown, "Couldn't check"},
}

// overviewLabel and overviewOrder are a state's label and place in
// overviewStates.
var overviewLabel, overviewOrder = labelsAndOrder()

func labelsAndOrder() (label map[string]string, order map[string]int) {
	label, order = map[string]string{}, map[string]int{}
	for i, st := range overviewStates {
		label[st.phase], order[st.phase] = st.label, i
	}
	return label, order
}

// overviewMax bounds the pull requests listed, so a repository with a long
// backlog stays cheap. Each one is a merge check, cached for 30 seconds.
const overviewMax = 50

// overviewPull is one open pull request on its way.
type overviewPull struct {
	Number int
	Title  string
	Link   string
	// Phase is a stats.Phase… constant, stateUnknown or stateConflict.
	Phase string
	// Base, for one in conflict, is the branch it conflicts with, as pages
	// name it.
	Base string
	// Tasks are the tasks it is the work of (route.OwnTasks), and ByAgent says
	// an agent opened it (false when it couldn't be checked).
	Tasks   []int
	ByAgent bool
	// State is the short label ("Ready to merge"); Next says what happens
	// next, in a sentence ("" when nothing needs saying).
	State string
	Next  string
	// NextHref is a link that goes with Next ("" for none): for a pull
	// request no tests ran on, Rules › More › Needs no tests.
	NextHref, NextLinkText string
	// PeopleMerge: neither Mergepace nor agents merge here (its mode). With
	// YouMerge it is ready and waits for a person to merge it.
	PeopleMerge, YouMerge bool
	// People, for a pull request that waits for people: how many must
	// approve, and Needs is the line ("needs 2 people").
	People int
	Needs  string
	// Facts is the sentence of what is known about it, for what waits for a
	// person ("Tests pass and the reviewer agent approved.").
	Facts string
	// Opened is when it was opened.
	Opened time.Time
	// Opener is the account that opened it. Short is set (by markShort)
	// when fewer people can approve it than it needs; Can is how many can.
	Opener string
	Short  bool
	Can    int
	// AllowTask is the task a person allows for the pull request to go on
	// ("#12"), when it waits for a person because its task, not allowed,
	// changes agent rules, .mergepace.yml or CI (Facts.NeedsPerson, #4630).
	AllowTask string
	// NoTask: it waits for a person for the same files, but names no task
	// Mergepace can find (#4823), so there is nothing to allow: a person
	// approves it on GitHub or closes it.
	NoTask bool
	// PlannerUnread: AllowTask's hold is because the task's planner record
	// couldn't be read, not because of the files.
	PlannerUnread bool
	// Checklist is what the pull request checklist finds missing, in
	// words with the next step (#6112), each line once; the agent that
	// opened it is the one to act. Empty once it is fixed or says why.
	Checklist []string
	// Cause is the one thing that holds it, when a person does that once for
	// every pull request it holds and an approval isn't it (causeAlerts,
	// causeReviewer); "" for none.
	Cause string
	// Summary is the helper's short lines for the person who must approve
	// (approver_summary.go); nil for none.
	Summary *ApproverSummary
	// CouldntTry: needed kinds hold it because their reviewer couldn't
	// try its head (#1524, needsperson_tryit.go); nil otherwise.
	CouldntTry *couldntTryNeed
	// Unclaimed: it is ready, but names no task an agent took, so Mergepace
	// doesn't merge it (unclaimedWhy). Turn is whose turn it is on it,
	// decided once for every page (internal/whoseturn).
	Unclaimed bool
	Turn      whoseturn.Turn
}

// overviewMainRed says main's tests are failing and what is known about it.
type overviewMainRed struct {
	// Since is the time of the newest main_red event (zero if none is kept).
	Since time.Time
	// PR is the pull request that main_red names; 0 if none.
	PR int
	// RunLink is the failing run's page; "" when it isn't known.
	RunLink string
	// Failing names the failing runs (route.Status.MainFailing), so the
	// card says which one failed (#309); empty when none has a name.
	Failing []string
}

// overview is what the Overview and All repositories need to know about
// one repository.
type overview struct {
	Pulls []overviewPull
	// ForYou are the pull requests that wait for people, in the same order.
	ForYou []overviewPull
	// SetupTodo is the number on the Setup tab (0 before the first check).
	SetupTodo int
	// SetupUnread: there was no first check yet (setupState.Unread).
	SetupUnread bool
	// SetupReq is SetupTodo without the optional steps: only it counts
	// towards "N things need you".
	SetupReq int
	// SetupNeed is the Needs-you item for what is to do once every Setup
	// step is done (setupdone.go); nil before then: "Finish setup".
	SetupNeed *setupNeed
	// SetupOptional are the optional Setup steps left, by name.
	SetupOptional *setupNames
	// Label is the label agents look for, as Setup names it.
	Label string
	// MainRed is nil while main is green.
	MainRed *overviewMainRed
	// CouldntTry is the row after Try the app couldn't try several pull
	// requests in a row (#1524, needsperson_tryit.go); nil otherwise.
	CouldntTry *couldntTryStreak
}

// conflicts are the pull requests that conflict with their base branch, in
// the order of Pulls.
func (o overview) conflicts() []overviewPull {
	var out []overviewPull
	for _, p := range o.Pulls {
		if p.Phase == stateConflict {
			out = append(out, p)
		}
	}
	return out
}

// overviewFor gathers repo's overview. Decisions come from decideMerge's
// cached answers, so it reads no more of the git host than the merge check
// does; the open pull requests, main's state and the failing run's link
// are the router's snapshot, so it reads nothing of its own.
func (s *Server) overviewFor(ctx context.Context, repo string) (overview, error) {
	if s.Router == nil {
		return overview{}, fmt.Errorf("the task router is off")
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return overview{}, err
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil {
		return overview{}, err
	}
	return s.overviewOf(ctx, repo, open, st.MainRed, mainFailingOf(st)), nil
}

// mainFailingOf is overviewOf's failing for st, the router's status: the
// failing run's link and the failing runs' names, read nothing of their
// own (#2320).
func mainFailingOf(st route.Status) func(context.Context) (string, []string) {
	return func(context.Context) (string, []string) { return st.MainFailingLink, st.MainFailing }
}

// overviewOf is overviewFor for the open pull requests and main's state
// already read. failing gives the failing run's link and the failing
// runs' names, and is called only when main is red.
func (s *Server) overviewOf(ctx context.Context, repo string, open []codehost.Change, red bool, failing func(context.Context) (string, []string)) overview {
	var o overview
	if len(open) > overviewMax {
		open = open[:overviewMax]
	}
	// Rules that can't be read now: each pull request's decision fails
	// too, so it shows as not checked yet.
	policy, _ := s.policyChecked(ctx, repo)
	now := s.Now()
	seen := s.testsSeen(repo, now)
	mode, modeKnown := s.modeShown(ctx, repo)
	itself := s.checksOn() && s.mergingOn(ctx, repo)
	noReviewer := reviewerMissing(&s.plans, repo, now)
	var holds []dispatch.HeldReason // the dispatcher's last holds (memory only)
	if s.Launch.Held != nil {
		holds = s.Launch.Held(repo)
	}
	for _, p := range open {
		item := overviewPull{Number: p.Number, Title: p.Title, Link: pullURL(linksOf(s), repo, p.Number), Opened: p.Created, Opener: p.AuthorLogin, Tasks: route.OwnTasks(p.Head, p.Closes, p.PartOf)}
		ans, err := s.decideMerge(ctx, repo, p.Number)
		if err != nil || !ans.hasFacts {
			item.Phase, item.State = stateUnknown, overviewLabel[stateUnknown]
			item.Next = "Mergepace couldn't check this one yet. Try again in a minute."
			if undecidable(err) {
				// Not decided until something on it changes: say why
				// and what to do, as its check does (#2029).
				item.Next = mergeFail(err)
			}
			o.Pulls = append(o.Pulls, item)
			continue
		}
		ph := stats.Phase(ans.facts, policy, ans.Decision, seen)
		if ph.Phase == stats.PhaseNoTests && noTestsCovered(policy, ans.facts) {
			// "Needs no tests" counts its tests as passing (as the
			// decision did): never the no-tests reason (#3920).
			passing := ans.facts
			passing.CI, passing.CIState = mergerule.Passing, "passing"
			ph = stats.Phase(passing, policy, ans.Decision, seen)
		}
		soloLines := ph.LineKind == stats.LineRisky || ph.LineKind == stats.LineAlert
		// The decision asked a reviewer agent because nobody else can
		// approve (soloRules, #391).
		solo := ph.Phase == stats.PhaseReviewAgent && soloLines && strings.Contains(ans.Why, soloAgentWhy)
		if ph.Phase == stats.PhaseReviewPeople && soloLines && s.floorAllows(ans.facts) && s.soloAsksAgent(ctx, repo, p.AuthorLogin, policy, ans.facts) {
			// Decided while someone else could approve (or that couldn't
			// be read); nobody can now, so its next decision asks a
			// reviewer agent: show that, not "needs 1 person", so it isn't
			// flagged as stuck either (#3405).
			ph.Phase, solo = stats.PhaseReviewAgent, true
		}
		if p := conflictPhase(ph.Phase, ans); p != ph.Phase {
			ph.Phase, solo, item.Base = p, false, baseName(ans.base)
		}
		item.ByAgent = ans.byAgent
		item.Phase, item.State = ph.Phase, overviewLabel[ph.Phase]
		held := s.heldReason(repo, p.Number, ans.Head)
		if w, ok := pullStateWords(ph.Phase, held, ans.base); ok {
			item.State = w
		}
		item.Next = overviewNext(ph.Phase, ans, held, itself)
		if w := noBuilderNext(ph.Phase, holds, p.Number, now); w != "" {
			item.Next = w
		}
		if ph.Phase == stats.PhaseNoTests {
			item.Next, item.NextHref, item.NextLinkText = noTestsNext(ctx, s, repo, ans.facts)
		}
		if solo && ph.LineKind == stats.LineRisky {
			item.Next = soloRiskyNext
		}
		if ph.Phase == stats.PhaseReviewAgent && noReviewer {
			item.Next, item.NextHref, item.NextLinkText = noReviewerNext, addFor(repo, launcher.RoleReviewer), "Connect a reviewer"
			if reviewerPaused(&s.plans, repo, now) {
				item.Next, item.NextHref, item.NextLinkText = reviewerPausedNext, agentsAt(repo, agentspage.Connections), "Open Connections"
			}
		}
		if cause := s.waitCause(ctx, repo, policy, ans, ph.Phase, noReviewer && !reviewerPaused(&s.plans, repo, now), p.AuthorLogin); cause != "" {
			item.heldBy(cause, causeLink(s, repo, cause))
		}
		if modeKnown {
			item.mergedIn(mode, held)
		}
		if ph.Phase == stats.PhaseReviewPeople {
			item.People = ans.Outcome.PeopleNeeded()
			item.Needs = cmp.Or(item.Needs, "needs "+people(item.People)+" to approve it")
			item.Facts = overviewFacts(ph, ans)
			item.Summary = s.approverSummaryFor(repo, approverFactsOf(p.Number, ph, ans), ans.facts.Task)
			if ans.facts.NeedsPerson && ans.Rule == 0 && ans.Name == mergerule.NeedsPersonLine {
				if ans.noTask || ans.facts.Task == "" {
					item.NoTask = true
					item.Facts = strings.TrimSpace(needsPersonNoTaskFact + needsPersonFilesText(ans.facts.NeedsPersonFiles) + " " + item.Facts)
				} else {
					item.AllowTask, item.PlannerUnread = ans.facts.Task, ans.plannerUnread
					item.Facts = strings.TrimSpace(needsPersonFact + needsPersonFilesText(ans.facts.NeedsPersonFiles) + " " + item.Facts)
				}
			}
		}
		for _, it := range ans.checklist {
			item.Checklist = append(item.Checklist, it.Text)
		}
		item.CouldntTry = couldntTryNeedOf(ans)
		item.decideTurn(ph.Phase, held, ans, noBuilderNext(ph.Phase, holds, p.Number, now) == "", s.wordsOf(repo).Title)
		o.Pulls = append(o.Pulls, item)
	}
	if host := hostInfo(s.Router, repo); host != nil {
		for i := range o.Pulls {
			o.Pulls[i].elsewhere(host, open[i].WebURL)
		}
	}
	sort.SliceStable(o.Pulls, func(i, j int) bool {
		a, b := o.Pulls[i], o.Pulls[j]
		if overviewOrder[a.Phase] != overviewOrder[b.Phase] {
			return overviewOrder[a.Phase] < overviewOrder[b.Phase]
		}
		return a.Number < b.Number
	})
	for _, p := range o.Pulls {
		// One a Cause holds waits for that, not for an approval.
		if p.Cause == "" && (p.Phase == stats.PhaseReviewPeople || p.YouMerge || p.CouldntTry != nil || p.Turn.NeedsYou) {
			o.ForYou = append(o.ForYou, p)
		}
	}
	o.CouldntTry = couldntTryStreakFor(ctx, s, repo)
	st := s.setupStateFor(ctx, repo)
	o.SetupTodo, o.SetupReq, o.SetupNeed, o.SetupOptional, o.SetupUnread = st.Todo, st.Req, st.Need, st.Optional, st.Unread
	if n := o.needOfCause(); n != nil {
		o.SetupNeed = n
		if o.SetupReq == 0 {
			o.SetupReq, o.SetupTodo = 1, o.SetupTodo+1
		}
	}
	o.Label = s.howLabel(repo)
	if red {
		m := &overviewMainRed{}
		for _, e := range s.Events.Recent(repo, events.KeepPerRepo) { // newest first
			if e.Kind == events.MainRed {
				m.Since, m.PR = e.At, e.PR
				break
			}
		}
		if failing != nil {
			m.RunLink, m.Failing = failing(ctx)
		}
		o.MainRed = m
	}
	return o
}

// elsewhere makes p's own sentences host's, and its link the change's page there.
func (p *overviewPull) elsewhere(host *codehost.Info, link string) {
	p.Link = link
	p.Next, p.Facts = inWordsOf(host, p.Next), inWordsOf(host, p.Facts)
}

// soloRiskyNext is the sentence under a pull request whose risky files
// need a reviewer agent because nobody else can approve (ui design,
// "Default where nobody else can approve").
const soloRiskyNext = "Risky files need a reviewer agent here, because nobody else can approve."

// noReviewerNext is the sentence under a pull request whose review no agent
// can start.
const noReviewerNext = "No reviewer is connected, so nobody reviews it yet."

// reviewerPausedNext is it while the reviewer's connection is only paused.
const reviewerPausedNext = "The reviewer's connection is paused, so nobody reviews it yet."

// reviewerMissing says a review waits and no connected agent can take it, as
// the agent plan last saw it.
func reviewerMissing(plans *agentplan.Tracker, repo string, now time.Time) bool {
	p, _, ok := plans.Lasting(repo, now)
	return ok && p.Reviewers.Missing > 0
}

// reviewerPaused says that a Resume brings the reviewer that is missing.
func reviewerPaused(plans *agentplan.Tracker, repo string, now time.Time) bool {
	p, _, ok := plans.Lasting(repo, now)
	return ok && p.OnlyPaused(agentplan.RoleReviewer)
}

// What holds a pull request until a person does one thing, once for every pull
// request it holds (overviewPull.Cause), the more pressing first.
const (
	// causeAlerts: security alerts are off on the code host, or not shown to
	// Mergepace, so a rule goes on as if one were open. Nothing else holds it.
	causeAlerts = "alerts"
	// causeReviewer: it waits for a reviewer agent, none is connected, and
	// nobody besides whoever opened it can approve it.
	causeReviewer = "reviewer"
)

// waitCause is the cause that holds a pull request in phase, opened by opener
// and decided as ans; "" when none does, or that can't be told. noReviewer
// says no reviewer is connected.
func (s *Server) waitCause(ctx context.Context, repo string, policy mergerule.Policy, ans mergeAnswer, phase string, noReviewer bool, opener string) string {
	agent := phase == stats.PhaseReviewAgent
	if !agent && phase != stats.PhaseReviewPeople || hostInfo(s.Router, repo) != nil {
		return ""
	}
	if ans.alertsHold && (!agent || noReviewer) { // a connected reviewer reads it anyway
		return causeAlerts
	}
	if agent && noReviewer {
		if n, known := s.approversBesides(ctx, repo, opener, policy.Reviewers); known && n == 0 {
			return causeReviewer
		}
	}
	return ""
}

// causeLink is the button that ends cause in repo.
func causeLink(s *Server, repo, cause string) *uiAction {
	if cause == causeReviewer {
		return &uiAction{Label: "Connect a reviewer", Href: addFor(repo, launcher.RoleReviewer)}
	}
	if l, ok := hostWeb(s.webBase()).PageLink(codehost.PageAlertsOn, repo); ok {
		return &uiAction{Label: l.Text, Href: l.URL}
	}
	return &uiAction{Label: "Open Setup", Href: setupAt(repo)}
}

// heldBy says cause holds p, and fix is the press that ends it.
func (p *overviewPull) heldBy(cause string, fix *uiAction) {
	p.Cause, p.NextHref, p.NextLinkText = cause, fix.Href, fix.Label
	switch cause {
	case causeAlerts:
		p.State, p.Next = "Waits for security alerts", alertsOffText
		p.Needs = "waits until security alerts are on"
	case causeReviewer:
		p.Next, p.Needs = noReviewerNext, "waits for a reviewer, and none is connected"
	}
}

// alertsOffText is why security alerts that are off hold a change.
const alertsOffText = "Security alerts are off on GitHub, so Mergepace can't tell if this change is safe."

// causeAction is the card on p's own page for its Cause: why it waits, what
// ends that, and the buttons that do it.
func (p overviewPull) causeAction(repo string) *taskAction {
	a := &taskAction{Ask: true, Title: sentenceOf("it " + p.Needs), Buttons: []*uiAction{{Label: p.NextLinkText, Href: p.NextHref, Primary: true}}}
	if p.Cause == causeAlerts {
		a.Line = alertsOffText + " Turn them on there, it's free, and it's ready to merge at the next check. If they are on already, Mergepace's app isn't allowed to read them."
		return a
	}
	a.Line = "It was opened under your account, so you can't approve it, and nobody else here can. Connect a reviewer agent, or let small changes merge once tests pass."
	a.Buttons = append(a.Buttons, &uiAction{Label: "Change how careful", Href: mergingAt(repo, "level")})
	return a
}

// needOfCause is the one Needs-you item for the pull requests a Cause holds,
// the most pressing one; nil for none. It stands in for the Setup item: it is
// something to set up once, and no change merges before it.
func (o overview) needOfCause() *setupNeed {
	for _, cause := range []string{causeAlerts, causeReviewer} {
		var refs []string
		n := setupNeed{}
		for _, p := range o.Pulls {
			if p.Cause == cause {
				refs = append(refs, "#"+strconv.Itoa(p.Number))
				n.Href = p.NextHref
			}
		}
		if len(refs) == 0 {
			continue
		}
		who := wording.AndMore(refs[:min(len(refs), 3)], max(len(refs)-3, 0)) + " " + wording.Plural(len(refs), "waits", "wait")
		n.Action, n.Text = "Turn on security alerts", who+", because they are off on GitHub"
		if cause == causeReviewer {
			n.Action, n.Text = "Connect a reviewer", who+" for one, and nobody else here can approve "+wording.Plural(len(refs), "it", "them")
		}
		return &n
	}
	return nil
}

// withoutCauses is lines without those the one item for a Cause says already:
// pull requests wait and no reviewer is connected, and a Cause in o holds each
// of them. lines may be shared, so it is a copy.
func (o overview) withoutCauses(lines []stuckLine) []stuckLine {
	held := map[string]bool{}
	for _, p := range o.Pulls {
		held["PR #"+strconv.Itoa(p.Number)] = p.Cause != ""
	}
	return slices.DeleteFunc(slices.Clone(lines), func(l stuckLine) bool {
		return l.Fix == stuck.NoReviewerFix && len(l.Refs) > 0 && !slices.ContainsFunc(l.Refs, func(ref string) bool { return !held[ref] })
	})
}

// mergedIn says who merges p in mode. Where people do (Hand out work), a
// ready one waits for the person, unless something holds it (held).
func (p *overviewPull) mergedIn(mode, held string) {
	p.PeopleMerge = mode != settings.ModeFull
	if p.Phase != stats.PhaseReady || !p.PeopleMerge || held != "" {
		return
	}
	if mode == settings.ModeWatch {
		p.Next = "Mergepace only watches here: merge it on GitHub."
		return
	}
	p.YouMerge, p.State, p.Needs = true, "Ready for you to merge", "is ready for you to merge"
	p.Next = "People merge here: merge it on GitHub."
}

// soloAsksAgent reports whether a decision of a pull request opened by
// opener, with facts f, under policy (the rules in force) asks a reviewer
// agent in place of 1 person on its risky-files and security-alert lines
// now, as the merge decision does (soloRules: the server's built-in rules,
// nothing saved, and nobody besides opener can approve). Anything that
// can't be read is false: 1 person, as the decision keeps (fail closed).
func (s *Server) soloAsksAgent(ctx context.Context, repo, opener string, policy mergerule.Policy, f mergerule.Facts) bool {
	if !policy.Risky(f) && f.Alerts == 0 {
		return false // reads nothing
	}
	rid := s.readRepoID(ctx, repo)
	if rid.byID && rid.id == "" {
		return false
	}
	lv, err := s.readLevels(ctx, repo, rid)
	if err != nil {
		return false
	}
	_, why := s.soloRules(ctx, repo, rid, lv, policy, f, &prWho{opener: opener})
	return why == soloAgentWhy
}

// floorAllows reports whether the server's minimum (lock.merge), which
// every decision is made with too, allows a pull request with facts f, so
// the repository's own line decides it; true when there is none.
func (s *Server) floorAllows(f mergerule.Facts) bool {
	floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge)
	return !ok || floor.Decide(f).Allowed
}

func people(n int) string {
	if n == 1 {
		return "1 person"
	}
	return fmt.Sprintf("%d people", n)
}

// heldWords is the state of an approved, green pull request that Mergepace
// holds back: "Waits for: <reason>", from the saved reason repo_status
// gives (mergeAnswer.mergeHeld). "" when nothing holds it.
func heldWords(held string) string {
	if held = strings.TrimSpace(held); held == "" {
		return ""
	}
	return "Waits for: " + held
}

// baseName is a pull request's base branch as pages name it.
func baseName(base string) string { return cmpOr(base, "its base branch") }

// conflictPhase is phase, or stateConflict when the head of ans conflicts
// with its base branch and that is what holds it: the code host merges it for
// nobody, and starts no pull request tests on it. What tests or a review
// already asked of the head, a draft and what waits for a person come first.
func conflictPhase(phase string, ans mergeAnswer) string {
	if !ans.conflict {
		return phase
	}
	switch phase {
	case stats.PhaseTests, stats.PhaseNoTests, stats.PhaseReviewAgent, stats.PhaseReady:
		return stateConflict
	}
	return phase
}

// pullStateWords is a pull request's state in the words Today and the
// Rules page both use (#5633), from its phase, the saved reason its merge is
// held ("") and its base branch. Running and failing tests are never one
// word. ok is false for a phase the Rules page words by its own rule line.
func pullStateWords(phase, held, base string) (state string, ok bool) {
	switch phase {
	case stats.PhaseTests, stats.PhaseTestsFailed:
		return overviewLabel[phase], true
	case stateConflict:
		return "Conflicts with " + baseName(base), true
	case stats.PhaseReady:
		if w := heldWords(held); w != "" {
			return w, true
		}
	}
	return "", false
}

// savedAnswer is the decision kept for repo's pull request pr when it is
// about head, the one Today's row is made from, so the Rules page can word
// the same state. It reads nothing from the git host.
func (s *Server) savedAnswer(repo string, pr int, head string) (mergeAnswer, bool) {
	ans, _, ok := s.keptDecision(repo, pr)
	return ans, ok && ans.Head == head
}

// heldReason is why the kept decision for repo's pull request pr (about
// head) is held back from merging, "" when nothing holds it. The reason is
// set on the kept decision only (setMergeHeld), so Today and the Rules page
// both read it here and can't drift.
func (s *Server) heldReason(repo string, pr int, head string) string {
	if k, ok := s.savedAnswer(repo, pr, head); ok {
		return k.mergeHeld
	}
	return ""
}

// overviewNext is the sentence under a pull request: what happens next.
// held is why a ready pull request waits (heldReason); itself is whether
// Mergepace merges here by itself.
func overviewNext(phase string, ans mergeAnswer, held string, itself bool) string {
	switch phase {
	case stats.PhaseReady:
		if w := heldWords(held); w != "" {
			return w
		}
		if itself {
			return "It is ready. Mergepace merges it next."
		}
		return "The agent merges it on its next run, or you can merge it on GitHub now."
	case stats.PhaseReviewAgent:
		return "Tests passed. A reviewer agent reads it next."
	case stats.PhaseReviewPeople:
		return "It needs " + people(ans.Outcome.PeopleNeeded()) + " to approve it on GitHub."
	case stats.PhaseChangesAsked:
		return "The agent fixes what was asked on its next run."
	case stats.PhaseTestsFailed:
		return "The agent fixes the tests on its next run."
	case stateConflict:
		return "It can't merge until " + baseName(ans.base) + " is merged into its branch and the conflict is fixed."
	case stats.PhaseNoTests:
		return setupcheck.NoTestsReason(false) // the caller says where to go (noTestsNext)
	case stats.PhaseDraft:
		return "It is still a draft."
	case stats.PhaseHeld:
		if ans.Needs != "" {
			return ans.Needs
		}
		return "The merge rules hold it."
	}
	return ""
}

// reviewAsk is the first line of what the reviewer asked, as saved with the
// verdict; "" when it isn't known.
func reviewAsk(ans mergeAnswer) string {
	if ans.changesAsked {
		return ans.changesAskedLine
	}
	return ""
}

// noBuilderNext is the sentence under a pull request that waits for a fix
// (tests that fail, changes asked, a conflict) when the dispatcher holds
// the fix for good: no builder is started for it, so it says who acts next
// from the same hold as Needs you (stuck.HeldFix), and not "the agent fixes
// it on its next run" (#6). "" when a builder is on its way.
func noBuilderNext(phase string, holds []dispatch.HeldReason, pr int, now time.Time) string {
	switch phase {
	case stats.PhaseChangesAsked, stats.PhaseTestsFailed, stateConflict:
	default:
		return ""
	}
	for _, h := range holds {
		if h.PR != pr || !noBuilderHold[h.Code] {
			continue
		}
		return stuck.HeldFix(stuck.HeldReason{Why: h.Why, Since: h.Since, Code: string(h.Code), Role: string(h.Role), Task: h.Task,
			PR: "#" + strconv.Itoa(pr), Until: h.Resets}, now)
	}
	return ""
}

// noBuilderHold are the holds after which no builder is started for the
// pull request while they last: some end by themselves (a wait for main or
// for a task), the others when a person acts.
var noBuilderHold = map[dispatch.HoldCode]bool{
	dispatch.HeldOpenQuestion: true, dispatch.HeldSilentFixer: true, dispatch.HeldChangesNotFixed: true,
	dispatch.HeldNoChanges: true, dispatch.HeldSendBackRounds: true, dispatch.HeldReviewRounds: true,
	dispatch.HeldPersonPushes: true, dispatch.HeldForPerson: true, dispatch.HeldNeedsPerson: true, dispatch.HeldWaitsForMain: true,
	dispatch.HeldWaitsForTask: true, dispatch.HeldNotOwned: true,
}

// allowAsked says some pull request that waits for people waits for a
// person to allow its task (overviewPull.AllowTask).
func (o overview) allowAsked() bool {
	for _, p := range o.ForYou {
		if p.AllowTask != "" {
			return true
		}
	}
	return false
}

// needsPersonFact starts the facts of a pull request that waits for a
// person to allow its task.
const needsPersonFact = "It changes agent rules, .mergepace.yml or CI, and no person allowed its task."

// needsPersonNoTaskFact starts the facts of an agent's pull request that
// changes those files and names no task Mergepace can find (#4823).
const needsPersonNoTaskFact = "It changes agent rules, .mergepace.yml or CI, and names no task Mergepace can find, so there is nothing to allow."

// needsPersonShown is how many of those files a row names, as many as the
// check's reason names (mergerule's maxOutsideShown); the rest are counted.
const needsPersonShown = 10

// needsPersonFilesText is " Files: a, b and 2 more." for the files that
// make a pull request wait for a person, so they are known before someone
// presses Allow (#4708); "" when the list is empty (it was cut short).
func needsPersonFilesText(files []string) string {
	if len(files) == 0 {
		return ""
	}
	shown, more := files, ""
	if len(shown) > needsPersonShown {
		more = fmt.Sprintf(" and %d more", len(shown)-needsPersonShown)
		shown = shown[:needsPersonShown]
	}
	return " Files: " + strings.Join(shown, ", ") + more + "."
}

// overviewFacts says what is known about a pull request that waits for
// people, from the facts its decision was made from.
func overviewFacts(ph stats.PhaseResult, ans mergeAnswer) string {
	var parts []string
	switch ph.LineKind {
	case stats.LineRisky:
		parts = append(parts, "It changes files the rules watch closely.")
	case stats.LineAlert:
		if ans.facts.Alerts < 0 {
			parts = append(parts, "Mergepace can't read the repository's security alerts, so it goes on as if one were open.")
			break
		}
		parts = append(parts, "The repository has open security alerts.")
	}
	var done []string
	if ans.facts.CIState == "passing" {
		done = append(done, "Tests pass")
	}
	if n := ans.facts.ReviewerCount(); n > 0 {
		who := "the reviewer agent"
		if n > 1 {
			who = fmt.Sprintf("%d reviewer agents", n)
		}
		done = append(done, who+" approved")
	}
	switch len(done) {
	case 1:
		parts = append(parts, done[0]+".")
	case 2:
		parts = append(parts, done[0]+" and "+done[1]+".")
	}
	return strings.Join(parts, " ")
}

// markShort sets Short on each pull request in o.ForYou (and o.Pulls) that
// needs more people than can approve it (design, "One-person
// repositories"). The count of people who can approve is cached
// (approverLogins); when it isn't known nothing is marked, never a guess.
func (s *Server) markShort(ctx context.Context, repo string, o *overview) {
	if len(o.ForYou) == 0 {
		return
	}
	policy, _ := s.policyChecked(ctx, repo)
	short := map[int]int{}
	for _, p := range o.ForYou {
		if n, ok := s.approversBesides(ctx, repo, p.Opener, policy.Reviewers); ok && n < p.People {
			short[p.Number] = n
		}
	}
	for _, list := range [][]overviewPull{o.ForYou, o.Pulls} {
		for i := range list {
			if n, ok := short[list[i].Number]; ok {
				list[i].Short, list[i].Can = true, n
			}
		}
	}
}

// overviewCard is the card at the top of the Overview: the status comes from
// the worst item (design, "Overview").
type overviewCard struct {
	// Tone is "ok", "warn" or "bad".
	Tone, Title, Text string
	Link, LinkText    string
	// Action is the card's one button (ActionHref its address), as the
	// Today mockups draw each state; empty when the card has none.
	Action, ActionHref string
	// Press is the button of a card whose press does it there ("Resume"),
	// in place of Action.
	Press *ui.Action
	// Instead: a state card that stands in for "N things need you".
	Instead bool
	// Facts says the card's text is the facts line the page builds from the
	// agents working now (liveData.AnswerText): factsNeeds after "N things
	// need you", factsYes after "Nothing needs you".
	Facts string
	// Change is where the agents' limits are set ("Change on Agents"),
	// shown after the answer; empty when there is nothing to change.
	Change string
	// Brake: the card is about merging waiting, and shows the brake line
	// in its body (the page's "merge-brake" paragraph moves into it).
	Brake bool
}

// overviewIn is what overviewStatus decides from.
type overviewIn struct {
	Over    overview
	Waiting int // things that wait for a person, setup included
	// NoTasks says none are open at all. The time to merge isn't here: the
	// Overview shows it once, in "Last N days", from the Report's numbers
	// for that period (#3223).
	NoTasks bool
	// Host is the repository's own host when it isn't the main one, and
	// BuiltinOn that Mergepace's own task list is on: with no tasks, the
	// card says how to add one there, never on the main host.
	Host      *codehost.Info
	BuiltinOn bool
	// Change is the link to where the agents' limits are set.
	Change string
	Repo   string
	Web    string
	// NoDatabase: this server can't reach its database now; AgentsOff:
	// agents can't get tasks from this server at all (no agent access
	// set up). Both are the whole server's, so they come before the
	// repository's own states.
	NoDatabase bool
	AgentsOff  bool
	// Paused is the repository's pause in force (nil: not paused). It is
	// the answer before any sentence about tasks or merging (#1814).
	Paused *settings.Pause
}

// What the status card says for the whole server (design, Overview
// mockup: no_database, agents_off), and for a repository Mergepace was
// removed from (#270: the removed page's words).
const (
	noDatabaseTitle = "Mergepace can't reach its database"
	noDatabaseText  = "It keeps working from memory and tries again every minute. Until it's back, changes to settings are lost on restart, and approvals through Mergepace don't count. Whoever runs this server can check its logs."
	agentsOffTitle  = "Agents can't get tasks from this server yet"
	agentsOffText   = "Whoever runs it needs to turn on agent access (the MERGEPACE_TOKEN_KEY setting)."
	agentsOffLink   = "https://github.com/mergepace/mergepace/blob/main/docs/hosting.md"
	removedTitle    = "Mergepace was removed from this repository"
)

// What follows the answer (liveData.AnswerText).
const (
	factsNeeds = "needs"
	factsYes   = "yes"
)

// removedStatus is the status card of a repository Mergepace was removed
// from, with the link to add it back (install, "" when not known).
func removedStatus(install string) overviewCard {
	c := overviewCard{Tone: "bad", Title: removedTitle, Text: "Someone uninstalled it on " + hostName + ", or took this repository out of its list. Agents can't get tasks here until it's added back. " +
		"Once it's uninstalled from every repository of this account or organization, Mergepace deletes what it keeps 30 days later, unless it's added back."}
	if install != "" {
		c.Link, c.LinkText = install, "Add it back on "+hostName+" ↗"
	}
	return c
}

// overviewStatus is the answer card ("Is everything OK?"): the whole
// server's problems first (its database out of reach, then agents unable to
// get tasks from it), then tests failing on main, then how many things need
// a person; "Yes." only when nothing does and tests pass.
func overviewStatus(in overviewIn) overviewCard {
	if in.NoDatabase {
		return overviewCard{Tone: "bad", Title: noDatabaseTitle, Text: noDatabaseText}
	}
	if in.AgentsOff {
		return overviewCard{Tone: "warn", Title: agentsOffTitle, Text: agentsOffText, Link: agentsOffLink, LinkText: "How ↗"}
	}
	if in.Paused != nil {
		return pausedCard(in.Paused)
	}
	if m := in.Over.MainRed; m != nil {
		w := mainFailingWords(m.Failing)
		text := "Mergepace stopped merging here: only the fix for main may merge. Agents keep working; merges wait for the fix. When " + w.passes + " again, this turns green and merging starts again by itself."
		if !m.Since.IsZero() {
			since := "Since " + whenText(m.Since) // with its day: main can stay red for days
			if m.PR > 0 {
				since += fmt.Sprintf(", after #%d merged", m.PR)
			}
			text = since + ". " + text
		}
		c := overviewCard{Tone: "bad", Title: w.What + " on main", Text: text}
		if m.RunLink != "" {
			c.Link, c.LinkText = m.RunLink, "See the failing run ↗"
		}
		return c
	}
	// The answer is built from Needs you (design, "Patterns for every
	// page", 1): while anything needs you it says how many, never "Yes".
	// A pull request nobody can approve is one of them, with how to fix it
	// in the list below.
	if in.Waiting > 0 {
		return needsYouCard(in.Waiting, in.Change)
	}
	if in.NoTasks && in.Host != nil {
		return noTasksElsewhere(in)
	}
	if in.NoTasks {
		return overviewCard{Tone: "ok", Title: "No tasks yet",
			Text: "Agents take open issues labelled " + cmp.Or(in.Over.Label, "agent-ready") + ". Add that label to an issue on GitHub, and it shows up here within a minute.",
			Link: in.Web + "/" + in.Repo + "/issues", LinkText: "Open issues on GitHub ↗"}
	}
	return overviewCard{Tone: "ok", Title: "Nothing needs you", Facts: factsYes, Change: in.Change}
}

// pausedCard is the status card of a paused repository: what is stopped
// first, so a newcomer never waits for tasks that can't start. Resume is
// the pause banner's button, shown under it.
func pausedCard(p *settings.Pause) overviewCard {
	end := "you resume"
	if !p.Until.IsZero() {
		end = whenText(p.Until)
	}
	return overviewCard{Tone: "warn", Title: "Paused until " + end + ". Nothing starts and nothing merges."}
}

// noTasksElsewhere is the empty Today for a repository on another host: its
// issues aren't read there, so it says how to add a task where they are read.
func noTasksElsewhere(in overviewIn) overviewCard {
	if in.BuiltinOn {
		return overviewCard{Tone: "ok", Title: "No tasks yet",
			Text: "Agents get work from Mergepace's own list. Add a task there, and it shows up here within a minute.",
			Link: "/r/" + in.Repo + "/tasks", LinkText: "Add a task"}
	}
	return overviewCard{Tone: "ok", Title: "No tasks yet",
		Text: "No task source is on for this repository. Turn one on, and its tasks show up here within a minute.",
		Link: "/r/" + in.Repo + "/tasks", LinkText: "Turn on a task source"}
}

// needsYouCard is the answer card while n things wait for a person.
func needsYouCard(n int, change string) overviewCard {
	t := "1 thing needs you"
	if n > 1 {
		t = fmt.Sprintf("%d things need you", n)
	}
	return overviewCard{Tone: "warn", Title: t, Facts: factsNeeds, Change: change}
}

// canText says who can approve, for a pull request that needs more people
// than can.
func canText(n int) string {
	switch n {
	case 0:
		return "no one can approve here"
	case 1:
		return "only 1 other person can approve here"
	}
	return fmt.Sprintf("only %d other people can approve here", n)
}

// The Overview's live cards (what's stuck, who works, what waits) are
// Today's page snapshot (pagesnap.go): a request reads the last computed
// cards at once, and one background read at a time per repository brings
// them up to date (#2773). Before this, every /live took as long as the
// slowest read (7 s on a busy repository). Each read's cards are saved in
// the database too (#4704), so a copy with none in memory (after a deploy,
// or another copy) answers the first visit from them at once. What depends
// on who looks is never saved: liveForViewer adds it on every answer.
const (
	// liveFresh is how long computed cards are current: a request inside
	// it starts no read, unless an event marked them stale (liveStale). The
	// page asks again only when an event changed something, and every
	// minute as a backstop (#3503), so a quiet repository is read rarely.
	liveFresh = 5 * time.Minute
	// liveMaxAge is how old cards may be before an action's answer
	// (liveWaitFor) waits for a new read; /live never waits (#4692).
	liveMaxAge = 10 * time.Minute
	// liveTimeout is how long one read may take.
	liveTimeout = 30 * time.Second
	// liveMaxRepos caps the repositories kept (the least recently asked
	// for go first), so memory stays bounded however many are open.
	liveMaxRepos = snapMaxRepos
	// liveCoalesce is the least time between two reads that events start
	// for a repository whose pages listen: a burst of events makes one
	// read, and its cards go to every open tab.
	liveCoalesce = 10 * time.Second
)

// liveJobName names the cards' due-work job and its saved rows.
const liveJobName = "live-cards"

// Today's cards in memory: one slot per repository, the cache of them, and
// the cards as last read.
type (
	liveSlot   = snapSlot[liveData]
	liveCache  = snapCache[liveData]
	liveResult = snapResult[liveData]
)

// todaySnap is Today's page snapshot.
var todaySnap = &snapPage[liveData]{
	page:     "today",
	job:      liveJobName,
	fresh:    liveFresh,
	maxAge:   liveMaxAge,
	timeout:  liveTimeout,
	coalesce: liveCoalesce,
	cache:    func(s *Server) *liveCache { return &s.live },
	read: func(s *Server, ctx context.Context, repo string) (liveData, bool) {
		// The cards show the router's last snapshot at once after a
		// webhook, its fresh read running behind (route.ShowLast); the
		// streams hear when it is in (watchEvents). Decisions made on the
		// way (merge answers) read on their own contexts and still wait.
		at := s.Now()
		d, unreadable := s.computeLive(route.ShowLast(ctx), repo)
		if !unreadable {
			publishLive(ctx, s, repo, at, d)
		}
		return d, unreadable
	},
	// A read that couldn't read the repository, hit the limit or failed on
	// the way would replace good cards with an error the next copy shows
	// as current.
	keep:   func(d liveData) bool { return d.Err == "" && !d.Limited && !d.PullsUnread },
	encode: encodeLive,
	decode: decodeLive,
	// Cards saved before a deploy that only added fields (#878).
	decodeOlder: decodeOlderLive,
}

// livePeek starts a read of repo's cards when the last is older than
// liveFresh and none runs, and returns the last cards (has: there are
// any), their age and the channel that closes when the read in flight ends.
// A read it starts is the installation's: livePeekFor reads for a viewer.
func (s *Server) livePeek(repo string) (res liveResult, has bool, age time.Duration, wait chan struct{}) {
	return todaySnap.peekFor(s, nil, repo)
}

// livePeekFor is livePeek for the viewer of r (snapPage.peekFor).
func (s *Server) livePeekFor(r *http.Request, repo string) (res liveResult, has bool, age time.Duration, wait chan struct{}) {
	return todaySnap.peekFor(s, r, repo)
}

// liveStale marks repo's cards as out of date (snapPage.stale): held says
// the streams are told when the new cards are in.
func (s *Server) liveStale(repo string) (held bool) { return todaySnap.stale(s, repo) }

// registerLiveJob registers the cards' job on the scheduler, once.
func (s *Server) registerLiveJob() { todaySnap.registerJob(s) }

// liveJobRun is one run of the cards' job for repo (snapPage.jobRun).
func (s *Server) liveJobRun(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	return todaySnap.jobRun(s, ctx, repo, now)
}

// liveSave keeps a read's cards in the database for the next copy, when
// the read went through (todaySnap.keep).
func (s *Server) liveSave(repo string, d liveData, unreadable bool, at time.Time) {
	todaySnap.save(s, repo, d, unreadable, at)
}

// liveEntryFor is repo's cards for /live: the last computed ones at once,
// however old, and never waits (#4692; snapPage.entryFor). ok is false
// while there are no cards yet: the caller answers with a loading row.
func (s *Server) liveEntryFor(r *http.Request, repo string) (e liveResult, ok bool) {
	res, has := todaySnap.entryOlderFor(s, r, repo)
	res.d.Updated = savedUpdated(res)
	return res, has
}

// liveWaitFor is the cards for an action's answer: like liveEntryFor, but
// when there are none or they are older than liveMaxAge it waits (as long as
// ctx allows) for the read in flight, so what an action shows is checked
// when it runs. ok is false when there are none.
func (s *Server) liveWaitFor(ctx context.Context, r *http.Request, repo string) (e liveResult, ok bool) {
	return todaySnap.waitFor(s, ctx, r, repo)
}

// liveFirstPaint is the cards for the page itself: the last computed ones,
// for this viewer, without waiting; nil when there are none (a read starts)
// or the repository can't be read (the live part says so). The limit
// banner is left out: /live puts it in its own place, and the page has one.
func (s *Server) liveFirstPaint(r *http.Request, repo string) *liveData {
	res, has := todaySnap.entryOlderFor(s, r, repo)
	if !has || res.unreadable {
		return nil
	}
	d := res.d
	d.Updated = savedUpdated(res)
	d.Limit = ""
	s.liveForViewer(r.Context(), r, &d)
	return &d
}

// LiveCardStore keeps each repository's Today cards and when they were
// read. data is opaque to the store. PageSnapStore keeps every page's.
type LiveCardStore interface {
	SaveLiveCards(ctx context.Context, repo string, data []byte, readAt time.Time) error
	LiveCards(ctx context.Context, repo string) (data []byte, readAt time.Time, found bool, err error)
}

// KeepLiveCards keeps Today's cards in st as well as in memory. Set it
// before the server answers. KeepPageSnaps keeps every page's.
func (s *Server) KeepLiveCards(st LiveCardStore) { s.live.Store = liveCardsSnaps{st} }

// liveCardsSnaps is a LiveCardStore as Today's PageSnapStore.
type liveCardsSnaps struct{ st LiveCardStore }

func (l liveCardsSnaps) SavePageSnap(ctx context.Context, repo, _ string, data []byte, readAt time.Time) error {
	return l.st.SaveLiveCards(ctx, repo, data, readAt)
}

func (l liveCardsSnaps) PageSnap(ctx context.Context, repo, _ string) ([]byte, time.Time, bool, error) {
	return l.st.LiveCards(ctx, repo)
}

// MemoryLiveCards is a MemoryPageSnaps, which also keeps Today's cards as
// a LiveCardStore.
type MemoryLiveCards = MemoryPageSnaps

// SaveLiveCards saves Today's cards (SavePageSnap).
func (m *MemoryPageSnaps) SaveLiveCards(ctx context.Context, repo string, data []byte, readAt time.Time) error {
	return m.SavePageSnap(ctx, repo, todaySnap.page, data, readAt)
}

// LiveCards is Today's saved cards (PageSnap).
func (m *MemoryPageSnaps) LiveCards(ctx context.Context, repo string) ([]byte, time.Time, bool, error) {
	return m.PageSnap(ctx, repo, todaySnap.page)
}

// WaitLiveReads waits for the cards' reads in flight, and their saves, to
// end (the simulation waits for them between two rounds).
func (s *Server) WaitLiveReads() { s.live.WG.Wait() }

// liveVersion is the version of Today's saved cards. Raise it when a field
// of liveData (or of a type in it) keeps its name and type but means
// something else now: cards saved with another version are never shown. A
// field added, removed, renamed or given another type needs nothing.
const liveVersion = 1

// liveGrown encodes and decodes the saved cards (snap.Grown). It names the
// fields computeLive never sets: they are the viewer's, added on every
// answer (liveForViewer), or say how the cards are shown.
var liveGrown = snap.NewGrown[savedLive](liveVersion,
	"D.Updated", "D.Older", "D.CanUseFiles", "D.Seen", "D.CanAllow", "D.CanHandOut", "D.CanRunAgain", "D.CanAnswer",
	"D.CanStartBuilder", "D.CanStartAgain", "D.CanResume", "D.Resumed", "D.AllowNote", "D.State", "D.TurnOn", "D.Paused", "D.RepoAsk", "D.FilesOffer",
	"D.RunsAs", "D.FlakyClose", "D.APILimit", "D.Rotation", "D.TestFiles", "D.RiskyNew", "D.Recovery", "D.TokenReport",
	"D.Joined", "D.Triage", "D.Waive", "D.Findings", "D.Looser", "D.Skills", "D.Refused", "D.Unread", "D.Proposals", "D.Since")

// liveShape names the shape of the saved cards.
var liveShape = liveGrown.Shape()

// savedLive is the encoded form of liveData: gob keeps every exported
// field (also those JSON leaves out), but not a nil pointer in a slice, so
// the estimates go as values with a mark for the missing ones.
type savedLive struct {
	D         liveData
	Estimates []route.Estimate
	HasEst    []bool
}

// encodeLive encodes d for the database.
func encodeLive(d liveData) ([]byte, error) {
	sv := savedLive{D: d}
	if d.Estimates != nil {
		sv.Estimates, sv.HasEst = make([]route.Estimate, len(d.Estimates)), make([]bool, len(d.Estimates))
		for i, e := range d.Estimates {
			if e != nil {
				sv.Estimates[i], sv.HasEst[i] = *e, true
			}
		}
	}
	sv.D.Estimates = nil
	return liveGrown.Encode(sv)
}

// decodeLive is encodeLive's cards back.
func decodeLive(data []byte) (liveData, error) {
	sv, err := liveGrown.Decode(data)
	if err != nil {
		return liveData{}, err
	}
	return sv.cards(), nil
}

// decodeOlderLive is the cards back that code with fewer fields saved,
// marked Older.
func decodeOlderLive(data []byte) (liveData, error) {
	sv, err := liveGrown.DecodeOlder(data)
	if err != nil {
		return liveData{}, err
	}
	d := sv.cards()
	d.Older = true
	return d, nil
}

// cards is the cards sv was made from.
func (sv savedLive) cards() liveData {
	d := sv.D
	if sv.HasEst != nil {
		d.Estimates = make([]*route.Estimate, len(sv.HasEst))
		for i, ok := range sv.HasEst {
			if ok && i < len(sv.Estimates) {
				e := sv.Estimates[i]
				d.Estimates[i] = &e
			}
		}
	}
	return d
}

// noTestsCovered reports whether "Needs no tests" counts f's tests as
// passing under p: the decision then differs from the one without the
// list, as it says so in its words.
func noTestsCovered(p mergerule.Policy, f mergerule.Facts) bool {
	if len(p.NeedsNoTests) == 0 {
		return false
	}
	without := p
	without.NeedsNoTests = nil
	return p.Decide(f).Why != without.Decide(f).Why
}

// noTestsRulesLink opens "Needs no tests" on Merging.
func noTestsRulesLink(repo string) string {
	return mergingAt(repo, "notests")
}

// noTestsNext is the sentence under a pull request no check ran on, with
// its link: before 15 minutes it says tests may still start, after that it
// is setupcheck.NoTestsReason, the one wording every screen uses (#3920).
func noTestsNext(ctx context.Context, s *Server, repo string, f mergerule.Facts) (text, href, linkText string) {
	if f.HeadAge > 0 && f.HeadAge < mergerule.NoTestsAfter {
		return "No tests have started yet. Mergepace waits 15 minutes after a push before it says none ran.", "", ""
	}
	if !noTestsOffered(ctx, s, panelSpot{repo: repo}) {
		return setupcheck.NoTestsReason(false), "", ""
	}
	return setupcheck.NoTestsReason(true), noTestsRulesLink(repo), setupcheck.NoTestsLinkText
}

// noTestsHeld is the reason the merge rules check adds to a held pull
// request no tests ran on ("" when it doesn't apply): it is not allowed,
// no check ran on its head for 15 minutes, the repository has seen no tests
// lately, and "Needs no tests" doesn't cover it.
func (s *Server) noTestsHeld(ctx context.Context, repo string, p mergerule.Policy, f mergerule.Facts, now time.Time) string {
	if f.CIState != github.ChecksNone || f.HeadAge < mergerule.NoTestsAfter || noTestsCovered(p, f) || s.testsSeen(repo, now) {
		return ""
	}
	return setupcheck.NoTestsReason(noTestsOffered(ctx, s, panelSpot{repo: repo}))
}

// Try the app's rows in Needs you (docs/design/kinds/tryit.md, "When it
// can't try"; #1524), from what is saved only:
//   - a pull request a needed Try the app holds because it couldn't start
//     the app: why, with the buttons every needed kind has (connect an
//     agent, or approve as a person);
//   - after CouldntRow pull requests in a row it couldn't try, one row for
//     the repository. The kind never turns itself off.

// couldntTryNeed is, on a pull request's row, the needed kinds that hold
// its head because their reviewer couldn't try it, and the newest reason.
// Why is the run's own words: outside text, shown quoted.
type couldntTryNeed struct {
	Kinds []string
	Head  string
	Why   string
}

// couldntTryNeedOf is ans's couldntTryNeed, or nil: only when needed kinds
// hold its head (kindsHeld, readable) and each of them that waits couldn't
// try that head. A kind that asked for changes, or waits for its first
// review, is the other rows' to say.
func couldntTryNeedOf(ans mergeAnswer) *couldntTryNeed {
	if !ans.kindsHeld || ans.kindsUnread {
		return nil
	}
	waiting := approvals.Waiting(ans.kindLines)
	if len(waiting) == 0 {
		return nil
	}
	n := &couldntTryNeed{Head: ans.Head}
	var newest time.Time
	for _, k := range waiting {
		r, ok := approvals.CouldntTryOf(ans.kindAsks, k)
		if !ok {
			return nil
		}
		n.Kinds = append(n.Kinds, strings.TrimSpace(k))
		if r.At.After(newest) {
			newest, n.Why = r.At, r.Findings
		}
	}
	return n
}

// couldntTryStreak is the repository's row after CouldntRow pull requests
// in a row Try the app couldn't try: those pull requests, newest first,
// and the newest one's reason (outside text).
type couldntTryStreak struct {
	PRs []int
	Why string
}

// couldntTryWindow is how far back the Try the app starts are read for the
// row.
const couldntTryWindow = 14 * 24 * time.Hour

// couldntTryStreakFor reads repo's Try the app starts of the last
// couldntTryWindow, newest first, and for at most CouldntRow+1 pull
// requests what was saved for them, only while Try the app is on: nil unless its newest CouldntRow pull
// requests are each one it couldn't try. Anything that can't be read shows
// no row.
func couldntTryStreakFor(ctx context.Context, s *Server, repo string) *couldntTryStreak {
	if s.Launch.Store == nil || s.Approvals == nil {
		return nil
	}
	kinds, err := kindReadsOf(ctx, s, repo).kinds(repo)
	if err != nil || !slices.ContainsFunc(kinds, func(k reviewkinds.Kind) bool { return reviewkinds.IsTryIt(k.Name) }) {
		return nil // off: nothing read
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-couldntTryWindow))
	if err != nil {
		return nil
	}
	slices.SortStableFunc(starts, func(a, b launcher.Start) int { return b.At.Compare(a.At) }) // newest first
	var tries []reviewkinds.Tried
	for _, st := range starts {
		if st.Role == launcher.RoleReviewer && reviewkinds.IsTryIt(st.Kind) && st.PR > 0 {
			tries = append(tries, reviewkinds.Tried{PR: st.PR, Head: st.Head})
		}
	}
	var why string
	prs := reviewkinds.CouldntInARow(tries, func(pr int, head string) bool {
		asks, err := s.Approvals.Requests(ctx, repo, pr)
		if err != nil {
			return false
		}
		r, ok := approvals.NewestCouldntTry(asks, reviewkinds.TryItName)
		if ok && why == "" {
			why = r.Findings
		}
		return ok && strings.EqualFold(r.SHA, head)
	})
	if len(prs) < reviewkinds.CouldntRow {
		return nil
	}
	return &couldntTryStreak{PRs: prs, Why: why}
}

// decideTurn fills in whose turn it is (internal/whoseturn decides, once for
// every page). noBuilder says no builder is due to start on it.
func (p *overviewPull) decideTurn(phase, held string, ans mergeAnswer, noBuilder bool, host string) {
	p.Unclaimed = phase == stats.PhaseReady && isUnclaimedWhy(held)
	p.Turn = whoseturn.Decide(whoseturn.Facts{Phase: phase, Unclaimed: p.Unclaimed, YouMerge: p.YouMerge, ByAgent: ans.byAgent,
		AgentComing: ans.byAgent && noBuilder, Asked: reviewAsk(ans), Host: host, GaveUp: &whoseturn.GaveUp{Title: "#" + strconv.Itoa(p.Number)}})
	if p.Turn.Who == whoseturn.Author {
		p.Next = p.Turn.Words // not "the agent fixes it": none is coming
	}
}
