package web

// The mode (trust design, section 1; #1015): what Mergepace does in a
// repository.
//   - Watch only: it reads and decides everything and acts on nothing. No
//     merges, no agent starts, no hand-outs (next_task waits with the
//     reason watch_only), a neutral check, and a "would have" event for
//     each decision it would have acted on.
//   - Hand out work: tasks are handed out and agents start, but nothing
//     merges through Mergepace: its own merges are off, can_merge says
//     people merge, the builder text says never to merge, and an agent's
//     account merging an agent pull request is flagged.
//   - Full: as before modes existed (the default for a repository with no
//     saved mode).
// The mode is a repository setting (settings.Settings.Mode), changed only
// here, by an admin: going looser shows "Looser:" first.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// WhyWatchOnly is the Why code of next_task's and claim_task's answer in
// Watch only.
const WhyWatchOnly = "watch_only"

// modeOf is repo's mode in force, and whether it could be read: while
// saved settings load, or while the repository's ID can't be checked, it
// can't. Callers then hold what the mode could hold (merges, hand-outs,
// starts), and never make the check neutral, which would let people merge
// what the rules hold (fail closed both ways). Without a settings store
// every repository is in the server file's mode (Full when it sets none).
func (s *Server) modeOf(repo string) (mode string, known bool) {
	if s.Settings == nil {
		return fileMode(s.Config, ""), true
	}
	_, st, err := s.pauseChecked(repo)
	return s.modeFrom(st, err)
}

// modeShown is repo's mode for what its pages show (the Overview's "would
// have" section), read as pauseShown reads the pause: with the
// repository's ID only as kept in memory (keptIDsOnly), so a page never
// waits on a slow code host for it (#3373). While no ID is kept, or the
// saved row has none yet, it is the mode saved under the name, and the
// next page load reads it by ID again. known is false while it can't be
// told (settings loading, or their levels unreadable): the page then
// leaves out what depends on it. Only pages read it so: merging, handing
// out and starting read modeOf, with a checked ID, and hold while it can't
// be read.
func (s *Server) modeShown(ctx context.Context, repo string) (mode string, known bool) {
	if s.Settings == nil {
		return fileMode(s.Config, ""), true
	}
	if !s.settingsReady() {
		return settings.ModeWatch, false
	}
	st, _, err := s.settingsChecked(keptIDsOnly(ctx), repo)
	if settingsUnknown(err) {
		return fileMode(s.Config, s.Settings.For(repo).Mode), true
	}
	if !settingsStop(err) {
		err = nil // replaced: the defaults, as pauseChecked reads them
	}
	return s.modeFrom(st, err)
}

// modeFrom is modeOf with the repository's settings already read
// (pauseChecked's st and err), so a caller that has them reads them once.
func (s *Server) modeFrom(st settings.Settings, err error) (mode string, known bool) {
	switch {
	case s.Settings == nil:
		return fileMode(s.Config, ""), true
	case err == nil:
		return st.ModeNow(), true
	}
	return settings.ModeWatch, false
}

// fileMode is a repository's mode in force from own, the mode it saved ("" for
// none), under the server file's mode: and lock.mode (#1160), as levels
// resolve them: open keeps own when it saved one, stricter keeps the
// stricter of both, locked (or a lock Mergepace can't read) the server's.
// A repository that saved none is in the server's mode (Full when the file
// sets none, as before), and a mode Mergepace can't read is Watch only.
func fileMode(c config.Config, own string) string {
	server := c.ServerMode()
	lock := c.Lock.Mode("mode")
	switch {
	case own == "":
		return settings.CleanMode(server)
	case lock == config.LockOpen:
		return settings.CleanMode(own)
	case lock == config.LockStricter:
		return settings.StricterMode(server, own)
	}
	return settings.CleanMode(server)
}

// fileModeRefuses is why a repository can't pick mode under the server
// file's lock.mode, or "" when it can: locked allows only the server's
// mode, stricter only it or a stricter one.
func fileModeRefuses(c config.Config, mode string) string {
	server := c.ServerMode()
	switch c.Lock.Mode("mode") {
	case config.LockOpen:
		return ""
	case config.LockStricter:
		if settings.ModeRank(mode) <= settings.ModeRank(server) {
			return ""
		}
		return "This server's settings keep every repository in " + settings.ModeName(server) + " or stricter. Pick " + settings.ModeName(server) + " or a stricter mode, or ask whoever runs the server."
	}
	if settings.CleanMode(mode) == settings.CleanMode(server) {
		return ""
	}
	return "Locked by this server's settings: every repository is in " + settings.ModeName(server) + ". Whoever runs the server can change it."
}

// watching says repo is in Watch only, or its mode can't be read.
func (s *Server) watching(repo string) bool {
	m, known := s.modeOf(repo)
	return !known || m == settings.ModeWatch
}

// watchWords is what answers say in Watch only.
func watchWords(repo string) string {
	return "Mergepace is only watching " + repo + ": it hands out no work, starts no agents and merges nothing."
}

// peopleMergeWords is what answers say in Hand out work.
func peopleMergeWords(repo string) string {
	return "People merge in this mode: Mergepace hands out work in " + repo + " but neither it nor agents merge."
}

// modeTurnOn is how a person turns more on.
const modeTurnOn = "An admin turns it on on the repository's Merging page."

// turnOnNeed is Today's Needs you item in Watch only. Mode is the mode its
// "Turn on" asks for; "" for a viewer who isn't an admin.
type turnOnNeed struct{ Mode string }

// turnOnMode is the mode Today's "Turn on" asks for: the one the newest
// change to Watch only took over from (kept are the repository's kept-longer
// events, in any order), so turning Mergepace on again gives back what was
// on; else, and while the server's settings refuse that one, takeTasksMode.
func turnOnMode(c config.Config, kept []events.Event) string {
	var last events.Event
	for _, e := range kept {
		if e.Kind == events.ModeChanged && e.At.After(last.At) {
			last = e
		}
	}
	if last.Detail == settings.ModeFull+" "+settings.ModeWatch && fileModeRefuses(c, settings.ModeFull) == "" {
		return settings.ModeFull
	}
	return takeTasksMode
}

// modeNote is what a mode picked on Today answers with there (proposalNote):
// what Mergepace does now, with Undo back to was; the "Looser:" question;
// or why nothing changed (err, setMode's).
func modeNote(repo, was, mode string, err error) *proposalNote {
	post := repoPath(repo) + "/mode"
	var need *errModeNeedsConfirm
	switch {
	case errors.As(err, &need):
		return &proposalNote{Ask: &proposalAsk{Say: looser.Mode(mode), Post: post, Fields: []levelField{{"mode", mode}},
			Lines: need.lines, Confirm: looserKey(need.lines)}}
	case err != nil:
		return &proposalNote{Problem: err.Error()}
	}
	n := &proposalNote{Saved: "Saved. " + modeTexts[mode]}
	if mode == settings.ModeHandOut {
		n.Link, n.LinkText = mergingAt(repo, "who"), "Let it merge too"
	}
	if was != mode {
		n.Undo = &proposalUndo{Action: post, HX: true, Fields: []levelField{{"mode", was}}}
	}
	return n
}

// watchResultFor is next_task's and claim_task's answer in Watch only; ok
// false otherwise. A mode that can't be read is left to pausedResult,
// which holds then too. It is given repo's mode already read (m, known:
// modeOf or modeFrom).
func watchResultFor(repo, m string, known bool) (res route.Result, ok bool) {
	if !known || m != settings.ModeWatch {
		return route.Result{}, false
	}
	return route.Result{Status: route.Wait, Why: WhyWatchOnly,
		Reason: "Watching only: no task yet in " + repo + ". The connection works, and Mergepace gives out work once an admin turns it on on the repository's Merging page. Stop now and don't ask again in a loop."}, true
}

// modeMerge turns ans into "don't merge" in Watch only and Hand out work
// (or while the mode can't be read): can_merge never says yes then. The
// rule that matched stays, and when it doesn't allow the merge either, its
// words follow.
func (s *Server) modeMerge(ans *mergeAnswer) {
	m, known := s.modeOf(ans.Repo)
	if known && m == settings.ModeFull {
		return
	}
	why, needs := peopleMergeWords(ans.Repo), "A person merges it on the code host, or an admin picks Mergepace under “Who merges?” on the repository's Merging page."
	switch {
	case !known:
		why, needs = "Mergepace can't read this repository's mode just now, so nothing merges through it.", "Ask again in a few minutes."
	case m == settings.ModeWatch:
		why, needs = watchWords(ans.Repo), "A person merges it on the code host, or an admin picks Mergepace under “Who merges?” on the repository's Merging page."
	}
	if !ans.Allowed && strings.TrimSpace(ans.Why) != "" {
		why += " The rules say too: " + ans.Why
	}
	ans.Allowed, ans.MergeWith, ans.WaitsForCI = false, "", false
	ans.Why, ans.Needs = why, needs
}

// builderText is the builder role text start_info gives for repo (all of
// it, or only the steps of sc), with
// the repository's own question label (tasks.question_label) and most
// minutes per run (textLimits). Outside Full (or while the mode can't be
// read) people merge, so it says never to merge.
func (s *Server) builderText(ctx context.Context, repo string, sc ...prompts.Scope) string {
	m, known := s.modeOf(repo)
	return prompts.BuilderScoped(repo, s.questionLabel(repo), !known || m != settings.ModeFull, s.textLimits(ctx, repo), scopeOf(sc))
}

// reviewerText is the reviewer role text start_info gives for repo, with
// its most reviews per run (textLimits).
func (s *Server) reviewerText(ctx context.Context, repo string) string {
	return prompts.ReviewerWith(repo, s.textLimits(ctx, repo))
}

// textLimits are repo's limits per run as the role texts name them (#2866):
// most minutes and most reviews per run from the settings in force. While
// settings at levels are off, or can't be read, the texts name the
// defaults: the limits themselves are still checked at each of the run's
// calls (runLimits), which answer run_limit whatever the text says.
func (s *Server) textLimits(ctx context.Context, repo string) prompts.Limits {
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return prompts.Limits{}
	}
	l := lv.eff.Limits()
	return prompts.Limits{RunMinutes: l.RunMinutes, RunReviews: l.RunReviews, RunTasks: l.RunTasks}
}

// ---- "Would have" events --------------------------------------------------

// noteWouldHave records what Mergepace would have done in Watch only, at
// most once per key each UTC day: the key carries the day, since AddOnce
// keeps its keys until its cap pushes them out, and the same event already
// recorded that day isn't recorded again (across a restart too, from the
// events kept). The look-back starts at the day's midnight, not 24 hours
// ago, so yesterday's event never hides today's. So a decision that stays
// true, such as "started a builder to fix main", is recorded again each
// day, never only once per server run.
func (s *Server) noteWouldHave(repo, key string, e events.Event) {
	e.Repo, e.Kind = repo, events.WouldHave
	now := s.Now().UTC()
	if e.At.IsZero() {
		e.At = now
	}
	day := now.Truncate(24 * time.Hour)
	s.Events.AddOnce(e, "would_have:"+day.Format(time.DateOnly)+":"+key, day)
}

// wouldMerge records "Would have merged #N (rule: …)" for ans, which
// Mergepace would merge now in Full.
func (s *Server) wouldMerge(ans mergeAnswer) {
	name := strings.TrimSpace(ans.Name)
	if name == "" {
		name = "Everything else"
	}
	s.noteWouldHave(ans.Repo, fmt.Sprintf("merge:%d:%s", ans.PR, ans.Head),
		events.Event{PR: ans.PR, Detail: fmt.Sprintf("merged #%d (rule: %s)", ans.PR, capText(name, 80))})
}

// Watch only's sweep of the starts and hand-outs it would have made.
const (
	// watchSweepEvery is how often the repositories in Watch only are
	// looked at.
	watchSweepEvery = 5 * time.Minute
	// watchSweepRepos bounds the repositories one sweep looks at.
	watchSweepRepos = 200
	// watchRepoWait bounds one repository's look.
	watchRepoWait = 30 * time.Second
)

// watchState keeps one Watch only sweep running at a time, and which turn
// it is.
type watchState struct {
	mu      sync.Mutex
	running bool
	turn    int
}

// startWatchSweep starts a sweep in the background, unless one still runs.
func (s *Server) startWatchSweep(ctx context.Context) {
	w := &s.watchSweeps
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	w.running = true
	turn := w.turn
	w.turn++
	w.mu.Unlock()
	s.goBackground("watch only", func() {
		defer func() {
			w.mu.Lock()
			w.running = false
			w.mu.Unlock()
		}()
		s.watchSweep(ctx, turn)
	})
}

// watchedRepos lists the repositories in Watch only (saved so), at most
// watchSweepRepos, starting at a different place each sweep so a long list
// is covered over several sweeps.
func (s *Server) watchedRepos(turn int) []string {
	if s.Settings == nil {
		return nil
	}
	var out []string
	for _, st := range s.Settings.All() {
		if st.ModeNow() == settings.ModeWatch {
			out = append(out, st.Repo)
		}
	}
	if len(out) <= watchSweepRepos {
		return out
	}
	start := (turn * watchSweepRepos) % len(out)
	pick := make([]string, 0, watchSweepRepos)
	for i := 0; i < watchSweepRepos; i++ {
		pick = append(pick, out[(start+i)%len(out)])
	}
	return pick
}

// watchSweep records, for each repository in Watch only, the agents
// Mergepace would have started and the task it would have handed out,
// decided as the dispatcher decides (dispatch.Decide) from the same facts,
// as if a launcher of every role and tier were set up.
func (s *Server) watchSweep(ctx context.Context, turn int) {
	for _, repo := range s.watchedRepos(turn) {
		if ctx.Err() != nil {
			return
		}
		if !s.stillWatched(repo) {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, watchRepoWait)
		s.watchRepo(rctx, repo)
		cancel()
	}
}

// stillWatched says repo is in Watch only and not paused, asked again as
// the sweep reaches it: a mode changed since the list was read counts, and
// a paused repository would have started nothing either. A mode or pause
// that can't be read skips it.
func (s *Server) stillWatched(repo string) bool {
	if m, known := s.modeOf(repo); !known || m != settings.ModeWatch {
		return false
	}
	p, known := s.pauseOf(repo)
	return known && p == nil
}

// watchRepo is watchSweep for one repository.
func (s *Server) watchRepo(ctx context.Context, repo string) {
	if s.Router == nil {
		return
	}
	// Without CI read again: only a start Mergepace makes needs that (#910),
	// and the sweep may look at watchSweepRepos repositories every
	// watchSweepEvery. So a "would have started a builder (CI failing)" may
	// name a head whose CI has since passed; that is fine for "would have".
	facts, err := s.repoFacts(ctx, repo, false)
	if err != nil {
		s.Log.Debug("watch only: couldn't read what would start", "repo", repo, "err", err)
		return
	}
	if facts.Repo == "" {
		facts.Repo = repo
	}
	d := dispatch.Decide(dispatch.Facts{Now: s.Now(), RepoFacts: facts, StartFacts: watchStartFacts(facts)})
	for _, req := range d.Starts {
		s.wouldStart(ctx, repo, req)
	}
}

// watchStartFacts are the start facts of a repository in Watch only: its
// daily budget, nothing started today, and a launcher of every role and
// tier, so the decision is the one Mergepace would make once turned on.
func watchStartFacts(f dispatch.RepoFacts) dispatch.StartFacts {
	budget := f.DailyStarts
	if budget <= 0 {
		budget = dispatch.DefaultBudget
	}
	tiers := map[dispatch.Tier]int{dispatch.TierLight: 1, dispatch.TierStandard: 1, dispatch.TierStrong: 1}
	return dispatch.StartFacts{Budget: budget,
		Launchers:     map[dispatch.Role]int{dispatch.RoleBuilder: 1, dispatch.RoleReviewer: 1},
		LauncherTiers: map[dispatch.Role]map[dispatch.Tier]int{dispatch.RoleBuilder: tiers, dispatch.RoleReviewer: tiers}}
}

// wouldStart records one start Watch only would have made: "started a
// reviewer for #14", "given #31 to a builder" (the first free task, as
// next_task would hand it out), "started a builder to fix main".
func (s *Server) wouldStart(ctx context.Context, repo string, req dispatch.StartRequest) {
	e := events.Event{PR: req.PR, Task: req.Task}
	role := string(req.Role)
	switch {
	case req.Rule == dispatch.RuleNewWork:
		task := ""
		if q, err := s.Router.Queue(ctx, repo); err == nil {
			for _, t := range q.Tasks {
				if t.WaitsFor == "" && t.Ref != dispatch.FixMainTask {
					task = t.Ref
					break
				}
			}
		}
		if task == "" {
			return // nothing free to hand out after all
		}
		e.Task, e.Detail = task, "given "+capText(task, 80)+" to a "+role
	case req.Rule == dispatch.RuleFixMain:
		e.Detail = "started a " + role + " to fix main"
	case req.PR > 0:
		e.Detail = fmt.Sprintf("started a %s for #%d (%s)", role, req.PR, ruleWords(req.Rule))
	default:
		e.Detail = "started a " + role
	}
	s.noteWouldHave(repo, strings.Join([]string{"start", role, string(req.Rule), fmt.Sprint(req.PR), req.Head, e.Task}, ":"), e)
}

// ruleWords is why a start for a pull request is made, in words.
func ruleWords(r dispatch.Rule) string {
	switch r {
	case dispatch.RuleReview:
		return "to review it"
	case dispatch.RuleReviewKind:
		return "to review it for one kind"
	case dispatch.RuleMerge:
		return "to merge it"
	case dispatch.RuleChanges:
		return "changes were asked"
	case dispatch.RuleCIFailing:
		return "its tests fail"
	case dispatch.RuleConflict:
		return "it has a merge conflict"
	case dispatch.RuleChecks:
		return "its checks need running"
	}
	return string(r)
}

// ---- Agents merging in Hand out work -----------------------------------

// noteAgentMerge flags, in Hand out work, an agent pull request merged by
// an agent's account: the account that opened it, or one the repository
// lists as an agent's (agents.authors). People merge in this mode, so the
// audit log keeps it (events.AgentMergedInHandOut) and the log warns.
// A merge already flagged (an agent_merged_in_hand_out event for it is
// kept, from a read on another server copy or before a restart) isn't
// flagged again.
func (s *Server) noteAgentMerge(repo string, pr int, author, mergedBy string, authors []string) {
	if m, known := s.modeOf(repo); !known || m != settings.ModeHandOut {
		return
	}
	if s.agentMergeKept(repo, pr) {
		return
	}
	s.recordAgentMerge(repo, pr, author, mergedBy, authors)
}

// agentMergeKept reports whether the kept events already flag pull
// request pr as merged by an agent in Hand out work. AddOnce's keys are
// one copy's and lost on a restart; the kept events are shared.
func (s *Server) agentMergeKept(repo string, pr int) bool {
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind == events.AgentMergedInHandOut && e.PR == pr {
			return true
		}
	}
	return false
}

// recordAgentMerge records, once per pull request, an agent pull request
// merged by an agent's account (the one that opened it, or one listed in
// authors), whatever the mode: callers check it. The webhook and a later
// read of the same merge (noteLateAgentMerge) record it once.
func (s *Server) recordAgentMerge(repo string, pr int, author, mergedBy string, authors []string) {
	mergedBy = strings.TrimSpace(mergedBy)
	if mergedBy == "" {
		return
	}
	if !agentAccount(mergedBy, author, authors) {
		return
	}
	e := events.Event{Repo: repo, Kind: events.AgentMergedInHandOut, PR: pr, Agent: mergedBy}
	if !s.Events.AddOnce(e, fmt.Sprintf("agent_merged:%d", pr), time.Time{}) {
		return
	}
	s.Log.Warn("an agent's account merged an agent pull request while people merge (mode: Hand out work)", "repo", repo, "pr", pr, "by", mergedBy)
}

// agentAccount reports whether account is an agent's for a pull request
// opened by author: author itself, or one the repository lists as an
// agent's (agents.authors).
func agentAccount(account, author string, authors []string) bool {
	agent := strings.EqualFold(account, author)
	for _, a := range authors {
		agent = agent || strings.EqualFold(account, a)
	}
	return agent
}

// lateMergeWindow bounds how long after a merge a pull request read may
// still flag it (noteLateAgentMerge): the mode then is the mode the merge
// most likely happened in, and an old merge read again isn't flagged.
// On a busy repository the kept events reach back only a few hours, so
// the window is shorter in practice: lateMergeMode flags nothing when
// they don't reach back to the merge (fails closed).
const lateMergeWindow = 24 * time.Hour

// noteLateAgentMerge flags, as noteAgentMerge, an agent pull request
// whose merge Mergepace sees in a read it already makes (prFactsWith)
// rather than in the webhook: a missed webhook still gets it flagged. It
// asks GitHub nothing more. Only an agent's pull request (replay.IsAgent
// under cfg) merged within lateMergeWindow counts, and only when the
// webhook didn't see the merge and the mode then (lateMergeMode) was
// Hand out work.
func (s *Server) noteLateAgentMerge(repo string, pr github.PullDetail, cfg config.Config) {
	if !pr.Merged || pr.MergedBy == nil || pr.MergedAt.IsZero() || s.Now().Sub(pr.MergedAt) > lateMergeWindow {
		return
	}
	if !replay.IsAgent(pr.Author(), cfg) { // a fork's branch is never an agent's
		return
	}
	if m, ok := s.lateMergeMode(repo, pr.Number, pr.MergedAt); !ok || m != settings.ModeHandOut {
		return
	}
	s.recordAgentMerge(repo, pr.Number, pr.User.Login, pr.MergedBy.Login, cfg.Agents.Authors)
}

// lateMergeMode is repo's mode when pull request number merged at at,
// worked out from the kept-longer events (no GitHub call): the "before"
// of the earliest mode change after at, else the mode now. ok is false,
// so nothing is flagged, when the webhook already saw the merge (a
// pr_merged event for it: it decided under the mode then), when the mode
// can't be read, when it is already flagged (an agent_merged_in_hand_out
// event for it), or when the kept events don't reach back to at (a mode
// change since may have been dropped). It relies on every mode change
// writing a mode_changed event; setMode and startWatching do, so a mode
// set at a higher level (organization, server) is missed.
func (s *Server) lateMergeMode(repo string, number int, at time.Time) (mode string, ok bool) {
	mode, known := s.modeOf(repo)
	if !known {
		return "", false
	}
	for _, e := range s.Events.KeptLonger(repo) { // newest first
		switch e.Kind {
		case events.CIHoldStarted, events.CIHoldEnded, events.CIHoldCleared, events.CIFixed, events.TaskClosed:
			continue // kept by rules of their own: they don't show how far back the rest reach
		case events.PRMerged, events.AgentMergedInHandOut:
			if e.PR == number {
				// The webhook decided, or the merge is already flagged:
				// AddOnce's keys are one copy's and lost on a restart,
				// these events are shared and kept.
				return "", false
			}
		}
		if !e.At.After(at) {
			// The events reach back to the merge. A mode change stamped
			// at exactly at counts as before it.
			return mode, true
		}
		if e.Kind == events.ModeChanged {
			f := strings.Fields(e.Detail) // "before after"
			if len(f) != 2 {
				return "", false
			}
			mode = f[0]
		}
	}
	return "", false
}

// ---- Changing the mode -------------------------------------------------

// modeView is the mode on the Merging page.
type modeView struct {
	Repo string
	// Mode is the mode in force; Known: it could be read.
	Mode string
	// Name is Mode's name while Known. While !Known it is the name of the
	// mode saved under the repository's name (the one just picked, as
	// "Saved." names it), not the mode in force: everything is held then.
	Name  string
	Known bool
	// CanEdit: the viewer is an admin (the page's access answer).
	CanEdit bool
	Choices []modeChoice
	// StricterOnly: !Known, and Choices are only the modes stricter than
	// the one saved (setMode refuses the others then); the page says so.
	StricterOnly bool
	// Saved: just changed. Problem: why the last change was refused.
	Saved   bool
	Problem string
	// Looser are the "Looser:" lines of a change not made yet, to Pick:
	// the yes button sends Confirm back.
	Looser  []string
	Pick    string
	Confirm string
}

// LooserUI is the question before a mode that lets Mergepace do more; nil
// when nothing is asked. held is the version of the levels the page shows.
func (v *modeView) LooserUI(held string) *uiLooser {
	if len(v.Looser) == 0 {
		return nil
	}
	fields := []string{"mode", v.Pick, "confirm", v.Confirm}
	if held != "" {
		fields = append(fields, "lv", held)
	}
	use := uiPostAction("", repoPath(v.Repo)+"/mode", fields...)
	use.Plain, use.Primary = true, true
	return uiLooserAsk("mode-ask", use, &uiAction{Href: repoPath(v.Repo) + "/rules#mode"}, v.Looser...).In(looser.Mode(v.Pick))
}

// modeChoice is one mode's button.
type modeChoice struct {
	Value, Name, Text string
	On                bool
}

// modeTexts says what each mode does, in one sentence.
var modeTexts = map[string]string{
	settings.ModeWatch:   "Mergepace decides everything and does nothing: it shows what it would have done. Its check never holds a merge.",
	settings.ModeHandOut: "Mergepace hands out tasks and starts agents. People merge: neither Mergepace nor agents do.",
	settings.ModeFull:    "Mergepace hands out tasks, starts agents and merges what the merge rules allow.",
}

// modeViewFor is repo's mode for the Rules page; canEdit: the viewer may
// change it (admin).
func (s *Server) modeViewFor(repo string, canEdit bool) *modeView {
	if s.Settings == nil {
		return nil
	}
	m, known := s.modeOf(repo)
	v := &modeView{Repo: repo, Mode: m, Name: settings.ModeName(m), Known: known, CanEdit: canEdit && known}
	if !known && s.settingsReady() {
		// Name is what "Saved." names: the mode saved under the
		// repository's name, the one just picked (setMode saves there
		// while the ID can't be read), not the Watch only held meanwhile.
		v.Name = settings.ModeName(s.Settings.For(repo).ModeNow())
	}
	if !known && canEdit && s.settingsReady() {
		// The ID can't be read, but saved settings are loaded: the modes
		// stricter than the one saved can still be picked (setMode).
		var stricter []modeChoice
		for _, c := range settings.Modes {
			if _, ok := s.stricterWhileUnknown(repo, c); ok {
				stricter = append(stricter, modeChoice{Value: c, Name: settings.ModeName(c), Text: modeTexts[c]})
			}
		}
		if len(stricter) > 0 {
			v.CanEdit, v.Choices, v.StricterOnly = true, stricter, true
			return v
		}
	}
	for _, c := range settings.Modes {
		v.Choices = append(v.Choices, modeChoice{Value: c, Name: settings.ModeName(c), Text: modeTexts[c], On: known && c == m})
	}
	return v
}

// stricterWhileUnknown is, while repo's ID can't be read, the mode saved
// under its name (what settings.Update changes then), and whether mode is
// stricter than it.
func (s *Server) stricterWhileUnknown(repo, mode string) (saved string, stricter bool) {
	saved = s.Settings.For(repo).ModeNow()
	return saved, settings.ModeRank(mode) < settings.ModeRank(saved)
}

// modeErr is a refused change of mode.
type modeErr struct {
	code int
	msg  string
}

func (e *modeErr) Error() string { return e.msg }

// errModeNeedsConfirm: the change is looser and wasn't confirmed with
// these lines; nothing was saved.
type errModeNeedsConfirm struct{ lines []string }

func (e *errModeNeedsConfirm) Error() string { return "Looser: " + strings.Join(e.lines, " ") }

// errRequireUnread is requiredForWatch's refusal while the code host can't say
// whether it requires Mergepace's check.
var errRequireUnread = &modeErr{http.StatusServiceUnavailable, "Mergepace couldn't tell whether GitHub requires its check, so it can't switch to Watch only yet. Try again in a minute."}

// requiredForWatch refuses Watch only while the code host requires
// Mergepace's check: people couldn't merge as they expect there. It also
// refuses when the code host can't say (fail closed).
func (s *Server) requiredForWatch(ctx context.Context, repo string) error {
	if !s.checksOn() {
		return nil
	}
	s.forgetRequire(repo)
	switch s.requireState(ctx, repo) {
	case github.Required, github.Unpinned:
		return &modeErr{http.StatusConflict, "Turn off the required check first, or people can't merge: on GitHub, open https://github.com/" + repo +
			"/settings/rules and disable or delete the Mergepace merge rules ruleset, then pick Watch only again."}
	case "":
		return errRequireUnread
	}
	return nil
}

// setMode changes repo's mode to mode, by who (an admin: the caller
// checks). A looser change is saved only when confirm is the "Looser:"
// lines' key (looserKey) worked out against the mode saved now; otherwise
// it returns errModeNeedsConfirm with the lines. It reports whether the
// mode changed. The mode is saved at the repository's level first
// (updateHeld): a level above that locks it, or lets it only get stricter,
// refuses a change it doesn't allow.
func (s *Server) setMode(ctx context.Context, repo string, by heldBy, mode, confirm string) (bool, error) {
	who := pagePauseBy(by.login)
	if s.Settings == nil {
		return false, &modeErr{http.StatusServiceUnavailable, "This server keeps no repository settings, so the mode can't change. Whoever runs it sets up the database."}
	}
	if !s.settingsReady() {
		return false, &modeErr{http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute."}
	}
	known := false
	for _, m := range settings.Modes {
		known = known || m == mode
	}
	if !known {
		return false, &modeErr{http.StatusUnprocessableEntity, "Pick who merges: nobody (only watch), people, or Mergepace."}
	}
	cur, ok := s.modeOf(repo)
	if !ok {
		// The repository's ID can't be read: only a stricter mode than the
		// one saved under its name may be saved (settings.Update keeps
		// that rule too), so a person can always make it stricter.
		var stricter bool
		if cur, stricter = s.stricterWhileUnknown(repo, mode); !stricter {
			return false, &modeErr{http.StatusServiceUnavailable, "Mergepace can't read this repository's settings just now, so only a stricter mode can be picked. Try again in a few minutes."}
		}
	}
	if cur == mode {
		return false, nil
	}
	if msg := fileModeRefuses(s.Config, mode); msg != "" {
		return false, &modeErr{http.StatusUnprocessableEntity, msg}
	}
	if mode == settings.ModeWatch {
		if err := s.requiredForWatch(ctx, repo); err != nil {
			return false, err
		}
	}
	lines := settings.ModeLooser(cur, mode)
	if len(lines) > 0 && confirm != looserKey(lines) {
		return false, &errModeNeedsConfirm{lines}
	}
	now := s.Now().UTC()
	var moved bool
	edit := func(st *settings.Settings) {
		moved = false
		if st.ModeNow() != cur && fileMode(s.Config, st.Mode) != cur {
			// Changed meanwhile: what was confirmed no longer holds. The
			// row's own mode, or with the server file's mode over it (a
			// repository that saved none follows the server's), is what
			// was read.
			moved = true
			return
		}
		st.Mode = mode
		st.UpdatedBy, st.UpdatedAt = who, now
	}
	update := func() (settings.Settings, settings.Settings, error) { return s.updateHeld(ctx, by, repo, edit) }
	if !ok {
		// The repository can't be read, so neither can its level: a
		// stricter mode is still saved in its saved row, so a person can
		// always make it stricter, and its level gets it before any
		// decision reads the level again (recordPending, flushPending).
		var mark pendingMark
		if s.levelsStore() != nil {
			var kept bool
			if mark, kept = s.recordPending(ctx, repo, by, pendingHeld{mode: mode}); !kept {
				return false, &modeErr{http.StatusServiceUnavailable, "Nothing was changed: Mergepace can't read this repository's settings just now. Try again in a few minutes."}
			}
		}
		update = func() (settings.Settings, settings.Settings, error) {
			b, a, err := s.Settings.Update(repo, edit)
			if err != nil || moved {
				s.dropPending(ctx, repo, mark)
			}
			return b, a, err
		}
	}
	before, after, err := update()
	var held *heldSaveError
	switch {
	case errors.As(err, &held):
		return false, &modeErr{held.code, "Nothing was changed: " + held.msg}
	case moved:
		return false, &modeErr{http.StatusConflict, "The mode was changed meanwhile. Look at it again, then pick."}
	case errors.Is(err, settings.ErrRepoIDUnknown):
		return false, &modeErr{http.StatusServiceUnavailable, "Nothing was changed: " + err.Error()}
	case err != nil:
		return false, &modeErr{http.StatusUnprocessableEntity, "Nothing was changed: the repository's saved settings need fixing first. " + err.Error()}
	}
	// In force, with the server file's mode over the row's: a repository
	// that saved none was in the server's mode, not Full.
	before.Mode, after.Mode = fileMode(s.Config, before.Mode), fileMode(s.Config, after.Mode)
	if before.ModeNow() == after.ModeNow() {
		return false, nil
	}
	s.modeSaved(repo, who, before, after)
	return true, nil
}

// modeSaved records a change of repo's mode by who, saved from before to
// after, and tells everything that reads it.
func (s *Server) modeSaved(repo, who string, before, after settings.Settings) {
	s.Events.Add(events.Event{Repo: repo, Kind: events.ModeChanged, Agent: who, Detail: before.ModeNow() + " " + after.ModeNow()})
	if len(settings.ModeLooser(before.ModeNow(), after.ModeNow())) > 0 {
		s.notifyLooser(repo, who, []settingMove{{name: "Mode", was: before.ModeNow(), now: after.ModeNow(), looser: true}}, s.now())
	}
	s.Log.Info("mode", "repo", repo, "by", who, "from", before.ModeNow(), "to", after.ModeNow())
	// Answers, the dispatcher and every open pull request's check hear of
	// it: the check turns neutral, or back.
	s.forgetMerge(repo)
	s.afterSettings(repo)
	s.Launch.kick(repo)
	s.queueRepoChecks(repo)
}

// ---- A new repository starts in Watch only ------------------------------

// newRepoBy is who the mode change of a new repository is recorded as:
// Mergepace itself. It has a space, so no account's login is the same.
// The settings know it too: merge rules it saved follow the server's
// (settings.Settings.FollowsMerge, #1359).
const newRepoBy = settings.StartedBy

// startWatching saves Watch only for repo, a repository the first run's
// step 1 just saw installed, when it is new to Mergepace: no saved
// settings and no events at all (trust design, section 1; #1016).
// Existing repositories keep Full. A mode set on its project or its
// organization (modeSetAbove) wins, and while anything it needs can't be read (saved
// settings, the repository's ID, the events, the mode above, whether the
// code host requires Mergepace's check) it changes nothing, as before this
// default. It only ever makes things stricter. It reports whether it saved
// Watch only.
func (s *Server) startWatching(ctx context.Context, repo string) bool {
	if s.Settings == nil || s.Events == nil || repo == "" || !s.settingsReady() {
		return false
	}
	// Settings Mergepace saved for a new repository (Small, from the
	// installation event: startNewRepos) don't make it any less new; a
	// person's own save does.
	if st, saved := s.Settings.Get(repo); saved && !startedNew(st) {
		return false
	}
	if st, own, err := s.settingsChecked(ctx, repo); err != nil || (own && !startedNewUnder(s.Config, st)) {
		return false
	}
	if newRepoMode(ctx, s, repo) != settings.ModeWatch {
		return false
	}
	now := s.Now().UTC()
	if _, saved := s.Settings.Get(repo); !saved && startNewRepo(ctx, s, repo, now, settings.ModeWatch) {
		// Seen here before its installation event: all a new repository
		// starts with, so the event then finds nothing left to save.
		return true
	}
	var moved bool
	before, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
		if st.Mode != "" || (!st.UpdatedAt.IsZero() && !startedNew(*st)) {
			moved = true // saved meanwhile: no longer new
			return
		}
		st.Mode = settings.ModeWatch
		st.UpdatedBy, st.UpdatedAt = newRepoBy, now
	})
	if moved || err != nil || before.ModeNow() == after.ModeNow() {
		return false
	}
	// The repository's level too, as Mergepace itself, so Watch only
	// holds where decisions read it once levels are read; until it is
	// there, nothing is decided on the level (recordPending).
	s.heldToLevel(ctx, repo, levels.Mode)
	newRepoWatches(s, repo, before.Mode, after.Mode)
	return true
}

// newRepoMode is the mode repo, which has no settings a person saved, starts
// in: Watch only, or "" for the one it has. It keeps that one when anything was
// ever recorded for it, a level above picked a mode, or either can't be read:
// it may not be new. It keeps it too while the code host requires Mergepace's
// check, which a neutral check would no longer hold (as when a person picks
// Watch only). While the host can't say, it is Hand out work: the check keeps
// its verdict, in case it is required, and nothing merges by itself.
func newRepoMode(ctx context.Context, s *Server, repo string) string {
	if s.Events == nil || !s.noEvents(ctx, repo) {
		return ""
	}
	if lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo)); err != nil || lv != nil && modeSetAbove(lv.eff) {
		return ""
	}
	switch err := s.requiredForWatch(ctx, repo); {
	case err == nil:
		return settings.ModeWatch
	case errors.Is(err, errRequireUnread):
		return settings.ModeHandOut
	}
	return ""
}

// newRepoWatches records that Mergepace started repo in a stricter mode: was and
// now are the modes its row had and has. It is a change only when the mode in
// force changes, with the server file's mode over the row's (as setMode): a
// server whose own mode is Watch only, or locked, already decides it.
func newRepoWatches(s *Server, repo, was, now string) {
	if b, a := fileMode(s.Config, was), fileMode(s.Config, now); b != a {
		s.modeSaved(repo, newRepoBy, settings.Settings{Repo: repo, Mode: b}, settings.Settings{Repo: repo, Mode: a})
	}
}

// modeSetAbove says whether the mode in force was picked on the repository's
// project or organization. The server's own is a default: a new repository
// under it still starts in Watch only.
func modeSetAbove(eff levels.Effective) bool {
	from := eff.Get(levels.Mode).From.Kind
	return from == levels.Org || from == levels.Group
}

// heldToLevel brings names, just saved stricter in repo's saved row by
// Mergepace itself (a new repository's Watch only and Small preset), to
// its repository level as the server (heldFromRow). When that fails they
// wait for the level (recordPending), so no decision reads the level
// without them.
func (s *Server) heldToLevel(ctx context.Context, repo string, names ...levels.Setting) {
	err := s.heldFromRow(ctx, repo, asServer, names...)
	var held *heldSaveError
	if err == nil || errors.As(err, &held) && held.final {
		return
	}
	s.Log.Warn("new repository: couldn't save its settings at its level yet; nothing is decided on them until it is", "repo", repo, "err", err)
	row, _ := s.Settings.Get(repo)
	if _, kept := s.recordPending(ctx, repo, asServer, heldPendingOf(row, names...)); !kept {
		s.Log.Warn("new repository: too many settings wait for their level; this one is saved in its saved row only", "repo", repo)
	}
}

// startedNew says st are the settings Mergepace saved for a new repository
// and nobody has changed since (#1448).
func startedNew(st settings.Settings) bool {
	return st.UpdatedBy == newRepoBy && st.Mode == ""
}

// startedNewUnder is startedNew for settings read with the mode in force
// (settingsChecked): the server file's mode in place of an empty one.
func startedNewUnder(c config.Config, st settings.Settings) bool {
	return startedNew(st) || st.UpdatedBy == newRepoBy && st.Mode == fileMode(c, "")
}

// noEvents says whether Mergepace has recorded nothing at all for repo: no
// event any server copy kept, no agent asking, no event or claim in the
// saved log.
// False when that can't be told.
func (s *Server) noEvents(ctx context.Context, repo string) bool {
	if !s.Events.SharedKnown(repo) {
		return false
	}
	if len(s.Events.Recent(repo, 1)) > 0 || len(s.Events.KeptLonger(repo)) > 0 {
		return false
	}
	if _, asked := s.Events.LastAsked(repo); asked {
		return false
	}
	// The saved log (events of any kind and age, beyond what is kept in
	// memory), then the claims in it; one that can't be read counts as
	// "something was recorded" (the mode stays Full).
	for _, saved := range []func(context.Context, string) (bool, error){s.RepoHasEvents, s.RepoClaimed} {
		if saved == nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		yes, err := saved(cctx, repo)
		cancel()
		if err != nil || yes {
			return false
		}
	}
	return true
}

// modePage is POST /r/{owner}/{name}/mode: a mode picked on the Rules
// page, or Turn on on Today (htmx: answered there). Admins, asked fresh.
// Looser shows its "Looser:" lines first.
func (s *Server) modePage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can change the mode: keys can't. An admin picks it on the repository's Merging page.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if s.Settings == nil {
		http.Error(w, "This server keeps no repository settings, so the mode can't change. Whoever runs it sets up the database.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	admin, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	case !admin:
		http.Error(w, "Only the repository's admins can change what Mergepace does in "+repo+". Ask one of them.", http.StatusForbidden)
		return
	}
	mode := r.PostFormValue("mode")
	was, _ := s.modeOf(repo)
	_, err := s.setMode(r.Context(), repo, s.heldByOf(r), mode, postedConfirm(r))
	if err == nil && inPanel(r) {
		answerMerging(s, w, r, repo, "who", http.StatusOK, panels.Result{Saved: "Who merges"})
		return // the yes button in the panel
	}
	if !inPanel(r) && s.liveHXWith(w, r, repo, "", err == nil, modeNote(repo, was, mode, err).on(repo)) {
		return // pressed on Today
	}
	var need *errModeNeedsConfirm
	var me *modeErr
	switch {
	case err == nil:
		http.Redirect(w, r, repoPath(repo)+"/rules?mode=saved#mode", http.StatusSeeOther)
		return
	case errors.As(err, &need):
		answerMerging(s, w, r, repo, "who", http.StatusOK, panels.Result{Ask: need.lines, Say: looser.Mode(mode), Confirm: looserKey(need.lines), Post: repoPath(repo) + "/mode", Posted: url.Values{"mode": {mode}}})
		return
	case errors.As(err, &me):
		answerMerging(s, w, r, repo, "who", me.code, panels.Result{Problem: me.msg})
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// textScope is which steps of a builder's or planner's role text a start
// gets: the ones for its rule (why.rule), without "How to take new work"
// when the start takes none, and for a planner the steps of the blocks its
// data has. It is built from what start_info reads before the text is
// written, so the text's version (saved with the start) is that of the text
// the run got.
func textScope(rule string, take *bool, data *startData, role launcher.Role) prompts.Scope {
	sc := prompts.Scope{Rule: rule, NoNewWork: take != nil && !*take}
	if role == launcher.RolePlanner {
		b := prompts.Blocks{}
		if data != nil {
			b = prompts.Blocks{Waiting: len(data.WaitingFollowUps) > 0, FollowUps: len(data.FollowUps) > 0,
				Findings: data.RepeatedFindings != nil, SetAside: len(data.SetAside) > 0 || len(data.ApplySplit) > 0}
		}
		sc.Blocks = &b
	}
	return sc
}

// scopeOf is the one scope a role text is asked for; none is the whole text.
func scopeOf(sc []prompts.Scope) prompts.Scope {
	if len(sc) == 0 {
		return prompts.Scope{}
	}
	return sc[0]
}
