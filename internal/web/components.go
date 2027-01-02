package web

import (
	"bytes"
	"fmt"
	"html/template"

	"github.com/mergepace/mergepace/internal/web/ui"
)

// The shared page pieces (#4133) live in internal/web/ui; these aliases and
// wrappers keep the page code and templates unchanged. Styles live in
// static/app.css under "Shared components (#4133)".

// Tones a status card or a pill can take. "" is neutral.
const (
	toneWarn = ui.ToneWarn
	toneBad  = ui.ToneBad
	toneOK   = ui.ToneOK
)

type (
	uiAction  = ui.Action
	uiField   = ui.Field
	uiPill    = ui.Pill
	uiRow     = ui.Row
	uiReply   = ui.Reply
	uiFold    = ui.Fold
	uiLink    = ui.Link
	uiChoice  = ui.Choice
	uiChoices = ui.Choices
	uiStatus  = ui.Status
	uiNotice  = ui.Notice
	uiLooser  = ui.Looser
	uiSaved   = ui.Saved
	uiAnswer  = ui.Answer
	uiEmpty   = ui.Empty
	uiTable   = ui.Table
	uiMsg     = ui.Msg
)

var (
	cellText     = ui.CellText
	cellBold     = ui.CellBold
	cellLink     = ui.CellLink
	cells        = ui.Cells
	textRows     = ui.TextRows
	htmlList     = ui.HTMLList
	htmlLinks    = ui.HTMLLinks
	uiPostAction = ui.PostAction
	uiFormAction = ui.FormAction
	uiToneNotice = ui.ToneNotice
	uiSavedNote  = ui.SavedNote
	uiLooserAsk  = ui.LooserAsk
)

// cellBar is a bar as wide as v is of max, with its label after it.
func cellBar(v, max float64, label string, bold bool) template.HTML {
	l := cellText(label)
	if bold {
		l = cellBold(label)
	}
	return template.HTML(`<svg class="bar" aria-hidden="true"><rect width="`+template.HTMLEscapeString(barPct(v, max))+`" height="100%" rx="5"></rect></svg><span class="n">`) + l + "</span>"
}

// Empty and Bad give the page's own template an empty state or an error
// notice by its text (pageData has a field called Notice, so it can't
// embed uiMsg).
func (pageData) Empty(text string) *uiEmpty { return uiMsg{}.Empty(text) }

// Bad is an error notice with one line.
func (pageData) Bad(text string) *uiNotice { return uiMsg{}.Bad(text) }

// Info is a neutral notice with one line.
func (pageData) Info(text string) *uiNotice { return uiMsg{}.Notice(text) }

// budgetChoices are the two choices of a usage budget's form: how often it
// starts over, and what happens when it is reached. Both the repository's
// budget form and the organization's use them.
func budgetChoices(week, notify bool) (each, reached *uiChoices) {
	each = &uiChoices{Name: "each", Label: "How often it starts over", Items: []uiChoice{
		{Value: "day", Title: "Each day", On: !week}, {Value: "week", Title: "Each week", On: week}}}
	reached = &uiChoices{Name: "reached", Label: "When it's reached", Items: []uiChoice{
		{Value: "hold", Title: "Hold new starts", Line: "Runs already going finish their task.", On: !notify},
		{Value: "notify", Title: "Only tell me", Line: "Agents keep starting.", On: notify}}}
	return each, reached
}

// partial draws one named template of a page into HTML, so a row can hold
// a form that the page's own template draws (uiRow.Extra).
func (s *Server) partial(page, name string, data any) (template.HTML, error) {
	t := s.pageTemplates(page)
	if t == nil {
		return "", fmt.Errorf("no page %q", page)
	}
	var b bytes.Buffer
	if err := t.ExecuteTemplate(&b, name, data); err != nil {
		return "", err
	}
	return template.HTML(b.String()), nil
}
