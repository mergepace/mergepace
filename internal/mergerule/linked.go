package mergerule

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
)

// Folders that belong together (merging.linked_folders, #920). The
// fresh-base rule (internal/web/freshbase.go) holds a pull request when the
// base branch changed one of its folders since its tests ran. It can't know
// that one folder's files are made from another's (a migration and the code
// generated from the schema): two pull requests that are each fine can then
// merge one after the other and break main. Each line of the list is one
// group, its folders joined by "+" (`backend/migrations + backend/db`), a
// folder or a glob as in Paths. A change in one of a group's folders counts
// as a change in all of them for that rule. None by default; more groups is
// stricter, fewer looser. A list that can't be read counts as every folder
// belonging together (fail closed).

// MaxLinkedGroups is how many lines the list takes, and MaxLinkedPerGroup
// how many folders one line takes.
const (
	MaxLinkedGroups   = 20
	MaxLinkedPerGroup = 10
)

// linkedSep joins a group's folders on a line.
const linkedSep = " + "

// linkedMembers is a line's folders, as written between its "+".
func linkedMembers(line string) []string {
	var out []string
	for _, m := range strings.Split(line, "+") {
		out = append(out, strings.TrimSpace(m))
	}
	return out
}

// LinkedFoldersError says in plain words what is wrong with lines as the
// list, or nil when it can be used: each line two or more folders or globs
// written from the repository's top and joined by "+", none twice.
func LinkedFoldersError(lines []string) error {
	if len(lines) > MaxLinkedGroups {
		return fmt.Errorf("at most %d lines can be listed. Remove some, then save", MaxLinkedGroups)
	}
	for i, l := range lines {
		if slices.Contains(lines[:i], l) {
			return fmt.Errorf("%q is listed twice. Remove one, then save", l)
		}
		members := linkedMembers(l)
		switch {
		case len(members) < 2:
			return fmt.Errorf("%q names one folder: write two or more on a line, joined by +, such as backend/migrations + backend/db", l)
		case len(members) > MaxLinkedPerGroup:
			return fmt.Errorf("%q names more than %d folders: split it over two lines", l, MaxLinkedPerGroup)
		}
		for j, m := range members {
			if err := linkedMemberError(m); err != nil {
				return err
			}
			if slices.Contains(members[:j], m) {
				return fmt.Errorf("%q names %q twice. Remove one, then save", l, m)
			}
		}
	}
	return nil
}

// linkedMemberError is LinkedFoldersError for one folder or glob of a line.
func linkedMemberError(m string) error {
	switch {
	case m == "" || m == ".":
		return fmt.Errorf("a line has an empty folder or the repository's top folder: write folders such as backend/db, joined by +")
	case len(m) > MaxPattern || badText(m) || strings.Contains(m, ","):
		return fmt.Errorf("%q can't be a folder: write folders joined by +, each at most %d characters, without commas", m, MaxPattern)
	case path.IsAbs(m) || path.Clean(m) != m || m == ".." || strings.HasPrefix(m, "../"):
		return fmt.Errorf("%q isn't a folder of the repository: write it from the top, such as backend/db, without a / at the start or end", m)
	}
	for _, seg := range strings.Split(m, "/") {
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("%q isn't a glob Mergepace can read: write a folder, such as backend/db, or a glob as in Paths, such as services/*/proto", m)
		}
	}
	return nil
}

// CleanLinkedFolders is lines as typed, tidied: spaces around each folder
// and a / at its end dropped, each line's folders joined by " + ", empty
// lines and repeats left out. Never nil, so an emptied list stays a choice
// of none.
func CleanLinkedFolders(lines []string) []string {
	out := []string{}
	for _, l := range lines {
		var members []string
		for _, m := range linkedMembers(l) {
			if t := strings.TrimSuffix(m, "/"); t != "" {
				m = t
			}
			if m != "" && !slices.Contains(members, m) {
				members = append(members, m)
			}
		}
		if l := strings.Join(members, linkedSep); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// WidenLinkedFolders is own with floor's lines added: under "only stricter"
// a repository can only add groups, never drop one the level above lists.
func WidenLinkedFolders(floor, own []string) []string {
	out := slices.Clone(floor)
	for _, l := range own {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// Linked is the list as the fresh-base rule uses it (LinkedOf).
type Linked struct {
	groups [][]match.Matcher
	names  [][]string
	// every: the list couldn't be read, so every folder belongs together.
	every bool
}

// LinkedOf is lines as they are used: every folder belonging together when
// LinkedFoldersError refuses them (fail closed), none for an empty list.
func LinkedOf(lines []string) Linked {
	if len(lines) == 0 {
		return Linked{}
	}
	if LinkedFoldersError(lines) != nil {
		return LinkedEvery()
	}
	var l Linked
	for _, line := range lines {
		members := linkedMembers(line)
		ms := make([]match.Matcher, 0, len(members))
		for _, m := range members {
			if !hasMeta(m) {
				m += "/**" // a folder: every file under it
			}
			ms = append(ms, match.Compile(m))
		}
		l.groups, l.names = append(l.groups, ms), append(l.names, members)
	}
	return l
}

// LinkedEvery is the list when it can't be read: every folder belongs
// together.
func LinkedEvery() Linked { return Linked{every: true} }

// Every says whether every folder belongs together (the list couldn't be
// read).
func (l Linked) Every() bool { return l.every }

// Widen is dirs, the folders changed files change (all: every folder),
// with the folders of every group one of files sits in added, sorted, each
// once: a change in one folder of a group counts as a change in all of
// them. When the list can't be read, any change counts for every folder.
func (l Linked) Widen(files, dirs []string, all bool) ([]string, bool) {
	if l.every {
		return dirs, all || len(dirs) > 0
	}
	if len(l.groups) == 0 {
		return dirs, all
	}
	out := slices.Clone(dirs)
	for i, g := range l.groups {
		if !slices.ContainsFunc(files, func(f string) bool {
			return slices.ContainsFunc(g, func(m match.Matcher) bool { return m.Match(f) })
		}) {
			continue
		}
		for _, n := range l.names[i] {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out, all
}

// LinkedChanges says what changes in the list from saved to now: a line
// removed is looser, one added stricter.
func LinkedChanges(saved, now []string) []Change {
	var out []Change
	if removed := linesNotIn(saved, now); len(removed) > 0 {
		out = append(out, Change{ChangeLooser, "Looser: the folders in " + firstFew(removed) + " no longer count as one, so a pull request in one of them can merge on tests that never saw a change merged in another."})
	}
	if added := linesNotIn(now, saved); len(added) > 0 {
		out = append(out, Change{ChangeStricter, "Stricter: the folders in " + firstFew(added) + " count as one: a pull request in one of them waits for fresh tests after a merge in another."})
	}
	return out
}

// linesNotIn is the lines of from that in hasn't.
func linesNotIn(from, in []string) []string {
	return slices.DeleteFunc(slices.Clone(from), func(l string) bool { return slices.Contains(in, l) })
}
