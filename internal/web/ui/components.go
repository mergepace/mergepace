// Package ui holds the shared page components every Mergepace page is built
// from: plain data types that the page templates draw, and the helpers that
// build them. It does not import internal/web.
package ui

import (
	"github.com/mergepace/mergepace/internal/looser"
	"html/template"
	"slices"
	"strings"
	"time"
)

// The shared pieces every page is built from (#4133), so pages match the
// mockups in docs/design/ui/mockups/after-launch instead of each page
// improvising its own boxes and paragraphs:
//
//   - the status card that opens a tab ("5 things need you", one sentence,
//     one filled button): template "statuscard", data Status;
//   - rows: a bold title, one short grey line, an optional pill and one
//     action on the right: templates "rows" and "row", data Row;
//   - pills for status: template "pill", data Pill;
//   - choice cards (Low / Normal / High, Just me / Small team …): CSS
//     classes .choices and .choice (markup in the page, as each choice
//     posts its own form field).
//
// Styles live in static/app.css under "Shared components (#4133)".

// Tones a status card or a pill can take. "" is neutral.
const (
	ToneWarn = "warn"
	ToneBad  = "bad"
	ToneOK   = "ok"
)

// Action is a row's or a status card's one action: a link (Href) or a
// button that posts (Post, with Fields). Primary makes it the filled one:
// one per card.
type Action struct {
	Label   string
	Href    string
	Post    string
	Fields  []Field
	Primary bool
	// Danger draws it as the red, outlined button (the one that undoes or
	// removes something), in place of the filled one.
	Danger bool
	// Quiet draws it as a link: a small way back beside the control that
	// matters ("Reset").
	Quiet bool
	// Target and Swap say what the answer to Post replaces (htmx; no
	// full reload, #2985): "" is the form itself, swapped whole. The page
	// that uses the action picks them to match its handler's answer.
	Target, Swap string
	// Beside is text shown beside the button, when Label is short for it (a
	// question's whole answer).
	Beside string
	// Aria names the action for screen readers when Label alone is vague
	// ("Undo" → "Undo: agent starts a day 200 → 1,000").
	Aria string
	// Plain makes a button a plain post with no htmx: its handler answers
	// a whole page.
	Plain bool
	// Get makes a link load Get into Target (default "this") with htmx
	// instead of a full page; Href stays for a browser without script.
	Get string
	// Form makes a button submit the form with this id instead of wrapping
	// its own (so it can sit inside or beside a form with no nested form):
	// Post, Fields, Target, Swap and Plain are then ignored, as the form
	// the button names says where it goes.
	Form string
	// Include is an htmx hx-include selector: fields outside the form that
	// go with the post (a card's "stay open" mark), so every page passes
	// them here instead of writing its own form.
	Include string
	// Name and Value are the button's own form field, so one form can hold
	// several buttons that say which was pressed (the yes button, Keep).
	Name, Value string
	// Copy makes a plain button that copies the text of the textarea with
	// this id (the page's script reads data-copy); nothing is posted.
	Copy string
}

// Filled is a as the page's one filled button, or not.
func (a Action) Filled(on bool) *Action {
	a.Primary = on
	return &a
}

// In is the action with Include set to include when it has none of its own
// and it posts: how a row's Include reaches the actions it draws.
func (a *Action) In(include string) *Action {
	if a == nil || a.Include != "" || a.Post == "" || include == "" {
		return a
	}
	c := *a
	c.Include = include
	return &c
}

// Field is a hidden field an action posts, or a data-* attribute of a row.
type Field struct{ Name, Value string }

// Reply is a box to type an answer in, with the question above it: what a
// person sends with the button. Post and Fields are the form's; Target and
// Swap as for an Action.
type Reply struct {
	// Task is the task the question is on, with its title, and Files the
	// files it is about (outside text: drawn as text only). The question's
	// own words are the row's line above the box.
	Task   string
	Files  []string
	Post   string
	Fields []Field
	Target string
	Swap   string
	// Name is the field's name, Label the button's words.
	Name, Label string
}

// Pill is a short status label ("! Needs you", "2 reviewer agents").
type Pill struct {
	Text string
	Tone string
	// Href makes the pill a link (where a value is set).
	Href string
	// Title is the hover text that says why the pill is there.
	Title string
}

// Row is one line of a list: Title (linked when Href is set), one short
// Line, an optional Pill and up to one Action.
type Row struct {
	Title string
	Href  string
	Line  string
	// LineHTML replaces Line when a line holds a time (built with when,
	// so every piece of text in it is still escaped).
	LineHTML template.HTML
	// LineName says that Line starts with a login or an agent's name, which
	// keeps its own spelling: no capital is put in front of it.
	LineName bool
	Pill     *Pill
	// Action is the row's main action; Also are quieter ones that go
	// before it ("Keep it" beside "Open").
	Action *Action
	Also   []*Action
	// Answers are the answers to a question the row asks, in their order and
	// before any other button; the recommended one is filled (Primary).
	Answers []*Action
	// Reply is a box for an answer typed in, beside the Answers' buttons.
	Reply *Reply
	// Extra is more of the row's own content under its line (a card of
	// tabs, text to copy), HTML built by the page's own template.
	Extra template.HTML
	// Details are lines folded under "Details": what a row leaves out of
	// its title and line (files, agent names, logins). Each is escaped, so
	// text from outside never becomes markup.
	Details []string
	// Fold is a folded block with its own summary ("Let it merge") holding
	// a question that lists what gets looser, or HTML built by the page.
	Fold *Fold
	// Loosens is what gets looser by pressing Action, which saves at once:
	// lines a page shows before the button where the row has no question of
	// its own (Fold).
	Loosens []string
	// Include is an htmx hx-include selector for every action of the row
	// that posts and has none of its own: fields outside the row that go
	// with the post (a card's "stay open" mark).
	Include string
	// Note is a message about this row (what went wrong when its button was
	// pressed), shown under its line.
	Note *Notice
	// Answer is what the last press on this row did, asked or refused, under
	// the row at its full width: the person looks there, not at the top of
	// the list.
	Answer *Answer
	// Value is the row's value in bold, on the right before its pill (a
	// setting's value); Stepper puts a − value + box there, each press saving
	// at once. Tone colours the value of a row that opens a panel (ToneOK,
	// ToneWarn); the value says the same in words.
	Value   string
	Tone    string
	Stepper any
	// Times shows the UTC times in Title in the viewer's zone (localTimes).
	Times bool
	// New marks a row the person hasn't seen yet.
	New bool
	// OnIt: Mergepace is already dealing with it, so it doesn't count as
	// something that needs a person.
	OnIt bool
	// NoRush: it only reports, so it folds with the suggestions and
	// doesn't count as something that needs a person either.
	NoRush bool
	// First: it comes before every other one in Needs you, whatever it holds
	// up (security).
	First bool
	// Holds is how many tasks and pull requests wait for this one, and Since
	// when it began (zero when not known): Needs you lists by them. Change is
	// the pull request it is about, 0 for none.
	Holds  int
	Since  time.Time
	Change int
	// Cause names what the row waits for when it isn't a pull request ("task
	// #12"): rows with one cause are one line in Needs you, which says what
	// else it holds up. "" for none.
	Cause string
	// ID and Data become the row's id and its data-* attributes, for links
	// and scripts that find a row.
	ID   string
	Data []Field
	// Panel is the address of the row's side panel, for a row that is one
	// button (template "mp-feature"); Href is the page with that panel open,
	// for a browser without script. Swap marks it as the page's row as it is
	// now, sent beside a panel's answer (htmx puts it in place by its ID).
	Panel string
	Swap  bool
}

// Fold is a row's folded block: Summary is what shows while it is
// closed. Looser (the "Looser:" question) and Extra come under it.
type Fold struct {
	Summary string
	// Name is what the fold is about (its row's title): screen readers hear
	// "Summary: Name", so folds that repeat can be told apart.
	Name   string
	Looser *Looser
	Extra  template.HTML
}

// Choice is one card of a choice group: Title, one short Line and
// whether it is the one in force. Disabled shows it without letting it be
// picked.
type Choice struct {
	Value, Title, Line string
	On, Disabled       bool
	// Icon is the card's picture (parts.html "mp-icon": chat, clock,
	// server, ci); "" for none.
	Icon string
}

// Choices is a group of choice cards, one radio each (template
// "choices"): Name is the field's name, Label names the group for screen
// readers. The form around it says where it posts and when.
type Choices struct {
	Name, Label string
	Items       []Choice
	// Why says what is wrong with the choice sent, under the cards.
	Why string
	// Other is a value to type instead of the ones offered (another number),
	// drawn under the cards by a panel.
	Other *PanelField
}

// Status is the card that opens a tab: Title ("5 things need you"),
// one Text sentence, one Action (filled) and an optional Link.
type Status struct {
	// ID names the card for links and tests; "" for none.
	ID     string
	Tone   string
	Title  string
	Text   string
	Action *Action
	Link   *Action
}

// Shared components, part 2 (#4146).

// Notice is a one-line message on a page (a warning, an error, a done
// note) with up to one action: template "notice". A bad tone is read out
// at once (role alert); the others are polite (role status).
type Notice struct {
	Tone   string
	Text   string
	Action *Action
	// StopRun, when set, is the ask-first Stop this run (template
	// "stop-run") under the message.
	StopRun *StopRun
}

// StopRun is the ask-first button that stops one run Mergepace started
// (template "stop-run"): Name is its agent and Start its start ID. Which
// says more about the run, Target is the part its answer replaces, Back the
// page to go back to ("" for none each), and GiveBack words it as giving the
// task to the next agent.
type StopRun struct {
	Repo, Name, Start   string
	Which, Target, Back string
	GiveBack            bool
}

// Looser asks before a change that lets more through: a sentence on what
// happens, the exact lines folded under it, then the act and what stays
// (template "looser"). ID names it for screen readers; it must be unique on
// the page.
type Looser struct {
	ID string
	// Says is the sentence (In); "" shows the lines themselves, for a
	// question that has a title of its own. Closed is what a panel closed
	// at the question says.
	Says, Closed string
	// Title is the line over the lines; empty, it is "Looser:" (Heading).
	Title string
	Lines []string
	// Fix is the way out that the question offers first, when it has one.
	Fix  *Action
	Use  *Action
	Keep *Action
}

// In puts the question in q's words: its sentence, its button, and the other
// one's words when it has none yet ("Keep 3" says better what stays).
func (l *Looser) In(q looser.Question) *Looser {
	if l == nil {
		return nil
	}
	l.Says, l.Closed = q.Says, q.Closed()
	if l.Use != nil {
		l.Use.Label = q.Do
	}
	if l.Keep != nil && l.Keep.Label == "" {
		l.Keep.Label = q.Keep
	}
	return l
}

// Heading is the line over the lines: Title, or "Looser:" when the lines
// don't say it themselves.
func (l *Looser) Heading() string {
	if l.Title == "" && !slices.ContainsFunc(l.Lines, func(line string) bool { return strings.HasPrefix(line, "Looser: ") }) {
		return "Looser:"
	}
	return l.Title
}

// SaveBar is the bar under a form that saves as one (template "savebar"):
// Save sends the form named by Form (a Action with Form set), Discard
// puts every box back as saved. The Rules page's bar is the model.
type SaveBar struct {
	ID      string
	Save    *Action
	Discard *Action
	// Hint says what Save saves.
	Hint string
}

// Saved says what a save changed ("Agent starts a day 200 → 1,000") with
// Undo (template "saved").
type Saved struct {
	What string
	// Did replaces "Saved: " and What for a press that saves no value
	// ("Resumed").
	Did  string
	Undo *Action
}

// Answer is what a press left: what was saved with Undo, what stopped it, or
// the question to answer first (template "answer"). It stands where the press
// was made.
type Answer struct {
	Saved  *Saved
	Notice *Notice
	Looser *Looser
}

// AnswerOf is the answer made of those that aren't nil; nil with none.
func AnswerOf(saved *Saved, notice *Notice, looser *Looser) *Answer {
	if saved == nil && notice == nil && looser == nil {
		return nil
	}
	return &Answer{Saved: saved, Notice: notice, Looser: looser}
}

// Empty is what a list shows when it has nothing: one line and up to one
// action (template "empty").
type Empty struct {
	Text   string
	Action *Action
}

// Table is the one table style (template "table"). Num lists the
// columns (from 0) that hold numbers, set right-aligned. Cells are HTML
// built with CellText, CellLink and the page's bar helper, so a cell can hold a link or
// a bar and every piece of text in it is still escaped. RowHead makes the
// first cell of each row its heading. Label names a table that scrolls
// sideways for screen readers. Stack turns each row into a card on a phone,
// with the column name before each value (for tables with many columns).
type Table struct {
	Caption string
	Label   string
	Head    []string
	Rows    [][]template.HTML
	Num     []int
	RowHead bool
	Stack   bool
}

// IsNum reports whether column i holds numbers.
func (t *Table) IsNum(i int) bool { return slices.Contains(t.Num, i) }

// Cell returns the column name that goes before cell i on a phone.
func (t *Table) Cell(i int) string {
	if i < len(t.Head) {
		return t.Head[i]
	}
	return ""
}

// CellText is plain text for a table cell, escaped.
func CellText(s string) template.HTML { return template.HTML(template.HTMLEscapeString(s)) }

// CellBold is bold text for a table cell, escaped.
func CellBold(s string) template.HTML {
	return "<strong>" + CellText(s) + "</strong>"
}

// CellLink is a link for a table cell; external links open safely.
func CellLink(href, text string, external bool) template.HTML {
	rel := ""
	if external {
		rel = ` rel="noopener noreferrer"`
	}
	return template.HTML(`<a href="` + template.HTMLEscapeString(href) + `"` + rel + `>` + template.HTMLEscapeString(text) + `</a>`)
}

// Cells joins HTML cells' pieces into one cell.
func Cells(parts ...template.HTML) template.HTML {
	var out template.HTML
	for _, p := range parts {
		out += p
	}
	return out
}

// TextRows makes table rows from plain text.
func TextRows(rows [][]string) [][]template.HTML {
	out := make([][]template.HTML, len(rows))
	for i, r := range rows {
		out[i] = make([]template.HTML, len(r))
		for j, c := range r {
			out[i][j] = CellText(c)
		}
	}
	return out
}

// HTMLList is a bulleted list of plain lines, escaped, for a row's Extra.
func HTMLList(lines []string) template.HTML {
	items := make([]string, len(lines))
	for i, l := range lines {
		items[i] = template.HTMLEscapeString(l)
	}
	return htmlItems(items)
}

// Link is one line of HTMLLinks: its words and where it goes.
type Link struct{ Label, Href string }

// HTMLLinks is HTMLList with each line a link, both parts escaped.
func HTMLLinks(links []Link) template.HTML {
	items := make([]string, len(links))
	for i, l := range links {
		items[i] = `<a href="` + template.HTMLEscapeString(l.Href) + `">` + template.HTMLEscapeString(l.Label) + `</a>`
	}
	return htmlItems(items)
}

// htmlItems is the shared list of HTMLList and HTMLLinks: items are
// already escaped.
func htmlItems(items []string) template.HTML {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<ul class="list">`)
	for _, it := range items {
		b.WriteString("<li>" + it + "</li>")
	}
	b.WriteString("</ul>")
	return template.HTML(b.String())
}

// Msg is embedded in the page data that templates fill with fixed
// sentences, so a template can ask for a notice or an empty state by its
// text (`{{template "empty" ($.Empty "Nothing yet.")}}`).
type Msg struct{}

// Empty is an empty state with one line.
func (Msg) Empty(text string) *Empty { return &Empty{Text: text} }

// Notice is a neutral notice with one line.
func (Msg) Notice(text string) *Notice { return &Notice{Text: text} }

// Warn is a warning notice with one line.
func (Msg) Warn(text string) *Notice { return &Notice{Tone: ToneWarn, Text: text} }

// Bad is an error notice with one line, read out at once.
func (Msg) Bad(text string) *Notice { return &Notice{Tone: ToneBad, Text: text} }

// Template helpers that build the shared pieces from page data (#4197), so
// a template needs no page-specific markup: each is in the template funcs
// (server.go) and returns what the templates "notice", "saved" and "looser"
// take.

// PostAction is a button that posts to url with hidden fields given as
// name, value pairs (an odd last name is ignored).
func PostAction(label, url string, pairs ...string) *Action {
	a := &Action{Label: label, Post: url}
	for i := 0; i+1 < len(pairs); i += 2 {
		a.Fields = append(a.Fields, Field{pairs[i], pairs[i+1]})
	}
	return a
}

// FormAction is a button that submits the form with id form, sending
// name=value when name is set.
func FormAction(label, form, name, value string) *Action {
	return &Action{Label: label, Form: form, Name: name, Value: value}
}

// ToneNotice is a notice with a tone ("warn", "bad", "ok" or "" for
// neutral) and, when action is set, one action.
func ToneNotice(tone, text string, action *Action) *Notice {
	return &Notice{Tone: tone, Text: text, Action: action}
}

// SavedNote says what a save changed, with Undo.
func SavedNote(what string, undo *Action) *Saved {
	return &Saved{What: what, Undo: undo}
}

// LooserAsk lists what gets looser, then use and keep; In says it in plain
// words. id must be unique on the page.
func LooserAsk(id string, use, keep *Action, lines ...string) *Looser {
	return &Looser{ID: id, Lines: lines, Use: use, Keep: keep}
}
