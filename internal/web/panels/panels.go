// Package panels builds a feature's side panel from the list of features and
// the values in force, and reads back what a person picked. It holds no
// HTML and no server: whoever serves the page gives it the values (Values),
// says whether the person may change them, and saves the changes it finds
// (internal/web, panelroutes.go).
package panels

import (
	"cmp"
	"net/url"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Value is one value in force.
type Value struct {
	// V is a setting's value (nil: nobody set it, so its default counts);
	// Text the text of a choice that is no setting's.
	V    any
	Text string
	// Changed: this repository or workspace set it itself.
	Changed bool
	// Hidden: the person may not see it, or it can't be read just now: no
	// choice is picked, and Locked says so.
	Hidden bool
	// Kept: Locked only says the questions can't hold it, so it can still be
	// given up.
	Kept bool
	// Above names the value that counts once this one's own is gone ("the
	// workspace's value"); "" when it has none of its own to give up.
	Above string
	// AboveText is the words of that value ("" when not known): the button
	// says "Back to the default (<AboveText>)".
	AboveText string
	// Version is what a save sends back, so it never overwrites a value
	// somebody changed meanwhile.
	Version string
	// Locked says why nobody can change this one here, "" when somebody can.
	Locked string
}

// Values is what a panel reads, from saved facts only.
type Values interface {
	// Value is the value of a question's key: a setting's (levels.Setting) or
	// another key of the feature list.
	Value(key string) Value
	// Choices are a question's choices where they depend on the server
	// (ok true), and a line saying why one is missing.
	Choices(key string) (list []featurelist.Choice, note string, ok bool)
	Codec() Codec
	Names() featurelist.Names
}

// The form's own fields beside the questions'.
const (
	// WasField and VersionField go before a question's key: the text it was
	// shown with, and its value's version.
	WasField     = "was."
	VersionField = "v."
	otherField   = ".other"
	// TurnField is sent by the Turn off button.
	TurnField = "turn"
	// follow is TurnField's value for giving up the values set here, so what
	// is above them counts again.
	follow = "follow"
	// UndoField holds what a saved panel's Undo puts back.
	UndoField = "undo"
	// ConfirmField confirms the "Looser:" lines that were shown.
	ConfirmField = "confirm"
)

// Page is where a panel is: the addresses it links to.
type Page struct {
	// Post is where it saves, Self where it is read again.
	Post, Self string
	// Close is the page without it. Panel is another feature's panel and Open
	// the page with that panel open (for a browser without script).
	Close string
	Panel func(id string) string
	Open  func(id string) string
}

// Wrong is one answer that was refused: its question's key, and what to give
// instead.
type Wrong struct{ Key, Text string }

// Result is what a press on a panel left.
type Result struct {
	Saved string
	// Did says what the press did, in place of "Saved: " and Saved.
	Did string
	// Undo is what UndoField sends to put it back; "" when it can't be.
	Undo string
	// UndoBy undoes it in its place: a form of the handler that saved it.
	UndoBy *ui.Action
	// Post is where the yes goes, when a handler of its own asked; ""
	// is the panel's own address.
	Post string
	// Ask are the "Looser:" lines to say yes to first, and Confirm the key
	// that says it.
	// AskTitle is the line over them when nothing gets looser.
	Ask      []string
	Confirm  string
	AskTitle string
	// Say is the question in plain words; the zero one is looser.Unnamed.
	Say looser.Question
	// Fix is the way out the question offers first; nil for none.
	Fix     *ui.Action
	Problem string
	// Ways are the ways on after Problem.
	Ways []*ui.Action
	// Note is said when the press changed nothing.
	Note string
	// Wrongs are the answers that were refused, each said beside its field.
	Wrongs []Wrong
	// Posted is the form that asked or was refused, shown as it was filled
	// in; nil shows the values in force.
	Posted url.Values
}

// Look is one look at a panel.
type Look struct {
	Values Values
	Page   Page
	// Locked says why the person can't change anything in it.
	Locked string
	Result Result
}

// Build is feature f's panel. What isn't a question (a list of agents, a
// button of its own) its caller adds.
func Build(f featurelist.Feature, l Look) *ui.Panel {
	names := l.Values.Names()
	f = f.For(names)
	p := &ui.Panel{ID: f.ID, Self: l.Page.Self, Title: f.Name, About: f.About, Cost: f.Cost, Needs: f.Needs, Final: f.Final, Locked: l.Locked, Problem: l.Result.Problem, Ways: l.Result.Ways, Note: l.Result.Note,
		Close: &ui.Action{Label: "Close", Href: l.Page.Close}}
	if p.About == "" {
		p.About = f.Line
	}
	if when, held := When(f, l.Values), f.Holding(); when != "" {
		p.About = WithWhen(f, l.Values, p.About)
		if held != "" {
			p.About += " " + held
		}
	}
	if f.Of != "" {
		p.Back = &ui.Action{Label: "Back", Href: l.Page.Open(f.Of), Get: l.Page.Panel(f.Of)}
	}
	var hidden []ui.Field
	b := builder{f: f, l: l, codec: l.Values.Codec()}
	isOff := b.isOff()
	may, notes := false, []string{}
	for i, a := range f.Asks {
		v := l.Values.Value(a.Key)
		now := b.text(a.Key, v)
		shown := now
		closed := l.Locked != "" || v.Locked != ""
		if l.Result.Posted != nil && !closed { // what can't be changed shows what is in force
			shown = postedText(l.Result.Posted, a.Key, now)
		}
		may = may || !closed
		if v.Locked != "" && !slices.Contains(notes, v.Locked) {
			notes = append(notes, v.Locked)
		}
		if !closed {
			hidden = append(hidden, ui.Field{Name: WasField + a.Key, Value: now}, ui.Field{Name: VersionField + a.Key, Value: v.Version})
		}
		choices, note, replaced := l.Values.Choices(a.Key)
		if replaced {
			a.Choices = choices
			if note != "" {
				notes = append(notes, note)
			}
		}
		if len(a.Choices) == 0 {
			p.Fields = append(p.Fields, b.field(a, shown, closed, i == 0))
			continue
		}
		p.Groups = append(p.Groups, b.group(a, shown, now, v, closed, isOff))
	}
	if p.Locked == "" {
		p.Locked = strings.Join(notes, " ")
	}
	if len(f.Asks) > 0 && may {
		label := "Save"
		if isOff {
			label = "Turn on"
		}
		p.Save = &ui.Action{Label: label, Post: l.Page.Post, Fields: hidden}
		if f.Switch != "" && !isOff {
			p.Second = b.turnOff()
		}
	}
	if l.Locked == "" {
		p.Follow = b.follow()
	}
	if len(l.Result.Ask) > 0 {
		p.Looser = b.ask()
	}
	if l.Result.Saved != "" {
		p.Saved = &ui.Saved{What: l.Result.Saved, Did: l.Result.Did}
		if by := l.Result.UndoBy; by != nil {
			undo := *by
			undo.Label, undo.Aria, undo.Target = "Undo", "Undo: "+l.Result.Saved, "#panel"
			p.Saved.Undo = &undo
		}
		if l.Result.Undo != "" && !f.Final {
			p.Saved.Undo = &ui.Action{Label: "Undo", Aria: "Undo: " + l.Result.Saved, Post: l.Page.Post, Target: "#panel",
				Fields: []ui.Field{{Name: UndoField, Value: l.Result.Undo}}}
		}
	}
	for _, r := range featurelist.Rare(f.ID) {
		p.Rare = append(p.Rare, Row(r, l.Values, l.Page))
	}
	return p
}

// Row is feature f's row: its name, its line and the value in force. The
// whole row opens its panel.
func Row(f featurelist.Feature, v Values, at Page) ui.Row {
	f = f.For(v.Names())
	return ui.Row{ID: "feature-" + f.ID, Title: f.Name, Line: WithWhen(f, v, f.Line), Value: Now(f, v), Href: at.Open(f.ID), Panel: at.Panel(f.ID)}
}

// When is when feature f's agent runs, in force now: its choice once it is
// on, what it can be while it is off. "" for what is no agent.
func When(f featurelist.Feature, v Values) string {
	f = f.For(v.Names())
	if len(f.Asks) == 0 {
		return f.When("", true)
	}
	b := builder{f: f, l: Look{Values: v}, codec: v.Codec()}
	a := f.Asks[0]
	text := b.text(a.Key, v.Value(a.Key))
	return f.When(text, !b.isOff())
}

// WithWhen is line led by when f's agent runs ("Before a merge. Read each
// change…"); line alone for what is no agent.
func WithWhen(f featurelist.Feature, v Values, line string) string {
	if when := When(f, v); when != "" {
		return when + ". " + line
	}
	return line
}

// Rows are the features of a page's section as one card of rows.
func Rows(s featurelist.Section, v Values, at Page) ui.Features {
	out := ui.Features{ID: "section-" + strings.ReplaceAll(strings.ToLower(s.Name), " ", "-"), Title: s.Name}
	for _, f := range s.Features {
		out.Rows = append(out.Rows, Row(f, v, at))
	}
	return out
}

// Now is feature f's value in force in a few words, as its row says it: off,
// its first question's answer, or how many of several were changed here. ""
// for a feature with nothing to say.
func Now(f featurelist.Feature, v Values) string {
	b := builder{f: f.For(v.Names()), l: Look{Values: v}, codec: v.Codec()}
	f = b.f
	for _, a := range f.Asks[:min(len(f.Asks), 1)] {
		if x := v.Value(a.Key); x.Hidden {
			return x.Locked
		}
	}
	switch {
	case b.isOff():
		return "Off"
	case len(f.Asks) == 0:
		return ""
	}
	typed, changed := 0, 0
	for _, a := range f.Asks {
		if x := v.Value(a.Key); x.Changed {
			changed++
		}
		if a.Field != nil {
			typed++
		}
	}
	if len(f.Asks) >= 3 && typed == len(f.Asks) {
		if changed == 0 {
			return "Default"
		}
		return wording.Count(changed, "changed", "changed")
	}
	a := f.Asks[0]
	text := b.text(a.Key, v.Value(a.Key))
	if offers(a, text) || len(a.Choices) == 0 {
		return Say(a, text)
	}
	if list, _, ok := v.Choices(a.Key); ok {
		a.Choices = list
	}
	return Say(a, text)
}

// offers reports whether text is one of a's choices.
func offers(a featurelist.Ask, text string) bool {
	return slices.ContainsFunc(a.Choices, func(c featurelist.Choice) bool { return c.Value == text })
}

// unitFor is a number's unit in the form that fits it: the plural unit
// ("agents") is given, and a 1 reads "agent". A unit that doesn't change
// ("percent") stays as it is.
func unitFor(text, unit string) string {
	if text != "1" || unit == "percent" {
		return unit
	}
	return strings.TrimSuffix(unit, "s")
}

// Say is a value's text in words: its choice's name, a number with its unit,
// how many entries a list has.
func Say(a featurelist.Ask, text string) string {
	if i := slices.IndexFunc(a.Choices, func(c featurelist.Choice) bool { return c.Value == text }); i >= 0 {
		return a.Choices[i].Name
	}
	switch {
	case text == Own:
		return "Your own"
	case strings.HasPrefix(text, hoursKept):
		return "No new work " + strings.TrimPrefix(text, hoursKept)
	case text == "":
		return "None"
	case text == off:
		return "Off"
	case text == on:
		return "On"
	case strings.HasPrefix(text, "people:"):
		return strings.TrimPrefix(text, "people:") + " people"
	case strings.HasPrefix(text, "reviewer:"):
		return strings.TrimPrefix(text, "reviewer:") + " reviewer agents"
	case a.Field == nil:
		return "Another one" // a value this server doesn't offer any more
	}
	switch a.Field.Kind {
	case featurelist.Number:
		if a.Field.Unit != "" {
			return text + " " + unitFor(text, a.Field.Unit)
		}
	case featurelist.List:
		n := len(Entries(text))
		if n == 1 {
			return Entries(text)[0]
		}
		return wording.Count(n, "entry", "entries")
	case featurelist.Long:
		return "Your own"
	}
	return text
}

type builder struct {
	f     featurelist.Feature
	l     Look
	codec Codec
}

// text is a key's value in force as the form holds it, "" for a hidden one.
func (b *builder) text(key string, v Value) string {
	if v.Hidden {
		return ""
	}
	if _, ok := SettingOf(key); ok {
		return b.codec.Text(key, v.V)
	}
	return v.Text
}

func (b *builder) isOff() bool {
	return b.f.Switch != "" && b.text(b.f.Switch, b.l.Values.Value(b.f.Switch)) == off
}

// group is a question's cards with the value in force picked. One that is
// none of the choices is a card of its own, so it is seen and stays as it is
// while something else is saved. Turning a feature on starts at its first,
// strictest choice.
func (b *builder) group(a featurelist.Ask, text, now string, v Value, closed, isOff bool) ui.Choices {
	g := ui.Choices{Name: a.Key, Label: a.Text, Why: b.why(a.Key)}
	typed := ""
	if g.Why != "" && a.Field != nil && !offers(a, text) { // what was refused stays where it was typed
		text, typed = now, text
	}
	if isOff && a.Key == b.f.Switch && text == off && len(a.Choices) > 0 {
		text = a.Choices[0].Value
	}
	found := false
	for _, c := range a.Choices {
		on := c.Value == text && !v.Hidden
		found = found || on
		g.Items = append(g.Items, ui.Choice{Value: c.Value, Title: c.Name, Line: c.Line, On: on, Disabled: closed})
	}
	if !found && !v.Hidden {
		line := "What is in force now."
		if !v.Changed {
			line = "The default."
		}
		g.Items = append(g.Items, ui.Choice{Value: text, Title: Say(a, text), Line: line, On: true, Disabled: closed})
	}
	if a.Field != nil && !closed {
		g.Other = &ui.PanelField{Name: a.Key + otherField, Label: a.Field.Label, Unit: a.Field.Unit, Placeholder: a.Field.Hint, Number: a.Field.Kind == featurelist.Number,
			Value: typed, Wrong: g.Why != "", Why: g.Why}
		g.Why = "" // said once, beside the value to type
	}
	return g
}

func (b *builder) field(a featurelist.Ask, text string, closed, first bool) ui.PanelField {
	k, why := a.Field.Kind, b.why(a.Key)
	field := ui.PanelField{Name: a.Key, Label: a.Field.Label, Placeholder: a.Field.Hint, Unit: a.Field.Unit, Value: text, Disabled: closed, First: first,
		Area: k == featurelist.List || k == featurelist.Long, Number: k == featurelist.Number, Wrong: why != "", Why: why}
	switch k {
	case featurelist.Hour:
		for h := range 24 {
			at := hourText(h)
			field.Options = append(field.Options, ui.PanelOption{Value: at, Text: at, On: at == text})
		}
	case featurelist.Days:
		field.Multi, field.Buttons = true, true
		on := strings.Fields(text)
		for _, d := range settings.Weekdays {
			field.Options = append(field.Options, ui.PanelOption{Value: d, Text: quiethours.DayLabel(d), On: slices.Contains(on, d)})
		}
	case featurelist.Zone:
		for _, z := range b.codec.Clock.Places() {
			field.Options = append(field.Options, ui.PanelOption{Value: z.Name, Text: z.Text, On: z.Name == text})
		}
		field.Hint = "The hours above are on this clock."
	}
	return field
}

// why is what the last press found wrong with a question's answer.
func (b *builder) why(key string) string {
	for _, w := range b.l.Result.Wrongs {
		if w.Key == key {
			return w.Text
		}
	}
	return ""
}

// turnOff is the button beside Save that turns the feature off.
func (b *builder) turnOff() *ui.Action {
	v := b.l.Values.Value(b.f.Switch)
	if v.Locked != "" || b.l.Locked != "" {
		return nil
	}
	return &ui.Action{Label: "Turn off", Post: b.l.Page.Post, Target: "#panel", Fields: []ui.Field{{Name: TurnField, Value: off},
		{Name: WasField + b.f.Switch, Value: b.text(b.f.Switch, v)}, {Name: VersionField + b.f.Switch, Value: v.Version}}}
}

// follows reports whether the value can be given up for the one above.
func (v Value) follows() bool { return v.Above != "" && (v.Locked == "" || v.Kept) }

// whole reports whether f asks for all of set: its own key, or every part of
// it. Only such a panel may give the setting up. Any other holds a part of it,
// and would drop what it doesn't show.
func whole(f featurelist.Feature, set levels.Setting) bool {
	asks := func(key string) bool {
		return slices.ContainsFunc(f.Asks, func(a featurelist.Ask) bool { return a.Key == key })
	}
	if asks(string(set)) {
		return true
	}
	for _, x := range featurelist.All() {
		for _, a := range x.Asks {
			if of, ok := SettingOf(a.Key); ok && of == set && !asks(a.Key) {
				return false
			}
		}
	}
	return true
}

// backLabel is the words of the button that gives up a value: "Back to the
// default (<value>)", naming the value that counts after it; without the
// value, "Back to the default".
func backLabel(v Value) string {
	if v.Above != "this server's value" {
		return "Use " + v.Above
	}
	if v.AboveText == "" {
		return "Back to the default"
	}
	return "Back to the default (" + v.AboveText + ")"
}

// follow is the button that gives up the values set here, nil when none is.
func (b *builder) follow() *ui.Action {
	a := &ui.Action{Post: b.l.Page.Post, Target: "#panel", Fields: []ui.Field{{Name: TurnField, Value: follow}}}
	for _, q := range b.f.Asks {
		set, isSetting := SettingOf(q.Key)
		if v := b.l.Values.Value(q.Key); v.follows() && isSetting && whole(b.f, set) {
			a.Label = backLabel(v)
			a.Fields = append(a.Fields, ui.Field{Name: VersionField + q.Key, Value: v.Version})
		}
	}
	if a.Label == "" {
		return nil
	}
	return a
}

// ask is the "Looser:" question: the yes sends the same form again with the
// key of the lines shown, so lines that changed meanwhile are asked again.
func (b *builder) ask() *ui.Looser {
	var fields []ui.Field
	for name, list := range b.l.Result.Posted {
		if name == ConfirmField {
			continue
		}
		for _, v := range list {
			fields = append(fields, ui.Field{Name: name, Value: v})
		}
	}
	slices.SortFunc(fields, func(x, y ui.Field) int { return strings.Compare(x.Name, y.Name) })
	fields = append(fields, ui.Field{Name: ConfirmField, Value: b.l.Result.Confirm})
	q := &ui.Looser{ID: "panel-looser", Title: b.l.Result.AskTitle, Lines: b.l.Result.Ask, Fix: b.l.Result.Fix,
		Use:  &ui.Action{Post: cmp.Or(b.l.Result.Post, b.l.Page.Post), Primary: b.l.Result.Fix == nil, Target: "#panel", Fields: fields},
		Keep: &ui.Action{Href: b.l.Page.Open(b.f.ID), Get: b.l.Page.Self, Target: "#panel"}}
	return q.In(cmp.Or(b.l.Result.Say, looser.Unnamed))
}

// postedText is what a form says for a question; now when it says nothing.
func postedText(form url.Values, key, now string) string {
	if form.Get(TurnField) == off {
		return now
	}
	if t := strings.TrimSpace(form.Get(key + otherField)); t != "" {
		return t
	}
	if form.Has(key) { // several values are the days ticked
		return strings.TrimSpace(strings.ReplaceAll(strings.Join(form[key], " "), "\r\n", "\n"))
	}
	return now
}

// Change is one value a form changes: a setting with its new value (Unset{}
// to follow what is above), or another key with its new text.
type Change struct {
	Key     string
	Setting levels.Setting
	Value   any
	Text    string
	// Said is the change in words: "How often? Once a day → Off".
	Said string
	// Stale: somebody else changed it since the form was shown.
	Stale bool
}

// Changes are the values form changes in feature f's panel, over the values
// in force. A question the form doesn't answer, or answers as it was shown,
// changes nothing; so does one that is locked. wrongs are the answers that
// can't be saved, every one, in the questions' order.
func Changes(f featurelist.Feature, v Values, form url.Values) (list []Change, wrongs []Wrong) {
	f = f.For(v.Names())
	b := builder{f: f, l: Look{Values: v}, codec: v.Codec()}
	if form.Get(TurnField) == follow {
		return followed(f, v, form), nil
	}
	hours := false
	for _, a := range f.Asks {
		cur := v.Value(a.Key)
		now := b.text(a.Key, cur)
		text, sent := "", form.Has(a.Key) || strings.TrimSpace(form.Get(a.Key+otherField)) != ""
		if form.Get(TurnField) == off {
			text, sent = off, a.Key == f.Switch
		} else if sent {
			text = strings.TrimSpace(postedText(form, a.Key, now))
		}
		if !sent || text == strings.TrimSpace(now) || form.Has(WasField+a.Key) && sameText(text, form.Get(WasField+a.Key)) {
			continue
		}
		if cur.Locked != "" {
			wrongs = append(wrongs, Wrong{a.Key, cur.Locked})
			continue
		}
		if list, _, ok := v.Choices(a.Key); ok {
			a.Choices = list
		}
		if a.Field == nil && !offers(a, text) && (text != off || a.Key != f.Switch) {
			wrongs = append(wrongs, Wrong{a.Key, pickOne})
			continue
		}
		ch := Change{Key: a.Key, Text: text, Stale: form.Get(VersionField+a.Key) != cur.Version,
			Said: strings.TrimSuffix(a.Text, "?") + ": " + Say(a, now) + " → " + Say(a, text)}
		set, isSetting := SettingOf(a.Key)
		if !isSetting {
			list = append(list, ch)
			continue
		}
		ch.Setting = set
		problem := ""
		if set == levels.QuietHours {
			// One value, said by several answers together.
			if hours {
				continue
			}
			hours = true
			was := func(key string) string { return b.text(key, v.Value(key)) }
			hoursNow, wrong, ok := b.codec.putHours(func(key string) string { return postedText(form, key, was(key)) }, was)
			if wrongs = append(wrongs, wrong...); !ok || len(wrong) > 0 {
				continue
			}
			ch.Value, ch.Said = hoursNow, f.Name
		} else {
			i := slices.IndexFunc(list, func(c Change) bool { return c.Setting == set })
			base := cur.V
			if i >= 0 {
				if _, gone := list[i].Value.(Unset); !gone {
					base = list[i].Value
				} else {
					base = nil
				}
			}
			ch.Value, problem = b.codec.Put(a.Key, text, base)
			if problem == "" && i >= 0 { // another part of the same setting
				list[i].Value, list[i].Said = ch.Value, list[i].Said+", "+ch.Said
				list[i].Stale = list[i].Stale || ch.Stale
				continue
			}
		}
		if problem != "" {
			wrongs = append(wrongs, Wrong{a.Key, problem})
			continue
		}
		if _, gone := ch.Value.(Unset); !gone && cur.V != nil && same(ch.Value, cur.V) {
			continue
		}
		if saved, ok := ch.Value.([]string); ok { // as it is saved, which may say more than was typed
			ch.Said = strings.TrimSuffix(a.Text, "?") + ": " + Say(a, now) + " → " + Say(a, b.codec.Text(a.Key, saved))
		}
		list = append(list, ch)
	}
	return list, wrongs
}

// followed are the changes that give up f's values set here.
func followed(f featurelist.Feature, v Values, form url.Values) (list []Change) {
	for _, a := range f.Asks {
		cur := v.Value(a.Key)
		set, isSetting := SettingOf(a.Key)
		if !isSetting || !cur.follows() || !whole(f, set) || slices.ContainsFunc(list, func(c Change) bool { return c.Setting == set }) {
			continue
		}
		list = append(list, Change{Key: a.Key, Setting: set, Value: Unset{}, Said: f.Name + ": now " + cur.Above, Stale: form.Get(VersionField+a.Key) != cur.Version})
	}
	return list
}

func sameText(a, b string) bool {
	return strings.TrimSpace(strings.ReplaceAll(a, "\r\n", "\n")) == strings.TrimSpace(strings.ReplaceAll(b, "\r\n", "\n"))
}
