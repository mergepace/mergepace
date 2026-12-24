package web

import (
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/usage"
)

// The usage card's choices, rows and answers, as the shared pieces
// (components.go, #4194): templates draw them with "choices", "row",
// "notice", "saved" and "looser", with no markup of their own.

// PresetChoices are the sizes as choice cards, then Custom (never picked
// here: its numbers are the rows below).
func (u usageView) PresetChoices() *uiChoices {
	c := &uiChoices{Name: "preset", Label: "Size"}
	for _, ch := range u.Choices {
		c.Items = append(c.Items, uiChoice{Value: ch.Key, Title: ch.Name, Line: ch.Line, On: ch.On, Disabled: !u.CanEdit})
	}
	c.Items = append(c.Items, uiChoice{Value: "custom", Title: "Custom", Line: "Your own numbers below", On: u.Custom, Disabled: true})
	return c
}

// RowsUI are the numbers under the sizes: each with where it comes from and
// its default, and a stepper for the repository's admins.
func (u usageView) RowsUI() []uiRow {
	var out []uiRow
	for _, r := range u.Rows {
		row := uiRow{ID: "usage-row-" + r.Key, Title: r.Name, Line: "default " + strconv.Itoa(r.Default), Pill: r.Marker.UIPill()}
		if r.Locked != "" {
			// A lock from above: the value is text, with who can unlock.
			row.Line += " · " + r.Marker.Note
		}
		switch {
		case u.CanEdit && r.Locked == "":
			st := u.Stepper(r)
			row.Stepper = &st
		default:
			row.Value = strconv.Itoa(r.Value)
		}
		if r.Kept != "" {
			row.Note = &uiNotice{Text: r.Kept}
			if u.CanEdit {
				row.Note.Action = u.forget("Use the locked value and forget mine", r.Key)
			}
		}
		if r.UseText != "" && u.CanEdit {
			row.Also = append(row.Also, u.forget(r.UseText, r.Key))
		}
		out = append(out, row)
	}
	return out
}

// forget is the button that removes the repository's own value of a row
// (the existing post, with forget=<row>): the value above it applies.
func (u usageView) forget(label, key string) *uiAction {
	return &uiAction{Label: label, Post: "/r/" + u.Repo + "/agents/usage", Target: usageTarget,
		Fields: []uiField{{Name: "v", Value: u.Version}, {Name: "back", Value: u.Back}, {Name: "forget", Value: key}}}
}

// budgetURL is where the usage budget's buttons post.
func budgetURL(repo string) string { return "/r/" + repo + "/agents/budget" }

// spec is the fields that save s again: the budget, or remove it.
func (s budgetSpec) fields() []uiField {
	if s.None {
		return []uiField{{Name: "act", Value: "remove"}}
	}
	each, reached := "day", "hold"
	if s.Week {
		each = "week"
	}
	if s.Notify {
		reached = "notify"
	}
	return []uiField{{Name: "act", Value: "save"}, {Name: "amount", Value: strconv.FormatInt(s.Amount, 10)}, {Name: "each", Value: each}, {Name: "reached", Value: reached}}
}

// SavedUI is "Saved: Usage budget X → Y" with Undo, nil when nothing was
// saved.
func (v *usageBudgetView) SavedUI() *uiSaved {
	r := v.Res
	if r == nil || !r.Saved || r.Unchanged {
		return nil
	}
	sv := &uiSaved{What: "Usage budget " + r.From + " → " + r.To}
	if v.CanEdit {
		sv.Undo = &uiAction{Label: "Undo", Post: budgetURL(v.Repo), Target: usageTarget,
			Fields: append([]uiField{{Name: "v", Value: strconv.FormatInt(r.Version, 10)}}, r.Undo.fields()...)}
	}
	return sv
}

// NoticeUI is what the budget says when nothing was saved: it was already
// set that way, it changed while the form was open, or a problem.
func (v *usageBudgetView) NoticeUI() *uiNotice {
	r := v.Res
	switch {
	case r == nil:
		return nil
	case r.Saved && r.Unchanged:
		return &uiNotice{Text: "Nothing changed: it was already set that way."}
	case r.Stale:
		return &uiNotice{Tone: toneWarn, Text: "Nothing was saved: the budget changed while you were looking. The form now shows what is in force; choose again."}
	case r.Problem != "":
		return &uiNotice{Tone: toneBad, Text: r.Problem}
	}
	return nil
}

// LooserUI is the question before a budget that lets agents do more.
func (v *usageBudgetView) LooserUI() *uiLooser {
	if v.Res == nil || v.Res.Ask == nil {
		return nil
	}
	a := v.Res.Ask
	fields := append([]uiField{{Name: "v", Value: strconv.FormatInt(v.Version, 10)}}, a.Spec.fields()...)
	if a.Remove {
		fields = []uiField{{Name: "v", Value: strconv.FormatInt(v.Version, 10)}, {Name: "act", Value: "remove"}}
	}
	fields = append(fields, uiField{Name: "confirm", Value: a.Key})
	return &uiLooser{ID: "budget-looser", Lines: a.Lines,
		Use:  &uiAction{Label: "Use it", Post: budgetURL(v.Repo), Primary: true, Target: usageTarget, Fields: fields},
		Keep: &uiAction{Label: a.Keep, Href: "/r/" + v.Repo + "/agents#budget", Get: "/r/" + v.Repo + "/agents", Target: usageTarget}}
}

// limitsPostURL is where the limits fold's buttons post.
func (v *limitsView) limitsPostURL() string { return "/r/" + v.Repo + "/" + limitsPost }

// SavedUI is "Saved: X from → to" with Undo, nil when nothing was saved.
func (v *limitsView) SavedUI() *uiSaved {
	r := v.Res
	if r == nil || !r.Saved || r.Unchanged {
		return nil
	}
	if len(r.Lines) > 0 {
		return &uiSaved{What: strings.Join(r.Lines, "; ")}
	}
	sv := &uiSaved{What: r.Name + " " + r.From + " → " + r.To}
	if v.CanEdit {
		fields := limitFields(r.Version, r.Undo, r.Key, r.FromN, "")
		sv.Undo = &uiAction{Label: "Undo", Post: v.limitsPostURL(), Target: usageTarget, Fields: fields}
	}
	return sv
}

// limitFields is a limit form's hidden fields: the version read, then
// either extra (several limits at once) or key set to n, then confirm.
func limitFields(version string, extra []stepperField, key string, n int, confirm string) []uiField {
	fields := []uiField{{Name: "v", Value: version}}
	if len(extra) > 0 {
		for _, f := range extra {
			fields = append(fields, uiField{Name: f.Name, Value: f.Value})
		}
	} else {
		fields = append(fields, uiField{Name: key, Value: strconv.Itoa(n)})
	}
	return append(fields, uiField{Name: "confirm", Value: confirm})
}

// NoticeUI is what the fold says when nothing was saved, or when its
// values can't be read.
func (v *limitsView) NoticeUI() *uiNotice {
	r := v.Res
	switch {
	case r != nil && r.Saved && r.Unchanged:
		return &uiNotice{Text: "Nothing changed: it was already set that way."}
	case r != nil && r.Stale:
		return &uiNotice{Tone: toneWarn, Text: "Nothing was saved: a limit changed while you were looking. The numbers now show what is in force; choose again."}
	case r != nil && r.Problem != "":
		return &uiNotice{Tone: toneBad, Text: r.Problem}
	case v.Unknown != "":
		return &uiNotice{Tone: toneBad, Text: v.Unknown}
	}
	return nil
}

// LooserUI is the question before a limit that lets agents do more.
func (v *limitsView) LooserUI() *uiLooser {
	if v.Res == nil || v.Res.Ask == nil {
		return nil
	}
	a := v.Res.Ask
	confirm := a.Confirm
	if confirm == "" {
		confirm = "1"
	}
	fields := limitFields(a.Version, a.Extra, a.Key, a.Value, confirm)
	at := "#more-limits"
	if v.Res.Hours {
		at = "#work-hours"
	}
	return &uiLooser{ID: "limits-looser", Lines: a.Lines,
		Use:  &uiAction{Label: "Use it", Post: v.limitsPostURL(), Primary: true, Target: usageTarget, Fields: fields},
		Keep: &uiAction{Label: a.Keep, Href: "/r/" + v.Repo + "/agents" + at, Get: "/r/" + v.Repo + "/agents", Target: usageTarget}}
}

// RowUI is one limit as a row: its name, where it comes from and its
// default, then a stepper, or its value in words when it can't be changed
// here.
func (v *limitsView) RowUI(r limitRow) uiRow { return v.RowUIWith(r, "") }

// RowUIWith is RowUI with HTML under the row's line (a small form).
func (v *limitsView) RowUIWith(r limitRow, extra template.HTML) uiRow {
	if r.Hint != "" {
		extra += template.HTML(`<p class="hint">` + template.HTMLEscapeString(r.Hint) + `</p>`)
	}
	row := uiRow{ID: "limit-" + r.Key, Title: r.Name, Line: "default " + r.Default, Pill: r.Marker.UIPill(), Extra: extra}
	switch {
	case r.Edit && r.Form != nil:
		row.Line += " · " + r.Text
	case r.Edit:
		st := v.Stepper(r)
		row.Stepper = &st
	default:
		row.Value = r.Text
		if r.Locked != "" {
			row.Line += " · " + r.Marker.Note
		}
		if r.Note != "" {
			row.Line += " · " + r.Note
		}
	}
	if v.CanEdit {
		if r.UseText != "" {
			row.Also = append(row.Also, v.forget(r.UseText, r))
		}
		if r.Kept != "" {
			row.Note = &uiNotice{Text: r.Kept, Action: v.forget("Use the locked value and forget mine", r)}
		}
	} else if r.Kept != "" {
		row.Note = &uiNotice{Text: r.Kept}
	}
	return row
}

// forget is the button that removes the repository's own value of a limit
// (the existing post): the value above applies.
func (v *limitsView) forget(label string, r limitRow) *uiAction {
	fields := []uiField{{Name: "v", Value: v.Version}, {Name: r.Key, Value: strconv.Itoa(r.Value)}, {Name: unsetField, Value: "1"}}
	if r.Key == limitQuiet {
		fields = []uiField{{Name: "v", Value: v.Version}, {Name: limitQuiet, Value: quietRemove}}
	}
	if _, ok := limitFormDefByKey(r.Key); ok {
		fields = []uiField{{Name: "v", Value: v.Version}, {Name: limitField, Value: r.Key}, {Name: unsetField, Value: "1"}}
	}
	return &uiAction{Label: label, Post: v.limitsPostURL(), Target: usageTarget, Fields: fields}
}

// Editing: the fold has controls to change and a form to save them with.
func (v *limitsView) Editing() bool {
	return v.CanEdit && slices.ContainsFunc(v.Rows, func(r limitRow) bool { return r.Edit })
}

// PostURL is where the form posts.
func (v *limitsView) PostURL() string { return v.limitsPostURL() }

// SaveBarUI is the one Save and Discard under the fold's controls, nil when
// there is nothing to change.
func (v *limitsView) SaveBarUI() *uiSaveBar {
	if !v.Editing() {
		return nil
	}
	return &uiSaveBar{ID: "limits-save-bar",
		Save:    &uiAction{Label: "Save", Form: limitsFormID},
		Discard: &uiAction{Label: "Discard", Href: "/r/" + v.Repo + "/agents#more-limits", Get: "/r/" + v.Repo + "/agents", Target: usageTarget},
		Hint:    "Saves every limit here together. Discard puts them back as saved."}
}

// levelUsage is How much's usage part on an organization's or a project's
// page: one line over the repositories below, and their budgets.
type levelUsage struct {
	// Text is "About 9.1M tokens from 52 of 60 runs, in 2 of 3 repositories."
	Text string
	// Fix is where usage reports are set up, "" when some are reported.
	Fix string
	// Budget is the budgets that apply with how much of each is used; nil
	// with none.
	Budget *budgetBlock
}

// levelUsageText is the usage line over repos (the last 7 days, as every
// screen counts them): the amount, "from N of M runs" and how many
// repositories reported. ok is false when the usage couldn't be read.
func levelUsageText(repos []string, by map[string]orgRepoUsage, ok bool) (text string, reported bool) {
	if !ok {
		return "Usage couldn't be read just now. Reload in a minute.", true
	}
	total := orgUsageTotal(repos, by, ok)
	var cover usage.Coverage
	n := 0
	for _, r := range repos {
		u := by[strings.ToLower(r)]
		c := u.coverage()
		cover.Add(c.Ran, c.Unknown)
		if u.reported {
			n++
		}
	}
	if n == 0 {
		return "No agent has reported usage in the last 7 days.", false
	}
	text = upperFirst(total.Total) + " tokens"
	if cover.Runs() > 0 {
		text += " " + cover.From()
	}
	return text + ", in " + strconv.Itoa(n) + " of " + plural(len(repos), "repository", "repositories") + ".", true
}

// levelUsageOf is the usage part for the level c is: read from the saved
// usage of repos (nothing from the code host), with the budgets as the
// first repository's Team tab shows them, minus that repository's own. The
// caller has checked that the person may see the usage.
func (s *Server) levelUsageOf(r *http.Request, repos []string) *levelUsage {
	if len(repos) == 0 {
		return nil
	}
	ctx := keptIDsOnly(r.Context())
	shown := repos[:min(len(repos), levelCoverageMax)]
	out := &levelUsage{}
	if rd := s.orgUsageReader(); rd == nil {
		out.Text = "Usage needs a database. Whoever runs this server sets DATABASE_URL."
	} else {
		by, ok := s.orgUsageOf(ctx, rd, shown)
		var reported bool
		out.Text, reported = levelUsageText(shown, by, ok)
		if !reported {
			out.Fix = repoPath(shown[0]) + "/setup#setup-usage_report"
		}
	}
	v := s.budgetViewerFor(r, shown[0])
	v.usage = true
	b := s.budgetBlockFor(ctx, shown[0], v)
	if b.None {
		return out
	}
	// The repository's own budget and its run state belong to its page.
	lines := b.Lines[:0]
	for _, l := range b.Lines {
		if !l.Mine {
			l.Mine = true
			lines = append(lines, l)
		}
	}
	b.Lines, b.SetAside, b.State, b.RunLimits, b.Change = lines, "", "", "", nil
	if len(lines) > 0 || b.Err != "" || b.Hidden {
		out.Budget = b
	}
	return out
}
