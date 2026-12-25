package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// rulesAdvanced is the Rules page's "Merge safety" section (trusted reviewer
// accounts, agent checks, the brake, "Only known agents", the required
// check; merge.html's <h2>), as messages name it. Rule lines aren't in it:
// they are changed only in Customize (#3225).
const rulesAdvanced = "Merge safety"

// stopView is the Rules tab's card for the stop after a bad merge (#1141):
// what stopped merging, how it ends, and "Resume merging" for admins.
type stopView struct {
	Repo string
	// Why says what stopped merging; Ends how it ends by itself, or that
	// a person ends it.
	Why, Ends string
	// CanResume shows "Resume merging" (the repository's admins, signed
	// in, settings kept); without it the card says who can, or NoSettings
	// why nobody can here.
	CanResume, NoSettings bool
	// Resumed: merging was just resumed from this page.
	Resumed bool
	// Hidden: not shown. A stop a person ended is, unless the page is the
	// one "Resume merging" led to (resumedView).
	Hidden bool
	// ended is when that person ended it (Hidden cards only).
	ended time.Time
}

// stopViewFor is repo's stop card under policy, or nil when merging isn't
// stopped (or can't be told yet: can_merge says so). It reads the stop
// without saving it (mergeStopShown). After a person resumed merging it
// is a hidden "Merging resumed." card, which resumedView shows on the
// page "Resume merging" led to.
func (s *Server) stopViewFor(repo string, policy mergerule.Policy, canEdit bool) *stopView {
	stop, known := s.mergeStopShown(repo, policy)
	if !known {
		return nil
	}
	if stop == nil {
		saved := s.savedStop(repo)
		if saved == nil || saved.On() || saved.EndedBy == "" {
			return nil
		}
		return &stopView{Repo: repo, Resumed: true, Hidden: true, ended: saved.Ended}
	}
	before, after := s.stopWords(repo, stop)
	v := &stopView{Repo: repo, CanResume: canEdit, NoSettings: s.Settings == nil,
		Why:  strings.ToUpper(before[:1]) + before[1:] + fmt.Sprintf("#%d", stop.PR) + after,
		Ends: "It stays stopped until an admin resumes it."}
	if policy.StopAfter() == mergerule.StopUntilGreen {
		v.Ends = "It merges again by itself once main has been green for 30 minutes, or when an admin resumes it."
	}
	if ends := stopEnds(stop, policy); ends.After(s.Now()) {
		v.Ends = "Tests pass on main again, so it merges again by itself at about " + sinceText(ends, s.Now()) + " if they keep passing, or when an admin resumes it."
	}
	if v.NoSettings {
		v.Ends = "It stays stopped until the server restarts."
		if policy.StopAfter() == mergerule.StopUntilGreen {
			v.Ends = "It merges again by itself once main has been green for 30 minutes, or when the server restarts."
		}
	}
	return v
}

// rulesJumps are the parts of the Rules page a link can ask to see
// (?open=<name>): the Overview's links name the part in the query too,
// because the server never sees the #anchor and the part sits in a fold.
var rulesJumps = map[string]bool{moreJump: true, "recent": true, "pace": true, "planner": true, "approvers": true, "answers": true, agentsJump: true, principlesJump: true, agentRulesJump: true, tasksJump: true, noTestsJump: true, checklistJump: true, ciStatusesJump: true}

// rulesJump is the part ?open= names, or "" (an unknown name opens nothing).
func rulesJump(r *http.Request) string {
	if j := r.URL.Query().Get("open"); rulesJumps[j] {
		return j
	}
	return ""
}

// resumedKey is the "resumed" value of the page "Resume merging" leads to:
// when the stop ended, in seconds.
func resumedKey(ended time.Time) string { return strconv.FormatInt(ended.Unix(), 10) }

// resumedView is the card shown on the page "Resume merging" led to
// (?resumed=<when the stop ended>): "Merging resumed." shows only when that
// is when the repository's last stop was ended by a person, never on a
// link that just says resumed. Nothing is used up, so a reload says the
// same.
func resumedView(r *http.Request, repo string, v *stopView) *stopView {
	if v == nil || !v.Hidden {
		return v
	}
	if got := r.URL.Query().Get("resumed"); got != "" && got == resumedKey(v.ended) {
		v.Hidden = false
		return v
	}
	return nil
}

// ---- The one-choice Rules page (#282) -------------------------------------
//
// docs/design/ui/README.md, "Rules and settings without typing", "Rules
// page: one choice": one question with four answers, each a ready-made set
// (mergerule.Preset). Picking one saves at once when nothing gets looser;
// otherwise the page lists the "Looser:" lines first. Every pick carries the
// version of the rules the page showed, and the server checks it again
// under the settings lock, so a pick made on a page that is out of date
// saves nothing.

// answerNames are the four answers, in the page's order.
var answerNames = []string{"people_approve", "only_docs", "small_changes", "tests_pass"}

// answerTitles are the answers' names on every page: the levels' (rulesLevels),
// as Rules asks, and the preset's own for the others.
var answerTitles = func() map[string]string {
	titles := maps.Clone(mergerule.PresetTitles)
	for _, l := range rulesLevels {
		titles[l.name] = l.title
	}
	return titles
}()

// recommendedAnswer is the answer marked Recommended: the default rules.
const recommendedAnswer = "only_docs"

// riskyReviewerChoice is the form value of "Use a reviewer agent for risky
// files" (risky=reviewer).
const riskyReviewerChoice = "reviewer"

// answerCard is one answer on the page.
type answerCard struct {
	Name, Title, Text string
	Recommended, On   bool
	// Risky is riskyReviewerChoice on the card of the answer in force when
	// risky files are on a reviewer agent: pressing it sends
	// answer:<name>:reviewer, so it keeps that choice (and saves nothing)
	// instead of warning as if risky files went to a person (#2859).
	Risky string
}

// answerConfirm is the "Looser:" (and "Removed:") confirmation of a pick
// that would loosen the rules, or leave the repository's own rules
// (changeMergeView.Pick).
type answerConfirm struct {
	Name, Title, Risky, Version string
	Lines                       []string
	// Alone: risky files get a reviewer agent because nobody else can
	// approve here (riskyReader).
	Alone bool
}

// answerWarn is the one-person warning of a pick that needs a person when
// nobody else can approve pull requests here.
type answerWarn struct {
	Name, Title, Version string
}

// answersView is the "When can agents' pull requests merge?" card.
type answersView struct {
	Repo  string
	Cards []answerCard
	// Own is the fifth card, selected, when the rules in force match none
	// of the four answers: "Your own rules (N rules)", or the server's
	// when nothing is saved (OwnServer).
	Own       int
	OwnServer bool
	// Lines is one sentence per rule line in force, in order, for every
	// state (ruleSentences).
	Lines []ruleSentence
	// NoTestsUnreadable: the "Needs no tests" patterns in force that
	// Mergepace can't read (unreadableNoTests), each marked on What's on
	// now (#1769).
	NoTestsUnreadable []string
	// Guard: the rules in force hold everything back while tests fail or
	// haven't run, so "Always" may say so; GuardServer: the server's own
	// minimum does (From server · locked). Neither is shown otherwise
	// (a floor without the tests line, lock.merge open).
	Guard, GuardServer bool
	// Merges: Mergepace merges here what the rules allow.
	Merges bool
	// ServerDefault: nothing is saved for the repository; the server's
	// rules are in force.
	ServerDefault bool
	// FromFile: the server keeps no repository settings, so the rules come
	// from its .mergepace.yml and can't be changed here.
	FromFile bool
	CanEdit  bool
	// Loading: an admin can't pick yet because saved settings are still
	// loading; Blocked: because the repository's ID can't be read (the
	// page's problem says why). Otherwise, without CanEdit, only the
	// repository's admins can change the rules.
	Loading, Blocked bool
	// Version is the version of the rules shown, sent with every pick.
	Version string
	// NoApprovers: nobody but whoever opens a pull request can approve
	// one here (known, not guessed).
	NoApprovers bool
	// Saved: the pick just made was saved; Unchanged: it changed nothing.
	Saved, Unchanged bool
	// Stale: the rules changed since the page was shown; nothing was
	// saved and the page shows the current rules.
	Stale bool
	// Problem: a pick made with script failed; shown inside the card
	// (answerProblem).
	Problem string
	// Warn is the one-person warning of the pick just made (shown on
	// Change who may merge, whose changeMergeView carries a pick that asks
	// first).
	Warn *answerWarn
	// Marker is where the rules in force come from, on each line of What's
	// on now (mergeHold.marker); nil when that can't be read.
	Marker *levelMarker
	// LockText: a level above (or the server) locks the rules, and this
	// sentence ("Locked by organization acme. An admin of acme can unlock
	// it.") takes the place of Change who may merge and Advanced rules.
	// KeptNote: the repository's own rules are kept meanwhile.
	LockText, KeptNote string
	// Refused is the save check's refusal of the pick just made under an
	// "only stricter" level above (mergeRefusal's sentences), and
	// RefusedName the answer it marks.
	Refused     []string
	RefusedName string
}

// rulesVersion is the version of the merge rules in force (own: the
// repository's own): it changes whenever they do.
func rulesVersion(p mergerule.Policy, own bool) string {
	b, _ := json.Marshal(struct {
		Own    bool             `json:"own"`
		Policy mergerule.Policy `json:"policy"`
	}{own, p})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// answerOf is which of the four answers p's lines are, and whether risky
// files (and open security alerts) go to a reviewer agent instead of the
// answer's person ("Use a reviewer agent for risky files"). The
// risky-files list may be the repository's own. "" means none.
func answerOf(p mergerule.Policy) (name string, riskyReviewer bool) {
	a, _, ok := mergerule.ReadBack(p)
	if !ok {
		return "", false
	}
	for _, n := range answerNames {
		pa := presetAnswers(n)
		if a.AgentsMerge != pa.AgentsMerge || (a.AgentsMerge != mergerule.MergeEverything && a.Rest != pa.Rest) {
			continue
		}
		switch a.Risky {
		case pa.Risky:
			return n, false
		case mergerule.Outcome{Kind: mergerule.ReviewerAgent}:
			return n, true
		}
	}
	return "", false
}

// presetAnswers is the ready-made set name as answers (without its
// risky-files list).
func presetAnswers(name string) mergerule.Answers {
	p, _ := mergerule.Preset(name)
	a, _, _ := mergerule.ReadBack(p)
	a.RiskyFiles = nil
	return a
}

// answerPolicy is the rules answer name makes from cur, the rules in force:
// cur's risky-files list is kept, and so are what isn't part of an answer
// (review.*, the trusted reviewer accounts, merge.agent_checks: never
// dropped silently, #154; merge.needs_no_tests, #3913). The brake and
// merge.queue (#4719) are copied from saved, the repository's own saved
// rules as saved (nil: none), never from cur: a value the repository
// doesn't set stays unset, so it keeps following the server's, and a later
// stricter server brake still applies.
func answerPolicy(name string, cur mergerule.Policy, saved *mergerule.Policy, riskyReviewer bool) (mergerule.Policy, mergerule.Answers) {
	a := presetAnswers(name)
	a.RiskyFiles = mergerule.StartAgain(cur).RiskyFiles
	if riskyReviewer {
		a.Risky = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
	}
	p := a.Lines()
	p.Preset = name
	p.Review, p.Reviewers = cur.Review, slices.Clone(cur.Reviewers)
	p.AgentChecks = cur.AgentChecks
	p.NeedsNoTests = slices.Clone(cur.NeedsNoTests)
	p = p.WithBrake(saved).WithSwitches(saved)
	p.Queue = savedQueue(saved)
	return p.Normalize(), a
}

// answerRules is what picking answer name does to st, a repository's
// settings, under base, the server's: save is what gets saved, cur the rules
// in force now and next the rules in force once save is saved (the brake
// inherited as Settings.Apply does). Compare cur with next, never with save.
func answerRules(name string, st settings.Settings, base config.Config, riskyReviewer bool) (save, cur, next mergerule.Policy, a mergerule.Answers) {
	cur = st.Apply(base).Merge
	save, a = answerPolicy(name, cur, st.Merge, riskyReviewer)
	st.Merge = &save
	return save, cur, st.Apply(base).Merge, a
}

// needsPeople reports whether answers a need a person's approval somewhere.
func needsPeople(a mergerule.Answers) bool {
	return a.Risky.Kind == mergerule.People || (a.AgentsMerge != mergerule.MergeEverything && a.Rest.Kind == mergerule.People)
}

// answerText is the sentence under an answer. merges: Mergepace merges the
// pull requests the rules allow ("then Mergepace merges it", "Fastest");
// riskyReviewer: risky files go to a reviewer agent; nobody: nobody but
// whoever opened a pull request can approve it here. Its texts say it as
// the page's note does ("Only you can approve pull requests here"):
// a person other than you is needed. The note says once that nobody else
// can give it, above the answers, so no answer repeats it (#2932).
func answerText(name string, merges, riskyReviewer, nobody bool) string {
	risky := "Risky files wait for a person."
	switch {
	case riskyReviewer:
		risky = "Risky files get a reviewer agent."
	case nobody:
		risky = "Risky files need 1 person other than you."
	}
	switch name {
	case "people_approve":
		switch {
		case riskyReviewer && nobody:
			return "Every pull request needs 1 person other than you, except risky files and open security alerts, which get a reviewer agent."
		case riskyReviewer:
			return "A person approves every pull request, except risky files and open security alerts, which get a reviewer agent."
		case nobody:
			return "Every pull request needs 1 person other than you."
		}
		return "A person approves every pull request. Safest, and slowest while you're away."
	case "only_docs":
		then := "then Mergepace merges it."
		if !merges {
			then = "then an agent merges it."
		}
		return "Another agent reviews each pull request, " + then + " Docs merge on their own. " + risky
	case "small_changes":
		return "Changes up to 300 lines and 15 files merge once tests pass. Bigger ones get a reviewer agent. " + risky
	case "tests_pass":
		if merges {
			return "Everything merges once tests pass. " + risky + " Fastest."
		}
		return "Everything merges once tests pass. " + risky
	}
	return ""
}

// answersViewFor is the answers card for p, the rules in force (own: the
// repository's own saved rules). merges is whether Mergepace merges here.
func (s *Server) answersViewFor(ctx context.Context, repo string, p mergerule.Policy, own, canEdit, merges bool) *answersView {
	v := &answersView{Repo: repo, ServerDefault: !own && s.Settings != nil, FromFile: s.Settings == nil,
		CanEdit: canEdit, Version: rulesVersion(p, own), Merges: merges}
	if n, ok := s.approversForRules(ctx, repo, p.Reviewers); ok && n == 0 {
		v.NoApprovers = true
	}
	on, riskyReviewer := answerOf(p)
	for _, n := range answerNames {
		c := answerCard{Name: n, Title: answerTitles[n], Recommended: n == recommendedAnswer, On: n == on}
		c.Text = answerText(n, merges, c.On && riskyReviewer, v.NoApprovers)
		if c.On && riskyReviewer {
			c.Risky = riskyReviewerChoice
		}
		v.Cards = append(v.Cards, c)
	}
	v.Lines = ruleSentences(p, v.NoApprovers)
	if v.NoApprovers {
		if lines, ok := s.soloLines(ctx, repo, p); ok {
			v.Lines = lines
		}
	}
	markUnreadable(v.Lines, p, canEdit && !mergerule.TestsLineFirst(p))
	s.markRiskyReviewers(ctx, repo, v.Lines, p, canEdit, v.Version)
	v.NoTestsUnreadable = unreadableNoTests(p)
	if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok && testsGuard(floor) {
		v.Guard, v.GuardServer = true, true
	} else {
		v.Guard = testsGuard(p)
	}
	if on == "" {
		v.Own, v.OwnServer = len(p.Rules)+1, !own
	}
	return v
}

// Risky files with one reviewer agent (#5635): while only one account can
// approve, 2 reviewer agents could never both approve, so the risky-files
// line on What's on now says why it asks 1; once a second reviewer account
// can approve (reviewersFact, the same check as Setup's reviewers row),
// it offers 2 with one button. Nothing about the rules changes until an
// admin presses it.
const (
	// riskyTwoAction is the action "Use 2 reviewer agents for risky files"
	// posts (saveRiskyTwo).
	riskyTwoAction = "risky_two_reviewers"
	riskyTwoLabel  = "Use 2 reviewer agents for risky files"
	riskyOneNote   = "Only one account can approve here, so risky files and open security alerts get 1 reviewer agent: 2 could never both approve. Add a reviewer account to ask for 2."
	riskyTwoNote   = "A second reviewer account can approve here, so risky files and open security alerts can get 2 reviewer agents."
	riskyTwoOnlyOn = "Nothing was saved: only one account can approve here, so 2 reviewer agents could never both approve. Add a reviewer account first (Agents), then try again."
	riskyTwoGone   = "Nothing was saved: risky files no longer get 1 reviewer agent here. The page shows the rules as they are now."
)

// markRiskyReviewers gives the risky-files line of What's on now its note
// and its one action when it asks 1 reviewer agent: while only one account
// can approve, why (with "Add a reviewer account"); once a second one can,
// "Use 2 reviewer agents for risky files" for someone who may change the
// rules (canEdit), posting version, the version of the rules shown. A line
// with a note of its own (the server's built-in rules where nobody else can
// approve, soloLines) keeps it; when who can approve can't be read, the
// line says nothing more.
func (s *Server) markRiskyReviewers(ctx context.Context, repo string, lines []ruleSentence, p mergerule.Policy, canEdit bool, version string) {
	i := slices.IndexFunc(lines, func(l ruleSentence) bool { return l.name == mergerule.LineRisky })
	if i < 0 || lines[i].Note != "" || lines[i].then.Kind != mergerule.ReviewerAgent || lines[i].then.ReviewersNeeded() != 1 {
		return
	}
	r := s.reviewersFact(ctx, repo)
	switch {
	case !r.Read:
	case !r.Other:
		lines[i].Note = riskyOneNote
		if canEdit {
			lines[i].Action = &uiAction{Label: "Add a reviewer account", Href: reviewersFixHref(repo)}
		}
	case canEdit:
		if _, ok := riskyTwoReviewers(p); !ok {
			return
		}
		lines[i].Note = riskyTwoNote
		act := uiPostAction(riskyTwoLabel, "/r/"+repo+"/settings/merge", "action", riskyTwoAction, "v", version)
		act.Plain, act.Primary = true, true
		lines[i].Action = act
	}
}

// riskyTwoReviewers is p with 2 reviewer agents on its risky-files and
// security-alert lines (they go together, as the answers write them). ok
// is false, and p as it was, unless both lines are there asking 1
// reviewer agent.
func riskyTwoReviewers(p mergerule.Policy) (mergerule.Policy, bool) {
	rules := slices.Clone(p.Rules)
	risky, alerts := false, false
	for i, r := range rules {
		if r.Then.Kind != mergerule.ReviewerAgent || r.Then.ReviewersNeeded() != 1 {
			continue
		}
		switch {
		case r.Name == mergerule.LineRisky && len(r.When.Touches) > 0:
			risky = true
		case r.Name == mergerule.LineAlerts && r.When.Alerts == mergerule.HasAlerts:
			alerts = true
		default:
			continue
		}
		rules[i].Then = mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}
	}
	if !risky || !alerts {
		return p, false
	}
	p.Rules = rules
	return p, true
}

// riskyChangeText is "Risky files and open security alerts: 2 reviewer
// agents → 1 reviewer agent", in What's on now's words (ruleOutcomeText),
// when was and now, two saved merge rules, differ in what their
// risky-files line asks; "" when it asks the same, either has no such line,
// or they aren't merge rules. only: nothing else differs (the
// security-alert line moves with it, as the answers write them).
func riskyChangeText(was, now any) (text string, only bool) {
	a, okA := was.(mergerule.Policy)
	b, okB := now.(mergerule.Policy)
	if !okA || !okB {
		return "", false
	}
	i := slices.IndexFunc(a.Rules, func(r mergerule.Rule) bool { return r.Name == mergerule.LineRisky })
	j := slices.IndexFunc(b.Rules, func(r mergerule.Rule) bool { return r.Name == mergerule.LineRisky })
	if i < 0 || j < 0 {
		return "", false
	}
	from, to := ruleOutcomeText(a.Rules[i].Then), ruleOutcomeText(b.Rules[j].Then)
	if from == to {
		return "", false
	}
	text = "Risky files and open security alerts: " + from + " → " + to
	if len(a.Rules) != len(b.Rules) {
		return text, false
	}
	a.Rules = slices.Clone(a.Rules)
	for k := range a.Rules {
		if n := a.Rules[k].Name; n == b.Rules[k].Name && (n == mergerule.LineRisky || n == mergerule.LineAlerts) {
			a.Rules[k].Then = b.Rules[k].Then
		}
	}
	return text, sameRules(a, b)
}

// saveRiskyTwo handles "Use 2 reviewer agents for risky files": the rules
// in force with 2 reviewer agents on the risky-files and security-alert
// lines, saved as the repository's own. It is only ever stricter, so it
// saves at once, through the same checks as every Rules save: a fresh
// admin check (saveMerge), the version of the rules the page showed,
// re-read under the settings lock, and the levels above. It refuses (fail
// closed) while only one account can approve, when the lines no longer ask
// 1 reviewer agent, and if anything would get looser.
func (s *Server) saveRiskyTwo(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm) {
	ctx := r.Context()
	fail := func(code int, problem string) {
		w.WriteHeader(code)
		s.renderMerge(w, r, repo, s.mergeFormFor(r, repo, true), problem)
	}
	if rf := s.reviewersFact(ctx, repo); !rf.Read || !rf.Other {
		fail(http.StatusConflict, riskyTwoOnlyOn)
		return
	}
	base, err := s.rulesBase(ctx, repo)
	if err != nil {
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+err.Error())
		return
	}
	sent := r.PostFormValue("v")
	by, at := s.user(r), s.Now().UTC()
	heldBefore := s.heldVersionsOf(ctx, repo)
	var problem string
	code := http.StatusConflict
	before, after, err := s.updateHeld(ctx, s.heldByOf(r), repo, func(st *settings.Settings) {
		problem = ""
		own := st.Merge != nil
		cur := st.Apply(base).Merge
		if sent != rulesVersion(cur, own) {
			problem = "Nothing was saved: these rules changed since you opened the page. Here they are as they are now; change them again if you still want to."
			return
		}
		from := cur
		if own {
			from = *st.Merge
		}
		save, ok := riskyTwoReviewers(from)
		if !ok {
			problem = riskyTwoGone
			return
		}
		// What isn't part of the lines (the brake, the switches, the
		// queue) stays as saved: a value the repository doesn't set keeps
		// following the level above (as answerPolicy keeps them).
		save = save.WithBrake(st.Merge).WithSwitches(st.Merge)
		save.Queue, save.Preset = savedQueue(st.Merge), ""
		save = save.Normalize()
		if _, p := f.hold.check(s, save); p != nil {
			problem, code = p.detail, p.code
			return
		}
		trial := *st
		trial.Merge = &save
		_, looser, invalid := looserChanges(cur, trial.Apply(base).Merge)
		switch {
		case invalid != nil:
			problem, code = "Nothing was saved: "+invalid.Error(), http.StatusUnprocessableEntity
			return
		case len(looser) > 0:
			// Never looser without "Looser:" first: this button only
			// makes the rules stricter.
			problem, code = "Nothing was saved: "+looser[0], http.StatusUnprocessableEntity
			return
		}
		st.Merge, st.UpdatedBy, st.UpdatedAt = &save, by, at
	})
	if err != nil {
		code, msg, _ := heldRefused(err, http.StatusUnprocessableEntity)
		fail(code, msg)
		return
	}
	if problem != "" {
		fail(code, problem)
		return
	}
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo)
	s.queueRepoChecks(repo)
	s.Log.Info("merge rules change", "repo", repo, "by", by, "change", "risky files and open security alerts: 1 reviewer agent → 2 reviewer agents")
	to := repoPath(repo) + "/rules?saved=" + savedRules + s.savedChangedQuery(ctx, repo, heldBefore, before, after, base)
	http.Redirect(w, r, to+"#saved-line", http.StatusSeeOther)
}

// saveAnswer handles a pick of one of the four answers (action
// answer:<name>). The admin check was made fresh by saveMerge. It saves
// only when the version sent is still the rules' version, re-read under
// the settings lock: a pick that makes nothing looser saves at once; one
// that does, or that leaves the repository's own rules, shows the "Looser:"
// (and "Removed:") lines first, and saves only once "Use it" sends that
// same version back with confirm. Picking the answer that is already in
// force saves nothing, so a double click saves once.
func (s *Server) saveAnswer(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, name string) {
	// The card of the answer in force sends its risky-files choice with
	// its name (answerCard.Risky): answer:<name>:reviewer.
	name, risky, carried := strings.Cut(name, ":")
	if !slices.Contains(answerNames, name) || (carried && risky != riskyReviewerChoice) {
		s.answerProblem(w, r, repo, f, http.StatusUnprocessableEntity, "Choose one of the four answers.")
		return
	}
	sent := r.PostFormValue("v")
	confirmed := r.PostFormValue("confirm") == "1"
	riskyReviewer := carried || r.PostFormValue("risky") == riskyReviewerChoice
	by, at := s.user(r), s.Now().UTC()

	// The one-person warning (answerWarnAlone) is read before the lock (it
	// may ask GitHub); the version check below still decides whether
	// anything is saved.
	// The rules a repository without its own follows: the server's, or
	// once levels are read, those in force from the levels above.
	base, err := s.rulesBase(r.Context(), repo)
	if err != nil {
		s.answerProblem(w, r, repo, f, http.StatusServiceUnavailable, "Nothing was saved: "+err.Error())
		return
	}
	alone := false
	if pickedLevel(r) && !riskyReviewer {
		// One question, not a warning first: it says who reads risky files.
		riskyReviewer, alone = riskyReader(s, r.Context(), repo, name, base)
	} else if !riskyReviewer && s.answerWarnAlone(w, r, repo, f, name, sent, base) {
		return
	}

	var wasName string
	before := s.heldVersionsOf(r.Context(), repo)
	var (
		out     answerResult
		lines   []string
		problem string
		refusal *levelProblem
	)
	stBefore, stAfter, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		own := st.Merge != nil
		save, cur, next, a := answerRules(name, *st, base, riskyReviewer)
		lines, problem = nil, ""
		switch {
		case sameRules(cur, next) && sent != rulesVersion(cur, own):
			// Already the rules, since the page was shown: a second
			// click, or someone else picked the same. Saved once.
			out = answerAlready
			return
		case sameRules(cur, next):
			// Already the rules (with nothing saved, the server's answer:
			// pressing it saves nothing).
			out = answerUnchanged
			return
		case sent != rulesVersion(cur, own):
			out = answerStale
			return
		}
		// The levels above (#5087): a lock refuses, and so does a looser
		// answer under "only stricter", with the save check's sentences.
		if _, p := f.hold.check(s, save); p != nil {
			out, refusal = answerFloorRefused, p
			return
		}
		changes := mergerule.Changes(cur, a)
		if changes == nil {
			out, problem = answerRefused, "Nothing was saved: these rules can't be compared with the ones saved. Change the lines in Customize instead (Change in Customize, under What's on now)."
			return
		}
		leaving, _ := answerOf(cur)
		wasName = leaving
		var ask bool
		var invalid error
		if lines, ask, invalid = answerLines(cur, next, changes, leaving == ""); invalid != nil {
			out, problem = answerRefused, "Nothing was saved: "+invalid.Error()
			return
		}
		if ask && !confirmed {
			out = answerConfirmFirst
			return
		}
		out = answerSaved
		st.Merge, st.UpdatedBy, st.UpdatedAt = &save, by, at
	})
	switch {
	case err != nil:
		code, msg, _ := heldRefused(err, http.StatusUnprocessableEntity)
		s.answerProblem(w, r, repo, f, code, msg)
		return
	case out == answerRefused:
		s.answerProblem(w, r, repo, f, http.StatusUnprocessableEntity, problem)
		return
	case out == answerFloorRefused:
		// Nothing saved: the refusal is shown on the answer picked, with
		// its error marks (projects design, "The save check").
		if _, marks := refusal.ext["questions"]; f.Answers != nil && marks {
			f.Answers.Refused, f.Answers.RefusedName = strings.Split(refusal.detail, "\n"), name
			if r.Header.Get("HX-Request") != "true" {
				w.WriteHeader(refusal.code)
			}
			renderPick(s, w, r, repo, f, nil)
			return
		}
		s.answerProblem(w, r, repo, f, refusal.code, refusal.detail)
		return
	case out == answerStale:
		// Show the rules as they are now.
		g := s.mergeFormFor(r, repo, true)
		g.Answers.Stale = true
		if r.Header.Get("HX-Request") != "true" {
			w.WriteHeader(http.StatusConflict)
		}
		renderPick(s, w, r, repo, g, nil)
		return
	case out == answerConfirmFirst:
		// The page it was picked on lists the lines, and what the open
		// pull requests would do under the pick.
		pick := &answerConfirm{Name: name, Title: answerTitles[name], Version: sent, Lines: lines, Alone: alone}
		if riskyReviewer {
			pick.Risky = riskyReviewerChoice
		}
		renderPick(s, w, r, repo, s.mergeFormFor(r, repo, true), pick)
		return
	}
	s.answerDone(w, r, repo, answerOutcome{name: name, was: wasName, out: out, lines: lines, by: by,
		before: before, stBefore: stBefore, stAfter: stAfter, base: base})
}

// answerResult is what saveAnswer's look at the rules under the lock found.
type answerResult int

const (
	answerSaved answerResult = iota
	answerAlready
	answerUnchanged
	answerStale
	answerConfirmFirst
	answerRefused
	answerFloorRefused
)

// answerWarnAlone shows the one-person warning for a pick of answer name
// (sent: the rules' version the page was shown with) and says whether it
// did: an answer that needs a person when nobody else can approve, also
// the answer already in force (#2784: risky files then wait for a person
// nobody can give). Rules and the first run don't warn: they ask once, with
// a reviewer agent for risky files (riskyReader).
func (s *Server) answerWarnAlone(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, name, sent string, base config.Config) bool {
	shown, _, err := s.editChecked(r.Context(), repo)
	if err != nil {
		shown = s.Settings.For(repo)
	}
	_, cur, _, a := answerRules(name, shown, base, false)
	if !needsPeople(a) {
		return false
	}
	if n, ok := s.approversForRules(r.Context(), repo, cur.Reviewers); !ok || n != 0 || f.Answers == nil {
		return false
	}
	f.Answers.Warn = &answerWarn{Name: name, Title: answerTitles[name], Version: sent}
	s.renderChangeMerge(w, r, repo, s.changeMergeViewFor(r, repo, f))
	return true
}

// answerOutcome is what a pick that went through (saved, or nothing to save)
// hands to the answer after it.
type answerOutcome struct {
	name, was         string
	out               answerResult
	lines             []string
	by                string
	before            map[levels.Setting]int64
	stBefore, stAfter settings.Settings
	base              config.Config
}

// answerDone sends a pick that went through on to the page it goes back
// to, and records a save.
func (s *Server) answerDone(w http.ResponseWriter, r *http.Request, repo string, d answerOutcome) {
	// A pick on Change who may merge goes back to it with the Saved line;
	// one from elsewhere (Team's "Use a reviewer agent for risky files")
	// to Rules, which says it too.
	to, anchor := repoPath(repo)+"/rules?saved="+savedAnswer, "#answers"
	switch r.PostFormValue("page") {
	case rulesLevelPage:
		anchor = "#saved-line"
	case changeMergePage:
		to, anchor = repoPath(repo)+"/rules/merge?saved="+savedAnswer, "#saved-line"
	case firstRunPage:
		// The first run's "How careful" goes on to its tour.
		to, anchor = firstRunHref(repo, stepTour)+"&saved="+savedAnswer, ""
	}
	switch d.out {
	case answerUnchanged:
		to += "&unchanged=1"
	case answerSaved:
		s.forgetMerge(repo)
		s.forgetRulesFacts(repo)
		s.queueRepoChecks(repo)
		for _, l := range d.lines {
			s.Log.Info("merge rules change", "repo", repo, "by", d.by, "change", l)
		}
		s.Log.Info("merge rules saved", "repo", repo, "by", d.by, "answer", d.name)
		to += "&from=" + d.was + "&to=" + d.name + changedQuery(d.before, s.heldVersionsOf(r.Context(), repo), wroteOf(d.stBefore, d.stAfter, d.base))
	}
	http.Redirect(w, r, to+anchor, http.StatusSeeOther)
}

// answerProblem shows problem after a pick of one of the answers, with code,
// on the page it was made on (renderPick). With script, htmx swaps in only a
// part of the page and drops 4xx and 5xx answers, so there the answer is
// 200: the click always says what went wrong and what to do next.
func (s *Server) answerProblem(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, code int, problem string) {
	if f.Answers == nil {
		w.WriteHeader(code)
		s.renderMerge(w, r, repo, f, problem)
		return
	}
	// Shown where the choices are.
	f.Answers.Problem = problem
	if r.Header.Get("HX-Request") != "true" {
		w.WriteHeader(code)
	}
	renderPick(s, w, r, repo, f, nil)
}

// savedAnswer is ?saved= after a pick of one of the four answers.
const savedAnswer = "answer"

// answerLines are the lines a pick's confirmation lists, from cur, the
// rules in force, to next, with changes (mergerule.Changes, the answers'
// sentences); leaving: cur is the repository's own rules, none of the
// answers. ask is whether "Use it" must come first: when leaving, when
// anything is looser by the answers' sentences or by the line-by-line
// comparison Customize makes (with review.* and the brake), and for a
// kind of change this page doesn't know (fail closed).
func answerLines(cur, next mergerule.Policy, changes []mergerule.Change, leaving bool) (lines []string, ask bool, err error) {
	_, looser, err := looserChanges(cur, next)
	if err != nil {
		return nil, false, err
	}
	ask = leaving || len(looser) > 0
	for _, c := range changes {
		switch c.Kind {
		case mergerule.ChangeLooser:
			lines = append(lines, c.Text)
		case mergerule.ChangeRemoved, mergerule.ChangeNothingLooser:
			if leaving {
				lines = append(lines, c.Text)
			}
		}
		if looserOrUnknown(c.Kind) {
			ask = true
			if c.Kind != mergerule.ChangeLooser {
				lines = append(lines, c.Text)
			}
		}
	}
	switch {
	case len(looser) == 0:
	case !hasLooser(changes):
		// The answers' sentences found nothing looser that the
		// line-by-line comparison did: its lines come first instead.
		lines = slices.DeleteFunc(lines, func(l string) bool { return l == "Nothing gets looser." })
		lines = append(looser, lines...)
	default:
		// Only review.*, the brake and approval carry-over, which the
		// answers' sentences don't cover.
		for _, c := range slices.Concat(mergerule.ReviewChanges(cur, next), mergerule.BrakeChanges(cur, next), mergerule.SwitchChanges(cur, next)) {
			if c.Kind == mergerule.ChangeLooser {
				lines = append(lines, c.Text)
			}
		}
	}
	return lines, ask, nil
}

// looserOrUnknown reports whether a change of kind needs "Use it" first:
// anything looser, and any kind this page doesn't know (fail closed).
func looserOrUnknown(kind string) bool {
	switch kind {
	case mergerule.ChangeFilled, mergerule.ChangeNothingLooser, mergerule.ChangeRemoved, mergerule.ChangeMoved,
		mergerule.ChangeAdded, mergerule.ChangeStricter, mergerule.ChangeChanged, mergerule.ChangeRiskyFiles:
		return false
	}
	return true
}

// hasLooser reports whether changes list anything looser.
func hasLooser(changes []mergerule.Change) bool {
	return slices.ContainsFunc(changes, func(c mergerule.Change) bool { return c.Kind == mergerule.ChangeLooser })
}

// sameRules reports whether a and b are the same rules, ignoring the preset
// name (empty and missing lists are the same).
func sameRules(a, b mergerule.Policy) bool {
	a.Preset, b.Preset = "", ""
	x, _ := json.Marshal(a.Normalize())
	y, _ := json.Marshal(b.Normalize())
	return string(x) == string(y)
}

// The Saved line (ui design, "Layout (amendment, 2026-11-20)": "Undo and
// Restore go through the same path"): after a save on Rules, one line says
// what was saved with Undo, which puts back the value saved just before
// through planRestore, the code PUT …/restore uses.

// savedUndo is ?saved= after an undo, so its own line offers an undo of the
// undo.
const savedUndo = "undo"

// undoLine is the Saved line, or the question an undo asks first.
type undoLine struct {
	Repo string
	// Text is "Saved: X → Y" or "Saved: 2 changes".
	Text string
	// Setting and Version are what Undo sends; "" when there is no Undo.
	Setting string
	Version int64
	// Why says why there is no Undo, when a person can do something about
	// it; "" otherwise.
	Why string
	// Lines are the "Looser:" lines of an undo that asks first (Ask), with
	// Use it and Cancel; Confirm is what Use it sends back (undoKey of
	// Lines), so the undo saves only the lines shown. Problem is why an
	// undo restored nothing.
	Ask     bool
	Lines   []string
	Confirm string
	Problem string
}

// undoStale is why an undo or a Restore saved nothing when the setting
// changed after the page was shown: the page shows it as it is now.
const undoStale = "Nothing was restored: this changed since the page was shown. Recent changes below shows it as it is now; Restore again if you still want to."

// undoWhyOwn is why an undo can't be offered when the rules carry the
// repository's own file rules (mergeCarriesOwn, #3010).
const undoWhyOwn = "Undo isn't available here: these rules include this repository's own file rules. Change them in Customize."

// heldVersionsOf is the versions of the repository's own level now, read
// fresh; nil while there is no settings history (no levels database, or
// levels not read) or it can't be read.
func (s *Server) heldVersionsOf(ctx context.Context, repo string) map[levels.Setting]int64 {
	db := s.levelsStore()
	if db == nil || !s.levelsOn(ctx) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return nil
	}
	chain, err := db.ReadChain(ctx, r)
	if err != nil || chain.Repo == nil {
		return map[levels.Setting]int64{}
	}
	out := make(map[levels.Setting]int64, len(chain.Repo.Versions))
	for k, v := range chain.Repo.Versions {
		out[k] = v
	}
	return out
}

// changedQuery is "&changed=a,b" for the settings this save wrote (wrote)
// whose version moved from before to after; "" when none did, or when there
// was no history to read. A setting someone else saved at the same moment
// moved too, but isn't in wrote: it is never named, so Undo never offers to
// undo it (#3268).
func changedQuery(before, after map[levels.Setting]int64, wrote []levels.Setting) string {
	if before == nil || after == nil {
		return ""
	}
	var moved []string
	for k, v := range after {
		if before[k] != v && slices.Contains(wrote, k) {
			moved = append(moved, string(k))
		}
	}
	if len(moved) == 0 {
		return ""
	}
	slices.Sort(moved)
	return "&changed=" + strings.Join(moved, ",")
}

// savedChangedQuery is "&changed=…" for the Saved line after a save that
// moved the settings from before to after: from the settings history read
// before the save (heldBefore) and now, so the line offers Undo; without
// history, worked out from the settings themselves, with no Undo.
func (s *Server) savedChangedQuery(ctx context.Context, repo string, heldBefore map[levels.Setting]int64, before, after settings.Settings, base config.Config) string {
	if heldAfter := s.heldVersionsOf(ctx, repo); heldBefore != nil && heldAfter != nil {
		return changedQuery(heldBefore, heldAfter, wroteOf(before, after, base))
	}
	return movedQuery(before, after, base)
}

// wroteOf is the settings a save changed, from the settings before and
// after it as the save itself worked them out (not as read again later, so
// never a save someone else made meanwhile).
func wroteOf(before, after settings.Settings, base config.Config) []levels.Setting {
	moved := levels.MovedBetween(before, after, base)
	out := make([]levels.Setting, 0, len(moved))
	for _, m := range moved {
		out = append(out, m.Setting)
	}
	return out
}

// movedQuery is "&changed=a,b" for the settings that differ between before
// and after, for a Saved line without settings history; "" when none
// differ. For one setting it adds "&was=", the value before in the form
// wasFromLink reads back, when the setting has one (never free text); the
// value now is read again when the page loads, never taken from the link.
func movedQuery(before, after settings.Settings, base config.Config) string {
	moved := levels.MovedBetween(before, after, base)
	if len(moved) == 0 {
		return ""
	}
	names := make([]string, 0, len(moved))
	for _, m := range moved {
		names = append(names, string(m.Setting))
	}
	q := "&changed=" + strings.Join(names, ",")
	if len(moved) == 1 {
		if was, ok := wasToLink(moved[0].Setting, moved[0].Was); ok {
			q += "&was=" + url.QueryEscape(was)
		}
	}
	return q
}

// linkChoices are the settings held as text that can only be one of a
// few known values (levels.ValidValue refuses any other), so their earlier
// value may travel in a link. Other text settings (the label, the
// instructions) are free text and never do.
var linkChoices = []levels.Setting{levels.Mode, levels.StopAfterBreak, levels.Planner, levels.Improver, levels.Ideas}

// linkMaxWas bounds ?was=: longer is never one of the values it carries.
const linkMaxWas = 40

// wasToLink is setting's value v in the form wasFromLink reads back; ok is
// false for a setting whose value can't travel in a link (free text,
// lists, or a value it doesn't know).
func wasToLink(setting levels.Setting, v any) (string, bool) {
	var out string
	switch x := v.(type) {
	case mergerule.Policy:
		if setting != levels.Merge {
			return "", false
		}
		out, _ = answerOf(x)
		if out == "" {
			out = answerOwn
		}
	case int:
		out = strconv.Itoa(x)
	case float64:
		out = strconv.FormatFloat(x, 'f', -1, 64)
	case levels.AgentRange:
		out = strconv.Itoa(x.Fewest) + "-" + strconv.Itoa(x.Most)
	case string:
		if !slices.Contains(linkChoices, setting) {
			return "", false
		}
		out = x
	default:
		return "", false
	}
	if _, ok := wasFromLink(setting, out); !ok {
		return "", false
	}
	return out, true
}

// answerOwn is ?was= for merge rules that match no answer ("Your own
// rules").
const answerOwn = "own"

// wasFromLink is ?was= in words for setting, or ok false when it isn't a
// value the setting can have: the text shown is always Mergepace's own
// words for a known value, never the link's text. Free text and lists are
// never read from a link.
func wasFromLink(setting levels.Setting, raw string) (string, bool) {
	d, ok := levels.Lookup(setting)
	if !ok || raw == "" || len(raw) > linkMaxWas {
		return "", false
	}
	var v any
	switch d.Type() {
	case reflect.TypeOf(mergerule.Policy{}):
		if setting != levels.Merge || (raw != answerOwn && !slices.Contains(answerNames, raw)) {
			return "", false
		}
		return answerTitleOr(raw), true
	case reflect.TypeOf(0):
		n, err := strconv.Atoi(raw)
		if err != nil {
			return "", false
		}
		v = n
	case reflect.TypeOf(float64(0)):
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return "", false
		}
		v = f
	case reflect.TypeOf(levels.AgentRange{}):
		a, b, cut := strings.Cut(raw, "-")
		fewest, errA := strconv.Atoi(a)
		most, errB := strconv.Atoi(b)
		if !cut || errA != nil || errB != nil {
			return "", false
		}
		v = levels.AgentRange{Fewest: fewest, Most: most}
	case reflect.TypeOf(""):
		if !slices.Contains(linkChoices, setting) {
			return "", false
		}
		v = raw
	default:
		return "", false
	}
	if !levels.ValidValue(setting, v) {
		return "", false
	}
	return undoValueText(d, v), true
}

// savedNowText is setting's value in force now in words, read from the
// repository's saved settings (for a Saved line without settings history);
// ok is false when they can't be read.
func (s *Server) savedNowText(ctx context.Context, repo string, d levels.Def) (string, bool) {
	if s.Settings == nil {
		return "", false
	}
	base, err := s.rulesBase(ctx, repo)
	if err != nil {
		return "", false
	}
	st, _ := s.Settings.Get(repo)
	v, ok := levels.ValueNow(st, base, d.Setting)
	if d.Setting == levels.AgentDetection {
		// The repository's own entries, as the page's fields show them.
		words, _ := ownDetectionWords(agentsOwn(st, base))
		return words, true
	}
	if !ok {
		v = reflect.Zero(d.Type()).Interface() // an empty list isn't kept
	}
	return undoValueText(d, v), true
}

// undoMaxChanged bounds ?changed=: more settings than this are only counted
// (there are fewer settings than this).
const undoMaxChanged = 32

// changedOf reads ?changed=, keeping only known settings, once each.
func changedOf(v string) []levels.Setting {
	var out []levels.Setting
	for _, name := range strings.Split(v, ",") {
		st := levels.Setting(name)
		if _, ok := levels.Lookup(st); ok && !slices.Contains(out, st) && len(out) < undoMaxChanged {
			out = append(out, st)
		}
	}
	return out
}

// undoCall reads the repository's level for an undo, or nil when there is
// no settings history to undo from. The page has checked that the person
// may open the repository (pathRepo).
func (s *Server) undoCall(ctx context.Context, r *http.Request, repo string) *levelCall {
	db := s.levelsStore()
	if db == nil || !s.levelsOn(ctx) {
		return nil
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return nil
	}
	return c
}

// undoLineFor is the Rules page's Saved line (after a save: ?saved= and
// ?changed=), or the question or problem of an undo (?undo=&v=); nil when
// there is nothing to say.
func (s *Server) undoLineFor(ctx context.Context, r *http.Request, repo string, canEdit bool) *undoLine {
	q := r.URL.Query()
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	if set := q.Get("undo"); set != "" {
		if !canEdit {
			return nil
		}
		return s.undoAsk(ctx, r, repo, levels.Setting(set), q.Get("v"), q.Get("problem"))
	}
	saved := q.Get("saved")
	if (saved != savedAnswer && saved != savedAll && saved != savedUndo && saved != savedAgents && saved != savedNoTests && saved != savedRules) || q.Get("unchanged") == "1" {
		return nil
	}
	changed := changedOf(q.Get("changed"))
	line := &undoLine{Repo: repo}
	c := s.undoCall(ctx, r, repo)
	one := len(changed) == 1 && c != nil
	switch {
	case saved == savedAnswer:
		from, to := q.Get("from"), q.Get("to")
		if !slices.Contains(answerNames, to) || (from != "" && !slices.Contains(answerNames, from)) {
			return nil
		}
		line.Text = "Saved: " + answerTitleOr(from) + " → " + answerTitles[to]
		if len(changed) > 1 {
			one = false
		}
	case saved == savedNoTests && one:
		// "Needs no tests" (#3913): the list before and after, not the
		// rules' answer, which it doesn't change.
		text, ok := s.savedNoTestsText(ctx, c)
		if !ok {
			return nil
		}
		line.Text = text
	case saved == savedNoTests:
		text, ok := s.savedNoTestsNow(ctx, repo)
		if !ok {
			return nil
		}
		line.Text = text
	case len(changed) > 1:
		line.Text = fmt.Sprintf("Saved: %d changes", len(changed))
	case one:
		text, ok := s.savedText(ctx, c, changed[0])
		if !ok {
			return nil
		}
		line.Text = text
	case len(changed) == 1:
		// No settings history, and no Undo. The value now is read from the
		// saved settings; the earlier one travels in the link only as a
		// value the setting can have (wasFromLink), never as its text.
		d, _ := levels.Lookup(changed[0])
		now, ok := s.savedNowText(ctx, repo, d)
		if !ok {
			return nil
		}
		value := now
		if was, ok := wasFromLink(d.Setting, q.Get("was")); ok {
			if was == now && changed[0] == levels.Merge {
				// A Merge safety choice kept in the merge rules (agent
				// checks, another person's approval): the answer stays,
				// and without history the line can't name the choice, so
				// the page's own "Saved." stands.
				return nil
			}
			value = was + " → " + now
		}
		if changed[0] == levels.Merge {
			line.Text = "Saved: " + value
		} else {
			line.Text = "Saved: " + d.Name + ": " + value
		}
	default:
		return nil // nothing to say it from: the page's own "Saved." stands
	}
	if one && canEdit {
		d, _ := levels.Lookup(changed[0])
		version := c.own.Version(d.Setting)
		switch _, p := s.planRestore(ctx, c, d, version); {
		case p == nil:
			line.Setting, line.Version = string(d.Setting), version
		case p.detail == levelMergeOwnText:
			line.Why = undoWhyOwn
		}
	}
	return line
}

// answerTitleOr is the title of answer name, or "Your own rules" for none.
func answerTitleOr(name string) string {
	if t, ok := answerTitles[name]; ok {
		return t
	}
	return "Your own rules"
}

// savedText is "Saved: X → Y" for the one setting just changed at the
// call's level: X is the value saved before (from its history), Y the value
// now. The merge rules say the answers' titles; a field says its label.
func (s *Server) savedText(ctx context.Context, c *levelCall, setting levels.Setting) (string, bool) {
	d, ok := levels.Lookup(setting)
	ldb, have := locksStoreOf(c.db)
	if !ok || !have {
		return "", false
	}
	list, err := ldb.History(ctx, c.ref, setting)
	if err != nil {
		return "", false
	}
	version := c.own.Version(setting)
	i := slices.IndexFunc(list, func(h store.HistoryEntry) bool { return h.Version == version })
	if i < 0 {
		return "", false
	}
	if setting == levels.AgentDetection {
		// The repository's own entries, as the page's fields show them:
		// the server's are added to them either way.
		x, okWas := ownDetectionWords(list[i].ValueBefore)
		y, okNow := ownDetectionWords(c.own.Level.Settings[setting].Value)
		if okWas && okNow {
			return "Saved: " + d.Name + ": " + x + " → " + y, true
		}
	}
	// The values as the page shows them: the one in force with and without
	// the repository's own value, so "follows the level above" reads as
	// the answer or number it comes to.
	was, errWas := s.valueWith(c, d, list[i].ValueBefore)
	now, errNow := s.valueWith(c, d, c.own.Level.Settings[setting].Value)
	if errWas != nil || errNow != nil {
		return "", false
	}
	x, y := undoValueText(d, was), undoValueText(d, now)
	if setting == levels.Merge {
		if t := mergeSwitchText(was, now); x == y && t != "" {
			return t, true
		}
		if t, only := riskyChangeText(was, now); only {
			// Only what risky files get changed: say that, not the
			// answers' titles (#5635).
			return "Saved: " + t, true
		}
		return "Saved: " + x + " → " + y, true
	}
	return "Saved: " + d.Name + ": " + x + " → " + y, true
}

// mergeSwitches are the Merge safety choices kept inside the merge rules
// (levels.Merge), not as settings of their own: a save that changes one
// leaves the rules' answer as it was, so the Saved line names the choice,
// as the page does.
var mergeSwitches = []struct {
	name string
	on   func(mergerule.Policy) bool
}{
	{"Agent checks must pass", func(p mergerule.Policy) bool { return p.AgentChecks }},
	{"Only another person's approval counts", func(p mergerule.Policy) bool { return p.Review.OtherPerson }},
}

// mergeSwitchText is "Saved: <choice>: off → on" when the merge rules was
// and now differ in one of mergeSwitches and in nothing else; "" otherwise.
func mergeSwitchText(was, now any) string {
	a, okA := was.(mergerule.Policy)
	b, okB := now.(mergerule.Policy)
	if !okA || !okB {
		return ""
	}
	var moved []string
	for _, sw := range mergeSwitches {
		if x, y := sw.on(a), sw.on(b); x != y {
			moved = append(moved, sw.name+": "+undoValueText(levels.Def{}, x)+" → "+undoValueText(levels.Def{}, y))
		}
	}
	a.AgentChecks, a.Review = b.AgentChecks, b.Review
	if len(moved) != 1 || !sameRules(a, b) {
		return ""
	}
	return "Saved: " + moved[0]
}

// clipUndoText is x for the Saved line: "none" when empty, and cut short
// when long.
func clipUndoText(x string) string {
	const maxText = 60
	if x == "" {
		return "none"
	}
	if r := []rune(x); len(r) > maxText {
		x = string(r[:maxText]) + "…"
	}
	return x
}

// undoValueText is a setting's value in words. A value not set follows the
// level above.
func undoValueText(d levels.Def, v any) string {
	switch x := v.(type) {
	case nil:
		return "the level above's"
	case mergerule.Policy:
		if n, _ := answerOf(x); n != "" {
			return answerTitles[n]
		}
		return "Your own rules"
	case bool:
		if x {
			return "on"
		}
		return "off"
	case string:
		x = strings.TrimSpace(x)
		// A choice shows as its option's own title where the page has one
		// (#3271), not as the saved word with its underscores removed.
		switch d.Setting {
		case levels.Mode:
			if x != "" {
				return settings.ModeName(x)
			}
		case levels.StopAfterBreak:
			if x != "" {
				return mergerule.StopTitle(x)
			}
		case levels.BranchName:
			if x == "" {
				return "the server's pattern"
			}
			return x // its underscores are its own, not words
		}
		return clipUndoText(strings.ReplaceAll(x, "_", " "))
	case map[string]string:
		if len(x) == 0 {
			return "none"
		}
		return undoValueText(d, strings.ReplaceAll(branchTypesText(x), "\n", "; "))
	case []string:
		if len(x) == 0 {
			return "none"
		}
		switch d.Setting {
		case levels.RiskyFiles, levels.OneAtATime:
			// Paths keep their underscores (docs/one_at_a_time.md).
			return clipUndoText(strings.Join(x, ", "))
		}
		return undoValueText(d, strings.Join(x, ", "))
	case levels.AgentRange:
		return fmt.Sprintf("%d to %d", x.Fewest, x.Most)
	case levels.Detection:
		return detectionText(x, detectionMaxText)
	case int, int64, float64:
		return fmt.Sprint(x)
	}
	return "changed"
}

// undoAsk is the question or the problem of an undo that wasn't saved at
// once. It saves nothing: "Use it" posts to the undo.
func (s *Server) undoAsk(ctx context.Context, r *http.Request, repo string, setting levels.Setting, v, problem string) *undoLine {
	line := &undoLine{Repo: repo}
	d, ok := levels.Lookup(setting)
	version, err := strconv.ParseInt(v, 10, 64)
	c := s.undoCall(ctx, r, repo)
	if !ok || err != nil || c == nil {
		return nil
	}
	line.Setting, line.Version = string(setting), version
	if problem == "save" {
		line.Problem = "Nothing was restored: Mergepace couldn't save it just now. Try again in a minute."
		return line
	}
	change, p := s.planRestore(ctx, c, d, version)
	if p != nil {
		line.Problem = "Nothing was restored: " + p.detail
		if p.detail == (&store.ConflictError{}).Error() {
			line.Problem = undoStale
		}
		if p.detail == levelMergeOwnText {
			line.Problem = "Nothing was restored. " + undoWhyOwn
		}
		return line
	}
	_, lines, p := s.undoLooser(ctx, c, d, change)
	switch {
	case p != nil:
		line.Problem = "Nothing was restored: " + p.detail
	case len(lines) > 0:
		line.Ask, line.Lines, line.Confirm = true, lines, undoKey(lines)
	default:
		return nil
	}
	return line
}

// undoLooser is the "Looser:" lines of putting change back: the lines of
// the checked change it saves (checkedChange.allLooser), the same words a
// normal save of that value shows and the saved history row keeps, so the
// question, the row and a save never say it two ways. Nothing gets looser
// without a line (fail closed): when the values can't be read or compared,
// or the undo is looser and allLooser says nothing of it, undoFailClosed's
// lines are added to the change and to its summary. ck is the checked
// change the lines were worked out from: the one to save, so what is saved
// is what the lines describe.
func (s *Server) undoLooser(ctx context.Context, c *levelCall, d levels.Def, change store.Change) (ck *checkedChange, lines []string, p *levelProblem) {
	ck, p = s.checkLevelChange(ctx, c, d, change)
	if p != nil {
		return ck, nil, p
	}
	cur, errCur := s.valueWith(c, d, c.own.Level.Settings[d.Setting].Value)
	to, errTo := s.valueWith(c, d, change.Value)
	for _, l := range undoFailClosed(d, ck.allLooser(), cur, to, errCur != nil || errTo != nil) {
		ck.inForce = append(ck.inForce, l)
		ck.change.Summary = strings.Join([]string{ck.change.Summary, l}, " ")
	}
	return ck, ck.allLooser(), nil
}

// undoCantCompareText is the "Looser:" line of an undo of merge rules that
// can't be compared with the ones in force: they may be looser.
const undoCantCompareText = "Looser: these rules can't be compared with the ones in force, so they may be looser."

// undoFailClosed is the "Looser:" lines an undo from cur (the value in
// force now) to to adds to have, the checked change's own lines, so that
// nothing gets looser without a line: a value that can't be read (unread)
// or merge rules that can't be compared count as looser, unless have says
// so already; and an undo that is looser (levels.LooserThan, or the merge
// rules' own comparison) while have says nothing gets its own line. Each
// line is one have doesn't hold, so none shows twice.
func undoFailClosed(d levels.Def, have []string, cur, to any, unread bool) []string {
	var add []string
	say := func(l string) {
		if !slices.Contains(have, l) && !slices.Contains(add, l) {
			add = append(add, l)
		}
	}
	if unread {
		say(inForceLooserText)
		return add
	}
	if d.Setting == levels.Merge {
		now, nowOK := cur.(mergerule.Policy)
		back, backOK := to.(mergerule.Policy)
		if !nowOK || !backOK || back.Validate() != nil {
			say(undoCantCompareText)
			return add
		}
		if len(have) > 0 {
			return add
		}
		for _, ch := range mergerule.ChangesLines(now, back) {
			if ch.Kind == mergerule.ChangeLooser {
				say(ch.Text)
			}
		}
		return add
	}
	if len(have) == 0 && levels.LooserThan(d.Setting, cur, to) {
		say("Looser: " + d.Name + " goes back to " + undoValueText(d, to) + " (now " + undoValueText(d, cur) + ").")
	}
	return add
}

// undoKey is what "Use it" on an undo's question sends back to confirm
// exactly lines: a hash of them, so the form stays small (undoRules reads at
// most 4 KiB) however many lines the merge rules give.
func undoKey(lines []string) string {
	sum := sha256.Sum256([]byte(looserKey(lines)))
	return hex.EncodeToString(sum[:])
}

// valueWith is the value of d in force for the call's repository when its
// own level holds value (nil: follows the level above).
func (s *Server) valueWith(c *levelCall, d levels.Def, value any) (any, error) {
	trial := c.chain.Chain()
	own := levels.Level{Ref: c.ref, Settings: map[levels.Setting]levels.Entry{}}
	if trial.Repo != nil {
		for k, v := range trial.Repo.Settings {
			own.Settings[k] = v
		}
	}
	e := own.Settings[d.Setting]
	e.Value = value
	own.Settings[d.Setting] = e
	trial.Repo = &own
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(trial, server)
	if err != nil {
		return nil, err
	}
	return eff.Get(d.Setting).Value, nil
}

// undoRules is POST /r/<owner>/<name>/rules/undo: "Undo" in the Saved line,
// and "Use it" after a "Looser:" question (confirm=1). The admin check is
// made again here, whatever the page showed. It puts back the value saved
// before the version sent, through planRestore (the code PUT …/restore
// uses); when that makes anything looser it asks first.
func (s *Server) undoRules(w http.ResponseWriter, r *http.Request) {
	w = s.hxRulesBody(w, r)
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if ok, problem := s.mayEdit(r.Context(), r, repo); !ok {
		if problem != "" {
			http.Error(w, problem, http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Only the repository's admins can change its settings.", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	setting := levels.Setting(r.PostFormValue("setting"))
	d, known := levels.Lookup(setting)
	version, err := strconv.ParseInt(r.PostFormValue("v"), 10, 64)
	c := s.undoCall(ctx, r, repo)
	rules := repoPath(repo) + "/rules"
	if !known || err != nil || c == nil {
		http.Redirect(w, r, rules, http.StatusSeeOther)
		return
	}
	ask := rules + "?undo=" + url.QueryEscape(string(setting)) + "&v=" + strconv.FormatInt(version, 10)
	change, p := s.planRestore(ctx, c, d, version)
	if p != nil {
		http.Redirect(w, r, ask+"#saved-line", http.StatusSeeOther)
		return
	}
	// The "Looser:" lines are worked out again now. "Use it" sends back
	// the lines it was shown (undoKey); when they differ now (a level
	// above changed since the question), or none were sent, the question
	// comes back with the lines as they are now, and nothing is saved
	// (#3268).
	ck, lines, p := s.undoLooser(ctx, c, d, change)
	if p != nil || (len(lines) > 0 && r.PostFormValue("confirm") != undoKey(lines)) {
		http.Redirect(w, r, ask+"#saved-line", http.StatusSeeOther)
		return
	}
	// Undo after "Try changes" takes back the ranges saved with it (#960).
	extra := undoCompanion(ctx, s, c, setting, version)
	var retry bool
	if extra != nil {
		d := d
		p, retry = commitLevelChanges(ctx, s, r, c, d, ck, extra)
	} else {
		p, retry = s.saveLevelChange(ctx, r, c, d, ck)
	}
	if p != nil && retry {
		http.Redirect(w, r, ask+"&problem=save#saved-line", http.StatusSeeOther)
		return
	}
	if p != nil {
		http.Redirect(w, r, ask+"#saved-line", http.StatusSeeOther)
		return
	}
	// What happened says it too (#3128): an undo or a Restore on Recent
	// changes is a saved change like any other, looser when it asked.
	s.levelChangeSaved(r, c, d, ck)
	by := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
	}
	s.Log.Info("settings undone", "repo", repo, "by", by, "setting", string(setting))
	if setting == levels.Merge || setting == levels.AgentDetection {
		// Which rules a pull request gets changed: decide again.
		s.forgetMerge(repo)
		s.forgetRulesFacts(repo)
		s.queueRepoChecks(repo)
	}
	s.afterSettings(repo)
	http.Redirect(w, r, rules+"?saved="+savedUndo+"&changed="+url.QueryEscape(string(setting))+"#saved-line", http.StatusSeeOther)
}

// Picking Careful, Balanced or Fast, on Rules itself (rulesparts.go) or on the
// first run (firstrun.go). The pick goes through saveAnswer, as every answer
// does, and is answered where it was made: a stricter level saves at once, one
// that lets more through is asked about under the choice, and so is said there
// why nothing was saved ("level-ask" in parts.html). Change who may merge
// (changemerge.go) answers its own picks, with every choice and each open pull
// request.

// rulesLevelPage is the form field a pick on Rules sends (page=rules).
const rulesLevelPage = "rules"

// pickedLevel reports whether r picks a level where the three are asked about.
func pickedLevel(r *http.Request) bool {
	page := r.PostFormValue("page")
	return page == rulesLevelPage || page == firstRunPage
}

// showPick marks level name in levels, picked but not saved, as the person
// left it.
func showPick(levels *uiChoices, name string) {
	for i := range levels.Items {
		level, _, _ := strings.Cut(strings.TrimPrefix(levels.Items[i].Value, "answer:"), ":")
		levels.Items[i].On = level == name
	}
}

// riskyReader is who reads risky files under level name, as the three levels
// don't say: a reviewer agent (agent) when one reads them now, as a new level
// changes nothing it doesn't say, and when nobody but whoever opens a pull
// request can approve one here (alone), as a person never could; else a
// person. The level in force keeps the reader it has.
func riskyReader(s *Server, ctx context.Context, repo, name string, base config.Config) (agent, alone bool) {
	st, _, err := s.editChecked(ctx, repo)
	if err != nil {
		st = s.Settings.For(repo)
	}
	cur := st.Apply(base).Merge
	on, agent := answerOf(cur)
	if agent || on == name {
		return agent, false
	}
	n, known := s.approversForRules(ctx, repo, cur.Reviewers)
	alone = known && n == 0
	return alone, alone
}

// renderPick answers a pick that saved nothing on the page it was made on:
// with pick's question when it asks first, else with what f.Answers says. On
// Rules a question is drawn alone, under the choice, which stays as picked;
// else the choice goes back to the level in force.
func renderPick(s *Server, w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, pick *answerConfirm) {
	v := s.changeMergeViewFor(r, repo, f)
	if pick != nil {
		v = s.changeMergeAsk(r, repo, f, pick)
	}
	if !pickedLevel(r) {
		s.renderChangeMerge(w, r, repo, v)
		return
	}
	v.Held = s.heldShown(r.Context(), repo)
	f.Level = v
	if f.Answers.Problem == "" {
		f.Answers.Problem = strings.Join(f.Answers.Refused, " ")
	}
	switch {
	case v.Page == firstRunPage:
		firstRunAnswer(s, w, r, repo, f)
	case pick == nil || r.Header.Get("HX-Target") != rulesBodyID:
		s.renderRules(w, r, repo, f, nil)
	default:
		w.Header().Set("HX-Retarget", "#level-ask")
		w.Header().Set("HX-Reswap", "innerHTML")
		s.renderHX(w, r, "rules", "level-ask", f)
	}
}

// levelAnswered reports whether r is Rules answering a pick of its choice: all
// it says stands around the choice, so the folds stay closed.
func levelAnswered(r *http.Request) bool {
	if r.Method == http.MethodPost {
		return pickedLevel(r)
	}
	return r.URL.Query().Get("saved") == savedAnswer
}

// SaidUI is why the pick just made changed nothing; nil when it has nothing
// to say.
func (v *answersView) SaidUI() *uiNotice {
	switch {
	case v.Problem != "":
		return uiToneNotice(toneBad, v.Problem, nil)
	case v.Stale:
		return uiToneNotice(toneWarn, "Nothing was saved: these rules changed since you opened the page. Here they are as they are now; pick again if you still want to change them.", nil)
	case v.Unchanged:
		return &uiNotice{Text: "Nothing changed. This was already the choice."}
	}
	return nil
}

// Question is the heading of a level that asks first.
func (v *changeMergeView) Question() string {
	now := v.Current
	if now == ownRulesNow {
		now = "your own rules"
	}
	return v.Pick.Title + " instead of " + now + "?"
}

// About is what the level picked does, in the answers' own sentences.
func (v *changeMergeView) About() string {
	about := answerText(v.Pick.Name, v.Answers.Merges, v.Pick.Risky == riskyReviewerChoice, v.Answers.NoApprovers)
	return strings.TrimSuffix(about, " Fastest.") // said of a card among others
}

// AloneText is why a reviewer agent reads risky files where nobody else can
// approve; the link to add a reviewer account follows it.
func (*changeMergeView) AloneText() string {
	return noApproversSentence + " A reviewer agent reads risky files instead."
}

// OpenNow is what the open pull requests would do under the pick, "" when
// that isn't known for any.
func (v *changeMergeView) OpenNow() string {
	if l := v.PRs; l == nil || l.Merge+l.Wait == 0 {
		return ""
	}
	return "Your open pull requests: " + v.PRs.counts() + "."
}
