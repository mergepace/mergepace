package reviewkindsui

import (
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

// The fields of the two forms.
const (
	kindField   = "kind"
	callsField  = "calls"
	filesField  = "files"
	foundField  = "found." // and a kind's ID: the files Mergepace found for it
	textField   = "text"
	sizeField   = "size"
	neededField = "needed"

	byFiles = "files"
	byEvery = "every"
	needed  = "needed"
	advice  = "advice"
	off     = "off"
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
	// Tree is the default branch's files, nil while they aren't known.
	Tree  []string
	Pulls Pulls
	At    panels.Page
	// Version is the setting's version, sent back by a form.
	Version string
	// Posted is the form that asked or was refused, shown as it was filled in.
	Posted url.Values
}

// Block is the Reviewers panel's section: a row for each kind that reviews,
// and Add one for those who may (may).
func (d Desk) Block(may bool) ui.Features {
	out := ui.Features{ID: "section-some-files", Title: "Reviewers for some files", Line: "Each looks for one thing, beside the general reviewer."}
	for _, k := range d.Kinds {
		if !k.NoReview {
			id := ID(k.Name)
			out.Rows = append(out.Rows, ui.Row{ID: "feature-" + id, Title: k.Name, Line: line(k, d.Tree, d.Pulls), Href: d.At.Open(id), Panel: d.At.Panel(id)})
		}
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
	case len(d.Kinds) >= reviewkinds.MaxKinds && !slices.ContainsFunc(d.Kinds, func(k reviewkinds.Kind) bool { return k.NoReview }):
		p.About = most
		return
	}
	hidden := []ui.Field{{Name: panels.VersionField + setting, Value: d.Version}}
	pick := ui.Choices{Name: kindField, Label: "Which one?"}
	at := max(0, slices.IndexFunc(list, func(c choice) bool { return c.name == d.Posted.Get(kindField) }))
	for i, c := range list {
		pick.Items = append(pick.Items, ui.Choice{Value: c.name, Title: c.name, Line: c.line, On: i == at})
		if len(c.files) > 0 {
			hidden = append(hidden, ui.Field{Name: foundField + ID(c.name), Value: strings.Join(c.files, "\n")})
		}
	}
	p.Groups = []ui.Choices{pick, d.calls(d.Posted.Get(callsField) == byEvery, "")}
	if len(list[0].files) == 0 || d.Posted != nil && (d.Posted.Has(filesField) || p.Problem != "") {
		// Mergepace found no files for any, or for the one picked: only the
		// admin knows them.
		p.Fields = []ui.PanelField{d.filesAsk(d.Posted.Get(filesField), p.Problem != "")}
	}
	p.Save = &ui.Action{Label: "Turn on", Post: d.At.Post, Fields: hidden}
}

// Show fills p, the panel of a kind that is on. ok is false when none has its
// ID any more.
func (d Desk) Show(p *ui.Panel) (ok bool) {
	i := slices.IndexFunc(d.Kinds, func(k reviewkinds.Kind) bool { return !k.NoReview && ID(k.Name) == p.ID })
	if i < 0 {
		return false
	}
	k := d.Kinds[i]
	p.Title, p.About = k.Name, upper(line(k, d.Tree, d.Pulls))+"."
	if len(k.Labels) > 0 {
		p.About += " Called by the labels " + strings.Join(k.Labels, ", ") + " too."
	}
	if p.Locked == "" && find(d.Above, k.Name) >= 0 {
		p.Locked = "This one is set above this repository, for the workspace or the whole server, so it can't be changed or turned off here."
	}
	files, text, every, need, strong := strings.Join(ownFiles(k), "\n"), k.Text, k.Every(), k.Needed(), k.Size == reviewkinds.SizeStrong
	count := d.Pulls.ofLast(d.Pulls.Read(ownFiles(k)))
	if f := d.Posted; f != nil && f.Has(callsField) && p.Locked == "" {
		files, text = f.Get(filesField), f.Get(textField)
		every, need, strong = f.Get(callsField) == byEvery, f.Get(neededField) != advice, f.Get(sizeField) != reviewkinds.SizeStandard
	}
	closed := p.Locked != ""
	p.Groups = []ui.Choices{
		d.calls(every, count),
		{Name: neededField, Label: "Its approval", Items: []ui.Choice{
			{Value: needed, Title: "Needed", Line: "A pull request it reads waits for it.", On: need},
			{Value: advice, Title: "Advice only", Line: "It writes what it found and holds nothing.", On: !need}}},
		{Name: sizeField, Label: "Which agent?", Items: []ui.Choice{
			{Value: reviewkinds.SizeStrong, Title: "A strong one", On: strong},
			{Value: reviewkinds.SizeStandard, Title: "Any reviewer", On: !strong}}},
	}
	p.Fields = []ui.PanelField{d.filesAsk(files, false), {Name: textField, Label: "What it looks for", Value: text, Area: true}}
	if closed {
		for g := range p.Groups {
			for c := range p.Groups[g].Items {
				p.Groups[g].Items[c].Disabled = true
			}
		}
		for f := range p.Fields {
			p.Fields[f].Disabled = true
		}
		return true
	}
	version := ui.Field{Name: panels.VersionField + setting, Value: d.Version}
	p.Save = &ui.Action{Label: "Save", Post: d.At.Post, Fields: []ui.Field{version}}
	p.Second = &ui.Action{Label: "Turn off", Post: d.At.Post, Target: "#panel", Fields: []ui.Field{{Name: panels.TurnField, Value: off}, version}}
	return true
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
	return ui.Choices{Name: callsField, Label: "Which pull requests?", Items: []ui.Choice{
		{Value: byFiles, Title: "Files that match", Line: fits, On: !every},
		{Value: byEvery, Title: "Every pull request", Line: all, On: every}}}
}

func (d Desk) filesAsk(value string, wrong bool) ui.PanelField {
	return ui.PanelField{Name: filesField, Label: "Its files, one a line", Placeholder: "**/reports/**", Value: value, Area: true, Wrong: wrong}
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
}

// noFiles is said when a kind would have nothing that calls it.
const noFiles = "Name the files %s reads, one a line, or pick Every pull request."

// Press works out form, sent by panel id.
func (d Desk) Press(id string, form url.Values) Press {
	if form.Get(panels.VersionField+setting) != d.Version {
		return Press{Stale: true}
	}
	files, every := panels.Entries(form.Get(filesField)), form.Get(callsField) == byEvery
	if id == AddID {
		return d.add(form, files, every)
	}
	i := slices.IndexFunc(d.Own, func(k reviewkinds.Kind) bool { return !k.NoReview && ID(k.Name) == id })
	if i < 0 || find(d.Above, d.Own[i].Name) >= 0 {
		return Press{Stale: true}
	}
	k := d.Own[i]
	if form.Get(panels.TurnField) == off {
		return Press{Own: turnOff(d.Own, k.Name), Said: k.Name + " is off"}
	}
	k.Files = patterns(files, every)
	k.Advice = form.Get(neededField) == advice
	k.Text = strings.TrimSpace(strings.ReplaceAll(form.Get(textField), "\r\n", "\n"))
	if k.Size = reviewkinds.SizeStrong; form.Get(sizeField) == reviewkinds.SizeStandard {
		k.Size = reviewkinds.SizeStandard
	}
	own := slices.Clone(d.Own)
	own[i] = k
	return checked(own, k, k.Name+" is changed")
}

func (d Desk) add(form url.Values, files []string, every bool) Press {
	name := form.Get(kindField)
	i := slices.IndexFunc(choices(d.Kinds, nil, nil), func(c choice) bool { return same(c.name, name) })
	if i < 0 {
		return Press{Problem: "Pick one of these."}
	}
	if len(files) == 0 {
		files = panels.Entries(form.Get(foundField + ID(name)))
	}
	if len(files) == 0 && !every {
		return Press{Problem: strings.Replace(noFiles, "%s", name, 1)}
	}
	own, ok := turnOn(d.Own, name, files, every)
	if !ok {
		return Press{Stale: true}
	}
	return checked(own, own[find(own, name)], name+" is on")
}

// checked is the press that saves own, unless k in it can't be saved.
func checked(own []reviewkinds.Kind, k reviewkinds.Kind, said string) Press {
	if len(k.Files) == 0 && len(k.Labels) == 0 {
		return Press{Problem: strings.Replace(noFiles, "%s", k.Name, 1)}
	}
	if err := reviewkinds.ValidateList(own); err != nil {
		return Press{Problem: err.Error()}
	}
	return Press{Own: own, Said: said}
}

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
