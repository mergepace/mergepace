package web

// The first run (docs/design/app, "Screens › First run"; mockup
// FirstRun.dc.html; #193): four screens with a progress bar, then Today.
//
//  1. Repository: pick the repository agents work in (with the flow
//     picture). With none yet it installs Mergepace on GitHub, whose Setup
//     URL comes back to GET /installed; with one it is skipped, as
//     Mergepace already knows it.
//  2. First agent: one line to copy. The screen asks again every few
//     seconds and moves on by itself once the agent connects.
//  3. How careful: Careful, Balanced or Fast, the same three cards and
//     the same pick as Rules (levelChoices). A pick posts the one pick
//     every answer takes (saveAnswer, page=first): one that makes nothing
//     looser saves at once, one that does asks on the step first.
//  4. Tour: a card for each tab (repoTabs), then "Go to Today".
//
// Someone whose agents already open pull requests needs no agent here (#1565):
// step 2's second choice opens one screen in place of 2 and 3 (stepLand). It
// asks how careful to be, turns landing by label on (#1564), sets the mode to
// Full, all in one save after the "Looser:" lines, and ends on Today.
//
// A repository new to Mergepace starts in Watch only: its installation event
// saves that mode (startNewRepos), or seeing it installed here first does
// (startWatching), when it has no saved settings and no events (trust design,
// section 1).
//
// Steps 1 and 2 come from facts Mergepace already holds (the person's
// repositories, the events log, the saved access keys), so nothing is
// stored for them; steps 3 and 4 are screens the person moves through
// (GET /start?repo=…&step=careful|tour). The first run is done once an
// agent took a first task (or, in Watch only, once Mergepace recorded whom
// it would have given one): done, it stays done (labelTried.finished, and
// Noted.FirstRunDone for every server copy). Until one of the person's
// repositories is done All repositories shows it (firstRunDoneInAny), and
// Setup shows it at any time. Each fact is recorded once as
// an onboarding_step event, for the Report's time to first merge.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	landlabel "github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The first run's steps, in order (firstStep.ID, and ?step= on /start).
const (
	stepRepo    = "repo"
	stepAgent   = "agent"
	stepCareful = "careful"
	stepTour    = "tour" // the last screen, "Turn it on" (the address keeps its old name)
	// stepLand stands in for the agent and How careful; it is no step of its
	// own on the progress bar.
	stepLand = "land"
)

// firstSteps are the steps' IDs and their names on the progress bar.
var firstSteps = []struct{ id, label string }{
	{stepRepo, "Repository"}, {stepAgent, "First agent"}, {stepCareful, "How careful"}, {stepTour, "Turn on"},
}

// firstRunPage is the form field a pick on the first run sends (page=first):
// saveAnswer then goes on to the tour, or asks on the step first
// (firstRunAnswer).
const firstRunPage = "first"

// firstRunHref is the first run's screen step for repo.
func firstRunHref(repo, step string) string {
	return "/start?repo=" + url.QueryEscape(repo) + "&step=" + step
}

// The three ways step 2 asks about, as the address says which was picked
// (?way=): nothing is saved by the pick.
const (
	wayOwn   = "own"   // agents already open pull requests: nothing to connect
	wayTasks = "tasks" // Mergepace gives them tasks: connect one agent
	wayNone  = "none"  // no coding agent yet: the guide
)

// firstWay is the pick ?way= names, or "" for none or anything else.
func firstWay(v string) string {
	switch v {
	case wayOwn, wayTasks, wayNone:
		return v
	}
	return ""
}

// firstWays is step 2's question: how the person's agents work today.
func firstWays(fr *firstRun) {
	fr.Poll = 0 // nothing is waited for until the person picks
	fr.Title = "How do your agents work today?"
	fr.Line = "Pick the one that fits. Nothing is saved, and you can come back and change it."
	fr.Ways = &uiChoices{Name: "way", Label: "How your agents work today", Items: []uiChoice{
		{Value: wayOwn, Title: "They already open pull requests", Line: "Mergepace merges the good ones. Nothing to connect."},
		{Value: wayTasks, Title: "I want Mergepace to give them tasks", Line: "Connect one agent.", On: true},
		{Value: wayNone, Title: "I don't have a coding agent yet", Line: "See how to get one."},
	}}
	fr.Guide = firstRunGuide
}

// firstRunGuide is the guide's page for the first run.
const firstRunGuide = "/docs/getting-started"

// How often the page checks again while it waits: for the organization's
// owner to accept the install, and for the agent to connect.
const (
	firstRunPollOwner = 30 * time.Second
	firstRunPollAgent = 5 * time.Second
)

// firstRunHeadFresh is how long the default branch's head read behind
// .mergepace.yml (repoAlertsFor) is reused after a push may have moved it.
const firstRunHeadFresh = 10 * time.Second

// labelRetry is how long labelFromFile waits before trying a repository
// again after creating its label failed; labelTriedMax bounds the
// repositories remembered.
const (
	labelRetry    = time.Minute
	labelTriedMax = 10000
	// labelMade is how long a label just made counts as there while
	// Setup's row catches up (its own check runs every 15 minutes).
	labelMade = 20 * time.Minute
)

// installedForgetEvery is how often GET /installed may make the GitHub App
// forget an installation's cache, over all visits (a reload storm can't
// make it read every installation's token again).
const installedForgetEvery = 10 * time.Second

// firstPickMax bounds the repositories step 1 offers to pick from.
const firstPickMax = 20

// firstRun is the first run as one person sees it.
type firstRun struct {
	// Repo is the repository it is about; "" before one is installed.
	Repo  string
	Steps []firstStep
	// Track is the progress bar (the shared step track).
	Track ui.StepTrack
	// Done: an agent took a first task (or would have, in Watch only).
	Done bool
	// Left is the steps still left on the Setup tab (setupTab, the number
	// every page shows), read once it is done: Setup's "every step is
	// done" fold shows only when it is 0 (#3536).
	Left int
	// Notice is the line at the top ("Mergepace is installed on …").
	Notice string
	// Waiting: the organization's owner must accept the install first.
	// Had marks the repositories the person had when they asked
	// (repoMarks), so the check can name the one that is new; with more
	// than firstHadMax, Had is "" and Have counts them instead.
	Waiting bool
	Had     string
	Have    int
	Many    bool
	// StopHref is where "Stop waiting" posts, when the wait is saved
	// with the person (savedWait); "" when it lasts in this tab only.
	StopHref string
	// Poll is how many seconds until the page checks again; 0: it
	// doesn't.
	Poll int
	// Open is the screen shown (a step's ID); "" once done and none was
	// asked for.
	Open string
	// Page: the first run is the page itself, so its title is the page's
	// h1; false where the page has its own (Setup, All repositories).
	Page bool
	// Quiet: the page's one filled button is someone else's (Setup's next
	// step), so the screen's buttons are outlined.
	Quiet bool
	// Title and Line head the screen shown.
	Title, Line string

	// Step 1: Pick is the repositories to pick from; Install the address
	// that installs Mergepace on GitHub ("" when it can't be offered).
	Pick    *uiChoices
	Install string
	// Step 2: Line to copy, the agent that connected ("" while waiting),
	// the next screen, the guide and step 1 (another repository).
	Copy, Agent, NextHref, Guide, PickHref string
	// Way is the pick at step 2 ("" before one; see firstWay). Ways is the
	// question, and WaysHref the way back to it.
	Way, WaysHref string
	Ways          *uiChoices
	// LandHref is step 2's second choice, and Land its screen.
	LandHref string
	Land     *firstLand
	// AskAdmin is step 2 for someone who can't change the repository's
	// settings: the request to send to an admin. nil for those who can.
	AskAdmin *setupLink
	// Step 3.
	Careful *firstCareful
	// Step 4: "Turn it on" (firstOn).
	On *firstOn

	// What Setup's steps read (setFlow): the agent connected, the task
	// label is there (or a task was taken), a first task was taken.
	AgentDone, TasksOn, Took bool

	// Join is the one question after installing, before the steps: which
	// workspace the code account joins (#756); nil when it isn't asked.
	Join *joinAsk
}

// ask puts the question q, titled title, on the screen in place of the
// step's own, and stops the screen's checks, which would take it away.
func (fr *firstRun) ask(q *joinAsk, title string) {
	fr.Join, fr.Title, fr.Poll, fr.Quiet = q, title, 0, false
	fr.Line = "A workspace holds your team's repositories, people and rules. Mergepace made a new one for this account; pick where it goes."
}

// firstStep is one step of the first run.
type firstStep struct {
	ID, Title string
	N         int
	Done      bool
	// Now: the step shown (only one is).
	Now bool
}

// StepNo is the number of the screen shown, for "Step 2 of 4".
func (fr *firstRun) StepNo() int {
	for _, st := range fr.Steps {
		if st.Now {
			return st.N
		}
	}
	return len(fr.Steps)
}

// PartHref is the address the page checks while it waits.
func (fr *firstRun) PartHref() string {
	if fr.Waiting {
		if fr.Many {
			return "/start/part?waiting=1&have=" + strconv.Itoa(fr.Have)
		}
		return "/start/part?waiting=1&had=" + fr.Had // marks: hex and commas only
	}
	u := "/start/part?repo=" + url.QueryEscape(fr.Repo) + "&open=" + fr.Open
	if fr.Way != "" {
		u += "&way=" + fr.Way
	}
	if !fr.Page {
		u += "&inpage=1"
	}
	if fr.Quiet {
		u += "&quiet=1"
	}
	return u
}

// firstCarryLine is said on the Careful step while an approval counts after
// main is merged in (a new repository starts so, #1319), with where to turn
// it off.
const firstCarryLine = "An approval counts after main is merged in. Turn it off in Merging › Whose approval counts."

// firstCareful is step 3: the three cards, and what a pick posts with.
type firstCareful struct {
	Action string
	Levels *uiChoices
	// CanPick: the person may pick (an admin, saved settings loaded,
	// nothing locking the rules); Note says why not.
	CanPick       bool
	Note          string
	Version, Held string
	// Now is the rules in force when none of the three is ("Only people
	// approve", or the repository's own rules).
	Now  string
	Next string // the tour, for "Keep it" and when nothing can be picked
	// Answer is a pick just made that saved nothing: its question, or why
	// (rulespick.go).
	Answer *mergeForm
	// Review says who reads a change while no reviewer agent is connected
	// (firstLandReview); "" once one is.
	Review string
}

// firstFacts are the facts the steps are worked out from.
type firstFacts struct {
	repo  string
	label string
	// labelOK: the task label exists (Setup's task label row).
	labelOK bool
	// added: an agent was added (a worker key or a launcher); agent, at:
	// the last agent that asked Mergepace for anything, and when.
	added, addedKnown bool
	addedAt           time.Time
	agent             string
	agentAt           time.Time
	// took: the first task an agent took (its task and agent, and when).
	took, tookBy string
	tookAt       time.Time
	// tookSaved: the saved event log holds a claim in repo, older than
	// the events kept in memory.
	tookSaved bool
	// gave: the "would have" hand-out Mergepace recorded in Watch only
	// instead of a task taken ("given #12 to a builder").
	gave   string
	merged time.Time
	// land is the label Mergepace merges a pull request with no task by, ""
	// while it merges none so (landingNow).
	land string
	// now is when the facts were read. An agent counts as connected while it
	// asked for work within agentspage.AskedFor of now, or a connection that
	// isn't paused can start one (can): not one that was seen once.
	now time.Time
	can bool
	// testsOK: test results arrived on pull requests (Setup's tests row);
	// testsKnown: that row was read at all.
	testsOK, testsKnown bool
	// seenDone: the first run was seen done for repo before, by this copy
	// (labelTried.wasDone) or noted by any copy (Noted.FirstRunDone), so
	// it stays done when the facts behind it have aged out of the events
	// log, after a restart too.
	seenDone bool
}

// connected says an agent is connected now (connectedNow), or the first run
// was seen done before: it is over then, and Setup's own agent step says
// when none asks for work any more (withQuietAgents).
func (f firstFacts) connected() bool {
	return f.seenDone || f.connectedNow()
}

// connectedNow says an agent asked Mergepace for something here within
// agentspage.AskedFor, or a connection that isn't paused can start one: not
// an agent that was seen once.
func (f firstFacts) connectedNow() bool {
	return f.can || f.agent != "" && f.now.Sub(f.agentAt) < agentspage.AskedFor
}

// taken says a first task was taken (or would have been, in Watch only).
func (f firstFacts) taken() bool {
	return f.took != "" || f.tookSaved || f.gave != "" || f.seenDone
}

// firstRunFacts reads repo's facts, from what the server holds: the Setup
// checks and the events log, and the saved keys and claims. It never
// reads the code host.
func (s *Server) firstRunFacts(ctx context.Context, repo string) firstFacts {
	f := firstFacts{repo: repo, label: "agent-ready", now: s.Now()}
	if repo == "" {
		return f
	}
	if label, err := s.taskLabel(ctx, repo); err == nil && strings.TrimSpace(label) != "" {
		f.label = label
	}
	if s.Setup != nil {
		if rows, _, ok := s.Setup.Latest(repo); ok {
			for _, row := range rows {
				if row.Key == setupcheck.KeyTaskLabel && labelThere(row) {
					f.labelOK = true // on issues, or there and on no issue yet
				}
				if row.Key == setupcheck.KeyTests && row.State != setupcheck.Unknown {
					f.testsKnown, f.testsOK = true, row.State == setupcheck.Done
				}
			}
		}
	}
	if !f.labelOK && s.firstLabels.made(repo, s.Now()) {
		f.labelOK = true // made just now; Setup's row catches up
	}
	if m, known := s.modeOf(repo); known && m == settings.ModeWatch && s.Events != nil {
		// Read when done too: the tour says what it would have given.
		f.gave = wouldHaveGiven(s.Events.KeptLonger(repo))
	}
	f.land = s.landingNow(ctx, repo)
	if s.firstRunSeenDone(repo) {
		f.seenDone = true
		agentNow(ctx, s, &f) // the last screen still says whether one is connected now
		return f
	}
	if s.Events != nil {
		f.readEvents(s.Events.Recent(repo, events.KeepPerRepo))
	}
	s.savedFirstFacts(ctx, &f)
	agentNow(ctx, s, &f)
	return f
}

// agentNow fills in who is connected now: the last agent that asked for
// work (from the events kept; next_task's answers are stats only, so they
// never show in Recent) and whether a connection that isn't paused can start
// one.
func agentNow(ctx context.Context, s *Server, f *firstFacts) {
	if s.Events != nil {
		if e, ok := s.Events.LastAsked(f.repo); ok && (f.agent == "" || e.At.After(f.agentAt)) {
			f.agent, f.agentAt = e.Agent, e.At
		}
	}
	if !f.connectedNow() {
		f.can = s.readyFor(ctx, f.repo).Can
	}
}

// readEvents fills in the facts from repo's newest events (newest first).
func (f *firstFacts) readEvents(list []events.Event) {
	for _, e := range list {
		switch e.Kind {
		case events.WorkerKeyMade, events.LauncherAdded:
			f.added, f.addedKnown = true, true
			f.addedAt = e.At
		case events.ClaimGranted:
			f.took, f.tookBy, f.tookAt = e.Task, e.Agent, e.At
		case events.PRMerged:
			if markedAgentMerge(e) {
				f.merged = e.At
			}
		}
		if e.Agent != "" && f.agent == "" && agentAsked[e.Kind] {
			f.agent, f.agentAt = e.Agent, e.At
		}
	}
}

// firstKeysMax bounds the live keys addedSaved looks through.
const firstKeysMax = 5000

// savedFirstFacts fills in from what is saved what the events kept in
// memory may not show: whether repo was added (addedSaved) and whether a
// task was ever claimed there. The claim may be older than the events kept
// in memory (a restart, or a busy repository): the saved log says.
func (s *Server) savedFirstFacts(ctx context.Context, f *firstFacts) {
	if !f.added {
		s.addedSaved(ctx, f)
	}
	if f.took == "" && s.RepoClaimed != nil {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		if yes, err := s.RepoClaimed(cctx, f.repo); err == nil && yes {
			f.tookSaved = true
		}
		cancel()
	}
}

// addedSaved fills in step 3 from what is saved and so survives a restart,
// unlike the events log: a working access or worker key for repo, or a
// launcher added to it.
func (s *Server) addedSaved(ctx context.Context, f *firstFacts) {
	if s.Issued != nil {
		for i, t := range s.Issued.Live(s.Now()) {
			if i == firstKeysMax {
				break
			}
			if t.Kind == agenttoken.KindStart {
				continue // a start's own key: made by Mergepace, not added
			}
			if strings.EqualFold(t.Repo, f.repo) || slices.ContainsFunc(t.Repos, func(r string) bool { return strings.EqualFold(r, f.repo) }) {
				f.added = true
				if !f.addedKnown || t.Issued.Before(f.addedAt) {
					f.addedKnown, f.addedAt = true, t.Issued
				}
			}
		}
	}
	if f.added || s.Launch.Store == nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if list, err := s.Launch.Store.RepoLaunchers(lctx, f.repo); err == nil && len(list) > 0 {
		f.added = true
	}
}

// wouldHaveGiven is the newest hand-out Watch only would have made in
// list ("given #12 to a builder"), "" when there is none.
func wouldHaveGiven(list []events.Event) string {
	var out string
	var at time.Time
	for _, e := range list {
		if e.Kind == events.WouldHave && strings.HasPrefix(e.Detail, "given ") && (out == "" || e.At.After(at)) {
			out, at = e.Detail, e.At
		}
	}
	return out
}

// agentAsked are the kinds that say an agent asked Mergepace for
// something (it is connected).
var agentAsked = map[string]bool{events.ClaimGranted: true, events.ClaimReleased: true, events.CanMerge: true, events.Approved: true}

// firstRunFor works out the first run for repo ("" before one is
// installed) and records the steps first seen done.
// firstRunFor works out the first run for repo ("" before one is
// installed) and records the steps first seen done. The screen asked for
// (?step=) is shown when it can be.
func (s *Server) firstRunFor(ctx context.Context, r *http.Request, repo string) *firstRun {
	fr := s.firstRunState(ctx, r, repo)
	if fr.Done && repo != "" {
		s.firstLabels.leftReads.Add(1)
		fr.Left, _ = s.setupTab(ctx, repo)
	}
	return fr
}

// firstRunOpen is the first run All repositories shows above the list:
// nil once it is done. A first run seen done before (this copy, or noted
// by any copy) is answered from that saved fact alone, and none is ever
// counted against Setup here (setupTab): the page doesn't show it then
// (#6276).
func (s *Server) firstRunOpen(ctx context.Context, r *http.Request, repo string) *firstRun {
	if repo != "" && s.firstRunSeenDone(repo) {
		return nil
	}
	if fr := s.firstRunState(ctx, r, repo); !fr.Done {
		fr.Page = false // the list has its own title
		return fr
	}
	return nil
}

// firstRunDoneInAny says whether someone with several repositories is past
// the first run: it was seen done in one of them, or an agent's pull request
// merged there. All repositories then never shows the steps for another one
// they opened, which keeps its own on its Setup page (#1063). What is held in
// memory answers first; saved notes are read for at most firstPickMax
// repositories. With one repository it is always false: firstRunOpen decides.
func firstRunDoneInAny(s *Server, repos []string) bool {
	if len(repos) < 2 {
		return false
	}
	if slices.ContainsFunc(repos, s.firstLabels.wasDone) || s.agentMerged(repos) {
		return true
	}
	return slices.ContainsFunc(repos[:min(len(repos), firstPickMax)], s.firstRunSeenDone)
}

// firstRunSeenDone reports whether repo's first run was seen done, by this
// copy or noted by any copy (setupcheck.Noted.FirstRunDone).
func (s *Server) firstRunSeenDone(repo string) bool {
	return s.firstLabels.wasDone(repo) || !s.noted(repo).FirstRunDone.IsZero()
}

// firstRunState is firstRunFor without the steps left on Setup (Left).
func (s *Server) firstRunState(ctx context.Context, r *http.Request, repo string) *firstRun {
	f := s.firstRunFacts(ctx, repo)
	asked, way := r.URL.Query().Get("step"), firstWay(r.URL.Query().Get("way"))
	if asked == stepAgent && way == wayOwn {
		asked = stepLand // "They already open pull requests": nothing to connect
	}
	fr := s.firstRunSteps(f, asked)
	fr.Way = way
	fr.tickAgent(f)
	if way == wayOwn {
		fr.WaysHref = firstRunHref(f.repo, stepAgent)
	}
	if fr.Done && !f.seenDone && repo != "" {
		s.firstLabels.noteDone(repo)
		s.note(ctx, repo, setupcheck.Noted{FirstRunDone: s.Now()}) // kept, so it never shows again
	}
	if r.URL.Query().Get("open") == stepAgent && fr.Open == stepCareful && f.agent != "" {
		// The waiting screen's check saw the agent connect.
		fr.Notice = shownName(f.agent) + " is connected."
	}
	s.firstScreen(ctx, r, fr, f)
	s.recordOnboarding(f)
	return fr
}

// firstRunSteps turns the facts into the four steps; asked is the screen
// the address asks for (?step=), shown when its repository is known.
func (s *Server) firstRunSteps(f firstFacts, asked string) *firstRun {
	fr := &firstRun{Repo: f.repo, Page: true, AgentDone: f.connected(), TasksOn: f.labelOK || f.taken(), Took: f.taken()}
	fr.Done = f.repo != "" && (f.taken() || f.land != "")
	switch {
	case f.repo == "":
		fr.Open = stepRepo
	case asked == stepRepo || asked == stepAgent || asked == stepCareful || asked == stepTour || asked == stepLand:
		fr.Open = asked
	case fr.Done:
		// Done: nothing is open.
	case !f.connected():
		fr.Open = stepAgent
	default:
		fr.Open = stepCareful
	}
	open := len(firstSteps) // all done
	labels := make([]string, len(firstSteps))
	for i, st := range firstSteps {
		labels[i] = st.label
		if st.id == fr.Open || st.id == stepCareful && fr.Open == stepLand {
			open = i
		}
	}
	fr.Track = ui.NewStepTrack(labels, open, false)
	fr.Track.Label = "Steps to get started"
	for i, st := range firstSteps {
		fr.Steps = append(fr.Steps, firstStep{ID: st.id, Title: st.label, N: i + 1, Done: i < open, Now: i == open})
	}
	if fr.Open == stepAgent && !f.connected() {
		fr.Poll = int(firstRunPollAgent / time.Second)
	}
	return fr
}

// tickAgent takes the tick off "First agent" while it isn't true: a person
// who went on with "My agent is running" has no agent connected yet. A path
// that needs no agent (the person's agents open pull requests, or Mergepace
// lands them by label) keeps it.
func (fr *firstRun) tickAgent(f firstFacts) {
	for i := range fr.Steps {
		if fr.Steps[i].ID != stepAgent || !fr.Steps[i].Done || f.connected() || f.land != "" || fr.Way == wayOwn {
			continue
		}
		fr.Steps[i].Done = false
		fr.Track.Steps[i].State = ui.StateNext
	}
}

// firstScreen fills in the screen shown: its title and line, and what it
// offers. Everything comes from what the server holds: the install
// address is cached after the first read, the rules are the saved ones.
func (s *Server) firstScreen(ctx context.Context, r *http.Request, fr *firstRun, f firstFacts) {
	switch fr.Open {
	case stepRepo:
		fr.Title = "Pick the repository your agents work in"
		fr.Line = "Mergepace hands each agent one task at a time and merges their pull requests when your rules allow it."
		fr.Install = s.installURLCached()
	case stepAgent:
		if fr.Way == "" && !f.connected() {
			firstWays(fr)
			break
		}
		if fr.Way == wayNone {
			fr.Poll = 0
			fr.Title, fr.Line = "Get a coding agent first", "The guide shows how to get one and what to do when it runs. Come back here after."
			fr.Guide, fr.WaysHref = firstRunGuide, firstRunHref(fr.Repo, stepAgent)
			break
		}
		fr.Title = "Connect your first agent"
		fr.Line = "Pick your agent by name, and its steps show what to paste."
		fr.WaysHref = firstRunHref(fr.Repo, stepAgent)
		fr.Copy = "mergepace next --repo " + fr.Repo + " --agent builder-1"
		fr.NextHref, fr.Guide = firstRunHref(fr.Repo, stepCareful), firstRunGuide+"#2-connect-your-first-agent"
		fr.PickHref, fr.LandHref = firstRunHref(fr.Repo, stepRepo), firstRunHref(fr.Repo, stepLand)
		if f.agent != "" {
			fr.Agent = shownName(f.agent)
		}
		if !s.firstCanEdit(ctx, r, fr.Repo) {
			fr.AskAdmin = askAdminLink(s.webBase(), fr.Repo)
		}
	case stepCareful:
		fr.Title = "How careful should it be?"
		fr.Line = "You can change this any time in Merging."
		fr.Careful = s.firstCarefulFor(ctx, r, fr.Repo)
		fr.Careful.Review = firstLandReview(withKeptHost(ctx), s, fr.Repo)
	case stepLand:
		fr.Title = "Let Mergepace merge your agents' pull requests"
		fr.Line = "There is no agent or key to connect. When a pull request is ready, your agent adds a label, and Mergepace merges it once your rules allow it."
		fr.Land = firstLandFor(ctx, s, r, fr.Repo, panels.Result{})
		if fr.Land.On {
			fr.Title = "Mergepace merges your agents' pull requests"
		}
	case stepTour:
		firstOnScreen(ctx, s, r, fr, f)
	default:
		fr.Title = "Every step is done"
		fr.Line = "Today shows what is happening and what needs you."
	}
}

// firstCarefulFor is step 3 for repo: the three cards, the one in force
// picked, from the saved rules alone (no read of the code host). A pick
// is checked again when it is saved (saveAnswer: who may, the version,
// locks and the "Looser:" confirmation), so a stale page saves nothing.
func (s *Server) firstCarefulFor(ctx context.Context, r *http.Request, repo string) *firstCareful {
	c := &firstCareful{Action: repoPath(repo) + "/settings/merge", Next: firstRunHref(repo, stepTour)}
	cfg, err := s.repoConfigSaved(ctx, repo)
	known := !settingsStop(err)
	own := false // the rules are the repository's own, as the save reads them (saveAnswer)
	if known {
		cfg, known = s.teamRules(ctx, repo, cfg)
	}
	if known && s.Settings != nil {
		st, _, err := s.editChecked(ctx, repo)
		own, known = st.Merge != nil, !editStop(err)
	}
	on, riskyReviewer := "", false
	switch {
	case s.Settings == nil:
		c.Note = "These rules come from the server's settings file, so they can't be changed here."
	case !known:
		c.Note = "Saved settings can't be read just now, so nothing can be picked. You can pick later in Merging."
	case !s.settingsReady():
		c.Note = "Saved settings are still loading. You can pick in a minute, or later in Merging."
	case !s.firstCanEdit(ctx, r, repo):
		c.Note = "Only the repository's admins can change this. You can see it any time in Merging."
	default:
		if t := s.mergeHoldOf(ctx, repo).lockText(repo); t != "" {
			c.Note = t
		} else {
			c.CanPick = true
		}
	}
	if known {
		on, riskyReviewer = answerOf(cfg.Merge)
		c.Version = rulesVersion(cfg.Merge, own)
		c.Held = s.heldShown(ctx, repo)
	}
	if known && cfg.Merge.CarryOn() {
		c.Note = strings.TrimSpace(c.Note + " " + firstCarryLine)
	}
	var chosen string
	c.Levels, chosen = levelChoices(on, riskyReviewer, c.CanPick) // the same choice as Rules
	if known && chosen == "" {
		c.Now = levelNow(on)
	}
	return c
}

// editLink is the code host's page for editing file on branch of repo, the
// host's pages being at web, from its adapter; repo's own page when the
// adapter has no editor page (as hostPage falls back).
func editLink(web, repo, branch, file string) string {
	// hostWeb returns a concrete type today, so this check always holds;
	// it matters once hostWeb returns an interface and another code host's
	// pages may have no editor.
	var h any = hostWeb(web)
	if e, ok := h.(codehost.Editor); ok {
		if u, ok := e.EditLink(repo, branch, file); ok && u != "" {
			return u
		}
	}
	return web + "/" + repo
}

// newFileLink is the code host's page for adding file with content on
// branch of repo, already filled in, the host's pages being at web, from
// its adapter; repo's own page when the adapter has no such page (as
// editLink falls back).
func newFileLink(web, repo, branch, file, content string) string {
	var h any = hostWeb(web) // always a NewFiler today, as in editLink
	if n, ok := h.(codehost.NewFiler); ok {
		if u, ok := n.NewFileLink(repo, branch, file, content); ok && u != "" {
			return u
		}
	}
	return web + "/" + repo
}

// newIssueLink is the code host's page for opening an issue in repo with
// body and labels filled in, the host's pages being at web, from its
// adapter; repo's own page when the adapter has no such page.
func newIssueLink(web, repo, body string, labels []string) string {
	var h any = hostWeb(web) // always a NewIssuer today, as in editLink
	if n, ok := h.(codehost.NewIssuer); ok {
		if u, ok := n.NewIssueLink(repo, body, labels); ok && u != "" {
			return u
		}
	}
	return web + "/" + repo
}

// labelChangeHow says how to make the change in an existing file, so it
// never gets a second tasks: section (config.CreateLabelChange).

// installURLCached is installURL without waiting long: the App's slug is
// cached after the first read.
func (s *Server) installURLCached() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.installURL(ctx)
}

// recordOnboarding records each step first seen done, once per repository
// and step on this server copy, at the time of the fact behind it when
// known.
func (s *Server) recordOnboarding(f firstFacts) {
	if s.Events == nil || f.repo == "" {
		return
	}
	now := s.Now()
	at := func(t time.Time) time.Time {
		if t.IsZero() {
			return now
		}
		return t
	}
	add := func(step string, when time.Time) { s.addOnboarding(f.repo, step, at(when)) }
	add(events.OnboardingCode, time.Time{})
	if f.labelOK {
		add(events.OnboardingWork, time.Time{})
	}
	if f.addedKnown {
		add(events.OnboardingAgent, f.addedAt)
	}
	if f.agent != "" {
		add(events.OnboardingConnected, f.agentAt)
	}
	if f.took != "" {
		add(events.OnboardingTaskTaken, f.tookAt)
	}
	if !f.merged.IsZero() {
		add(events.OnboardingFirstMerge, f.merged)
	}
}

// addOnboarding records repo's onboarding step once (per repository and
// step on this server copy), at when.
func (s *Server) addOnboarding(repo, step string, when time.Time) {
	s.Events.AddOnce(events.Event{Repo: repo, Kind: events.OnboardingStep, Detail: step, At: when},
		"onboarding "+step, time.Time{})
}

// noteFirstMerge records the onboarding step first_merge for an agent's
// pull request merging (e, a pr_merged event), with the merge's time. It
// is called where the merge is recorded, because the first run is done
// once a task is taken, so firstRunFacts stops reading events before any
// pull request merges. A merge recorded while the repository's lists
// couldn't be read (no "agent" mark) is no first merge: it may be a
// person's.
func (s *Server) noteFirstMerge(e events.Event) {
	if s.Events == nil || e.Repo == "" || e.Kind != events.PRMerged || !markedAgentMerge(e) {
		return
	}
	at := e.At
	if at.IsZero() {
		at = s.Now()
	}
	s.addOnboarding(e.Repo, events.OnboardingFirstMerge, at)
}

// markedAgentMerge says whether e, a pr_merged event, is marked an
// agent's ("agent <branch>"). Unlike agentMerge (the merge brake's fail
// closed reading), a merge recorded without a mark doesn't count.
func markedAgentMerge(e events.Event) bool {
	return strings.HasPrefix(e.Detail, "agent ")
}

// labelTried remembers when labelFromFile last tried each repository, so a
// refusal isn't asked again on every page view.
type labelTried struct {
	mu sync.Mutex
	at map[string]labelTry // lower-case repo →
	// forgot is when GET /installed last made the App forget an
	// installation's cache.
	forgot time.Time
	// finished: repositories whose first run this server saw done
	// (lower case), at most labelTriedMax, so it never comes back while
	// this copy runs. Full, it gives up the busiest organization's
	// oldest, never another organization's (#3508).
	finished *listcache.LRU[string, bool]
	// after is how firstCanEdit waits (time.After when nil); tests swap
	// it for a fake clock.
	after func(time.Duration) <-chan time.Time
	// leftReads counts the first runs counted against Setup (setupTab,
	// firstRunFor), for tests.
	leftReads atomic.Int64
	// accessAt is when a kept access answer was last asked for behind the
	// first run, per person and repository (firstCanEdit); mu guards it.
	accessAt map[string]time.Time
}

// wasDone says whether repo's first run was seen done.
func (l *labelTried) wasDone(repo string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished == nil {
		return false
	}
	done, _ := l.finished.Get(strings.ToLower(repo))
	return done
}

// noteDone remembers that repo's first run is done. Past labelTriedMax
// repositories the busiest organization's oldest mark goes (the facts are
// the fallback).
func (l *labelTried) noteDone(repo string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished == nil {
		l.finished = listcache.NewLRU[string, bool](labelTriedMax, labelTriedMax, ownerOf)
	}
	l.finished.Put(strings.ToLower(repo), true)
}

// labelTry is one try at creating a repository's label.
type labelTry struct {
	at   time.Time
	made bool
}

// made says whether repo's label was made (or found) within labelMade, so
// Setup's row, checked again in the background, may still lag behind.
func (l *labelTried) made(repo string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.at[strings.ToLower(repo)]
	return ok && t.made && now.Sub(t.at) < labelMade
}

// try says whether repo may be tried now, and notes the try.
func (l *labelTried) try(repo string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := strings.ToLower(repo)
	if t, ok := l.at[key]; ok && now.Sub(t.at) < labelRetry {
		return false
	}
	if l.at == nil {
		l.at = map[string]labelTry{}
	}
	if len(l.at) >= labelTriedMax {
		for k, t := range l.at {
			if now.Sub(t.at) >= labelMade {
				delete(l.at, k)
			}
		}
		if len(l.at) >= labelTriedMax {
			return false // try again once older tries have aged out
		}
	}
	l.at[key] = labelTry{at: now}
	return true
}

// done notes that repo's label exists now.
func (l *labelTried) done(repo string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.at == nil {
		l.at = map[string]labelTry{}
	}
	l.at[strings.ToLower(repo)] = labelTry{at: now, made: true}
}

// mayForget says whether an installation's cache may be forgotten now.
func (l *labelTried) mayForget(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.forgot.IsZero() && now.Sub(l.forgot) < installedForgetEvery {
		return false
	}
	l.forgot = now
	return true
}

// labelFromFile creates repo's task label when the repository's own
// .mergepace.yml on its default branch turns tasks.create_label on and the
// label is missing (Setup's row), then checks Setup again. It says whether
// the label exists now. A repository is tried at most once a minute.
func (s *Server) labelFromFile(ctx context.Context, repo string) bool {
	if s.GitHub == nil || s.RepoFiles == nil {
		return false
	}
	if s.repoAlertsFor(ctx, repo, statusIssueFresh).CreateLabel != setupcheck.Yes {
		return false
	}
	if s.Setup != nil {
		if rows, _, ok := s.Setup.Latest(repo); ok {
			for _, row := range rows {
				if row.Key == setupcheck.KeyTaskLabel && labelThere(row) {
					return true // there already
				}
			}
		}
	}
	if s.firstLabels.made(repo, s.Now()) {
		return true
	}
	if !s.firstLabels.try(repo, s.Now()) {
		return false
	}
	status, problem := s.createTaskLabel(ctx, repo, "tasks.create_label in "+config.FileName)
	if status != 0 {
		s.Log.Info("first run: the task label wasn't created; trying again later", "repo", repo, "status", status, "why", problem)
		return false
	}
	s.firstLabels.done(repo, s.Now())
	if s.Setup != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		s.goBackground("first run: Setup check after the label", func() {
			defer cancel()
			_ = s.refreshSetup(rctx, repo)
		})
	}
	return true
}

// labelAfterPush runs after a push to repo's default branch: when it
// added, changed or removed .mergepace.yml, the read of it kept for repo
// (repoAlertsFor: the status issue, the start event, Add agents › CI) is
// dropped, so nothing reuses the read from before the push, and then, on
// a server that can make labels, labelFromFile runs in the background so
// the label exists as soon as the change lands.
func (s *Server) labelAfterPush(repo string, changed []webhookCommit) {
	if s.RepoFiles == nil {
		return
	}
	touched := slices.ContainsFunc(changed, func(c webhookCommit) bool {
		return slices.Contains(c.Added, config.FileName) || slices.Contains(c.Modified, config.FileName) || slices.Contains(c.Removed, config.FileName)
	})
	if !touched {
		return
	}
	s.goBackground("first run: label after a push", func() {
		s.forgetHead(repo)
		if s.GitHub == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s.labelFromFile(ctx, repo)
	})
}

// forgetHead drops the default branch's head read kept for repo
// (repoAlertsFor), so the next read sees a push at once. It waits for a
// read under way, which would otherwise keep the old head after it.
func (s *Server) forgetHead(repo string) {
	defer s.statusIssue.lock(repo)()
	s.statusIssue.forgetAlerts(repo)
}

// webhookCommit is one commit of a push event: the files it added,
// changed and removed.
type webhookCommit struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
}

// firstRunRepo is the repository the person's first run is about: the
// last one they opened, else their first. "" when they have none.
func (s *Server) firstRunRepo(r *http.Request, mine []string) string {
	if len(mine) == 0 {
		return ""
	}
	if repo := s.lastRepo(r, mine); repo != "" {
		return repo
	}
	return mine[0]
}

// firstNext is the line Overview and Agents show while repo's first run
// isn't done: the screen to go on with, with a link to it. nil when done.
type firstNext struct {
	N     int
	Title string
	Link  string
}

func (s *Server) firstRunNext(ctx context.Context, r *http.Request, repo string) *firstNext {
	fr := s.firstRunFor(ctx, r, repo)
	if fr.Done {
		return nil
	}
	for _, st := range fr.Steps {
		if st.Now {
			return &firstNext{N: st.N, Title: st.Title, Link: firstRunHref(repo, st.ID)}
		}
	}
	return nil
}

// firstRunOn says whether the first run is shown at all: it needs the
// GitHub App (step 1 installs it) and the Setup checks (step 2 reads the
// task label row). With a token instead (no App), there is nothing to
// install and no step it could guide, so it never shows.
func (s *Server) firstRunOn() bool { return s.App != nil && s.Setup != nil }

// firstNextFor is firstRunNext within a few seconds, for a page; nil when
// the first run is off (firstRunOn).
func (s *Server) firstNextFor(r *http.Request, repo string) *firstNext {
	if !s.firstRunOn() {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	return s.firstRunNext(ctx, r, repo)
}

// startPage is GET /start. With ?step= it is the first run as a page of
// its own, at that screen (firstRunSteps), for the repository ?repo= names
// (or theirs); step=repo with two or more repositories offers them to pick
// from. Without ?step= it sends the person to the Setup tab of the
// repository asked for (or theirs), so old links and Help keep working;
// with no repository yet, or with two or more and none asked for, it goes
// home (the list of repositories, with the first run above it).
func (s *Server) startPage(w http.ResponseWriter, r *http.Request) {
	if !s.firstRunOn() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	mine := s.myReposNow(r)
	repo, ok := s.startRepo(r, mine)
	if !ok {
		http.Redirect(w, r, "/start", http.StatusSeeOther)
		return
	}
	step := r.URL.Query().Get("step")
	if repo == "" || (step == "" && len(mine) > 1 && strings.TrimSpace(r.URL.Query().Get("repo")) == "") {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if step == "" {
		http.Redirect(w, r, setupAt(repo), http.StatusSeeOther)
		return
	}
	renderStart(s, w, r, mine, repo, nil)
}

// renderStart draws the first run's page for repo; answered, when set, puts
// what a press that saved nothing left on the screen.
func renderStart(s *Server, w http.ResponseWriter, r *http.Request, mine []string, repo string, answered func(*firstRun)) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	q := r.URL.Query()
	installed := q.Get("installed") == "1" && repo != ""
	if installed {
		// Before the first run records its own events for repo, which
		// would make it look known.
		s.startWatching(ctx, repo)
	}
	fr := s.firstRunFor(ctx, r, repo)
	if installed {
		fr.Notice = "Mergepace is installed on " + repo + "."
	}
	if fr.Open == stepRepo {
		fr.Pick = firstPick(mine, repo)
		firstPickNew(fr, mine, q, repo)
		if installed && q.Has("new") && fr.Pick != nil && fr.Title == "Which one first?" {
			fr.Notice = "Mergepace is installed on your new repositories."
		}
	}
	if answered != nil {
		answered(fr)
	}
	d := s.page(r, pageData{Title: "Get started", Repos: mine, First: fr})
	d.Repo = repo
	s.render(w, "home", "layout.html", d)
}

// firstRunAnswer answers a pick of "How careful" that saved nothing (f.Level)
// on that step.
func firstRunAnswer(s *Server, w http.ResponseWriter, r *http.Request, repo string, f *mergeForm) {
	renderStart(s, w, stepAsked(r, repo, stepCareful), s.myReposNow(r), repo, func(fr *firstRun) {
		c := fr.Careful
		if c == nil {
			return
		}
		c.Answer = f
		if pick := f.Level.Pick; pick != nil {
			showPick(c.Levels, pick.Name)
			fr.Quiet = true // the question has the page's one filled button
		}
	})
}

// stepAsked is the press r as a visit to repo's screen step.
func stepAsked(r *http.Request, repo, step string) *http.Request {
	at := r.Clone(r.Context())
	at.Method, at.Body, at.ContentLength = http.MethodGet, http.NoBody, 0
	at.Form, at.PostForm = nil, nil
	at.URL = &url.URL{Path: "/start", RawQuery: url.Values{"repo": {repo}, "step": {step}}.Encode()}
	at.RequestURI = at.URL.RequestURI()
	return at
}

// firstLand is the screen for someone whose agents already open pull requests:
// how careful to be, the line for the agents, and one press that saves it all.
type firstLand struct {
	// Post is where the choice goes, with Fields: what the choices it doesn't
	// ask about become, and what each was when this was shown.
	Post   string
	Fields []ui.Field
	Levels *uiChoices
	// Agents is the one line for the agents.
	Agents string
	// On: it is on already, so there is only the line to copy.
	On bool
	// Can: the person may turn it on; Note says why not.
	Can  bool
	Note string
	// Now is the rules in force when none of the three is.
	Now string
	// Review says who approves what needs a reviewer, while no reviewer agent
	// is connected.
	Review string
	// Problem is why a press saved nothing, and Looser its question.
	Problem string
	Looser  *ui.Looser
}

// firstTurn is one screen that turns something on with one press: where the
// press goes, the screen it belongs to, and what it saves. The land screen
// asks How careful too (levels); the last screen ("Turn it on") only turns
// Mergepace on.
type firstTurn struct {
	post, step string
	// base is the feature whose questions the save checks, and keys what
	// the press sets beside it.
	base string
	keys []firstTurnKey
	// levels: the screen asks How careful, and shows the line for agents.
	levels bool
}

type firstTurnKey struct{ feature, key, text string }

var (
	// turnLand is the screen for agents that already open pull requests.
	turnLand = firstTurn{post: "/start/land", step: stepLand, base: "level", levels: true, keys: []firstTurnKey{
		{"who", "mode", settings.ModeFull}, {"z_merges", "mergepace_merges", "on"}, {"z_land", "merging.land", "on"}}}
	// turnOn is the last screen: agents get tasks and Mergepace merges what
	// the rules allow.
	turnOn = firstTurn{post: "/start/on", step: stepTour, base: "who", keys: []firstTurnKey{{"who", "mode", settings.ModeFull}}}
)

// feature is the save's feature: the base one with what the keys turn on, so
// one save checks, asks about and saves all of it.
func (t firstTurn) feature() featurelist.Feature {
	f, _ := featurelist.ByID(t.base)
	f.Asks = slices.Clone(f.Asks)
	for _, k := range t.keys {
		if k.feature == t.base {
			continue
		}
		of, _ := featurelist.ByID(k.feature)
		f.Asks = append(f.Asks, of.Asks...)
	}
	return f
}

// firstLandFor is the screen for repo, with what a press left (res).
func firstLandFor(ctx context.Context, s *Server, r *http.Request, repo string, res panels.Result) *firstLand {
	return firstTurnFor(ctx, s, r, repo, res, turnLand)
}

// firstTurnFor is turn's screen for repo, with what a press left (res).
func firstTurnFor(ctx context.Context, s *Server, r *http.Request, repo string, res panels.Result, turn firstTurn) *firstLand {
	v := readPanelValues(ctx, s, r, panelSpot{repo: repo, base: repoPath(repo)})
	base := v.st.Apply(v.base)
	l := &firstLand{Post: repoPath(repo) + turn.post, Problem: res.Problem}
	if turn.levels {
		l.Agents = landlabel.AgentLine(cmp.Or(base.Merging.LandLabel, v.base.Merging.LandLabel, landlabel.Label))
		l.On = res.Problem == "" && len(res.Ask) == 0 && s.landingNow(ctx, repo) != ""
	} else if mode, known := s.modeShown(ctx, repo); known && mode != settings.ModeWatch {
		l.On = res.Problem == "" && len(res.Ask) == 0
	}
	inForce := func(key string) (string, panels.Value) {
		x := v.Value(key)
		if _, isSetting := panels.SettingOf(key); isSetting {
			return v.Codec().Text(key, x.V), x
		}
		return x.Text, x
	}
	l.Can = true
	no := func(why string) { l.Can, l.Note = false, cmp.Or(l.Note, why) }
	switch {
	case v.problem != "":
		no(v.problem)
	case !v.base.Merging.Enabled:
		no("Whoever runs this server has turned Mergepace merging off for every repository.")
	case !s.firstCanEdit(ctx, r, repo):
		no("Only the repository's admins can turn this on. Ask one of them.")
	}
	was := func(key string) (now string) {
		now, x := inForce(key)
		l.Fields = append(l.Fields, ui.Field{Name: panels.WasField + key, Value: now}, ui.Field{Name: panels.VersionField + key, Value: x.Version})
		return now
	}
	for _, k := range turn.keys {
		if now, x := inForce(k.key); now != k.text && x.Locked != "" {
			no(x.Locked)
		}
		was(k.key)
		l.Fields = append(l.Fields, ui.Field{Name: k.key, Value: k.text})
	}
	if !turn.levels {
		if len(res.Ask) > 0 {
			l.Looser = firstTurnAsk(l, res, repo, turn)
		}
		return l
	}
	now := was(string(levels.Merge))
	_, rules := inForce(string(levels.Merge))
	picked := now
	if rules.Hidden {
		picked = "" // it can't be read: no pick is shown as theirs
	}
	if res.Posted != nil {
		picked = cmp.Or(res.Posted.Get(string(levels.Merge)), now)
	}
	var chosen string
	l.Levels, chosen = levelChoices(picked, false, l.Can && rules.Locked == "")
	l.Levels.Name = string(levels.Merge)
	for i := range l.Levels.Items {
		l.Levels.Items[i].Value = strings.TrimPrefix(l.Levels.Items[i].Value, "answer:")
	}
	if chosen == "" {
		p, _ := rules.V.(mergerule.Policy)
		on, _ := answerOf(p)
		l.Now = levelNow(on)
	}
	if !l.On {
		l.Review = firstLandReview(ctx, s, repo)
		if p, _ := rules.V.(mergerule.Policy); aloneIn(ctx, s, repo, p, true).Note != "" {
			l.Review = strings.TrimSpace(l.Review + " " + merging.WhoUnread(hostName))
		}
	}
	if len(res.Ask) > 0 {
		l.Looser = firstTurnAsk(l, res, repo, turn)
	}
	return l
}

// firstTurnAsk is the "Looser:" question a press of turn's screen left: the
// lines, and the yes that posts what was posted again, confirmed.
func firstTurnAsk(l *firstLand, res panels.Result, repo string, turn firstTurn) *ui.Looser {
	use := uiPostAction("", l.Post)
	for _, name := range slices.Sorted(maps.Keys(res.Posted)) {
		if name != panels.ConfirmField {
			use.Fields = append(use.Fields, ui.Field{Name: name, Value: res.Posted.Get(name)})
		}
	}
	use.Fields = append(use.Fields, ui.Field{Name: panels.ConfirmField, Value: res.Confirm})
	use.Plain, use.Primary = true, res.Fix == nil
	keep := &uiAction{Label: "Not now", Href: firstRunHref(repo, turn.step)}
	ask := uiLooserAsk("first-"+turn.step+"-looser", use, keep, res.Ask...).In(cmp.Or(res.Say, looser.Unnamed))
	ask.Title, ask.Fix = res.AskTitle, res.Fix
	return ask
}

// firstLandReview says who approves a change the rules want a reviewer for
// while no reviewer agent is connected to repo; "" once one is, or while that
// can't be told.
func firstLandReview(ctx context.Context, s *Server, repo string) string {
	r := s.reviewersFact(ctx, repo)
	if !r.Read || r.Other {
		return ""
	}
	if s.Launch.Store != nil {
		list, err := s.Launch.Store.RepoLaunchers(ctx, repo)
		if err != nil || slices.ContainsFunc(list, func(l launcher.Launcher) bool { return slices.Contains(l.Serves(), launcher.RoleReviewer) }) {
			return ""
		}
	}
	text := "No reviewer agent is connected, so a person approves on " + hostName + " when a change needs a reviewer."
	if n, known := s.approversForRules(ctx, repo, nil); known && n == 0 {
		text += " " + noApproversSentence + " Pick Fast, or add a reviewer agent later."
	}
	return text
}

// landingNow is the label Mergepace merges a pull request of repo with no task
// by, as its pages may say it: "" while landing is off, people or agents merge
// there, or that can't be told.
func (s *Server) landingNow(ctx context.Context, repo string) string {
	if mode, known := s.modeShown(ctx, repo); !known || mode != settings.ModeFull {
		return ""
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) {
		return ""
	}
	return s.landLabelOf(ctx, repo, cfg)
}

// startLanding is POST /r/{owner}/{name}/start/land: the screen's one press.
// It saves How careful, landing by label and the mode as one change, with every
// check a panel's save makes, asks first about what gets looser, and ends on
// Today.
func (s *Server) startLanding(w http.ResponseWriter, r *http.Request) {
	startTurn(s, w, r, turnLand, nil)
}

// startTurn is a press of turn's screen: it saves what the press sets as one
// change, with every check a panel's save makes, and asks first about what
// gets looser. It ends on Today. after runs once the save is done and asked
// nothing (firstOnAfter makes the label); a problem it returns shows on the
// screen instead, and nothing more is done.
func startTurn(s *Server, w http.ResponseWriter, r *http.Request, turn firstTurn, after func(ctx context.Context, repo string, r *http.Request) string) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	save := &panelSave{panelValues: readPanelValues(ctx, s, r, panelSpot{repo: repo, base: repoPath(repo)}), f: turn.feature(), first: true}
	res, code := save.run()
	if code == http.StatusOK && len(res.Ask) == 0 && after != nil {
		if res.Problem = after(ctx, repo, r); res.Problem != "" {
			code = http.StatusUnprocessableEntity
		}
	}
	if code == http.StatusOK && len(res.Ask) == 0 {
		http.Redirect(w, r, repoPath(repo)+"/today", http.StatusSeeOther)
		return
	}
	if res.Posted == nil {
		res.Posted = r.PostForm
	}
	if code != http.StatusOK && r.Header.Get("HX-Request") != "true" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code) // with script the answer is 200, as htmx drops the rest
	}
	renderStart(s, w, stepAsked(r, repo, turn.step), s.myReposNow(r), repo, func(fr *firstRun) {
		if fr.Open == turn.step {
			if turn.levels {
				fr.Land = firstTurnFor(ctx, s, r, repo, res, turn)
				fr.Quiet = fr.Land.Looser != nil // the question has the page's one filled button
			} else {
				fr.On.Turn = firstTurnFor(ctx, s, r, repo, res, turn)
				fr.Quiet = fr.On.Turn.Looser != nil
			}
		}
	})
}

// firstPick is step 1's choice of mine's repositories, repo picked: the
// first firstPickMax, with repo in the last place when it is further down.
func firstPick(mine []string, repo string) *uiChoices {
	list := slices.Clone(mine[:min(len(mine), firstPickMax)])
	if !slices.Contains(list, repo) && len(list) > 0 {
		list[len(list)-1] = repo
	}
	c := &uiChoices{Name: "repo", Label: "Repository"}
	for _, m := range list {
		c.Items = append(c.Items, uiChoice{Value: m, Title: m, On: m == repo})
	}
	return c
}

// startPart is GET /start/part: the first run's panel, for the page's
// checks while it waits. When the agent connected, the panel goes on to
// the next screen; when a first task was taken meanwhile, the tour opens.
// inpage=1 keeps its title the size it was on a page with its own.
func (s *Server) startPart(w http.ResponseWriter, r *http.Request) {
	if !s.firstRunOn() {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	waiting := r.URL.Query().Get("waiting") == "1"
	if waiting && s.Auth != nil {
		// Still waiting for the owner: ask GitHub again, for this person.
		_, _ = s.Auth.ForgetRepos(r)
	}
	mine := s.myReposNow(r)
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var fr *firstRun
	if waiting {
		before, ok := parseBefore(r.URL.Query())
		if !ok {
			http.Error(w, "This check's link is wrong. Reload the page.", http.StatusBadRequest)
			return
		}
		// The account asked for, once read, is the saved wait's.
		saved, isSaved := savedWait(ctx, s, r)
		var home bool
		var to string
		fr, to, home = s.waitingRun(ctx, r, mine, before, saved.Account)
		if isSaved && (to != "" || home) {
			dropWait(ctx, s, r) // installed
		}
		if to != "" {
			w.Header().Set("HX-Redirect", to)
			w.WriteHeader(http.StatusNoContent)
			return
		} else if home {
			// Something changed that can't be named: the home page shows it.
			w.Header().Set("HX-Redirect", "/")
		}
		if isSaved {
			fr.StopHref = stopWaitingPath
		}
	} else {
		repo, ok := s.startRepo(r, mine)
		if !ok {
			http.Error(w, "You can't open this repository. Reload the page.", http.StatusNotFound)
			return
		}
		fr = s.firstRunFor(ctx, r, repo)
		if fr.Done && r.URL.Query().Get("open") == stepAgent {
			w.Header().Set("HX-Redirect", firstRunHref(fr.Repo, stepTour))
		}
	}
	fr.Page, fr.Quiet = r.URL.Query().Get("inpage") != "1", r.URL.Query().Get("quiet") == "1"
	d := s.page(r, pageData{Repos: mine, First: fr})
	s.render(w, "home", "firstrun", d)
}

// startRepo is the repository ?repo= names, when the person can see it,
// else theirs (firstRunRepo). ok is false for one they can't see.
func (s *Server) startRepo(r *http.Request, mine []string) (string, bool) {
	q := strings.TrimSpace(r.URL.Query().Get("repo"))
	if q == "" {
		return s.firstRunRepo(r, mine), true
	}
	// An exact match first, so two names that differ only in letter case
	// each open their own Setup.
	for _, m := range mine {
		if m == q {
			return m, true
		}
	}
	for _, m := range mine {
		if strings.EqualFold(m, q) {
			return m, true
		}
	}
	return "", false
}

// firstHadMax bounds the repositories a waiting check carries marks of;
// past it, it carries their number only.
const firstHadMax = 200

// repoMark is a short mark of repo (any case), so the waiting check's link
// can say which repositories the person had without naming them.
func repoMark(repo string) string {
	h := sha256.Sum256([]byte(strings.ToLower(repo)))
	return hex.EncodeToString(h[:4])
}

// knownRepos is what the person had before installing: marks of each, or
// (more than firstHadMax) only how many.
type knownRepos struct {
	marks map[string]bool // nil: only n is known
	n     int
}

// knownOf is mine as knownRepos, with marks of each when there are at
// most most of them (most < 0: any number).
func knownOf(mine []string, most int) knownRepos {
	k := knownRepos{n: len(mine)}
	if most < 0 || len(mine) <= most {
		k.marks = make(map[string]bool, len(mine))
		for _, m := range mine {
			k.marks[repoMark(m)] = true
		}
	}
	return k
}

// added lists mine's repositories that k doesn't hold, in mine's order;
// changed says, when k knows only a number, that there are more now
// (which ones can't be told).
func (k knownRepos) added(mine []string) (added []string, changed bool) {
	if k.marks == nil {
		return nil, len(mine) > k.n
	}
	for _, m := range mine {
		if !k.marks[repoMark(m)] {
			added = append(added, m)
		}
	}
	return added, len(added) > 0
}

// parseMarkList reads a comma list of repoMark values (hex, 8 characters
// each, at most firstHadMax); false for anything else.
func parseMarkList(v string) (map[string]bool, bool) {
	marks := map[string]bool{}
	if v == "" {
		return marks, true
	}
	list := strings.Split(v, ",")
	if len(list) > firstHadMax {
		return nil, false
	}
	for _, m := range list {
		if len(m) != 8 || strings.Trim(m, "0123456789abcdef") != "" {
			return nil, false
		}
		marks[m] = true
	}
	return marks, true
}

// parseBefore reads a waiting check's had= (marks) or have= (a number);
// false for anything else.
func parseBefore(q url.Values) (knownRepos, bool) {
	if q.Has("had") {
		marks, ok := parseMarkList(q.Get("had"))
		if !ok {
			return knownRepos{}, false
		}
		return knownRepos{marks: marks, n: len(marks)}, true
	}
	n, err := strconv.Atoi(q.Get("have"))
	if err != nil || n < 0 {
		return knownRepos{}, false
	}
	return knownRepos{n: n}, true
}

// waitingRun is the first run while the organization's owner hasn't
// accepted the install, before being what the person had when they asked.
// Once a repository is new, there is no run to show: to is the lasting
// address of the installed state (installedHref). home is true when there are more repositories but which is new can't be
// told (the home page then shows them).
//
// account is the account asked for, "" while it isn't known (ownerWaitLine).
func (s *Server) waitingRun(ctx context.Context, r *http.Request, mine []string, before knownRepos, account string) (fr *firstRun, to string, home bool) {
	added, changed := before.added(mine)
	if len(added) > 0 {
		return nil, installedHref(added), false
	}
	fr = s.firstRunSteps(firstFacts{label: "agent-ready"}, "")
	s.firstScreen(ctx, r, fr, firstFacts{})
	fr.Waiting, fr.Install = true, "" // nothing to press while they decide
	if before.marks != nil {
		fr.Had = before.markList()
	} else {
		fr.Many, fr.Have = true, before.n
	}
	fr.Poll = int(firstRunPollOwner / time.Second)
	fr.Notice = ownerWaitLine(account) + " This page updates by itself once they accept."
	return fr, "", changed
}

// markList is k's marks, sorted and comma-separated ("" when only a
// number is known).
func (k knownRepos) markList() string {
	marks := slices.Sorted(maps.Keys(k.marks))
	return strings.Join(marks, ",")
}

// ownerWaitLine is what a wait for an owner's yes says (#1795): the account
// asked for when it is known.
func ownerWaitLine(account string) string {
	if account == "" {
		return "Waiting for an organization's owner to accept Mergepace."
	}
	return "Waiting for an owner of " + account + " to accept Mergepace."
}

// InstallWaitStore keeps each person's wait for an organization's owner
// to accept the install (store.DB), so Home says so on any device until it
// is installed, they stop waiting, or store.InstallWaitDays pass (#1795).
type InstallWaitStore interface {
	SaveInstallWait(ctx context.Context, w store.InstallWait) error
	InstallWaitOf(ctx context.Context, userID int64, since time.Time) (store.InstallWait, bool, error)
	SetInstallWaitAccount(ctx context.Context, userID int64, asked time.Time, account string) error
	DropInstallWait(ctx context.Context, userID int64) error
}

// installWaits is where s keeps waits: its people's database (store.DB),
// which keeps them too; nil without one, when a wait lasts in its tab only.
func installWaits(s *Server) InstallWaitStore {
	w, _ := s.People.(InstallWaitStore)
	return w
}

// stopWaitingPath is "Stop waiting" (stopWaiting).
const stopWaitingPath = "/start/stop-waiting"

// waitAccountWait bounds reading which account a wait is for.
const waitAccountWait = 10 * time.Second

// saveWait saves the signed-in person's wait from what they see now
// (mine), then reads the account asked for behind the page. false when
// nothing was saved (no sign-in, no database, or the save failed): the
// wait then lasts in this tab only.
func saveWait(ctx context.Context, s *Server, r *http.Request, mine []string) bool {
	_, uid := s.userID(r)
	ws := installWaits(s)
	if ws == nil || uid == 0 {
		return false
	}
	// The database keeps microseconds: the account's save matches on it.
	w := store.InstallWait{UserID: uid, AskedAt: s.Now().UTC().Truncate(time.Microsecond)}
	if k := knownOf(mine, firstHadMax); k.marks == nil {
		w.Many, w.Have = true, k.n
	} else {
		w.Had, w.Have = k.markList(), k.n
	}
	if err := ws.SaveInstallWait(ctx, w); err != nil {
		s.Log.Warn("first run: couldn't save the wait for an owner", "err", err)
		return false
	}
	readWaitAccount(s, w)
	return true
}

// savedWait is the signed-in person's wait, when they have one from the
// last store.InstallWaitDays days. Only the person who asked has one.
func savedWait(ctx context.Context, s *Server, r *http.Request) (store.InstallWait, bool) {
	_, uid := s.userID(r)
	ws := installWaits(s)
	if ws == nil || uid == 0 {
		return store.InstallWait{}, false
	}
	w, ok, err := ws.InstallWaitOf(ctx, uid, s.Now().AddDate(0, 0, -store.InstallWaitDays))
	if err != nil {
		s.Log.Warn("first run: couldn't read the wait for an owner", "err", err)
		return store.InstallWait{}, false
	}
	return w, ok
}

// dropWait ends the signed-in person's wait.
func dropWait(ctx context.Context, s *Server, r *http.Request) {
	_, uid := s.userID(r)
	ws := installWaits(s)
	if ws == nil || uid == 0 {
		return
	}
	if err := ws.DropInstallWait(ctx, uid); err != nil {
		s.Log.Warn("first run: couldn't end the wait for an owner", "err", err)
	}
}

// waitKnown is what w's person could see when they asked.
func waitKnown(w store.InstallWait) knownRepos {
	if w.Many {
		return knownRepos{n: w.Have}
	}
	marks, ok := parseMarkList(w.Had)
	if !ok {
		return knownRepos{n: w.Have}
	}
	return knownRepos{marks: marks, n: len(marks)}
}

// readWaitAccount reads, behind the page, which account w's person asked
// an owner of, from the code host's pending install requests: only a
// request that person made, the newest. Nothing changes when it can't be
// read; the person's next visit tries again.
func readWaitAccount(s *Server, w store.InstallWait) {
	ws := installWaits(s)
	if s.App == nil || ws == nil || w.Account != "" {
		return
	}
	s.goBackground("first run: install wait account", func() {
		ctx, cancel := context.WithTimeout(context.Background(), waitAccountWait)
		defer cancel()
		list, err := s.App.InstallRequests(ctx)
		if err != nil {
			s.Log.Info("first run: couldn't read the pending install requests", "err", err)
			return
		}
		account, ok := ghapp.RequestedBy(list, w.UserID)
		if !ok {
			return
		}
		if err := ws.SetInstallWaitAccount(ctx, w.UserID, w.AskedAt, account); err != nil {
			s.Log.Warn("first run: couldn't save the account of the wait for an owner", "err", err)
		}
	})
}

// savedWaitRun is the first run while the person on r waits for an owner's
// yes (their saved wait), before being what they see now (mine). to is
// where setup goes on once a repository is new; with more repositories
// that can't be told apart, neither is set and Home shows them. Either
// ends the wait.
func savedWaitRun(ctx context.Context, s *Server, r *http.Request, mine []string) (fr *firstRun, to string) {
	w, ok := savedWait(ctx, s, r)
	if !ok {
		return nil, ""
	}
	fr, to, changed := s.waitingRun(ctx, r, mine, waitKnown(w), w.Account)
	if to != "" || changed {
		dropWait(ctx, s, r)
		return nil, to
	}
	fr.StopHref = stopWaitingPath
	readWaitAccount(s, w) // not known yet: this visit tries again
	return fr, ""
}

// stopWaiting is POST /start/stop-waiting: "Stop waiting" ends the
// person's wait, and Home offers the install again.
func stopWaiting(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dropWait(r.Context(), s, r)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

// installedRun is the first run just after repo was installed, with the
// line saying so.
func (s *Server) installedRun(ctx context.Context, r *http.Request, repo string) *firstRun {
	// Before the first run records its own events for repo, which would
	// make it look known.
	s.startWatching(ctx, repo)
	fr := s.firstRunFor(ctx, r, repo)
	fr.Notice = "Mergepace is installed on " + fr.Repo + "."
	return fr
}

// startTask is GET /start/task: "Write a first task". It opens the code
// host's new-issue page with the task label and a Paths: line for the
// folder the person picked from the repository's own folders (never typed:
// a folder that isn't in the list is refused).
func (s *Server) startTask(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.startRepo(r, s.myReposNow(r))
	if !ok || repo == "" {
		http.Error(w, "You can't open this repository. Go back and pick one of yours.", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	paths := ""
	if folder := r.URL.Query().Get("folder"); folder != "" {
		if !slices.Contains(s.firstFolders(ctx, repo), folder) {
			http.Error(w, "That folder isn't in "+repo+" any more. Go back and pick another.", http.StatusBadRequest)
			return
		}
		paths = folder + "/**"
	}
	label, err := s.taskLabel(ctx, repo)
	if err != nil || strings.TrimSpace(label) == "" {
		label = "agent-ready"
	}
	http.Redirect(w, r, newIssueLink(s.webBase(), repo, firstTaskBodyOf(paths, r.URL.Query().Get("example")), []string{label}), http.StatusSeeOther)
}

// firstTaskBody is the new issue's text: what to write, and, with a folder
// picked, the Paths: line agents are routed by.
func firstTaskBody(paths string) string {
	text := "Say what should change, in a few lines.\n\nDone when: say how to tell it's done.\n"
	if paths != "" {
		text += "\nPaths: " + paths + "\n"
	}
	return text
}

// firstFoldersMax bounds the folders "Write a first task" offers.
const firstFoldersMax = 50

// firstFolders are the top folders of repo's default branch, from the
// pickers' cached tree ("Write a first task" offers them); none when it
// can't be read.
func (s *Server) firstFolders(ctx context.Context, repo string) []string {
	t, ok := s.pickerTree(ctx, repo)
	if !ok || t == nil {
		return nil
	}
	var out []string
	for _, f := range t.Folders {
		if strings.Contains(f, "/") || strings.HasPrefix(f, ".") {
			continue
		}
		out = append(out, f)
		if len(out) == firstFoldersMax {
			break
		}
	}
	return out
}

// installed is GET /installed, where GitHub's Setup URL comes back after
// the app is installed (setup_action=install) or an organization's owner
// was asked to (setup_action=request). It forgets the person's cached
// repository list first, so the new repository shows at once. It never
// trusts installation_id: it names only a repository the signed-in person
// can see, and only one that is new (newRepos).
func (s *Server) installed(w http.ResponseWriter, r *http.Request) {
	if !s.firstRunOn() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	action := r.URL.Query().Get("setup_action")
	id, err := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	if err != nil || id <= 0 {
		id = 0
	}
	// What the person could see before: the repository to name is one
	// that is new since.
	var before knownRepos
	full := false
	switch {
	case s.Auth != nil:
		var known []string
		known, full = s.Auth.ForgetRepos(r)
		before = knownOf(known, -1)
	case action == "install" || action == "request":
		before, full = knownOf(s.myReposNow(r), -1), true // the App's list, before it is forgotten
	}
	if id > 0 && s.firstLabels.mayForget(s.Now()) {
		s.App.Forget(id)
	}
	if action != "install" && action != "request" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	mine := s.myReposNow(r)
	// Installed from New workspace: back there, where the account is now
	// one to pick (#1795). state is only compared, never shown.
	back := "/"
	if r.URL.Query().Get("state") == newOrgState {
		back = newOrgPath
	}
	var added []string
	if action == "install" {
		if added = s.newRepos(ctx, r, mine, before, full, id); len(added) == 0 {
			// Nothing new the person can see (an installation that isn't
			// theirs, or one they could see already): the home page says
			// what to do.
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
	}
	if s.RepoIDs != nil {
		for _, repo := range added {
			// The person is back before the installation event, which drops
			// it too (forgetRepoIDs).
			if _, err := s.RepoIDs.Cached(repo); errors.Is(err, github.ErrNoRepo) {
				s.RepoIDs.Forget(repo)
			}
		}
	}
	if action == "install" && back != "/" {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	d := s.page(r, pageData{Title: "Get started", Repos: mine})
	if action == "install" {
		q, title := joinQuestion(ctx, s, r, added[0])
		if q == nil {
			// An address that survives Back and a reload.
			http.Redirect(w, r, installedHref(added), http.StatusSeeOther)
			return
		}
		d.First = s.installedRun(ctx, r, added[0])
		d.First.ask(q, title)
	} else {
		// Asked for: wait from what the person sees now, saved with them
		// first so every device says so.
		saved := saveWait(ctx, s, r, mine)
		var to string
		if d.First, to, _ = s.waitingRun(ctx, r, mine, knownOf(mine, firstHadMax), ""); to != "" {
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		if saved {
			d.First.StopHref = stopWaitingPath
		}
	}
	d.Repo = d.First.Repo
	s.render(w, "home", "layout.html", d)
}

// installedHref is the lasting address of the first run just after the
// install: step 1 to pick from when two or more repositories are new (new=
// holds marks of them, never names), else step 2 for the one. installed=1
// only says so in the notice.
func installedHref(added []string) string {
	if len(added) < 2 {
		return firstRunHref(added[0], stepAgent) + "&installed=1"
	}
	list := added[:min(len(added), firstPickMax)]
	marks := make([]string, len(list))
	for i, m := range list {
		marks[i] = repoMark(m)
	}
	return firstRunHref(added[0], stepRepo) + "&new=" + strings.Join(marks, ",") + "&installed=1"
}

// firstPickNew turns step 1's pick into "Which one first?" over the
// repositories marked new (the install's), in mine's order. With fewer
// than two of them it leaves the pick as it was.
func firstPickNew(fr *firstRun, mine []string, q url.Values, repo string) {
	marks, ok := parseMarkList(q.Get("new"))
	if !ok || len(marks) == 0 {
		return
	}
	var list []string
	for _, m := range mine {
		if marks[repoMark(m)] && len(list) < firstPickMax {
			list = append(list, m)
		}
	}
	if len(list) < 2 {
		return
	}
	if !slices.Contains(list, repo) {
		repo = list[0]
	}
	fr.Pick = firstPick(list, repo)
	fr.Title = "Which one first?"
	fr.Line = "The others only watch until you open them."
}

// newRepos are mine's repositories that installation id just added, in
// mine's order. With a full list from before (full), they are the ones
// not in it. Without one (a fresh sign-in, or a list too long to keep),
// they are the installation's own repositories, as GitHub lists them for
// the person's token, that the person can see: never the id alone.
func (s *Server) newRepos(ctx context.Context, r *http.Request, mine []string, before knownRepos, full bool, id int64) []string {
	if full {
		added, _ := before.added(mine)
		return added
	}
	if s.Auth == nil || id == 0 {
		return nil
	}
	inst, err := s.Auth.InstallationRepos(ctx, r, id)
	if err != nil {
		return nil
	}
	var added []string
	for _, m := range mine {
		for _, i := range inst {
			if strings.EqualFold(m, i) {
				added = append(added, m)
				break
			}
		}
	}
	return added
}

// firstAccessWait is the longest the first run waits for the person's access
// to be read when none is kept (through pageWait): the page then answers
// without the edit-only parts, and the read ends behind it.
const firstAccessWait = 500 * time.Millisecond

// A kept "no" for the person's access is asked again after
// firstAccessFresh; one read may take firstAccessFetch; firstAccessMax
// bounds the people and repositories remembered.
const (
	firstAccessFresh = 10 * time.Second
	firstAccessMax   = 1000
	firstAccessFetch = 15 * time.Second
)

// firstCanEdit is whether the person may change repo's setup, for the first
// run's edit-only parts, from the access answer already kept: the page never
// waits long on the code host for it (#6292). With none kept it starts one
// read (once per person and repository for firstAccessFresh, with a cap) and
// waits for it only up to firstAccessWait; after that it is false (fails
// closed: no edit-only action shows on a guess) and the next load has the
// answer.
func (s *Server) firstCanEdit(ctx context.Context, r *http.Request, repo string) bool {
	if s.canEdit(withKeptHost(ctx), r, repo) {
		return true
	}
	if s.Auth == nil || s.App == nil {
		return false // the answer needs no code host: it is final
	}
	u := s.Auth.Current(r)
	if u == nil {
		return false
	}
	key := strings.ToLower(u.Login + "|" + repo)
	now := s.Now()
	l := &s.firstLabels
	l.mu.Lock()
	if at, ok := l.accessAt[key]; ok && now.Sub(at) < firstAccessFresh {
		l.mu.Unlock()
		return false
	}
	if l.accessAt == nil || len(l.accessAt) >= firstAccessMax {
		l.accessAt = map[string]time.Time{} // bounded: a later load simply asks again
	}
	l.accessAt[key] = now
	l.mu.Unlock()
	rc := r.Clone(context.WithoutCancel(ctx))
	done := make(chan bool, 1)
	s.goBackground("first run access", func() {
		bctx, cancel := context.WithTimeout(rc.Context(), firstAccessFetch)
		defer cancel()
		ok, err := s.editAccess(bctx, rc.WithContext(bctx), repo, false)
		done <- ok && err == nil
	})
	after := l.after
	if after == nil {
		after = time.After
	}
	select {
	case ok := <-done:
		return ok
	case <-after(pageWait(firstAccessWait)):
	case <-ctx.Done():
	}
	return false
}

// askAdminLink is the line at step 2 for someone who can't connect an
// agent themselves, with a link that opens a message to an admin.
func askAdminLink(web, repo string) *setupLink {
	v := url.Values{}
	v.Set("subject", "Please connect an agent to "+repo+" in Mergepace")
	v.Set("body", "Mergepace needs an admin of "+repo+" to connect an agent. Open "+web+firstRunHref(repo, stepAgent)+"&way=tasks and pick your agent.")
	mail := url.URL{Scheme: "mailto", Opaque: "", RawQuery: strings.ReplaceAll(v.Encode(), "+", "%20")}
	return &setupLink{Text: "Ask an admin of " + repo + " to connect an agent.", Href: mail.String()}
}

// firstRunBack is the Add an agent panel's way back to the first setup,
// when it was opened from there (?from=start).
type firstRunBack struct {
	BackHref string
	// NextHref is "Next: how careful", once an agent is connected.
	NextHref string
}

// firstRunBackFor is the panel's way back for repo; nil when it wasn't
// opened from the first setup.
func firstRunBackFor(s *Server, r *http.Request, repo string, q url.Values) *firstRunBack {
	if q.Get("from") != "start" || repo == "" || !s.firstRunOn() {
		return nil
	}
	b := &firstRunBack{BackHref: firstRunHref(repo, stepAgent) + "&way=tasks"}
	if s.firstRunFacts(r.Context(), repo).connected() {
		b.NextHref = firstRunHref(repo, stepCareful)
	}
	return b
}

// The first run's last screen, "Turn it on" (#1793; docs/design/app,
// "Get started"): a true list of what is ready and what is missing, each
// missing one with its button, and one button that turns Mergepace on. A row
// is ticked only when it is true: it is read from what the server holds, never
// from a step the person pressed through.

// firstOn is the last screen.
type firstOn struct {
	// Rows is the true list: installed, the agent, the tests, the label.
	Rows []uiRow
	// Turn is the one press that turns it on (fields, the person's right to
	// press it, and its "Looser:" question); nil once it is on.
	Turn *firstLand
	// Own is "I merge myself", the other way to turn it on, under the button.
	Own *uiAction
	// On: agents get tasks already.
	On bool
	// Tasks are the three ready examples of "Write a first task".
	Tasks []*uiAction
}

// Words of the last screen.
const (
	firstOnPress    = "Turn it on"
	firstOnLine     = "Agents get tasks, and Mergepace merges what your rules allow. You can pause it on Today."
	firstOnNoAgent  = "One thing is missing: no agent is connected, so nothing starts yet."
	firstOnNoTests  = "No tests yet: nothing merges until they run."
	firstOnOwnLabel = "I'll merge myself"
)

// firstOnScreen fills in the last screen: the title, the true list and the
// one button. It reads only what the server holds.
func firstOnScreen(ctx context.Context, s *Server, r *http.Request, fr *firstRun, f firstFacts) {
	fr.Title = firstOnPress
	mode, known := s.modeOf(fr.Repo)
	on := &firstOn{On: known && mode != settings.ModeWatch}
	fr.On = on
	on.Rows = firstOnRows(fr, f)
	on.Tasks = firstTaskExamples(fr.Repo)
	if on.On {
		fr.Title = "It's on"
		fr.Line = "Agents get tasks, and Mergepace merges what your rules allow. You can pause it on Today."
		return
	}
	fr.Line = firstOnLine
	if f.gave != "" {
		fr.Line = "Would have " + f.gave + ". Mergepace is only watching: turn it on below when you're happy with what it would do."
	}
	on.Turn = firstTurnFor(ctx, s, r, fr.Repo, panels.Result{}, turnOn)
	if on.Turn.Can {
		own := uiPostAction(firstOnOwnLabel, on.Turn.Post)
		for _, fld := range on.Turn.Fields {
			if fld.Name == "mode" {
				fld.Value = settings.ModeHandOut
			}
			own.Fields = append(own.Fields, fld)
		}
		own.Plain, own.Quiet = true, true
		on.Own = own
	}
}

// firstOnRows is the true list for repo. The agent row is left out where no
// agent is needed (the person's agents open pull requests themselves, or
// Mergepace lands them by label).
func firstOnRows(fr *firstRun, f firstFacts) []uiRow {
	done := &uiPill{Text: "Done", Tone: toneOK}
	todo := &uiPill{Text: "To do", Tone: toneWarn}
	rows := []uiRow{{Title: "Installed", Line: "Mergepace is installed on " + fr.Repo + ".", Pill: done}}
	if fr.Way != wayOwn && f.land == "" {
		switch {
		case f.connectedNow():
			rows = append(rows, uiRow{Title: "Agent connected", Line: cmpOr(shownName(f.agent), "An agent") + " asked for work lately.", Pill: done})
		default:
			rows = append(rows, uiRow{Title: "No agent is connected", Line: firstOnNoAgent, Pill: todo,
				Action: &uiAction{Label: connectAgent, Href: agentsAt(fr.Repo, agentspage.Add)}})
		}
	}
	switch {
	case f.testsOK:
		rows = append(rows, uiRow{Title: "Tests run", Line: "Test results arrive on pull requests here.", Pill: done})
	case f.testsKnown:
		rows = append(rows, uiRow{Title: "No tests yet", Line: firstOnNoTests, Pill: todo,
			Action: &uiAction{Label: "See how to add tests", Href: setupAt(fr.Repo) + "#setup-" + setupcheck.KeyTests}})
	default:
		rows = append(rows, uiRow{Title: "Tests not checked yet", Line: "Mergepace hasn't looked for test results here yet. Nothing merges until they run.", Pill: todo,
			Action: &uiAction{Label: "Open Setup", Href: setupAt(fr.Repo)}})
	}
	if f.labelOK || f.taken() {
		rows = append(rows, uiRow{Title: "Task label ready", Line: "Agents take issues with the label " + f.label + ".", Pill: done})
	} else {
		rows = append(rows, uiRow{Title: "The label " + f.label + " is missing", Line: "Agents take issues with this label. Turn it on makes it, or make it now.", Pill: todo,
			Action: &uiAction{Label: "Create the label", Href: setupAt(fr.Repo) + "#setup-" + setupcheck.KeyTaskLabel}})
	}
	return rows
}

// startOn is POST /r/{owner}/{name}/start/on: the last screen's one press.
// It turns Mergepace on as a save with every check a panel's save makes
// (admins only, asked fresh, "Looser:" first) and, once that is saved, makes
// the task label when it is missing.
func startOn(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		startTurn(s, w, r, turnOn, firstOnLabel(s))
	}
}

// firstOnLabel makes repo's task label when it is missing, after the save.
// It returns why not, "" when it is there. The save checked that the person
// is an admin before this runs.
func firstOnLabel(s *Server) func(ctx context.Context, repo string, r *http.Request) string {
	return func(ctx context.Context, repo string, r *http.Request) string {
		if s.GitHub == nil || s.firstRunFacts(ctx, repo).labelOK {
			return ""
		}
		status, problem := s.createTaskLabel(ctx, repo, s.user(r))
		if status == 0 {
			s.firstLabels.done(repo, s.Now())
			return ""
		}
		return "Mergepace is on, but the label couldn't be made. " + problem
	}
}

// firstTaskExamples are the three links that start a first task.
func firstTaskExamples(repo string) []*uiAction {
	out := make([]*uiAction, 0, len(route.Examples))
	for _, e := range route.Examples {
		out = append(out, &uiAction{Label: e.Title + " ↗", Href: "/start/task?repo=" + url.QueryEscape(repo) + "&example=" + e.ID})
	}
	return out
}

// firstTaskBodyOf is a new first task's text: the example named, or the plain
// prompt when none was picked (or the name is none of the three).
func firstTaskBodyOf(paths, example string) string {
	if body, ok := route.ExampleBody(example, paths); ok {
		return body
	}
	return firstTaskBody(paths)
}
