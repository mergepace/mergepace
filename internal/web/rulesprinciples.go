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
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// The house rules that are checked (docs/design/projects, "Principles: rules
// that are checked"): the repository's own are written, edited and removed in
// their side panels on Knowledge (internal/web/knowledge), and the ones from
// the levels above can only be made stricter there (a stricter override).
// Starter packs add a set in one press (#3493), and Undo after it takes out,
// in one step, the ones it added that nobody changed since (#3568).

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
	// Uses names the field it takes: "number", "paths", "text" or "".
	Uses string
}

// ruleKinds are the rule checks a person can pick, in plain words.
var ruleKinds = []ruleKind{
	{principles.CodeWithoutTests, ""},
	{principles.CodeWithoutDocs, "paths"},
	{principles.OutsidePaths, ""},
	{principles.MaxLines, "number"},
	{principles.MaxFiles, "number"},
	{principles.Touches, "paths"},
	{principles.OnlyIn, "paths"},
	{principles.AddsPattern, "text"},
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
	// Roles are who reads it (none: everyone).
	Roles []string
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

// topFolders are repo's top folders for a task's form, from the tree
// Mergepace keeps (cachedRiskyTree: the cached one, or one read within a short
// wait at background priority); none when it can't be read.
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

// principleUndo is what "Undo" sends: the opposite save.
type principleUndo struct {
	Action string
	Form   principleForm
}

// principlesView is what a save of a checked rule left, for its panel.
type principlesView struct {
	// Edit is the form as sent, with each field's problem, after a refusal.
	Edit *principleForm
	// Saved is "X → Y" after a save, with Undo.
	// Version is that of the rules this very save left.
	Saved, Version string
	Undo           *principleUndo
	// Problem is why a save saved nothing; Stale: the page was out of date.
	Problem string
	Stale   bool
	// Looser are the "Looser:" lines of a save not made yet; the yes button sends
	// the same form back with Confirm.
	Looser  []string
	Confirm string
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

// numberChoiceField is sent by either answer to "Check 50 too?": once it is
// there, the save doesn't ask again.
const numberChoiceField = knowledge.NumberChoiceField

// principleSummary is a checked rule in a Saved line: who checks it, then
// what happens when it fails.
func principleSummary(b agentrules.Block) string {
	by := strings.ToLower(strings.TrimSuffix(knowledge.Rule{Block: b}.CheckedBy(), "."))
	if by == "" {
		return "only told"
	}
	return by + ", " + strings.ToLower(knowledge.FailsName(b.Fails()))
}

// formOf is the form fields of a principle block, for edit and undo.
func formOf(b agentrules.Block) principleForm {
	f := principleForm{ID: b.ID, Title: b.Title, Text: b.Text, CheckedBy: b.CheckedBy, WhenFails: b.Fails(),
		AppliesTo: strings.Join(b.AppliesTo, "\n"), Except: strings.Join(b.ExceptIn, "\n"), Roles: b.Roles}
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
		Pack: v("pack"), Added: v("added"), Roles: splitRoles(r.PostForm[knowledge.RoleField])}
}

// block is the principle the form describes, with the first problem on
// its own field (set on f) and "" for none. A hand-written principle fails
// as Warn unless it picks another.
func (f *principleForm) block() (agentrules.Block, bool) {
	b := agentrules.Block{Title: f.Title, Text: f.Text, Roles: postedRoles(f.Roles)}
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
		return "the workspace"
	case agentrules.LevelProject:
		if f.Name == "" {
			return "your group"
		}
		return "group " + f.Name
	}
	return f.Level
}

// numberChange is ", 400 lines → 50 lines" for a check whose number changed,
// "" for any other change.
func numberChange(was, now *principles.Check) string {
	if was == nil || now == nil || was.Kind != now.Kind || was.Max == now.Max || principles.Unit(now.Kind, now.Max) == "" {
		return ""
	}
	return ", " + principles.Unit(was.Kind, was.Max) + " → " + principles.Unit(now.Kind, now.Max)
}

// principleSaved says a save in a Saved line, and what undoes it.
func principleSaved(action string, was, now *agentrules.Block, newID string) (text string, undo principleUndo) {
	switch {
	case action == principleRemove && was != nil:
		return "“" + was.Title + "” → removed", principleUndo{principleSave, func() principleForm { f := formOf(*was); f.ID = ""; return f }()}
	case was == nil && now != nil:
		return "“" + now.Title + "” → added: " + principleSummary(*now), principleUndo{principleRemove, principleForm{ID: newID}}
	case was != nil && now != nil:
		return "“" + now.Title + "”: " + principleSummary(*was) + " → " + principleSummary(*now) + numberChange(was.Check, now.Check), principleUndo{principleSave, formOf(*was)}
	}
	return "house rules", principleUndo{}
}

// savePrinciples is POST /r/<owner>/<name>/rules/principles: Save (action
// save, a new principle or, with id, an edit), Remove (action remove, with
// id) and a stricter override of an inherited one (action stricter, with
// the full id and when_fails; empty goes back to the level's own). Admin
// access is checked again here, whatever the page showed. The save is made
// only when the version sent (v) is still the one in force, read under the
// settings lock; one that could let a pull request pass that failed before
// shows the "Looser:" lines first and saves only when the yes button sends them
// back (confirm), then becomes a Needs-you item for admins as other rule
// saves do (docs/design/ui, "Layout (amendment, 2026-11-20)").
func (s *Server) savePrinciples(w http.ResponseWriter, r *http.Request) {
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
		v := &principlesView{}
		edit(v)
		s.answerPrinciples(w, r, repo, code, action, form, v)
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
		problem(http.StatusForbidden, "Nothing was saved: only the repository's admins can change house rules.")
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
	newBlock, above, code, msg := principleFormCheck(r, action, &form, func() []agentrules.Rule {
		return s.principlesAbove(r, repo, s.canEdit(r.Context(), r, repo))
	})
	if code != 0 {
		problem(code, msg)
		return
	}
	sent, confirm := r.PostFormValue("v"), postedConfirm(r)
	by, at := s.user(r), s.Now().UTC()
	var o principleOutcome
	step := principleStep{action: action, form: form, newBlock: newBlock, pack: r.PostFormValue("pack"),
		rolesSent: r.PostFormValue(knowledge.RolesSent) == "1", numberChosen: r.PostFormValue(numberChoiceField) != ""}
	out := stSaved
	_, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		o.lines, o.was, o.now = nil, nil, nil
		// A pack's Undo removes only blocks that match what the pack added
		// (blockPrint), so a change made since leaves those alone and needs
		// no version.
		if action != principleUnpack && principlesVersion(*st) != sent {
			out = stStale
			return
		}
		next := *st
		next.AgentRules = slices.Clone(st.AgentRules)
		next.PrincipleOverrides = slices.Clone(st.PrincipleOverrides)
		if out = step.apply(st, &next, &o); out != stSaved {
			return
		}
		if principlesVersion(next) == principlesVersion(*st) && next.Merge == st.Merge {
			out = stUnchanged
			return
		}
		o.lines = settings.AgentRulesLooser(*st, next)
		if len(o.lines) > 0 && confirm != looserKey(o.lines) {
			out = stAsk
			return
		}
		if action == principlePack {
			o.before = st.AgentRules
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
	case out == stStale:
		show(http.StatusConflict, func(v *principlesView) { v.Stale = true })
		return
	case out == stRefused:
		problem(http.StatusUnprocessableEntity, "Nothing was added. "+o.packErr.Error())
		return
	case out == stAsk:
		show(http.StatusConflict, func(v *principlesView) {
			v.Looser, v.Confirm = o.lines, looserKey(o.lines)
		})
		return
	case out == stAskNumber:
		problem(http.StatusConflict, principles.NumberAskWords(o.askedCheck, o.askedNumber))
		return
	case out == stUnchanged:
		show(http.StatusOK, func(v *principlesView) { v.Unchanged = true })
		return
	}
	for _, l := range o.lines {
		s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "principles")
	// Which rules a pull request gets changed: decide again.
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo)
	s.queueRepoChecks(repo)
	s.afterSettings(repo)
	text, undo := principleSavedLine(action, form, r.PostFormValue("pack"), above, after, &o)
	show(http.StatusOK, func(v *principlesView) {
		v.Saved, v.Undo, v.Version = text, &undo, principlesVersion(after)
	})
}

// fields are the form as its hidden copy: what Undo sends back.
func (f principleForm) fields() []uiField {
	out := []uiField{{Name: "id", Value: f.ID}, {Name: "title", Value: f.Title}, {Name: "text", Value: f.Text}, {Name: "checked_by", Value: f.CheckedBy},
		{Name: "kind", Value: f.Kind}, {Name: "number", Value: f.Number}, {Name: "paths", Value: f.Paths}, {Name: "pattern", Value: f.Pattern},
		{Name: "when_fails", Value: f.WhenFails}, {Name: "applies_to", Value: f.AppliesTo}, {Name: "except_in", Value: f.Except},
		{Name: knowledge.RolesSent, Value: "1"}, {Name: knowledge.RoleField, Value: strings.Join(f.Roles, ",")}}
	if f.Regexp {
		out = append(out, uiField{Name: "regexp", Value: "yes"})
	}
	return append(out, uiField{Name: "pack", Value: f.Pack}, uiField{Name: "added", Value: f.Added})
}

// answerPrinciples answers a save of a checked rule with its panel: the rule
// itself, or where it was added or removed.
func (s *Server) answerPrinciples(w http.ResponseWriter, r *http.Request, repo string, code int, action string, form principleForm, v *principlesView) {
	id := "addrule"
	switch {
	case action == principlePack || action == principleUnpack:
		id = knowledge.PacksID
	case form.ID != "" && (action != principleRemove || v.Saved == ""):
		id = knowledge.Of(knowledge.CheckedID, form.ID)
		if r.PostFormValue(knowledge.FromCheck) != "" {
			id = knowledge.Of(knowledge.CheckID, form.ID)
		}
	}
	res := panels.Result{Problem: v.Problem, Saved: v.Saved, Ask: v.Looser, Say: looser.Of(looser.CheckedRule), Confirm: v.Confirm, Post: repoPath(repo) + "/rules/principles"}
	if r.PostFormValue(undoingField) != "" {
		res.Say = res.Say.Undo()
	}
	if v.Edit != nil {
		for _, why := range []string{v.Edit.TitleError, v.Edit.TextError, v.Edit.RuleError} {
			if why != "" {
				res.Problem += " " + why
			}
		}
	}
	switch {
	case v.Stale:
		res.Problem = panelStale
	case v.Unchanged:
		res.Note = levelUnchanged
	}
	if v.Problem != "" || len(v.Looser) > 0 || v.Stale && id == "addrule" { // nothing typed is lost
		res.Posted = r.PostForm
	}
	if v.Saved != "" && v.Undo != nil && v.Undo.Action != "" {
		res.UndoBy = &uiAction{Post: res.Post, Fields: append(v.Undo.Form.fields(), uiField{Name: "action", Value: v.Undo.Action},
			uiField{Name: "v", Value: v.Version}, uiField{Name: undoingField, Value: "1"})}
	}
	answerKnowledge(s, w, r, repo, id, code, res)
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
	return "“" + title + "” → " + strings.ToLower(knowledge.FailsName(now)),
		principleUndo{principleStricter, principleForm{ID: id, WhenFails: prev}}
}

// principleFormCheck checks the form for its action and returns the block to save
// (save) or the principles above it (a stricter override). A non-zero code is
// the refusal, with its message.
func principleFormCheck(r *http.Request, action string, form *principleForm, rulesAbove func() []agentrules.Rule) (b agentrules.Block, above []agentrules.Rule, code int, msg string) {
	const reload = "Nothing was saved. Reload the page and try again."
	switch action {
	case principleSave:
		nb, ok := form.block()
		if !ok {
			return b, nil, http.StatusUnprocessableEntity, "Nothing was saved."
		}
		return nb, nil, 0, ""
	case principleRemove:
		if form.ID != "" {
			return b, nil, 0, ""
		}
	case principleStricter:
		above = rulesAbove()
		i := slices.IndexFunc(above, func(a agentrules.Rule) bool { return a.ID == form.ID })
		if i >= 0 && (form.WhenFails == "" || (slices.Contains(agentrules.WhenFailsOrder, form.WhenFails) &&
			agentrules.Strictness(form.WhenFails) > agentrules.Strictness(above[i].WhenFails))) {
			return b, above, 0, ""
		}
	case principlePack:
		if _, ok := agentrules.PackByID(r.PostFormValue("pack")); ok {
			return b, nil, 0, ""
		}
	case principleUnpack:
		_, okPack := agentrules.PackByID(form.Pack)
		if _, ok := readPrints(form.Added); ok && okPack {
			return b, nil, 0, ""
		}
	}
	return b, nil, http.StatusUnprocessableEntity, reload
}

// saveStep is how one save ends inside the settings lock.
type saveStep int

const (
	stSaved     saveStep = iota
	stUnchanged          // nothing differs
	stStale              // the version sent is no longer the one in force
	stAsk                // looser: ask first
	stAskNumber          // the words now give another number than the check's
	stRefused
)

// principleOutcome is what a save learned inside the lock, for its answer.
type principleOutcome struct {
	packAdded, unpacked, unpackKept int
	packRisky                       bool
	packErr                         error
	lines                           []string
	was, now                        *agentrules.Block
	before                          []agentrules.Block // the blocks before a pack was added
	overrideTo, prevOverride        string
	askedNumber                     int // the number the new words give, to ask about
	askedCheck                      *principles.Check
}

// principleStep is one action's edit to the settings.
type principleStep struct {
	action, pack            string
	form                    principleForm
	newBlock                agentrules.Block
	rolesSent, numberChosen bool
}

// apply makes the action's change in next (a copy of st) and notes in o what
// the answer needs. It returns stSaved to go on, or why not.
func (p principleStep) apply(st, next *settings.Settings, o *principleOutcome) saveStep {
	form := p.form
	switch p.action {
	case principleSave:
		return p.applySave(next, o)
	case principleRemove:
		i := principleIndex(next.AgentRules, form.ID)
		if i < 0 {
			return stStale
		}
		old := next.AgentRules[i]
		o.was = &old
		next.AgentRules = slices.Delete(next.AgentRules, i, i+1)
	case principlePack:
		n, err := 0, error(nil)
		*next, n, err = applyPacks(*next, []string{p.pack})
		if err != nil {
			o.packErr = err
			return stRefused
		}
		o.packAdded, o.packRisky = n, next.Merge != st.Merge
	case principleUnpack:
		prints, _ := readPrints(form.Added)
		next.AgentRules, o.unpacked = removePrints(next.AgentRules, prints)
		o.unpackKept = len(prints) - o.unpacked
	case principleStricter:
		o.overrideTo, o.prevOverride = form.WhenFails, ""
		for _, ov := range st.PrincipleOverrides {
			if ov.Principle == form.ID {
				o.prevOverride = ov.WhenFails
			}
		}
		next.PrincipleOverrides = slices.DeleteFunc(next.PrincipleOverrides, func(ov agentrules.Override) bool { return ov.Principle == form.ID })
		if form.WhenFails != "" {
			next.PrincipleOverrides = append(next.PrincipleOverrides, agentrules.Override{Principle: form.ID, WhenFails: form.WhenFails})
		}
	}
	return stSaved
}

// applySave adds the new rule or edits the one the form names.
func (p principleStep) applySave(next *settings.Settings, o *principleOutcome) saveStep {
	if p.form.ID == "" {
		nb := p.newBlock
		next.AgentRules = append(next.AgentRules, nb)
		o.now = &nb
		return stSaved
	}
	i := principleIndex(next.AgentRules, p.form.ID)
	if i < 0 {
		return stStale // removed meanwhile
	}
	old := next.AgentRules[i]
	o.was = &old
	nb := p.newBlock
	nb.ID, nb.References = old.ID, old.References
	if nb.Check != nil && !p.numberChosen {
		if n, ask := principles.NumberAsk(old.Check, old.Text, nb.Text, nb.Check.Max); ask {
			o.askedNumber, o.askedCheck = n, old.Check
			return stAskNumber
		}
	}
	if !p.rolesSent { // a panel that doesn't ask who reads it
		nb.Roles = old.Roles
	}
	if nb.Check != nil && old.Check != nil && nb.Check.Kind == old.Check.Kind {
		nb.Check.Pairs = old.Check.Pairs // no panel shows them
	}
	if sameFolders(nb.AppliesTo, old.AppliesTo) {
		nb.AppliesTo = old.AppliesTo
	}
	if sameFolders(nb.ExceptIn, old.ExceptIn) {
		nb.ExceptIn = old.ExceptIn
	}
	next.AgentRules[i] = nb
	o.now = &nb
	return stSaved
}

// principleSavedLine is the Saved line and its Undo, from what the save did.
func principleSavedLine(action string, form principleForm, packID string, above []agentrules.Rule, after settings.Settings, o *principleOutcome) (string, principleUndo) {
	switch action {
	case principlePack:
		pk, _ := agentrules.PackByID(packID)
		text := "added " + pk.Title + " (" + plural(o.packAdded, "rule", "rules") + "). Open any of them to change it."
		if o.packRisky {
			text += " Risky files now need a reviewer agent, a stricter merge rule."
		}
		var undo principleUndo
		if printed := packPrints(o.before, after.AgentRules); len(printed) > 0 {
			undo = principleUndo{principleUnpack, principleForm{Pack: pk.ID, Added: strings.Join(printed, " ")}}
		}
		return text, undo
	case principleUnpack:
		return unpackedLine(form, after, o)
	case principleStricter:
		return overrideSaved(above, form.ID, o.overrideTo, o.prevOverride)
	}
	id := ""
	if o.now != nil && o.was == nil {
		for _, b := range after.AgentRules {
			if b.IsPrinciple() && b.Title == o.now.Title && b.Text == o.now.Text {
				id = b.ID // the last such one: the number just given
			}
		}
	}
	text, undo := principleSaved(action, o.was, o.now, id)
	if action == principleSave && o.was != nil {
		undo.Form.ID = o.was.ID
	}
	return text, undo
}

// unpackedLine is the Saved line after a pack's Undo.
func unpackedLine(form principleForm, after settings.Settings, o *principleOutcome) (string, principleUndo) {
	pk, _ := agentrules.PackByID(form.Pack)
	text := "removed " + pk.Title + " (" + plural(o.unpacked, "rule", "rules") + ")."
	if o.unpackKept > 0 {
		if o.unpackKept == 1 {
			text += " 1 rule was changed since, so it stays."
		} else {
			text += " " + strconv.Itoa(o.unpackKept) + " rules were changed since, so they stay."
		}
	}
	merge := mergerule.Default()
	if after.Merge != nil {
		merge = *after.Merge
	}
	if slices.ContainsFunc(pk.Lines, func(l agentrules.PackLine) bool { return l.RiskyFilesRule }) && hasRiskyRule(merge) {
		// Undo takes out principles only: the merge rule it turned on stays.
		text += " Risky files still need a reviewer agent: change that under Risky files, on Merging."
	}
	return text, principleUndo{principlePack, principleForm{Pack: pk.ID}}
}
