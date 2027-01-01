package web

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// ruleSentence is one rule line of "What's on now" in one plain sentence
// ("Risky files: 2 reviewer agents"). CantMeet marks a line the team can't
// meet now: it needs a person and nobody else can approve here, or it needs
// 2 or more reviewer agents and only Mergepace's own starts, which count as
// one, can approve (markReviewersShort, #2999). FixHref is where its "Fix
// it" opens; empty: Customize.
type ruleSentence struct {
	Text     string
	CantMeet bool
	FixHref  string
	// then is the line's outcome, for markReviewersShort.
	then mergerule.Outcome
	// name is the rule's own name (mergerule.LineRisky), for soloLines.
	name string
	// Before: the line is about tests not passing, so it is listed with
	// "Always", not under "When tests pass:".
	Before bool
	// Unreadable is the line's first file pattern Mergepace can't read
	// (mergerule.UnreadablePattern, the check the merge decision uses), or
	// "": such a line lets nothing merge, so it is marked "This pattern
	// can't be read: fix it" instead of "Can't be met now" (#1769).
	Unreadable string
	// Line is the line's number on Customize (#line-N), where Unreadable's
	// "fix it" opens: set by markUnreadable.
	Line int
	// rule is the line's 1-based place in the rules it was made from; 0
	// for "Everything else".
	rule int
	// Title and Pill are the line as a row: its plain name and what it
	// asks ("2 reviewer agents"); Text is both in one sentence.
	Title, Pill string
	// Note is one short line under the row, when the rule needs one;
	// Action its one next action (markRiskyReviewers), unless the line
	// can't be met or read, whose fix takes its place.
	Note   string
	Action *uiAction
}

// unreadableOf is the first file pattern of r's touches or only-in lists
// Mergepace can't read, in the order the merge decision checks them, or "".
func unreadableOf(r mergerule.Rule) string {
	for _, set := range [][]string{r.When.Touches, r.When.OnlyIn} {
		for _, g := range set {
			if mergerule.UnreadablePattern(g) {
				return g
			}
		}
	}
	return ""
}

// markUnreadable gives each line of What's on now holding a file pattern
// Mergepace can't read its line number on Customize, where its "fix it"
// opens (#line-N). Customize lists p's rules in order, except that for an
// admin (moved) it first moves the tests line to the top, or adds one
// there (customizeStart): the numbers follow. It only reports: nothing
// about the rules changes, and the rule still lets nothing merge.
func markUnreadable(lines []ruleSentence, p mergerule.Policy, moved bool) {
	tests := -1 // the tests line's place in p, when Customize moves it
	if moved {
		tests = slices.IndexFunc(p.Rules, isTestsLine)
	}
	for i := range lines {
		l := &lines[i]
		if l.Unreadable == "" || l.rule <= 0 {
			continue
		}
		l.Line = l.rule
		if moved && (tests < 0 || l.rule-1 < tests) {
			l.Line++
		}
	}
}

// unreadableNoTests lists p's "Needs no tests" patterns Mergepace can't
// read (the same check as the merge decision, needsnotests.go): such a
// pattern lets no pull request through without tests until it is fixed.
func unreadableNoTests(p mergerule.Policy) []string {
	var out []string
	for _, g := range p.NeedsNoTests {
		if mergerule.UnreadablePattern(g) {
			out = append(out, g)
		}
	}
	return out
}

// reviewersShort reports whether outcome o can't be met now by the
// reviewers r says can approve (reviewersFact): o needs 2 or more reviewer
// agents and only Mergepace's own starts, which count as one, can approve.
// Rules that couldn't be read flag nothing (unknown), as on Setup.
func reviewersShort(r setupcheck.Reviewers, o mergerule.Outcome) bool {
	return r.Read && !r.Other && o.ReviewersNeeded() >= 2
}

// needsReviewers reports whether any of outs needs 2 or more reviewer
// agents, so reviewersFact is read only when it can matter.
func needsReviewers(outs ...mergerule.Outcome) bool {
	return slices.ContainsFunc(outs, func(o mergerule.Outcome) bool { return o.ReviewersNeeded() >= 2 })
}

// markReviewersShort marks the lines of What's on now that need 2 or more
// reviewer agents while only Mergepace's own starts can approve repo's
// pull requests (reviewersFact, the same check as Setup's reviewers row):
// "Can't be met now · Fix it", the fix being Setup's (reviewersFixHref).
// It only reports: nothing about the rules changes.
func (s *Server) markReviewersShort(ctx context.Context, repo string, lines []ruleSentence) {
	outs := make([]mergerule.Outcome, len(lines))
	for i, l := range lines {
		outs[i] = l.then
	}
	if !needsReviewers(outs...) {
		return
	}
	r := s.reviewersFact(ctx, repo)
	for i := range lines {
		if !lines[i].CantMeet && reviewersShort(r, lines[i].then) {
			lines[i].CantMeet, lines[i].FixHref = true, reviewersFixHref(repo)
		}
	}
}

// ruleOutcomeText says what an outcome asks, in the words of the Rules page.
func ruleOutcomeText(o mergerule.Outcome) string {
	switch o.Kind {
	case mergerule.AgentMerges:
		return "merges by itself once tests pass"
	case mergerule.ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("%d reviewer agents", n)
		}
		return "1 reviewer agent"
	case mergerule.People:
		if n := o.PeopleNeeded(); n > 1 {
			return fmt.Sprintf("%d people approve", n)
		}
		return "1 person approves"
	}
	return "nobody merges"
}

// testsGuard reports whether p's first line holds back everything while
// tests aren't passing, which is what the "Always" line says.
func testsGuard(p mergerule.Policy) bool {
	return len(p.Rules) > 0 && isTestsLine(p.Rules[0])
}

// isTestsLine is the line that holds back everything while tests aren't
// passing: first in the rules it is shown once, as "Always", not among the
// lines under "When tests pass:".
func isTestsLine(r mergerule.Rule) bool {
	return r.When.CI == mergerule.NotPassing && r.When.Describe() == "If CI isn't green" && r.Then.Kind == mergerule.Never
}

// ruleSentences lists p's lines, one sentence
// each in order, ending with "Everything else". nobody: nobody but whoever
// opens a pull request can approve here, so a line that needs a person
// can't be met.
func ruleSentences(p mergerule.Policy, nobody bool) []ruleSentence {
	var out []ruleSentence
	add := func(n int, r mergerule.Rule) {
		name, c, o := r.Name, r.When, r.Then
		if name == "" {
			name = plainCond(c)
		}
		out = append(out, ruleSentence{
			Text:       name + ": " + ruleOutcomeText(o),
			Title:      name,
			Pill:       upperFirst(ruleOutcomeText(o)),
			CantMeet:   nobody && o.Kind == mergerule.People,
			then:       o,
			name:       name,
			Before:     c.CI == mergerule.NotPassing,
			Unreadable: unreadableOf(r),
			rule:       n,
		})
	}
	for i, r := range p.Rules {
		if i == 0 && isTestsLine(r) {
			continue // the "Always" line (testsGuard)
		}
		add(i+1, r)
	}
	add(0, mergerule.Rule{Name: "Everything else", Then: p.Default})
	return out
}

// What a decision under the server's built-in rules says about its
// risky-files and security-alert lines (soloRules; ui design, "Rules: who
// can approve").
const (
	soloAgentWhy   = "Risky files and open security alerts need a reviewer agent here, because nobody else can approve pull requests. Once someone can, they'll need 1 person."
	soloPeopleWhy  = "Risky files and open security alerts need 1 person here, because someone besides whoever opened the pull request can approve it."
	soloUnknownWhy = "Risky files and open security alerts need 1 person here for now: who else can approve pull requests can't be read just now. Ask again in a few minutes."
)

// soloRules is policy as one decision uses it (ui design, "Rules: who can
// approve", "Default where nobody else can approve"): while the rules in
// force are the server's built-in ones (serverDefaultRules) and the pull
// request touches risky files or may have a security alert open, it reads
// how many people besides its opener can approve (approversBesides, kept
// approversTTL) and, when that is 0, asks "A reviewer agent" instead of 1
// person on the risky-files and security-alert lines (riskyByReviewerAgent),
// in the repository's set of who.sets too. 1 or more, or a count that
// can't be read, keep 1 person (fail closed). why says which applied; ""
// when the rules aren't the built-in ones or neither line can apply. Saved
// rules, at any level, and rules the server's file writes are never
// changed.
func (s *Server) soloRules(ctx context.Context, repo string, rid repoIDRead, lv *levelsRead, policy mergerule.Policy, f mergerule.Facts, who *prWho) (mergerule.Policy, string) {
	if !policy.Risky(f) && f.Alerts == 0 {
		return policy, ""
	}
	if !s.serverDefaultRules(repo, rid, lv) {
		return policy, ""
	}
	p, ok := riskyByReviewerAgent(policy)
	if !ok {
		return policy, ""
	}
	n, known := s.approversBesides(ctx, repo, who.opener, policy.Reviewers)
	switch {
	case !known:
		return policy, soloUnknownWhy
	case n > 0:
		return policy, soloPeopleWhy
	}
	if last := len(who.sets) - 1; last >= 0 {
		who.sets[last].Policy = p
	}
	return p, soloAgentWhy
}

// alertsHold reports whether nothing but security alerts that can't be read
// (Facts.Alerts below 0: off on the code host, or not shown to Mergepace) holds
// the pull request chain decided as d: every set allows it with the same facts
// and no alert open, and no kind of reviewer waits. It only words why it waits;
// d stays as it is.
func alertsHold(chain []mergerule.Set, d mergerule.Decision, who *prWho) bool {
	if d.Allowed {
		return false
	}
	on, unread := slices.Clone(chain), false
	for i := range on {
		unread = unread || on[i].Facts.Alerts < 0
		on[i].Facts.Alerts = max(on[i].Facts.Alerts, 0)
	}
	if !unread {
		return false
	}
	probe := mergeAnswer{Decision: mergerule.DecideChain(on).Decision}
	kindsHold(&probe, who)
	return probe.Allowed
}

// serverDefaultRules reports whether the merge rules in force for repo are
// the server's built-in ones: its file writes none (config.MergeWritten),
// the repository has none saved (settings.Settings.Merge) and, once
// settings at levels are read (lv), no level sets any, locks them or
// keeps a floor over them. Anything it can't read counts as saved (false),
// so the rules stay as they are.
func (s *Server) serverDefaultRules(repo string, rid repoIDRead, lv *levelsRead) bool {
	if s.Config.MergeWritten {
		return false
	}
	if s.Settings != nil {
		if s.Settings.Base.MergeWritten {
			return false
		}
		st, own, err := s.settingsAt(repo, rid)
		if err != nil || own && st.Merge != nil {
			return false
		}
	}
	if lv != nil {
		r := lv.eff.Get(levels.Merge)
		if r.Set && r.From.Kind != levels.Server || r.LockedBy != nil || len(r.Floors) > 0 || len(r.Kept) > 0 || len(lv.eff.MergeSets) != 1 {
			return false
		}
	}
	return true
}

// riskyByReviewerAgent is p with "A reviewer agent" in place of 1 person on
// its risky-files and security-alert lines, as the built-in rules write
// them (mergerule.Answers.Lines). ok is false, and p as it was, unless both
// lines are there asking 1 person.
func riskyByReviewerAgent(p mergerule.Policy) (mergerule.Policy, bool) {
	person := mergerule.Outcome{Kind: mergerule.People, People: 1}
	rules := slices.Clone(p.Rules)
	risky, alerts := false, false
	for i, r := range rules {
		if r.Then != person {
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
		rules[i].Then = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
	}
	if !risky || !alerts {
		return p, false
	}
	p.Rules = rules
	return p, true
}

// soloLines are the lines of What's on now for p, the rules in force, when
// the built-in rules apply and nobody besides whoever opens a pull request
// can approve: the risky-files and security-alert lines ask a reviewer
// agent, as every decision does (soloRules), so Rules says it too and no
// longer shows "1 person · Can't be met now" for them (#3271). ok is false,
// and the lines stay as they are, for any other rules, or when that can't be
// read (fail closed: 1 person).
func (s *Server) soloLines(ctx context.Context, repo string, p mergerule.Policy) ([]ruleSentence, bool) {
	rid := s.readRepoID(ctx, repo)
	if rid.byID && rid.id == "" {
		return nil, false
	}
	lv, err := s.readLevels(ctx, repo, rid)
	if err != nil || !s.serverDefaultRules(repo, rid, lv) {
		return nil, false
	}
	asked, ok := riskyByReviewerAgent(p)
	if !ok {
		return nil, false
	}
	lines := ruleSentences(asked, true)
	for i := range lines {
		if lines[i].name == mergerule.LineRisky {
			lines[i].Text, lines[i].Note = soloRiskyNext, soloRiskyNext
		}
	}
	return lines, true
}

// soloLine reports whether d was decided by p's risky-files or
// security-alert line.
func soloLine(p mergerule.Policy, d mergerule.Decision) bool {
	if d.Rule <= 0 || d.Rule > len(p.Rules) {
		return false
	}
	n := p.Rules[d.Rule-1].Name
	return n == mergerule.LineRisky || n == mergerule.LineAlerts
}

// rulesModeNames are the mode names the Rules page shows (the Words table
// in docs/design/ui, #3352). Other pages and messages keep settings.ModeName
// until their own pages move.
var rulesModeNames = map[string]string{
	settings.ModeFull:    "Agents take tasks and merge",
	settings.ModeHandOut: "Agents take tasks, people merge",
	settings.ModeWatch:   "Watch only",
}

// rulesModeWords gives v the Rules page's mode names. A nil v stays nil.
func rulesModeWords(v *modeView) *modeView {
	if v == nil {
		return nil
	}
	for _, c := range settings.Modes {
		if v.Name == settings.ModeName(c) {
			v.Name = rulesModeNames[c]
			break
		}
	}
	for i := range v.Choices {
		if n, ok := rulesModeNames[v.Choices[i].Value]; ok {
			v.Choices[i].Name = n
		}
	}
	return v
}

// plainCond names an unnamed rule line in plain words for What's on now:
// no glob shows outside Advanced rules (#4137).
func plainCond(c mergerule.Cond) string {
	var parts []string
	if len(c.Touches) > 0 {
		parts = append(parts, "Changes to "+plainGlobs(c.Touches))
	}
	if len(c.OnlyIn) > 0 {
		parts = append(parts, "Only changes in "+plainGlobs(c.OnlyIn))
	}
	if c.MaxLines > 0 {
		parts = append(parts, "up to "+plural(c.MaxLines, "line", "lines"))
	}
	if c.MaxFiles > 0 {
		parts = append(parts, "up to "+plural(c.MaxFiles, "file", "files"))
	}
	if len(c.Labels) > 0 {
		parts = append(parts, "labelled "+strings.Join(c.Labels, " or "))
	}
	switch c.CI {
	case mergerule.Passing:
		parts = append(parts, "CI is green")
	case mergerule.NotPassing:
		parts = append(parts, "CI isn't green")
	}
	switch c.Alerts {
	case mergerule.NoAlerts:
		parts = append(parts, "no security alerts")
	case mergerule.HasAlerts:
		parts = append(parts, "a security alert is open")
	}
	switch c.OpenedBy {
	case mergerule.ByAgent:
		parts = append(parts, "opened by an agent")
	case mergerule.ByPerson:
		parts = append(parts, "opened by a person")
	}
	if c.OutsidePaths {
		parts = append(parts, "changes outside its task's files")
	}
	if len(parts) == 0 {
		return "Any pull request"
	}
	return upperFirst(strings.Join(parts, ", "))
}

// plainGlobs lists file patterns as folder and file names people read
// ("deploy/, internal/access and 4 more"): at most two, then a count.
func plainGlobs(globs []string) string {
	var names []string
	for _, g := range globs {
		n := plainGlob(g)
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	switch len(names) {
	case 0:
		return "any file"
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	return fmt.Sprintf("%s, %s and %d more", names[0], names[1], len(names)-2)
}

// plainGlob is one pattern as a name: "deploy/**" is "deploy/",
// "**/*.sql" is ".sql files".
func plainGlob(g string) string {
	if g == mergerule.RiskyMarker {
		return "risky files"
	}
	g = strings.TrimPrefix(g, "**/")
	if rest, ok := strings.CutPrefix(g, "*."); ok && !strings.ContainsAny(rest, "*?[/") {
		return "." + rest + " files"
	}
	g = strings.TrimSuffix(g, "**")
	if strings.ContainsAny(g, "*?[]\\") {
		return "files matching a pattern" // never guess a folder from it
	}
	return strings.TrimSpace(g)
}

// row is the line as a row of the shared rows list: its name, what it asks
// as a pill, and, when it can't be met or read, why with the action that
// fixes it (#4137).
func (l ruleSentence) row(repo string) uiRow {
	r := uiRow{Title: l.Title, Line: l.Note, Pill: &uiPill{Text: l.Pill}, Action: l.Action}
	if l.Title == "" {
		r.Title = l.Text
	}
	switch {
	case l.Unreadable != "":
		r.Line = "This pattern can't be read: a file pattern in this rule has a typo."
		r.Pill.Tone = toneWarn
		r.Action = &uiAction{Label: "Fix it", Href: repoPath(repo) + "/merging/rules#line-" + strconv.Itoa(l.Line)}
	case l.CantMeet:
		r.Line = "Can't be met now."
		r.Pill.Tone = toneWarn
		r.Action = &uiAction{Label: "Fix it", Href: cmp.Or(l.FixHref, repoPath(repo)+"/merging/rules")}
	}
	return r
}

// ruleRows are lines as rows; before picks the lines about tests not
// passing or the others.
func ruleRows(repo string, lines []ruleSentence, before bool) []uiRow {
	var rows []uiRow
	for _, l := range lines {
		if l.Before == before {
			rows = append(rows, l.row(repo))
		}
	}
	return rows
}

// Rows are What's on now's lines as rows, the ones about tests not passing
// (before) or the rest.
func (a *answersView) Rows(before bool) []uiRow {
	rows := ruleRows(a.Repo, a.Lines, before)
	for i := range rows {
		rows[i] = withMarker(rows[i], a.Marker)
	}
	return rows
}

// SavedRows are the saved rules shown while the rest is read, as rows.
func (f *mergeForm) SavedRows(before bool) []uiRow { return ruleRows(f.Repo, f.SavedLines, before) }

// reviewInOnceGreen says whether a head whose tests are still running (ciState
// pending) has the review its rules ask for: decided again with every set's
// tests passing, it would be allowed, or wait only for agent checks (#5805).
// A head whose tests aren't running, or that is allowed already, is false:
// reviewIsIn tells those.
func reviewInOnceGreen(chain []mergerule.Set, cd mergerule.ChainDecision, ciState string) bool {
	if ciState != github.ChecksPending || cd.Allowed {
		return false
	}
	green := make([]mergerule.Set, len(chain))
	for i, s := range chain {
		s.Facts.CI, s.Facts.CIState = mergerule.Passing, github.ChecksPassing
		green[i] = s
	}
	g := mergerule.DecideChain(green)
	return g.Allowed || g.ChecksOnly
}
