package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// "Change who may merge" (ui design, "Layout (amendment, 2026-11-20)" ›
// "After launch" › Rules, and "Saving (one model)"; mockup
// after-launch/ChangeMerge.dc.html, #3353): a page of its own at the
// repository's /rules/merge, in place of the choice cards Rules had. The
// choices are one named radio group. Picking one goes through saveAnswer
// (POST …/settings/merge, action answer:<name>), the one path every pick
// takes: a pick that makes nothing looser saves at once and the page says
// "Saved: X → Y · Undo"; one that lets more through saves nothing yet and
// the page lists every "Looser:" line (answerLines: the answers' sentences
// and the line-by-line comparison Customize makes, never only the
// strictest), with what the open pull requests would do under the pick,
// "Use it" and "Keep <current>". Without admin access the choices are
// shown and can't be picked.

// ownRulesNow is what "Keep …" calls rules that none of the choices are.
const ownRulesNow = "my rules"

// changeMergePage is the form field a pick from this page sends
// (page=change): saveAnswer then answers with this page, not Rules.
const changeMergePage = "change"

// changePRsMax is how many open pull requests, newest first, the preview
// decides; changePRsShown how many rows whose outcome changes it lists.
const (
	changePRsMax   = rulesPRsAll
	changePRsShown = rulesPRsShown
)

// changeMergeView is the page.
type changeMergeView struct {
	Repo string
	// Answers is the choices, with the pick's warning, staleness or
	// problem (answersView, as the Rules cards had them).
	Answers *answersView
	// Current is the title of the choice in force, for "Keep <current>":
	// "my rules" when none of the choices is.
	Current string
	// Pick is a pick that asks first: its "Looser:" lines and, in PRs,
	// what the open pull requests would do under it.
	Pick *answerConfirm
	PRs  *changePRList
	// Saved is the line after a save ("Saved: X → Y" and Undo).
	Saved *undoLine
	// EditNote says why the choices can't be picked now: for someone
	// without admin access, who can change them. Moving: the settings are
	// being moved.
	EditNote string
	Moving   bool
	GivenUp  bool // Mergepace gave up moving them: they stay in force (Moving is true too)
	Held     string
	// Page is the page a pick came from, sent back with this page's
	// buttons: changeMergePage, rulesLevelPage for Rules itself, or
	// firstRunPage for the first run's "How careful", which a saved pick
	// goes back to.
	Page string
}

// changePR is one open pull request in the preview.
type changePR struct {
	Number int
	Title  string
	// Link is the pull request's page on the code host.
	Link string
	// Text is what would happen under the pick, Was what happens now;
	// Waits: it would wait for something besides a reviewer agent.
	Text, Was string
	Waits     bool
}

// changePRList is what the open pull requests would do under a pick,
// decided from the facts Mergepace already holds (the merge check's kept
// decisions and the Rules page's own reads, heldFacts): it reads nothing
// from the code host per pull request. A pull request whose facts aren't
// held, or can't tell under the pick, is counted in Unknown and never
// counts as able to merge.
type changePRList struct {
	// Rows are the pull requests whose outcome changes, newest first, at
	// most changePRsShown; More is how many more change.
	Rows []changePR
	More int
	// Merge and Wait count the pull requests, changed or not, that could
	// merge or would wait under the pick; Same how many don't change.
	Merge, Wait, Same, Unknown int
	// Total is how many pull requests are open; Over how many past
	// changePRsMax weren't decided.
	Total, Over int
	// Err: the open pull requests can't be listed right now.
	Err bool
}

// changeMergeShow is GET /r/{owner}/{name}/rules/merge.
func (s *Server) changeMergeShow(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.rememberRepo(w, r, repo)
	canEdit := s.Settings != nil && s.canEdit(r.Context(), r, repo)
	f := s.mergeFormFor(r, repo, canEdit)
	v := s.changeMergeViewFor(r, repo, f)
	q := r.URL.Query()
	if q.Get("saved") == savedAnswer {
		v.Answers.Unchanged = q.Get("unchanged") == "1"
		v.Saved = s.undoLineFor(r.Context(), r, repo, f.CanEdit)
	}
	s.renderChangeMerge(w, r, repo, v)
}

// changeMergeViewFor is the page for f, the rules form as mergeFormFor
// builds it (the rules in force, who may change them).
func (s *Server) changeMergeViewFor(r *http.Request, repo string, f *mergeForm) *changeMergeView {
	// Given up moving: a pick would be refused, so the choices draw
	// read-only (as for Moving) and the page says why.
	given := s.givenUpReadOnly(r.Context(), repo, f)
	v := &changeMergeView{Repo: repo, Answers: f.Answers, Current: ownRulesNow, GivenUp: given, Page: changeMergePage}
	if p := r.PostFormValue("page"); r.Method == http.MethodPost && (p == firstRunPage || p == rulesLevelPage) {
		v.Page = p
	}
	if on, _ := answerOf(f.Policy); on != "" {
		v.Current = answerTitles[on]
	}
	v.EditNote, v.Moving = f.EditNote, f.CanEdit && f.Moving
	if !f.CanEdit && s.Settings != nil && v.EditNote == "" {
		v.EditNote = "Only the repository's admins can change who may merge. Ask one of them."
	}
	return v
}

// changeMergeAsk is the page with pick, a pick that lets more through:
// its "Looser:" lines, and what the open pull requests would do under it.
// Nothing is saved.
func (s *Server) changeMergeAsk(r *http.Request, repo string, f *mergeForm, pick *answerConfirm) *changeMergeView {
	v := s.changeMergeViewFor(r, repo, f)
	v.Pick = pick
	ctx := r.Context()
	base, err := s.rulesBase(ctx, repo)
	if err != nil {
		return v
	}
	shown, _, err := s.editChecked(ctx, repo)
	if settingsStop(err) {
		return v
	}
	_, cur, next, _ := answerRules(pick.Name, shown, base, pick.Risky == riskyReviewerChoice)
	v.PRs = s.changePRs(ctx, repo, s.policyWithFound(ctx, repo, cur), s.policyWithFound(ctx, repo, next))
	return v
}

// renderChangeMerge draws the page.
func (s *Server) renderChangeMerge(w http.ResponseWriter, r *http.Request, repo string, v *changeMergeView) {
	v.Held = s.heldShown(r.Context(), repo)
	s.render(w, "changemerge", "layout.html", s.page(r, pageData{Title: "Change who may merge on " + repo, Repo: repo, Repos: s.myRepos(r),
		Tab: tabRules, ChangeMerge: v}))
}

// changePRs is what the open pull requests would do under next instead of
// cur (both with the repository's found entries joined in, as in force),
// from the facts held (heldFacts) only.
func (s *Server) changePRs(ctx context.Context, repo string, cur, next mergerule.Policy) *changePRList {
	if s.Router == nil {
		return nil
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return &changePRList{Err: true}
	}
	slices.SortFunc(open, func(a, b codehost.Change) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return cmp.Compare(b.Number, a.Number)
	})
	l := &changePRList{Total: len(open)}
	if len(open) > changePRsMax {
		open, l.Over = open[:changePRsMax], len(open)-changePRsMax
	}
	floors, floorsKnown := s.rulesFloors(ctx, repo)
	saved, err := s.policyChecked(ctx, repo)
	savedKey := approvalsKey(saved)
	if settingsStop(err) {
		// The saved rules can't be read: no facts sorted under them count.
		savedKey = rulesUnread
	}
	now := s.Now()
	for _, p := range open {
		e, ok := s.heldExpect(repo, p, next, savedKey, floors, now)
		was, wasOK := s.heldExpect(repo, p, cur, savedKey, floors, now)
		if !ok || !floorsKnown {
			l.Unknown++
			continue
		}
		if e.Waits {
			l.Wait++
		} else {
			l.Merge++
		}
		if wasOK && was.Text == e.Text && was.Waits == e.Waits {
			l.Same++
			continue
		}
		row := changePR{Number: p.Number, Title: p.Title, Link: pullURL(s.webBase(), repo, p.Number), Text: e.Text, Waits: e.Waits}
		if wasOK {
			row.Was = was.Text
		}
		if len(l.Rows) < changePRsShown {
			l.Rows = append(l.Rows, row)
		} else {
			l.More++
		}
	}
	return l
}

// heldExpect is what would happen to p under policy from the facts held
// for its head, read nothing; ok is false when they can't tell (none held,
// a read that failed, read without the claims a line asking who opened it
// needs, approvals sorted otherwise than policy sorts them, or files cut),
// as the Rules page's list decides (rulesPRs).
func (s *Server) heldExpect(repo string, p codehost.Change, policy mergerule.Policy, savedKey string, floors []rulesFloor, now time.Time) (mergerule.Expectation, bool) {
	openedBy := asksOpenedBy(policy)
	h, _, ok, _ := s.heldFacts(repo, p, now, openedBy)
	if !ok || (openedBy && !readsOpenedBy(h.sortedBy)) || h.cut || h.sortedBy == rulesUnread {
		return mergerule.Expectation{}, false
	}
	key := approvalsKey(policy)
	if (!sameApprovals(h.sortedBy, key) || !sameApprovals(savedKey, key)) && (h.facts.Approvals > 0 || len(h.facts.Reviewers) > 0) {
		return mergerule.Expectation{}, false
	}
	return expectChain(policy, h.facts, floors)
}

// GivenUpNote is the sentence the page draws when GivenUp is true.
func (changeMergeView) GivenUpNote() string { return givenUpNote }

// SavedUI is the "Saved: X → Y" line with Undo, for the shared "saved"
// component; nil when nothing was just saved.
func (v *changeMergeView) SavedUI() *uiSaved {
	if v.Answers.Unchanged || v.Saved == nil || v.Saved.Text == "" {
		return nil
	}
	sv := &uiSaved{What: strings.TrimPrefix(v.Saved.Text, "Saved: ")}
	if v.Saved.Setting != "" {
		sv.Undo = uiPostAction("Undo", "/r/"+v.Repo+"/rules/undo", "setting", v.Saved.Setting, "v", strconv.FormatInt(v.Saved.Version, 10))
		sv.Undo.Plain = true
	}
	return sv
}

// pickFields are the hidden fields every button of this page's forms posts.
func (v *changeMergeView) pickFields(version string, more ...string) []string {
	f := []string{"page", cmp.Or(v.Page, changeMergePage), "v", version}
	if v.Held != "" {
		f = append(f, "lv", v.Held)
	}
	return append(f, more...)
}

// WarnUI is the one-person warning with its one action ("Use a reviewer
// agent for risky files"); nil when there is no warning.
func (v *changeMergeView) WarnUI() *uiNotice {
	w := v.Answers.Warn
	if w == nil {
		return nil
	}
	act := uiPostAction("Use a reviewer agent for risky files", "/r/"+v.Repo+"/settings/merge", v.pickFields(w.Version, "risky", "reviewer")...)
	act.Plain, act.Primary, act.Name, act.Value = true, true, "action", "answer:"+w.Name
	return uiToneNotice(toneBad, "Nothing is saved yet. "+noApproversText(" A choice that needs a person can never be met."), act)
}

// noApproversSentence is the shared sentence of every "only you can approve
// here" text: noApproversText and the Team page's recommendation lines.
const noApproversSentence = "Only you can approve pull requests here, and agents open theirs under your account, so you can't approve those."

// noApproversText is the one notice for "only you can approve here" (#5765),
// on Rules, Change who may merge and Customize. ending is the sentence the
// page adds about what it does ("" for none); every page then says what to
// do.
func noApproversText(ending string) string {
	return noApproversSentence +
		ending + " Pick a reviewer agent, or add a reviewer account."
}

// NoApproversText is the notice above the choices, for the templates.
func (*answersView) NoApproversText() string {
	return noApproversText(" Choices that need a person warn you before saving.")
}

// AddReviewerUI is the link beside the one-person warning.
func (v *changeMergeView) AddReviewerUI() *uiAction {
	return &uiAction{Label: "Add a reviewer account", Href: "/r/" + v.Repo + "/agents"}
}

// KeepUI is, on the first run only, the way on beside the one-person
// warning (#543): "Keep <current>" goes on to the tour with the choice in
// force, saving nothing. nil elsewhere: Change who may merge stays as it
// was.
func (v *changeMergeView) KeepUI() *uiAction {
	if v.Page != firstRunPage || v.Answers == nil || v.Answers.Warn == nil {
		return nil
	}
	return &uiAction{Label: "Keep " + v.Current, Href: firstRunHref(v.Repo, stepTour)}
}

// BackHref is the link back at the top: to the first run's "How careful"
// when the pick came from there, so setup can be picked up again (#543),
// otherwise to Rules; BackLabel is its text.
func (v *changeMergeView) BackHref() string {
	if v.Page == firstRunPage {
		return firstRunHref(v.Repo, stepCareful)
	}
	return "/r/" + v.Repo + "/rules"
}

// BackLabel is the text of BackHref's link.
func (v *changeMergeView) BackLabel() string {
	if v.Page == firstRunPage {
		return "‹ Back to setup"
	}
	return "‹ Back to Rules"
}

// PickLooser is what a pick that lets more through shows first: the
// "Looser:" lines with Use it and Keep; nil when there is no such pick.
func (v *changeMergeView) PickLooser() *uiLooser {
	p := v.Pick
	if p == nil {
		return nil
	}
	extra := []string{"confirm", "1"}
	if p.Risky != "" {
		extra = append(extra, "risky", p.Risky)
	}
	use := uiPostAction("Use it", "/r/"+v.Repo+"/settings/merge", v.pickFields(p.Version, extra...)...)
	use.Primary, use.Name, use.Value = true, "action", "answer:"+p.Name
	keep := &uiAction{Label: "Keep " + v.Current, Swap: "outerHTML"}
	switch v.Page {
	case rulesLevelPage:
		use.Target, keep.Target = "#"+rulesBodyID, "#"+rulesBodyID
		keep.Href = "/r/" + v.Repo + "/rules"
		keep.Get = keep.Href
	case firstRunPage:
		use.Plain, keep.Href = true, firstRunHref(v.Repo, stepTour) // the first run goes on
	default:
		use.Plain, keep.Target = true, "#change-merge"
		keep.Href = "/r/" + v.Repo + "/rules/merge"
		keep.Get = keep.Href
	}
	lines := make([]string, len(p.Lines))
	for i, l := range p.Lines {
		lines[i] = strings.TrimPrefix(l, "Looser: ") // the component's title says it
	}
	return uiLooserAsk("change-looser", use, keep, lines...)
}

// PRRows are the open pull requests whose outcome changes under the pick.
func (v *changeMergeView) PRRows() []uiRow {
	if v.PRs == nil {
		return nil
	}
	rows := make([]uiRow, 0, len(v.PRs.Rows))
	for _, p := range v.PRs.Rows {
		r := uiRow{Title: "#" + strconv.Itoa(p.Number), Href: p.Link, Line: p.Title + ": " + p.Text,
			Pill: &uiPill{Text: "Could merge", Tone: toneOK}}
		if p.Waits {
			r.Pill = &uiPill{Text: "Would wait", Tone: toneWarn}
		}
		if p.Was != "" {
			r.Line += " · Now: " + p.Was
		}
		rows = append(rows, r)
	}
	return rows
}

// counts is how many open pull requests could merge and would wait.
func (l *changePRList) counts() string {
	s := fmt.Sprintf("%d could merge, %d would wait", l.Merge, l.Wait)
	if l.Unknown > 0 {
		s += fmt.Sprintf(", %d not checked yet (never counted as able to merge)", l.Unknown)
	}
	return s
}

// PRSummary is the one sentence over the rows, and its notes after them.
func (v *changeMergeView) PRSummary() string {
	return fmt.Sprintf("Under “%s”: %s.", v.Pick.Title, v.PRs.counts())
}

// PRNotes are the lines after the rows: how many more change, how many
// don't, how many older ones aren't shown.
func (v *changeMergeView) PRNotes() []string {
	l := v.PRs
	var out []string
	if l.More > 0 {
		out = append(out, fmt.Sprintf("%d more change.", l.More))
	}
	if l.Same > 0 {
		out = append(out, fmt.Sprintf("%d more: no change.", l.Same))
	}
	if l.Over > 0 {
		out = append(out, fmt.Sprintf("%d older ones aren't shown.", l.Over))
	}
	return out
}
