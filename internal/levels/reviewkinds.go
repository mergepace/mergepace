package levels

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Kinds is "Kinds of work" (docs/design/kinds/README.md, "What a kind is"
// and "Data"; docs/design/kinds/builders.md, "Data"): one list at every
// level that adds up, as the rules for agents do. A repository gets every
// level's kinds, server first (reviewkinds.Add): a lower level can add a
// kind or make one stricter, never take one away. The locks are open and
// locked, as for rules for agents: kinds set below a locked level keep
// counting, and the lock only stops new ones (BelowLock). None is set by
// default, and an update sets none.
//
// A saved list that fails its checks counts as the strictest it can be
// read as (reviewkinds.Strictest): every kind kept and needed. A value of
// another type can't be read at all, and Resolve refuses it at every level
// (fewer kinds would be needed), so the settings read last stay in use.
const Kinds Setting = "kinds"

// kindsDefs are its settings, added to defs after the others.
var kindsDefs = []Def{
	{Setting: Kinds, Name: "Kinds of work", Today: "kinds in the server's .mergepace.yml, and Settings.Kinds",
		allowed: fmt.Sprintf("a list of at most %d kinds, each with a name, the files or labels that call it, what its reviewer looks for and its size, and what builders are told", reviewkinds.MaxKinds),
		zero:    []reviewkinds.Kind(nil),
		ok:      func(v any) bool { return reviewkinds.Usable(v.([]reviewkinds.Kind)) },
		fix:     func(v any) any { return reviewkinds.Strictest(v.([]reviewkinds.Kind)) },
		refuse:  true, sum: true, keepBelow: true,
		total: addKinds,
		named: func(name string, v any) error {
			if err := reviewkinds.ValidateList(v.([]reviewkinds.Kind)); err != nil {
				return fmt.Errorf("Kinds of work at %s can't be saved: %w", name, err)
			}
			return nil
		}},
}

// Kinds are the kinds in force for the repository: every level's, server
// first, those set below a locked level included, each once and as strict
// as any level makes it (reviewkinds.Add). Nil when no level sets any.
func (e Effective) Kinds() []reviewkinds.Kind {
	k, _ := e.Get(Kinds).Value.([]reviewkinds.Kind)
	return k
}

// addKinds is every level's kinds of ls, top first, added up.
func addKinds(ls []at) any {
	var lists [][]reviewkinds.Kind
	for _, a := range ls {
		if a.set {
			lists = append(lists, a.value.([]reviewkinds.Kind))
		}
	}
	return reviewkinds.Add(lists...)
}

// checkKindsChain refuses a chain whose kinds in force, every level's
// added up, are more than a repository may have.
func checkKindsChain(c Chain, server Level) error {
	var lists [][]reviewkinds.Kind
	last := Ref{Kind: Server}
	for _, l := range walk(c, &server) {
		if l == nil {
			continue
		}
		if e := l.Settings[Kinds]; e.IsSet() {
			if v, ok := e.Value.([]reviewkinds.Kind); ok {
				lists = append(lists, v)
				last = l.Ref
			}
		}
	}
	if n := len(reviewkinds.Add(lists...)); n > reviewkinds.MaxKinds {
		return fmt.Errorf("A repository can have at most %d kinds of work, the levels above included, and %s would give it %d. Remove some at %s.",
			reviewkinds.MaxKinds, where(last), n, where(last))
	}
	return nil
}

// kindsBelowLock decides a save of kinds below a level that locks them:
// keeping or removing the level's own is allowed, adding or changing one
// refused, as for rules for agents.
func kindsBelowLock(lockedBy string, was, now []reviewkinds.Kind) error {
	used := make([]bool, len(was))
	first := -1
	for i, k := range now {
		j := -1
		for x, w := range was {
			if !used[x] && reflect.DeepEqual(w, k) {
				j = x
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
	name := strings.TrimSpace(now[first].Name)
	for x, u := range used {
		if !u && strings.EqualFold(strings.TrimSpace(was[x].Name), name) {
			return fmt.Errorf("%s locked kinds of work: you can remove a kind here, not change it. %s was changed: put it back as it was, or remove it.", lockedBy, name)
		}
	}
	return fmt.Errorf("%s locked kinds of work: you can't add a kind here. Remove %s, or ask an admin of %s to unlock kinds of work.", lockedBy, name, lockedBy)
}

// kindsLines adds the lines of a change of the kinds in force: the
// "Looser:" lines (reviewkinds.Looser), and one line naming the kinds
// added or changed in other ways.
func kindsLines(c *change, d Def, b, a Resolved) {
	was, _ := b.Value.([]reviewkinds.Kind)
	now, _ := a.Value.([]reviewkinds.Kind)
	for _, l := range reviewkinds.Looser(was, now) {
		c.looserLine(l)
	}
	had := map[string]reviewkinds.Kind{}
	for _, k := range was {
		had[strings.ToLower(k.Name)] = k
	}
	var added, changed []string
	for _, k := range now {
		w, ok := had[strings.ToLower(k.Name)]
		switch {
		case !ok:
			added = append(added, k.Name)
		case !reflect.DeepEqual(w, k) && len(reviewkinds.Looser([]reviewkinds.Kind{w}, []reviewkinds.Kind{k})) == 0:
			changed = append(changed, k.Name)
		}
	}
	if len(added) > 0 {
		c.other = append(c.other, fmt.Sprintf("%s: added %s.", d.Name, strings.Join(added, ", ")))
	}
	if len(changed) > 0 {
		c.other = append(c.other, fmt.Sprintf("%s: changed %s.", d.Name, strings.Join(changed, ", ")))
	}
}
