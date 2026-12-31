package web

// Improvement proposals, part 3 (#3409, part of #3116; docs/design/ui
// "Layout (amendment, 2026-11-20)": Needs you, and "Saved: X → Y · Undo"
// with "Looser:" asked first): each new proposal an improver run sent
// (proposals.go) shows in the repository page's Needs you, with Apply and
// Skip for the repository's admins. Everyone else sees it without buttons.
//
//   - Apply on a setting saves it at the repository's level through the
//     settings API's own checks (checkLevelChange, then commitLevelChange):
//     locks from above, "only stricter", the checks across settings, and
//     "Looser:" asked first, with the yes button and "Keep". It answers "Saved:
//     X → Y" with Undo (the Rules page's Undo, undoRules).
//   - Apply on instructions sets the text of the role's instruction block:
//     the repository's rule for that role alone, titled "For builders" (or
//     reviewers, planners, improvers), added when there is none and
//     removed when the new text is empty. start_info adds it to the next
//     start's role_text. Undo puts the text from before back.
//   - Apply on an issue opens it on the code host: only when a person
//     presses Apply (AGENTS.md, "Read-only by default").
//   - Skip hides the proposal: the same change isn't accepted again for
//     30 days (proposals.SkipFor).
//   - A split (#4973, set-aside part 3) is one item for its set-aside task,
//     in place of the task's own "Needs a person or a split" row: "#N was
//     set aside after R review rounds. Split it into K smaller tasks?",
//     with Apply split and Close (Skip) for admins and Hand it out again
//     (the task's own action, #321, which drops the split) for people with
//     write access. Apply split opens the new tasks as issues with the
//     task label, closes the pull request saved with the task and closes
//     the task with a line linking the new ones: only on a person's press.
//     Nobody answering for 24 hours agrees it (agreeDue): the item then
//     says the planner splits the task next, and Mergepace writes nothing.
//
// Whatever kind, a proposal is decided only through proposals.Keeper (its
// Apply and Skip), after the change is made, so a change that fails to
// save leaves the proposal waiting. Each press is a What happened line
// naming who pressed it. A proposal's title, why and text are outside
// text: shown as words, never as links or instructions to Mergepace.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/repoprompt"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/wording"
)

// proposalFormMax bounds a post of Apply, Skip or an instructions Undo:
// Undo carries the text from before (an instruction block's limit, with
// room for the form's escaping).
const proposalFormMax = 64 << 10

// Words of the proposals in Needs you.
const (
	proposalAdminOnly    = "An admin can apply this"
	proposalRefusedText  = "Only the repository's admins can apply or skip a proposal. Ask one of them."
	proposalLevelsOff    = "Mergepace can't apply a setting from here on this server yet: it doesn't keep settings at levels. Change %s on the Merging page."
	proposalIssueOff     = "Mergepace can't open issues on this server: it needs the GitHub App. Whoever runs this server sets it up; until then, open the issue yourself."
	proposalIssueFailed  = "Couldn't open the issue just now, so nothing was filed. Try again in a minute."
	proposalReadFailed   = "Couldn't read the proposals just now, so nothing was changed. Try again in a minute."
	proposalSkippedWords = "Not proposed again for 30 days."
	proposalUndoStale    = "Nothing was undone: what %s are told changed since. Change it on the Merging page."
)

// proposalRow is one proposal in Needs you.
type proposalRow struct {
	ID    int64
	Title string
	// Why is what the improver run saw: outside text, shown as words.
	Why string
	// What is the change in plain words; Text, when set, is the text it
	// sets (an instruction block's or an issue's body), shown folded under
	// TextLabel.
	What, Text, TextLabel string
	// Apply is the label of the button that applies it ("Apply", or "Turn
	// on" for a setting that is switched on).
	Apply string
	// Looser: the change makes a rule looser (Apply asks first).
	Looser bool
	// Split is set for a split's item; What and Text are then unused.
	Split *splitRow
}

// splitRow is a split's item in Needs you: its set-aside task (a link,
// and its review rounds from the task's own Needs-you row), the pull
// request Apply split closes, and the new tasks' titles (outside text,
// shown as words).
type splitRow struct {
	Task, TaskURL string
	Rounds        int
	PR            int
	PRURL         string
	Titles        []string
	// Agreed: nobody answered within 24 hours, so the planner splits it
	// next.
	Agreed bool
}

// proposalsNeed is the proposals in Needs you, for one viewer.
type proposalsNeed struct {
	Rows []proposalRow
	// Admin: the viewer may press Apply and Skip.
	Admin bool
	// HandOut: the viewer may press Hand it out again on a split's item.
	HandOut bool
	// Note is the answer to the press just made; nil on a plain load.
	Note *proposalNote
}

// proposalNote is the answer to Apply or Skip, shown on screen wherever
// the page is scrolled to (#said): what was saved (with Undo, or the issue opened), why nothing was,
// or the "Looser:" question.
type proposalNote struct {
	// Repo is the repository, for the forms.
	Repo  string
	Saved string
	// Link and LinkText: the issue just opened.
	Link, LinkText string
	// Undo is the form that undoes what was saved; nil when there is none.
	Undo    *proposalUndo
	Problem string
	Ask     *proposalAsk
}

// on puts n in the toast of repo's Today (liveHXWith).
func (n *proposalNote) on(repo string) func(*liveData) {
	n.Repo = repo
	return func(d *liveData) {
		if d.Proposals == nil {
			d.Proposals = &proposalsNeed{}
		}
		d.Proposals.Note = n
	}
}

// proposalUndo is an Undo button: where it posts and what it sends. HX:
// it answers in Needs you (an instruction block's); otherwise the page it
// posts to answers (the Rules page's Undo).
type proposalUndo struct {
	Action string
	Fields []levelField
	HX     bool
}

// proposalAsk is the "Looser:" question before a looser change is saved,
// under Title: the yes button sends Confirm back to Post, with Fields; Keep saves
// nothing.
type proposalAsk struct {
	// Title says what the question is about, "" when Say does.
	Title   string
	Say     looser.Question
	Post    string
	Fields  []levelField
	Lines   []string
	Confirm string
	Keep    string
}

// Words of a split's item and its presses.
const (
	splitNotReady  = "Nothing was changed: %s"
	splitWriteOff  = "Mergepace can't open the new tasks on this server: it needs the GitHub App. Whoever runs this server sets it up; until then, press Hand it out again or Close."
	splitNoLabel   = "Nothing was changed: Mergepace couldn't read this repository's task label just now, and the new tasks need it. Try again in a minute."
	splitSaveFail  = "Opened %s, but Mergepace couldn't save that you approved it, so agents wouldn't take it yet. The pull request and the task are left as they are. Press Apply split again in a minute: tasks already opened are used again, not opened twice."
	splitOpenFail  = "Couldn't open all the new tasks just now%s, so the pull request and the task are left as they are. Press Apply split again in a minute: tasks already opened are used again, not opened twice."
	splitCloseFail = "Opened the new tasks (%s), but couldn't close %s just now. Press Apply split again in a minute: the tasks opened are used again."
)

// proposalsNeedFor is repo's new proposals for the viewer on r, in d's
// Needs you; nil when there are none, when the server keeps none, or when
// they can't be read (the next refresh asks again). A split shows only
// while its task is set aside (d's Stuck rows say so), as one item in
// place of the task's own row, which is taken out of d (and d.Waiting).
// A split nobody answered for 24 hours is agreed here (agreeDue), after
// the tasks set aside are read again.
func (s *Server) proposalsNeedFor(ctx context.Context, r *http.Request, d *liveData) *proposalsNeed {
	repo := d.Repo
	if s.Proposals == nil || s.Proposals.Store == nil {
		return nil
	}
	s.offerFlakyRerun(ctx, repo)
	list, err := s.Proposals.New(ctx, strings.ToLower(repo))
	if err != nil {
		s.Log.Warn("proposals: reading the new proposals for Needs you", "repo", repo, "err", err)
		return nil
	}
	aside := map[string]stuckLine{}
	for _, l := range d.Stuck {
		if l.SetAside != "" {
			aside[l.SetAside] = l
		}
	}
	gone := slices.ContainsFunc(list, func(p proposals.Proposal) bool {
		_, ok := aside[p.Change.Task]
		return p.Agreed() && !ok
	})
	if gone {
		// An agreed split whose task is no longer set aside was filed:
		// settle it from the saved rounds (not from d, which may be short
		// when they couldn't be read).
		if states, err := s.setAsideStates(ctx, repo); err == nil {
			s.settleFiled(ctx, repo, slices.Clone(list), states)
		}
	}
	list = slices.DeleteFunc(list, func(p proposals.Proposal) bool {
		_, ok := aside[p.Change.Task]
		return p.Change.Kind == proposals.KindSplit && !ok
	})
	if slices.ContainsFunc(list, func(p proposals.Proposal) bool { return p.Due(s.now()) }) {
		if states, err := s.setAsideStates(ctx, repo); err == nil {
			list = s.agreeDue(ctx, repo, list, states)
		}
	}
	if len(list) == 0 {
		return nil
	}
	n := &proposalsNeed{HandOut: d.CanHandOut}
	if ok, err := s.editAccess(ctx, r, repo, false); err == nil && ok {
		n.Admin = true
	}
	shown := map[string]bool{}
	check := proposalChecker{trees: s.trees(), settings: s.Settings, repo: repo}
	for _, p := range list {
		row := proposalRowOf(p)
		if why := check.reason(p); why != "" {
			row.What += " " + why
		}
		if row.Split != nil {
			l := aside[p.Change.Task]
			row.Split.TaskURL, row.Split.Rounds = l.URL, l.Rounds
			row.Split.PRURL = pullURL(linksOf(s), repo, p.Change.ClosePR)
			shown[p.Change.Task] = true
		}
		n.Rows = append(n.Rows, row)
	}
	if len(shown) > 0 {
		before := d.stuckNeedsYou()
		d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool { return shown[l.SetAside] })
		d.Waiting -= before - d.stuckNeedsYou()
	}
	return n
}

// proposalRowOf is p as Needs you shows it.
func proposalRowOf(p proposals.Proposal) proposalRow {
	row := proposalRow{ID: p.ID, Title: p.Title, Why: p.Why, Looser: p.Looser, Apply: "Apply"}
	c := p.Change
	switch c.Kind {
	case proposals.KindSetting:
		d, _ := levels.Lookup(c.Setting)
		row.What = "Set " + settingName(d) + " to " + settingWords(d, c.Value) + "."
		if on, ok := c.Value.(bool); ok && on && d.Setting != "" {
			row.Apply = "Turn on"
		}
		if p.Looser {
			row.What += " This makes a rule looser: you'll see what before it's saved."
		}
	case proposals.KindInstructions:
		who := roleTold(c.Role)
		if strings.TrimSpace(c.Text) == "" {
			row.What = "Stop telling " + who + " the text of the rule “" + instructionsTitle(c.Role) + "”."
		} else {
			row.What = "Change what " + who + " are told (the rule “" + instructionsTitle(c.Role) + "”)."
			row.Text, row.TextLabel = c.Text, "The new text"
		}
	case proposals.KindIssue:
		row.What = "Open an issue on " + hostName + ": “" + c.IssueTitle + "”."
		row.Text, row.TextLabel = c.IssueBody, "The issue's text"
	case proposals.KindFiles:
		row.What, row.Text, row.TextLabel = kindFilesWords(c)
		row.Apply = "Accept"
	case proposals.KindSplit:
		sp := &splitRow{Task: c.Task, PR: c.ClosePR, Agreed: p.Agreed()}
		for _, t := range c.NewTasks {
			sp.Titles = append(sp.Titles, t.Title)
		}
		row.Split = sp
	}
	return row
}

// kindFilesWords are what Needs you says of kind_files change c: what
// accepting it does, and the patterns as the agent sent them (outside text,
// shown as written), each with its number of files, then those that matched
// nothing.
func kindFilesWords(c proposals.Change) (what, text, label string) {
	var b strings.Builder
	for _, f := range c.Files {
		fmt.Fprintf(&b, "%s · %s\n", f.Pattern, wording.Count(f.Files, "file", "files"))
	}
	for _, d := range c.Dropped {
		fmt.Fprintf(&b, "%s · matched no file, left out\n", d)
	}
	what = fmt.Sprintf("%s reads the files of %s on the default branch. Accept turns %s on with them, or gives them to it if it is on already; nothing reads them before that.", c.KindName, wording.Count(len(c.Files), "pattern", "patterns"), c.KindName)
	return what, strings.TrimSuffix(b.String(), "\n"), "The patterns, as the agent sent them"
}

// applyKindFiles saves the files of p, a kind_files proposal, in the
// repository's own kinds of work (reviewkindsui.Accept) through the same
// save as a setting's, asking "Looser:" first when files are taken away, then
// marks p applied. A ready-made kind that is off is turned on by this press,
// the admin's; never by the proposal itself.
func (s *Server) applyKindFiles(ctx context.Context, r *http.Request, repo string, p proposals.Proposal) (*proposalNote, int) {
	if !s.levelsOn(ctx) {
		return &proposalNote{Problem: strings.Replace(proposalLevelsOff, "%s", "“Kinds of work”", 1)}, http.StatusConflict
	}
	db := s.levelsStore()
	if db == nil {
		return &proposalNote{Problem: "Nothing was saved: " + levelReadFailedText}, http.StatusServiceUnavailable
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		s.Log.Warn("proposals: reading the repository's level", "repo", repo, "err", err)
		return &proposalNote{Problem: "Nothing was saved: " + levelReadFailedText}, http.StatusServiceUnavailable
	}
	own, _ := c.own.Level.Settings[levels.Kinds].Value.([]reviewkinds.Kind)
	// The kinds in force, from the levels just read: ones that can't be
	// worked out save nothing, so a kind set above is never missed (fail
	// closed).
	now, err := s.valueWith(c, mustSetting(levels.Kinds), c.own.Level.Settings[levels.Kinds].Value)
	inForce, ok := now.([]reviewkinds.Kind)
	if err != nil || (now != nil && !ok) {
		return &proposalNote{Problem: "Nothing was saved: " + levelReadFailedText}, http.StatusServiceUnavailable
	}
	above := slices.DeleteFunc(slices.Clone(inForce), func(k reviewkinds.Kind) bool {
		return slices.ContainsFunc(own, func(o reviewkinds.Kind) bool { return strings.EqualFold(o.Name, k.Name) })
	})
	list, _, err := reviewkindsui.Accept(own, above, p.Change.KindName, reviewkinds.FoundPatterns(p.Change.Files))
	if err != nil {
		return &proposalNote{Problem: "Nothing was saved: " + err.Error()}, http.StatusConflict
	}
	as := p
	as.Change = proposals.Change{Kind: proposals.KindSetting, Setting: levels.Kinds, Value: list}
	return s.applySetting(ctx, r, repo, as)
}

// roleTold is the role's agents in words: "builders".
func roleTold(role string) string { return role + "s" }

// instructionsTitle is the title of a role's instruction block: the
// repository's rule for that role alone that an instructions proposal
// sets ("For builders").
func instructionsTitle(role string) string { return "For " + roleTold(role) }

// instructionsBlock is the index of role's instruction block in blocks,
// or -1: a rule that isn't a principle, for role alone, with its title.
func instructionsBlock(blocks []agentrules.Block, role string) int {
	return slices.IndexFunc(blocks, func(b agentrules.Block) bool {
		return !b.IsPrinciple() && b.Title == instructionsTitle(role) && slices.Equal(b.Roles, []string{role})
	})
}

// proposalsRoutes adds Apply, Skip and the instructions' Undo. Only
// people on the pages (settingsUI refuses a token), same-site (s.ui).
func (s *Server) proposalsRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/proposals/{id}/apply", s.settingsUI(s.applyProposal))
	mux.Handle("POST /r/{owner}/{name}/proposals/{id}/skip", s.settingsUI(s.skipProposal))
	mux.Handle("POST /r/{owner}/{name}/proposals/undo-instructions", s.settingsUI(s.undoInstructions))
	mux.Handle("POST /r/{owner}/{name}/proposals/{id}/try", s.settingsUI(learnSource{s}.tryProposal))
}

// Try it (#557, docs/design/learning/README.md, "Instructions"): an
// agent's proposal (propose_change) to add text to what builders are told
// is outside text, so under "Try changes and keep what helps" Rules › Rules
// for agents offers Try it beside it, and only an admin's press starts its
// trial: half the builder starts get the text, and Mergepace keeps it only
// if it helps. Nothing else ever starts one from a proposal. A proposal
// that changes or removes text, or is for another role, only has Apply.

// Words of Try it.
const (
	proposalTryLine  = "Try it on half the builder starts, and keep it only if it helps. Or apply it from the repository's page."
	proposalTrying   = "Trying it: half the builder starts get the added text. The Report shows how it goes under What Mergepace learned."
	proposalTryOpen  = "Nothing was started: another trial is running in this repository. Try it again once that one ends, or apply it from the repository's page."
	proposalTryAgain = "Nothing was started: the same text was tried in the last 90 days. Apply it from the repository's page if you want it anyway."
	proposalTryOff   = "Nothing was started: the AI helper isn't set to try changes, or trying is paused here. Pick \"Yes, and try others\" under Agents › AI helper first."
	proposalTryNot   = "Nothing was started: this proposal doesn't only add text for builders, so it can only be applied. Apply or skip it from the repository's page."
	proposalTryFail  = "Nothing was started: the trial couldn't be saved just now. Try again in a minute."
)

// proposalChecker gives the fixed check's reason (repoprompt.Why) for
// the proposals of one repository, from saved data only: the kept file
// list and the roles' own text, each read once and only when a proposal
// of instructions needs it.
type proposalChecker struct {
	trees    *codehost.Trees
	settings *settings.Store
	repo     string

	read  bool
	tree  []string
	rules []agentrules.Block
}

// reason is the sentence of repoprompt.Why for p's text, "" for none or
// for a proposal that sets no text. Only the part p adds to the role's own
// text is checked; a text that doesn't only add is checked whole.
func (c *proposalChecker) reason(p proposals.Proposal) string {
	if p.Change.Kind != proposals.KindInstructions || strings.TrimSpace(p.Change.Text) == "" {
		return ""
	}
	if !c.read {
		c.read = true
		c.tree = keptFiles(c.trees, c.repo)
		if c.settings != nil {
			st, _ := c.settings.Get(c.repo)
			c.rules = st.AgentRules
		}
	}
	was := ""
	if i := instructionsBlock(c.rules, p.Change.Role); i >= 0 {
		was = c.rules[i].Text
	}
	added, ok := runner.Added(was, p.Change.Text)
	if !ok {
		added = p.Change.Text
	}
	return repoprompt.Why(added, c.tree)
}

// keptFiles is repo's kept file list, nil when none is kept: it never
// reads the code host.
func keptFiles(trees *codehost.Trees, repo string) []string {
	if t, ok := trees.Cached(repo); ok {
		return t.Files
	}
	return nil
}

// proposalIdea is p as a trial of the builders' text, when it only adds to
// was (their own text now); ok false for anything else.
func proposalIdea(p proposals.Proposal, was string) (runner.TextIdea, bool) {
	if p.Change.Kind != proposals.KindInstructions {
		return runner.TextIdea{}, false
	}
	return runner.AddedIdea(p.Change.Role, was, p.Change.Text, runner.SourceProposal, p.ID)
}

// fillProposalTries adds to Rules › Rules for agents each new proposal
// that only adds text for builders, while try is in force, with Try it for
// an admin. Saved data only: the proposals and the settings.
func (l learnSource) fillProposalTries(ctx context.Context, v *agentRulesView, blocks []agentrules.Block) {
	if l.s.Proposals == nil || l.s.Proposals.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, tokenReadWait)
	defer cancel()
	f, err := l.TextFacts(ctx, v.Repo, runner.RoleBuilder, l.s.Now())
	if err != nil || !runner.AllowsText(f) {
		return
	}
	list, err := l.s.Proposals.New(ctx, strings.ToLower(v.Repo))
	if err != nil {
		return
	}
	was := ""
	if i := instructionsBlock(blocks, runner.RoleBuilder); i >= 0 {
		was = blocks[i].Text
	}
	for _, p := range list {
		idea, ok := proposalIdea(p, was)
		if !ok {
			continue
		}
		id := strconv.FormatInt(p.ID, 10)
		row := uiRow{ID: "proposal-try-" + id, Title: "Proposed: “" + p.Title + "”", Line: proposalTryLine,
			Fold: &uiFold{Summary: "The text it adds", Extra: promptTexts("", idea.Added)}}
		if p.Why != "" {
			row.Details = []string{"Why, as the improver wrote it: " + p.Why}
		}
		if why := repoprompt.Why(idea.Added, keptFiles(l.s.trees(), v.Repo)); why != "" {
			row.Details = append(row.Details, why)
		}
		if v.CanEdit {
			row.Action = &uiAction{Label: "Try it", Post: repoPath(v.Repo) + "/proposals/" + id + "/try", Target: "#panel", Aria: "Try it: " + p.Title}
		}
		v.Suggested = append(v.Suggested, row)
	}
}

// tryProposal is POST /r/{owner}/{name}/proposals/{id}/try: an admin's Try
// it. The admin check is made again here, and the proposal and the text it
// adds to are read again; it answers on Rules › Rules for agents. The
// proposal is marked applied once its trial is saved.
func (l learnSource) tryProposal(w http.ResponseWriter, r *http.Request) {
	repo, ok := l.s.proposalPress(w, r)
	if !ok {
		return
	}
	p, ok := l.s.pressedProposal(w, r, repo)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	answer := func(code int, saved, problem string) {
		l.s.agentRulesShow(w, r, repo, code, func(v *agentRulesView) { v.Saved, v.Problem = saved, problem })
	}
	now := l.s.Now()
	f, err := l.TextFacts(ctx, repo, runner.RoleBuilder, now)
	if err != nil {
		answer(http.StatusServiceUnavailable, "", proposalTryFail)
		return
	}
	idea, ok := proposalIdea(p, f.Was)
	if !ok {
		answer(http.StatusConflict, "", proposalTryNot)
		return
	}
	t, err := l.startTextTrial(ctx, repo, idea, now)
	switch {
	case errors.Is(err, runner.ErrNotTry):
		answer(http.StatusConflict, "", proposalTryOff)
		return
	case errors.Is(err, runner.ErrTrialOpen):
		answer(http.StatusConflict, "", proposalTryOpen)
		return
	case errors.Is(err, runner.ErrTriedLately):
		answer(http.StatusConflict, "", proposalTryAgain)
		return
	case errors.Is(err, runner.ErrRoleRefused), errors.Is(err, runner.ErrNotAdded):
		answer(http.StatusConflict, "", proposalTryNot)
		return
	case err != nil:
		l.s.Log.Warn("proposals: starting a trial of a proposal", "repo", repo, "proposal", p.ID, "err", err)
		answer(http.StatusServiceUnavailable, "", proposalTryFail)
		return
	}
	l.s.Log.Info("proposal tried", "repo", repo, "proposal", p.ID, "trial", t.ID, "by", l.s.user(r))
	l.s.decided(ctx, r, repo, p, nil, false)
	answer(http.StatusOK, proposalTrying, "")
}

// proposalPress is the checks every press makes first: the repository,
// the form, an admin asked fresh, and proposals kept on this server. It
// answers the press itself (ok false) when one fails.
func (s *Server) proposalPress(w http.ResponseWriter, r *http.Request) (repo string, ok bool) {
	return s.pressFor(w, r, s.Proposals != nil && s.Proposals.Store != nil, msgProposalsOff)
}

// pressFor is proposalPress for any kind of suggestion a person decides
// (the token report's too): kept says whether this server keeps them, and
// off is what to say when it doesn't.
func (s *Server) pressFor(w http.ResponseWriter, r *http.Request, kept bool, off string) (repo string, ok bool) {
	repo, ok = s.pathRepo(w, r)
	if !ok {
		return "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, proposalFormMax)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return "", false
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return "", false
	case !may:
		s.liveFail(w, r, repo, proposalRefusedText, http.StatusForbidden)
		return "", false
	case !kept:
		s.liveFail(w, r, repo, off, http.StatusServiceUnavailable)
		return "", false
	}
	return repo, true
}

// pressedProposal is the new proposal the press names, read again from
// the store; ok is false after answering why there is none.
func (s *Server) pressedProposal(w http.ResponseWriter, r *http.Request, repo string) (proposals.Proposal, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.liveFail(w, r, repo, proposals.ErrNotFound.Error(), http.StatusNotFound)
		return proposals.Proposal{}, false
	}
	list, err := s.Proposals.New(r.Context(), strings.ToLower(repo))
	if err != nil {
		s.Log.Warn("proposals: reading a proposal to decide", "repo", repo, "err", err)
		s.liveFail(w, r, repo, proposalReadFailed, http.StatusServiceUnavailable)
		return proposals.Proposal{}, false
	}
	i := slices.IndexFunc(list, func(p proposals.Proposal) bool { return p.ID == id })
	if i < 0 {
		s.liveFail(w, r, repo, proposals.ErrNotFound.Error(), http.StatusConflict)
		return proposals.Proposal{}, false
	}
	return list[i], true
}

// applyProposal is POST /r/{owner}/{name}/proposals/{id}/apply: Apply,
// and the yes button after a "Looser:" question (confirm). The admin check is
// made again here, whatever the page showed.
func (s *Server) applyProposal(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.proposalPress(w, r)
	if !ok {
		return
	}
	p, ok := s.pressedProposal(w, r, repo)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	var note *proposalNote
	var code int
	switch p.Change.Kind {
	case proposals.KindSetting:
		note, code = s.applySetting(ctx, r, repo, p)
	case proposals.KindInstructions:
		note, code = s.applyInstructions(ctx, w, r, repo, p)
	case proposals.KindIssue:
		note, code = s.applyIssue(ctx, r, repo, p)
	case proposals.KindSplit:
		note, code = s.applySplit(ctx, r, repo, p)
	case proposals.KindFiles:
		note, code = s.applyKindFiles(ctx, r, repo, p)
	default:
		note, code = &proposalNote{Problem: proposals.ErrNotFound.Error()}, http.StatusConflict
	}
	s.proposalAnswer(w, r, repo, note, code)
}

// decided marks p applied (or skipped) by the person on r through the
// Keeper, once its change is made, and adds the What happened line.
// confirmed: the person confirmed its "Looser:" lines. A proposal decided
// meanwhile (another admin) is only logged: the change is made either way.
func (s *Server) decided(ctx context.Context, r *http.Request, repo string, p proposals.Proposal, current any, confirmed bool) {
	s.decidedAfter(ctx, r, repo, p, current, nil, confirmed)
}

// decidedAfter is decided with after, the setting's value in force once
// saved (proposals.Keeper.ApplyAfter); nil for a change that isn't a
// setting's.
func (s *Server) decidedAfter(ctx context.Context, r *http.Request, repo string, p proposals.Proposal, current, after any, confirmed bool) {
	if p.ID == 0 {
		return // not a kept proposal (a helper's suggestion): its own keeper marks it
	}
	login, id := s.userID(r)
	by := pagePauseBy(login)
	if _, err := s.Proposals.ApplyAfter(ctx, strings.ToLower(repo), p.ID, by, current, after, confirmed); err != nil {
		s.Log.Warn("proposals: marking a proposal applied", "repo", repo, "proposal", p.ID, "err", err)
		return
	}
	s.Log.Info("proposal applied", "repo", repo, "proposal", p.ID, "by", by)
	s.addProposalEvent(repo, events.ProposalApplied, by, id, p)
}

// addProposalEvent adds a proposal's What happened line.
func (s *Server) addProposalEvent(repo, kind, by string, accountID int64, p proposals.Proposal) {
	if s.Events == nil {
		return
	}
	s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: kind, Agent: by, AccountID: accountID,
		Detail: events.ProposalDetail(p.ID, p.Title)})
}

// proposalLooser is every "Looser:" line of applying p's setting change
// over current (the value in force now), giving after (the value in force
// once saved, the levels above included: a repository's own kinds of work
// add to those set above): those kept with it, those of the value now (as
// proposals.Keeper.ApplyAfter works them out), then the level checks' (ck).
// A proposal kept as looser always has one.
func proposalLooser(p proposals.Proposal, current, after any, ck []string) []string {
	var lines []string
	add := func(ls []string) {
		for _, l := range ls {
			if !slices.Contains(lines, l) {
				lines = append(lines, l)
			}
		}
	}
	add(p.LooserLines)
	add(proposals.LooserLines(p.Change.Setting, current, after))
	add(ck)
	if p.Looser && len(lines) == 0 {
		lines = []string{"Looser: this change makes a rule looser."}
	}
	return lines
}

// applySetting saves p's setting at the repository's level, asking
// "Looser:" first, then marks p applied.
func (s *Server) applySetting(ctx context.Context, r *http.Request, repo string, p proposals.Proposal) (*proposalNote, int) {
	d, known := levels.Lookup(p.Change.Setting)
	if !known {
		return &proposalNote{Problem: proposals.ErrNotFound.Error()}, http.StatusConflict
	}
	if !s.levelsOn(ctx) {
		return &proposalNote{Problem: strings.Replace(proposalLevelsOff, "%s", "“"+d.Name+"”", 1)}, http.StatusConflict
	}
	db := s.levelsStore()
	if db == nil {
		return &proposalNote{Problem: "Nothing was saved: " + levelReadFailedText}, http.StatusServiceUnavailable
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		s.Log.Warn("proposals: reading the repository's level", "repo", repo, "err", err)
		return &proposalNote{Problem: "Nothing was saved: " + levelReadFailedText}, http.StatusServiceUnavailable
	}
	change := store.Change{Setting: d.Setting, Op: store.SetValue, Value: p.Change.Value, Version: c.own.Version(d.Setting)}
	ck, prob := s.checkLevelChange(ctx, c, d, change)
	if prob != nil {
		return &proposalNote{Problem: "Nothing was saved: " + prob.detail}, prob.code
	}
	// The value in force now; one that can't be worked out is nil, and
	// then a change in the stricter direction counts as looser (fail
	// closed, proposals.LooserLines).
	current, err := s.valueWith(c, d, c.own.Level.Settings[d.Setting].Value)
	if err != nil {
		current = nil
	}
	// The value in force once saved: compared with current, so what is set
	// above and stays isn't counted as taken away. One that can't be worked
	// out saves nothing (fail closed).
	after, err := s.valueWith(c, d, p.Change.Value)
	if err != nil {
		return &proposalNote{Problem: "Nothing was saved: " + levelReadFailedText}, http.StatusServiceUnavailable
	}
	lines := proposalLooser(p, current, after, ck.allLooser())
	// the yes button sends back a key of the lines it was shown, so a change made
	// meanwhile that changes them asks again rather than saving what
	// wasn't shown.
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		return &proposalNote{Ask: &proposalAsk{Title: "Before you apply “" + p.Title + "”", Say: looser.Of(string(d.Setting)), Post: repoPath(repo) + "/proposals/" + strconv.FormatInt(p.ID, 10) + "/apply", Lines: lines, Confirm: key,
			Keep: "Keep " + settingWords(d, current)}}, http.StatusOK
	}
	if prob, _ := s.commitLevelChange(ctx, r, c, d, ck); prob != nil {
		msg := "Nothing was saved: " + prob.detail
		if prob.code == http.StatusConflict && (prob.detail == (&store.ConflictError{}).Error() || strings.HasPrefix(prob.detail, "Someone else changed this at ")) {
			msg = levelStaleText
		}
		return &proposalNote{Problem: msg}, prob.code
	}
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", s.user(r), "change", l)
	}
	s.decidedAfter(ctx, r, repo, p, current, after, len(lines) > 0)
	if d.Setting == levels.Merge || d.Setting == levels.AgentDetection {
		// Which rules a pull request gets changed: decide again.
		s.forgetMerge(repo)
		s.forgetRulesFacts(repo)
		s.queueRepoChecks(repo)
	}
	s.afterSettings(repo)
	note := &proposalNote{Saved: "Saved."}
	again := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, again, repo); err == nil {
		after, err := s.valueWith(again, d, again.own.Level.Settings[d.Setting].Value)
		if err == nil {
			note.Saved = "Saved: " + settingName(d) + ": " + settingWords(d, current) + " → " + settingWords(d, after)
		}
		note.Undo = &proposalUndo{Action: repoPath(repo) + "/rules/undo", Fields: []levelField{
			{"setting", string(d.Setting)}, {"v", strconv.FormatInt(again.own.Version(d.Setting), 10)}}}
	}
	return note, http.StatusOK
}

// instructionsKey is the key of an instruction block's text, which its
// Undo sends back: Undo puts the text from before back only while the
// block still holds the text it set.
func instructionsKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// setInstructions sets role's instruction block in repo to text ("": no
// block), as the person on r, through the Rules page's save (updateHeld:
// the levels' checks, the rules' limits, a What happened line). expect,
// when not nil, is the key of the text the block must hold now (Undo).
// was is the text before ("" for none); stale: the block didn't hold
// expect, and nothing was saved.
func (s *Server) setInstructions(ctx context.Context, r *http.Request, repo, role, text string, expect *string) (was string, stale bool, looser []string, err error) {
	_, _, err = s.updateHeld(ctx, s.heldByOf(r), repo, func(st *settings.Settings) {
		was, stale, looser = "", false, nil
		blocks := slices.Clone(st.AgentRules)
		i := instructionsBlock(blocks, role)
		if i >= 0 {
			was = blocks[i].Text
		}
		if expect != nil && instructionsKey(was) != *expect {
			stale = true
			return
		}
		next := *st
		next.AgentRules = setRoleBlock(blocks, i, role, text)
		// An instruction block isn't a principle, so nothing gets looser;
		// should that ever change, nothing is saved without a person
		// confirming it on the Merging page (fail closed).
		if looser = settings.AgentRulesLooser(*st, next); len(looser) > 0 {
			return
		}
		st.AgentRules = next.AgentRules
		st.UpdatedBy, st.UpdatedAt = s.user(r), s.Now().UTC()
	})
	return was, stale, looser, err
}

// setRoleBlock is blocks (the caller's own copy) with role's
// instruction block, at i (instructionsBlock; negative: none yet), set to
// text; "" takes it out.
func setRoleBlock(blocks []agentrules.Block, i int, role, text string) []agentrules.Block {
	switch {
	case text == "" && i >= 0:
		return slices.Delete(blocks, i, i+1)
	case text == "":
		return blocks
	case i >= 0:
		blocks[i].Text = text
		return blocks
	}
	return append(blocks, agentrules.Block{Title: instructionsTitle(role), Text: text, Roles: []string{role}})
}

// instructionsSaveProblem is why setting an instruction block saved
// nothing, in words.
func instructionsSaveProblem(w http.ResponseWriter, err error) (*proposalNote, int) {
	code, msg, held := heldRefused(err, saveErrCode(w, err))
	if !held {
		msg = "Nothing was saved: " + msg
	}
	return &proposalNote{Problem: msg}, code
}

// applyInstructions sets the role's instruction block to p's text, then
// marks p applied.
func (s *Server) applyInstructions(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, p proposals.Proposal) (*proposalNote, int) {
	role, text := p.Change.Role, p.Change.Text
	if strings.TrimSpace(text) == "" {
		text = ""
	}
	was, _, looser, err := s.setInstructions(ctx, r, repo, role, text, nil)
	switch {
	case err != nil:
		return instructionsSaveProblem(w, err)
	case len(looser) > 0:
		return &proposalNote{Problem: "Nothing was saved: this would make a rule looser. Change it on the Merging page, where you can see what gets looser."}, http.StatusConflict
	}
	s.decided(ctx, r, repo, p, nil, false)
	s.forgetMerge(repo)
	s.afterSettings(repo)
	what := "what " + roleTold(role) + " are told"
	note := &proposalNote{}
	switch {
	case was == text:
		note.Saved = "Nothing changed: " + roleTold(role) + " are already told this."
		return note, http.StatusOK
	case was == "":
		note.Saved = "Saved: " + what + ": added."
	case text == "":
		note.Saved = "Saved: " + what + ": removed."
	default:
		note.Saved = "Saved: " + what + ": changed."
	}
	note.Undo = &proposalUndo{Action: repoPath(repo) + "/proposals/undo-instructions", HX: true, Fields: []levelField{
		{"role", role}, {"text", was}, {"now", instructionsKey(text)}}}
	return note, http.StatusOK
}

// undoInstructions is POST /r/{owner}/{name}/proposals/undo-instructions:
// Undo after an instructions proposal was applied. It puts the text from
// before back, only while the block still holds the text Apply set (now);
// anything else saves nothing.
func (s *Server) undoInstructions(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.proposalPress(w, r)
	if !ok {
		return
	}
	role, text, now := r.PostFormValue("role"), r.PostFormValue("text"), r.PostFormValue("now")
	if !slices.Contains(proposals.Roles, role) || now == "" {
		s.liveFail(w, r, repo, "Nothing was undone. Reload the page and try again.", http.StatusUnprocessableEntity)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	var note *proposalNote
	code := http.StatusOK
	_, stale, looser, err := s.setInstructions(ctx, r, repo, role, text, &now)
	switch {
	case err != nil:
		note, code = instructionsSaveProblem(w, err)
	case stale:
		note, code = &proposalNote{Problem: strings.Replace(proposalUndoStale, "%s", roleTold(role), 1)}, http.StatusConflict
	case len(looser) > 0:
		note, code = &proposalNote{Problem: "Nothing was undone: this would make a rule looser. Change it on the Merging page, where you can see what gets looser."}, http.StatusConflict
	default:
		s.Log.Info("instructions undone", "repo", repo, "by", s.user(r), "role", role)
		s.forgetMerge(repo)
		s.afterSettings(repo)
		note = &proposalNote{Saved: "Undone: what " + roleTold(role) + " are told is back as it was."}
	}
	s.proposalAnswer(w, r, repo, note, code)
}

// applyIssue opens p's issue on the code host, then marks p applied.
func (s *Server) applyIssue(ctx context.Context, r *http.Request, repo string, p proposals.Proposal) (*proposalNote, int) {
	if s.StatusIssues == nil {
		return &proposalNote{Problem: proposalIssueOff}, http.StatusServiceUnavailable
	}
	owner, name, _ := strings.Cut(repo, "/")
	n, err := s.StatusIssues.CreateIssue(ctx, owner, name, p.Change.IssueTitle, p.Change.IssueBody)
	if err != nil {
		s.Log.Warn("proposals: opening an issue", "repo", repo, "proposal", p.ID, "err", err)
		return &proposalNote{Problem: proposalIssueFailed}, http.StatusServiceUnavailable
	}
	s.decided(ctx, r, repo, p, nil, false)
	return &proposalNote{Saved: "Opened the issue.", Link: issueURL(linksOf(s), repo, n), LinkText: "#" + strconv.Itoa(n)}, http.StatusOK
}

// splitWriter is what Apply split writes on the code host with:
// github.IssueWriter is one. A server whose issue writer can't do all of
// it opens nothing.
type splitWriter interface {
	FindTitledIssue(ctx context.Context, owner, name, title string) (int, bool, error)
	OpenIssue(ctx context.Context, owner, name, title, body string, labels []string) (int, error)
	AddComment(ctx context.Context, owner, name string, number int, body string) error
	CloseIssue(ctx context.Context, owner, name string, number int) error
}

// issueRefs is "#3, #4 and #5".
func issueRefs(ns []int) string {
	refs := make([]string, len(ns))
	for i, n := range ns {
		refs[i] = "#" + strconv.Itoa(n)
	}
	if len(refs) < 2 {
		return strings.Join(refs, "")
	}
	return strings.Join(refs[:len(refs)-1], ", ") + " and " + refs[len(refs)-1]
}

// applySplit applies split p on a person's press (AGENTS.md, "Read-only by
// default"): it checks again that the task is set aside with the pull
// request p closes (the one saved with the task, never another), opens
// each new task as an issue with the repository's task label (one Mergepace
// opened with the same title and still open is used again, so a press
// after a failure opens nothing twice), closes the pull request, then
// closes the task with a line linking the new ones, and marks p applied.
// Anything that fails leaves p waiting, with what was done said.
func (s *Server) applySplit(ctx context.Context, r *http.Request, repo string, p proposals.Proposal) (*proposalNote, int) {
	w, ok := s.StatusIssues.(splitWriter)
	if s.StatusIssues == nil || !ok {
		return &proposalNote{Problem: splitWriteOff}, http.StatusServiceUnavailable
	}
	c := p.Change
	states, err := s.setAsideStates(ctx, repo)
	if err != nil {
		s.Log.Warn("proposals: reading the tasks set aside to apply a split", "repo", repo, "err", err)
		return &proposalNote{Problem: proposalReadFailed}, http.StatusServiceUnavailable
	}
	if msg := splitMatch(states, c); msg != "" {
		return &proposalNote{Problem: strings.Replace(splitNotReady, "%s", msg, 1)}, http.StatusConflict
	}
	label, _ := s.plannerLabels(repo)
	if strings.TrimSpace(label) == "" {
		return &proposalNote{Problem: splitNoLabel}, http.StatusServiceUnavailable
	}
	owner, name, _ := strings.Cut(repo, "/")
	login, _ := s.userID(r)
	var opened []int
	for _, t := range c.NewTasks {
		n, open, err := w.FindTitledIssue(ctx, owner, name, t.Title)
		if err == nil && (n == 0 || !open) {
			n, err = w.OpenIssue(ctx, owner, name, t.Title, t.Body, []string{label})
		}
		if err != nil {
			s.Log.Warn("proposals: opening a split's task", "repo", repo, "proposal", p.ID, "err", err)
			so := ""
			if len(opened) > 0 {
				so = " (opened " + issueRefs(opened) + " so far)"
			}
			return &proposalNote{Problem: strings.Replace(splitOpenFail, "%s", so, 1)}, http.StatusServiceUnavailable
		}
		opened = append(opened, n)
		// Also for one used again: only this exact text is approved, so one
		// somebody changed since is not handed out.
		if err := s.approveOpened(ctx, repo, n, t.Body, login); err != nil {
			s.Log.Warn("proposals: saving a split's task as approved", "repo", repo, "proposal", p.ID, "issue", n, "err", err)
			return &proposalNote{Problem: strings.Replace(splitSaveFail, "%s", "#"+strconv.Itoa(n), 1)}, http.StatusServiceUnavailable
		}
	}
	closeFail := func(what string, err error) (*proposalNote, int) {
		s.Log.Warn("proposals: closing for a split", "repo", repo, "proposal", p.ID, "what", what, "err", err)
		msg := strings.Replace(strings.Replace(splitCloseFail, "%s", issueRefs(opened), 1), "%s", what, 1)
		return &proposalNote{Problem: msg}, http.StatusServiceUnavailable
	}
	pr := "pull request #" + strconv.Itoa(c.ClosePR)
	if err := w.CloseIssue(ctx, owner, name, c.ClosePR); err != nil {
		return closeFail(pr, err)
	}
	task := issueOf(c.Task)
	line := "Split into " + issueRefs(opened) + " in Mergepace, applied by " + pagePauseBy(login) + "; " + pr + " is closed."
	if err := w.AddComment(ctx, owner, name, task, line); err != nil {
		return closeFail(c.Task, err)
	}
	if err := w.CloseIssue(ctx, owner, name, task); err != nil {
		return closeFail(c.Task, err)
	}
	s.decided(ctx, r, repo, p, nil, false)
	return &proposalNote{Saved: "Split " + c.Task + " into " + issueRefs(opened) + " and closed " + pr + "."}, http.StatusOK
}

// dropSplit drops task's split, if one waits, once a person handed the
// task out again (who, accountID), with a What happened line. A failure is
// only logged: the task goes out either way, and its split no longer
// shows once the task isn't set aside.
func (s *Server) dropSplit(ctx context.Context, repo, task, who string, accountID int64) {
	if s.Proposals == nil || s.Proposals.Store == nil {
		return
	}
	dropped, err := s.Proposals.DropSplit(ctx, strings.ToLower(repo), task)
	if err != nil {
		s.Log.Warn("proposals: dropping the split of a task handed out again", "repo", repo, "task", task, "err", err)
		return
	}
	for _, p := range dropped {
		s.addProposalEvent(repo, events.ProposalDropped, who, accountID, p)
	}
}

// skipProposal is POST /r/{owner}/{name}/proposals/{id}/skip: the
// proposal is hidden, and the same change isn't accepted again for 30
// days. The admin check is made again here.
func (s *Server) skipProposal(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.proposalPress(w, r)
	if !ok {
		return
	}
	p, ok := s.pressedProposal(w, r, repo)
	if !ok {
		return
	}
	login, id := s.userID(r)
	by := pagePauseBy(login)
	if _, err := s.Proposals.Skip(r.Context(), strings.ToLower(repo), p.ID, by); err != nil {
		if errors.Is(err, proposals.ErrNotFound) || errors.Is(err, proposals.ErrDecided) {
			s.liveFail(w, r, repo, err.Error(), http.StatusConflict)
			return
		}
		s.Log.Warn("proposals: skipping a proposal", "repo", repo, "proposal", p.ID, "err", err)
		s.liveFail(w, r, repo, "Couldn't skip the proposal just now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	s.Log.Info("proposal skipped", "repo", repo, "proposal", p.ID, "by", by)
	s.addProposalEvent(repo, events.ProposalSkipped, by, id, p)
	saved := "Skipped “" + p.Title + "”. " + proposalSkippedWords
	if p.Change.Kind == proposals.KindSplit {
		saved = "Closed the split of " + p.Change.Task + ". No split of it is proposed again for 30 days."
	}
	s.proposalAnswer(w, r, repo, &proposalNote{Saved: saved}, http.StatusOK)
}

// proposalAnswer answers a press: for an htmx post, the live cards with
// note at the top of Needs you; without script, a problem as text with its
// status, the "Looser:" question as text (it needs the page to confirm),
// else back to the page.
func (s *Server) proposalAnswer(w http.ResponseWriter, r *http.Request, repo string, note *proposalNote, code int) {
	if s.liveHXWith(w, r, repo, "", false, note.on(repo)) {
		return
	}
	switch {
	case note.Problem != "":
		http.Error(w, note.Problem, code)
	case note.Ask != nil:
		http.Error(w, strings.Join(append([]string{"Nothing was saved: this makes a rule looser."}, note.Ask.Lines...), " ")+
			" To use it anyway, press Apply on the repository's page and confirm it there.", http.StatusConflict)
	default:
		http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
	}
}
