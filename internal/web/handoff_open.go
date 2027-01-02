package web

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Opening a pending hand-off's pull request (#6283, part 4 of #6213). A
// builder pushed its work but couldn't open the pull request, and gave its
// claim back with the branch (handoff_pending.go). The branch of a run that
// stopped without handing it over isn't one (route.Handoff.Unfinished). With
// handoff.open_pull_request on for the repository (on by default where
// agents may take tasks, once the repository was told: #1917), Mergepace
// opens that pull request itself, from
// the branch it saved for the task to the default branch, through the
// same code host calls as a setup change (repochange.go's changeHost).
//
// When: at once when the hand-off is saved (release_claim), and again on
// the decisions that follow the repository's events (the router tells
// OnHandoffsWaiting the hand-offs still waiting). No timer of its own:
// the decisions Mergepace already makes are the backstop, and a try
// without an event since the last one waits handoffOpenBackstop. Each try
// is counted in the database with the hand-off (HandoffTryStore), so a
// restart or another server copy never tries sooner or more than
// handoffOpenMost times; after that the Today line (#6264) stays, with its
// one next action.
//
// What: the title is the task's title, the body "Fixes #N" (or the task's
// ref) and one line saying Mergepace opened it for the builder that pushed
// the branch. The builder's why line is outside text and never copied in.
// A pull request someone else opened from the branch first is taken as
// the one. Once the pull request is open, the hand-off ends as before: the
// open pull requests' list shows it.
//
// Off, unreadable settings, no code host or no saved tries: nothing is
// written (fail closed).

// HandoffTryStore counts the tries at opening the hand-offs' pull requests
// (*store.DB is one).
type HandoffTryStore interface {
	TakeHandoffTry(ctx context.Context, repo, task, branch string, t store.HandoffTry) (bool, error)
	NoteHandoffError(ctx context.Context, repo, task, branch, why string) error
}

const (
	// handoffOpenMost is how many tries a hand-off's pull request gets.
	handoffOpenMost = 5
	// handoffOpenBackstop is the least time between two tries with no
	// event in between.
	handoffOpenBackstop = 10 * time.Minute
	// handoffOpenBurst is the least time between two tries, so a burst of
	// events makes one.
	handoffOpenBurst = time.Minute
	// handoffLooksMax bounds the hand-offs this copy remembers looking at.
	handoffLooksMax = 2000
)

// handoffLook is one hand-off this copy looked at.
type handoffLook struct{ repo, task string }

func handoffLookOwner(k handoffLook) string { return ownerOf(k.repo) }

// handoffLooks is when this copy last started a try for each hand-off, so
// the decisions in a burst start one, not one each, before the database is
// asked.
func (s *Server) handoffLooks() *listcache.LRU[handoffLook, time.Time] {
	return s.per.handoffLooks.get(func() *listcache.LRU[handoffLook, time.Time] {
		return listcache.NewLRU[handoffLook, time.Time](handoffLooksMax, handoffLooksMax/10, handoffLookOwner)
	})
}

// handoffTryStore is where the tries are counted: the router's hand-off
// store when it counts them, else the database; nil when there is none.
func (s *Server) handoffTryStore() HandoffTryStore {
	if s.Router != nil {
		if t, ok := s.Router.Handoffs.(HandoffTryStore); ok {
			return t
		}
	}
	if t, ok := s.handoffs().(HandoffTryStore); ok {
		return t
	}
	return nil
}

// handoffOpenOn says whether Mergepace opens repo's hand-offs' pull
// requests now: handoff.open_pull_request is on, and where it is on only
// by default, the repository was told (newDefaultTold: the first ask saves
// the notice line and answers no). Anything that can't be read counts as
// off (fail closed) for what is written now.
func (s *Server) handoffOpenOn(repo string) bool {
	on, byDefault, err := handoffOpenState(context.Background(), s, repo)
	if err != nil || !on {
		return false
	}
	return !byDefault || newDefaultTold(context.Background(), s, repo, newdefaults.HandoffOpen)
}

// handoffOpenSetting says whether handoff.open_pull_request is on for repo,
// by a person or by Mergepace's default, reading only what is saved about
// the notice (newdefaults.Coming), with the read's error kept, so a setting
// that can't be read is not told as "off" (#6573): the hand-off stays saved
// and the next decision tries again.
func (s *Server) handoffOpenSetting(repo string) (bool, error) {
	on, _, err := handoffOpenState(context.Background(), s, repo)
	return on, err
}

// errHandoffUnread is a part of handoff.open_pull_request's default that
// can't be read just now: the mode, or the repository's own file.
var errHandoffUnread = errors.New("can't tell yet whether handoff.open_pull_request is on by default here")

// handoffFacts are what decide handoff.open_pull_request for a repository
// (defaults design, #1917).
type handoffFacts struct {
	// cfg is the repository's settings, its own file's on top.
	cfg config.Config
	// offHere: a person turned it off on the repository's page, or on the
	// notice (settings.Settings' OpenPullsOff).
	offHere bool
	// mode is the repository's mode, where known.
	mode      string
	modeKnown bool
	// fileRead: the repository's own file was read (or this server reads
	// none), so a false in it counts.
	fileRead bool
}

// state is whether the facts turn it on, and whether only by default.
// Somebody's choice wins: on in the server's file, the repository's page or
// its own file; off in the server's file, the repository's own file, or on
// its page. Otherwise it is on where agents may take tasks (Hand out work or
// Full). In Watch only it is off; while the mode or the file can't be read,
// err says so (fail closed). The caller still checks the notice
// (newdefaults.Coming or Gate) where it is on only by default.
func (f handoffFacts) state() (on, byDefault bool, err error) {
	switch {
	case f.cfg.Handoff.OpenPullRequest:
		return true, false, nil
	case !f.cfg.HandoffOpenDefault() || f.offHere:
		return false, false, nil
	case !f.modeKnown || !f.fileRead:
		return false, false, errHandoffUnread
	case f.mode == settings.ModeWatch:
		return false, false, nil
	}
	return true, true, nil
}

// handoffComing is state, with the notice read where it is on only by
// default: not once it was answered off, nor while it can't be read.
func handoffComing(ctx context.Context, s *Server, repo string, f handoffFacts) (on, byDefault bool, err error) {
	on, byDefault, err = f.state()
	if !on || !byDefault {
		return on, byDefault, err
	}
	c, cancel := context.WithTimeout(ctx, pageWait(newDefaultsWait))
	defer cancel()
	return newdefaults.Coming(c, newDefaultsOf(s), repo, newdefaults.HandoffOpen), true, nil
}

// handoffOpenState is handoffComing for repo, read as the router reads its
// settings (ConfigOf, which reads the repository's own file when it is
// due).
func handoffOpenState(ctx context.Context, s *Server, repo string) (on, byDefault bool, err error) {
	if s.Router == nil {
		return false, false, nil
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return false, false, err
	}
	f := handoffFacts{cfg: cfg, fileRead: true}
	if s.Settings != nil {
		f.offHere = bool(s.Settings.For(repo).OpenPullsOff)
	}
	if cfg.HandoffOpenDefault() && !f.offHere {
		f.mode, f.modeKnown = s.modeOf(repo)
		if s.RepoFiles != nil {
			// A false in the repository's own file turns the default off,
			// so the file must have been read (RepoFileSettings reads it).
			f.fileRead = s.Now().Sub(s.repoAlertsFor(ctx, repo, statusIssueFresh).at) < statusIssueFresh
		}
	}
	return handoffComing(ctx, s, repo, f)
}

// handoffSaved starts a try at opening the pull request of h, just saved
// for repo (release_claim's pushed_branch). title is the task's title as
// the branch was checked against it (the claim's release drops the cached
// list before the try runs).
func (s *Server) handoffSaved(repo string, h route.Handoff, title string) {
	on, err := s.handoffOpenSetting(repo)
	if err != nil {
		// The hand-off is saved: the next decision's handoffsWaiting
		// tries once the setting can be read.
		s.Log.Warn("hand-off: couldn't read handoff.open_pull_request, its pull request waits", "repo", repo, "task", h.Task, "err", err)
		return
	}
	if !on {
		return
	}
	s.handoffLooks().Put(handoffLook{strings.ToLower(repo), strings.ToLower(h.Task)}, s.Now())
	s.goBackground("hand-off pull request", func() { s.openHandoff(context.Background(), repo, h, time.Time{}, title) })
}

// handoffsWaiting is the router's OnHandoffsWaiting: after a decision,
// repo's hand-offs still waiting, and when its last event arrived. It
// starts a try for each this copy didn't look at in the last
// handoffOpenBurst; the database says whether one is due.
func (s *Server) handoffsWaiting(repo string, waiting []route.Handoff, event time.Time) {
	if !s.handoffOpenOn(repo) {
		return
	}
	looks, now := s.handoffLooks(), s.Now()
	for _, h := range waiting {
		if h.Unfinished() {
			continue // the next builder finishes it first
		}
		k := handoffLook{strings.ToLower(repo), strings.ToLower(h.Task)}
		if at, ok := looks.Get(k); ok && now.Sub(at) < handoffOpenBurst && !now.Before(at) {
			continue
		}
		looks.Put(k, now)
		s.goBackground("hand-off pull request", func() { s.openHandoff(context.Background(), repo, h, event, "") })
	}
}

// openHandoff makes one try at opening h's pull request in repo, when the
// setting is on and the saved tries allow one (event: when the
// repository's last event arrived, zero for none; title: the task's, ""
// to look it up), and saves how it went.
func (s *Server) openHandoff(ctx context.Context, repo string, h route.Handoff, event time.Time, title string) {
	if !s.handoffOpenOn(repo) || h.Branch == "" || h.Task == "" {
		return
	}
	host, tries := s.changeHostOf(), s.handoffTryStore()
	if host == nil || tries == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	now := s.Now()
	ok, err := tries.TakeHandoffTry(ctx, repo, h.Task, h.Branch, store.HandoffTry{Now: now, Most: handoffOpenMost,
		Backstop: now.Add(-handoffOpenBackstop), Event: event, Burst: now.Add(-handoffOpenBurst)})
	if err != nil {
		s.Log.Warn("hand-off: couldn't count a try at opening its pull request", "repo", repo, "task", h.Task, "err", err)
		return
	}
	if !ok {
		return // not due, tried enough, taken by another copy, or ended
	}
	why := s.openHandoffPull(ctx, host, repo, h, title)
	if err := tries.NoteHandoffError(ctx, repo, h.Task, h.Branch, why); err != nil {
		s.Log.Warn("hand-off: couldn't save how opening its pull request went", "repo", repo, "task", h.Task, "err", err)
	}
}

// openHandoffPull opens the pull request from h's branch to repo's default
// branch, or finds the one already open from it: "" when one is open, else
// why not in plain words (no secret).
func (s *Server) openHandoffPull(ctx context.Context, host changeHost, repo string, h route.Handoff, title string) string {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "the repository's name can't be read"
	}
	if pr, open, err := host.OpenPullFrom(ctx, owner, name, h.Branch); err != nil {
		return changeErrorLine(err)
	} else if open {
		s.Log.Info("hand-off: its pull request is open already", "repo", repo, "task", h.Task, "pr", pr.Number)
		return ""
	}
	base, _, err := host.DefaultHead(ctx, owner, name)
	if err != nil {
		return changeErrorLine(err)
	}
	if base == h.Branch {
		return "the branch is the default branch"
	}
	title, body := s.handoffPullText(repo, h.Task, title, handoffProgram(ctx, s.TaskClaims, repo, h.Task))
	pr, err := host.CreatePull(ctx, owner, name, h.Branch, base, title, body)
	if err != nil {
		// Opened meanwhile (by the builder, a person or another copy).
		if p, found, ferr := host.OpenPullFrom(ctx, owner, name, h.Branch); ferr == nil && found {
			s.Log.Info("hand-off: its pull request is open already", "repo", repo, "task", h.Task, "pr", p.Number)
			return ""
		}
		s.Log.Warn("hand-off: couldn't open its pull request", "repo", repo, "task", h.Task, "err", err)
		return changeErrorLine(err)
	}
	s.Log.Info("hand-off: pull request opened", "repo", repo, "task", h.Task, "pr", pr.Number)
	if s.Events != nil {
		// Only a pull request Mergepace opened itself, never one it found
		// open, counts as an agent's when the App wrote it (appagent.go).
		s.Events.Add(events.Event{Repo: repo, Kind: events.HandoffPROpened, PR: pr.Number, Task: h.Task, Detail: h.Branch})
	}
	return ""
}

// handoffProgram is the program the agent of task's newest claim runs
// (its claim_granted event's, read with taskClaims, #1800), for the pull
// request's line: "" when no claim is saved, it named none, or the claims
// can't be read (the line then reads as before).
func handoffProgram(ctx context.Context, taskClaims func(ctx context.Context, repo string, tasks []string) ([]events.Event, error), repo, task string) string {
	if taskClaims == nil {
		return ""
	}
	claims, err := taskClaims(ctx, repo, []string{task})
	if err != nil || len(claims) == 0 {
		return ""
	}
	return claims[0].Program // newest first
}

// handoffIssue is a task ref that is an issue.
var handoffIssue = regexp.MustCompile(`^#[1-9][0-9]{0,9}$`)

// handoffOpenedLine is the body's line saying why Mergepace opened it.
const handoffOpenedLine = "An agent finished this task but isn't allowed to open pull requests, so Mergepace opened it."

// handoffOpenedLineFor is handoffOpenedLine naming the program the agent
// runs ("Codex finished this task. Mergepace opened the pull request,
// because the agent can't."), or handoffOpenedLine when program isn't a
// plain name (agentname.Program).
func handoffOpenedLineFor(program string) string {
	if p := agentname.Program(program); p != "" {
		return p + " finished this task. Mergepace opened the pull request, because the agent can't."
	}
	return handoffOpenedLine
}

// maxHandoffTitle is the longest title taken from the task.
const maxHandoffTitle = 200

// handoffPullText is the title and body of task's pull request: the task's
// title (title, or as the cached list has it; one line of plain text, else
// one made from the ref), and "Fixes #N" (or the task's ref) with
// handoffOpenedLine. Nothing the builder sent is in them.
func (s *Server) handoffPullText(repo, task, title, program string) (string, string) {
	ref := task
	if title == "" && s.Router != nil {
		if t, ok := s.Router.HandedOutTask(repo, task); ok {
			ref, title = t.Ref, t.Title
		}
	}
	title = strings.Join(strings.Fields(title), " ")
	if r := []rune(title); len(r) > maxHandoffTitle {
		title = string(r[:maxHandoffTitle-1]) + "…"
	}
	if title == "" || !route.PlainText(title) {
		title = "Finish " + ref
	}
	link := "Task " + ref + "."
	if handoffIssue.MatchString(ref) {
		link = "Fixes " + ref
	}
	m := message.Message{
		Why:    handoffOpenedLineFor(program),
		Next:   "it needs the same checks and review as any other pull request.",
		Detail: []string{"Opened from the branch the agent pushed. Setting: `handoff.open_pull_request`."},
	}
	return title, link + "\n\n" + message.PullRequest(m).Body + "\n"
}
