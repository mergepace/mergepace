package launcher

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/plaintext"
)

// Launchers at a level (docs/design/projects/README.md, "Launchers at a
// level"): a launcher set at an organization serves every repository below
// it that uses it, and a shared one the repositories it was shared with. The launcher list in force for a
// repository is the nearest level's list, as a whole (InForce). A launcher
// at a level is one scheduled task or one webhook: its secret is stored
// once, at its level, and its hourly fire limit, its broken state and its
// starts are shared by every repository using it. The start budget stays
// per repository.

// The levels a launcher is set at. A launcher saved before levels existed
// (Level "") is a repository's.
//
// LevelShared is a launcher shared by chosen repositories of one
// organization (#806; docs/design/workspace/README.md, "Moving today's
// data across", step 3): a project's launcher became one, kept as one
// record for the repositories the project held then. Its level key is its
// organization's (as LevelOrg's), and the repositories it serves are saved
// with it (store.DB's launcher_repos), so a repository added to the
// project later gets none, and removing it from one leaves the others.
// Projects hold no launchers any more: nothing is set at a project.
const (
	LevelRepo   = "repo"
	LevelShared = "shared"
	LevelOrg    = "org"
)

// MaxLevelKey is the longest level key accepted, in characters.
const MaxLevelKey = 2*MaxRepoID + 1

// LevelOf is the level l is set at: LevelRepo for one saved before levels
// existed.
func (l Launcher) LevelOf() string {
	if l.Level == "" {
		return LevelRepo
	}
	return l.Level
}

// Shared reports whether l is set at an organization or shared by chosen
// repositories, so it serves more than one repository, and its hourly
// limit, its broken state and its starts are shared by them.
func (l Launcher) Shared() bool {
	return l.Level == LevelOrg || l.Level == LevelShared
}

// checkLevel says what is wrong with l's level, or "". A launcher at an
// organization or shared by repositories names its level by its
// organization's key (its code host and owner ID), keeps the owner's login as
// Repo (its organization, for the owner's caps, keys and deletion), and
// has a code host but no repository ID. It can't be a worker or a start
// event launcher: both belong to one repository.
func checkLevel(l Launcher) string {
	switch l.Level {
	case "", LevelRepo:
		if l.LevelKey != "" {
			return "a repository's launcher has no level key: the repository's ID names it"
		}
		return ""
	case LevelOrg, LevelShared:
	default:
		return `the level must be "repo", "shared" or "org"`
	}
	var problems []string
	if l.LevelKey == "" || utf8.RuneCountInString(l.LevelKey) > MaxLevelKey || !plaintext.Plain(l.LevelKey) || strings.ContainsAny(l.LevelKey, " /") {
		problems = append(problems, fmt.Sprintf("a launcher at an organization or shared by repositories needs its level's key, at most %d characters, without spaces, slashes or invisible or control characters", MaxLevelKey))
	}
	if !loginRe.MatchString(l.Repo) {
		problems = append(problems, "a launcher at an organization or shared by repositories keeps its organization's login as its repository, e.g. acme")
	}
	if l.Host == "" || l.RepoID != "" {
		problems = append(problems, "a launcher at an organization or shared by repositories has its code host and no repository ID")
	}
	if SingleRoleKind(l.Kind) {
		problems = append(problems, "a worker or start event launcher belongs to one repository; add it to the repository instead")
	}
	return strings.Join(problems, "; ")
}

// The launcher list's locks at an organization, or on the shared
// launchers of one repository (projects design, the settings table's
// "Launchers" row: open or locked; a project's lock moved to each of its
// repositories with its launchers, #806).
const (
	ListOpen   = "open"
	ListLocked = "locked"
)

// LevelList is one level's launchers, with the lock that level puts on the
// launcher list (only an organization's or the shared launchers' binds the
// levels below).
type LevelList struct {
	Level     string // LevelOrg, LevelShared or LevelRepo
	Lock      string // ListOpen ("" too) or ListLocked
	Launchers []Launcher
}

// locked reports whether the list's lock stops the levels below from
// having their own list. A lock Mergepace doesn't know counts as locked
// (fail closed): the strictest.
func (ll LevelList) locked() bool {
	return ll.Lock != "" && ll.Lock != ListOpen
}

// InForce is the launcher list in force for a repository, from its levels
// top to bottom (organization, the repository's shared launchers, the
// repository's own; a missing level is left out or passed empty), and the
// level it comes from ("" when none has a list). The shared launchers sit
// where a project's did, so a repository's list in force is the same
// after the move as before it. The list is taken as a whole, never merged:
//   - the highest organization or shared list that locks the list gives
//     it, even when that list is empty (no launcher may start agents
//     below);
//   - otherwise the nearest level with at least one launcher gives it:
//     the repository's own, else its shared ones, else its organization's.
//
// Paused and broken launchers count as their level's list: a repository
// whose own launchers are all paused starts nothing, rather than falling
// back to its organization's.
func InForce(lists ...LevelList) ([]Launcher, string) {
	for _, ll := range lists {
		if ll.Level != LevelRepo && ll.locked() {
			return ll.Launchers, ll.Level
		}
	}
	for i := len(lists) - 1; i >= 0; i-- {
		if len(lists[i].Launchers) > 0 {
			return lists[i].Launchers, lists[i].Level
		}
	}
	return nil, ""
}

// PausedHere is in with each launcher set at an organization or shared
// whose ID is in here marked Paused: a repository paused it for itself
// ("Pause here", #221). The result is a copy, so the launcher stays as it
// is for every other repository; in is left unchanged. A repository's own
// launcher is never marked (it is paused with its own pause), and nothing
// is ever un-paused: a launcher paused at its level stays paused whatever
// here says.
func PausedHere(in []Launcher, here map[string]bool) []Launcher {
	if len(in) == 0 {
		return in
	}
	out := make([]Launcher, len(in))
	copy(out, in)
	for i := range out {
		if out[i].Shared() && here[out[i].ID] {
			out[i].Paused = true
		}
	}
	return out
}
