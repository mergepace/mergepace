package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// Rules › More settings › Rules for agents (docs/design/projects, "Rules
// for agents add up", "Screens"): the rules from the levels above read
// only, each with where it comes from, then this level's own rules (title
// and text blocks), saved together with one Save and Discard. One section
// (agentRulesView, the agent-rules-fold template) serves every level: the
// repository's Merging page, where the repository's references (a document's
// place and address, with its pin) are set too and a reference's newer
// version waits for an admin to read the changes and accept it, and the
// organization's and project's Rules pages (levelAgentRules in
// levelpages.go). Each viewer sees the organization's and project's rules
// only when their read-level answer would carry them; others see
// "From organization acme (not shown)", with no titles.

// agentRulesWarning is the warning above the rules.
const agentRulesWarning = "Never put secrets in rules: every agent reads them."

// agentRulesOrder ends the section: the order rules win in.
const agentRulesOrder = "If rules disagree, the higher level wins: server, then workspace, then project, then repository."

// agentRulesMaxForm bounds the form: ten rules and ten references with
// room to spare.
const agentRulesMaxForm = 128 << 10

// The actions of the section.
const (
	agentRulesSave   = "save"   // Save: the rules and references as the form shows them
	agentRulesAccept = "accept" // Accept the held version of one reference
	agentRulesAdd    = "add"    // Add a house rule, in its own panel
	// agentRulesAddDoc and agentRulesAgainDoc add a document or skill: from
	// its panel, and one an Undo puts back as it was.
	agentRulesAddDoc   = "add_doc"
	agentRulesAddDocs  = "add_docs" // the ones ticked in the picker
	agentRulesAgainDoc = "again_doc"
	// agentRulesStarter is Use the starter rules (an organization with no
	// rules of its own): the starter set saved as its own rules.
	agentRulesStarter = "starter"
)

// diffMaxLines is the most lines of one side Show changes compares, and
// diffShown the most changed lines it shows.
const (
	diffMaxLines = 1500
	diffShown    = 200
)

// ReferenceStore is the part of the database the section reads and writes
// through; the launcher store (store.DB) has it, found by type assertion as
// the account store is. Without it, references show as not read yet.
type ReferenceStore interface {
	References(ctx context.Context, level, repo string) ([]store.StoredReference, error)
	ReferencesHeld(ctx context.Context, level, repo string) (int64, string, error)
	AcceptReference(ctx context.Context, id int64, heldPin string, by store.Who, level levels.Ref) (store.StoredReference, bool, error)
}

// referenceStore is the store the section uses, or nil.
func (s *Server) referenceStore() ReferenceStore {
	if s.Launch.Store != nil {
		if rs, ok := s.Launch.Store.(ReferenceStore); ok {
			return rs
		}
	}
	return nil
}

// ruleRow is one rule of the section: where it is in the saved list (At),
// its title and text.
type ruleRow struct {
	At          int
	Title, Text string
	// Was and Name are what a save finds the rule by (knowledge.WasField,
	// NameField), and Now is what it says now when that isn't what the box
	// shows after a refused save.
	Was, Name, Now string
	Chars          int
	Removed        bool // Remove this rule was ticked in a form shown again
	// Roles are the roles the rule is for, ticked (none ticked: every
	// role), and RolesText says it in words.
	Roles     []skillRoleChoice
	RolesText string
	// BeforeLock marks a rule set before a level above locked rules
	// ("Added before acme locked rules"): it can only be removed.
	BeforeLock string
}

// diffLine is one changed line of Show changes: Mark is "+" (new) or "-"
// (gone).
type diffLine struct{ Mark, Text string }

// refRow is one reference of the section.
type refRow struct {
	At          int
	Source      string // the source's name (git, web)
	SourceTitle string
	Address     string
	Title       string
	Pin         string    // what is pinned: "" while nothing has been read
	PinShown    string    // the pin as a short code
	LastRead    time.Time // its last good read (#1364); zero when not known
	Problem     string    // why the last read failed, or the cap's refusal
	Held        bool
	HeldPin     string
	HeldRead    time.Time
	ID          int64 // the saved row: Accept and Show changes name it
	ShowChanges bool  // Show changes was asked for this one (?changes=<ID>)
	Changes     []diffLine
	ChangesCut  bool // more changed lines than are shown, or too long to compare
	ChangesNote string
	NotRead     bool      // nothing read yet
	Size        int       // characters of the pinned text, 0 while none is saved
	Text        string    // the pinned text
	Empty       bool      // it was read, and there is no text in it
	Added       time.Time // when it was listed; zero when not known
	Removed     bool      // Remove this document was ticked in a form shown again
	// Skill is set for a skill (skills.go): its name, when, the roles it
	// is for in words, and its files that aren't SKILL.md or Markdown, in
	// the pinned version (Scripts) and in the held one (HeldScripts):
	// "Has scripts: …", so an admin sees code before it reaches an agent.
	Skill       bool
	Name, When  string
	RolesText   string
	Scripts     []string
	HeldScripts []string
}

// sourceChoice is one place documents come from, for the picker.
type sourceChoice struct{ Name, Title, Hint string }

// agentRulesView is the section, at any level.
type agentRulesView struct {
	// Again shows the form again as it was filled in: it asks for more.
	Again bool
	// AboveRules are the rules from the levels above that the viewer may
	// see, principles left out, and HiddenAbove the levels whose rules they
	// may not. RefsShown says they may see the references. For a repository's
	// Knowledge page (knowledgepage.go).
	// LockedBy names the level above that locks the rules, and ServerRefs are
	// the server's references the viewer may see.
	AboveRules  []agentrules.Rule
	HiddenAbove []string
	RefsShown   bool
	LockedBy    string
	ServerRefs  []agentrules.Reference

	Repo    string
	CanEdit bool
	Note    string // why nothing can be changed just now
	Version string
	// Open: a link asked for this section (?open=agent-rules), or a save
	// of it was just answered.
	Open bool
	// Lock is the lock question below the rules, on an organization's or
	// project's page for its admins (levelpages.go).
	Lock *levelLock
	// In is the workspace's panel the section is in, sent back with a save.
	In string
	// Pick is the picker of pages in a workspace's panel of documents
	// (levelDocPick), nil where it has none.
	Pick *knowledge.ScopedPick
	// Post is where the form posts and Page the page the section is on
	// (Discard, Show changes). Target is the part of the page an htmx
	// answer replaces and Select the part of the answer it takes (""
	// takes the whole answer: the repository's Rules body).
	Post, Page, Target, Select string
	// Setting is what a level's page posts with the form
	// (levelRulesSave), beside Version, the setting's version there.
	Setting string
	// Here names this level's own rules, None says there are none yet and
	// EditWho who can change them, for someone who can't.
	Here, None, EditWho string
	// Suggested are the helper's edits waiting for an admin, and SuggestedBy
	// who made them (agentrules_suggest.go); on a repository's page only.
	Suggested   []uiRow
	SuggestedBy string
	// StarterOffer shows Use the starter rules (#5347).
	StarterOffer bool
	// SkillReviews are the skills of this level waiting for its admins
	// (needsperson_skills.go), with Keep and Remove; on an organization's
	// or project's page, for its admins only.
	SkillReviews []uiRow
	// Above is the rules (and on a repository's page the server's
	// references) from the levels above, read only, each with where it
	// comes from; an organization or project whose rules the viewer may
	// not see is one row "From organization acme (not shown)", with no
	// titles. LockNote says which level above locked rules, and who can
	// unlock them.
	Above    []uiRow
	LockNote string
	// Starter says only the server's rules apply here ("Only the starter
	// rules apply here"): no organization, project or repository rules.
	Starter string
	// HiddenHere: this level's own rules aren't shown to the viewer
	// ("(not shown)", in Above's words).
	HiddenHere string
	// RefsHere: references are set in this section. RefsVersion is, on an
	// organization's or a project's page, the version of its references
	// the form read (Version is its rules'); on a repository's page
	// Version covers both. RefsOrg names the organization a repository
	// file must be in ("this repository's workspace"), RefsHiddenWho
	// who sees the references not shown, and RefsLocked says a level above
	// locked references.
	RefsHere                                        bool
	RefsVersion, RefsOrg, RefsHiddenWho, RefsLocked string
	// ReadOnly is the repository's own rules and references as text, for
	// someone who can't change them (never greyed-out fields).
	ReadOnly []uiRow
	// Own rules and references, for the form.
	Rules []ruleRow
	Refs  []refRow
	// RefsHidden counts the references not shown to this viewer: only
	// people whose read-level answer carries references (live code host
	// write on the repository, or its admins) see them.
	RefsHidden int
	// LooserUI is the "Looser:" confirm (the shared looser block).
	LooserUI *uiLooser
	Sources  []sourceChoice
	// NotConnected says, for each source that reads through the
	// workspace's connection and has none here, where it is connected
	// (#1141).
	NotConnected []docconnect.NotConnected
	// RoomRule, RoomRef: another rule, another reference fits.
	RoomRule, RoomRef bool
	// What the form posted again when it was refused, so nothing typed is lost.
	NewTitle, NewText                        string
	NewRoles                                 []skillRoleChoice // Add a rule's "For", as posted
	NewRefSource, NewRefAddress, NewRefTitle string
	Problem                                  string
	Ways                                     []*uiAction // the ways on after Problem
	Remap                                    bool        // show what was typed in the rule it was typed for
	Saved                                    string
	UndoFields                               []uiField // what puts the save back
	Unchanged                                bool
	Stale                                    bool
	Looser                                   []string
	Confirm                                  string
	// Say is the question in plain words, and AskTitle the line under it.
	Say                     looser.Question
	AskTitle                string
	NoSignIn                bool // adding references needs sign-in
	Warning, Order          string
	MaxRules, MaxRefs       int
	MaxChars, MaxBlockChars int
	Chars                   int // the level's characters so far

	// Add a skill (#179): its folder, name, when and roles, as posted.
	NewSkillAddress, NewSkillName, NewSkillWhen string
	SkillRoles                                  []skillRoleChoice
}

// agentRulesVersion is the version a save sends back: a hash of the rules
// and references, so a save over a change made meanwhile is refused.
func agentRulesVersion(st settings.Settings) string {
	b, _ := json.Marshal(struct {
		B []agentrules.Block
		R []agentrules.Reference
	}{st.AgentRules, st.AgentReferences})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// shortPin is a pin the way the page shows it: a commit's first letters, a
// long hash cut.
func shortPin(p string) string {
	if utf8.RuneCountInString(p) > 12 {
		return string([]rune(p)[:12])
	}
	return p
}

// ownRules is the repository's rules that aren't principles (those have
// their own section), where they sit in the saved list.
func ownRules(blocks []agentrules.Block) []ruleRow {
	var out []ruleRow
	for i, b := range blocks {
		if !b.IsPrinciple() {
			out = append(out, ruleRow{At: i, Title: b.Title, Text: b.Text, Was: knowledge.Print(b), Name: b.Title, Chars: b.Chars(),
				Roles: skillRoleChoices(b.Roles), RolesText: skillRolesText(b.Roles)})
		}
	}
	return out
}

// sourceChoices are the doc sources this server reads, for the picker:
// each one offered says (sources.Readable when nil). A source that reads
// through a workspace's connection is offered only where it is connected
// (docconnect.OfferedForRepo, OfferedForWorkspace), never server-wide.
func sourceChoices(offered func(sources.DocSource) bool) []sourceChoice {
	if offered == nil {
		offered = sources.Readable
	}
	var out []sourceChoice
	for _, n := range sources.Default.Names() {
		if src, ok := sources.Default.Lookup(n); ok && offered(src) {
			out = append(out, sourceChoice{Name: n, Title: src.Spec().Title})
		}
	}
	return out
}

// repoSourceChoices are sourceChoices for repo's Rules: a workspace's
// connection counts where it serves repo, read from the database only.
func repoSourceChoices(ctx context.Context, s *Server, repo string) []sourceChoice {
	return sourceChoices(repoOffered(ctx, s, repo))
}

// repoOffered says whether a source counts as connected for repo
// (docconnect.OfferedForRepo), read from the database only.
func repoOffered(ctx context.Context, s *Server, repo string) func(sources.DocSource) bool {
	serving, _ := s.connectionStore().(docconnect.Serving)
	return func(src sources.DocSource) bool { return docconnect.OfferedForRepo(ctx, serving, src, repo) }
}

// refSources are the source names of rows, for docconnect.NotConnectedLines.
func refSources(rows []refRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Source)
	}
	return out
}

// docsSettingsLink is the address of Settings › Workspace › Documents of
// the workspace whose page is page (/w/{slug}).
func docsSettingsLink(page string) string { return page + "/knowledge?open=d6" }

// repoNotConnected are the Rules lines of repo for the sources that read
// through its workspace's connection, have none serving it and have a
// document listed (listed, as refSources) (#1141):
// with a link to the workspace's Documents for someone who may change the
// repository's rules (canEdit), who reaches the page that says whether
// they may connect it there; "Ask an admin of the workspace." for anyone
// else. Read from what is kept: the page never waits on another service.
func repoNotConnected(ctx context.Context, s *Server, repo string, listed []string, canEdit bool) []docconnect.NotConnected {
	href := ""
	if ws, in := workspaceKeptIn(ctx, s, repo); in && canEdit {
		href = docsSettingsLink(ws.Link)
	}
	return docconnect.NotConnectedLines(sources.Default.All(), repoOffered(ctx, s, repo), "repository", listed, href)
}

// refRows are refs with what is saved of each: its pin, when it was read,
// why it couldn't be, and a newer version waiting. Show changes is worked
// out only for the saved reference showID names (0: none), when a person
// asks for it, never for every reference on every view.
func refRows(refs []agentrules.Reference, saved []store.StoredReference, showID int64) []refRow {
	byKey := map[string]store.StoredReference{}
	for _, r := range saved {
		byKey[r.Reference.Key()] = r
	}
	var out []refRow
	for i, r := range refs {
		row := refRow{At: i, Source: r.Source, Address: r.Address, Title: r.Title, NotRead: true}
		if r.IsSkill() {
			row.Skill, row.Name, row.When, row.RolesText = true, r.Name, r.When, skillRolesText(r.Roles)
		}
		if src, ok := sources.Default.Lookup(r.Source); ok {
			row.SourceTitle = src.Spec().Title
		} else {
			row.SourceTitle = r.Source
		}
		if st, ok := byKey[r.Key()]; ok {
			row.ID, row.Pin, row.PinShown, row.LastRead, row.Added = st.ID, st.Pin, shortPin(st.Pin), st.LastGood, st.AddedAt
			row.NotRead = st.Pin == ""
			row.Size, row.Text = len([]rune(st.PinnedText)), st.PinnedText
			row.Empty = st.Pin != "" && strings.TrimSpace(st.PinnedText) == ""
			row.Problem = st.Problem
			if row.Skill {
				row.Scripts = skillScripts(st.PinnedText)
			}
			if st.HeldPin != "" {
				row.Held, row.HeldPin = true, st.HeldPin
				row.HeldRead = st.LastRead
				if row.Skill {
					row.HeldScripts = skillScripts(st.HeldText)
				}
				if showID != 0 && st.ID == showID {
					row.ShowChanges = true
					row.Changes, row.ChangesCut, row.ChangesNote = lineDiff(st.PinnedText, st.HeldText)
				}
			}
		}
		out = append(out, row)
	}
	return out
}

// lineDiff is the lines that differ between was and now, in order, "-" for
// a line that is gone and "+" for one that is new. It compares whole lines
// (a longest common subsequence), and says plainly when the documents are
// too long to compare here.
func lineDiff(was, now string) (out []diffLine, cut bool, note string) {
	a, b := strings.Split(was, "\n"), strings.Split(now, "\n")
	if len(a) > diffMaxLines || len(b) > diffMaxLines {
		return nil, true, "These versions are too long to compare here. Read the document itself, then accept."
	}
	// at(i, j) is the length of the common part of a[i:] and b[j:], in one
	// flat table (worked out only when Show changes is asked for).
	w := len(b) + 1
	lcs := make([]int32, (len(a)+1)*w)
	at := func(i, j int) int32 { return lcs[i*w+j] }
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*w+j] = at(i+1, j+1) + 1
			} else {
				lcs[i*w+j] = max(at(i+1, j), at(i, j+1))
			}
		}
	}
	add := func(mark, text string) {
		if len(out) >= diffShown {
			cut = true
			return
		}
		out = append(out, diffLine{mark, text})
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case i < len(a) && (j == len(b) || at(i+1, j) >= at(i, j+1)):
			add("-", a[i])
			i++
		default:
			add("+", b[j])
			j++
		}
	}
	if cut {
		note = "Only the first " + strconv.Itoa(diffShown) + " changed lines are shown."
	}
	return out, cut, note
}

// agentRulesLooser is what a save of this section makes looser
// (settings.RulesPageLooser); a variable so a test can make a save looser.
var agentRulesLooser = settings.RulesPageLooser

// notSentPlainRules is the titles, as saved, of the plain rules of blocks
// that the form takes out (Remove ticked, or both fields cleared) or edits
// (a changed title or text), by their place in the saved list, so a rule
// added in the same post never hides a removal. An edited rule counts as
// the levels count it: the rule as it was is no longer sent
// (levels.SettingLooser), so one decision serves both places.
func notSentPlainRules(blocks []agentrules.Block, f agentRulesForm) []string {
	var out []string
	for i, b := range blocks {
		if b.IsPrinciple() {
			continue
		}
		t, tok := f.title[i]
		x, xok := f.text[i]
		cleared := tok && xok && cleanLine(t) == "" && strings.TrimSpace(x) == ""
		if f.remove[i] || cleared || !sameJSON(agentrules.Clean([]agentrules.Block{b}), agentrules.Clean([]agentrules.Block{editedBlock(b, i, f)})) {
			out = append(out, b.Title)
		}
	}
	return out
}

// editedBlock is block b, at place i in the saved list, with the form's
// title and text put in.
func editedBlock(b agentrules.Block, i int, f agentRulesForm) agentrules.Block {
	if t, ok := f.title[i]; ok {
		b.Title = cleanLine(t)
	}
	if t, ok := f.text[i]; ok {
		b.Text = strings.TrimSpace(strings.ReplaceAll(t, "\r\n", "\n"))
	}
	if f.rolesSent[i] {
		b.Roles = postedRoles(f.roles[i])
	}
	return b
}

// postedRoles are the roles ticked in "For", in the order agentrules lists
// them. None ticked, or all four, is every role (no roles saved). A name
// that isn't a role is kept after them, so the save is refused in words
// (agentrules.Check) and never widens a rule to every role.
func postedRoles(ticked []string) []string {
	var out, unknown []string
	for _, role := range agentrules.Roles {
		for _, t := range ticked {
			if strings.EqualFold(strings.TrimSpace(t), role) {
				out = append(out, role)
				break
			}
		}
	}
	for _, t := range ticked {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(agentrules.Roles, strings.ToLower(t)) {
			unknown = append(unknown, t)
		}
	}
	if len(unknown) == 0 && len(out) == len(agentrules.Roles) {
		return nil
	}
	return append(out, unknown...)
}

// removedReferences is the titles of the references the form takes out
// (Remove ticked), by their place in the saved list; a reference added in the
// same post never hides a removal. A title edited in the same post still
// names the saved one.
func removedReferences(refs []agentrules.Reference, f agentRulesForm) []string {
	var out []string
	for i, r := range refs {
		if f.refRemove[i] {
			out = append(out, r.Title)
		}
	}
	return out
}

// agentRulesJump is ?open= that opens More settings on Rules for agents.
const agentRulesJump = "agent-rules"

// The words of the section that differ by level.
const (
	agentRulesNoneRepo  = "This repository has no rules of its own yet."
	agentRulesNoneLevel = "No rules are set here yet."
)

// newAgentRulesView is the section's parts that are the same at every
// level.
func newAgentRulesView(r *http.Request) *agentRulesView {
	return &agentRulesView{Open: r.URL.Query().Get("open") == agentRulesJump, Warning: agentRulesWarning, Order: agentRulesOrder,
		MaxRules: agentrules.MaxBlocks, MaxRefs: agentrules.MaxReferences,
		MaxChars: agentrules.MaxLevelChars, MaxBlockChars: agentrules.MaxBlockChars, SkillRoles: skillRoleChoices(nil), NewRoles: skillRoleChoices(nil)}
}

// agentRulesViewFor is the section for the Rules form sf as saved.
func (s *Server) agentRulesViewFor(r *http.Request, repo string, sf *settingsForm) *agentRulesView {
	if s.Settings == nil || sf == nil {
		return nil
	}
	st, base := sf.Settings, s.Settings.Base
	v := newAgentRulesView(r)
	v.Repo, v.CanEdit, v.Version, v.Sources, v.RefsHere = repo, sf.CanEdit && !sf.Loading && !sf.Moving, agentRulesVersion(st), repoSourceChoices(r.Context(), s, repo), true
	v.RefsOrg, v.RefsHiddenWho = "this repository's workspace", "only people who can push to this repository see them"
	v.Post, v.Page, v.Target = repoPath(repo)+"/rules/agent-rules", knowledgePath(repo), "#panel"
	v.Here, v.None, v.EditWho = "This repository's rules", agentRulesNoneRepo, "Only the repository's admins can change these."
	switch {
	case sf.CanEdit && sf.Loading:
		v.Note = "Saved settings are still loading. Try again in a minute."
	case sf.CanEdit && sf.GivenUp:
		v.Note = givenUpNote
	case sf.CanEdit && sf.Moving:
		v.Note = "This repository's settings are being moved just now. Try again in a minute."
	}
	v.NoSignIn = s.Auth == nil
	v.Rules = ownRules(st.AgentRules)
	for _, b := range st.AgentRules {
		v.Chars += b.Chars()
	}
	v.RoomRule = len(st.AgentRules) < agentrules.MaxBlocks
	// References show only to viewers whose read-level answer carries
	// them (docs/design/projects, "Screens"); the rest see a count, and
	// nothing about them is read.
	showRefs := s.refsShown(r, repo, sf)
	// The rules from above, as agents get them (rulesLevels): the
	// organization's and project's only for a viewer whose read-level
	// answer carries them (readerRules): on a private repository, or with
	// live write on it.
	server := agentrules.Server(s.serverAgentRules())
	stack := []agentrules.Level{server, agentrules.Repository(strings.ToLower(repo), st.AgentRules)}
	if lv, ok := s.rulesLevels(r.Context(), repo, server); ok {
		stack = lv
	} else if s.levelsOn(r.Context()) {
		v.Note = strings.TrimSpace(v.Note + " The workspace's rules can't be read just now, so they aren't shown.")
	}
	seeAbove := showRefs
	if !seeAbove {
		private, known := s.repoPrivate(r.Context(), repo)
		seeAbove = known && private
	}
	v.fillAbove(agentrules.Stack(stack...), agentrules.LevelRepository, stackLockName(stack), seeAbove, true)
	v.RefsShown = showRefs
	v.RoomRef = showRefs && len(st.AgentReferences) < agentrules.MaxReferences
	if showRefs {
		var serverSaved, repoSaved []store.StoredReference
		if db := s.referenceStore(); db != nil {
			var err error
			if serverSaved, err = db.References(r.Context(), store.RefLevelServer, ""); err != nil {
				s.Log.Warn("rules for agents: couldn't read the server's references", "err", err)
			}
			if repoSaved, err = db.References(r.Context(), store.RefLevelRepository, repo); err != nil {
				s.Log.Warn("rules for agents: couldn't read the repository's references", "repo", repo, "err", err)
			}
		}
		v.ServerRefs = s.serverRefsShown(r.Context(), repo, base.AgentReferences, serverSaved)
		for _, ref := range refRows(v.ServerRefs, serverSaved, 0) {
			v.Above = append(v.Above, uiRow{Title: ref.Title, Line: ref.line(), Pill: &uiPill{Text: "from this server"}})
		}
		// Show changes only for someone who may accept it.
		var showID int64
		if v.CanEdit && r.Method == http.MethodGet {
			showID, _ = strconv.ParseInt(r.URL.Query().Get("changes"), 10, 64)
		}
		v.Refs = refRows(st.AgentReferences, repoSaved, showID)
		v.NotConnected = repoNotConnected(r.Context(), s, repo, refSources(v.Refs), v.CanEdit)
	} else {
		v.RefsHidden = s.refsHiddenCount(r.Context(), repo, base.AgentReferences)
	}
	v.fillReadOnly()
	s.fillPromptSuggestions(r.Context(), v, st.AgentRules)
	return v
}

// refsHiddenCount is the "N references not shown" number for a viewer who
// can't see references: only the server's references this viewer's
// server-level view may see (serverRefsShown, the same rule as for those
// shown to people who can), and none of the repository's own, which they
// can't see. A server reference whose visibility can't be read (its saved
// copy isn't there) isn't counted, so the number never reveals another
// organization's private ones. Saved copies are read only when a listed
// reference isn't public.
func (s *Server) refsHiddenCount(ctx context.Context, repo string, listed []agentrules.Reference) int {
	var saved []store.StoredReference
	for _, ref := range listed {
		if referencePublic(ref) {
			continue
		}
		if db := s.referenceStore(); db != nil {
			var err error
			if saved, err = db.References(ctx, store.RefLevelServer, ""); err != nil {
				s.Log.Warn("rules for agents: couldn't read the server's references", "err", err)
				saved = nil
			}
		}
		break
	}
	return len(s.serverRefsShown(ctx, repo, listed, saved))
}

// serverRefsShown are the server's references listed that repo's Rules
// screen shows: the public ones, and the others only when they are sent
// for repo (serverRefFor: a repository of repo's own organization, by the
// owner ID saved at its first read). Another organization's private
// reference isn't shown, not even counted, since on a shared server
// nothing about one customer's references reaches another
// (docs/design/projects, "Who may read what").
func (s *Server) serverRefsShown(ctx context.Context, repo string, listed []agentrules.Reference, saved []store.StoredReference) []agentrules.Reference {
	byKey := make(map[string]store.StoredReference, len(saved))
	for _, st := range saved {
		byKey[st.Reference.Key()] = st
	}
	owner := s.repoOwnerOnce(ctx, repo)
	var out []agentrules.Reference
	for _, ref := range listed {
		if st, ok := byKey[ref.Key()]; referencePublic(ref) || (ok && s.serverRefFor(st, owner)) {
			out = append(out, ref)
		}
	}
	return out
}

// fillReadOnly shows this level's rules and references as text to someone
// who can't change them (never greyed-out fields).
func (v *agentRulesView) fillReadOnly() {
	if v.CanEdit {
		return
	}
	for _, b := range v.Rules {
		v.ReadOnly = append(v.ReadOnly, uiRow{Title: b.Title, Line: b.Text})
	}
	for _, ref := range v.Refs {
		v.ReadOnly = append(v.ReadOnly, uiRow{Title: ref.Title, Line: ref.line()})
	}
}

// askLooser puts the "Looser:" question of a save in the section: lines,
// and the yes button, which sends the form again with their key, or Cancel, back to
// page.
func (v *agentRulesView) askLooser(lines []string, page string) {
	v.Looser, v.Confirm = lines, looserKey(lines)
	v.LooserUI = (&uiLooser{ID: "agent-rules-looser", Lines: lines,
		Use:  &uiAction{Form: "agent-rules-form", Name: "action", Value: agentRulesSave, Primary: true},
		Keep: &uiAction{Href: page + "?open=addrule"}}).In(cmp.Or(v.Say, looser.Of(string(levels.AgentRules))))
}

// stackLockName is the name of the highest level of stack, above its last
// one, that locks rules (agentrules.LockName), or "" when none does.
func stackLockName(stack []agentrules.Level) string {
	for _, l := range stack[:max(len(stack)-1, 0)] {
		if l.Lock.Locks() {
			return agentrules.LockName(l.From)
		}
	}
	return ""
}

// rulesFromText names where a rule comes from, for its pill: "from this
// server", "from organization acme", "from project Mobile app".
func rulesFromText(f agentrules.From) string {
	switch f.Level {
	case agentrules.LevelServer:
		return "from this server"
	case agentrules.LevelOrganization:
		return "from the workspace"
	case agentrules.LevelProject:
		return "from group " + f.Name
	}
	return "from repository " + f.Name
}

// hiddenLevelText is what a viewer whose read-level answer doesn't carry a
// level's rules sees of them: "From organization acme (not shown)".
func hiddenLevelText(f agentrules.From) string {
	return capitalize(rulesFromText(f)) + " (not shown)"
}

// onlyServerRules says whether no organization, project or repository sets
// rules in rules (every rule in force, stacked), and then the line the
// Rules page and Setup show: "Only the basic rules from this server apply here." when
// the server's are the starter rules, "No rules apply here yet." when
// there are none.
func onlyServerRules(rules []agentrules.Rule) (string, bool) {
	starter := true
	for _, r := range rules {
		if r.From.Level != agentrules.LevelServer {
			return "", false
		}
		if r.From.Label != agentrules.StarterLabel {
			starter = false
		}
	}
	switch {
	case len(rules) == 0:
		return "No rules apply here yet.", true
	case starter:
		return "Only the basic rules from this server apply here.", true
	}
	return "Only this server's rules apply here.", true
}

// fillAbove fills the parts of the section that come from the levels above
// own (an agentrules level name, the section's own): rules is every rule in
// force down to own, stacked (server first), and lockedBy the name of the
// highest level above that locks rules ("" when none). With seeAbove false
// the organization's and project's rules show as "(not shown)" with no
// titles; with seeHere false so do own's (on an organization's or project's
// page). Principles aren't listed: they have their own section.
func (v *agentRulesView) fillAbove(rules []agentrules.Rule, own, lockedBy string, seeAbove, seeHere bool) {
	hidden := map[string]bool{}
	for _, r := range rules {
		fromAbove := r.From.Level == agentrules.LevelOrganization || r.From.Level == agentrules.LevelProject
		if r.From.Level == own {
			if fromAbove && !seeHere {
				v.HiddenHere = hiddenLevelText(r.From)
			}
			continue
		}
		if fromAbove && !seeAbove {
			if t := hiddenLevelText(r.From); !hidden[t] {
				hidden[t] = true
				v.HiddenAbove = append(v.HiddenAbove, ruleLevelWords(r.From))
				v.Above = append(v.Above, uiRow{Title: t})
			}
			continue
		}
		if r.IsPrinciple() {
			continue
		}
		v.Above = append(v.Above, uiRow{Title: r.Title, Line: r.Text, Pill: &uiPill{Text: rulesFromText(r.From)}})
		v.AboveRules = append(v.AboveRules, r)
	}
	v.LockedBy = lockedBy
	if line, only := onlyServerRules(rules); only {
		v.Starter = line
	}
	if lockedBy == "" {
		return
	}
	who := "An admin of " + lockedBy + " can unlock them."
	if lockedBy == agentrules.LockName(agentrules.From{}) {
		who = "Whoever runs the server can unlock them."
	}
	v.LockNote = "🔒 " + lockedBy + " locked rules: nothing new can be added here, and rules added before the lock can only be removed. " + who
	for i := range v.Rules {
		v.Rules[i].BeforeLock = agentrules.From{AddedBeforeLock: lockedBy}.BeforeLockText()
	}
}

// line is a reference's place and its pin, in a row's line.
func (r refRow) line() string {
	out := r.SourceTitle + ": " + r.Address
	if r.Skill {
		out = "Skill for " + r.RolesText + ": " + r.When + " · " + out
		if len(r.Scripts) > 0 {
			out += " · Has scripts: " + strings.Join(r.Scripts, ", ")
		}
	}
	switch {
	case r.Problem != "":
		out += " · " + r.Problem
	case r.NotRead:
		out += " · not read yet"
	case r.LastRead.IsZero():
		out += " · pinned " + r.PinShown
	default:
		out += " · pinned " + r.PinShown + ", last read " + whenText(r.LastRead)
	}
	return out
}

// refsShown says whether the viewer of r may see references on repo's
// Rules page: as a read-level answer carries them, to people with live
// code host write on the repository (a grant never counts) and its admins.
// Without sign-in everyone who reaches the page may change it (editAccess),
// so they see them too. An access answer that can't be read shows none
// (fail closed).
func (s *Server) refsShown(r *http.Request, repo string, sf *settingsForm) bool {
	return s.refsShownTo(r, repo, sf.CanEdit)
}

// refsShownTo is refsShown for a viewer who may (canEdit) or may not
// change the repository's settings.
func (s *Server) refsShownTo(r *http.Request, repo string, canEdit bool) bool {
	if s.Auth == nil || canEdit {
		return true
	}
	u := s.Auth.Current(r)
	if u == nil || s.App == nil {
		return false
	}
	role, err := s.accessCheck().Role(r.Context(), access.Who{Login: u.Login, AccountID: u.ID}, access.Repo(repo), false)
	return err == nil && role >= access.Member
}

// agentRulesForm is what the form posted.
type agentRulesForm struct {
	title, text map[int]string // by place in the saved list
	// was and name are what a rule's panel read of it: its fingerprint and
	// its title (knowledge.WasField). A save finds the rule by them.
	was, name   map[int]string
	remove      map[int]bool
	refTitle    map[int]string
	refRemove   map[int]bool
	newTitle    string
	newText     string
	newSource   string
	newAddress  string
	newRefTitle string
	sentVersion string
	acceptID    int64
	acceptPin   string
	confirm     string

	// Add a skill: its folder (a git address), name, when and roles.
	newSkillAddress, newSkillName, newSkillWhen string
	newSkillRoles                               []string

	// The roles each rule is for (rule_role.3, with rule_roles.3 saying the
	// form showed them: a rule it didn't show keeps its roles) and the new
	// rule's (new_role).
	roles     map[int][]string
	rolesSent map[int]bool
	newRoles  []string

	// refMust is "Must agents read it?" of a reference, and refRoles who must,
	// both only for one whose panel asked (refRolesSent).
	refMust      map[int]bool
	refRoles     map[int][]string
	refRolesSent map[int]bool
	// refOpts: the panel showed the version and files of a must-read
	// reference (ref_opts), with refVersion and refFiles as posted.
	refOpts    map[int]bool
	refVersion map[int]string
	refFiles   map[int]string
	// newRef is a document or skill added in its panel, or put back by Undo.
	newRef *agentrules.Reference
	// newRefs are those ticked in the picker, added in one save.
	newRefs []agentrules.Reference
	// refAddress is the address of each reference whose panel showed it, and
	// changed the one that has another one now (readChanged).
	refAddress map[int]string
	changed    *agentrules.Reference
	// connected says that the form connected the document's app first.
	connected string
	// widen is "Let it read this document" for the document it adds, when
	// the workspace's connection may not read it yet (docwiden.go).
	widen *docWiden
}

// docLinks puts each document's address posted in form in the form it is read
// by: a link to a file on the code host (file says which one it names) is that
// file, and the address of a page in an app is read by that app's source, never
// as a web page.
func docLinks(form url.Values, file func(link string) (string, bool)) {
	for name, v := range form {
		if len(v) != 1 || name != knowledge.AddressField && name != "new_ref_address" && !strings.HasPrefix(name, "ref_address.") {
			continue
		}
		at, isFile := file(v[0])
		if isFile {
			v[0] = at
		}
		if name != "new_ref_address" || form.Get("new_ref_source") != "web" {
			continue
		}
		if app, ok := sources.AppOf(v[0]); ok {
			form.Set("new_ref_source", app.Name())
		} else if isFile {
			form.Set("new_ref_source", "git")
		}
	}
}

// readAgentRulesForm reads the posted form: rule fields are named by their
// place in the saved list (rule_title.3), so a removed or reordered list
// never mixes them up (the version catches a list that changed).
//
// A link in it to a file on the code host is read as that file (docLinks).
func readAgentRulesForm(s *Server, r *http.Request) agentRulesForm {
	docLinks(r.PostForm, hostWeb(s.webBase()).FileAt)
	f := agentRulesForm{title: map[int]string{}, text: map[int]string{}, was: map[int]string{}, name: map[int]string{}, remove: map[int]bool{},
		roles: map[int][]string{}, rolesSent: map[int]bool{}, newRoles: splitRoles(r.PostForm["new_role"]),
		refMust: map[int]bool{}, refRoles: map[int][]string{}, refRolesSent: map[int]bool{},
		refOpts: map[int]bool{}, refVersion: map[int]string{}, refFiles: map[int]string{},
		refTitle: map[int]string{}, refAddress: map[int]string{}, refRemove: map[int]bool{},
		newTitle: r.PostFormValue("new_title"), newText: r.PostFormValue("new_text"),
		newSource: r.PostFormValue("new_ref_source"), newAddress: strings.TrimSpace(r.PostFormValue("new_ref_address")),
		newRefTitle: r.PostFormValue("new_ref_title"), sentVersion: r.PostFormValue("v"), confirm: postedConfirm(r),
		newSkillAddress: strings.TrimSpace(r.PostFormValue("new_skill_address")), newSkillName: r.PostFormValue("new_skill_name"),
		newSkillWhen: r.PostFormValue("new_skill_when"), newSkillRoles: r.PostForm["new_skill_role"]}
	// The Accept button's value is the reference's ID and the version shown.
	if id, pin, ok := strings.Cut(r.PostFormValue("accept"), ":"); ok {
		f.acceptID, _ = strconv.ParseInt(id, 10, 64)
		f.acceptPin = pin
	}
	for k, vals := range r.PostForm {
		if len(vals) == 0 {
			continue
		}
		name, num, ok := strings.Cut(k, ".")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(num)
		if err != nil || n < 0 || n > 1000 {
			continue
		}
		switch name {
		case "rule_title":
			f.title[n] = vals[0]
		case "rule_text":
			f.text[n] = vals[0]
		case knowledge.WasField:
			f.was[n] = vals[0]
		case knowledge.NameField:
			f.name[n] = vals[0]
		case "rule_remove":
			f.remove[n] = true
		case "rule_roles":
			f.rolesSent[n] = true
		case "rule_role":
			f.roles[n] = splitRoles(vals)
		case "ref_title":
			f.refTitle[n] = vals[0]
		case "ref_address":
			f.refAddress[n] = vals[0]
		case "ref_remove":
			f.refRemove[n] = true
		case "ref_must":
			f.refMust[n] = vals[0] == "on"
		case "ref_roles":
			f.refRolesSent[n] = true
		case "ref_role":
			f.refRoles[n] = splitRoles(vals)
		case "ref_opts":
			f.refOpts[n] = true
		case "ref_version":
			f.refVersion[n] = vals[0]
		case "ref_files":
			f.refFiles[n] = vals[0]
		}
	}
	return f
}

// splitRoles are the roles of a form's fields: a box for each, or one choice
// that names several ("builder,planner").
func splitRoles(vals []string) []string {
	return strings.FieldsFunc(strings.Join(vals, ","), func(r rune) bool { return r == ',' })
}

// cleanLine is a one-line field as typed: its edges trimmed.
func cleanLine(s string) string { return strings.TrimSpace(s) }

// sameOrg says whether a git address names a repository of owner's
// organization: the same code host owner (docs/design/projects, "Who may
// read what"). An address it can't read as owner/repo is refused.
func sameOrg(address, owner string) (other string, ok bool) {
	named, _, found := strings.Cut(strings.TrimSpace(address), "/")
	if !found || named == "" {
		return "", false
	}
	return named, strings.EqualFold(named, owner)
}

// formReferences is a level's references after the form f: each as saved,
// those whose Remove is ticked left out and titles as posted, with what
// the form can't show (who added it) kept; then the new one, if the form
// adds one. A new one is refused with sign-in off, and a git one that
// isn't in owner's organization (sameOrg); addedBy is who adds it.
func formReferences(refs []agentrules.Reference, f agentRulesForm, owner, addedBy string, signedIn bool) ([]agentrules.Reference, string) {
	var out []agentrules.Reference
	for i, ref := range refs {
		if f.refRemove[i] {
			continue
		}
		if t, ok := f.refTitle[i]; ok {
			ref.Title = cleanLine(t)
		}
		if must, ok := f.refMust[i]; ok {
			ref.MustRead = must
		}
		if f.refRolesSent[i] {
			ref.Roles = postedRoles(f.refRoles[i])
		}
		if f.refOpts[i] {
			ref.Version, ref.Files = f.refVersion[i], strings.FieldsFunc(f.refFiles[i], func(r rune) bool { return r == '\n' || r == '\r' || r == ',' })
		}
		out = append(out, ref)
	}
	added := f.newRefs
	if why := knowledge.TooMany(len(out), len(added)); len(added) > 0 && why != "" {
		return nil, why
	}
	if f.newRef != nil {
		added = []agentrules.Reference{*f.newRef}
	}
	for _, ref := range added {
		ref.AddedBy = addedBy
		if why := newReferenceRefused(ref, owner, signedIn); why != "" {
			return nil, why
		}
		out = append(out, ref)
	}
	if f.newAddress != "" || cleanLine(f.newRefTitle) != "" {
		ref := agentrules.Reference{Source: f.newSource, Address: f.newAddress, Title: cleanLine(f.newRefTitle), AddedBy: addedBy}
		if why := newReferenceRefused(ref, owner, signedIn); why != "" {
			return nil, why
		}
		out = append(out, ref)
	}
	if ref, ok := f.newSkill(addedBy); ok {
		if why := newReferenceRefused(ref, owner, signedIn); why != "" {
			return nil, why
		}
		out = append(out, ref)
	}
	return agentrules.CleanReferences(out), ""
}

// newReferenceRefused is why ref can't be added at a level of owner's
// organization, or "": references are added only with sign-in on (they
// come from the server's file otherwise), and a git one only from owner's
// own organization.
func newReferenceRefused(ref agentrules.Reference, owner string, signedIn bool) string {
	if !signedIn {
		return "References can only be added when people sign in. Add it to the server's file, or turn sign-in on."
	}
	if !strings.EqualFold(strings.TrimSpace(ref.Source), "git") {
		return ""
	}
	if other, same := sameOrg(ref.Address, owner); !same && !isSkillRef(ref) {
		if other == "" {
			other = "that repository"
		}
		return other + " belongs to another account. Copy the document into " + owner + "."
	}
	return ""
}

// agentRulesNext is the repository's settings after the form f, or why not
// in plain words: the rules and references as posted, with what the form
// can't show (roles, principles, ids, who added a reference, pins) kept.
func agentRulesNext(st settings.Settings, f agentRulesForm, repo string, addedBy string, signedIn bool) (next settings.Settings, problem string) {
	next = st
	next.AgentRules = nextBlocks(st.AgentRules, f)
	refs, why := formReferences(st.AgentReferences, f, ownerOf(repo), addedBy, signedIn)
	if why != "" {
		return st, why
	}
	next.AgentReferences = refs
	for _, ref := range refs {
		if agentrules.LooksSecret(ref.Title) {
			return st, agentrules.SecretRefusal
		}
	}
	if err := agentrules.Check("this repository", next.AgentRules); err != nil {
		return st, err.Error()
	}
	if err := agentrules.CheckReferences("this repository", next.AgentReferences); err != nil {
		return st, err.Error()
	}
	if err := agentrules.CheckPrincipleReferences("this repository", next.AgentRules, next.AgentReferences); err != nil {
		return st, err.Error()
	}
	return next, ""
}

// nextBlocks is a level's rules after the form f, cleaned
// (agentrules.Clean): each rule as posted, those whose Remove is ticked
// left out, the new one added; principles and what the form can't show
// (roles) kept. A rule the form didn't post (one added before a lock
// above, shown as text) stays as it was.
func nextBlocks(blocks []agentrules.Block, f agentRulesForm) []agentrules.Block {
	var out []agentrules.Block
	for i, b := range blocks {
		if b.IsPrinciple() {
			out = append(out, b)
			continue
		}
		if f.remove[i] {
			continue
		}
		out = append(out, editedBlock(b, i, f))
	}
	if title, text := cleanLine(f.newTitle), strings.TrimSpace(strings.ReplaceAll(f.newText, "\r\n", "\n")); title != "" || text != "" {
		out = append(out, agentrules.Block{Title: title, Text: text, Roles: postedRoles(f.newRoles)})
	}
	return agentrules.Clean(out)
}

// perRule reports whether the form is about told rules alone, each sent with
// what its panel read: then a save is refused only for a rule that changed,
// not for any change to the list.
func (f agentRulesForm) perRule() bool {
	return len(f.was) > 0 && len(f.refTitle) == 0 && len(f.refRemove) == 0 && f.newRef == nil && len(f.newRefs) == 0 &&
		f.newTitle == "" && f.newText == "" && f.acceptID == 0
}

// resolved is f with each rule's fields moved to where that rule is in
// blocks now, found by what its panel read and never by its place. gone are
// the places in the form, lowest first, of rules removed since the panel read
// them, and moved says that one changed. Only rules the form changes count:
// a page that posts every rule it shows is never refused for another one.
func (f agentRulesForm) resolved(blocks []agentrules.Block) (g agentRulesForm, gone []int, moved bool) {
	g = f
	g.title, g.text, g.remove, g.roles, g.rolesSent = map[int]string{}, map[int]string{}, map[int]bool{}, map[int][]string{}, map[int]bool{}
	for n, was := range f.was {
		if f.untouched(n) {
			continue
		}
		at, where := knowledge.Locate(blocks, was, f.name[n])
		switch where {
		case knowledge.Removed:
			gone = append(gone, n)
			continue
		case knowledge.Changed:
			moved = true
		}
		if t, ok := f.title[n]; ok {
			g.title[at] = t
		}
		if t, ok := f.text[n]; ok {
			g.text[at] = t
		}
		g.remove[at], g.roles[at], g.rolesSent[at] = f.remove[n], f.roles[n], f.rolesSent[n]
	}
	slices.Sort(gone)
	return g, gone, moved
}

// untouched reports whether the form leaves rule n as its panel read it.
func (f agentRulesForm) untouched(n int) bool {
	if f.remove[n] {
		return false
	}
	_, title := f.title[n]
	_, text := f.text[n]
	return !title && !text && !f.rolesSent[n] || knowledge.Print(editedBlock(agentrules.Block{}, n, f)) == f.was[n]
}

const (
	ruleGoneWords    = "This rule was removed while you had it open."
	ruleChangedWords = "This rule changed while you had it open. Here it is as it is now, with what you typed in the boxes."
	ruleTwiceWords   = "You already have this rule."
)

// sayNow says, beside each rule whose box holds other words than blocks (the
// rules as saved), what the rule says now.
func (v *agentRulesView) sayNow(blocks []agentrules.Block) {
	for i, row := range v.Rules {
		if row.At >= len(blocks) {
			continue
		}
		if b := blocks[row.At]; b.Title != row.Title || b.Text != row.Text {
			v.Rules[i].Now = b.Title + ": " + b.Text
		}
	}
}

// keepPosted shows the form f as it was posted, so a refused save or the
// "Looser:" question loses nothing typed or ticked, and the yes button sends the
// same change again: each rule's and reference's title, text and Remove,
// and the new rule and reference.
func (v *agentRulesView) keepPosted(f agentRulesForm) {
	for i := range v.Rules {
		at := v.Rules[i].At
		if t, ok := f.title[at]; ok {
			v.Rules[i].Title = t
		}
		if t, ok := f.text[at]; ok {
			v.Rules[i].Text = t
		}
		v.Rules[i].Removed = f.remove[at]
		if f.rolesSent[at] {
			v.Rules[i].Roles = skillRoleChoices(postedRoles(f.roles[at]))
		}
	}
	for i := range v.Refs {
		at := v.Refs[i].At
		if t, ok := f.refTitle[at]; ok {
			v.Refs[i].Title = t
		}
		v.Refs[i].Removed = f.refRemove[at]
	}
	v.NewTitle, v.NewText, v.NewRefSource, v.NewRefAddress, v.NewRefTitle = f.newTitle, f.newText, f.newSource, f.newAddress, f.newRefTitle
	v.NewSkillAddress, v.NewSkillName, v.NewSkillWhen = f.newSkillAddress, f.newSkillName, f.newSkillWhen
	v.SkillRoles = skillRoleChoices(f.newSkillRoles)
	v.NewRoles = skillRoleChoices(f.newRoles)
}

// agentRulesShow answers a press about the rules agents are told, or their
// documents, with its side panel on Knowledge: code is the status without
// script; with htmx the answer is 200 with the problem in the panel, since
// htmx drops other answers.
func (s *Server) agentRulesShow(w http.ResponseWriter, r *http.Request, repo string, code int, edit func(v *agentRulesView)) {
	v := &agentRulesView{}
	if edit != nil {
		edit(v)
	}
	post := repoPath(repo) + "/rules/agent-rules"
	st := settingsNow(r.Context(), s, repo)
	res := panels.Result{Problem: v.Problem, Ways: v.Ways, Saved: v.Saved, Ask: v.Looser, Confirm: v.Confirm, AskTitle: v.AskTitle, Say: v.Say, Post: post}
	switch {
	case v.Stale:
		res.Problem = panelStale
	case v.Unchanged:
		res.Note = levelUnchanged
	}
	if v.Again || v.Problem != "" || v.Remap || len(v.Looser) > 0 || v.Stale && strings.HasPrefix(r.PostFormValue("action"), agentRulesAdd) { // nothing typed is lost
		res.Posted = r.PostForm
		if v.Remap {
			res.Posted = knowledge.Remap(r.PostForm, st.AgentRules)
		}
	}
	if len(v.UndoFields) > 0 {
		res.UndoBy = &uiAction{Post: post, Fields: v.UndoFields}
	}
	answerKnowledge(s, w, r, repo, knowledge.PanelOf(r.PostForm, st.AgentRules, st.AgentReferences, v.Saved != ""), code, res)
}

// undoingField says that a post puts an earlier save back.
const undoingField = "undoing"

// agentRulesSay is the question of going from one level's rules and documents
// to the next ones, in plain words: agents stop getting one, or get it changed.
func agentRulesSay(rules, nextRules []agentrules.Block, refs, nextRefs []agentrules.Reference) looser.Question {
	var qs []looser.Question
	less := func(gone, changed bool, remove, change string) {
		switch {
		case gone:
			qs = append(qs, looser.Of(remove))
		case changed:
			qs = append(qs, looser.Of(change))
		}
	}
	gone, changed := lessOf(rules, nextRules, func(b agentrules.Block) string { return b.Title })
	less(gone, changed, looser.RemoveRule, looser.ChangeRule)
	gone, changed = lessOf(refs, nextRefs, func(r agentrules.Reference) string { return r.Title })
	less(gone, changed, looser.RemoveDocument, looser.ChangeDocument)
	if len(qs) == 0 {
		return looser.Of(string(levels.AgentRules))
	}
	return looser.Join(qs...)
}

// lessOf reports whether next leaves out one of was, by name, or changes one.
func lessOf[T any](was, next []T, name func(T) string) (gone, changed bool) {
	for _, w := range was {
		i := slices.IndexFunc(next, func(n T) bool { return name(n) == name(w) })
		gone = gone || i < 0
		changed = changed || i >= 0 && !reflect.DeepEqual(next[i], w)
	}
	return gone, changed
}

// saveAgentRules is POST /r/<owner>/<name>/rules/agent-rules: Save (the
// rules and references as the form shows them) and Accept (the held version
// of one of the repository's references). Admin access is checked again
// here, whatever the page showed. A save is made only when the version sent
// is still the one in force, read under the settings lock; one that could
// let a pull request pass that failed before (a removed rule) lists the
// "Looser:" lines first and saves only when the yes button sends them back. A new
// reference past the organization's 10 MB is refused before anything is
// saved.
func (s *Server) saveAgentRules(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		http.NotFound(w, r)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, agentRulesMaxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	action := r.PostFormValue("action")
	f := readAgentRulesForm(s, r)
	if f.acceptID != 0 {
		action = agentRulesAccept
	}
	problem := func(code int, msg string) {
		s.agentRulesShow(w, r, repo, code, func(v *agentRulesView) {
			v.Problem = msg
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
	if who := r.PostFormValue(knowledge.ScopeField); who != "" && who != knowledge.ScopeHere {
		// "Who gets it?" (#1552): everyone in the workspace, only from an
		// add panel; anything else is refused, so nothing is saved for
		// the wrong place.
		if who != knowledge.ScopeAll || (action != agentRulesAdd && action != agentRulesAddDoc && action != agentRulesAddDocs) {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
			return
		}
		knowledgeForAll(s, w, r, repo, action)
		return
	}
	switch action {
	case agentRulesAccept:
		s.acceptReference(w, r, repo, f)
	case agentRulesReadAgain:
		readAgain(s, w, r, repo, problem)
	case agentRulesSave:
		f.changed = changedDoc(settingsNow(r.Context(), s, repo).AgentReferences, f.refAddress, repo)
		s.saveAgentRulesForm(w, r, repo, f, problem)
	case agentRulesAdd:
		// The words of "Add a house rule": a told rule is saved now, a
		// checked one is asked about first (knowledge.Desk.Add).
		words := strings.TrimSpace(r.PostFormValue(knowledge.WordsField))
		switch {
		case words == "":
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Write the rule first.")
		case r.PostFormValue(knowledge.CheckField) == "yes":
			answerKnowledge(s, w, r, repo, "addrule", http.StatusOK, panels.Result{Posted: r.PostForm})
		default:
			f.newTitle, f.newText, f.newRoles = knowledge.Title(words), words, splitRoles(r.PostForm[knowledge.RoleField])
			if t := cleanLine(r.PostFormValue(addTitleField)); t != "" {
				f.newTitle = t
			}
			s.saveAgentRulesForm(w, r, repo, f, problem)
		}
	case agentRulesAddDoc, agentRulesAgainDoc:
		ref := knowledge.PostedDoc(r.PostForm, repo, action == agentRulesAgainDoc)
		if ref.Address == "" {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Give the address of the document first.")
			return
		}
		f.newRef = &ref
		connected, ok := connectFirst(s, w, r, repo, ref)
		if !ok {
			return
		}
		f.connected = connected
		s.saveAgentRulesForm(w, r, repo, f, func(code int, msg string) { problem(code, connected+msg) })
	case agentRulesAddDocs:
		f.newRefs = knowledge.PickedDocs(r.PostForm)
		if len(f.newRefs) == 0 {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Tick a document first.")
			return
		}
		if i := slices.IndexFunc(f.newRefs, func(ref agentrules.Reference) bool { return ref.IsSkill() && ref.When == "" }); i >= 0 {
			problem(http.StatusUnprocessableEntity, "Nothing was saved. Say when agents use "+f.newRefs[i].Name+".")
			return
		}
		s.saveAgentRulesForm(w, r, repo, f, problem)
	case promptApply, promptSkip:
		s.decidePrompt(w, r, repo, action == promptApply, problem)
	default:
		problem(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
	}
}

// acceptReference moves the pin of one of the repository's references to
// the version it holds, when that is still the version the person read.
func (s *Server) acceptReference(w http.ResponseWriter, r *http.Request, repo string, f agentRulesForm) {
	db := s.referenceStore()
	by := s.user(r)
	if db == nil {
		s.agentRulesShow(w, r, repo, http.StatusServiceUnavailable, func(v *agentRulesView) {
			v.Problem = "Nothing was changed: saved references can't be reached just now. Try again in a minute."
		})
		return
	}
	// Only this repository's own references: the server's are accepted by
	// whoever runs the server, not here.
	own, err := db.References(r.Context(), store.RefLevelRepository, repo)
	i := slices.IndexFunc(own, func(x store.StoredReference) bool { return x.ID == f.acceptID })
	if err != nil || i < 0 {
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) {
			v.Stale = true
		})
		return
	}
	was := own[i]
	// The move goes in the repository's audit, so its level is needed
	// first: without it nothing is moved.
	sr, err := s.levelsRepo(r.Context(), repo, s.readRepoID(r.Context(), repo))
	if err != nil {
		s.Log.Warn("rules for agents: couldn't read the repository for the audit, so nothing was accepted", "repo", repo, "err", err)
		s.agentRulesShow(w, r, repo, http.StatusServiceUnavailable, func(v *agentRulesView) {
			v.Problem = "Nothing was changed: the repository can't be read from the code host just now. Try again in a minute."
		})
		return
	}
	level := levels.Ref{Kind: levels.Repo, ID: store.RepoKey(sr.Host, sr.RepoID), Name: sr.Name}
	got, moved, err := db.AcceptReference(r.Context(), f.acceptID, f.acceptPin, s.heldByOf(r).who(), level)
	switch {
	case err != nil:
		s.Log.Warn("rules for agents: couldn't accept a reference", "repo", repo, "err", err)
		s.agentRulesShow(w, r, repo, http.StatusServiceUnavailable, func(v *agentRulesView) {
			v.Problem = "Nothing was changed: the new version couldn't be accepted just now. Try again in a minute."
		})
	case !moved:
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) { v.Stale = true })
	default:
		// In the audit (AcceptReference); the log line says the same.
		s.Log.Info("reference accepted", "repo", repo, "by", by, "reference", was.Ref(), "from", was.Pin, "to", got.Pin)
		s.askSkillAccepted(r.Context(), store.RefLevelRepository, repo, s.heldByOf(r).who().Login, was.Reference)
		s.forgetMerge(repo)
		s.afterSettings(repo)
		s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) {
			v.Saved = "“" + was.Title + "” now uses the new version"
		})
	}
}

// changedDoc is the document among refs that a form gives another address, as
// it is with it; nil for none.
func changedDoc(refs []agentrules.Reference, address map[int]string, repo string) *agentrules.Reference {
	for i, ref := range refs {
		if a, ok := address[i]; ok && strings.TrimSpace(a) != ref.Address {
			placed := knowledge.Placed(ref, a, repo)
			return &placed
		}
	}
	return nil
}

// readdressed is st with the addresses a form gives its documents, or why not.
// Everything else about each stays, also which checked rules name it: a
// document that is somewhere else now is the same document.
func readdressed(st settings.Settings, address map[int]string, repo, addedBy string, signedIn bool) (settings.Settings, string) {
	refs, blocks := slices.Clone(st.AgentReferences), slices.Clone(st.AgentRules)
	for i, was := range refs {
		ref := changedDoc(refs[i:i+1], map[int]string{0: cmp.Or(address[i], was.Address)}, repo)
		if ref == nil {
			continue
		}
		ref.AddedBy = addedBy
		if why := newReferenceRefused(*ref, ownerOf(repo), signedIn); why != "" {
			return st, why
		}
		refs[i] = *ref
		for j := range blocks {
			if at := slices.Index(blocks[j].References, was.Ref()); at >= 0 {
				blocks[j].References = slices.Clone(blocks[j].References)
				blocks[j].References[at] = ref.Ref()
			}
		}
	}
	st.AgentReferences, st.AgentRules = refs, blocks
	return st, ""
}

// anywayField saves a document though it can't be read now.
const anywayField = "anyway"

// docReadWait bounds the one read of a document before it is saved.
const docReadWait = 15 * time.Second

// agentRulesReadAgain reads one of the repository's documents now, rather than
// at its next daily read, so an edit reaches agents at once.
const agentRulesReadAgain = "read_again"

// readAgain is the press of Read it again now.
func readAgain(s *Server, w http.ResponseWriter, r *http.Request, repo string, problem func(int, string)) {
	id, _ := strconv.ParseInt(r.PostFormValue("doc"), 10, 64)
	db := s.referenceStore()
	if db == nil || s.ReadAgain == nil {
		problem(http.StatusServiceUnavailable, "Documents can't be read just now. Try again in a minute.")
		return
	}
	saved, err := db.References(r.Context(), store.RefLevelRepository, repo)
	if err != nil {
		problem(http.StatusServiceUnavailable, "Documents can't be read just now. Try again in a minute.")
		return
	}
	i := slices.IndexFunc(saved, func(x store.StoredReference) bool { return x.ID == id })
	if i < 0 {
		problem(http.StatusConflict, "This document isn't listed any more. Reload the page.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*docReadWait)
	defer cancel()
	now, read, err := s.ReadAgain(ctx, id)
	said := "Read again. Nothing changed in it."
	switch {
	case err != nil || !read:
		problem(http.StatusServiceUnavailable, "It couldn't be read again just now: another read of it may be running. Try again in a minute.")
		return
	case now.Problem != "":
		said = "It was asked for again, and still can't be read."
	case now.HeldPin != "" && now.HeldPin != saved[i].HeldPin:
		said = "Read again: a new version waits for you to accept it."
	case now.Pin != saved[i].Pin:
		said = "Read again: agents get the new text now."
	}
	s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) { v.Saved = said })
}

// readBefore reads ref once before the form on r saves it. asked is false
// when nothing here reads it yet, and when the person said to save it anyway
// or puts it back.
func readBefore(ctx context.Context, s *Server, r *http.Request, repo string, ref agentrules.Reference) (got agentrules.Read, why string, asked bool) {
	src, ok := sources.Default.Lookup(ref.Source)
	if s.ReadDoc == nil || !ok || src.Check(ref.Address) != nil || r.PostFormValue(anywayField) != "" || r.PostFormValue(undoingField) != "" {
		return got, "", false
	}
	got = s.ReadDoc(ctx, store.StoredReference{Level: store.RefLevelRepository, Repo: strings.ToLower(repo), Org: ownerOf(repo), Reference: ref})
	switch {
	case got.Err != nil:
		why = got.Err.Error()
	case strings.TrimSpace(got.Text) == "" && !ref.IsSkill():
		why = "Mergepace found no text there, so agents would get only its title. If the page is in an app, such as your team's wiki, pick that app here."
	case strings.HasSuffix(strings.TrimSpace(got.Text), sources.CutNote):
		why = "It is longer than " + strconv.Itoa(sources.MaxDocBytes/1024) + " KB, so agents would get only the start of it."
	}
	return got, why, true
}

// againWith is a press that sends the form on r again, each value as change
// gives it (false leaves it out), with more added.
func againWith(r *http.Request, repo, label string, change func(name, value string) (string, bool), more ...uiField) *uiAction {
	a := &uiAction{Label: label, Post: repoPath(repo) + "/rules/agent-rules", Target: "#panel"}
	for _, name := range slices.Sorted(maps.Keys(r.PostForm)) {
		for _, v := range r.PostForm[name] {
			if v, keep := change(name, v); keep {
				a.Fields = append(a.Fields, uiField{Name: name, Value: v})
			}
		}
	}
	a.Fields = append(a.Fields, more...)
	return a
}

func asSent(_, value string) (string, bool) { return value, true }

// cantReadDoc reads ref once before the form on r saves it: its own title,
// and why agents wouldn't get it, or not all of it, with the ways on; "" when
// it can be read (readBefore).
func cantReadDoc(s *Server, r *http.Request, repo string, ref agentrules.Reference) (title, why string, ways []*uiAction) {
	ctx, cancel := context.WithTimeout(r.Context(), docReadWait)
	defer cancel()
	got, why, _ := readBefore(ctx, s, r, repo, ref)
	if why == "" {
		return got.Title, "", nil
	}
	label, field := "Add anyway", knowledge.AddressField
	if r.PostFormValue("action") == agentRulesSave {
		label = "Save anyway"
		for name, v := range r.PostForm {
			if strings.HasPrefix(name, "ref_address.") && knowledge.Placed(ref, v[0], repo).Address == ref.Address {
				field = name
			}
		}
	}
	if to := sources.MovedTo(why); got.Err != nil && to != "" {
		ways = append(ways, againWith(r, repo, "Use the new address", func(name, value string) (string, bool) {
			if name == field {
				value = to
			}
			return value, true
		}))
	}
	return "", why, append(ways, againWith(r, repo, label, asSent, uiField{Name: anywayField, Value: "1"}))
}

// pickedReads is how many ticked pages are read at a time before they are
// saved.
const pickedReads = 4

// cantReadPicked is cantReadDoc for the pages of connected apps among refs,
// the ticked ones, which get their own titles: a page ticked in the picker is
// checked as one whose address is pasted.
func cantReadPicked(s *Server, r *http.Request, repo string, refs []agentrules.Reference) (why string, ways []*uiAction) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*docReadWait)
	defer cancel()
	whys := make([]string, len(refs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, pickedReads)
	for i := range refs {
		if refs[i].Source == "git" {
			continue // listed from the files Mergepace read
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			got, why, _ := readBefore(ctx, s, r, repo, refs[i])
			refs[i], whys[i] = knowledge.Named(refs[i], got.Title), why
		})
	}
	wg.Wait()
	bad := map[string]bool{}
	first := -1
	for i, w := range whys {
		if w != "" {
			bad[refs[i].Source+" "+refs[i].Address] = true
			if first < 0 {
				first = i
			}
		}
	}
	if first < 0 {
		return "", nil
	}
	if left := len(refs) - len(bad); left > 0 {
		ways = append(ways, againWith(r, repo, "Add the "+plural(left, "other", "others"), func(name, value string) (string, bool) {
			one := knowledge.PickedDocs(url.Values{knowledge.PickField: {value}})
			return value, name != knowledge.PickField || len(one) == 0 || !bad[one[0].Source+" "+one[0].Address]
		}))
	}
	why = refs[first].Title + ": " + whys[first]
	if len(bad) > 1 {
		why = plural(len(bad), "page", "pages") + " can't be read. " + why
	}
	return why, append(ways, againWith(r, repo, "Add anyway", asSent, uiField{Name: anywayField, Value: "1"}))
}

// saveAgentRulesForm saves the rules and references as posted.
func (s *Server) saveAgentRulesForm(w http.ResponseWriter, r *http.Request, repo string, f agentRulesForm, problem func(int, string)) {
	_, uid := s.userID(r)
	addedBy := ""
	if uid != 0 {
		addedBy = strconv.FormatInt(uid, 10)
	}
	signedIn := s.Auth != nil
	// A new reference past the cap is refused before anything is saved.
	if _, skill := f.newSkill(""); f.newAddress != "" || skill || f.newRef != nil || len(f.newRefs) > 0 {
		if db := s.referenceStore(); db != nil {
			held, holder, err := db.ReferencesHeld(r.Context(), store.RefLevelRepository, repo)
			if err == nil && held >= agentrules.MaxReferenceBytes {
				problem(http.StatusUnprocessableEntity, "Nothing was saved. "+agentrules.FullMessage(holder))
				return
			}
		}
	}
	// A repository file must be one the person can read themselves,
	// checked now with their own code host access (not a kept answer).
	if why, code := s.mayReadReference(r, repo, f); why != "" {
		problem(code, "Nothing was saved. "+why)
		return
	}
	notYet := func(why string, ways []*uiAction) {
		s.agentRulesShow(w, r, repo, http.StatusUnprocessableEntity, func(v *agentRulesView) { v.Problem, v.Ways = f.connected+"Nothing was saved yet. "+why, ways })
	}
	if ref, ok := f.newDoc(); ok {
		levelID, slug := repoWorkspace(r.Context(), s, repo)
		d, ok := widenOrRefuse(docWidenStep(r.Context(), s, r, ref, levelID, slug, repo))(problem)
		if !ok {
			return
		}
		f.widen = d
		if d == nil { // else the connection is asked about first
			title, why, ways := cantReadDoc(s, r, repo, ref)
			if why != "" {
				notYet(why, ways)
				return
			}
			if f.newRef != nil {
				*f.newRef = knowledge.Named(*f.newRef, title)
			}
		}
	}
	if why, ways := cantReadPicked(s, r, repo, f.newRefs); why != "" {
		notYet(why, ways)
		return
	}
	by, at := s.user(r), s.Now().UTC()
	const (
		saved = iota
		unchanged
		stale
		ask
		refused
		removed
		changed
		twice
	)
	var (
		out                int
		msg                string
		lines              []string
		was, wanted        settings.Settings      // before a save that asks first, and what it asks for
		wasRefs, savedRefs []agentrules.Reference // the references before and after a save
		wasRules           []agentrules.Block
		twin               string // the panel of the rule a new one repeats
	)
	_, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		lines = nil
		f := f
		if f.perRule() {
			g, gone, moved := f.resolved(st.AgentRules)
			switch {
			case len(gone) > 0:
				out = removed
				return
			case moved:
				out = changed
				return
			}
			f = g
		} else if agentRulesVersion(*st) != f.sentVersion {
			out = stale
			return
		}
		if at := knowledge.Twin(st.AgentRules, f.newText); f.newText != "" && at >= 0 {
			out, twin = twice, knowledge.Of(knowledge.ToldID, knowledge.Print(st.AgentRules[at]))
			return
		}
		from, why := readdressed(*st, f.refAddress, repo, addedBy, signedIn)
		if why != "" {
			out, msg = refused, why
			return
		}
		next, why := agentRulesNext(from, f, repo, addedBy, signedIn)
		if why != "" {
			out, msg = refused, why
			return
		}
		if agentRulesVersion(next) == agentRulesVersion(*st) {
			out = unchanged
			return
		}
		lines = agentRulesLooser(from, next, notSentPlainRules(st.AgentRules, f), removedReferences(st.AgentReferences, f))
		lines = f.widen.looserLines(lines)
		if len(lines) > 0 && f.confirm != looserKey(lines) {
			out, was, wanted = ask, from, next
			return
		}
		out = saved
		wasRefs, savedRefs, wasRules = st.AgentReferences, next.AgentReferences, from.AgentRules
		st.AgentRules, st.AgentReferences = next.AgentRules, next.AgentReferences
		st.UpdatedBy, st.UpdatedAt = by, at
	})
	switch {
	case err != nil:
		code, m, held := heldRefused(err, saveErrCode(w, err))
		if !held {
			m = "Nothing was saved: " + m
		}
		problem(code, m)
		return
	case out == stale:
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) { v.Stale = true })
		return
	case out == refused:
		problem(http.StatusUnprocessableEntity, "Nothing was saved. "+msg)
		return
	case out == removed:
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) {
			v.Problem, v.Ways = ruleGoneWords, addAgain(repo, agentRulesVersion(settingsNow(r.Context(), s, repo)), f)
		})
		return
	case out == changed:
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) { v.Problem, v.Remap = ruleChangedWords, true })
		return
	case out == twice:
		s.agentRulesShow(w, r, repo, http.StatusUnprocessableEntity, func(v *agentRulesView) {
			v.Problem, v.Ways = ruleTwiceWords, []*uiAction{{Label: "Open that rule", Href: knowledgeAt(repo, twin)}}
		})
		return
	case out == ask:
		s.agentRulesShow(w, r, repo, http.StatusConflict, func(v *agentRulesView) {
			v.Looser, v.Confirm, v.Say = lines, looserKey(lines), agentRulesSay(was.AgentRules, wanted.AgentRules, was.AgentReferences, wanted.AgentReferences)
			if f.widen != nil {
				v.AskTitle, v.Say = f.widen.Ask(), f.widen.say()
			}
			if r.PostFormValue(undoingField) != "" {
				v.Say = v.Say.Undo()
			}
		})
		return
	case out == unchanged:
		s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) { v.Unchanged = true })
		return
	}
	if f.widen != nil {
		if code, why := repoWiden(s, r, repo, f.widen, wasRefs); why != "" {
			problem(code, "Nothing was saved. "+why)
			return
		}
	}
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "agent rules")
	s.askSkillReviews(r.Context(), store.RefLevelRepository, repo, s.heldByOf(r).who().Login, skillChanges(wasRefs, savedRefs))
	closeRemovedSkillReviews(r.Context(), s.skillReviewStore(), s.Log, s.Now(), store.RefLevelRepository, strings.ToLower(repo), s.heldByOf(r).who(), func() (levels.Ref, error) {
		sr, err := s.levelsRepo(r.Context(), repo, s.readRepoID(r.Context(), repo))
		return levels.Ref{Kind: levels.Repo, ID: store.RepoKey(sr.Host, sr.RepoID), Name: sr.Name}, err
	}, wasRefs, savedRefs)
	s.afterAgentRules(repo)
	s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) {
		v.Saved, v.UndoFields = knowledge.Undo(wasRules, after.AgentRules, wasRefs, after.AgentReferences, agentRulesVersion(after))
		if len(v.UndoFields) > 0 {
			v.UndoFields = append(v.UndoFields, uiField{Name: undoingField, Value: "1"})
		}
		if note := knowledge.FollowNow(wasRefs, after.AgentReferences); note != "" {
			v.Saved += " " + note
		}
	})
}

// afterAgentRules is what follows a save of repo's rules for agents: its
// pull requests are decided and checked again with them.
func (s *Server) afterAgentRules(repo string) {
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo)
	s.queueRepoChecks(repo)
	s.afterSettings(repo)
}

// gitRepoOf is the repository a git reference's address names
// (owner/repo:path, owner/repo.wiki), or "" when it names none.
func gitRepoOf(address string) string {
	repoPart, _, _ := strings.Cut(strings.TrimSpace(address), ":")
	owner, name, ok := strings.Cut(repoPart, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return ""
	}
	if wiki, ok := strings.CutSuffix(name, ".wiki"); ok && wiki != "" {
		name = wiki
	}
	return owner + "/" + name
}

// mayReadReference is why the person on r can't add the new git reference
// f posts on repo's page, with its status, or "" when they can
// (mayReadNewReference).
func (s *Server) mayReadReference(r *http.Request, repo string, f agentRulesForm) (string, int) {
	if f.newAddress != "" {
		if why, code := s.mayReadNewReference(r, ownerOf(repo), agentrules.Reference{Source: f.newSource, Address: f.newAddress}); why != "" {
			return why, code
		}
	}
	if f.newRef != nil || f.changed != nil {
		ref, _ := f.newDoc()
		return s.mayReadNewReference(r, ownerOf(repo), ref)
	}
	if ref, ok := f.newSkill(""); ok {
		return s.mayReadNewReference(r, ownerOf(repo), ref)
	}
	asked := map[string]bool{} // each repository once
	for _, ref := range f.newRefs {
		of := strings.ToLower(gitRepoOf(ref.Address))
		if asked[of] {
			continue
		}
		asked[of] = true
		if why, code := s.mayReadNewReference(r, ownerOf(repo), ref); why != "" {
			return why, code
		}
	}
	return "", 0
}

// mayReadNewReference is why the person on r can't add ref at a level of
// owner's organization, with its status, or "" when they can (or it isn't
// a repository file, or another rule refuses it first:
// newReferenceRefused). It asks the code host now whether the person can
// read that repository (docs/design/projects, "The person must be able to
// read it"); an answer that can't be had refuses (fail closed).
func (s *Server) mayReadNewReference(r *http.Request, owner string, ref agentrules.Reference) (string, int) {
	if !strings.EqualFold(strings.TrimSpace(ref.Source), "git") || s.Auth == nil {
		return "", 0
	}
	if _, same := sameOrg(ref.Address, owner); !same {
		return "", 0 // refused as another organization's, or a skill read only while public
	}
	name := agentrules.Reference{Source: "git", Address: strings.TrimSpace(ref.Address)}.Ref()
	target := gitRepoOf(ref.Address)
	login, id := s.userID(r)
	if target == "" {
		return "", 0 // the source's own check says what is wrong
	}
	cantRead := "You can't read " + name + " yourself, so you can't add it here."
	if login == "" || id == 0 || s.GitHub == nil {
		return cantRead, http.StatusForbidden
	}
	tOwner, tName, _ := strings.Cut(target, "/")
	perm, got, err := s.GitHub.Permission(r.Context(), tOwner, tName, login)
	if err != nil {
		s.Log.Warn("rules for agents: couldn't check who can read a reference", "owner", owner, "reference", name, "err", err)
		return "Mergepace couldn't check that you can read " + name + " just now. Try again in a minute.", http.StatusServiceUnavailable
	}
	if got != id || access.FromCodeHost(perm) < access.Viewer {
		return cantRead, http.StatusForbidden
	}
	return "", 0
}

// skillRoleChoice is one role of Add a skill's roles, ticked or not.
type skillRoleChoice struct {
	Role, Title string
	On          bool
}

// skillRoleChoices are the roles a skill can be for, those in on ticked.
// None ticked means every role, as for rules blocks.
func skillRoleChoices(on []string) []skillRoleChoice {
	var out []skillRoleChoice
	for _, role := range agentrules.Roles {
		out = append(out, skillRoleChoice{Role: role, Title: capitalize(role) + "s", On: slices.Contains(on, role)})
	}
	return out
}

// skillRolesText is who a skill is for, in words: "builders", "builders
// and reviewers", "every role" when it names none.
func skillRolesText(roles []string) string {
	if len(roles) == 0 {
		return "every role"
	}
	words := make([]string, len(roles))
	for i, r := range roles {
		words[i] = r + "s"
	}
	if len(words) == 1 {
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// skillScripts are the files of a skill's saved text (sources.EncodeSkill)
// that aren't its SKILL.md or Markdown (agentrules.HasScripts); nil when
// there are none or nothing was read.
func skillScripts(text string) []string {
	files, err := sources.DecodeSkill(text)
	if err != nil {
		return nil
	}
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Path
	}
	return agentrules.HasScripts(names)
}

// isSkillRef is whether ref, as typed, is a skill.
func isSkillRef(ref agentrules.Reference) bool {
	return strings.EqualFold(strings.TrimSpace(ref.Kind), agentrules.KindSkill)
}

// newSkill is the skill Add a skill posts, added by addedBy, and whether
// one was posted (any of its fields typed). A skill is a folder in a
// repository, so its source is git; its title is its name.
func (f agentRulesForm) newSkill(addedBy string) (agentrules.Reference, bool) {
	if f.newSkillAddress == "" && cleanLine(f.newSkillName) == "" && cleanLine(f.newSkillWhen) == "" {
		return agentrules.Reference{}, false
	}
	var roles []string
	for _, role := range f.newSkillRoles {
		if role = strings.TrimSpace(role); role != "" {
			roles = append(roles, role)
		}
	}
	name := cleanLine(f.newSkillName)
	if name == "" {
		name = skillFolderName(f.newSkillAddress)
	}
	return agentrules.Reference{Source: "git", Address: f.newSkillAddress, Kind: agentrules.KindSkill,
		Name: name, When: cleanLine(f.newSkillWhen), Roles: roles, AddedBy: addedBy}, true
}

// skillFolderName is the name of the folder a skill's address points to
// (acme/skills:tools/systematic-debugging@main → systematic-debugging), in
// lower case: the name a skill takes when none is typed. "" when the
// address names no folder.
func skillFolderName(address string) string {
	_, place, ok := strings.Cut(strings.TrimSpace(address), ":")
	if !ok {
		return ""
	}
	place, _, _ = strings.Cut(place, "@")
	place = strings.Trim(place, "/")
	if place == "" {
		return ""
	}
	return strings.ToLower(path.Base(place))
}

// What agents get about the code (docs/design/prompts/README.md, "What a
// person sees"): part 2 as start_info sends it, on Knowledge › Your code. It
// reads only saved data (the kept file list, saved findings and saved
// settings): no code host call on the page's request path.

const (
	aboutCodeNoTree  = "Mergepace hasn't read this repository's file list yet. Agents work as usual until then."
	aboutCodeNothing = "Mergepace has nothing true to say about this repository's code yet. Agents work as usual until then."
	aboutCodeOffText = "Agents aren't told this."
	aboutCodeUnread  = "This setting can't be read just now, so agents aren't told this. Try again in a minute."
)

// aboutCodeNow is the text agents get about repo's code, or why they get
// none, and whether it is turned on.
func aboutCodeNow(ctx context.Context, s *Server, repo string) (on bool, text, why string) {
	if s.Router == nil {
		return false, "", aboutCodeOffText
	}
	var lv *levelsRead
	var readErr error
	read := func() (*levelsRead, error) {
		if lv == nil && readErr == nil {
			lv, readErr = s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		}
		return lv, readErr
	}
	on = aboutCodeOn(s.Router, repo, s.Settings != nil, read)
	if _, err := read(); err != nil {
		return false, "", aboutCodeUnread
	}
	switch tree, ok := s.trees().Cached(repo); {
	case !on:
		return false, "", aboutCodeOffText
	case !ok:
		return true, "", aboutCodeNoTree
	default:
		if text = aboutCodeText(tree.Files, s.briefFindings(repo)); text == "" {
			return true, "", aboutCodeNothing
		}
	}
	return true, text, ""
}

// addAgain is "Add it again" for a rule that was removed while its panel was
// open: a new rule with the title and text that were typed, for the
// roles that were ticked, at the list as it is now.
func addAgain(repo, version string, f agentRulesForm) []*uiAction {
	var fields []uiField
	for n := range f.was {
		title, text := f.title[n], f.text[n]
		if text == "" {
			continue
		}
		fields = []uiField{{Name: "action", Value: agentRulesAdd}, {Name: "v", Value: version},
			{Name: knowledge.WordsField, Value: text}, {Name: addTitleField, Value: title}, {Name: knowledge.CheckField, Value: "no"}}
		for _, role := range f.roles[n] {
			fields = append(fields, uiField{Name: knowledge.RoleField, Value: role})
		}
		break
	}
	if len(fields) == 0 {
		return nil
	}
	return []*uiAction{{Label: "Add it again", Post: repoPath(repo) + "/rules/agent-rules", Target: "#panel", Fields: fields}}
}

// addTitleField is the title typed for a rule that is added again.
const addTitleField = "add_title"
