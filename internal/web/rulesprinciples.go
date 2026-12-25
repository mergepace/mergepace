package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
)

// Rules › Principles (docs/design/projects, "Principles: rules that are
// checked", "Screens"): the repository's own principles listed one line
// each, written, edited and removed on the Rules page without a reload, and
// the ones from the server above it shown read only, where a repository may
// only make them stricter (a stricter override). Starter packs add a set of
// principles in one click (#3493), and Undo after it takes out, in one
// step, the ones it added that nobody changed since (#3568). Applies to and
// Except in offer the repository's top folders as choices (#3568).

// principlesJump is ?open= that opens More settings on Principles.
const principlesJump = "principles"

// principlesMaxForm bounds a principle's form: its text, a few lists and
// the hidden copy an undo carries, with room to spare.
const principlesMaxForm = 64 << 10

// The actions of the Principles section.
const (
	principleSave     = "save"     // add (no id) or edit (id)
	principleRemove   = "remove"   // remove the principle named by id
	principleStricter = "stricter" // a stricter override for the inherited id
	principlePack     = "pack"     // add the starter pack named by pack
	principleUnpack   = "unpack"   // a pack's Undo: remove the blocks named by added
)

// packLine is one starter pack on the page: its lines say what each checks
// and what happens.
type packLine struct {
	ID, Title string
	Says      []string
	// Added: every line of it is already on the level.
	Added bool
}

// riskyRuleName is the name of the merge rule Security basics adds when the
// repository has none for risky files.
const riskyRuleName = "Risky files"

// hasRiskyRule says whether p already holds back risky files: a rule that
// touches the risky-files list and doesn't let an agent merge on its own.
func hasRiskyRule(p mergerule.Policy) bool {
	return slices.ContainsFunc(p.Rules, func(r mergerule.Rule) bool {
		return slices.Contains(r.When.Touches, mergerule.RiskyMarker) && r.Then.Kind != mergerule.AgentMerges
	})
}

// withRiskyRule is p with a risky-files rule (a reviewer agent must
// approve) when it has none: after the leading "nobody merges" lines (the
// tests line), so a failing test still holds. It is never looser: a rule
// is added, none removed or changed.
func withRiskyRule(p mergerule.Policy) (mergerule.Policy, bool) {
	if hasRiskyRule(p) {
		return p, false
	}
	i := 0
	for i < len(p.Rules) && p.Rules[i].Then.Kind == mergerule.Never {
		i++
	}
	rules := slices.Clone(p.Rules)
	rule := mergerule.Rule{Name: riskyRuleName, When: mergerule.Cond{Touches: []string{mergerule.RiskyMarker}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	p.Rules = slices.Insert(rules, i, rule)
	p.Preset = "" // no longer exactly the preset
	return p, true
}

// applyPacks is st with the packs named by ids added to its principles
// (and the risky-files merge rule turned on when a pack points to it and it
// is off), how many principles it added, and an error in the usual words
// when they don't fit the level's limits. A repository with no merge rules
// of its own (the server's) gets the rule only when the server's don't hold
// back risky files.
func applyPacks(st settings.Settings, ids []string) (next settings.Settings, added int, err error) {
	var packs []agentrules.Pack
	for _, id := range ids {
		p, ok := agentrules.PackByID(id)
		if !ok {
			return st, 0, errors.New("Mergepace doesn't know that pack. Reload the page and pick one from the list.")
		}
		packs = append(packs, p)
	}
	next = st
	next.AgentRules, added, err = agentrules.AddPacks("this repository", st.AgentRules, packs)
	if err != nil {
		return st, 0, err
	}
	risky := slices.ContainsFunc(packs, func(p agentrules.Pack) bool {
		return slices.ContainsFunc(p.Lines, func(l agentrules.PackLine) bool { return l.RiskyFilesRule })
	})
	if risky {
		base := mergerule.Default()
		if st.Merge != nil {
			base = *st.Merge
		}
		if p, changed := withRiskyRule(base); changed {
			next.Merge = &p
		}
	}
	return next, added, nil
}

// packLines are the starter packs for a level whose blocks are blocks.
func packLines(blocks []agentrules.Block) []packLine {
	var out []packLine
	for _, p := range agentrules.Packs() {
		l := packLine{ID: p.ID, Title: p.Title, Added: true}
		for _, pl := range p.Lines {
			l.Says = append(l.Says, pl.Says)
			if !slices.ContainsFunc(blocks, func(b agentrules.Block) bool { return b.Title == pl.Block.Title }) {
				l.Added = false
			}
		}
		out = append(out, l)
	}
	return out
}

// ruleKind is one choice of "The rule": a rule check from a list, with the
// one or two fields it takes.
type ruleKind struct {
	Value principles.Kind
	Label string
	// Uses names the field it takes: "number", "paths", "text" or "".
	Uses string
}

// ruleKinds are the rule checks a person can pick, in plain words.
var ruleKinds = []ruleKind{
	{principles.CodeWithoutTests, "Code changed without tests", ""},
	{principles.CodeWithoutDocs, "Files changed without a change in these docs", "paths"},
	{principles.OutsidePaths, "A file outside the task's Paths changed", ""},
	{principles.MaxLines, "More lines changed than the number", "number"},
	{principles.MaxFiles, "More files changed than the number", "number"},
	{principles.Touches, "A file in these paths changed", "paths"},
	{principles.OnlyIn, "A file outside these paths changed", "paths"},
	{principles.AddsPattern, "A line added that holds this text", "text"},
}

// whenFailsChoice is one of "When it fails".
type whenFailsChoice struct{ Value, Label, Hint string }

// whenFailsChoices are the choices a person writes, least strict first,
// without Advise (that is no check).
var whenFailsChoices = []whenFailsChoice{
	{agentrules.Warn, "Warn", "shown on the merge rules check; the merge goes ahead"},
	{agentrules.BlockMerge, "Block merge", "no merge until a newer commit passes"},
	{agentrules.SendBack, "Send back", "Block merge, and a builder is sent to fix it"},
}

// principleForm is the fields of writing or editing one principle, as
// sent. It is also the hidden copy a question or an Undo sends back.
type principleForm struct {
	// ID is the principle's own id ("p3"); empty for a new one. For a
	// stricter override it is the full id ("server:p1").
	ID                string
	Title, Text       string
	CheckedBy         string
	Kind              string
	Number            string
	Paths, Pattern    string
	Regexp            bool
	WhenFails         string
	AppliesTo, Except string
	// Pack names the starter pack (pack, and unpack's Saved line); Added
	// is unpack's list: a fingerprint (blockPrint) of each block the pack
	// added, space-separated, so only the ones nobody changed since go.
	Pack, Added string
	// TitleError and so on are each field's problem.
	TitleError, TextError, RuleError string
	// Folders: the form offers the repository's top folders as choices
	// (withFolders) for Applies to and Except in; each then holds the
	// ticked choices (AppliesPicks, ExceptPicks) and, folded under "Other
	// folder", the rest as typed (AppliesOther, ExceptOther). Shown only,
	// never sent back as such: the choices come back as applies_to_pick
	// and except_in_pick, read together with the typed rest.
	Folders                   bool
	AppliesPicks, ExceptPicks []principleFolder
	AppliesOther, ExceptOther string
}

// principleFolder is one of the repository's top folders offered for Applies
// to or Except in: ticking it saves Value, as typing it would.
type principleFolder struct {
	Name, Value string
	On          bool
}

// maxFolderChoices caps the top folders offered: the rest are typed under
// "Other folder".
const maxFolderChoices = 30

// withFolders offers folders (the repository's top folders) as choices on
// f: a value of Applies to or Except in that is one of them is ticked, the
// rest stays typed under "Other folder". Without folders it changes
// nothing, and the fields stay typed as before.
func (f *principleForm) withFolders(folders []pickerFolder) {
	if len(folders) == 0 {
		return
	}
	folders = folders[:min(len(folders), maxFolderChoices)]
	split := func(v string) ([]principleFolder, string) {
		vals := splitList(v)
		var picks []principleFolder
		for _, fo := range folders {
			picks = append(picks, principleFolder{Name: fo.Name + "/", Value: fo.Value, On: slices.Contains(vals, fo.Value)})
		}
		var other []string
		for _, x := range vals {
			if !slices.ContainsFunc(folders, func(fo pickerFolder) bool { return fo.Value == x }) {
				other = append(other, x)
			}
		}
		return picks, strings.Join(other, "\n")
	}
	f.Folders = true
	f.AppliesPicks, f.AppliesOther = split(f.AppliesTo)
	f.ExceptPicks, f.ExceptOther = split(f.Except)
}

// topFolders are repo's top folders for the principle form, from the tree
// the Rules page reads anyway (cachedRiskyTree: the cached one, or one read
// within a short wait at background priority); none when it can't be read.
func (s *Server) topFolders(ctx context.Context, repo string) []pickerFolder {
	t, ok := s.cachedRiskyTree(ctx, repo)
	if !ok || t == nil {
		return nil
	}
	return t.under("", 1)
}

// pickedList is the ticked choices of name+"_pick" then the typed list of
// name, one per line, each once: the choices save the same value as typing
// them.
func pickedList(r *http.Request, name string) string {
	var out []string
	for _, v := range append(slices.Clone(r.PostForm[name+"_pick"]), splitList(r.PostFormValue(name))...) {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return strings.Join(out, "\n")
}

// sameFolders says whether a and b hold the same paths, in any order: an edit
// that only reorders them (ticking a choice puts it first) keeps the old
// order.
func sameFolders(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// blockPrint is a short fingerprint of b as saved (its id included), for a
// pack's Undo: a block changed since no longer matches.
func blockPrint(b agentrules.Block) string {
	j, _ := json.Marshal(b)
	sum := sha256.Sum256(j)
	return hex.EncodeToString(sum[:12])
}

// packPrints are the fingerprints of the blocks of after that weren't in
// before (as many times as they were): the blocks a pack added.
func packPrints(before, after []agentrules.Block) []string {
	had := map[string]int{}
	for _, b := range before {
		had[blockPrint(b)]++
	}
	var out []string
	for _, b := range after {
		p := blockPrint(b)
		if had[p] > 0 {
			had[p]--
			continue
		}
		out = append(out, p)
	}
	return out
}

// removePrints is blocks without one block for each fingerprint of prints
// (the first one matching), and how many it removed: blocks changed since
// match none and stay.
func removePrints(blocks []agentrules.Block, prints []string) ([]agentrules.Block, int) {
	want := map[string]int{}
	for _, p := range prints {
		want[p]++
	}
	out := make([]agentrules.Block, 0, len(blocks))
	n := 0
	for _, b := range blocks {
		if p := blockPrint(b); want[p] > 0 {
			want[p]--
			n++
			continue
		}
		out = append(out, b)
	}
	return out, n
}

// maxPackPrints bounds unpack's list: more than any pack has.
const maxPackPrints = 20

// readPrints reads unpack's list; ok false when it isn't one.
func readPrints(v string) ([]string, bool) {
	prints := strings.Fields(v)
	if len(prints) == 0 || len(prints) > maxPackPrints {
		return nil, false
	}
	for _, p := range prints {
		if _, err := hex.DecodeString(p); err != nil || len(p) != 24 {
			return nil, false
		}
	}
	return prints, true
}

// principleLine is one principle in the list.
type principleLine struct {
	ID    string // own: "p3"; inherited: "server:p1"
	Title string
	How   string // how it's checked, in words
	Fails string // when it fails: "Warn", ...
	From  string // which level
	// Own: the repository's. Otherwise inherited, and only stricter.
	Own bool
	// Stricter says an override from this repository makes it stricter
	// than where it is set (Base is that level's own value, as a name).
	Stricter bool
	Base     string
	// Choices are the stricter values an inherited principle can take
	// (empty when nothing is stricter), Current the value the override
	// holds ("" for none).
	Choices []whenFailsChoice
	Current string
	// Text is shown folded for the reader.
	Text string
}

// principleUndo is what "Undo" sends: the opposite save.
type principleUndo struct {
	Action string
	Form   principleForm
}

// principlesView is the Principles section.
type principlesView struct {
	Repo    string
	CanEdit bool
	Note    string
	// Version is the version of the repository's own principles and
	// overrides shown, sent with every save: a save from a page that is out
	// of date saves nothing.
	Version string
	Lines   []principleLine
	// Packs are the starter packs, with Add from a pack.
	Packs []packLine
	// Edit is the form shown open: a new principle (ID empty) or one's
	// edit; nil when none is open.
	Edit *principleForm
	// Kinds and Fails are the choices of the form.
	Kinds []ruleKind
	Fails []whenFailsChoice
	// Saved is "Saved: X → Y" after a save, with Undo.
	Saved string
	Undo  *principleUndo
	// Problem is why a save saved nothing; Stale: the page was out of date.
	Problem string
	Stale   bool
	// Looser are the "Looser:" lines of a save not made yet; Ask is what
	// "Use it" sends back with Confirm and AskAction.
	Looser             []string
	Confirm, AskAction string
	Ask                *principleForm
	// Unchanged: the save changed nothing.
	Unchanged bool
}

// ownPrinciples are the principles among blocks: their positions.
func principleIndex(blocks []agentrules.Block, id string) int {
	return slices.IndexFunc(blocks, func(b agentrules.Block) bool { return b.IsPrinciple() && b.ID == id })
}

// principlesVersion is the version of st's own principles and overrides.
func principlesVersion(st settings.Settings) string {
	b, _ := json.Marshal(struct {
		B []agentrules.Block
		O []agentrules.Override
	}{st.AgentRules, st.PrincipleOverrides})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// checkWords says a rule check in plain words.
func checkWords(c *principles.Check) string {
	if c == nil {
		return ""
	}
	list := func(p []string) string {
		if len(p) == 0 {
			return "these paths"
		}
		return strings.Join(p, ", ")
	}
	switch c.Kind {
	case principles.CodeWithoutTests:
		return "code changed without tests"
	case principles.CodeWithoutDocs:
		return "files changed without a change in " + list(c.Paths)
	case principles.OutsidePaths:
		return "a file outside the task's Paths changed"
	case principles.MaxLines:
		return "more than " + strconv.Itoa(c.Max) + " lines changed"
	case principles.MaxFiles:
		return "more than " + strconv.Itoa(c.Max) + " files changed"
	case principles.Touches:
		return "a file in " + list(c.Paths) + " changed"
	case principles.OnlyIn:
		return "a file outside " + list(c.Paths) + " changed"
	case principles.AddsPattern:
		return "a line added that holds “" + c.Pattern + "”"
	}
	return "a rule"
}

// howChecked says how a principle is checked, in plain words.
func howChecked(p agentrules.Principle) string {
	switch p.CheckedBy {
	case agentrules.ByReviewer:
		return "checked by the reviewer"
	case agentrules.ByBoth:
		if w := checkWords(p.Check); w != "" {
			return "checked by a rule (" + w + ") and the reviewer"
		}
		return "checked by a rule and the reviewer"
	case agentrules.ByRule:
		if w := checkWords(p.Check); w != "" {
			return "checked by a rule: " + w
		}
		return "checked by a rule"
	}
	return "not checked"
}

// principleSummary is a principle in a Saved line: how it's checked, then
// what happens when it fails.
func principleSummary(b agentrules.Block) string {
	return howChecked(b.Principle) + ", " + agentrules.WhenFailsName(b.Fails())
}

// formOf is the form fields of a principle block, for edit and undo.
func formOf(b agentrules.Block) principleForm {
	f := principleForm{ID: b.ID, Title: b.Title, Text: b.Text, CheckedBy: b.CheckedBy, WhenFails: b.Fails(),
		AppliesTo: strings.Join(b.AppliesTo, "\n"), Except: strings.Join(b.ExceptIn, "\n")}
	if c := b.Check; c != nil {
		f.Kind, f.Paths, f.Pattern, f.Regexp = string(c.Kind), strings.Join(c.Paths, "\n"), c.Pattern, c.Regexp
		if c.Max > 0 {
			f.Number = strconv.Itoa(c.Max)
		}
	}
	return f
}

// readPrincipleForm reads the form's fields.
func readPrincipleForm(r *http.Request) principleForm {
	v := r.PostFormValue
	return principleForm{ID: strings.TrimSpace(v("id")), Title: strings.TrimSpace(v("title")), Text: strings.TrimSpace(v("text")),
		CheckedBy: v("checked_by"), Kind: v("kind"), Number: strings.TrimSpace(v("number")), Paths: v("paths"),
		Pattern: v("pattern"), Regexp: v("regexp") == "yes", WhenFails: v("when_fails"),
		AppliesTo: pickedList(r, "applies_to"), Except: pickedList(r, "except_in"),
		Pack: v("pack"), Added: v("added")}
}

// block is the principle the form describes, with the first problem on
// its own field (set on f) and "" for none. A hand-written principle fails
// as Warn unless it picks another.
func (f *principleForm) block() (agentrules.Block, bool) {
	b := agentrules.Block{Title: f.Title, Text: f.Text}
	ok := true
	if f.Title == "" {
		f.TitleError, ok = "Give it a short title.", false
	}
	if f.Text == "" {
		f.TextError, ok = "Say it in a sentence or two. Agents and the reviewer read this.", false
	}
	switch f.CheckedBy {
	case agentrules.ByReviewer, agentrules.ByRule, agentrules.ByBoth:
	default:
		f.RuleError, ok = "Pick who checks it.", false
	}
	b.CheckedBy = f.CheckedBy
	b.WhenFails = f.WhenFails
	if b.WhenFails == "" {
		b.WhenFails = agentrules.Warn
	}
	b.AppliesTo, b.ExceptIn = splitList(f.AppliesTo), splitList(f.Except)
	if f.CheckedBy == agentrules.ByRule || f.CheckedBy == agentrules.ByBoth {
		c := principles.Check{Kind: principles.Kind(f.Kind)}
		uses := ""
		for _, k := range ruleKinds {
			if k.Value == c.Kind {
				uses = k.Uses
			}
		}
		switch {
		case !slices.ContainsFunc(ruleKinds, func(k ruleKind) bool { return k.Value == c.Kind }):
			f.RuleError, ok = "Pick the rule it is checked by.", false
		case uses == "number":
			n, err := strconv.Atoi(f.Number)
			if err != nil || n < 1 {
				f.RuleError, ok = "Give the number: a whole number, 1 or more.", false
			}
			c.Max = n
		case uses == "paths":
			c.Paths = splitList(f.Paths)
			if len(c.Paths) == 0 {
				f.RuleError, ok = "Pick or type the paths this rule looks at.", false
			}
		case uses == "text":
			c.Pattern, c.Regexp = f.Pattern, f.Regexp
			if strings.TrimSpace(c.Pattern) == "" {
				f.RuleError, ok = "Give the text to look for.", false
			}
		}
		b.Check = &c
	}
	if ok {
		if err := agentrules.Check("this repository", []agentrules.Block{b}); err != nil {
			f.RuleError, ok = err.Error(), false
		}
	}
	return b, ok
}

// principlesViewFor is the section for the Rules form sf as saved. ?edit=
// opens a principle ("new" for a new one) on a GET.
func (s *Server) principlesViewFor(r *http.Request, repo string, sf *settingsForm) *principlesView {
	if s.Settings == nil || sf == nil {
		return nil
	}
	st := sf.Settings
	v := &principlesView{Repo: repo, CanEdit: sf.CanEdit && !sf.Loading && !sf.Moving, Version: principlesVersion(st),
		Kinds: ruleKinds, Fails: whenFailsChoices, Packs: packLines(st.AgentRules)}
	switch {
	case sf.CanEdit && sf.Loading:
		v.Note = "Saved settings are still loading. Try again in a minute."
	case sf.CanEdit && sf.GivenUp:
		v.Note = givenUpNote
	case sf.CanEdit && sf.Moving:
		v.Note = "This repository's settings are being moved just now. Try again in a minute."
	}
	for _, a := range s.principlesAbove(r, repo, sf.CanEdit) {
		l := principleLine{ID: a.ID, Title: a.Title, How: howChecked(a.Principle), Fails: agentrules.WhenFailsName(a.WhenFails),
			From: ruleLevelWords(a.From), Text: a.Text}
		for _, o := range st.PrincipleOverrides {
			if o.Principle == a.ID {
				l.Current = o.WhenFails
				if agentrules.Strictness(o.WhenFails) > agentrules.Strictness(a.WhenFails) {
					l.Stricter, l.Base, l.Fails = true, l.Fails, agentrules.WhenFailsName(o.WhenFails)
				}
			}
		}
		for _, c := range whenFailsChoices {
			if agentrules.Strictness(c.Value) > agentrules.Strictness(a.WhenFails) {
				l.Choices = append(l.Choices, c)
			}
		}
		v.Lines = append(v.Lines, l)
	}
	for _, b := range st.AgentRules {
		if b.IsPrinciple() {
			v.Lines = append(v.Lines, principleLine{ID: b.ID, Title: b.Title, How: howChecked(b.Principle),
				Fails: agentrules.WhenFailsName(b.Fails()), From: "this repository", Own: true, Text: b.Text})
		}
	}
	if r != nil && r.Method == http.MethodGet && v.CanEdit {
		switch e := r.URL.Query().Get("edit"); e {
		case "":
		case "new":
			v.Edit = &principleForm{CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn}
		default:
			if i := principleIndex(st.AgentRules, e); i >= 0 {
				f := formOf(st.AgentRules[i])
				v.Edit = &f
			}
		}
		if v.Edit != nil {
			v.Edit.withFolders(s.topFolders(r.Context(), repo))
		}
	}
	return v
}

// principlesAbove are the principles in force from the levels above the
// repository (server, organization, project), each as that level sets it,
// before this repository's own stricter overrides: the ones it may make
// stricter here. When the organization's and project's can't be read, only
// the server's are listed, as allRulesFor does. So are they for a viewer
// whose read-level answer wouldn't carry them ("Rules text on public
// repositories", as readerRules): on a repository that isn't private now (or
// whose visibility can't be read), the organization's and project's go only
// to its admins and people with live write (refsShown), so an id from those
// levels is refused to the rest too.
func (s *Server) principlesAbove(r *http.Request, repo string, canEdit bool) []agentrules.Rule {
	ctx := r.Context()
	server := agentrules.Server(s.Settings.Base.AgentRules)
	above := []agentrules.Level{server}
	shown := s.refsShown(r, repo, &settingsForm{CanEdit: canEdit})
	if !shown { // the visibility may be a read of the code host: only when it decides
		private, known := s.repoPrivate(ctx, repo)
		shown = known && private
	}
	if shown {
		if lv, ok := s.rulesLevels(ctx, repo, server); ok && len(lv) >= 3 {
			above = lv[:3]
		}
	}
	var out []agentrules.Rule
	for _, r := range agentrules.Stack(above...) {
		if r.ID != "" {
			out = append(out, r)
		}
	}
	return out
}

// ruleLevelWords names the level a rule is from, as the list and "As set by"
// say it.
func ruleLevelWords(f agentrules.From) string {
	switch f.Level {
	case agentrules.LevelServer:
		return "this server"
	case agentrules.LevelOrganization:
		if f.Name == "" {
			return "your organization"
		}
		return "organization " + f.Name
	case agentrules.LevelProject:
		if f.Name == "" {
			return "your project"
		}
		return "project " + f.Name
	}
	return f.Level
}

// principleSaved says a save in a Saved line, and what undoes it.
func principleSaved(action string, was, now *agentrules.Block, newID string) (text string, undo principleUndo) {
	switch {
	case action == principleRemove && was != nil:
		return "Saved: “" + was.Title + "” → removed", principleUndo{principleSave, func() principleForm { f := formOf(*was); f.ID = ""; return f }()}
	case was == nil && now != nil:
		return "Saved: “" + now.Title + "” → added: " + principleSummary(*now), principleUndo{principleRemove, principleForm{ID: newID}}
	case was != nil && now != nil:
		return "Saved: “" + now.Title + "”: " + principleSummary(*was) + " → " + principleSummary(*now), principleUndo{principleSave, formOf(*was)}
	}
	return "Saved.", principleUndo{}
}

// savePrinciples is POST /r/<owner>/<name>/rules/principles: Save (action
// save, a new principle or, with id, an edit), Remove (action remove, with
// id) and a stricter override of an inherited one (action stricter, with
// the full id and when_fails; empty goes back to the level's own). Admin
// access is checked again here, whatever the page showed. The save is made
// only when the version sent (v) is still the one in force, read under the
// settings lock; one that could let a pull request pass that failed before
// shows the "Looser:" lines first and saves only when "Use it" sends them
// back (confirm), then becomes a Needs-you item for admins as other rule
// saves do (docs/design/ui, "Layout (amendment, 2026-11-20)").
func (s *Server) savePrinciples(w http.ResponseWriter, r *http.Request) {
	w = s.hxRulesBody(w, r)
	if s.Settings == nil {
		http.NotFound(w, r)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, principlesMaxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	action := r.PostFormValue("action")
	form := readPrincipleForm(r)
	show := func(code int, edit func(v *principlesView)) {
		sf := s.formFor(r, repo)
		v := s.principlesViewFor(r, repo, sf)
		if v != nil {
			edit(v)
			if v.Edit != nil && !v.Edit.Folders {
				v.Edit.withFolders(s.topFolders(r.Context(), repo))
			}
		}
		sf.Principles = v
		mf := s.newMergeForm(r, repo)
		mf.Jump = principlesJump
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		w.WriteHeader(code)
		s.renderRules(w, r, repo, mf, sf)
	}
	problem := func(code int, msg string) {
		show(code, func(v *principlesView) {
			v.Problem = msg
			if action == principleSave {
				v.Edit = &form
			}
		})
	}
	if ok, p := s.mayEdit(r.Context(), r, repo); !ok {
		if p != "" {
			problem(http.StatusServiceUnavailable, p)
			return
		}
		problem(http.StatusForbidden, "Nothing was saved: only the repository's admins can change principles.")
		return
	}
	if !s.settingsReady() {
		problem(http.StatusServiceUnavailable, "Nothing was saved: saved settings are still loading. Try again in a minute.")
		return
	}
	if _, _, err := s.editChecked(r.Context(), repo); editStop(err) {
		problem(http.StatusServiceUnavailable, "Nothing was saved: "+err.Error())
		return
	}
	var newBlock agentrules.Block
	var above []agentrules.Rule // a stricter override: the principles it may name
	switch action {
	case principleSave:
		b, ok := form.block()
		if !ok {
			show(http.StatusUnprocessableEntity, func(v *principlesView) {
				v.Problem, v.Edit = "Nothing was saved. Fix what is marked and save again.", &form
			})
			return
		}
		newBlock = b
	case principleRemove:
		if form.ID == "" {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
			return
		}
	case principleStricter:
		above = s.principlesAbove(r, repo, s.canEdit(r.Context(), r, repo))
		i := slices.IndexFunc(above, func(a agentrules.Rule) bool { return a.ID == form.ID })
		if i < 0 || (form.WhenFails != "" && (!slices.Contains(agentrules.WhenFailsOrder, form.WhenFails) ||
			agentrules.Strictness(form.WhenFails) <= agentrules.Strictness(above[i].WhenFails))) {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
			return
		}
	case principlePack:
		if _, ok := agentrules.PackByID(r.PostFormValue("pack")); !ok {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
			return
		}
	case principleUnpack:
		_, okPack := agentrules.PackByID(form.Pack)
		if _, ok := readPrints(form.Added); !ok || !okPack {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
			return
		}
	default:
		problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
		return
	}
	sent, confirm := r.PostFormValue("v"), postedConfirm(r)
	by, at := s.user(r), s.Now().UTC()
	type result int
	const (
		saved result = iota
		unchanged
		stale
		ask
		refused
	)
	var (
		out                      result
		packAdded                int
		packRisky                bool
		packErr                  error
		packPrinted              []string
		unpacked, unpackKept     int
		lines                    []string
		was, now                 *agentrules.Block
		before                   []agentrules.Block // the blocks before a pack was added
		overrideTo, prevOverride string
	)
	_, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		lines, was, now = nil, nil, nil
		// A pack's Undo removes only blocks that match what the pack added
		// (blockPrint), so a change made since leaves those alone and needs
		// no version.
		if action != principleUnpack && principlesVersion(*st) != sent {
			out = stale
			return
		}
		next := *st
		next.AgentRules = slices.Clone(st.AgentRules)
		next.PrincipleOverrides = slices.Clone(st.PrincipleOverrides)
		switch action {
		case principleSave:
			if form.ID == "" {
				nb := newBlock
				next.AgentRules = append(next.AgentRules, nb)
				now = &nb
			} else {
				i := principleIndex(next.AgentRules, form.ID)
				if i < 0 {
					out = stale // removed meanwhile
					return
				}
				old := next.AgentRules[i]
				was = &old
				nb := newBlock
				nb.ID, nb.Roles, nb.References = old.ID, old.Roles, old.References
				if sameFolders(nb.AppliesTo, old.AppliesTo) {
					nb.AppliesTo = old.AppliesTo
				}
				if sameFolders(nb.ExceptIn, old.ExceptIn) {
					nb.ExceptIn = old.ExceptIn
				}
				next.AgentRules[i] = nb
				now = &nb
			}
		case principleRemove:
			i := principleIndex(next.AgentRules, form.ID)
			if i < 0 {
				out = stale
				return
			}
			old := next.AgentRules[i]
			was = &old
			next.AgentRules = slices.Delete(next.AgentRules, i, i+1)
		case principlePack:
			var n int
			var err error
			next, n, err = applyPacks(next, []string{r.PostFormValue("pack")})
			if err != nil {
				out, packErr = refused, err
				return
			}
			packAdded, packRisky = n, next.Merge != st.Merge
		case principleUnpack:
			prints, _ := readPrints(form.Added)
			next.AgentRules, unpacked = removePrints(next.AgentRules, prints)
			unpackKept = len(prints) - unpacked
		case principleStricter:
			overrideTo, prevOverride = form.WhenFails, ""
			for _, o := range st.PrincipleOverrides {
				if o.Principle == form.ID {
					prevOverride = o.WhenFails
				}
			}
			next.PrincipleOverrides = slices.DeleteFunc(next.PrincipleOverrides, func(o agentrules.Override) bool { return o.Principle == form.ID })
			if form.WhenFails != "" {
				next.PrincipleOverrides = append(next.PrincipleOverrides, agentrules.Override{Principle: form.ID, WhenFails: form.WhenFails})
			}
		}
		if principlesVersion(next) == principlesVersion(*st) && next.Merge == st.Merge {
			out = unchanged
			return
		}
		lines = settings.AgentRulesLooser(*st, next)
		if len(lines) > 0 && confirm != looserKey(lines) {
			out = ask
			return
		}
		out = saved
		if action == principlePack {
			before = st.AgentRules
		}
		st.AgentRules, st.PrincipleOverrides, st.Merge = next.AgentRules, next.PrincipleOverrides, next.Merge
		st.UpdatedBy, st.UpdatedAt = by, at
	})
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, saveErrCode(w, err))
		if !held {
			msg = "Nothing was saved: " + msg
		}
		problem(code, msg)
		return
	case out == stale:
		show(http.StatusConflict, func(v *principlesView) { v.Stale = true })
		return
	case out == refused:
		problem(http.StatusUnprocessableEntity, "Nothing was added. "+packErr.Error())
		return
	case out == ask:
		show(http.StatusConflict, func(v *principlesView) {
			v.Looser, v.Confirm, v.AskAction, v.Ask = lines, looserKey(lines), action, &form
		})
		return
	case out == unchanged:
		show(http.StatusOK, func(v *principlesView) { v.Unchanged = true })
		return
	}
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "principles")
	// Which rules a pull request gets changed: decide again.
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo)
	s.queueRepoChecks(repo)
	s.afterSettings(repo)
	var text string
	var undo principleUndo
	if action == principlePack {
		pk, _ := agentrules.PackByID(r.PostFormValue("pack"))
		text = "Saved: added " + pk.Title + " (" + plural(packAdded, "principle", "principles") + "). Change any of them below."
		if packRisky {
			text += " Risky files now need a reviewer agent (a stricter merge rule)."
		}
		if packPrinted = packPrints(before, after.AgentRules); len(packPrinted) > 0 {
			undo = principleUndo{principleUnpack, principleForm{Pack: pk.ID, Added: strings.Join(packPrinted, " ")}}
		}
	} else if action == principleUnpack {
		pk, _ := agentrules.PackByID(form.Pack)
		text = "Saved: removed " + pk.Title + " (" + plural(unpacked, "principle", "principles") + ")."
		if unpackKept > 0 {
			if unpackKept == 1 {
				text += " 1 principle was changed since, so it stays."
			} else {
				text += " " + strconv.Itoa(unpackKept) + " principles were changed since, so they stay."
			}
		}
		merge := mergerule.Default()
		if after.Merge != nil {
			merge = *after.Merge
		}
		if slices.ContainsFunc(pk.Lines, func(l agentrules.PackLine) bool { return l.RiskyFilesRule }) && hasRiskyRule(merge) {
			// Undo takes out principles only: the merge rule it turned on stays.
			text += " Risky files still need a reviewer agent: change that in the merge rules on this page."
		}
		undo = principleUndo{principlePack, principleForm{Pack: pk.ID}}
	} else if action == principleStricter {
		text, undo = overrideSaved(above, form.ID, overrideTo, prevOverride)
	} else {
		id := ""
		if now != nil && was == nil {
			for _, b := range after.AgentRules {
				if b.IsPrinciple() && b.Title == now.Title && b.Text == now.Text {
					id = b.ID // the last such one: the number just given
				}
			}
		}
		text, undo = principleSaved(action, was, now, id)
		if action == principleSave && was != nil {
			undo.Form.ID = was.ID
		}
	}
	show(http.StatusOK, func(v *principlesView) {
		v.Saved, v.Undo = text, &undo
		// The version a save from this page sends is the new one.
		v.Version = principlesVersion(after)
	})
}

// overrideSaved is the Saved line of a stricter override change for id,
// now to ("" for none), and its undo: back to prev ("" for none).
func overrideSaved(above []agentrules.Rule, id, to, prev string) (string, principleUndo) {
	title, base := id, agentrules.Warn
	for _, a := range above {
		if a.ID == id {
			title, base = a.Title, a.WhenFails
		}
	}
	now := base
	if to != "" {
		now = to
	}
	return "Saved: “" + title + "” → " + agentrules.WhenFailsName(now),
		principleUndo{principleStricter, principleForm{ID: id, WhenFails: prev}}
}
