package web

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Let it merge (#3741; docs/design/projects, "Principles: rules that are
// checked", Send back): a failing Block-merge or Send-back principle keeps
// a head from merging until a newer commit passes it. An admin of the level
// that set the principle (or of the level whose stricter override made it
// block, when only that override blocks: mayWaive) may let that one head
// merge anyway, from its Needs-you item on
// Today: "Tests with code failed 3 times on #812. Look at it · Let it
// merge". The button asks first with "Looser:"; the waiver covers that
// principle on that head only (a newer head is checked again), is kept in
// the database (store.PrincipleWaiver) so every server copy and a restart
// see it, and shows in Recent changes and the Report (a SettingChanged
// event). The principle itself doesn't change, and nothing else gets
// looser: the merge rules, CI and reviews decide the head as usual.

// letMergePath is, under a repository's path, where Let it merge posts.
const letMergePath = "/principles/let-merge"

// letMergeFormMax bounds the form Let it merge posts.
const letMergeFormMax = 4 << 10

// letMergeName is a waiver's name in Recent changes and the Report; it
// leads to Rules › Principles, since a waiver isn't a saved setting
// (unsavedMoves).
const letMergeName = "Let it merge"

// maxWaiveRows is the most Let it merge rows Needs you lists.
const maxWaiveRows = 20

// waivedOutcome is a failing (or still unanswered) Block-merge or Send-back
// principle's result on a head an admin let merge: it no longer keeps that
// head from merging, and no builder is sent back for it.
const waivedOutcome principles.Outcome = "waived"

// What Let it merge says.
const (
	letMergeNoDatabase = "This server keeps no database, so Let it merge can't be saved here. Whoever runs it sets DATABASE_URL."
	letMergeConfirm    = "Let it merge loosens the rules for this commit, so it asks first: press Let it merge on the item, then confirm."
	letMergeGone       = "That principle doesn't keep this pull request from merging any more, so there is nothing to let merge. The list below is as it is now."
	letMergeNewer      = "This pull request has a newer commit now, and Mergepace checks it again. The list below is as it is now."
	letMergeUnread     = "The principles couldn't be read just now, so nothing changed. Try again in a minute."
	letMergeSaveFailed = "Couldn't save that just now, so nothing changed. Try again in a minute."
	letMergeBadForm    = "That form is out of date. Reload the page and try again."
)

// PrincipleWaiverStore keeps the waivers (store.DB).
type PrincipleWaiverStore interface {
	SavePrincipleWaiver(ctx context.Context, w store.PrincipleWaiver) (saved bool, err error)
	PrincipleWaivers(ctx context.Context, repo string, pr int, head string) ([]store.PrincipleWaiver, error)
}

// blocks is whether principle r keeps a head from merging when it fails
// (Block merge or Send back).
func blocks(r agentrules.Rule) bool {
	return agentrules.Strictness(r.WhenFails) >= agentrules.Strictness(agentrules.BlockMerge)
}

// applyWaivers marks the lines of rep that a waiver on head, pull request
// pr's head commit in repo, lets merge: a failing (or still unanswered)
// Block-merge or Send-back principle becomes waivedOutcome, with who gave
// it. Nothing is read when no line blocks. Waivers that can't be read
// count as none (fail closed: the head stays blocked).
func (s *Server) applyWaivers(ctx context.Context, repo string, pr int, head string, rep *principleReport) {
	db := s.PrincipleWaivers
	if db == nil || pr <= 0 || head == "" {
		return
	}
	blocked := false
	for _, l := range rep.Lines {
		blocked = blocked || (l.Result.Outcome == principles.Fail || l.Result.Outcome == waitingForReview) && blocks(l.Rule)
	}
	if !blocked {
		return
	}
	ws, err := db.PrincipleWaivers(ctx, repo, pr, head)
	if err != nil {
		s.Log.Debug("principles: couldn't read the waivers; the head stays blocked", "repo", repo, "pr", pr, "err", err)
		return
	}
	if len(ws) == 0 {
		return
	}
	by := map[string]string{}
	for _, w := range ws {
		if strings.EqualFold(w.Head, head) && w.PR == pr {
			by[w.Principle] = pagePauseBy(w.ByLogin)
		}
	}
	lines := slices.Clone(rep.Lines)
	for i, l := range lines {
		who, ok := by[l.Rule.ID]
		if !ok || l.Rule.ID == "" || !blocks(l.Rule) || (l.Result.Outcome != principles.Fail && l.Result.Outcome != waitingForReview) {
			continue
		}
		lines[i].Result.Outcome, lines[i].WaivedBy = waivedOutcome, who
	}
	rep.Lines = lines
}

// waiveRow is one Let it merge row of Needs you: a principle that fails on
// an open pull request's head and keeps it from merging.
type waiveRow struct {
	PR   int
	Link string
	// Head is the commit it covers; Short its first characters.
	Head, Short string
	// Principle is its id ("repo:p2"), Title its title.
	Principle, Title string
	// Text is the row's sentence: "Tests with code failed 3 times on
	// #812." for a Send-back principle whose builders were sent back the
	// most times, "No secrets added fails on #812: …" for a Block-merge
	// one.
	Text string
	// SendBack: the row stands for the pull request's "Stuck now" item
	// (stuck.SendBackRounds), which Needs you then leaves out.
	SendBack bool
	rule     agentrules.Rule
}

// Looser is what the button asks first.
func (w waiveRow) Looser() string {
	if strings.HasPrefix(w.Principle, mustReadIDPrefix) {
		return fmt.Sprintf("Looser: #%d can merge at commit %s although its agent didn't receive “%s”, which it must read. A newer commit is checked again. The mark itself doesn't change.", w.PR, w.Short, w.Title)
	}
	return fmt.Sprintf("Looser: #%d can merge at commit %s although “%s” fails on it. A newer commit is checked again. The principle itself doesn't change.", w.PR, w.Short, w.Title)
}

// waivableRows is the Let it merge rows for repo, the same for every
// viewer (liveForViewer keeps those the viewer may give): for each open pull
// request's head, from the principle results and reviewer answers the
// merge check saved for it (savedReport: no code host read), every failing
// Block-merge principle, a review's Fail included (#5528), and every
// failing Send-back principle whose builders were already sent back the
// most times (stuckLines' stuck.SendBackRounds items). nil without a
// database, or while the pull requests can't be read.
func (s *Server) waivableRows(ctx context.Context, repo string, lines []stuckLine) []waiveRow {
	if s.PrincipleWaivers == nil || s.principleStore() == nil || s.Router == nil {
		return nil
	}
	rounds := map[int]string{}
	for _, l := range lines {
		if l.Kind != stuck.SendBackRounds {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(l.Ref, "PR #")); err == nil && n > 0 {
			rounds[n] = l.Why
		}
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return nil
	}
	if len(open) > overviewMax {
		open = open[:overviewMax]
	}
	var out []waiveRow
	for _, p := range open {
		head, ok := s.headNow(ctx, repo, p.Number)
		if !ok {
			continue
		}
		rep, ok := s.savedReport(ctx, repo, p.Number, head)
		if !ok {
			continue
		}
		for _, l := range rep.Lines {
			if l.Result.Outcome != principles.Fail || !blocks(l.Rule) || l.Rule.ID == "" {
				continue
			}
			row := waiveRow{PR: p.Number, Link: pullURL(linksOf(s), repo, p.Number), Head: strings.ToLower(head), Short: short(head),
				Principle: l.Rule.ID, Title: l.Rule.Title, rule: l.Rule}
			switch why, sent := rounds[p.Number]; {
			case agentrules.Strictness(l.Rule.WhenFails) >= agentrules.Strictness(agentrules.SendBack):
				if !sent {
					continue // a builder is sent back for it: nothing for a person yet
				}
				row.SendBack, row.Text = true, why
			case l.MustRead != nil:
				row.Text = fmt.Sprintf("“%s” wasn't read for #%d.", l.Rule.Title, p.Number)
			default:
				row.Text = fmt.Sprintf("%s fails on #%d", l.Rule.Title, p.Number)
				if l.Result.Reason != "" {
					row.Text += ": " + strings.TrimSuffix(l.Result.Reason, ".")
				}
				row.Text += "."
			}
			out = append(out, row)
			if len(out) == maxWaiveRows {
				return out
			}
		}
	}
	return out
}

// waiveForViewer keeps the rows of d.Waivable the viewer of r may let merge
// (mayWaive, with an answer kept for pages) as d.Waive, and takes the "Stuck
// now" items those rows stand for (a Send-back principle's rounds reached)
// out of what everyone sees: only the admins who may let it merge see it,
// with the button. Waiting follows.
func (s *Server) waiveForViewer(ctx context.Context, r *http.Request, d *liveData) {
	if len(d.Waivable) == 0 {
		return
	}
	covered := map[string]bool{}
	asked := map[string]bool{}
	var mine []waiveRow
	for _, w := range d.Waivable {
		if w.SendBack {
			covered["PR #"+strconv.Itoa(w.PR)] = true
		}
		key := waiveLevelsKey(w.rule)
		may, seen := asked[key]
		if !seen {
			may = s.mayWaive(ctx, r, d.Repo, w.rule, false).OK
			asked[key] = may
		}
		if may {
			mine = append(mine, w)
		}
	}
	if len(covered) > 0 {
		before := d.stuckNeedsYou()
		d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool {
			return l.Kind == stuck.SendBackRounds && covered[l.Ref]
		})
		d.Waiting -= before - d.stuckNeedsYou()
	}
	d.Waive = mine
	d.Waiting += len(mine)
}

// waiveLevelsKey names the levels whose admins may let r merge, so
// waiveForViewer asks once per set of levels. With a stricter override,
// whether its level counts depends on the principle (ownWhenFails), so
// the key names the principle too.
func waiveLevelsKey(r agentrules.Rule) string {
	k := r.From.Level + "\x00" + r.From.ID + "\x00" + r.From.Name
	if r.StricterFrom != nil {
		k += "\x00" + r.StricterFrom.Level + "\x00" + r.StricterFrom.ID + "\x00" + r.StricterFrom.Name + "\x00" + r.ID
	}
	return k
}

// waiveOwnBlocks is added to the refusal when the principle already blocks
// at the level that set it: a stricter override below doesn't let that
// level's admins let it merge (#5529).
const waiveOwnBlocks = "It already blocks merging where it was set, so a stricter setting here can't let it merge."

// mayWaive is whether the person on r may let principle r merge on a head
// of repo (docs/design/projects, Send back): an admin of the level that set
// it, or of the level whose stricter override made it block
// (r.StricterFrom), but that one only for what the override added (#5529):
// only when the principle's own "when it fails", at the level that set it
// (ownWhenFails), wouldn't block by itself. Otherwise the override would
// loosen a rule from above, which locks allow only stricter. fresh is for
// the change itself: asked of the code host again, and only from a
// person's web sign-in (mayEditLevel); pages may use an answer up to
// permTTL old. It fails closed: an agent, a level it doesn't know, an own
// "when it fails" that can't be read, or a check that fails is no; Failed
// says the check couldn't be made just now. Without sign-in with GitHub,
// everyone past the web password may at the repository's level and at the
// server's, nobody at an organization's or a project's (as for their
// settings).
func (s *Server) mayWaive(ctx context.Context, r *http.Request, repo string, rule agentrules.Rule, fresh bool) levelEdit {
	if agentCall(r) {
		return levelEdit{Why: msgAgentsCantChangeSettings}
	}
	e := s.mayWaiveAt(ctx, r, repo, rule.From, fresh)
	if e.OK {
		return e
	}
	refused := levelEdit{Why: waiveAdminsOnly(rule.From)}
	switch {
	case e.Failed:
		refused = levelEdit{Why: e.Why, Failed: true}
	case e.Why == signInToChangeText || e.Why == levelsNeedSignInText:
		refused.Why += " " + e.Why
	}
	if rule.StricterFrom == nil {
		return refused
	}
	own, known := s.ownWhenFails(ctx, repo, rule.ID)
	if !known {
		return refused // fail closed: only the principle's own level
	}
	if agentrules.Strictness(own) >= agentrules.Strictness(agentrules.BlockMerge) {
		if !refused.Failed {
			refused.Why += " " + waiveOwnBlocks
		}
		return refused
	}
	switch o := s.mayWaiveAt(ctx, r, repo, *rule.StricterFrom, fresh); {
	case o.OK:
		return o
	case o.Failed:
		return levelEdit{Why: o.Why, Failed: true}
	}
	return refused
}

// ownWhenFails is principle id's "when it fails" in repo as the level that
// set it has it: every level stacked again (rulesLevelsOf) without the
// stricter overrides. false when the levels can't be read, id isn't among
// them, or it was made stricter before it got here (fail closed: the
// override's level then may not let it merge).
func (s *Server) ownWhenFails(ctx context.Context, repo, id string) (string, bool) {
	if s.Settings == nil || id == "" {
		return "", false
	}
	stack, _, ok := s.rulesLevelsOf(ctx, repo, agentrules.Server(s.serverAgentRules()))
	if !ok {
		return "", false
	}
	for i := range stack {
		stack[i].Overrides = nil
	}
	for _, x := range agentrules.Stack(stack...) {
		if x.ID == id {
			return x.WhenFails, x.StricterFrom == nil
		}
	}
	return "", false
}

// mayWaiveAt is mayWaive for one level, from.
func (s *Server) mayWaiveAt(ctx context.Context, r *http.Request, repo string, from agentrules.From, fresh bool) levelEdit {
	var t levelTarget
	switch from.Level {
	case agentrules.LevelServer:
		if fresh && s.Auth != nil {
			if u, _ := s.Auth.Check(r); u == nil {
				return levelEdit{Why: signInToChangeText}
			}
		}
		if s.serverAdmin(r) {
			return levelEdit{OK: true}
		}
		return levelEdit{Why: waiveAdminsOnly(from)}
	case agentrules.LevelRepository:
		t = levelTarget{Kind: levels.Repo, Repo: repo}
	case agentrules.LevelOrganization, agentrules.LevelProject:
		if s.Auth == nil {
			return levelEdit{Why: levelsNeedSignInText}
		}
		sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil {
			s.Log.Warn("let it merge: couldn't read the repository's owner; refused", "repo", repo, "err", err)
			return levelEdit{Why: accessCheckFailed, Failed: true}
		}
		t = levelTarget{Kind: levels.Org, Owner: sr.OwnerLogin, OwnerID: ownerIDOf(s, sr), Repo: repo, Host: sr.Host, OwnerKey: sr.OwnerID}
		if from.Level == agentrules.LevelProject {
			if from.ID == "" {
				return levelEdit{Why: levelUnknownText}
			}
			t.Kind, t.ProjectID = levels.Group, from.ID
		}
	default:
		return levelEdit{Why: levelUnknownText}
	}
	if fresh {
		return s.mayEditLevel(ctx, r, t)
	}
	return s.canEditLevel(ctx, r, t, false)
}

// waiveAdminsOnly says who may let a principle from from merge.
func waiveAdminsOnly(from agentrules.From) string {
	switch from.Level {
	case agentrules.LevelServer:
		return "This principle comes from the server's settings: only whoever runs the server can let it merge."
	case agentrules.LevelOrganization:
		return "This principle comes from the workspace: only its admins can let it merge. Ask one of them."
	case agentrules.LevelProject:
		return "This principle comes from project " + cmpName(from.Name, "the project") + ": only its workspace's admins can let it merge. Ask one of them."
	}
	return "Only an admin of this repository can let it merge. Ask one of them."
}

func cmpName(name, or string) string {
	if strings.TrimSpace(name) == "" {
		return or
	}
	return name
}

// headSHA is what a head in a form may be: a commit's hex name.
var headSHA = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// letMerge is POST /r/{owner}/{name}/principles/let-merge: Let it merge
// on one principle (the form's principle) for one head (head) of pull
// request pr, confirmed (looser=yes). Everything is checked again here,
// whatever the page showed: the principle is in force and blocks, head is
// the pull request's head now, and the person may let it merge (mayWaive,
// fresh). A refusal saves nothing.
func (s *Server) letMerge(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, letMergeFormMax)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if agentCall(r) {
		s.liveFail(w, r, repo, msgAgentsCantChangeSettings, http.StatusForbidden)
		return
	}
	db := s.PrincipleWaivers
	if db == nil {
		s.liveFail(w, r, repo, letMergeNoDatabase, http.StatusServiceUnavailable)
		return
	}
	pr, err := strconv.Atoi(r.PostFormValue("pr"))
	head, id := strings.ToLower(strings.TrimSpace(r.PostFormValue("head"))), strings.TrimSpace(r.PostFormValue("principle"))
	if err != nil || pr <= 0 || !headSHA.MatchString(head) || id == "" || len(id) > 200 {
		s.liveFail(w, r, repo, letMergeBadForm, http.StatusBadRequest)
		return
	}
	if r.PostFormValue("looser") != "yes" {
		s.liveFail(w, r, repo, letMergeConfirm, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	rp := s.allRulesFor(ctx, repo)
	if rp.held() {
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, letMergeUnread, http.StatusServiceUnavailable)
		return
	}
	var rule agentrules.Rule
	found := false
	for _, x := range shownPrinciples(rp.Rules) {
		if x.ID == id && blocks(x) {
			rule, found = x, true
			break
		}
	}
	if !found && strings.HasPrefix(id, mustReadIDPrefix) {
		// A must-read that blocks on this head, as its latest check
		// found it (keepMustRead): let merge as a principle is.
		rule, found = keptMustReadRule(s, repo, pr, head, id)
	}
	if !found {
		s.liveFail(w, r, repo, letMergeGone, http.StatusConflict)
		return
	}
	if s.Router == nil {
		s.liveFail(w, r, repo, letMergeUnread, http.StatusServiceUnavailable)
		return
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, letMergeUnread, http.StatusServiceUnavailable)
		return
	}
	current := false
	for _, p := range open {
		if p.Number == pr {
			now, ok := s.headNow(ctx, repo, pr)
			current = ok && strings.EqualFold(now, head)
			break
		}
	}
	if !current {
		s.liveFail(w, r, repo, letMergeNewer, http.StatusConflict)
		return
	}
	switch e := s.mayWaive(ctx, r, repo, rule, true); {
	case e.Failed:
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, e.Why, http.StatusServiceUnavailable)
		return
	case !e.OK:
		s.liveFail(w, r, repo, e.Why, http.StatusForbidden)
		return
	}
	login, uid := s.userID(r)
	saved, err := db.SavePrincipleWaiver(ctx, store.PrincipleWaiver{Repo: repo, PR: pr, Head: head, Principle: rule.ID, ByLogin: login, ByID: uid, At: s.now()})
	if err != nil {
		s.Log.Warn("let it merge: saving the waiver", "repo", repo, "pr", pr, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, letMergeSaveFailed, http.StatusServiceUnavailable)
		return
	}
	by := pagePauseBy(login)
	if saved {
		s.Log.Info("let it merge", "repo", repo, "pr", pr, "head", short(head), "principle", rule.ID, "by", by)
		if s.Events != nil {
			s.Events.Add(events.Event{At: s.now(), Repo: repo, PR: pr, Kind: events.SettingChanged, Agent: by,
				Detail: events.SettingChangedDetail(true, letMergeChange(rule.Title, pr, head))})
		}
	}
	// The pull request is checked again now: its check and can_merge
	// answer no longer hold it for this principle.
	s.queueCheck(repo, pr)
	if s.liveApply(w, r, repo, waivedCards(pr, rule.ID)) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// headNow is open pull request pr's head commit, from its merge decision
// (decideMerge, kept a short time and shared with Today's pull request
// cards, so no read of its own); false while it can't be decided.
func (s *Server) headNow(ctx context.Context, repo string, pr int) (string, bool) {
	ans, err := s.decideMerge(ctx, repo, pr)
	if err != nil || ans.Head == "" {
		return "", false
	}
	return ans.Head, true
}

// letMergeChange is a waiver's line in Recent changes and the Report: who,
// when (the event's), which principle and which head.
func letMergeChange(title string, pr int, head string) string {
	return fmt.Sprintf("%s: “%s” on #%d at commit %s", letMergeName, title, pr, short(head))
}

// waivedCards is the change Let it merge makes to the kept cards: the row
// goes, and the pull request's "Stuck now" item for its Send-back rounds
// goes with its last such row.
func waivedCards(pr int, id string) func(*liveData) {
	return func(d *liveData) {
		d.afterChange(func(d *liveData) {
			d.Waivable = slices.DeleteFunc(slices.Clone(d.Waivable), func(w waiveRow) bool { return w.PR == pr && w.Principle == id })
			for _, w := range d.Waivable {
				if w.PR == pr && w.SendBack {
					return
				}
			}
			ref := "PR #" + strconv.Itoa(pr)
			d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool { return l.Kind == stuck.SendBackRounds && l.Ref == ref })
		})
	}
}
