package web

import (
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
// locks it, if one does (levelHeld says which locks count). Set here, From
// server, From project X, From organization X, or Locked by ... : the one
// place these words are made for a repository (Agents › How much, Rules),
// the same marker the levels pages draw. "From …" and "Locked by …" link to
// that level's How much tab (repoMarkerOn names another tab).
func repoMarker(repo string, from levels.Ref, lock *levels.Ref) levelMarker {
	return repoMarkerOn(repo, orgTabHowMuch, from, lock)
}

// repoMarkerOn is repoMarker with "From …" and "Locked by …" linking to
// the level's tab (orgTabRules, orgTabHowMuch), where the setting is. The
// server's lock reads "Locked by this server's settings" (projects design,
// "The server's floor"), with no link: the server has no page.
func repoMarkerOn(repo, tab string, from levels.Ref, lock *levels.Ref) levelMarker {
	return repoMarkerAt("", repo, tab, from, lock)
}

// repoMarkerAt is repoMarkerOn with the links built from slug, the
// organization's slug read with the chain (store.StoredChain.Slug; #5505).
// "": the repository's owner has no organization, so its login is the
// address.
func repoMarkerAt(slug, repo, tab string, from levels.Ref, lock *levels.Ref) levelMarker {
	if lock != nil && lock.Kind != levels.Repo {
		m := levelMarker{From: "Locked by " + markerPlace(*lock), Note: heldUnlocker(*lock), Locked: true}
		if lock.Kind == levels.Server {
			m.From = "Locked by this server's settings"
		}
		m.Link = markerLinkAt(slug, repo, *lock, tab)
		return m
	}
	switch from.Kind {
	case levels.Repo:
		return levelMarker{From: levelSetHere}
	case levels.Group, levels.Org:
		return levelMarker{From: "From " + markerPlace(from), Link: markerLinkAt(slug, repo, from, tab)}
	}
	return levelMarker{From: repoFromServer}
}

// repoFromServer marks a repository's value that is the server's.
const repoFromServer = "From server"

// markerPlace names a level in a marker: "server", "organization acme" or
// "project Mobile app".
func markerPlace(l levels.Ref) string {
	switch l.Kind {
	case levels.Org:
		return "organization " + l.Name
	case levels.Group:
		return "project " + l.Name
	}
	return "server"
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
	case l.Kind == levels.Org:
		return orgPageOf(slug, owner) + "/" + workspaceTabPath(tab)
	case l.Kind == levels.Group && projectIDShape(l.ID):
		return orgPageOf(slug, owner) + "/p/" + l.ID + "/" + workspaceTabPath(tab)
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
	if m.Locked {
		text = "🔒 " + text
	}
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
	text := m.From
	if m.Locked {
		text = "🔒 " + text
	}
	return &uiPill{Text: text, Href: m.Link}
}

// rowPill is UIPill on a row that already says its default: nothing for a
// value that simply is the server's (docs/design/simple, "Levels show only
// when they matter").
func (m levelMarker) rowPill() *uiPill {
	if m.From == repoFromServer && !m.Locked {
		return nil
	}
	return m.UIPill()
}

// saysBelowOnlyWhenDifferent leaves "Repositories may set anything" to the
// page's answer card, which says it once: a row says what repositories may
// do only when it differs (a lock or a stricter-only rule).
func (r *levelRow) saysBelowOnlyWhenDifferent() {
	r.BelowOnPage = r.Marker.Below == belowAnything && r.Marker.BelowNote == ""
}

// UIWith is UI with extra HTML under the row's line.
func (r levelRow) UIWith(extra template.HTML) uiRow {
	u := uiRow{Title: r.Title, ID: r.ID, Value: r.Value}
	var line []string
	if r.Hint != "" {
		line = append(line, r.Hint)
	}
	if !r.Elsewhere && !r.BelowOnPage && r.Marker.Below != "" {
		below := "Below this level: " + r.Marker.Below
		if r.Marker.BelowNote != "" {
			below += " (" + r.Marker.BelowNote + ")"
		}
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
	u.Extra = htmlList(r.Lines) + extra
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
