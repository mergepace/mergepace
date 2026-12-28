package levels

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// The rules for agents and their references as level settings
// (docs/design/projects/README.md, "Rules for agents add up"; build step
// 15). They add up, like the usage budgets, with these differences:
//   - the locks are open (the default) and locked: there is no "only
//     stricter", as a lower level can only ever add;
//   - blocks and references set below a locked level keep being sent: they
//     are in Resolved.Kept and also in the value in force, because a lock
//     only stops new ones (BelowLock decides a save there);
//   - a value that can't be used is refused at every level, below a lock
//     too: dropping it would send fewer rules (fail closed).
//
// Each level's limits are agentrules.Check's and agentrules.CheckReferences',
// with their words (Level.Validate).
const (
	AgentRules Setting = "agent_rules"
	References Setting = "references"
)

// LevelReference is one reference in force for a repository and the level
// that lists it.
type LevelReference struct {
	Level     Ref                  `json:"level"`
	Reference agentrules.Reference `json:"reference"`
}

// rulesDefs are the rules for agents settings, added to defs after the
// usage ones.
var rulesDefs = []Def{
	sumDef(Def{Setting: AgentRules, Name: "House rules", Today: "Settings.AgentRules, and agent_rules in the server's .mergepace.yml",
		allowed: "a list of rules, each with a title and a text", zero: []agentrules.Block(nil), total: stackRules}, agentrules.Check),
	sumDef(Def{Setting: References, Name: "Documents and skills", Today: "Settings.AgentReferences, and references in the server's .mergepace.yml",
		allowed: "a list of references, each with where the document is, its address and a title", zero: []agentrules.Reference(nil), total: sumReferences}, agentrules.CheckReferences),
}

// sumDef is d for a list that adds up over the levels, each checked by check.
func sumDef[T any](d Def, check func(name string, v []T) error) Def {
	d.refuse, d.sum, d.keepBelow = true, true, true
	d.named = func(name string, v any) error { return check(name, v.([]T)) }
	return d
}

// Rules are the rules for agents in force for the repository: every level's
// blocks, server first (agentrules.Stack), those set below a locked level
// included and marked (From.AddedBeforeLock). Nil when no level sets any.
func (e Effective) Rules() []agentrules.Rule {
	r, _ := e.Get(AgentRules).Value.([]agentrules.Rule)
	return r
}

// References are the references in force for the repository: every
// level's, server first, those listed below a locked level included.
func (e Effective) References() []LevelReference {
	r, _ := e.Get(References).Value.([]LevelReference)
	return r
}

// MustRead is the must-read references in force for the repository
// (docs/design/mustread/README.md, "Decided": any level can mark one, a
// lower level can add, never remove or unmark): of every level's
// references, server first, the ones a level marks, each document or
// skill once, as the highest level that marks it lists it. A lower level
// listing the same one unmarked never takes the mark off.
func (e Effective) MustRead() []LevelReference {
	return mustReadOf(e.References())
}

// mustReadOf is MustRead over refs, listed top first.
func mustReadOf(refs []LevelReference) []LevelReference {
	var out []LevelReference
	seen := map[string]bool{}
	for _, lr := range refs {
		r := agentrules.CleanReferences([]agentrules.Reference{lr.Reference})[0]
		if !r.MustRead || seen[r.Key()] {
			continue
		}
		seen[r.Key()] = true
		out = append(out, LevelReference{Level: lr.Level, Reference: r})
	}
	return out
}

// mustReadLooser is the "Looser:" lines of the must-read references in
// force going from was to now (both top first, as Effective.References
// lists them): one no level marks any more, or one marked for fewer roles
// or files (agentrules.ReferencesLooser), named with the level that marked
// it.
func mustReadLooser(was, now []LevelReference) []string {
	in := map[string]agentrules.Reference{}
	for _, n := range mustReadOf(now) {
		in[n.Reference.Key()] = n.Reference
	}
	// One still listed but marked nowhere is unmarked, not removed.
	for _, n := range now {
		r := agentrules.CleanReferences([]agentrules.Reference{n.Reference})[0]
		if _, ok := in[r.Key()]; !ok {
			in[r.Key()] = r
		}
	}
	var out []string
	for _, w := range mustReadOf(was) {
		var after []agentrules.Reference
		if n, ok := in[w.Reference.Key()]; ok {
			after = []agentrules.Reference{n}
		}
		out = append(out, agentrules.ReferencesLooser(levelName(w.Level), []agentrules.Reference{w.Reference}, after)...)
	}
	return out
}

// rulesFrom is where a level's rules come from, as agentrules shows it.
func rulesFrom(r Ref, blocks []agentrules.Block) agentrules.Level {
	var l agentrules.Level
	switch r.Kind {
	case Server:
		l = agentrules.Server(blocks)
	case Org:
		l = agentrules.Organization(r.Name, blocks)
	case Group:
		l = agentrules.Project(r.Name, blocks)
	default:
		l = agentrules.Repository(r.Name, blocks)
	}
	l.From.ID = r.ID
	return l
}

// stackRules is every block of ls, top first, with each level's lock, so
// blocks below a locked level are marked (agentrules.Stack). A level that
// sets no blocks still counts for its lock.
func stackRules(ls []at) any {
	stack := make([]agentrules.Level, 0, len(ls))
	for _, a := range ls {
		var blocks []agentrules.Block
		if a.set {
			blocks = a.value.([]agentrules.Block)
		}
		l := rulesFrom(a.ref, blocks)
		if a.lock == Locked {
			l.Lock = agentrules.Locked
		}
		stack = append(stack, l)
	}
	return agentrules.Stack(stack...)
}

// sumReferences is every reference of ls, top first, each with its level.
func sumReferences(ls []at) any {
	var out []LevelReference
	for _, a := range ls {
		if !a.set {
			continue
		}
		for _, r := range a.value.([]agentrules.Reference) {
			out = append(out, LevelReference{Level: a.ref, Reference: r})
		}
	}
	return out
}

// checkPrincipleReferences refuses a principle of the level that names a
// reference the same level doesn't list (agentrules.CheckPrincipleReferences).
func checkPrincipleReferences(l Level) error {
	blocks, _ := l.Settings[AgentRules].Value.([]agentrules.Block)
	if !l.Settings[AgentRules].IsSet() || len(blocks) == 0 {
		return nil
	}
	refs, _ := l.Settings[References].Value.([]agentrules.Reference)
	return agentrules.CheckPrincipleReferences(levelName(l.Ref), blocks, refs)
}

// levelName names a level in the rules' messages: "fabrikam", "Mobile app",
// "fabrikam/app", or "this server".
func levelName(r Ref) string {
	if r.Kind == Server {
		return "this server"
	}
	if r.Name == "" {
		return where(r)
	}
	return r.Name
}

// lockName is how a level that locks rules is named in their messages
// (agentrules.LockName): its name, or "this Mergepace server".
func lockName(r Ref) string {
	if r.Kind == Server {
		return agentrules.LockName(agentrules.From{})
	}
	return agentrules.LockName(agentrules.From{Name: levelName(r)})
}

// BelowLock decides a save of rules for agents or references at level at:
// was is the level's value as saved (nil when none), now the value to
// save. When a level above at (in chain and server) locks the setting,
// removing blocks or references is allowed and so is keeping them; adding
// or changing one is refused with the design's words
// (agentrules.BelowLock). With no lock above it is nil: Level.Validate
// checks the limits. A lock Mergepace doesn't know counts as locked, and a
// value of the wrong type is refused (fail closed). It is only for these
// settings and kinds of work: any other is refused, as their locks stop every change
// (Resolved.LockedBy).
func BelowLock(chain Chain, server Level, at Ref, s Setting, was, now any) error {
	d, ok := Lookup(s)
	if !ok || !d.keepBelow {
		return fmt.Errorf("%s isn't a setting that adds up: its lock stops every change below it.", s)
	}
	var by *Ref
	for _, l := range above(walk(chain, &server), at.Kind) {
		if l == nil {
			continue
		}
		if k := l.Settings[s].Lock; k != "" && k != Open {
			ref := l.Ref
			by = &ref
			break
		}
	}
	if by == nil {
		return nil
	}
	name := lockName(*by)
	if (was != nil && reflect.TypeOf(was) != d.Type()) || (now != nil && reflect.TypeOf(now) != d.Type()) {
		return fmt.Errorf("%s locked %s, and the %s to save can't be read. Set them again.", name, strings.ToLower(d.Name), strings.ToLower(d.Name))
	}
	switch s {
	case Kinds:
		w, _ := was.([]reviewkinds.Kind)
		n, _ := now.([]reviewkinds.Kind)
		return kindsBelowLock(name, w, n)
	case AgentRules:
		w, _ := was.([]agentrules.Block)
		n, _ := now.([]agentrules.Block)
		return agentrules.BelowLock(name, agentrules.Clean(w), agentrules.Clean(n))
	default:
		w, _ := was.([]agentrules.Reference)
		n, _ := now.([]agentrules.Reference)
		return referencesBelowLock(name, agentrules.CleanReferences(w), agentrules.CleanReferences(n))
	}
}

// referencesBelowLock is agentrules.BelowLock for references: keeping or
// removing them is allowed, adding or changing one refused, its must-read
// mark, version and files included. Who added one (AddedBy, set by
// Mergepace) isn't what it says, so it isn't compared.
func referencesBelowLock(lockedBy string, was, now []agentrules.Reference) error {
	used := make([]bool, len(was))
	first := -1
	for i, r := range now {
		j := -1
		for k, w := range was {
			if !used[k] && w.Source == r.Source && w.Address == r.Address && w.Title == r.Title &&
				w.MustRead == r.MustRead && w.Version == r.Version && slices.Equal(w.Files, r.Files) {
				j = k
				break
			}
		}
		if j < 0 {
			if first < 0 {
				first = i
			}
			continue
		}
		used[j] = true
	}
	if first < 0 {
		return nil
	}
	name := fmt.Sprintf("Reference %d", first+1)
	if t := now[first].Title; t != "" {
		name = fmt.Sprintf("Reference %d (%q)", first+1, t)
	}
	for _, u := range used {
		if !u {
			return fmt.Errorf("%s locked references: you can remove this reference, not change it. %s was changed: put it back as it was, or remove it.", lockedBy, name)
		}
	}
	return fmt.Errorf("%s locked references: you can't add a reference here. Remove %s, or ask an admin of %s to unlock references.", lockedBy, name, lockedBy)
}
