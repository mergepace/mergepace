package ui

import "html/template"

// Panel is the side panel a row opens (docs/design/lean/README.md, "Rules for
// every page"; template "mp-panel"): what it is, up to 4 choices a question
// with one picked, one button, and the values few people change under it. It
// has its own address and takes the place of the page's empty panel.
type Panel struct {
	ID, Title, About, Cost, Needs string
	// Self is the address it is read again from, and At its name in the
	// page's address (?open=): ID when empty.
	Self, At string
	// Now is the value in force in words, where nothing here changes it.
	Now string
	// Groups are its questions, Fields what is typed. Both go in the one form
	// Save sends, with Save's own fields.
	Groups []Choices
	Fields []PanelField
	// Rows are things it lists (agents, repositories, other panels).
	// RowsLast puts them under the form: a long list, or one that grows.
	Rows     []Row
	RowsLast bool
	// Texts are longer texts it shows as they are: what agents get, what a
	// newer version changes.
	Texts []PanelText
	// Body is what the page's own template drew for it: a task's steps and
	// story, a form of a service.
	Body template.HTML
	// Inside is a part of its own in the form, over its buttons: an app's key.
	Inside template.HTML
	// BodyFirst puts Body before the form: what a delete takes, read first.
	BodyFirst bool
	// Saved, Looser and Problem are what the last press did, asks first, or
	// why it did nothing. Locked says why nothing here can be changed.
	Saved           *Saved
	Looser          *Looser
	Locked, Problem string
	// Ways are the ways on after Problem, quiet buttons under it.
	Ways []*Action
	// Note is what a press did when it changed nothing.
	Note string
	// Save is the one button; Second a quieter one beside it (Turn off).
	// Final draws Save red: it can't be undone.
	// Follow gives up the values set here, for the ones above them.
	// Main is what to do first, over the form and in Save's place as the
	// filled button.
	Save, Second, Follow, Main *Action
	Final                      bool
	// Rare are the rows under "Changed less often" (RareTitle, when set).
	Rare      []Row
	RareTitle string
	// Back leads to the panel this rare value is under; Close to the page.
	Back, Close *Action
	// Row is the page's row as it is now, sent beside a saved panel so the
	// page behind says the new value.
	Row *Row
	// Sections are sections of the page as they are now, sent beside a saved
	// panel whose save changed more than one row (a rule added or removed).
	Sections []Features
	// Example draws it in the page, for the parts gallery.
	Example bool
}

// PanelField is one value to type. Area draws a box of several lines; Min
// and Max bound a Number.
type PanelField struct {
	Name, Label, Hint, Value string
	Placeholder              string
	Unit                     string
	Number, Area, Disabled   bool
	Min, Max                 string
	// Options make it a list to pick from: one of them, or with Multi any
	// number (each a box to tick).
	Options []PanelOption
	Multi   bool
	// Buttons draws the boxes to tick as a row of buttons (the days).
	Buttons bool
	// First puts it before the questions.
	First bool
	// Wrong marks the value as one Problem is about. Why says what to give
	// instead, beside it.
	Wrong bool
	Why   string
}

// PanelOption is one entry of a PanelField's list.
type PanelOption struct {
	Value, Text string
	On          bool
}

// PanelText is a longer text in a panel. Folded puts it under "For
// engineers": the words as agents get them, which no page explains.
type PanelText struct {
	Title, Text string
	Folded      bool
	// Fold is the fold's own words instead.
	Fold string
}

// Form reports whether Save sends a form of this panel's own.
func (p *Panel) Form() bool { return p.Save != nil && p.Save.Post != "" }

// RareHeading is the title over the rare values.
func (p *Panel) RareHeading() string {
	if p.RareTitle != "" {
		return p.RareTitle
	}
	return "Changed less often"
}

// Features is a section of a page: its rows, each one a feature that opens
// its panel (template "mp-features").
type Features struct {
	ID, Title, Line string
	Rows            []Row
	// Swap puts it in the place of the same section on the page (Sections).
	Swap bool
}
