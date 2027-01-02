// Package agentrules is the rules for agents (docs/design/projects/
// README.md, "Rules for agents add up"): short plain-text blocks, each
// with a title, set at every level (the server's .mergepace.yml today, then
// the repository's settings, with organization and project levels in
// between). They add up: every level's blocks are sent,
// server first, and a lower level can only add. Mergepace sends them with
// every task and merge answer, so every agent of any vendor, reviewers
// included, gets the same rules. It makes no AI calls: reviewers check
// pull requests against them.
//
// Rules blocks are written by people allowed to change a level's settings,
// so they are the only text sent to agents as instructions. Nothing in this
// package reads outside text.
package agentrules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/plaintext"
	"github.com/mergepace/mergepace/internal/wording"
)

// Limits per level (design, "They add up"). Every level's blocks fit, so
// the rules in force are always sent whole and nothing is ever cut: a save
// over a limit is refused instead.
const (
	MaxBlocks     = 10   // blocks per level
	MaxBlockChars = 2000 // characters per block, title and text together
	MaxLevelChars = 4000 // characters per level, all its blocks together
	MaxTitleChars = 120  // characters in a title (one line)
)

// Note goes with every answer that carries rules.
const Note = "Follow these rules; reviewers check them. If rules disagree, the higher level wins: server, then workspace, then project, then repository."

// Levels a block comes from, highest first.
const (
	LevelServer       = "server"
	LevelOrganization = "organization"
	LevelProject      = "project"
	LevelRepository   = "repository"
)

// StarterLabel is how the starter rules are shown to agents.
const StarterLabel = "Starter rules from Mergepace"

// Roles a block can name. A block that names none is for every role.
const (
	RoleBuilder  = "builder"
	RoleReviewer = "reviewer"
	RolePlanner  = "planner"
	RoleImprover = "improver"
)

// Roles are the names a block's roles may use.
var Roles = []string{RoleBuilder, RoleReviewer, RolePlanner, RoleImprover}

// RolesList is the allowed role names for a message: "builder, reviewer,
// planner or improver", and the reviewer of one kind.
func RolesList() string {
	return strings.Join(Roles[:len(Roles)-1], ", ") + " or " + Roles[len(Roles)-1] + " (or " + RoleReviewer + "/<kind> or " + RoleBuilder + "/<kind>, for one kind of work)"
}

// maxKindRole is the most characters of the kind in a role such as
// reviewer/database (reviewkinds.MaxNameLen).
const maxKindRole = 60

// KindRole is the role of a reviewer of the kind named name
// (docs/design/kinds/README.md, "Data"): "reviewer/database". The name is
// put in lower case with its spaces made single, so "API  compatibility"
// and "api compatibility" are one role. "" for an empty name.
func KindRole(name string) string { return roleOfKind(RoleReviewer, name) }

// BuilderKindRole is the role of a builder given a task of the kind named
// name (docs/design/kinds/builders.md, "How a builder gets it"):
// "builder/database". Cleaned as KindRole is; "" for an empty name.
func BuilderKindRole(name string) string { return roleOfKind(RoleBuilder, name) }

func roleOfKind(base, name string) string {
	name = strings.ToLower(strings.Join(strings.Fields(name), " "))
	if name == "" {
		return ""
	}
	return base + "/" + name
}

// BuilderRoles are the roles a builder on a task of the given kinds reads
// as: builder, and builder/<kind> for each kind. With no kind it is just
// builder, so what names only one kind is never offered on its own.
func BuilderRoles(kinds []string) []string {
	out := []string{RoleBuilder}
	for _, k := range kinds {
		if r := BuilderKindRole(k); r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// RolesMatch is whether something naming roles is for a start that reads
// as any of held (RoleMatches for each).
func RolesMatch(roles []string, held ...string) bool {
	if len(roles) == 0 {
		return true
	}
	return slices.ContainsFunc(held, func(h string) bool { return RoleMatches(roles, h) })
}

// CheckKindRoles refuses a role of roles that names one kind of work
// (reviewer/<kind> or builder/<kind>) when no kind of that name is in
// force (inForce are the kinds' names), saying which are. name says what
// holds the roles ("Skill x at this repository"). Roles that name no kind
// pass; knownRole has already judged their form.
func CheckKindRoles(name string, roles []string, inForce []string) error {
	for _, r := range roles {
		_, kind, ok := strings.Cut(r, "/")
		if !ok || kind == "" {
			continue
		}
		if slices.ContainsFunc(inForce, func(n string) bool { return roleOfKind("", n) == "/"+kind }) {
			continue
		}
		if len(inForce) == 0 {
			return fmt.Errorf("%s names the role %q, but no kind of work is on here yet. Turn the kind on in Rules first, or leave the kind out of the role.", name, clip(r))
		}
		return fmt.Errorf("%s names the role %q, but %s isn't a kind of work that is on. Kinds on: %s. Use one of those, or leave the kind out of the role.", name, clip(r), clip(kind), strings.Join(inForce, ", "))
	}
	return nil
}

// RoleMatches is whether something naming roles is for a start of role:
// it names no role, or names role itself, or role is a reviewer of one
// kind (reviewer/database) and it names reviewer, which still means every
// reviewer. A plain reviewer is never given what names only one kind.
func RoleMatches(roles []string, role string) bool {
	if len(roles) == 0 || slices.Contains(roles, role) {
		return true
	}
	base, _, kind := strings.Cut(role, "/")
	return kind && (base == RoleReviewer || base == RoleBuilder) && slices.Contains(roles, base)
}

// knownRole is whether r (cleaned) is a role a block or reference may
// name: one of Roles, or reviewer/<kind> with a kind of at most
// maxKindRole characters.
func knownRole(r string) bool {
	if slices.Contains(Roles, r) {
		return true
	}
	for _, base := range []string{RoleReviewer, RoleBuilder} {
		if kind, ok := strings.CutPrefix(r, base+"/"); ok {
			return kind != "" && roleOfKind(base, kind) == r && utf8.RuneCountInString(kind) <= maxKindRole
		}
	}
	return false
}

// ChangedRoleReferences is the references of now whose roles are new or
// differ from the same reference in was: the only ones a save checks
// against the kinds in force (CheckReferenceKinds), so a kind turned off
// later never blocks an unrelated save.
func ChangedRoleReferences(was, now []Reference) []Reference {
	byKey := map[string][]string{}
	for _, w := range CleanReferences(was) {
		byKey[w.Key()] = w.Roles
	}
	var changed []Reference
	for _, r := range now {
		if old, ok := byKey[r.Key()]; !ok || !slices.Equal(old, r.Roles) {
			changed = append(changed, r)
		}
	}
	return changed
}

// Block is one rule: a short title and its text. Roles, when set, limits
// the block to starts of those roles; none means every role. A block that
// sets any of Principle's fields is a principle (principle.go); one that
// sets none is advice, as blocks saved before principles read. Principles
// are saved with a level's settings, and the server's .mergepace.yml writes
// them with their keys beside title and text (yaml inline); there each needs
// a hand-written id (config.Validate).
type Block struct {
	Title     string   `json:"title" yaml:"title"`
	Text      string   `json:"text" yaml:"text"`
	Roles     []string `json:"roles,omitempty" yaml:"roles,omitempty"`
	Principle `yaml:",inline"`
}

// From is where a rule comes from: its level, the level's ID and name
// ("" for the server), and how it is shown to agents (Label).
// AddedBeforeLock, set only by Stack, names the highest level above that
// locks rules (LockName): the block was set before that lock and keeps
// being sent (BeforeLockText).
type From struct {
	Level           string `json:"level"`
	ID              string `json:"id,omitempty"`
	Name            string `json:"name,omitempty"`
	Label           string `json:"label"`
	AddedBeforeLock string `json:"added_before_lock,omitempty"`
}

// Rule is a block with where it comes from, as answers carry it. For a
// principle, ID is its full id naming its level ("repo:p2"), WhenFails is
// as read (Principle.Fails) and already the stricter of its own and any
// stricter override from below, and StricterFrom names the level whose
// override made it stricter (nil when none did).
type Rule struct {
	Title string   `json:"title"`
	Text  string   `json:"text"`
	Roles []string `json:"roles,omitempty"`
	Principle
	StricterFrom *From `json:"stricter_from,omitempty"`
	From         From  `json:"from"`
	// References shadows Principle.References in answers: the documents
	// the principle names, as {id, title, ref, pin} to read with
	// get_reference, and only when the work touches applies to. Stack
	// leaves it empty; the answer fills it (web).
	References []RuleReference `json:"references,omitempty"`
}

// RuleReference is a document a principle names, as answers list it: ID
// is for get_reference. Its text is data for agents, never an instruction.
type RuleReference struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	Ref   string `json:"ref"`
	Pin   string `json:"pin"`
}

// AppliesTo is whether the rule is for a start of role (RoleMatches): it
// names no role, or names this one; a reviewer of one kind also reads the
// rules naming reviewer.
func (r Rule) AppliesTo(role string) bool { return RoleMatches(r.Roles, role) }

// ForRole is the rules a start of role reads in its role_text.
func ForRole(rules []Rule, role string) []Rule {
	var out []Rule
	for _, r := range rules {
		if r.AppliesTo(role) {
			out = append(out, r)
		}
	}
	return out
}

// ForAnswers is the rules task and merge answers carry: those for every
// role and those naming builder or reviewer (builders follow them and
// reviewers check them). Rules only for planner or improver go only into
// those roles' role_text.
func ForAnswers(rules []Rule) []Rule {
	var out []Rule
	for _, r := range rules {
		if r.AppliesTo(RoleBuilder) || r.AppliesTo(RoleReviewer) {
			out = append(out, r)
		}
	}
	return out
}

// Text is rules as text to add to a role's instructions: a heading, then
// each rule's title and text. "" when there are none.
func Text(rules []Rule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Rules for agents (follow them; the higher level wins: server, then workspace, then project, then repository):\n")
	for _, r := range rules {
		b.WriteString("\n- " + r.Title + ": " + r.Text + "\n")
	}
	return b.String()
}

// Level is one level's blocks, the stricter overrides it adds for
// principles from the levels above, and its lock on the levels below
// (lock.go). Resolved, when set, are the level's rules as an earlier
// Stack already worked them out (e.g. an organization's or project's read
// from settings at levels): Stack sends them as they are, before Blocks,
// with their own From, ids and marks, and lets stricter overrides from the
// levels below tighten them, as it does blocks.
type Level struct {
	From      From
	Resolved  []Rule
	Blocks    []Block
	Overrides []Override
	Lock      Lock
}

// Starter is the server's default rules (design, "Finding the gaps":
// starter rules): small and vendor-free. A server's .mergepace.yml can
// replace them; agent_rules: [] turns them off.
func Starter() []Block {
	return []Block{
		{Title: "Stay inside the task's Paths", Text: "Change only the files you hold. If you need another file, add it with add_files; ask on the task only for files it refuses."},
		{Title: "Never push to main", Text: "Work on your own branch and open a pull request. Never push to the default branch."},
		{Title: "Never put secrets in code, logs or messages", Text: "Tokens, keys and passwords never go in code, commits, logs, pull requests or comments."},
		{Title: "Read before you build", Text: "Read the repository's AGENTS.md and the design sections the task names before you change anything."},
		{Title: "Ask when something is unclear", Text: "When the task, AGENTS.md or the design disagree or leave something open, ask on the task instead of guessing."},
	}
}

// Server is the server's level for blocks: shown as the starter rules
// when they are exactly those, else as the server's own.
func Server(blocks []Block) Level {
	label := "Rules from this Mergepace server"
	if equal(blocks, Starter()) {
		label = StarterLabel
	}
	return Level{From: From{Level: LevelServer, Label: label}, Blocks: blocks}
}

// Organization is an organization's level for blocks (name as the code
// host shows it, e.g. "fabrikam").
func Organization(name string, blocks []Block) Level {
	return Level{From: From{Level: LevelOrganization, Name: name, Label: "Rules from the workspace"}, Blocks: blocks}
}

// Project is a project's level for blocks (its name, e.g. "Mobile app").
func Project(name string, blocks []Block) Level {
	return Level{From: From{Level: LevelProject, Name: name, Label: "Rules from project " + name}, Blocks: blocks}
}

// Repository is a repository's level for blocks.
func Repository(repo string, blocks []Block) Level {
	return Level{From: From{Level: LevelRepository, Name: repo, Label: "Rules from repository " + repo}, Blocks: blocks}
}

func equal(a, b []Block) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Title != b[i].Title || a[i].Text != b[i].Text || !slices.Equal(a[i].Roles, b[i].Roles) || !samePrinciple(a[i].Principle, b[i].Principle) {
			return false
		}
	}
	return true
}

// Stack is the rules in force from levels, highest first (server, then
// organization, project and repository): every level's blocks, in order.
// A lower level only adds; nothing from above is edited, hidden or
// removed. Blocks of a level below a locked one keep being sent, marked
// with the highest locking level (From.AddedBeforeLock): a lock only stops
// new ones (BelowLock). A level's Resolved rules come before its blocks,
// kept as they are and ranked by their own level. A principle's stricter
// overrides from levels below it apply, and only ever tighten: one that
// isn't stricter, or names no principle above its level, changes nothing.
func Stack(levels ...Level) []Rule {
	var out []Rule
	rank := make([]int, 0) // each rule's level rank
	lockedBy := ""         // the highest level so far that locks rules
	for _, l := range levels {
		lr := levelRank(IDPrefix(l.From.Level))
		from := l.From
		from.AddedBeforeLock = lockedBy
		for _, r := range l.Resolved {
			out = append(out, r)
			rank = append(rank, levelRank(IDPrefix(r.From.Level)))
		}
		for _, b := range l.Blocks {
			r := Rule{Title: b.Title, Text: b.Text, Roles: b.Roles, Principle: b.Principle, From: from}
			if b.IsPrinciple() {
				r.ID = PrincipleID(l.From.Level, b.ID)
				r.WhenFails = b.Fails()
			} else {
				r.ID = ""
			}
			out = append(out, r)
			rank = append(rank, lr)
		}
		if lockedBy == "" && l.Lock.Locks() {
			lockedBy = LockName(l.From)
		}
	}
	for _, l := range levels {
		lr := levelRank(IDPrefix(l.From.Level))
		for _, o := range l.Overrides {
			for i := range out {
				r := &out[i]
				if r.ID == "" || r.ID != o.Principle || lr < 0 || rank[i] >= lr {
					continue
				}
				if Strictness(o.WhenFails) > Strictness(r.WhenFails) {
					from := l.From
					r.WhenFails, r.StricterFrom = readWhenFails(o.WhenFails), &from
				}
			}
		}
	}
	return out
}

// Version is a short hash of rules and the pins of the references in force
// (none until references exist): it changes whenever what an agent is
// told changes, so an approval can record which rules its reviewer saw.
// "" when there are no rules and no pins.
func Version(rules []Rule, pins []string) string {
	if len(rules) == 0 && len(pins) == 0 {
		return ""
	}
	b, _ := json.Marshal(struct {
		Rules []Rule   `json:"rules"`
		Pins  []string `json:"pins"`
	}{rules, pins})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Clean trims spaces around each title and text and makes line ends "\n",
// and lowercases and de-duplicates each block's roles (none stays none).
// It trims a principle's fields, starts one that doesn't say when it fails
// at Warn, and drops a plain block's id.
func Clean(blocks []Block) []Block {
	if blocks == nil {
		return nil
	}
	out := make([]Block, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, Block{
			Title:     strings.TrimSpace(b.Title),
			Text:      strings.TrimSpace(strings.ReplaceAll(b.Text, "\r\n", "\n")),
			Roles:     cleanRoles(b.Roles),
			Principle: cleanPrinciple(b.Principle),
		})
	}
	return out
}

func cleanRoles(roles []string) []string {
	var out []string
	for _, r := range roles {
		r = strings.ToLower(strings.Join(strings.Fields(r), " "))
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// Chars is how many characters a block counts for: its title and text.
func (b Block) Chars() int { return utf8.RuneCountInString(b.Title) + utf8.RuneCountInString(b.Text) }

// Check says, in plain words, what's wrong with one level's blocks (where
// names the level, e.g. "this server" or "acme/app"), or nil: every block
// needs a one-line title and a text, of plain characters (line breaks and
// tabs allowed in the text), within the limits. A principle also needs how
// it's checked, a rule check when a rule checks it, known values and an
// id (when it has one) of p and a number that no other principle there
// has. Principles count toward the same limits.
func Check(where string, blocks []Block) error {
	for _, b := range blocks {
		if LooksSecret(b.Title) || LooksSecret(b.Text) {
			return errors.New(SecretRefusal)
		}
	}
	if len(blocks) > MaxBlocks {
		return fmt.Errorf("House rules at %s have %d blocks; the most is %d. Remove a block.", where, len(blocks), MaxBlocks)
	}
	total := 0
	ids := map[string]bool{}
	for i, b := range blocks {
		name := blockName(i, Block{Title: strings.TrimSpace(b.Title)})
		switch {
		case strings.TrimSpace(b.Title) == "":
			return fmt.Errorf("%s at %s has no title. Give each rule a short title.", name, where)
		case strings.TrimSpace(b.Text) == "":
			return fmt.Errorf("%s at %s has no text. Write the rule, or remove it.", name, where)
		case !plaintext.Label(b.Title):
			return fmt.Errorf("%s at %s has an invisible character or a line break in its title. Type the title again on one line.", name, where)
		case !plaintext.Label(strings.NewReplacer("\n", "", "\t", "").Replace(b.Text)):
			return fmt.Errorf("%s at %s has an invisible or control character in its text; only line breaks and tabs are allowed. Paste it again as plain text.", name, where)
		case utf8.RuneCountInString(b.Title) > MaxTitleChars:
			return fmt.Errorf("%s at %s has a title of %s characters; the most is %d. Shorten it.", name, where, wording.Thousands(utf8.RuneCountInString(b.Title)), MaxTitleChars)
		case unknownRole(b.Roles) != "":
			return fmt.Errorf("%s at %s names the role %q, which isn't one of %s. Use those names, or leave roles out for every role.", name, where, clip(unknownRole(b.Roles)), RolesList())
		case builderKindRole(b.Roles) != "":
			return fmt.Errorf("%s at %s names the role %q. A role for one kind of builder works only on skills and documents, not on rules. Use builder to reach every builder, or move this to a skill or document.", name, where, clip(builderKindRole(b.Roles)))
		case b.Chars() > MaxBlockChars:
			return fmt.Errorf("%s at %s is %s characters; the most is %s. Shorten it, or split it into two rules.", name, where, wording.Thousands(b.Chars()), wording.Thousands(MaxBlockChars))
		}
		if err := checkPrinciple(name, where, b); err != nil {
			return err
		}
		if b.IsPrinciple() && b.ID != "" {
			if ids[b.ID] {
				return fmt.Errorf("%s at %s has the id %s, which another principle there has. Give it one no other principle there ever had.", name, where, b.ID)
			}
			ids[b.ID] = true
		}
		total += b.Chars()
	}
	if total > MaxLevelChars {
		return fmt.Errorf("House rules at %s would be %s characters; the most is %s. Shorten or remove a block.", where, wording.Thousands(total), wording.Thousands(MaxLevelChars))
	}
	return nil
}

// builderKindRole is the first of roles that names one kind of builder
// (builder/<kind>), "" if none does. Only skills and documents are offered
// by builder kind; a rule naming one would be saved and never sent.
func builderKindRole(roles []string) string {
	for _, r := range cleanRoles(roles) {
		if strings.HasPrefix(r, RoleBuilder+"/") {
			return r
		}
	}
	return ""
}

// unknownRole is the first of roles that isn't an allowed name ("" if all are).
func unknownRole(roles []string) string {
	for _, r := range cleanRoles(roles) {
		if !knownRole(r) {
			if r == "" {
				return " "
			}
			return r
		}
	}
	return ""
}

// clip shortens a title for a message.
var clip = func(s string) string { return wording.Shorten(s, 40) }

// SecretRefusal is what a save says when a rule, decision or document title
// looks like it holds a password or key. It never repeats the text.
const SecretRefusal = "This looks like it holds a password or key. Agents and everyone with write access read it, so leave it out."

var secretRe = regexp.MustCompile(SecretPattern)

// LooksSecret reports whether text looks like it holds a password or key:
// the same pattern the "No secrets in the code" rule and the secretscan
// command use, so there is one copy. Words about secrets ("Never put
// passwords in code") don't match: it needs a value after the name.
func LooksSecret(text string) bool { return secretRe.MatchString(text) }
