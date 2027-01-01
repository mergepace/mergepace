package reviewkindsui

import (
	"cmp"
	"encoding/hex"
	"hash/fnv"
	"net/url"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The panels: AddID lists the ready-made kinds, and a kind that is on has one
// of its own, KindID, a dot and a hash of its name.
const (
	AddID  = "z_kinds"
	KindID = "kind"
)

// setting is the setting's key in a form's version field (levels.Kinds).
const setting = "kinds"

// The fields of the two forms: which kind and which pull requests, the
// builders' half, then the reviewers'. foundField and a kind's ID hold the
// files Mergepace found for it.
const (
	kindField, callsField, filesField, labelsField, foundField = "kind", "calls", "files", "labels", "found."
	toldField, tellField, leastField, firstField               = "told", "tell", "least", "first"
	neededField, textField, sizeField                          = "needed", "text", "size"
)

// What a question of theirs answers.
const (
	byFiles, byEvery, byAsk, byLabel = "files", "every", "ask", "label"
	on, off, needed, advice          = "on", "off", "needed", "advice"
)

// Is reports whether panel id is one of these.
func Is(id string) bool { return id == AddID || strings.HasPrefix(id, KindID+".") }

// ID is the panel of the kind called name.
func ID(name string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(name))))
	return KindID + "." + hex.EncodeToString(h.Sum(nil))
}

// Desk is what the panels are drawn from and a press is worked out over.
type Desk struct {
	// Kinds are those in force, Own the ones this repository set, Above those
	// set for the workspace or the server.
	Kinds, Own, Above []reviewkinds.Kind
	// Tree is the default branch's files, nil while they aren't known, and
	// TreeWhole tells whether that list is complete.
	Tree      []string
	TreeWhole bool
	Pulls     Pulls
	// Connections are those that start builders here, for "These agents first".
	Connections []Connection
	At          panels.Page
	// Version is the setting's version, sent back by a form.
	Version string
	// Posted is the form that asked or was refused, shown as it was filled in.
	Posted url.Values
	// CanAsk: one of the team's agents can be asked which files a kind reads
	// (the dispatcher is on and a connection takes the improver role).
	CanAsk bool
}

// Connection is one of the team's connections: its ID, as a kind keeps it,
// and its name on the page.
type Connection struct{ ID, Name string }

// Block is "Kinds of work", the same in the Builders and the Reviewers panel:
// a row for each kind that is on, and Add one for those who may (may).
func (d Desk) Block(may bool) ui.Features {
	out := ui.Features{ID: "section-kinds", Title: "Kinds of work", Line: "Builders are told more before they change some files, and a reviewer of its own reads the change."}
	for _, k := range d.Kinds {
		id := ID(k.Name)
		out.Rows = append(out.Rows, ui.Row{ID: "feature-" + id, Title: k.Name, Line: line(k, d.Tree), Href: d.At.Open(id), Panel: d.At.Panel(id)})
	}
	if may {
		out.Rows = append(out.Rows, ui.Row{ID: "feature-" + AddID, Title: "Add one", Line: "Security, database, design, tests and more.", Href: d.At.Open(AddID), Panel: d.At.Panel(AddID)})
	}
	return out
}

// Add fills p, the panel that turns a ready-made kind on: pick one, Turn on.
func (d Desk) Add(p *ui.Panel) {
	list := choices(d.Kinds, d.Tree, d.Pulls)
	switch {
	case p.Locked != "":
		return
	case len(list) == 0:
		p.About = "Every ready-made kind is on."
		return
	case len(d.Kinds) >= reviewkinds.MaxKinds:
		p.About = most
		return
	}
	hidden := []ui.Field{{Name: panels.VersionField + setting, Value: d.Version}}
	pick := ui.Choices{Name: kindField, Label: "Which one?"}
	at := max(0, slices.IndexFunc(list, func(c choice) bool { return c.name == d.Posted.Get(kindField) }))
	for i, c := range list {
		if reviewkinds.IsTryIt(c.name) {
			c.line = tryItLine(d.Tree, d.TreeWhole)
		}
		pick.Items = append(pick.Items, ui.Choice{Value: c.name, Title: c.name, Line: c.line, On: i == at})
		if len(c.files) > 0 {
			hidden = append(hidden, ui.Field{Name: foundField + ID(c.name), Value: strings.Join(c.files, "\n")})
		}
	}
	wrong := p.Problem != ""
	p.Groups = []ui.Choices{pick}
	if c := list[at]; c.builders {
		if wrong || d.Posted.Has(labelsField) {
			// Only the admin knows the team's label for it.
			p.Fields = []ui.PanelField{labelsAsk(d.Posted.Get(labelsField), wrong)}
		}
	} else {
		p.Groups = append(p.Groups, d.addCalls(c, wrong))
	}
	p.Save = &ui.Action{Label: "Turn on", Post: d.At.Post, Fields: hidden}
}

// addCalls is Add one's question which pull requests call c (docs/design/
// kinds/README.md, "Which files, in any language"): the files Mergepace found
// when it found some; else ask one of the team's agents (one run, said
// first); every pull request; or a label. Mergepace names no files itself.
func (d Desk) addCalls(c choice, wrong bool) ui.Choices {
	calls := d.calls(false, "")
	every := calls.Items[1]
	var items []ui.Choice
	if len(c.files) > 0 || !d.CanAsk {
		files := d.filesAsk(strings.Join(c.files, "\n"), wrong && d.Posted.Get(callsField) == byFiles)
		if d.Posted.Has(filesField) {
			files.Value = d.Posted.Get(filesField)
		}
		calls.Other = &files
		items = append(items, calls.Items[0])
	}
	if d.CanAsk {
		items = append(items, ui.Choice{Value: byAsk, Title: "Ask one of your agents which files",
			Line: "Uses one run of your agents. It reads this repository and proposes the files; nothing reads them until you accept them under Needs you."})
	}
	labels := labelsAsk(d.Posted.Get(labelsField), wrong && d.Posted.Get(callsField) == byLabel)
	items = append(items, every, ui.Choice{Value: byLabel, Title: "Pull requests with a label", Line: "Your team gives the label; no files are needed."})
	pick := max(0, slices.IndexFunc(items, func(i ui.Choice) bool { return i.Value == d.Posted.Get(callsField) }))
	for i := range items {
		items[i].On = i == pick
	}
	if items[pick].Value == byLabel {
		calls.Other = &labels
	}
	calls.Items = items
	return calls
}

// Show fills p, the panel of a kind that is on: its two halves, each with its
// own switch, and which agents get the work. ok is false when none has its ID
// any more.
func (d Desk) Show(p *ui.Panel) (ok bool) {
	i := slices.IndexFunc(d.Kinds, func(k reviewkinds.Kind) bool { return ID(k.Name) == p.ID })
	if i < 0 {
		return false
	}
	k := d.Kinds[i]
	p.Title, p.About = k.Name, upper(line(k, d.Tree))+"."
	if p.Locked == "" && find(d.Above, k.Name) >= 0 {
		p.Locked = "This one is set above this repository, for the workspace or the whole server, so it can't be changed or turned off here."
	}
	closed, only := p.Locked != "", forBuildersOnly(k)
	count := d.Pulls.ofLast(d.Pulls.Read(ownFiles(k)))
	h := halvesOf(k)
	if f := d.Posted; f != nil && f.Has(tellField) && !closed {
		h.read(f)
	}
	builders := ui.PanelField{Name: tellField, Label: "What they are told", Value: h.tell, Area: true}
	if only {
		p.Fields = []ui.PanelField{labelsAsk(h.labels, false), builders}
	} else {
		files := d.filesAsk(h.files, false)
		calls := d.calls(h.every, count)
		calls.Other = &files
		reviewers := ui.PanelField{Name: textField, Label: "What they look for", Value: h.text, Area: true}
		p.Groups = []ui.Choices{calls,
			{Name: toldField, Label: "Builders", Other: &builders, Items: []ui.Choice{
				{Value: on, Title: "Told before they start", Line: "With each task on its files.", On: h.told},
				{Value: off, Title: "Not told", Line: "They get the same text as for any task.", On: !h.told}}},
			{Name: neededField, Label: "Reviewers", Other: &reviewers, Items: []ui.Choice{
				{Value: needed, Title: "Review needed", Line: "A pull request it reads waits for its approval.", On: h.review == needed},
				{Value: advice, Title: "Advice only", Line: "It writes what it found and holds nothing.", On: h.review == advice},
				{Value: off, Title: "No review", Line: "Only the general reviewer reads the change.", On: h.review == off}}}}
		if len(k.Labels) > 0 {
			p.About += " Called by the labels " + strings.Join(k.Labels, ", ") + " too."
		}
	}
	p.Fields = append(p.Fields, sizeAsk(leastField, "Which builder?", "Any builder", h.least))
	if !only {
		p.Fields = append(p.Fields, sizeAsk(sizeField, "Which reviewer?", "Any reviewer", h.size))
	}
	if ask, some := d.firstAsk(h.first); some {
		p.Fields = append(p.Fields, ask)
	}
	version := ui.Field{Name: panels.VersionField + setting, Value: d.Version}
	if reviewkinds.IsTryIt(k.Name) && !only {
		d.tryItShow(p, closed, version)
	}
	if closed {
		for g := range p.Groups {
			for c := range p.Groups[g].Items {
				p.Groups[g].Items[c].Disabled = true
			}
			p.Groups[g].Other.Disabled = true
		}
		for f := range p.Fields {
			p.Fields[f].Disabled = true
		}
		return true
	}
	p.Save = &ui.Action{Label: "Save", Post: d.At.Post, Fields: []ui.Field{version}}
	p.Second = &ui.Action{Label: "Turn off", Post: d.At.Post, Target: "#panel", Fields: []ui.Field{{Name: panels.TurnField, Value: off}, version}}
	return true
}

// halves is a kind as its form holds it.
type halves struct {
	files, labels, tell, text string
	every, told               bool
	review                    string // needed, advice or off
	least, size, first        string // the sizes asked for, and the connection
}

// halvesOf is k in its form. A half with no text yet starts with the
// ready-made one, so turning it on needs no typing.
func halvesOf(k reviewkinds.Kind) halves {
	h := halves{files: strings.Join(ownFiles(k), "\n"), labels: strings.Join(k.Labels, "\n"), every: k.Every(), told: told(k), text: k.Text, size: k.Size, review: needed}
	switch {
	case k.NoReview:
		h.review = off
	case k.Advice:
		h.review = advice
	}
	if b := k.Builders; b != nil {
		h.tell, h.least, h.first = b.Text, b.Size, b.Connection
	}
	if made, ok := ready(k.Name); ok {
		if strings.TrimSpace(h.tell) == "" {
			h.tell = made.Builders.Text
		}
		if strings.TrimSpace(h.text) == "" {
			h.text = made.Text
		}
		if h.size == "" {
			h.size = made.Size
		}
	}
	h.size = cmp.Or(h.size, reviewkinds.SizeStrong)
	return h
}

// read takes over what form says. A question the form didn't have keeps its
// value.
func (h *halves) read(form url.Values) {
	for name, to := range map[string]*string{filesField: &h.files, labelsField: &h.labels, tellField: &h.tell, textField: &h.text, leastField: &h.least, sizeField: &h.size, firstField: &h.first, neededField: &h.review} {
		if form.Has(name) {
			*to = strings.TrimSpace(strings.ReplaceAll(form.Get(name), "\r\n", "\n"))
		}
	}
	if form.Has(callsField) {
		h.every = form.Get(callsField) == byEvery
	}
	if form.Has(toldField) {
		h.told = form.Get(toldField) == on
	}
}

// kind is k as h says it.
func (h halves) kind(k reviewkinds.Kind) reviewkinds.Kind {
	if forBuildersOnly(k) {
		k.Labels = panels.Entries(h.labels)
	} else {
		k.Files = patterns(panels.Entries(h.files), h.every)
		k.NoReview, k.Advice, k.Text = h.review == off, h.review == advice, h.text
		if k.Size = reviewkinds.SizeStrong; h.size == reviewkinds.SizeStandard {
			k.Size = reviewkinds.SizeStandard
		}
	}
	if h.told || k.Builders != nil {
		k.Builders = &reviewkinds.Builders{On: h.told, Text: h.tell, Size: h.least, Connection: h.first}
	}
	return k
}

// sizeAsk is which size of agent gets the work: any, or a strong one.
func sizeAsk(name, label, any, size string) ui.PanelField {
	least := reviewkinds.SizeStandard
	if name == leastField && size != reviewkinds.SizeStandard {
		least = "" // nothing asked for
	}
	strong := size == reviewkinds.SizeStrong
	return ui.PanelField{Name: name, Label: label, Options: []ui.PanelOption{{Value: least, Text: any, On: !strong}, {Value: reviewkinds.SizeStrong, Text: "A strong one", On: strong}}}
}

// firstAsk is "These agents first": which connection gets its tasks while it
// has a free place. some is false when there is nothing to pick between.
func (d Desk) firstAsk(first string) (ask ui.PanelField, some bool) {
	if len(d.Connections) < 2 && first == "" {
		return ask, false
	}
	ask = ui.PanelField{Name: firstField, Label: "These agents first", Hint: "While they are busy, any other agent takes the task.", Options: []ui.PanelOption{{Text: "No one first", On: first == ""}}}
	known := first == ""
	for _, c := range d.Connections {
		mine := strings.EqualFold(c.ID, first)
		known = known || mine
		ask.Options = append(ask.Options, ui.PanelOption{Value: c.ID, Text: c.Name, On: mine})
	}
	if !known {
		ask.Options = append(ask.Options, ui.PanelOption{Value: first, Text: "One that doesn't start builders here now", On: true})
	}
	return ask, true
}

// calls is the question which pull requests call a kind. count says how many
// of the last ones its files would have.
func (d Desk) calls(every bool, count string) ui.Choices {
	fits, all := "Only a change to its files calls it.", "Even one that has nothing for it."
	if count != "" {
		fits = "It would have read " + count + "."
	}
	if of := d.Pulls.ofLast(d.Pulls.readEvery()); of != "" {
		all = "It would have read " + of + "."
	}
	all += " Builders are told on every task."
	return ui.Choices{Name: callsField, Label: "Which pull requests?", Items: []ui.Choice{
		{Value: byFiles, Title: "Files that match", Line: fits, On: !every},
		{Value: byEvery, Title: "Every pull request", Line: all, On: every}}}
}

func (d Desk) filesAsk(value string, wrong bool) ui.PanelField {
	return ui.PanelField{Name: filesField, Label: "Its files, one a line", Placeholder: "**/reports/**", Value: value, Area: true, Wrong: wrong}
}

func labelsAsk(value string, wrong bool) ui.PanelField {
	return ui.PanelField{Name: labelsField, Label: "Its labels, one a line", Hint: "A task with one of them is this kind of work.", Placeholder: "clean-up", Value: value, Area: true, Wrong: wrong}
}

// Press is what a form asks for: the repository's own kinds as they become,
// and the change in words; or why it can't be.
type Press struct {
	Own  []reviewkinds.Kind
	Said string
	// Problem says what is wrong with the form, in place of a list.
	Problem string
	// Stale: the kinds changed since the form was shown.
	Stale bool
	// Ask is the kind to ask one of the team's agents which files it reads:
	// nothing is saved.
	Ask string
	// Guide is the task to make on Mergepace's own list that writes the
	// guide Try the app starts the app with: nothing is saved.
	Guide *GuideTask
}

// noFiles is said when a kind would have nothing that calls it.
const (
	noFiles  = "Name the files %s reads, one a line, or pick another way."
	noLabels = "Name the label your team gives %s tasks."
	noAsk    = "None of your agents can be asked just now: no connection takes the improver role, or this server isn't starting agents. Pick another way, or turn on the improver role for a connection on Agents."
	bothOff  = "%s would do nothing: builders not told, and no review. Keep one of them, or press Turn off."
)

// Press works out form, sent by panel id.
func (d Desk) Press(id string, form url.Values) Press {
	if form.Get(panels.VersionField+setting) != d.Version {
		return Press{Stale: true}
	}
	if id == AddID {
		return d.add(form)
	}
	i := slices.IndexFunc(d.Own, func(k reviewkinds.Kind) bool { return ID(k.Name) == id })
	if i < 0 || find(d.Above, d.Own[i].Name) >= 0 {
		return Press{Stale: true}
	}
	k := d.Own[i]
	if form.Get(GuideField) == guideTask {
		if !reviewkinds.IsTryIt(k.Name) {
			return Press{Stale: true}
		}
		t := guideTaskOf()
		return Press{Guide: &t}
	}
	if form.Get(panels.TurnField) == off {
		return Press{Own: turnOff(d.Own, k.Name), Said: k.Name + " is off"}
	}
	h := halvesOf(k)
	h.read(form)
	if k = h.kind(k); k.NoReview && !told(k) {
		return Press{Problem: strings.Replace(bothOff, "%s", k.Name, 1)}
	}
	if why := d.files().Problem(k.Files, d.Own[i].Files); why != "" {
		return Press{Problem: why}
	}
	own := slices.Clone(d.Own)
	own[i] = k
	return checked(own, k, k.Name+" is changed")
}

// add turns a ready-made kind on, both halves.
func (d Desk) add(form url.Values) Press {
	list := choices(d.Kinds, nil, nil)
	i := slices.IndexFunc(list, func(c choice) bool { return same(c.name, form.Get(kindField)) })
	if i < 0 {
		return Press{Problem: "Pick one of these."}
	}
	k, ok := ready(list[i].name)
	if !ok || find(d.Own, k.Name) >= 0 {
		return Press{Stale: true}
	}
	if list[i].builders {
		if k.Labels = panels.Entries(form.Get(labelsField)); len(k.Labels) == 0 && list[i].label != "" {
			k.Labels = []string{list[i].label}
		}
	} else {
		switch form.Get(callsField) {
		case byAsk:
			if !d.CanAsk {
				return Press{Problem: noAsk}
			}
			// Nothing is turned on: one of the team's agents proposes the
			// files, and an admin accepts them under Needs you.
			return Press{Ask: k.Name}
		case byLabel:
			k.Labels = panels.Entries(form.Get(labelsField))
			if len(k.Labels) == 0 {
				return Press{Problem: strings.Replace(noLabels, "%s", k.Name, 1)}
			}
		default:
			files := panels.Entries(form.Get(filesField))
			if len(files) == 0 {
				files = panels.Entries(form.Get(foundField + ID(k.Name)))
			}
			k.Files = patterns(files, form.Get(callsField) == byEvery)
		}
	}
	if why := d.files().Problem(k.Files, nil); why != "" {
		return Press{Problem: why}
	}
	return checked(append(slices.Clone(d.Own), k), k, k.Name+" is on")
}

// checked is the press that saves own, unless k in it can't be saved.
func checked(own []reviewkinds.Kind, k reviewkinds.Kind, said string) Press {
	if len(k.Files) == 0 && len(k.Labels) == 0 {
		why := noFiles
		if forBuildersOnly(k) {
			why = noLabels
		}
		return Press{Problem: strings.Replace(why, "%s", k.Name, 1)}
	}
	if err := reviewkinds.ValidateList(own); err != nil {
		return Press{Problem: err.Error()}
	}
	return Press{Own: own, Said: said}
}

// files are the repository's, to say what a typed line covers.
func (d Desk) files() panels.Files { return panels.Files{Paths: d.Tree, Whole: d.TreeWhole} }

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
