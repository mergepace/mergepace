package ui

import "html/template"

// Panel is the side panel a row opens (docs/design/lean/README.md, "Rules for
// every page"; template "mp-panel"): what it is, up to 4 choices a question
// with one picked, one button, and the values few people change under it. It
// has its own address and takes the place of the page's empty panel.
type Panel struct {
	ID, Title, About, Cost, Needs string
	// Self is the address it is read again from.
	Self string
	// Body is what the page's own template drew for it: a task's steps and
	// story, a form of a service.
	Body template.HTML
	// Now is the value in force in words, where nothing here changes it.
	Now string
	// Groups are its questions, Fields what is typed. Both go in the one form
	// Save sends, with Save's own fields.
	Groups []Choices
	Fields []PanelField
	// Rows are things it lists (agents, repositories, other panels).
	Rows []Row
	// Saved, Looser and Problem are what the last press did, asks first, or
	// why it did nothing. Locked says why nothing here can be changed.
	Saved           *Saved
	Looser          *Looser
	Locked, Problem string
	// Note is what a press did when it changed nothing.
	Note string
	// Save is the one button; Second a quieter one beside it (Turn off).
	// Final draws Save red: it can't be undone.
	// Follow gives up the values set here, for the ones above them.
	Save, Second, Follow *Action
	Final                bool
	// Rare are the rows under "Changed less often" (RareTitle, when set).
	Rare      []Row
	RareTitle string
	// Back leads to the panel this rare value is under; Close to the page.
	Back, Close *Action
	// Row is the page's row as it is now, sent beside a saved panel so the
	// page behind says the new value.
	Row *Row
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
	// First puts it before the questions.
	First bool
	// Wrong marks the value as the one Problem is about.
	Wrong bool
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
}
