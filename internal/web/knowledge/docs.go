package knowledge

import (
	"cmp"
	"html/template"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// The fields "Add a document" asks with, and the places that are no document
// source of their own.
const (
	WhereField   = "where"
	AppField     = "app"
	AddressField = "address"
	WhenField    = "when"
	MustField    = "must"
	WhereAny     = "any"
	WhereSkill   = "skill"
	WhereApp     = "app"
)

// Source is a place documents are read from that this repository can use.
type Source struct{ Name, Title string }

// Doc is one document or skill.
type Doc struct {
	// ID is its panel, "" for one that has none (it isn't the repository's).
	ID  string
	At  int
	Ref agentrules.Reference
	// Place is where it is, in words.
	Place string
	// From is the level above that lists it in words, "" for the
	// repository's own; MustFrom the one that says agents must read it.
	From, MustFrom string
	// Waiting: a newer version waits for an admin. Problem: why its last read
	// failed; Moved: where to, when the page moved.
	Waiting        bool
	Problem, Moved string
	// Empty: it was read, and there is no text in it.
	Empty bool
	// NotSent is the app it is in when no connection serves this repository,
	// so agents don't get it; "" otherwise.
	NotSent string
	// Pin is the version agents get, short ("4f2a91c"), "" while none is
	// read; Often says how big it is and how often it was sent in the last
	// 30 days ("About 2,300 tokens. Sent with 12 tasks in the last 30
	// days."), "" when not known.
	Pin, Often string
	// SavedID is its saved row, which the receipts are counted by (0: none
	// yet), and Added when it was listed (zero when not known).
	SavedID int64
	// Sent is "Sent with 12 tasks in the last 30 days." on its row, "" when
	// not known.
	Sent  string
	Added time.Time
	// Stale: not sent in the last 30 days, and listed that long (NotUsed).
	Stale bool
	// Rows and Texts are the version agents get, one that waits, and what
	// it changes, as the page draws them.
	Rows  []ui.Row
	Texts []ui.PanelText
}

// DocKey names a document's panel by what it is, so it stays the same while
// the list around it changes.
func DocKey(r agentrules.Reference) string { return Of(DocID, Print(r.Key())) }

// Must is whether agents must read it, and who says so when the repository
// doesn't.
func (d Doc) Must() (must bool, from string) { return d.Ref.MustRead || d.MustFrom != "", d.MustFrom }

func (d Doc) value() string {
	switch must, _ := d.Must(); {
	case d.NotSent != "":
		return "Not sent"
	case d.Problem != "":
		return "Can't be read"
	case d.Empty:
		return "Empty"
	case d.Waiting:
		return "New version"
	case must:
		return "Always read"
	}
	return "When useful"
}

// NoText is what an empty document says on its row and its panel.
const NoText = "Mergepace found no text in it, so agents get only its title. Check its address, or remove it."

// Named is r with the title the document has itself, unless a person gave it
// one: read is "" for a document with no title of its own.
func Named(r agentrules.Reference, read string) agentrules.Reference {
	if t := shortTitle(read); t != "" && !r.IsSkill() && r.Source != "git" && (r.Title == "" || r.Title == DocTitle(r.Address)) {
		r.Title = t
	}
	return r
}

// shortTitle is a title on one line, as long as a reference's may be.
func shortTitle(t string) string { return wording.AtWord(t, agentrules.MaxTitleChars) }

// NotSent is what a document of app, which has no connection that serves the
// repository, says.
func NotSent(app string) string {
	return "Agents don't get it: " + app + " isn't connected for this repository."
}

// DocTitle is the title of a document nobody named: the last part of its
// address.
func DocTitle(address string) string {
	address = strings.TrimSpace(address)
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		if last := path.Base(u.Path); last != "." && last != "/" {
			return last
		}
		return u.Host
	}
	if _, in, ok := strings.Cut(address, ":"); ok && in != "" {
		address = in
	}
	address, _, _ = strings.Cut(address, "@")
	if last := path.Base(address); last != "." && last != "/" {
		return last
	}
	return address
}

// Placed is r at address, read for what it is: a web address is a web page and
// a repository's file is a file, whatever was said. here is the repository a
// file with no repository in its address is in.
func Placed(r agentrules.Reference, address, here string) agentrules.Reference {
	old := DocTitle(r.Address)
	r.Address = strings.TrimSpace(address)
	switch meant := Guess(r.Address); {
	case r.IsSkill():
	case meant.Kind == MeantPage && appOf(&r):
	case inApp(r):
	case meant.Kind == MeantPage:
		r.Source, r.Address = "web", meant.Address
		if page, plain := strings.CutPrefix(meant.Address, "http://"); plain {
			r.Address = "https://" + page // the only way pages are read
		}
	case meant.Kind == MeantFile:
		r.Source, r.Address = "git", InRepo(meant.Address, here)
	case r.Source == WhereAny:
		r.Source = "git" // its check says what an address looks like
	}
	if !r.IsSkill() && (r.Title == "" || r.Title == old) {
		r.Title = DocTitle(r.Address)
	}
	return r
}

// appOf gives r to the app its address belongs to, when only that app can
// read it, and reports whether it did.
func appOf(r *agentrules.Reference) bool {
	app, ok := sources.AppOf(r.Address)
	if ok {
		r.Source = app.Name()
	}
	return ok
}

// inApp reports whether r is a page of an app the workspace connected.
func inApp(r agentrules.Reference) bool {
	src, ok := sources.Default.Lookup(r.Source)
	return ok && r.Source != "git" && r.Source != "web" && src.Check(r.Address) == nil
}

// InRepo is a file's address with here, the repository it is in when it names
// none.
func InRepo(address, here string) string {
	if here == "" || strings.Contains(address, ":") || strings.HasSuffix(address, ".wiki") {
		return address
	}
	return here + ":" + address
}

// Docs is the list in the panel of the documents and skills, those that can't
// be read first, and how many from above (unused) agents don't get here.
func (d Desk) Docs(p *ui.Panel, docs []Doc, unused int) {
	docs = slices.Clone(docs)
	slices.SortStableFunc(docs, func(a, b Doc) int { return cmp.Compare(onOff(a.Problem == ""), onOff(b.Problem == "")) })
	for _, x := range docs {
		row := ui.Row{Title: x.Ref.Title, Line: x.Place, Value: x.value()}
		if x.From != "" {
			row.Line = "From " + x.From + ". " + x.Place
		}
		row.Line = join(row.Line, x.Sent)
		if x.NotSent != "" {
			row.Tone, row.Line = ui.ToneWarn, join(row.Line, NotSent(x.NotSent))
		} else if x.Problem != "" {
			row.Tone, row.Details = ui.ToneWarn, []string{x.Problem}
		} else if x.Empty {
			row.Tone, row.Details = ui.ToneWarn, []string{NoText}
		}
		if x.ID != "" {
			row.Action = &ui.Action{Label: "Open", Aria: "Open " + x.Ref.Title, Href: d.At.Open(x.ID), Get: d.At.Panel(x.ID), Target: "#panel"}
		}
		p.Rows = append(p.Rows, row)
	}
	if stale := slices.DeleteFunc(slices.Clone(docs), func(x Doc) bool { return !x.Stale }); len(stale) > 0 {
		titles := make([]string, len(stale))
		for i, x := range stale {
			titles[i] = x.Ref.Title
		}
		p.Rows = append(p.Rows, ui.Row{Title: "Not used lately", Line: "Not sent to any task in 30 days: " + wording.AndList(titles) + ".", Value: wording.Count(len(stale), "document", "documents")})
	}
	if unused > 0 {
		p.Rows = append(p.Rows, ui.Row{Title: wording.Count(unused, "document from above isn't", "documents from above aren't") + " for this repository", Line: "Agents don't get them here.", Value: "Not used"})
	}
}

// ConnectField is the app a form of "Paste an address" connects first.
const ConnectField = "connect"

// ConnectApp is an app that has to be connected, or let, before a document of
// it can be added: what the panel says, the fields its key is typed in, and
// whether the person may (May; Else is what anyone else does).
type ConnectApp struct {
	Name, Title, Says string
	Fields            template.HTML
	// Lets: it is connected, and only has to be let for this repository.
	Lets, May bool
	Else      string
	// Form is the workspace's own form, for what this panel can't ask.
	Form *ui.Action
}

// Address is the form that adds a document by its address: a page, a file or
// a skill the picker can't list. The address comes first, as it says the rest:
// a page of an app that isn't connected asks for the app's key, and nothing
// else.
func (d Desk) Address(p *ui.Panel, from []Source) {
	address := ui.PanelField{Name: AddressField, Label: "Its address", Value: d.was(AddressField, ""), Placeholder: "https://docs.example.com/handbook",
		Hint: "In a repository: acme/handbook:docs/rules.md, one you can read yourself.", Wrong: p.Problem != "", First: true}
	if c := d.Connect; c != nil {
		address.Hint, address.Wrong = "", false
		p.Fields, p.About, p.Cost = []ui.PanelField{address}, c.Says, ""
		switch {
		case c.Form != nil:
			p.Main = c.Form
		case !c.May:
			p.Note = c.Else
		default:
			label := "Connect " + c.Title + " and add it"
			if c.Lets {
				label = "Let it use " + c.Title + " and add it"
			}
			p.Inside = c.Fields
			p.Groups = []ui.Choices{mustRead(MustField, d.was(MustField, "off") == "on")}
			p.Save = &ui.Action{Label: label, Post: d.Base + toldPath, Fields: hidden("action", "add_doc", "v", d.Told, WhereField, WhereApp, AppField, c.Name, ConnectField, c.Name)}
		}
		return
	}
	where := ui.Choices{Name: WhereField, Label: "What is it?", Items: []ui.Choice{{Value: WhereAny, Title: "A page or a file", Line: "Mergepace sees which from its address."}}}
	var apps []Source
	for _, s := range from {
		if s.Name != "git" && s.Name != "web" {
			apps = append(apps, s)
		}
	}
	where.Items = append(where.Items, ui.Choice{Value: WhereSkill, Title: "It is a skill", Line: "A folder with a SKILL.md, in a repository."})
	switch len(apps) {
	case 0:
	case 1:
		where.Items = append(where.Items, ui.Choice{Value: apps[0].Name, Title: "In " + apps[0].Title})
	default:
		which := ui.PanelField{Name: AppField, Label: "Which app, if it is in one"}
		now := d.was(AppField, apps[0].Name)
		var titles []string
		for _, a := range apps {
			titles = append(titles, a.Title)
			which.Options = append(which.Options, ui.PanelOption{Value: a.Name, Text: a.Title, On: a.Name == now})
		}
		where.Items = append(where.Items, ui.Choice{Value: WhereApp, Title: "In another app", Line: wording.OrList(titles) + "."})
		p.Fields = append(p.Fields, which)
	}
	now := d.was(WhereField, WhereAny)
	if now == "git" || now == "web" {
		now = WhereAny
	}
	for i := range where.Items {
		where.Items[i].On = where.Items[i].Value == now
	}
	must := d.was(MustField, "off")
	p.Groups = []ui.Choices{where, mustRead(MustField, must == "on")}
	p.Fields = append(p.Fields, address, ui.PanelField{Name: WhenField, Label: "For a skill: when do agents use it?", Value: d.was(WhenField, ""), Placeholder: "Before fixing any failing test"})
	d.Scope.Ask(p, ScopeDoc, d.was(ScopeField, ""))
	p.Save = &ui.Action{Label: "Add it", Post: d.Base + toldPath, Fields: hidden("action", "add_doc", "v", d.Told)}
}

func mustRead(name string, on bool) ui.Choices {
	return ui.Choices{Name: name, Label: "Agents must read this", Items: []ui.Choice{
		{Value: "off", Title: "Only when useful", On: !on}, {Value: "on", Title: "Always", Line: "Before each task it is for.", On: on}}}
}

// Doc is the panel of one of the repository's documents or skills.
func (d Desk) Doc(p *ui.Panel, x Doc) {
	p.ID, p.Title, p.About = x.ID, x.Ref.Title, x.Place
	p.Back = &ui.Action{Label: "Back", Href: d.At.Open("docs2"), Get: d.At.Panel("docs2")}
	if x.Ref.IsSkill() {
		p.Cost = "A skill for " + RolesText(x.Ref.Roles) + ". Agents use it: " + x.Ref.When
	}
	p.Rows, p.Texts = x.Rows, x.Texts
	must, above := x.Must()
	switch {
	case above != "":
		p.Now = "Agents must always read it. Set by " + above + "."
	case must:
		p.Now = "Agents must always read it"
	default:
		p.Now = "Agents read it when it is useful"
	}
	if !d.May {
		return
	}
	at := "." + strconv.Itoa(x.At)
	p.Fields = []ui.PanelField{{Name: "ref_title" + at, Label: "Its name", Value: d.was("ref_title"+at, x.Ref.Title), First: true},
		{Name: "ref_address" + at, Label: "Its address", Value: d.was("ref_address"+at, x.Ref.Address), First: true, Wrong: p.Problem != ""}}
	if x.Moved != "" && p.Problem == "" {
		p.Main = &ui.Action{Label: "Use the new address", Post: d.Base + toldPath, Target: "#panel", Primary: true,
			Fields: hidden("action", "save", "v", d.Told, "ref_address"+at, x.Moved)}
	}
	if above == "" { // one set above has no control here
		p.Groups = append(p.Groups, mustRead("ref_must"+at, d.was("ref_must"+at, onOff(must)) == "on"))
	}
	fields := hidden("action", "save", "v", d.Told)
	if must && above == "" { // off shows nothing more
		p.Groups = append(p.Groups, version("ref_version"+at, d.was("ref_version"+at, x.Ref.Version), x.Pin))
		p.Fields = append(p.Fields, ui.PanelField{Name: "ref_files" + at, Label: "Only for tasks that change these files", Area: true,
			Value: d.was("ref_files"+at, strings.Join(x.Ref.Files, "\n")), Placeholder: "internal/store/**", Hint: "One per line. Empty is every task."})
		fields = append(fields, hidden("ref_opts"+at, "1")...)
		if x.Often != "" {
			p.Cost = strings.TrimSpace(p.Cost + " " + x.Often)
		}
	}
	if x.Ref.MustRead && !x.Ref.IsSkill() {
		g := readers("ref_role"+at, d.was("ref_role"+at, strings.Join(x.Ref.Roles, ",")))
		g.Label = "Who must read it?"
		p.Groups = append(p.Groups, g)
		fields = append(fields, hidden("ref_roles"+at, "1")...)
	}
	p.Save = &ui.Action{Label: "Save", Post: d.Base + toldPath, Fields: fields}
	p.Second = &ui.Action{Label: "Remove it", Danger: true, Aria: "Remove " + x.Ref.Title, Post: d.Base + toldPath, Target: "#panel",
		Fields: hidden("action", "save", "v", d.Told, "ref_remove"+at, "1")}
	if mv := d.Scope.Move(x.Ref.Title, d.Base+MovePath, MoveFields(ScopeDoc, Print(x.Ref.Key()), d.MovePrint, d.MoveLevel)...); mv != nil {
		p.Ways = append(p.Ways, mv)
	}
}

// version is the choice of which version agents get: "Follow the source"
// (the default) or "Stay on 4f2a91c". A newer version never moves a stay.
func version(name, now, pin string) ui.Choices {
	stay := "Stay on this version"
	if pin != "" {
		stay = "Stay on " + pin
	}
	follow := now != agentrules.VersionStay
	return ui.Choices{Name: name, Label: "Which version?", Items: []ui.Choice{
		{Value: agentrules.VersionFollow, Title: "Follow the source", On: follow},
		{Value: agentrules.VersionStay, Title: stay, Line: "A newer version waits until you take it.", On: !follow}}}
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// AgainDoc is what puts a removed document or skill back as it was.
func (d Desk) AgainDoc(r agentrules.Reference) []ui.Field {
	return hidden("action", "again_doc", "v", d.Told, "source", r.Source, AddressField, r.Address, "title", r.Title, "kind", r.Kind, "name", r.Name, WhenField, r.When,
		RoleField, strings.Join(r.Roles, ","), MustField, onOff(r.MustRead), "version", r.Version, "files", strings.Join(r.Files, "\n"))
}

// Question is an open question a decision can answer.
type Question struct {
	Number int
	Text   string
}

// Decisions is the panel of the decisions: the form that records one, then
// those that wait to be confirmed and the recorded ones.
func (d Desk) Decisions(p *ui.Panel, waiting, recorded []ui.Row, ask []Question, more bool) {
	for i := range waiting {
		waiting[i].Pill = &ui.Pill{Text: "To confirm", Tone: ui.ToneWarn}
	}
	p.Rows, p.RowsLast = append(waiting, recorded...), true
	if len(p.Rows) == 0 {
		p.Cost = "None recorded yet."
	}
	if more {
		p.Cost = "Only the newest are shown."
	}
	if !d.May {
		return
	}
	p.Fields = []ui.PanelField{{Name: "text", Label: "What was decided?", Value: d.was("text", ""), Placeholder: "When X, do Y.", Area: true,
		Hint: "Up to 1,000 characters, so that someone who wasn't there can follow it.", Wrong: p.Problem != ""}}
	if len(ask) > 0 {
		now := d.was("issue", "0")
		f := ui.PanelField{Name: "issue", Label: "Does it answer a question?", Options: []ui.PanelOption{{Value: "0", Text: "No", On: now == "0"}}}
		for _, q := range ask {
			n := strconv.Itoa(q.Number)
			f.Options = append(f.Options, ui.PanelOption{Value: n, Text: "#" + n + ": " + wording.Shorten(q.Text, 80), On: n == now})
		}
		p.Fields = append(p.Fields, f)
	}
	d.Scope.Ask(p, ScopeDecision, d.was(ScopeField, ""))
	p.Save = &ui.Action{Label: "Record it", Post: d.Base + "/decisions"}
}

// Code adds what agents get about the code to its panel; without a text, why
// says there is none.
func Code(p *ui.Panel, text, why string) {
	if text == "" {
		p.Cost = why
		return
	}
	p.Texts = []ui.PanelText{{Title: "What agents get", Text: text}}
}
