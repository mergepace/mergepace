package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/repoprompt"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Prompt suggestions in the server (docs/design/recovery/README.md, "Other
// uses of the helper"; #162). Once a week per repository, with the token
// report (weeklyHelperRun), the helper reads what each role is told, the
// repository's own rules for agents and how the runs went, all from saved
// data, and may suggest up to two edits. They wait on Rules › Rules for
// agents, each with the text now, the new text and the numbers behind it.
// Apply and Skip post to the section's own address (saveAgentRules), so the
// same admin checks come first; an edit of a rule or a text that is there
// already asks "Looser:" first, as the same edit by hand does. Mergepace
// never applies one itself.

const (
	// promptSuggestJob names the job and its saved rows.
	promptSuggestJob = "prompt suggestions"
	// The section's two actions, and the field that names the suggestion.
	promptApply = "suggest-apply"
	promptSkip  = "suggest-skip"
	promptField = "suggestion"
)

// The words of a press that changes nothing.
const (
	promptGone    = "Nothing was saved: this suggestion was applied or skipped already."
	promptOff     = "Nothing was saved: Mergepace can't keep suggestions on this server, as it has no database yet."
	promptUnread  = "Nothing was saved: couldn't read the suggestions just now. Try again in a minute."
	promptNoRule  = "Nothing was saved: the rule this suggestion is about isn't here any more. Skip it."
	promptNoSkip  = "Couldn't skip the suggestion just now. Try again in a minute."
	promptApplied = "Saved. Agents get the new text from their next request."
)

// promptSuggestRun is one run of the job for repo: it says when it is next
// due.
func (s *Server) promptSuggestRun(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	next, err := s.weeklyHelperRun(ctx, repo, now, helperuse.PromptSuggestions, recovery.PromptInstructions, weeklyAskOf(s.promptFacts, recovery.PromptCase, recovery.CheckPrompts))
	if err == nil {
		learnSource{s}.tryPromptSuggestions(ctx, repo, now)
	}
	return next, err
}

// tryPromptSuggestions tries, under "Try changes and keep what helps", the
// first waiting suggestion that only adds text to what builders are told
// (docs/design/learning/README.md, "Instructions"; #557): the helper reads
// only Mergepace's own facts, so Mergepace starts its trial itself. The
// suggestion stays listed, marked as being tried (promptTried). Any other
// suggestion (one that changes or removes text, a rule, another role's
// text) still waits for an admin's Apply, and so does this one when a trial
// can't start now or the fixed check (repoprompt.Why) gives a reason: it
// names a command, a path that isn't in the repository, or approving,
// merging, permissions or secrets (docs/design/prompts, "Text a model
// writes"; #1080). Its row then shows the reason (promptWaits).
func (l learnSource) tryPromptSuggestions(ctx context.Context, repo string, now time.Time) {
	if l.s.HelperUses.Store == nil {
		return
	}
	list, err := l.s.HelperUses.Waiting(ctx, repo, helperuse.PromptSuggestions)
	if err != nil || len(list) == 0 {
		return
	}
	f, err := l.TextFacts(ctx, repo, runner.RoleBuilder, now)
	if err != nil || !runner.AllowsText(f) {
		return
	}
	tree := keptFiles(l.s.trees(), repo)
	for _, sg := range slices.Backward(list) { // oldest first
		idea, ok := promptIdea(sg, f.Was)
		if !ok || repoprompt.Why(idea.Added, tree) != "" {
			continue
		}
		_, err := l.startTextTrial(ctx, repo, idea, now)
		if errors.Is(err, runner.ErrTriedLately) {
			continue
		}
		if err != nil && !errors.Is(err, runner.ErrTrialOpen) {
			l.s.Log.Warn("prompt suggestions: couldn't start a trial of a suggestion; it waits for an admin", "repo", repo, "suggestion", sg.ID, "err", err)
		}
		return
	}
}

// promptTried is the line of a waiting suggestion whose text the open
// trial t tries: it stays listed, as only a person marks a suggestion
// applied or skipped (helperuse.Person); Apply still saves it, which ends
// the trial.
const promptTried = "Being tried on half the builder starts. The Report shows how it goes under What Mergepace learned; Apply saves it now instead."

// promptWaits is the line of a waiting suggestion that only adds text for
// builders but that the fixed check keeps from being tried by itself.
func promptWaits(why string) string { return "Waits for you: " + why }

// promptIdea is sg as a trial of the builders' text, when it only adds to
// was (their own text now); ok false for anything else.
func promptIdea(sg helperuse.Suggestion, was string) (runner.TextIdea, bool) {
	idea, ok := runner.AddedIdea(sg.Change.Role, was, sg.Change.Text, runner.SourceHelper, sg.ID)
	return idea, ok && sg.Change.Kind == helperuse.KindRoleText
}

// promptFacts reads what the helper may know about repo: the texts and
// rules from the saved settings, and the runs and tasks of the last
// tokenReportWeeks weeks. Settings still loading are an error, so a rule
// that is there is never taken for one that isn't. About is part 2's
// fixed sentences about the code, as agents get them (aboutCodeFor): from
// the kept file list and saved findings only, and none while
// prompts.about_code is off.
func (s *Server) promptFacts(ctx context.Context, repo string, now time.Time) (recovery.PromptFacts, error) {
	rd, _ := s.Usage.(tokenReportReader)
	if rd == nil || s.Settings == nil {
		return recovery.PromptFacts{}, nil
	}
	if !s.settingsReady() {
		return recovery.PromptFacts{}, errors.New("saved settings are still loading")
	}
	to := dayOfUTC(now)
	from := to.AddDate(0, 0, -7*tokenReportWeeks)
	repos := []string{repo}
	runs, err := rd.UsageRuns(ctx, repos, from, to)
	if err != nil {
		return recovery.PromptFacts{}, err
	}
	days, err := rd.UsageDays(ctx, repos, from, to)
	if err != nil {
		return recovery.PromptFacts{}, err
	}
	tasks, err := rd.UsageTasks(ctx, repos, from, to)
	if err != nil {
		return recovery.PromptFacts{}, err
	}
	st, _ := s.Settings.Get(repo)
	told := map[string]string{"builder": s.builderText(ctx, repo), "reviewer": s.reviewerText(ctx, repo),
		"planner": s.plannerText(ctx, repo), "improver": prompts.Improver(repo)}
	f := promptFactsOf(runs, days, tasks, st.AgentRules, told, from)
	if d, ok := todaySnap.kept(s, repo); ok {
		kinds := map[string]int{}
		for _, l := range d.Stuck {
			kinds[string(l.Kind)]++
		}
		f.Stuck = promptCounts(kinds)
	}
	f.About = aboutCodeFor(launcher.Start{Repo: repo, Role: launcher.RoleBuilder}, s.trees(), s.briefFindings, func() bool {
		read := func() (*levelsRead, error) { return s.readLevels(ctx, repo, s.readRepoID(ctx, repo)) }
		return aboutCodeOn(s.Router, repo, s.Settings != nil, read)
	})
	return f, nil
}

// promptFactsOf sums the saved runs and tasks by role and puts each role's
// texts beside them.
func promptFactsOf(runs []store.UsageRun, days []store.UsageDay, tasks []store.UsageTask, blocks []agentrules.Block, told map[string]string, from time.Time) recovery.PromptFacts {
	f := recovery.PromptFacts{Weeks: tokenReportWeeks}
	n, ended, lost := map[string]int{}, map[string]map[string]int{}, map[string]map[string]int{}
	add := func(m map[string]map[string]int, role, kind string, by int) {
		if m[role] == nil {
			m[role] = map[string]int{}
		}
		m[role][kind] += by
	}
	for _, r := range runs {
		role := strings.ToLower(strings.TrimSpace(r.Role))
		n[role]++
		if r.EndReason != "" {
			add(ended, role, r.EndReason, 1)
		}
	}
	for _, d := range days {
		for kind, x := range d.ThrownAway {
			add(lost, strings.ToLower(strings.TrimSpace(d.Role)), kind, int(x))
		}
	}
	for _, t := range tasks {
		if t.Taken.Before(from) {
			continue
		}
		f.Tasks++
		f.SentBack += t.ReviewRounds
		if t.SetAside {
			f.GivenBack++
		}
	}
	own := map[int]bool{} // the blocks that are a role's text, not rules
	for _, role := range recovery.TokenRoles {
		r := recovery.PromptRole{Role: role, Told: told[role], Runs: n[role], Ended: promptCounts(ended[role]), Lost: promptCounts(lost[role])}
		if i := instructionsBlock(blocks, role); i >= 0 {
			own[i], r.Added = true, blocks[i].Text
		}
		f.Roles = append(f.Roles, r)
	}
	for i, b := range blocks {
		if !own[i] {
			f.Rules = append(f.Rules, recovery.PromptRule{Title: b.Title, Text: b.Text})
		}
	}
	return f
}

// promptCounts is m as a list, most first, ties by name.
func promptCounts(m map[string]int) []recovery.PromptCount {
	var out []recovery.PromptCount
	for k, v := range m {
		out = append(out, recovery.PromptCount{Kind: k, N: v})
	}
	slices.SortFunc(out, func(a, b recovery.PromptCount) int {
		if a.N != b.N {
			return b.N - a.N
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return out
}

// promptTitle is the suggestion in one plain sentence.
func promptTitle(sg helperuse.Suggestion) string {
	if sg.Change.Kind == helperuse.KindRule {
		return "Change the rule “" + sg.Change.Title + "”"
	}
	return tokenTitle(sg)
}

// promptEdit is blocks with sg's edit made, the text it replaces ("" for
// none) and the title of the block it changes; ok false when the rule it
// names isn't there (or is there twice, so it isn't known which).
func promptEdit(blocks []agentrules.Block, sg helperuse.Suggestion) (next []agentrules.Block, was, title string, ok bool) {
	next = slices.Clone(blocks)
	c := sg.Change
	switch c.Kind {
	case helperuse.KindRoleText:
		if !slices.Contains(recovery.TokenRoles, c.Role) {
			return nil, "", "", false
		}
		i := instructionsBlock(next, c.Role)
		if i >= 0 {
			was = next[i].Text
		}
		return setRoleBlock(next, i, c.Role, c.Text), was, instructionsTitle(c.Role), true
	case helperuse.KindRule:
		at := -1
		for i, b := range next {
			if b.Title != c.Title {
				continue
			}
			if at >= 0 {
				return nil, "", "", false
			}
			at = i
		}
		if at < 0 {
			return nil, "", "", false
		}
		was = next[at].Text
		next[at].Text = c.Text
		return next, was, c.Title, true
	}
	return nil, "", "", false
}

// fillPromptSuggestions puts repo's waiting suggestions in the section:
// what each changes, the text now and the new one, the numbers behind it,
// and Apply and Skip for an admin. The rules' own viewers see them only.
func (s *Server) fillPromptSuggestions(ctx context.Context, v *agentRulesView, blocks []agentrules.Block) {
	learnSource{s}.fillProposalTries(ctx, v, blocks)
	list := s.helperWaiting(ctx, v.Repo, helperuse.PromptSuggestions)
	if len(list) == 0 {
		return
	}
	v.SuggestedBy = s.tokenBy(ctx, v.Repo)
	trial, open := openTrialOf(ctx, s.levelsStore(), v.Repo)
	tree := keptFiles(s.trees(), v.Repo)
	for _, sg := range list {
		_, was, _, ok := promptEdit(blocks, sg)
		row := uiRow{ID: "suggestion-" + strconv.FormatInt(sg.ID, 10), Title: promptTitle(sg), LineHTML: "Made " + when(sg.Made), Details: tokenNumbers(sg),
			Fold: &uiFold{Summary: "The text now and the new text", Extra: promptTexts(was, sg.Change.Text)}}
		if !ok {
			row.LineHTML, row.Line = "", "The rule it is about isn't here any more."
		} else if idea, adds := promptIdea(sg, was); adds && open && trial.ChangeKey == runner.TextKey(idea.Role, idea.Added) {
			row.LineHTML, row.Line = "", promptTried
		} else if why := repoprompt.Why(idea.Added, tree); adds && why != "" {
			row.LineHTML, row.Line = "", promptWaits(why)
		}
		if v.CanEdit {
			press := func(label, action string) *uiAction {
				return &uiAction{Label: label, Post: v.Post, Target: v.Target, Swap: "outerHTML", Aria: label + ": " + promptTitle(sg),
					Fields: []uiField{{Name: promptField, Value: strconv.FormatInt(sg.ID, 10)}, {Name: "action", Value: action}}}
			}
			row.Also = []*uiAction{press("Skip", promptSkip)}
			if ok {
				row.Action = press("Apply", promptApply)
			}
		}
		v.Suggested = append(v.Suggested, row)
	}
}

// promptTexts is the text now and the new one, both as escaped text.
func promptTexts(was, now string) template.HTML {
	if strings.TrimSpace(was) == "" {
		was = "(nothing yet)"
	}
	return template.HTML(`<p>Now:</p><pre class="outside">` + template.HTMLEscapeString(was) + `</pre><p>New:</p><pre class="outside">` + template.HTMLEscapeString(now) + `</pre>`)
}

// decidePrompt is Apply (apply) or Skip of one waiting suggestion, after
// saveAgentRules' checks. Apply makes the edit under the settings lock on
// the rules as they are then, with the levels' checks and the rules'
// limits; one that replaces a text lists what gets looser first and saves
// only when "Use it" sends those lines back. Only once it is saved is the
// suggestion marked applied.
func (s *Server) decidePrompt(w http.ResponseWriter, r *http.Request, repo string, apply bool, problem func(int, string)) {
	if s.HelperUses.Store == nil {
		problem(http.StatusServiceUnavailable, promptOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	list, err := s.HelperUses.Waiting(ctx, repo, helperuse.PromptSuggestions)
	if err != nil {
		s.Log.Warn("prompt suggestions: reading a suggestion to decide", "repo", repo, "err", err)
		problem(http.StatusServiceUnavailable, promptUnread)
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue(promptField), 10, 64)
	i := slices.IndexFunc(list, func(x helperuse.Suggestion) bool { return x.ID == id })
	if i < 0 {
		problem(http.StatusConflict, promptGone)
		return
	}
	sg := list[i]
	if !apply {
		switch err := s.helperDecided(ctx, r, repo, sg, promptTitle(sg), false); {
		case errors.Is(err, helperuse.ErrDecided):
			problem(http.StatusConflict, promptGone)
		case err != nil:
			problem(http.StatusServiceUnavailable, promptNoSkip)
		default:
			s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) { v.Saved = "Skipped “" + promptTitle(sg) + "”." })
		}
		return
	}
	var gone bool
	var lines []string
	confirm := postedConfirm(r)
	_, _, err = s.updateHeld(ctx, s.heldByOf(r), repo, func(st *settings.Settings) {
		gone, lines = false, nil
		blocks, was, title, ok := promptEdit(st.AgentRules, sg)
		if !ok {
			gone = true
			return
		}
		next := *st
		next.AgentRules = blocks
		var edited []string
		if was != "" {
			edited = []string{title}
		}
		if lines = settings.RulesPageLooser(*st, next, edited, nil); len(lines) > 0 && confirm != looserKey(lines) {
			return
		}
		st.AgentRules = blocks
		st.UpdatedBy, st.UpdatedAt = s.user(r), s.Now().UTC()
	})
	switch {
	case err != nil:
		note, code := instructionsSaveProblem(w, err)
		problem(code, note.Problem)
		return
	case gone:
		problem(http.StatusConflict, promptNoRule)
		return
	case len(lines) > 0 && confirm != looserKey(lines):
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) { v.askPromptLooser(sg, lines) })
		return
	}
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", s.user(r), "change", l)
	}
	if err := s.helperDecided(ctx, r, repo, sg, promptTitle(sg), true); err != nil {
		s.Log.Warn("prompt suggestions: applied, but still waiting", "repo", repo, "suggestion", sg.ID, "err", err)
	}
	s.afterAgentRules(repo)
	s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) { v.Saved = promptApplied })
}

// askPromptLooser shows the "Looser:" question for sg above the suggested
// edits: its Use it is a form of its own, so not inside the rules' form.
func (v *agentRulesView) askPromptLooser(sg helperuse.Suggestion, lines []string) {
	id := strconv.FormatInt(sg.ID, 10)
	i := slices.IndexFunc(v.Suggested, func(r uiRow) bool { return r.ID == "suggestion-"+id })
	if i < 0 || v.Suggested[i].Action == nil {
		return
	}
	use := *v.Suggested[i].Action
	use.Label, use.Aria, use.Primary = "Use it", "Use it: "+promptTitle(sg), true
	use.Fields = append(slices.Clone(use.Fields), uiField{Name: "confirm", Value: looserKey(lines)})
	v.SuggestedLooser = &uiLooser{ID: "suggested-looser", Title: "Nothing is saved yet. This change is looser:", Lines: lines,
		Use: &use, Keep: &uiAction{Label: "Cancel", Href: v.Page + "?open=" + agentRulesJump + "#agent-rules"}}
}
