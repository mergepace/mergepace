package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/whoseturn"
)

// "Start a builder on this pull request now" (#5721; #5603's option c): on
// Today › Needs you, a stuck agent pull request that no builder is working
// on gets this one button. Only admins see it and may press it (checked
// again, fresh, on the post). A press saves the ask (events.BuilderAsked,
// kept longer, so a restart or another server copy still knows it) and
// kicks the dispatcher, which starts one builder for that pull request
// outside the pace target (dispatch's asked): "Most agents at once" and
// the day's start budget still apply, and the press says so plainly when
// either stops it. One press per pull request until that run ends.

// startBuilderLabel is the button's words, and startBuilderPath where it
// posts under a repository's path.
const (
	startBuilderLabel = "Start a builder on this pull request now"
	startBuilderPath  = "/pulls/start-builder"
)

// The press's refusals and its answer, in plain words.
const (
	startBuilderAgents  = "Only a person on Mergepace's pages can start a builder this way: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press it there."
	startBuilderRefused = "Only an admin of this repository can start a builder on a pull request. Ask one of them."
	startBuilderOff     = "This server doesn't start agents, so it can't start a builder. Whoever runs it turns starting agents on."
	startBuilderNoPR    = "Say which pull request to start a builder on. Reload Today and press the button on its row."
	startBuilderUnread  = "Couldn't read this repository's state just now, so no builder was started. Try again in a minute."
	startBuilderNone    = "No connection starts agents for this repository yet, so no builder can start. Add one on the Agents page."
)

// startBuilderKinds are the Stuck now kinds of an agent pull request that
// no builder is working on and one could move (#5721): an abandoned draft,
// requested changes nobody is fixing, checks nobody reports.
var startBuilderKinds = map[string]bool{
	stuck.AbandonedDraft:  true,
	stuck.ChangesNotFixed: true,
	stuck.ChecksMissing:   true,
	// A change whose agent gave up (#1809): people with write access may
	// press it (startAgainKinds).
	stuck.FailingNotFixed: true,
}

// startAgainKinds are the kinds whose press is open to write access, not
// only admins: the change's own agent stopped, and a person starts one run
// again inside the usual limits (#1809).
var startAgainKinds = map[string]bool{stuck.FailingNotFixed: true}

// changesNobodyOn is in the words of a changes_not_fixed item whose
// changes no builder is fixing (stuck's changesNotFixedWhy). Its other
// items wait for a person or a second review, where a builder wouldn't
// help, so they get no button (TestStartBuilderOnStuckItems keeps the two
// alike).
const changesNobodyOn = "and nothing has been pushed since"

// startBuilderPR is the pull request l offers "Start a builder on this
// pull request now" for, or 0: one of startBuilderKinds about "PR #N"
// (for requested changes, only when nobody is fixing them), not set aside
// (a set-aside task has "Hand it out again"), and not just pressed (Note).
func (l stuckLine) startBuilderPR() int {
	if l.Note != "" {
		return 0
	}
	return l.startBuilderFor()
}

// startBuilderFor is startBuilderPR, pressed or not: the pull request a
// press may still be for.
func (l stuckLine) startBuilderFor() int {
	if !startBuilderKinds[l.Kind] || l.SetAside != "" || l.GivenBack ||
		(l.Kind == stuck.ChangesNotFixed && !strings.Contains(l.Why, changesNobodyOn)) {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(l.Ref), "PR #"))
	if err != nil || n <= 0 || !strings.HasPrefix(strings.TrimSpace(l.Ref), "PR #") {
		return 0
	}
	return n
}

// startLabel is the button's words on l: the same on every page for a
// change whose agent gave up (whoseturn.StartAgainAction).
func (l stuckLine) startLabel() string {
	if startAgainKinds[l.Kind] {
		return whoseturn.StartAgainAction
	}
	return startBuilderLabel
}

// startBuilderShown says whether any row could carry the button, so the
// viewer's access is asked only then.
func (d liveData) startBuilderShown() bool {
	return slices.ContainsFunc(d.Stuck, func(l stuckLine) bool { return l.startBuilderPR() > 0 })
}

// startsAgents says whether this server can start a builder: it keeps
// launchers, runs the dispatcher and keeps events.
func (s *Server) startsAgents() bool {
	return s.Launch.Store != nil && s.Launch.Kick != nil && s.Events != nil && s.Router != nil
}

// mayStartAgain says whether the viewer on r has write access to repo, on a
// server that starts agents, not an agent's call (the press asks again).
func mayStartAgain(s *Server, ctx context.Context, r *http.Request, repo string) bool {
	if !s.startsAgents() || agentCall(r) {
		return false
	}
	who, ok := s.allowWho(r)
	if !ok {
		return false
	}
	may, _ := s.accessCheck().Shown(ctx, who, access.Work, access.Repo(repo))
	return may
}

// mayStartBuilder says whether the viewer on r sees the button: an admin
// of repo (the access answer may be a few minutes old; the post asks
// again), on a server that starts agents, not an agent's call.
func (s *Server) mayStartBuilder(ctx context.Context, r *http.Request, repo string) bool {
	if !s.startsAgents() || agentCall(r) {
		return false
	}
	ok, err := s.editAccess(ctx, r, repo, false)
	return err == nil && ok
}

// startBuilderRow puts the button on row r of stuck line l, when the
// viewer may press it; "Open it" stays as the quiet one.
func (d liveData) startBuilderRow(r *uiRow, l stuckLine) {
	pr := l.startBuilderPR()
	if pr <= 0 || !(d.CanStartBuilder || (d.CanStartAgain && startAgainKinds[l.Kind])) {
		return
	}
	open := r.Action
	r.Action = d.needPost(l.startLabel(), startBuilderPath, "pr", strconv.Itoa(pr))
	if open != nil {
		r.Also = append([]*uiAction{open}, r.Also...)
	}
}

// withStartAgain puts "Start an agent again" on the change's own page (#1955)
// when its agent gave up: the same press as Today's Needs you row
// (startBuilderPath, handled by startBuilder), shown to the same people
// (d.CanStartAgain, asked again on the post). Anyone else, and a change that
// isn't in that state on Today's cards, sees the lines and no button. A press
// already made shows no button, as on Today (its note says so).
func withStartAgain(a *taskAction, d liveData, repo, self string, pr int) *taskAction {
	if a == nil || pr <= 0 || !d.CanStartAgain {
		return a
	}
	for _, l := range d.Stuck {
		if startAgainKinds[l.Kind] && l.startBuilderPR() == pr {
			b := taskPost(self, whoseturn.StartAgainAction, repo, startBuilderPath, "pr", strconv.Itoa(pr))
			b.Primary = true
			a.Buttons = append([]*ui.Action{b}, a.Buttons...)
			break
		}
	}
	return a
}

// startBuilder is POST /r/{owner}/{name}/pulls/start-builder: "Start a
// builder on this pull request now". It refuses, and starts nothing, for
// an agent's call, anyone but an admin (asked fresh; fail closed while
// that can't be told), a pull request that isn't stuck that way any more,
// while starts are paused or Watch only, with the day's starts used up, at
// "Most agents at once", and while an earlier press or a builder for that
// pull request is still going.
func (s *Server) startBuilder(w http.ResponseWriter, r *http.Request) {
	if agentCall(r) {
		http.Error(w, startBuilderAgents, http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	ctx := r.Context()
	may, problem := s.mayEdit(ctx, r, repo)
	if problem != "" {
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	}
	if !may && !allowedToStartAgain(s, w, r, repo) {
		return
	}
	if !s.startsAgents() {
		s.liveFail(w, r, repo, startBuilderOff, http.StatusServiceUnavailable)
		return
	}
	pr, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("pr")))
	if err != nil || pr <= 0 {
		s.liveFail(w, r, repo, startBuilderNoPR, http.StatusUnprocessableEntity)
		return
	}
	if msg, code := s.startBuilderHeld(ctx, r, repo, pr); msg != "" {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		s.liveFail(w, r, repo, msg, code)
		return
	}
	login, id := s.userID(r)
	s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.BuilderAsked, PR: pr, Agent: login, AccountID: id})
	s.Log.Info("builder asked for a pull request", "repo", repo, "pr", pr, "by", login)
	s.Launch.kick(repo)
	if s.liveApply(w, r, repo, noCardChange) {
		return
	}
	if back, ok := taskBackPath(r, repo); ok { // pressed on the change's own page
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// allowedToStartAgain is the press of someone who isn't an admin: only a
// change whose agent gave up (startAgainKinds) is open to write access,
// asked fresh. Anything else, or an answer that can't be read, refuses and
// answers on w (fail closed).
func allowedToStartAgain(s *Server, w http.ResponseWriter, r *http.Request, repo string) bool {
	pr, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue("pr")))
	res, ok := s.liveWaitFor(r.Context(), r, repo)
	if !ok || res.unreadable {
		s.liveFail(w, r, repo, startBuilderUnread, http.StatusServiceUnavailable)
		return false
	}
	if pr <= 0 || !slices.ContainsFunc(res.d.Stuck, func(l stuckLine) bool {
		return startAgainKinds[l.Kind] && l.startBuilderFor() == pr
	}) {
		s.liveFail(w, r, repo, startBuilderRefused, http.StatusForbidden)
		return false
	}
	_, ok = s.personWith(w, r, repo, personAct{doing: "Starting an agent", do: "start an agent again"})
	return ok
}

// startBuilderHeld is why a press for pull request pr in repo starts
// nothing, with its status, or "" when a builder may be asked for. What
// can't be read refuses (fail closed).
func (s *Server) startBuilderHeld(ctx context.Context, r *http.Request, repo string, pr int) (string, int) {
	// Still stuck the way the button was for: the cards it came from.
	res, ok := s.liveWaitFor(ctx, r, repo)
	if !ok || res.unreadable {
		return startBuilderUnread, http.StatusServiceUnavailable
	}
	if !slices.ContainsFunc(res.d.Stuck, func(l stuckLine) bool { return l.startBuilderFor() == pr }) {
		return fmt.Sprintf("#%d doesn't wait for a builder any more, so none was started. Today below is as it is now.", pr), http.StatusConflict
	}
	now := s.Now()
	launchers, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("start a builder: reading the connections", "repo", repo, "err", err)
		return startBuilderUnread, http.StatusServiceUnavailable
	}
	if !slices.ContainsFunc(launchers, func(l launcher.Launcher) bool { return l.ServesRole(launcher.RoleBuilder) }) {
		return startBuilderNone, http.StatusConflict
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
	if err != nil {
		s.Log.Warn("start a builder: reading the recent starts", "repo", repo, "err", err)
		return startBuilderUnread, http.StatusServiceUnavailable
	}
	b := s.budgetOf(ctx, repo, launchers, starts)
	switch {
	case b.StartsPaused:
		return b.StartsPausedWhy, http.StatusConflict
	case startsAreUsedUp(b.StartsToday, b.StartBudget):
		return startsUsedUpText(b.StartsToday, b.StartBudget), http.StatusConflict
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		s.Log.Warn("start a builder: reading the settings", "repo", repo, "err", err)
		return startBuilderUnread, http.StatusServiceUnavailable
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil {
		s.Log.Warn("start a builder: reading the agents working", "repo", repo, "err", err)
		return startBuilderUnread, http.StatusServiceUnavailable
	}
	if open, err := s.Router.OpenPulls(ctx, repo); err == nil {
		mayOwn := func(p codehost.Change) bool { return s.builderMayOwnPull(ctx, repo, p, st.DefaultBranch, cfg) }
		if msg := startBuilderNotOwned(open, pr, mayOwn); msg != "" {
			return msg, http.StatusConflict
		}
	}
	if most := cfg.Pace.MaxAgents; most > 0 && st.Agents >= most {
		return fmt.Sprintf("%s working in %s, as many as “Agents at once” allows, so no builder was started. Press it again when one finishes, or raise “Agents at once” on the Agents page.",
			plural(st.Agents, "agent is", "agents are"), repo), http.StatusConflict
	}
	if dispatch.AskedBusy(s.Events.KeptLonger(repo), s.previewStarts(repo, starts), startsClaiming(st.Leases), pr, now) {
		return fmt.Sprintf("A builder for #%d already started, so no second one was. It shows under the agents working until its run ends.", pr), http.StatusConflict
	}
	return "", 0
}

// startBuilderNote is what pull request pr's row says from the press until
// its builder is started.
func startBuilderNote(pr int) string {
	return fmt.Sprintf("Starting a builder for #%d. It shows under the agents working once it calls in.", pr)
}

// startBuilderGoingNote is what pull request pr's row says while a builder
// started for it works.
func startBuilderGoingNote(pr int) string {
	return fmt.Sprintf("A builder is on #%d. It shows under the agents working until its run ends.", pr)
}

// startBuilderNotOwned is why no builder may own pull request pr among open
// (a bot's that agents.authors doesn't list), so a press starts none, or ""
// when one may or pr isn't in the list (#927).
func startBuilderNotOwned(open []codehost.Change, pr int, mayOwn func(codehost.Change) bool) string {
	i := slices.IndexFunc(open, func(p codehost.Change) bool { return p.Number == pr })
	if i < 0 || mayOwn(open[i]) {
		return ""
	}
	return dispatch.NotOwnedBotWhy(pr)
}
