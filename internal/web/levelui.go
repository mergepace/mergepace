package web

import (
	"context"
	"html/template"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
)

// The level pages' rows and answers, as the shared pieces (components.go,
// #4194): templates draw them with "row", "notice", "saved" and "looser",
// with no markup of their own.

// levelSavedPrefix starts a result line that says what a save changed.
const levelSavedPrefix = "Saved: "

// levelCardID is what the answer to a post on a tab replaces: the tab's card.
func levelCardID(tab string) string {
	if tab == orgTabHowMuch {
		return "#how-much"
	}
	return "#rules"
}

// SavedUI is "Saved: X → Y" with Undo, nil when the result isn't a plain
// save.
func (r *levelResult) SavedUI() *uiSaved {
	if r == nil || r.Ask != nil || r.Problem != "" || !strings.HasPrefix(r.Saved, levelSavedPrefix) {
		return nil
	}
	return &uiSaved{What: strings.TrimPrefix(r.Saved, levelSavedPrefix), Undo: r.undo()}
}

// NoticeUI is what a result says that isn't a plain save: why nothing was
// saved, that nothing changed, or that something was restored. Nil when
// there is nothing to say.
func (r *levelResult) NoticeUI() *uiNotice {
	switch {
	case r == nil || r.Ask != nil:
		return nil
	case r.Problem != "":
		return &uiNotice{Tone: toneBad, Text: r.Problem}
	case r.Saved != "" && !strings.HasPrefix(r.Saved, levelSavedPrefix):
		n := &uiNotice{Text: r.Saved, Action: r.undo()}
		if r.Saved != levelUnchanged {
			n.Tone = toneOK
		}
		return n
	}
	return nil
}

// undo is Undo's button: it posts the fields that put back what was there.
func (r *levelResult) undo() *uiAction {
	if len(r.Undo) == 0 {
		return nil
	}
	a := &uiAction{Label: "Undo", Post: r.Post, Target: r.Target}
	for _, f := range r.Undo {
		a.Fields = append(a.Fields, uiField{Name: f.Name, Value: f.Value})
	}
	return a
}

// LooserUI is the question asked before a change: its lines, then Use it
// and Keep. Nil when nothing is asked.
func (r *levelResult) LooserUI() *uiLooser {
	if r == nil || r.Ask == nil {
		return nil
	}
	a := r.Ask
	use := &uiAction{Label: a.Button, Post: r.Post, Primary: true, Target: r.Target}
	for _, f := range a.Fields {
		use.Fields = append(use.Fields, uiField{Name: f.Name, Value: f.Value})
	}
	if len(r.Ranges) > 0 {
		use.Include = "#level-ranges"
	}
	lines := a.Lines
	if a.Moved {
		lines = append([]string{"Something changed since this question was shown. Here it is again, as it is now."}, lines...)
	}
	title := ""
	if !a.Looser {
		title = "Nothing is saved yet:" // a lock's confirmation
	}
	return &uiLooser{ID: "level-ask", Title: title, Lines: lines, Use: use, Keep: &uiAction{Label: a.Keep, Href: r.Page}}
}

// UI is the value as one row: its title and hint, the value in bold, where
// it comes from as a pill and, for the level's admins, Change. Extra is
// drawn under the row's line (the Change panel).
func (r levelRow) UI() uiRow { return r.UIWith("") }

// repoMarker is the marker of a value on a repository's own page, from where
// its value in force comes from (a zero Ref: the server) and the level that
// locks it, if one does (levelHeld says which locks count): "Changed here",
// "Set by the workspace" (or "Fixed on this server") with who can change it,
// and nothing for a value that is simply the workspace's (docs/design/workspace,
// "Screens"; #234). The one place these words are made for a repository.
// "Set by the workspace" links to the workspace's Team tab (repoMarkerOn names
// another tab).
func repoMarker(repo string, from levels.Ref, lock *levels.Ref) levelMarker {
	return repoMarkerOn(repo, orgTabHowMuch, from, lock)
}

// repoMarkerOn is repoMarker with its link to the workspace's tab
// (orgTabRules, orgTabHowMuch), where the setting is. The server's has none:
// the server has no page.
func repoMarkerOn(repo, tab string, from levels.Ref, lock *levels.Ref) levelMarker {
	return repoMarkerAt("", repo, tab, from, lock)
}

// repoMarkerAt is repoMarkerOn with the links built from slug, the
// workspace's slug read with the chain (store.StoredChain.Slug; #5505).
// "": the repository's owner is in no workspace, so its login is the
// address.
func repoMarkerAt(slug, repo, tab string, from levels.Ref, lock *levels.Ref) levelMarker {
	if lock != nil && lock.Kind != levels.Repo {
		if lock.Kind != levels.Org && lock.Kind != levels.Group {
			return levelMarker{From: levelLockedServer, Note: levelServerNote, Locked: true}
		}
		return levelMarker{From: levelSetByWorkspace, Note: levelWorkspaceNote, Locked: true, Link: markerLinkAt(slug, repo, *lock, tab)}
	}
	if from.Kind == levels.Repo {
		return levelMarker{From: levelChangedHere}
	}
	return levelMarker{}
}

// markerPlace names a level in a sentence on a repository's page: "this
// server", "the workspace" or, for rules for agents copied from one, "project
// Mobile app".
func markerPlace(l levels.Ref) string {
	switch l.Kind {
	case levels.Org:
		return "the workspace"
	case levels.Group:
		return "project " + l.Name
	}
	return "this server"
}

// markerLinkOn is the tab of the level l, for repo ("" for the server: it
// has no page).
func markerLinkOn(repo string, l levels.Ref, tab string) string {
	return markerLinkAt("", repo, l, tab)
}

// markerLinkAt is markerLinkOn built from the organization's slug (""
// when its owner has no organization: the owner's login is the address).
func markerLinkAt(slug, repo string, l levels.Ref, tab string) string {
	owner, _, _ := strings.Cut(repo, "/")
	switch {
	case owner == "":
	case l.Kind == levels.Org, l.Kind == levels.Group:
		// A project holds no settings (#656): the workspace's page does.
		return orgPageOf(slug, owner) + "/" + workspaceTabPath(tab)
	}
	return ""
}

// withMarker is r with m, where its value comes from, after its line: the
// level linked to its tab when it has a page (#5087).
func withMarker(r uiRow, m *levelMarker) uiRow {
	if m == nil || m.From == "" {
		return r
	}
	var line template.HTML
	if r.Line != "" {
		line = cellText(r.Line + " · ")
	}
	text := m.From
	if m.Link != "" {
		line += cellLink(m.Link, text, false)
	} else {
		line += cellText(text)
	}
	r.LineHTML, r.Line = line, ""
	return r
}

// UIPill is the marker as a pill, linked when it names a level with a page.
func (m levelMarker) UIPill() *uiPill {
	if m.From == "" {
		return nil
	}
	return &uiPill{Text: m.From, Href: m.Link}
}

// LockNow answers "Can repositories change this?" in a word or two, beside
// the closed question.
func (r levelRow) LockNow() string {
	switch r.Marker.Below {
	case belowAnything:
		return "Yes"
	case belowStricter:
		return "Only stricter"
	}
	return "No"
}

// changedRepo is a repository that changed one of the workspace's values,
// and the address of its control there.
type changedRepo struct{ Name, Href string }

// changedIn is, by setting, which of repos (the ones the viewer can see here)
// changed the workspace's value. It names no other repository, so the count
// tells nobody of one they can't see. A usage budget is left out: budgets add
// up, so a repository's own changes nothing here. Nil when it can't be read:
// the page then says nothing rather than something wrong.
func (s *Server) changedIn(ctx context.Context, c *levelCall, repos []string) map[levels.Setting][]changedRepo {
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	st, ok := db.(interface {
		ChangedBelow(ctx context.Context, level levels.Ref) (map[levels.Setting][]string, error)
	})
	if !ok || len(repos) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, recentChangesWait)
	defer cancel()
	all, err := st.ChangedBelow(ctx, c.ref)
	if err != nil {
		s.Log.Warn("workspace page: couldn't read which repositories changed a value", "owner", c.target.Owner, "err", err)
		return nil
	}
	seen := make(map[string]string, len(repos))
	for _, repo := range repos {
		seen[strings.ToLower(repo)] = repo
	}
	out := map[levels.Setting][]changedRepo{}
	for set, names := range all {
		if set == levels.UsageBudgets {
			continue
		}
		for _, name := range names {
			if repo, ok := seen[strings.ToLower(name)]; ok {
				out[set] = append(out[set], changedRepo{Name: repo, Href: controlLink(repo, set)})
			}
		}
	}
	return out
}

// controlLink is the address of setting's control on repo's Rules or Team.
func controlLink(repo string, set levels.Setting) string {
	rules, team := repoPath(repo)+"/rules", repoPath(repo)+"/team"
	switch set {
	case levels.Merge:
		return rules + "?open=answers#answers"
	case levels.Mode:
		return rules + "?open=recent#mode"
	case levels.StopAfterBreak, levels.FreshBase, levels.AutoRevert:
		return rules + "?open=approvers#row-merge-brake"
	case levels.ApprovalCarriesOver:
		return rules + "?open=approvers#row-approval-carry"
	case levels.Reviewers:
		return rules + "?open=approvers#row-approvers"
	case levels.RiskyFiles, levels.RerunFailedOnMain, levels.SuggestionsApply:
		return rules + "?open=" + moreJump + "#customize-fold"
	case levels.Train, levels.TrainSize, levels.TrainsAtOnce:
		return rules + "?open=" + moreJump + "#more-train"
	case levels.RecoveryMode, levels.RecoveryHelper, levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks:
		return rules + "#stuck-work"
	case levels.Agents:
		return team + "#how-many"
	case levels.StartBudget, levels.ReviewParallel:
		return team + "?usage=custom#usage-more"
	case levels.QuietHours:
		return team + "#work-hours"
	}
	if key := limitKeyOf(set); key != "" {
		return team + "?limit=" + key + "#more-limits"
	}
	return rules
}

// limitKeyOf is set's row in Team's More limits, "" when it has none.
func limitKeyOf(set levels.Setting) string {
	switch set {
	case levels.MaxPerHour:
		return limitMerges
	case levels.ClaimMinutes:
		return limitClaim
	case levels.RunMinutes:
		return limitRun
	case levels.ReviewRounds:
		return limitRounds
	}
	if d, ok := limitFormDefByLevel(set); ok {
		return d.Key
	}
	return ""
}

// repoDiffers is the one line at the top of a repository's Rules or Team:
// "This repository changes 2 workspace defaults:" and a link to the control of
// each, from the settings of that page (docs/design/workspace, "Screens").
type repoDiffers struct {
	Text  string
	Links []levelCrumb
}

// repoDiffersOf are the workspace defaults of sets that repo changes; nil
// when it changes none, or its settings can't be read.
func (s *Server) repoDiffersOf(ctx context.Context, repo string, sets []levels.Setting) *repoDiffers {
	if !s.levelsOn(ctx) {
		return nil
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return nil
	}
	var out repoDiffers
	for _, set := range sets {
		if r := lv.eff.Get(set); r.From.Kind == levels.Repo && r.LockedBy == nil {
			title, _ := orgRowTitle(set)
			out.Links = append(out.Links, levelCrumb{Text: title, Link: controlLink(repo, set)})
		}
	}
	if len(out.Links) == 0 {
		return nil
	}
	out.Text = "This repository changes " + plural(len(out.Links), "workspace default", "workspace defaults") + ":"
	return &out
}

// Line is the summary as one line of text and links, each piece escaped.
func (d *repoDiffers) Line() template.HTML {
	out := cellText(d.Text + " ")
	for i, l := range d.Links {
		if i > 0 {
			out += cellText(" · ")
		}
		out += cellLink(l.Link, l.Text, false)
	}
	return out
}

// rulesSettings and teamSettings are the settings of the workspace's Rules
// and Team that a repository can change; budgets add up instead.
func rulesSettings() (out []levels.Setting) {
	for _, x := range orgRuleSettings {
		out = append(out, x.setting)
	}
	return out
}

func teamSettings() (out []levels.Setting) {
	for _, x := range orgHowMuchSettings {
		if x.setting != levels.UsageBudgets {
			out = append(out, x.setting)
		}
	}
	return out
}

// changedFold is "Changed in 3 repositories", folded over a link to the
// control in each (docs/design/workspace, "Screens"); nil for none.
func changedFold(repos []changedRepo) *uiFold {
	if len(repos) == 0 {
		return nil
	}
	var links template.HTML
	for _, r := range repos {
		links += "<li>" + cellLink(r.Href, r.Name, false) + "</li>"
	}
	return &uiFold{Summary: "Changed in " + plural(len(repos), "repository", "repositories"), Extra: `<ul class="list">` + links + "</ul>"}
}

// UIWith is UI with extra HTML under the row's line.
func (r levelRow) UIWith(extra template.HTML) uiRow {
	u := uiRow{Title: r.Title, ID: r.ID, Value: r.Value}
	var line []string
	if r.Hint != "" {
		line = append(line, r.Hint)
	}
	if below := r.Marker.Below; !r.Elsewhere && below != "" && below != belowAnything && !r.Marker.Locked {
		line = append(line, below)
	}
	if r.Marker.Note != "" {
		line = append(line, r.Marker.Note)
	}
	u.Line = strings.Join(line, " · ")
	if !r.Elsewhere {
		u.Pill = r.Marker.UIPill()
	}
	if r.Change != "" && !r.Open {
		u.Action = &uiAction{Label: "Change", Href: r.Change, Aria: "Change: " + r.Title}
	}
	u.Extra, u.Fold = htmlList(r.Lines)+extra, changedFold(r.Changed)
	return u
}

// StepRows are the row's numbers, each a row with its stepper.
func (r levelRow) StepRows() []uiRow {
	var out []uiRow
	for _, s := range r.Steppers {
		s := s
		out = append(out, uiRow{Title: s.Label, Stepper: &s})
	}
	return out
}

// LockChoices is the lock question's answers as choice cards.
func (r levelRow) LockChoices() *uiChoices {
	c := &uiChoices{Name: "lock", Label: r.LockQ}
	for _, l := range r.Locks {
		c.Items = append(c.Items, uiChoice{Value: l.Value, Title: l.Title, Line: l.Text, On: l.On})
	}
	return c
}

// ValueChoices is the value's own answers as choice cards, each saved as
// soon as it is picked.
func (r levelRow) ValueChoices() *uiChoices {
	c := &uiChoices{Name: "value", Label: r.Title + " for every repository here"}
	for _, l := range r.Choices {
		c.Items = append(c.Items, uiChoice{Value: l.Value, Title: l.Title, Line: l.Text, On: l.On})
	}
	return c
}

// Rows are the recent changes as rows: who and what, the change and
// when, with Restore where it can be.
func (c *recentChanges) Rows(post string) []uiRow {
	var out []uiRow
	for _, ch := range c.List {
		row := uiRow{Title: ch.What + ": " + ch.Change, LineHTML: cells(cellText(ch.Who+" · "), when(ch.At))}
		if ch.Restore != "" {
			row.Action = &uiAction{Label: ch.Restore, Post: post, Plain: true, Aria: ch.Restore + ": " + ch.What,
				Fields: []uiField{{Name: "setting", Value: ch.Setting}, {Name: "act", Value: "restore"}, {Name: "v", Value: strconv.FormatInt(ch.Version, 10)}}}
		}
		out = append(out, row)
	}
	return out
}

// UseParentUI takes the value back to the level above's, nil when it
// can't be.
func (r levelRow) UseParentUI() *uiAction {
	if !r.UseParent {
		return nil
	}
	return &uiAction{Label: r.UseParentText, Post: r.Post, Target: r.Card,
		Fields: []uiField{{Name: "setting", Value: r.Setting}, {Name: "act", Value: "use_server"}, {Name: "v", Value: strconv.FormatInt(r.Version, 10)}}}
}

// UI is the sentence the page says instead of, or beside, its controls,
// with its one next action.
func (st *levelState) UI() *uiNotice {
	n := &uiNotice{Text: st.Text}
	if st.Link != "" {
		n.Action = &uiAction{Label: st.LinkText, Href: st.Link}
	}
	return n
}

// Rows are the rules of "Try it" as rows: each title with its value and
// where the value comes from.
func (t *levelTry) Rows() []uiRow {
	var out []uiRow
	for _, l := range t.Lines {
		out = append(out, uiRow{Title: l.Title, Value: l.Value, Pill: &uiPill{Text: l.From}, Extra: htmlList(l.Lines)})
	}
	return out
}

// Row is a deleted project with the button that takes the delete back.
func (d projDeleted) Row(post string) uiRow {
	return uiRow{Title: d.Name, Action: &uiAction{Label: "Undo the delete", Post: post, Target: "#projects",
		Aria: "Undo the delete of project " + d.Name, Fields: []uiField{{Name: "act", Value: "undo-preview"}, {Name: "project", Value: d.ID}}}}
}

// rowWith is a row with a title and HTML under it (a form the page draws).
func rowWith(title string, extra template.HTML) uiRow { return uiRow{Title: title, Extra: extra} }

// duo hands two values to a template that takes one (partial).
func duo(a, b any) [2]any { return [2]any{a, b} }
