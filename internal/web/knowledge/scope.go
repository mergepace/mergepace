package knowledge

import (
	"net/url"
	"slices"
	"strconv"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// "Who gets it?" (docs/design/knowledge/README.md, "Who gets it?"): asked
// in every add panel of a repository's Knowledge page that is in a
// workspace, with this repository picked first. Only what the person may
// change is offered; otherwise one line says who can. The choice for
// everyone says how many repositories it reaches, and how many of them are
// public, from what Mergepace saved: no read of the code host.

// ScopeField is the add panels' field that says who gets it.
const (
	ScopeField = "who"
	// ScopeHere is only this repository, ScopeAll everyone in the workspace.
	ScopeHere = "here"
	ScopeAll  = "everyone"
)

// The kinds of things a panel adds, for what the choice for everyone says.
const (
	ScopeRule     = "rule"
	ScopeDoc      = "doc"
	ScopeDecision = "decision"
)

// Scope is what an add panel knows to ask "Who gets it?".
type Scope struct {
	// Repo is the repository the page is of; Workspace the name of the
	// workspace it is in, "" when it is in none (nothing is asked then).
	Repo, Workspace string
	// All: the person may change what everyone in the workspace gets.
	// Who says who can, when they may not ("the admins of acme").
	All bool
	Who string
	// Reach is how many repositories of the workspace Mergepace keeps, and
	// Public how many of them aren't known to be private (one not known
	// counts as public: fail closed). Reach 0: not known, so not said.
	Reach, Public int
}

// Asks reports whether the panel asks "Who gets it?" at all: only in a
// workspace, and only when it has more than this repository (a workspace of
// one shows only the repository's).
func (s Scope) Asks() bool { return s.Workspace != "" && s.Reach != 1 }

// Group is the question, with now picked (this repository, unless now is
// ScopeAll and the person may give it to everyone). ok is false when there
// is nothing to pick from: the panel shows Only instead.
func (s Scope) Group(kind, now string) (g ui.Choices, ok bool) {
	if !s.Asks() || !s.All {
		return ui.Choices{}, false
	}
	all := now == ScopeAll
	return ui.Choices{Name: ScopeField, Label: "Who gets it?", Items: []ui.Choice{
		{Value: ScopeHere, Title: "Only " + s.Repo, On: !all},
		{Value: ScopeAll, Title: "Everyone in " + s.Workspace, Line: s.Reaches(kind), On: all}}}, true
}

// Only is the one line a panel shows when the person may give it only to
// this repository: who can give it to everyone. "" when nothing is asked.
func (s Scope) Only() string {
	if !s.Asks() || s.All {
		return ""
	}
	who := s.Who
	if who == "" {
		who = "the admins of " + s.Workspace
	}
	return "Only " + s.Repo + " gets it. To give it to everyone in " + s.Workspace + ", ask " + who + "."
}

// Reaches says how many repositories something for everyone reaches, and
// what the public ones among them don't get: a private file never goes to
// a public repository, and there only people with write access get the
// workspace's rules and decisions.
func (s Scope) Reaches(kind string) string {
	if s.Reach <= 0 {
		return "Every repository in " + s.Workspace + "."
	}
	out := wording.Count(s.Reach, "repository", "repositories") + "."
	if s.Public <= 0 {
		return out
	}
	pub := strconv.Itoa(s.Public) + " public"
	if s.Public == s.Reach {
		pub = "They are public"
		if s.Reach == 1 {
			pub = "It is public"
		}
	}
	switch kind {
	case ScopeDoc:
		if s.Public == s.Reach {
			return out + " " + pub + ", so they don't get a file of a private repository, or a page of a connected app."
		}
		return out + " The " + pub + " ones don't get a file of a private repository, or a page of a connected app."
	default:
		if s.Public == s.Reach {
			return out + " " + pub + ", so only people and agents with write access get it."
		}
		return out + " On the " + pub + " ones, only people and agents with write access get it."
	}
}

// ForAll reads the answer a form sent: all is true for everyone in the
// workspace. An answer that isn't one of the two, or everyone where the
// person may not give it (s.All false), is refused (ok false): nothing is
// saved for the wrong place. No answer is this repository.
func (s Scope) ForAll(form url.Values) (all, ok bool) {
	switch form.Get(ScopeField) {
	case "", ScopeHere:
		return false, true
	case ScopeAll:
		return true, s.Asks() && s.All
	}
	return false, false
}

// Ask adds the question to p, with what p.Save sends: the group when there
// is a choice, else the line that says who can. kind is ScopeRule,
// ScopeDoc or ScopeDecision; now what the form sent ("" at first).
func (s Scope) Ask(p *ui.Panel, kind, now string) {
	if g, ok := s.Group(kind, now); ok {
		p.Groups = append(p.Groups, g)
		return
	}
	if line := s.Only(); line != "" {
		costs(p, line)
	}
}

// Move is the press that gives one of the repository's own to everyone in
// the workspace, at post with fields, or nil when the person may not.
func (s Scope) Move(title, post string, fields ...ui.Field) *ui.Action {
	if !s.Asks() || !s.All {
		return nil
	}
	return &ui.Action{Label: "Give it to everyone in " + s.Workspace, Aria: "Give " + title + " to everyone in " + s.Workspace,
		Post: post, Target: "#panel", Fields: fields}
}

// MoveFields are the fields of a move (MovePath): what it is (kind, key)
// and the fingerprint of the repository's own lists and the version of
// the workspace's list it was read at, so a move of something that changed
// since is refused. back undoes a move.
const (
	MoveKind  = "kind"
	MoveKey   = "key"
	MovePrint = "fp"
	MoveLevel = "lv"
	MoveBack  = "back"
	// MovePath is where a move posts, under the repository's address.
	MovePath = "/knowledge/move"
)

// MoveFields are the fields of the move of kind (ScopeRule or ScopeDoc)
// with key, read at fingerprint fp and the workspace's version lv.
func MoveFields(kind, key, fp, lv string) []ui.Field {
	return hidden(MoveKind, kind, MoveKey, key, MovePrint, fp, MoveLevel, lv)
}

// ScopedPick is the picker with "Who gets it?" for what is ticked: Who is
// the question, or Only the line that says who can give it to everyone.
type ScopedPick struct {
	Pick
	Who  *ui.Choices
	Only string
}

// AskPick is v with the question, as Ask puts it in a panel; now is what
// the form sent.
func (s Scope) AskPick(v Pick, now string) ScopedPick {
	out := ScopedPick{Pick: v}
	if g, ok := s.Group(ScopeDoc, now); ok {
		out.Who = &g
		return out
	}
	out.Only = s.Only()
	return out
}

// Lists are the repository's own rules and documents (Here) and the
// workspace's own (All), as a move reads and writes them.
type Lists struct {
	HereRules, AllRules []agentrules.Block
	HereRefs, AllRefs   []agentrules.Reference
}

// Moved is one move worked out: the lists after it and what moved.
type Moved struct {
	Lists
	Kind  string
	Block agentrules.Block
	Ref   agentrules.Reference
}

// Same says when two rules, or two documents, are the same one, so the
// side a move goes to never gets a second copy.
type Same struct {
	Rule func(a, b agentrules.Block) bool
	Ref  func(a, b agentrules.Reference) bool
}

// PlanMove moves what is of kind (ScopeRule, a told rule, or ScopeDoc)
// with key (its Print) from the repository's own to the workspace's own,
// or the other way when back. A rule moved up keeps no check, as the
// workspace's rules are told; a document moved up has no person who added
// it (the workspace's admins did), one moved back is added by addedBy. ok
// is false when it isn't there any more.
func PlanMove(l Lists, kind, key string, back bool, addedBy string, same Same) (m Moved, ok bool) {
	m = Moved{Lists: Lists{HereRules: slices.Clone(l.HereRules), AllRules: slices.Clone(l.AllRules),
		HereRefs: slices.Clone(l.HereRefs), AllRefs: slices.Clone(l.AllRefs)}, Kind: kind}
	switch kind {
	case ScopeRule:
		from, to := &m.HereRules, &m.AllRules
		if back {
			from, to = to, from
		}
		i := slices.IndexFunc(*from, func(b agentrules.Block) bool { return !b.IsPrinciple() && Print(b) == key })
		if i < 0 {
			return Moved{}, false
		}
		m.Block = (*from)[i]
		*from = slices.Delete(*from, i, i+1)
		if !slices.ContainsFunc(*to, func(b agentrules.Block) bool { return same.Rule(b, m.Block) }) {
			b := m.Block
			b.Principle = agentrules.Principle{}
			*to = append(*to, b)
		}
	case ScopeDoc:
		from, to := &m.HereRefs, &m.AllRefs
		if back {
			from, to = to, from
		}
		i := slices.IndexFunc(*from, func(x agentrules.Reference) bool { return Print(x.Key()) == key })
		if i < 0 {
			return Moved{}, false
		}
		m.Ref = (*from)[i]
		*from = slices.Delete(*from, i, i+1)
		if !slices.ContainsFunc(*to, func(x agentrules.Reference) bool { return same.Ref(x, m.Ref) }) {
			x := m.Ref
			x.AddedBy = ""
			if back {
				x.AddedBy = addedBy
			}
			*to = append(*to, x)
		}
	default:
		return Moved{}, false
	}
	return m, true
}

// Key is the key of what moved, as it is saved after the move: what its
// Undo sends.
func (m Moved) Key() string {
	if m.Kind == ScopeDoc {
		return Print(m.Ref.Key())
	}
	return Print(m.Block)
}

// Noun names what moved in sentences: the rule “Small PRs”.
func (m Moved) Noun() string {
	switch {
	case m.Kind != ScopeDoc:
		return "the rule “" + m.Block.Title + "”"
	case m.Ref.IsSkill():
		return "the skill “" + m.Ref.Title + "”"
	}
	return "the document “" + m.Ref.Title + "”"
}
