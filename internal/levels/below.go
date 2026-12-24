package levels

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/wording"
)

// The lock's confirmation (docs/design/projects/README.md, "Locks" and
// "Values below a lock"; #216): when a level locks a setting, the values
// lower levels set themselves are kept but stop applying, and the
// confirmation lists them first ("Locking stops 2 lower levels from using
// their own value: project Mobile app (1 to 3), repository fabrikam/b (2 to
// 4)."). Unlocking lists them the same way, after the "Looser:" lines of
// those looser than the value that was locked, or "Nothing gets looser.".
// Pure: the values come in, the lines go out.

// LockChange is one lock change at one level, with the values below it.
type LockChange struct {
	Setting Setting
	// At is the level whose lock changes (an organization or a project).
	At Ref
	// Was and Now are its lock before and after.
	Was, Now Lock
	// Value is the value at At the lock holds: its own, or the one the lock
	// copies there. nil when none.
	Value any
	// Below are the lower levels' own values (Held.Unusable: one that can't
	// be read), and More how many more there are than listed.
	Below []Held
	More  int
}

// lockRank orders locks from the loosest: open, then "only stricter", then
// locked. A lock it doesn't know ranks as locked (fail closed).
func lockRank(l Lock) int {
	switch l {
	case "", Open:
		return 0
	case Stricter:
		return 1
	}
	return 2
}

// LockPreview is the confirmation of a lock change, in the design's words.
func LockPreview(c LockChange) Preview {
	d := mustDef(c.Setting)
	list := belowList(c)
	n := len(c.Below) + c.More
	var p Preview
	switch was, now := lockRank(c.Was), lockRank(c.Now); {
	case now == was:
		p.Lines = []string{"Nothing changes: the lock is already " + lockWords(c.Now) + "."}
	case now > was && now == 2 && d.keepBelow:
		// Rules for agents and references: a lock only stops new ones.
		p.Lines = []string{fmt.Sprintf("Lower levels can then only remove their own %s, not add any.", strings.ToLower(d.Name))}
		if n > 0 {
			p.Lines = append(p.Lines, fmt.Sprintf("%s their own, and they keep being sent: %s.", capital(setsOwn(n)), list))
		}
	case now > was && now == 2:
		if n == 0 {
			p.Lines = []string{"No lower level sets its own value, so locking stops none."}
		} else {
			p.Lines = []string{fmt.Sprintf("Locking stops %s from using their own value: %s.", wording.Count(n, "lower level", "lower levels"), list)}
			if n == 1 {
				p.Lines = []string{fmt.Sprintf("Locking stops 1 lower level from using its own value: %s.", list)}
			}
		}
	case now > was:
		// "Only stricter": lower values stay, the value here is a floor.
		p.Lines = []string{"Lower levels can then change " + noun(d.Setting) + " only to make it stricter (" + d.StricterWay + ")."}
		if n > 0 {
			p.Lines = append(p.Lines, fmt.Sprintf("%s their own value: %s. Where one is looser, %s's value decides.",
				capital(setsOwn(n)), list, levelWords(c.At)))
		}
	case d.keepBelow:
		// Unlocking rules for agents or references: what lower levels set
		// was sent all along, so nothing gets looser.
		p.Lines = []string{"Nothing gets looser.", fmt.Sprintf("Lower levels can then add %s again.", strings.ToLower(d.Name))}
	default:
		// Unlocking (or locked to "only stricter"): what was kept applies
		// again; "Looser:" first.
		for _, b := range c.Below {
			if line := keptLooser(d, c.Value, b); line != "" {
				p.Looser = true
				p.Lines = append(p.Lines, line)
			}
		}
		if c.More > 0 {
			// Values not listed can't be compared: they may be looser.
			p.Looser = true
			p.Lines = append(p.Lines, fmt.Sprintf("Looser: %s not listed here may be looser than the locked value.", wording.Count(c.More, "more lower level", "more lower levels")))
		}
		if !p.Looser {
			p.Lines = append(p.Lines, "Nothing gets looser.")
		}
		switch {
		case n == 0:
			p.Lines = append(p.Lines, "No lower level sets its own value, so unlocking changes nothing below.")
		case n == 1:
			p.Lines = append(p.Lines, fmt.Sprintf("Unlocking lets 1 lower level use its own value again: %s.", list))
		default:
			p.Lines = append(p.Lines, fmt.Sprintf("Unlocking lets %d lower levels use their own value again: %s.", n, list))
		}
	}
	return p
}

// setsOwn is "1 lower level sets" or "3 lower levels set".
func setsOwn(n int) string {
	if n == 1 {
		return "1 lower level sets"
	}
	return fmt.Sprintf("%d lower levels set", n)
}

// lockWords is a lock as the lock question's answers say it.
func lockWords(l Lock) string {
	switch lockRank(l) {
	case 0:
		return "open"
	case 1:
		return "only to make it stricter"
	}
	return "locked"
}

// belowList is "project Mobile app (1 to 3), repository fabrikam/b (2 to 4)",
// with ", and 3 more" when not all are listed.
func belowList(c LockChange) string {
	parts := make([]string, 0, len(c.Below)+1)
	for _, b := range c.Below {
		item := levelWords(b.Level)
		switch v := valueText(c.Setting, b.Value); {
		case b.Unusable:
			item += " (can't be read)"
		case v != "":
			item += " (" + v + ")"
		}
		parts = append(parts, item)
	}
	if c.More > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", c.More))
	}
	return strings.Join(parts, ", ")
}

// levelWords names a level in a list: "organization fabrikam", "project
// Mobile app", "repository fabrikam/app".
func levelWords(r Ref) string {
	switch r.Kind {
	case Org:
		return "organization " + r.Name
	case Project:
		return "project " + r.Name
	case Shared:
		return "shared budget " + r.Name
	case Repo:
		if r.Name == "" {
			return "a repository Mergepace knows only by its ID (" + r.ID + ")"
		}
		return "repository " + r.Name
	}
	return from(r)
}

// keptLooser is the "Looser:" line for a value kept below a lock that is
// looser than the locked value, or "" when it isn't. One that can't be
// read or used, or compared, counts as looser (fail closed).
func keptLooser(d Def, locked any, b Held) string {
	who := levelWords(b.Level) + "'s own value of " + noun(d.Setting)
	if b.Unusable || b.Value == nil {
		return "Looser: " + who + " can't be read, so it counts as looser than the locked value."
	}
	kept, ok := d.usable(b.Value)
	if !ok {
		return "Looser: " + who + " can't be used, so it counts as looser than the locked value."
	}
	if !looserThan(d, locked, kept) {
		return ""
	}
	k, l := valueText(d.Setting, b.Value), valueText(d.Setting, locked)
	if k != "" && l != "" {
		return fmt.Sprintf("Looser: %s applies again (%s); it is looser than the locked value (%s).", who, k, l)
	}
	return "Looser: " + who + " applies again; it is looser than the locked value."
}

// looserThan reports whether kept is looser than locked, in the setting's
// stricter direction; a setting without one is never looser. A locked
// value Mergepace can't use counts as the strictest, so any kept value is
// looser; a kept value it can't use counts as looser too (fail closed).
func looserThan(d Def, locked, kept any) bool {
	locked, ok := d.usable(locked)
	if !ok {
		return true
	}
	if kept, ok = d.usable(kept); !ok {
		return true
	}
	s := d.Setting
	if d.keepBelow {
		// Rules for agents and references add up: kept is looser when it
		// lacks any of locked's (an edited one counts as removed).
		return !hasAll(kept, locked)
	}
	if s == Merge {
		lp, lok := locked.(mergerule.Policy)
		kp, kok := kept.(mergerule.Policy)
		if !lok || !kok {
			return true
		}
		for _, ch := range mergerule.ChangesLines(lp, kp) {
			if ch.Kind == mergerule.ChangeLooser {
				return true
			}
		}
		// ChangesLines says nothing when the kept rules don't pass
		// Validate: those can't be shown safe.
		return kp.Validate() != nil
	}
	if s == UsageBudgets {
		return false // budgets add up across levels: one more only adds
	}
	if l, multi := usageLooser(s, locked, kept); multi {
		return l
	}
	if grew, isCap, readable := capGrowth(s, locked, kept); isCap {
		return !readable || len(grew) > 0 // a bigger number is looser
	}
	if lr, ok := rank(s, locked); ok {
		kr, _ := rank(s, kept)
		return kr < lr
	}
	if d.combine != nil {
		// The floor's combination changes the kept value only where it is
		// looser. An empty list and no list are the same.
		c := d.combine(locked, kept)
		if s == RepoFiles {
			// Kinds the kept value doesn't set inherit through layer, so
			// only the kinds it sets can be looser.
			c = onlyKinds(c.(map[string]string), kept.(map[string]string))
		}
		return !sameList(c, kept)
	}
	return false
}

// sameList reports whether a and b are the same value, with an empty list
// and no list the same, in agent detection's two lists too.
func sameList(a, b any) bool {
	da, aok := a.(Detection)
	db, bok := b.(Detection)
	if aok && bok {
		return sameValue(da.BranchPrefixes, true, db.BranchPrefixes, true) &&
			sameValue(da.Authors, true, db.Authors, true)
	}
	return sameValue(a, true, b, true)
}

// LooserThan reports whether to is looser than from for setting s, in the
// setting's stricter direction; a setting without one is never looser. A
// value that can't be used counts as looser (fail closed). It is what an
// undo asks before it puts an earlier value back. For a list setting (and
// agent detection) nil is "not set", which leaves the list empty, so it
// counts as the empty list; for any other setting nil can't be compared, so
// a nil to counts as looser and a nil from as the strictest.
func LooserThan(s Setting, from, to any) bool {
	d, ok := Lookup(s)
	if !ok {
		return true
	}
	from, to = emptyIfNil(d, from), emptyIfNil(d, to)
	u, ok := d.usable(to)
	if !ok {
		return true
	}
	return looserThan(d, from, u)
}

// emptyIfNil is v, or the setting's empty list when v is nil and the setting
// is a list (or agent detection), where "not set" and empty are the same
// (sameValue). Any other nil stays nil: it can't be used.
func emptyIfNil(d Def, v any) any {
	if v != nil {
		return v
	}
	switch d.zero.(type) {
	case []string:
		return []string{}
	case Detection:
		return Detection{}
	case []agentrules.Block:
		return []agentrules.Block{}
	case []agentrules.Reference:
		return []agentrules.Reference{}
	}
	return nil
}

// hasAll reports whether list has every item of want, each matched once
// (rules for agents or references, both of the same type), compared as
// cleaned. Who added a reference isn't what it says, so it isn't compared.
func hasAll(list, want any) bool {
	switch w := want.(type) {
	case []agentrules.Block:
		l, _ := list.([]agentrules.Block)
		return containsAll(agentrules.Clean(l), agentrules.Clean(w), func(a, b agentrules.Block) bool { return reflect.DeepEqual(a, b) })
	case []agentrules.Reference:
		l, _ := list.([]agentrules.Reference)
		return containsAll(agentrules.CleanReferences(l), agentrules.CleanReferences(w), func(a, b agentrules.Reference) bool {
			return a.Source == b.Source && a.Address == b.Address && a.Title == b.Title
		})
	}
	return false
}

func containsAll[T any](list, want []T, same func(a, b T) bool) bool {
	used := make([]bool, len(list))
	for _, x := range want {
		found := false
		for i, y := range list {
			if !used[i] && same(y, x) {
				used[i], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Moved is one setting whose value in force changed between two saved
// settings of a repository, with the value before and after.
type Moved struct {
	Setting  Setting
	Was, Now any
}

// MovedBetween lists the settings whose value in force differs between
// before and after (a repository's settings over base), in the order of
// Defs. It needs no settings history: the Saved line uses it when there is
// none.
func MovedBetween(before, after settings.Settings, base config.Config) []Moved {
	was, now := values(before.Apply(base), &before), values(after.Apply(base), &after)
	var out []Moved
	for _, d := range defs {
		w, wok := was[d.Setting]
		n, nok := now[d.Setting]
		if !sameValue(w, wok, n, nok) {
			out = append(out, Moved{Setting: d.Setting, Was: w, Now: n})
		}
	}
	return out
}

// ValueNow is setting s's value in force from a repository's settings st
// over base, as MovedBetween reads it; ok is false when it has none (an
// empty list that isn't kept).
func ValueNow(st settings.Settings, base config.Config, s Setting) (v any, ok bool) {
	v, ok = values(st.Apply(base), &st)[s]
	return v, ok
}

// ValidValue reports whether v is a usable value of setting s, of its type.
func ValidValue(s Setting, v any) bool {
	d, ok := Lookup(s)
	return ok && d.valid(v)
}

// onlyKinds is m with only the kinds that keep sets.
func onlyKinds(m, keep map[string]string) map[string]string {
	out := map[string]string{}
	for k := range keep {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}
