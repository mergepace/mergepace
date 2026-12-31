package web

// Telling people about stuck work (docs/design/recovery/README.md,
// "Telling people"; #140). A told recovery check becomes:
//   - one Needs-you item in the shared set (recoveryRow): the helper's
//     cause as the one sentence, quoted and labelled "Suggested by …"
//     (escaped by the templates, never a link), what Mergepace did when it
//     acted, one button (the fix, or Undo for a paused connection), and
//     Why with the case's stuck things and the helper's answer. It shows
//     while the same things are stuck (the dispatcher's last stuck key on
//     this copy; on a copy that doesn't know yet, the saved check) and at
//     most recoveryCauseFor after the check;
//   - one notice for the repository's admins per set of stuck things
//     (notify.Recovery, kind recovery, kept while away), in Mergepace's
//     own words;
//   - a line in the alert email to the server's alert address, once per
//     stuck thing (the alert emails' saved keys), folded: nothing is sent
//     until the oldest unsent one is notify.RecoveryFoldFor old, and then
//     every unsent one goes in the same email. Per-person choices come with
//     the notifier area's next parts.
// Everything is read from the saved check and from what the dispatcher's
// runs keep in memory: no read of the code host.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// recoveryNeed is the Needs-you item of repo's told check.
type recoveryNeed struct {
	Helper string // who worked it out, in plain words ("the hosted model")
	Cause  string // the helper's cause, display text only ("" for none)
	Did    string // what Mergepace did ("" when it only told)
	Tried  string // the actions already tried, as told ("" for none)
	// Action and Target are the helper's answer as checked (ask_person
	// when refused); Sure is how sure it said it was.
	Action, Target, Sure string
	// Stuck are the case's stuck things: kind (or invariant) and ref, and
	// whether a self-heal was tried.
	Stuck []recoveryStuck
	// Undo is the connection Mergepace paused, by launcher ID ("" when it
	// paused none).
	Undo string
	// Admin and HandOut say what the viewer may press (liveForViewer).
	Admin, HandOut bool
	// Person is the told line's sentence for what only a person can clear
	// ("" for none), as the rules told it.
	Person string
	// Team is the fix Mergepace's team suggested about the same stuck
	// thing: it joins this item, so there is one, not two (#828). Apart
	// are its suggestions about other things, each its own item. NoCheck:
	// no told check, so only Apart show.
	Team    *teamFix
	Apart   []teamFix
	NoCheck bool
	// TeamAdmin: the viewer may apply or refuse the team's suggestions.
	TeamAdmin bool
}

// Items is how many Needs-you items n makes.
func (n *recoveryNeed) Items() int {
	if n == nil {
		return 0
	}
	c := len(n.Apart)
	if !n.NoCheck {
		c++
	}
	return c
}

// onIt says that Mergepace is dealing with every stuck thing the check is
// about (lines, as Today lists them), so the helper's note asks nothing of a
// person. A note with something to press, or that only a person can clear,
// is a person's; so is one about a thing no longer listed.
func (n *recoveryNeed) onIt(lines []stuckLine) bool {
	if n == nil || n.NoCheck || n.Person != "" || n.Undo != "" || n.HandOut || n.Team != nil || len(n.Stuck) == 0 {
		return false
	}
	for _, x := range n.Stuck {
		if !slices.ContainsFunc(lines, func(l stuckLine) bool { return l.OnIt && l.Kind == x.Kind && recovery.CleanRef(l.Ref) == x.Ref }) {
			return false
		}
	}
	return true
}

// settle drops the helper's note once every pull request and task it is about
// has merged or closed (#1619), as far as the page knows: a note about work that is over asks nothing of
// a person. It keeps the team's separate suggestions. False: nothing is left
// to show. Where the pull requests couldn't be read it changes nothing.
func (n *recoveryNeed) settle(d *liveData) bool {
	if n.NoCheck || d.pullsUnknown() || len(n.Stuck) == 0 {
		return true
	}
	refs := make([]string, 0, len(n.Stuck))
	for _, x := range n.Stuck {
		refs = append(refs, x.Ref)
	}
	var pulls []int
	for _, p := range slices.Concat(d.Over.Pulls, d.Over.ForYou) {
		pulls = append(pulls, p.Number)
	}
	// The overview stops at overviewMax pull requests: a full list may be cut,
	// so a pull request missing from it isn't known to be over. Tasks never
	// settle here (claimed ones aren't in the queue lists at all).
	if needslist.OpenAmong(refs, pulls, len(d.Over.Pulls) < overviewMax) {
		return true
	}
	n.NoCheck, n.Team = true, nil
	return len(n.Apart) > 0
}

// pullsUnknown says the page's list of open pull requests can't be trusted:
// the status read failed, the git host's limit is low (so the overview wasn't
// read and Over.Pulls stays empty), or the pull requests weren't read. Then a
// pull request missing from the list may still be open (fail closed).
func (d *liveData) pullsUnknown() bool {
	return d.Err != "" || d.Limited || d.PullsUnread
}

// recoveryStuck is one stuck thing of a check.
type recoveryStuck struct {
	Kind, Ref string
	Watchdog  bool
	Tried     bool
}

// recoveryStuckOf reads a recovery.StuckKey back into its stuck things.
func recoveryStuckOf(key string) []recoveryStuck {
	var out []recoveryStuck
	for _, tok := range strings.Split(key, ",") {
		if tok == "" {
			continue
		}
		var x recoveryStuck
		tok, x.Watchdog = strings.CutPrefix(tok, "w:")
		tok, x.Tried = strings.CutSuffix(tok, "!")
		x.Kind, x.Ref, _ = strings.Cut(tok, "@")
		out = append(out, x)
	}
	return out
}

// recoveryRefsOf are the refs of key's stuck things, each once, in order.
func recoveryRefsOf(key string) []string {
	var refs []string
	for _, x := range recoveryStuckOf(key) {
		if x.Ref != "" && !containsFold(refs, x.Ref) {
			refs = append(refs, x.Ref)
		}
	}
	return refs
}

// recoveryHelperName is who worked a check out, in plain words.
func (s *Server) recoveryHelperName(ctx context.Context, repo, helper, conn string) string {
	switch helper {
	case string(recovery.HelperRules), "":
		return "Mergepace's rules"
	case string(recovery.HelperAgent):
		return s.recoveryAgentName(ctx, repo, conn)
	}
	if a := s.asking().Asker(helper); a != nil {
		return a.Name(conn)
	}
	return "the helper"
}

// recoveryNeedFor is repo's item, from the saved check; nil when its last
// check told nothing, is over recoveryCauseFor old, or the dispatcher has
// since seen other stuck things (or none) on this copy.
func (s *Server) recoveryNeedFor(ctx context.Context, repo string) *recoveryNeed {
	if s.Recovery.Store == nil {
		return nil
	}
	now := s.Now()
	m := s.recoveryMemory()
	m.mu.Lock()
	t, known := m.told.Get(strings.ToLower(repo))
	m.mu.Unlock()
	rctx, cancel := context.WithTimeout(ctx, recoveryToldReadTimeout)
	defer cancel()
	c, found, err := s.Recovery.Store.LastRecoveryCheck(rctx, repo)
	if err != nil || !found || c.Open() || c.Told == "" || (c.Decision != "tell" && c.Decision != "act") {
		return nil
	}
	if now.Sub(c.Closed) >= recoveryCauseFor || known && t.key != c.StuckKey {
		return nil
	}
	n := &recoveryNeed{Helper: s.recoveryHelperName(rctx, repo, c.Helper, c.Connection), Action: c.Action, Target: c.Target, Sure: c.Sure,
		Stuck: recoveryStuckOf(c.StuckKey)}
	k, keptOK := recoveryKeptOf(c)
	if keptOK {
		// A person check that kept a helper's earlier cause (#284): who
		// gave it is saved with it.
		n.Helper = k.name
	}
	if (c.Helper != string(recovery.HelperRules) || keptOK) && c.Answer != "" {
		// The cause as the check kept it: display text, never a fact.
		n.Cause = recovery.Check(recovery.Case{}, c.Answer).Cause
	}
	n.Person = recovery.PersonSays(c.Told)
	if _, tried, ok := strings.Cut(c.Told, " Already tried: "); ok {
		n.Tried = strings.TrimSuffix(tried, ".")
	}
	if d := recoveryDidOf(c); d.did != "" {
		n.Did = d.did
		if strings.HasPrefix(d.did, "paused ") && s.Events != nil {
			n.Undo = recoveryPausedLauncher(s.Events.Recent(repo, events.KeepPerRepo), d.at)
		}
	}
	return n
}

// recoveryPausedLauncher is the connection recovery paused for the check
// opened at since: the newest pause recorded by recoveryWho since then, in
// recent (newest first).
func recoveryPausedLauncher(recent []events.Event, since time.Time) string {
	for _, e := range recent {
		if e.At.Before(since) {
			break
		}
		if e.Kind == events.LauncherPaused && e.Agent == recoveryWho && e.Launcher != "" {
			return e.Launcher
		}
	}
	return ""
}

// recoveryNeedForViewer is the item with what the viewer on r may press,
// with the fixes Mergepace's team suggested to the repository's admins.
func (s *Server) recoveryNeedForViewer(ctx context.Context, r *http.Request, repo string) *recoveryNeed {
	n := s.recoveryNeedFor(ctx, repo)
	fs, _ := s.Launch.Store.(OperatorFixStore)
	fixes := teamFixesFor(ctx, fs, s.Log, repo, s.Now())
	switch {
	case n == nil && len(fixes) == 0:
		return nil
	case n == nil:
		n = &recoveryNeed{NoCheck: true}
	}
	n.joinTeamFixes(fixes)
	if len(fixes) > 0 && !agentCall(r) {
		ok, err := s.editAccess(ctx, r, repo, false)
		n.TeamAdmin = err == nil && ok
	}
	if n.NoCheck {
		return n
	}
	if n.Undo != "" {
		ok, err := s.editAccess(ctx, r, repo, false)
		n.Admin = err == nil && ok
	}
	if n.Action == string(recovery.HandOutAgain) && n.Did == "" {
		may, _ := s.allowShown(ctx, r, repo)
		n.HandOut = may && (s.TaskRounds != nil || s.keepsGiveBacks())
	}
	return n
}

// triedWords is a told line's "Already tried" list ("hand_out_again #42, …")
// in plain words.
func triedWords(tried string) string {
	list := strings.Split(tried, ", ")
	for i, t := range list {
		action, target, _ := strings.Cut(t, " ")
		list[i] = recoveryActionWords(action, target)
	}
	return strings.Join(list, ", ")
}

// recoveryActionWords is the helper's pick in plain words.
func recoveryActionWords(action, target string) string {
	if action == "" || action == string(recovery.AskPerson) {
		return "ask a person"
	}
	return strings.TrimSpace(strings.ReplaceAll(action, "_", " ") + " " + target)
}

// recoveryRow is the item as a shared row.
func (d liveData) recoveryRow(n recoveryNeed) uiRow {
	r := uiRow{ID: "recovery", Pill: &uiPill{Text: "Stuck", Tone: toneWarn}, Title: "See why work is stuck", Line: "Worked out by " + n.Helper}
	var refs []string
	for _, x := range n.Stuck {
		if strings.Contains(x.Ref, "#") && !slices.Contains(refs, x.Ref) {
			refs = append(refs, x.Ref)
		}
	}
	r.Holds = max(d.needBoard().Up(refs...), 1)
	if len(refs) == 1 {
		r.Title = "See why " + d.named(refs[0]) + " is stuck"
		r.Change, _ = prOf(refs[0])
	}
	switch {
	case n.Cause != "":
		r.Line = "“" + needslist.Capital(n.Cause) + "” Suggested by " + n.Helper
	case n.Did != "":
		r.Title = "Check what Mergepace did: " + n.Did
	}
	if n.Did != "" {
		r.Details = append(r.Details, "What Mergepace did: "+n.Did+".")
	}
	if n.Tried != "" {
		r.Details = append(r.Details, "Mergepace already tried this: "+triedWords(n.Tried)+". It won't try it twice.")
	}
	if n.Person != "" {
		r.Details = append(r.Details, n.Person)
	}
	var why []string
	for _, x := range n.Stuck {
		line := "Stuck: " + recovery.Words(x.Kind)
		if x.Ref != "" {
			line += " · " + x.Ref
		}
		if x.Tried {
			line += " (Mergepace's own fix was tried and didn't help)"
		}
		why = append(why, line)
	}
	if n.Cause != "" {
		answer := upperFirst(n.Helper) + " answered: “" + needslist.Capital(n.Cause) + "” Picked: " + recoveryActionWords(n.Action, n.Target)
		if n.Sure != "" {
			answer += " (sure: " + n.Sure + ")"
		}
		why = append(why, answer+".")
	}
	why = append(why, "Mergepace checks every answer against its own facts, and only does an action from its safe list.")
	r.Fold = &uiFold{Summary: "Why", Extra: htmlList(why)}
	r.Action = d.recoveryButton(n)
	if f := n.Team; f != nil {
		r.Details = append(r.Details, teamFixLines(*f, n.TeamAdmin)...)
		if n.TeamAdmin {
			// The team's fix is the item's one button; what it had goes beside.
			apply, no := d.teamFixButtons(*f)
			r.Also = append(r.Also, no, r.Action)
			r.Action = apply
		}
	}
	return r
}

// OperatorFixStore is the part of the database that keeps the fixes
// Mergepace's team suggested (store.DB's operator fixes; #828). Without
// it, no suggestion shows.
type OperatorFixStore interface {
	OperatorFixes(ctx context.Context, owner string) ([]store.OperatorFix, error)
	AskOperatorFix(ctx context.Context, id int64, to operator.FixState, by, why string, at time.Time) (bool, error)
	EndOperatorFix(ctx context.Context, id int64, state operator.FixState, result string, at time.Time) error
}

// teamFix is a fix Mergepace's team suggested to a repository's admins,
// where it didn't choose "Fix what's safe" (docs/design/operator/README.md,
// "What an operator may do": Suggest it; #828).
type teamFix struct {
	ID     int64
	Action recovery.Action
	Target string
	For    string
	// Why is the operator's reason: display text only, never a link.
	Why string
}

// teamFixesMax bounds the suggestions one repository's Needs you shows.
const teamFixesMax = 5

// teamFixPath is, under a repository's path, where a suggestion's Apply
// and No thanks post.
const teamFixPath = "/team-fix"

// teamFixesFor are repo's suggestions in fs still waiting for its admins
// at now, from the database only; none without fs, or when they can't be
// read just now.
func teamFixesFor(ctx context.Context, fs OperatorFixStore, log *slog.Logger, repo string, now time.Time) []teamFix {
	if fs == nil {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, recoveryToldReadTimeout)
	defer cancel()
	owner, _, _ := strings.Cut(repo, "/")
	saved, err := fs.OperatorFixes(rctx, owner)
	if err != nil {
		log.Warn("needs you: couldn't read the fixes Mergepace's team suggested", "repo", repo, "err", err)
		return nil
	}
	return teamFixesOf(saved, repo, now)
}

// teamFixesOf are the fixes among saved that wait for repo's admins at
// now (operator.SuggestionOpen), oldest first, at most teamFixesMax. An
// action without a button is left out (fail closed).
func teamFixesOf(saved []store.OperatorFix, repo string, now time.Time) []teamFix {
	var out []teamFix
	for i := len(saved) - 1; i >= 0 && len(out) < teamFixesMax; i-- { // saved is newest first
		f := saved[i]
		if !strings.EqualFold(f.Repo, repo) || !operator.SuggestionOpen(f.State, f.SuggestedAt, now) || operator.Label(f.Action) == "" {
			continue
		}
		out = append(out, teamFix{ID: f.ID, Action: f.Action, Target: f.Target, For: f.For, Why: f.SuggestedWhy})
	}
	return out
}

// joinTeamFixes puts fixes on n: the first about one of the check's stuck
// things joins its item, and the rest are items of their own.
func (n *recoveryNeed) joinTeamFixes(fixes []teamFix) {
	refs := []string{n.Target}
	for _, x := range n.Stuck {
		refs = append(refs, x.Ref)
	}
	for _, f := range fixes {
		if !n.NoCheck && n.Team == nil && operator.SameThing(f.Target, f.For, refs) {
			n.Team = &f
			continue
		}
		n.Apart = append(n.Apart, f)
	}
}

// teamFixWhat is what f would do, and to what, in words: "update the
// branch · PR #12".
func teamFixWhat(f teamFix) string {
	what := lowerFirst(operator.Label(f.Action))
	if f.Target != "" {
		what += " · " + f.Target
	}
	return what
}

// teamFixLines are the lines that say what f would do and why, and who
// may answer when the viewer can't.
func teamFixLines(f teamFix, admin bool) []string {
	lines := []string{operator.Team + " suggests: " + teamFixWhat(f) + ".", "Their reason: “" + f.Why + "”"}
	if admin {
		return append(lines, "It runs as your own press, after Mergepace checks it still applies. Your recovery setting stays as it is.")
	}
	return append(lines, teamFixWhoCan)
}

// teamFixWhoCan is what someone who may not answer a suggestion is told.
const teamFixWhoCan = "An admin of this repository can apply it or say no thanks."

// teamFixButtons are f's two buttons: apply it, and No thanks.
func (d liveData) teamFixButtons(f teamFix) (apply, no *uiAction) {
	id := strconv.FormatInt(f.ID, 10)
	return d.needPost(operator.Label(f.Action), teamFixPath, "fix", id, "do", "apply"),
		d.needPost("No thanks", teamFixPath, "fix", id, "do", "no")
}

// teamFixRow is a suggestion about something no other item is about.
func (d liveData) teamFixRow(f teamFix, admin bool) uiRow {
	r := uiRow{ID: "team-fix-" + strconv.FormatInt(f.ID, 10), Title: "Answer the fix " + operator.Team + " suggests", Holds: max(d.needBoard().Up(f.Target), 1),
		Line: upperFirst(teamFixWhat(f)) + ".", Pill: &uiPill{Text: "Suggested", Tone: toneWarn},
		Details: teamFixLines(f, admin)}
	if admin {
		apply, no := d.teamFixButtons(f)
		r.Action, r.Also = apply, []*uiAction{no}
		return r
	}
	r.Line += " " + teamFixWhoCan
	r.Action = needLink("Open Agents", agentsPath(d.Repo))
	return r
}

// The press's answers, in plain words.
const (
	teamFixRefused = "Only an admin of this repository can apply or refuse a fix Mergepace's team suggested. Ask one of them."
	teamFixGone    = "That suggestion isn't waiting any more: it was answered, or what it was about moved on. Needs you below is as it is now."
	teamFixProblem = "Couldn't save that just now, so nothing changed. Try again in a minute."
	teamFixNone    = "This server keeps no suggested fixes. Nothing changed."
	teamFixAsk     = "Press the suggestion's button again: Mergepace didn't get which one."
)

// pressTeamFix is POST /r/{owner}/{name}/team-fix: an admin of the
// repository applies a fix Mergepace's team suggested (do apply: it runs
// as that person's own press, on the repository's next dispatcher run,
// after the target is checked again) or refuses it (do no). The admin
// check is made again here, whatever the page showed; a key's or an
// agent's call is refused. The workspace's recovery setting never changes.
func (s *Server) pressTeamFix(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if r.Header.Get("Authorization") != "" || agentCall(r) {
		s.liveFail(w, r, repo, teamFixRefused, http.StatusForbidden)
		return
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.liveFail(w, r, repo, teamFixRefused, http.StatusForbidden)
		return
	}
	fs, _ := s.Launch.Store.(OperatorFixStore)
	if fs == nil {
		s.liveFail(w, r, repo, teamFixNone, http.StatusNotFound)
		return
	}
	id, err := strconv.ParseInt(r.PostFormValue("fix"), 10, 64)
	do := r.PostFormValue("do")
	if err != nil || id <= 0 || (do != "apply" && do != "no") {
		s.liveFail(w, r, repo, teamFixAsk, http.StatusUnprocessableEntity)
		return
	}
	login, _ := s.userID(r)
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	switch done, err := answerTeamFix(ctx, fs, repo, id, do == "apply", pagePauseBy(login), s.Now()); {
	case err != nil:
		s.Log.Warn("needs you: answering a fix Mergepace's team suggested", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, teamFixProblem, http.StatusServiceUnavailable)
		return
	case !done:
		s.liveFail(w, r, repo, teamFixGone, http.StatusConflict)
		return
	case do == "apply":
		s.Log.Info("needs you: a suggested fix applied", "repo", repo, "fix", id, "by", login)
		s.kickAfter(ctx, repo, 0) // so it runs now, not at a later run
	default:
		s.Log.Info("needs you: a suggested fix refused", "repo", repo, "fix", id, "by", login)
	}
	if s.liveApply(w, r, repo, func(*liveData) {}) { // Needs you is built again from the saved fixes
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// answerTeamFix applies (apply) or refuses suggestion id of repo, as by,
// at now: done is false when it isn't one of repo's suggestions still
// waiting (answered, moved on, or another repository's). One nobody
// answered in time ends as such first. Applied, it is asked to run as by's
// own press, with the reason the team gave.
func answerTeamFix(ctx context.Context, fs OperatorFixStore, repo string, id int64, apply bool, by string, now time.Time) (done bool, err error) {
	owner, _, _ := strings.Cut(repo, "/")
	saved, err := fs.OperatorFixes(ctx, owner)
	if err != nil {
		return false, err
	}
	var f *store.OperatorFix
	for i := range saved {
		if saved[i].ID == id && strings.EqualFold(saved[i].Repo, repo) && saved[i].State == operator.FixSuggested {
			f = &saved[i]
			break
		}
	}
	switch {
	case f == nil:
		return false, nil
	case !operator.SuggestionOpen(f.State, f.SuggestedAt, now):
		return false, fs.EndOperatorFix(ctx, id, operator.FixRefused, operator.Unanswered, now)
	case !apply:
		return true, fs.EndOperatorFix(ctx, id, operator.FixRefused, by+" said no thanks", now)
	}
	why := strings.TrimSpace(f.SuggestedWhy)
	if why == "" {
		why = "applied what " + operator.Team + " suggested"
	}
	return fs.AskOperatorFix(ctx, id, operator.FixAsked, by, why, now)
}

// recoveryButton is the item's one button: Undo for a paused connection,
// the suggested fix when there is a button for it, else where to look.
func (d liveData) recoveryButton(n recoveryNeed) *uiAction {
	team := needLink("Open Agents", agentsPath(d.Repo))
	switch {
	case n.Undo != "" && n.Admin:
		return uiPostAction("Undo", repoPath(d.Repo)+"/agents/resume", "launcher", n.Undo)
	case n.Undo != "":
		return team
	case n.Action == string(recovery.HandOutAgain) && n.HandOut && n.Did == "":
		return d.needPost("Hand it out again", "/tasks/hand-out-again", "task", n.Target)
	case n.Action == string(recovery.HandOutAgain) && n.Target != "":
		return needLink("See "+n.Target, whyTaskPath(d.Repo, n.Target))
	}
	refs := []string{n.Target}
	for _, x := range n.Stuck {
		refs = append(refs, x.Ref)
	}
	for _, ref := range refs {
		if pr, ok := prOf(ref); ok {
			return needLink("See PR #"+strconv.Itoa(pr), whyPRPath(d.Repo, pr))
		}
	}
	return team
}

// recoveryNotify gives repo's admins the notice for a told check, in the
// background (kept while away: notify.AwayKeeps).
func (s *Server) recoveryNotify(repo, stuckKey, did string, at time.Time) {
	if s.Notify == nil {
		return
	}
	d, ok := notify.Recovery(repo, stuckKey, recoveryRefsOf(stuckKey), did, at, s.notifyLinks())
	if !ok {
		return
	}
	s.goBackground("recovery notice", func() {
		ctx, cancel := context.WithTimeout(context.Background(), looserDeliverTimeout)
		defer cancel()
		if _, err := notify.Deliver(ctx, s.Notify, d, s.notifyRecipients(), at); err != nil {
			s.notifyErr("delivering", err)
		}
	})
}

// recoveryEmailProblems are the told checks of repos not yet emailed, at
// most room of them, already claimed (keys, to give back if the send
// fails): one per check, sent once per stuck thing. None until the oldest
// unsent one is notify.RecoveryFoldFor old; then the younger ones go too.
func (s *Server) recoveryEmailProblems(ctx context.Context, a *AlertEmail, repos []string, room int, now time.Time) ([]alertProblem, []string) {
	if s.Recovery.Store == nil || room <= 0 {
		return nil, nil
	}
	type told struct {
		repo string
		t    recoveryTold
	}
	var old, young []told
	m := s.recoveryMemory()
	m.mu.Lock()
	for _, repo := range repos {
		t, ok := m.told.Get(strings.ToLower(repo))
		if !ok || t.line == "" || t.key == "" || now.Sub(t.at) >= recoveryCauseFor {
			continue
		}
		if now.Sub(t.at) >= notify.RecoveryFoldFor {
			old = append(old, told{repo, t})
		} else {
			young = append(young, told{repo, t})
		}
	}
	m.mu.Unlock()
	to := alertAddrKey(a.To)
	links := s.notifyLinks()
	var out []alertProblem
	var keys []string
	giveBack := func() {
		for _, k := range keys {
			if err := a.Keys.ForgetEventOnce(context.WithoutCancel(ctx), alertKeyRepo, k); err != nil {
				s.Log.Warn("alert email: couldn't give back a stuck thing; it won't be sent", "err", err)
			}
		}
	}
	claim := func(list []told) bool {
		for _, x := range list {
			if len(out) == room {
				return true
			}
			fresh := false
			for _, tok := range strings.Split(x.t.key, ",") {
				key := "alert_email:" + to + ":" + strings.ToLower(x.repo) + ":recovery:" + tok
				first, err := a.Keys.ClaimEventOnce(ctx, alertKeyRepo, key, now)
				if err != nil {
					if !errors.Is(err, ErrNoDatabase) {
						s.Log.Warn("alert email: couldn't check what was already sent; trying again next round", "err", err)
					}
					return false
				}
				if first {
					fresh = true
					keys = append(keys, key)
				}
			}
			if fresh {
				out = append(out, alertProblem{Repo: x.repo, Link: links.Repo(x.repo), Key: "recovery",
					Text: notify.RecoveryText(x.repo, recoveryRefsOf(x.t.key), x.t.did)})
			}
		}
		return true
	}
	if !claim(old) {
		giveBack()
		return nil, nil
	}
	if len(out) == 0 {
		return nil, nil // nothing old enough is unsent: the young ones wait
	}
	if !claim(young) {
		giveBack()
		return nil, nil
	}
	return out, keys
}
