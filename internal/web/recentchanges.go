package web

// Rules › Recent changes (#3129): the last few saved changes at the
// repository's level, read from the history the store keeps. The newest
// change of each setting has Restore (#3130), for admins: it posts to the
// Rules page's Undo (undoRules), so Undo and Restore go through one path
// (planRestore, the code PUT …/restore uses): a fresh admin check, the
// version check, "Looser:" asked first, and a saved change of its own.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// recentChangesShown is how many changes the section shows at first, and
// recentChangesKept how many it holds with those under "See more".
const (
	recentChangesShown = 5
	recentChangesKept  = 30
)

// recentChangesWait bounds the read, so the page never waits on it long.
const recentChangesWait = 3 * time.Second

// Words of the section.
const (
	recentNone       = "No changes yet."
	recentUnreadable = "Recent changes can't be read right now. Try again in a minute."
	recentHint       = "Limits changed on Agents show here too."
	recentValueMax   = 60
)

// recentChangesStore is what Recent changes reads (store.DB).
type recentChangesStore interface {
	RecentChanges(ctx context.Context, level levels.Ref, limit int) ([]store.RecentChange, error)
}

// recentChange is one line of the section: who · what: before → after · when.
type recentChange struct {
	Who  string
	What string
	// Change is "before → after", or "changed" for a value that doesn't
	// fit on a line (the merge rules, instructions).
	Change string
	At     time.Time
	// Setting and Version are what Restore sends; Restore is its button's
	// words, "" when the change can't be restored (a later change of the
	// same setting, or one planRestore refuses).
	Setting string
	Version int64
	Restore string
	// Rule, with Setting and Version, says Restore puts back that one rule
	// of the house rules, or of the documents and skills, and no other.
	Rule string
}

// recentChanges is the section: nil when it isn't shown (no database).
type recentChanges struct {
	List []recentChange
	// Problem says the history couldn't be read.
	Problem string
	None    string
	Hint    string
}

// recentChangesFor reads repo's last changes at its level; nil when this
// server keeps no settings history (no database).
func (s *Server) recentChangesFor(ctx context.Context, repo string) *recentChanges {
	db := s.levelsStore()
	if db == nil {
		return nil
	}
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	rc, ok := db.(recentChangesStore)
	if !ok {
		return nil
	}
	out := &recentChanges{None: recentNone, Hint: recentHint}
	ctx, cancel := context.WithTimeout(ctx, recentChangesWait)
	defer cancel()
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	var list []store.RecentChange
	if err == nil {
		list, err = rc.RecentChanges(ctx, levels.Ref{Kind: levels.Repo, ID: store.RepoKey(sr.Host, sr.RepoID), Name: sr.Name}, recentChangesKept)
	}
	if err != nil {
		s.Log.Warn("rules: couldn't read recent changes", "repo", repo, "err", err)
		out.Problem = recentUnreadable
		return out
	}
	c := recentCall(ctx, s, repo, len(list))
	restorable := recentRestorableWith(ctx, s, c, list)
	for i, ch := range list {
		d, _ := levels.Lookup(ch.Setting)
		if lines := ruleLines(ctx, s, c, d, ch); lines != nil {
			out.List = append(out.List, lines...)
			continue
		}
		line := recentChange{Who: recentWho(ch.By), What: d.Name, Change: recentChangeText(ch), At: ch.At}
		if restorable[i] {
			line.Setting, line.Version, line.Restore = string(ch.Setting), ch.Version, recentRestoreWords(ch.Setting)
		}
		out.List = append(out.List, line)
	}
	out.List = s.withRunsAs(ctx, repo, out.List)
	out.List = s.withEventChanges(repo, out.List)
	return out
}

// eventChanges are the changes Recent changes lists from their
// SettingChanged events rather than the settings history: waivers given
// with Let it merge (#3741: which principle and which commit,
// letMergeChange), security findings dismissed (#5352: the finding's
// severity and ID, never its text), and decisions recorded, struck
// (#1586) and moved (#1752), and the repository's own rules, documents and list, which its row
// keeps without a history. None has Restore: a newer commit is checked again
// by itself, a dismissed finding is gone, and the others change on their page.
var eventChanges = []string{letMergeName, securityDismissedName, decisionRecordedName, decisionStruckName, decisionMovedName}

// rowOnlyChanges are those that come joined, after others (settingMoves).
var rowOnlyChanges = []string{houseRulesName, documentsName, ownListName}

// changesOf are the eventChanges and rowOnlyChanges in text, a setting_changed
// line, whose moves are joined by "; ".
func changesOf(text string) (out []recentChange) {
	for _, name := range eventChanges {
		if what, ok := strings.CutPrefix(text, name+": "); ok {
			return []recentChange{{What: name, Change: what}}
		}
	}
	for part := range strings.SplitSeq(text, "; ") {
		at := slices.IndexFunc(rowOnlyChanges, func(name string) bool { return strings.HasPrefix(part, name+": ") })
		if at >= 0 {
			out = append(out, recentChange{What: rowOnlyChanges[at], Change: strings.TrimPrefix(part, rowOnlyChanges[at]+": ")})
		} else if len(out) > 0 {
			out[len(out)-1].Change += "; " + part
		}
	}
	return out
}

// pauseChangeOf is a pause, or the end of one, as a line of Recent changes.
func pauseChangeOf(e events.Event) (recentChange, bool) {
	line := recentChange{Who: recentWho(store.Who{Login: e.Agent}), What: "Pause everything", At: e.At}
	switch e.Kind {
	case eventPaused:
		line.Change = "paused" + pauseUntilText(e.Detail)
	case eventPauseUntil:
		line.Change = "now paused" + pauseUntilText(e.Detail)
	case eventResumed:
		line.Change = "resumed"
		if e.Agent == "" {
			line.Who, line.Change = settingByMergepace, "resumed, as its time came"
		}
	case events.AgentPaused:
		line.What, line.Change = "Agent "+e.Detail, "paused"
	case events.AgentResumed:
		line.What, line.Change = "Agent "+e.Detail, "resumed"
	default:
		return recentChange{}, false
	}
	return line, true
}

// withEventChanges adds to list the eventChanges of repo and its
// connections' new addresses (addressChangeOf, #843) and its pauses
// (pauseChangeOf): who, when and what,
// newest first.
func (s *Server) withEventChanges(repo string, list []recentChange) []recentChange {
	if s.Events == nil {
		return list
	}
	added := false
	for _, e := range s.Events.KeptLonger(repo) { // newest first
		if e.Kind == events.LauncherAddressChanged {
			list = append(list, addressChangeOf(e))
			added = true
			continue
		}
		if line, ok := pauseChangeOf(e); ok {
			list = append(list, line)
			added = true
			continue
		}
		if e.Kind != events.SettingChanged {
			continue
		}
		_, text := events.ParseSettingChanged(e.Detail)
		for _, line := range changesOf(text) {
			line.Who, line.At = e.Agent, e.At
			list = append(list, line)
			added = true
		}
	}
	if !added {
		return list
	}
	return newestChanges(list)
}

// addressDetail reads a launcher_address_changed event's Detail
// (recordConnChange): the launcher as describe says it, its new host
// among its words, then ": was at <old host>".
var addressDetail = regexp.MustCompile(`^\S+ \(\S+ ([^,()]*), ([^()]*)\)` + addressWas + `(.*)$`)

// addressChangeOf is e, a launcher_address_changed event, as a line of
// Recent changes: "Builder + reviewer address: old.example.com →
// new.example.com". Hosts only: the event never keeps the whole address.
func addressChangeOf(e events.Event) recentChange {
	line := recentChange{Who: recentWho(store.Who{Login: e.Agent}), What: "Launcher address", Change: "changed", At: e.At}
	m := addressDetail.FindStringSubmatch(e.Detail)
	if m == nil {
		return line
	}
	if roles := strings.TrimSpace(m[1]); roles != "" {
		line.What = upperFirst(strings.ReplaceAll(roles, "+", " + ")) + " address"
	}
	if to := strings.TrimSpace(m[2]); to != "" {
		line.Change = cmp.Or(strings.TrimSpace(m[3]), "not known") + " → " + to
	}
	return line
}

// newestChanges is list newest first, cut to recentChangesKept.
func newestChanges(list []recentChange) []recentChange {
	sort.SliceStable(list, func(i, j int) bool { return list[i].At.After(list[j].At) })
	if len(list) > recentChangesKept {
		list = list[:recentChangesKept]
	}
	return list
}

// runsAsChange is a launcher_runs_as_changed event (#2956) read as facts:
// who set which launcher to run as whom, and from whom.
type runsAsChange struct {
	At       time.Time
	Who      string
	Launcher string // the launcher's ID
	Role     string // "reviewer", from the event; "" when it doesn't say
	To, Was  string
	// Looser: the change makes approvals count that didn't before: the
	// launcher ran as no one, so its reviews were refused, or it moved
	// from one account to another (runsAsMoved). An event Mergepace can't
	// read counts as looser (fail closed), and one that sets the launcher
	// to run as no one as stricter.
	Looser bool
	// Roles: c is a launcher_roles_changed event instead (#4496), read
	// by rolesChangeOf: Role is the roles it starts now, WasRoles those
	// it started ("" when the event doesn't say), and Counts whose
	// approvals now count ("" when not known). To and Was stay "".
	Roles    bool
	WasRoles string
	Counts   string
	// Removed: c is a launcher_removed event that made a reviewer's
	// approvals count (removedChangeOf, #4924), read as a roles change
	// from WasRoles to none: Roles is set too, and Role is "".
	Removed bool
}

// moved reports whether c moves a launcher from one account to another.
func (c runsAsChange) moved() bool {
	return !c.Roles && c.Was != "" && c.Was != runsAsNobody && c.To != "" && c.To != runsAsNobody
}

// rolesChangeOf reads e (a LauncherRolesChanged event) as rolesDetail
// writes it: "<launcher>: was <roles>", then whose approvals now count,
// if any. It is looser when it says approvals now count or may count,
// and when it can't be read or says nothing of them (an event from
// before #4496): fail closed.
func rolesChangeOf(e events.Event) runsAsChange {
	c := runsAsChange{At: e.At, Who: recentWho(store.Who{Login: e.Agent}), Launcher: e.Launcher, Looser: true, Roles: true}
	a, rest := launcherWords(e.Detail)
	c.Role = launcherRole(a)
	was, ok := strings.CutPrefix(rest, rolesWas)
	if !ok {
		return c
	}
	if w, ok := strings.CutSuffix(was, rolesCountsSelf); ok {
		was, c.Counts = w, "its approvals"
	} else if w, ok := strings.CutSuffix(was, rolesCountsOther); ok {
		was, c.Counts = w, rolesCountsOtherWords
	} else if w, ok := strings.CutSuffix(was, rolesCountsMaybe); ok {
		was = w
	} else {
		c.Looser = false
	}
	c.WasRoles = strings.ReplaceAll(strings.TrimSpace(was), "+", " and ")
	return c
}

// rolesCountsOtherWords is whose approvals count, in words, for a change
// that ends rolesCountsOther.
const rolesCountsOtherWords = "the reviewer's approvals of its pull requests"

// removedChangeOf reads e (a LauncherRemoved event) as removedDetail
// writes it: ok only when removing the launcher made a reviewer's
// approvals count (#4924). It reads as a roles change from the roles the
// launcher started to none, so Today › Needs you says it as it says one
// that stops a builder building.
func removedChangeOf(e events.Event) (runsAsChange, bool) {
	if !strings.HasSuffix(e.Detail, rolesCountsOther) {
		return runsAsChange{}, false
	}
	a, _ := launcherWords(e.Detail)
	return runsAsChange{At: e.At, Who: recentWho(store.Who{Login: e.Agent}), Launcher: e.Launcher, Looser: true,
		Roles: true, Removed: true, WasRoles: launcherRole(a), Counts: rolesCountsOtherWords}, true
}

// launcherRole is the roles in launcherWords' "a builder and reviewer
// launcher": "builder and reviewer", "" when it names none.
func launcherRole(a string) string {
	if role := strings.TrimSuffix(strings.TrimPrefix(a, "a "), " launcher"); a != "a launcher" && role != "" {
		return role
	}
	return ""
}

// startsRole reports whether roles ("builder and reviewer", as
// launcherRole says them) has role.
func startsRole(roles, role string) bool {
	return slices.Contains(strings.Split(roles, " and "), role)
}

// runsAsMoved reports whether c, a move from one account to another
// (moved), is looser among ls, the repository's launchers now (#3931): the
// launcher, run as c.To, is a reviewer whose approvals count as another
// reviewer's (it no longer runs as the builders' account), or a connection
// that didn't count as another reviewer with the launcher on c.Was now
// does (a builder moved off a reviewer's account). Fail closed: ls not
// read (read false), or the launcher not in it, counts as looser.
func runsAsMoved(c runsAsChange, ls []launcher.Launcher, read bool) bool {
	i := slices.IndexFunc(ls, func(l launcher.Launcher) bool { return l.ID == c.Launcher })
	if !read || c.Launcher == "" || i < 0 {
		return true
	}
	before, after := slices.Clone(ls), slices.Clone(ls)
	before[i].RunsAs, after[i].RunsAs = c.Was, c.To
	return connOtherReviewer(after[i], connBuilders(after, "")) || len(connNowCounting(before, after)) > 0
}

// runsAsReadWait bounds reading the launchers for runsAsMoved, so a page
// never waits on it long.
const runsAsReadWait = 2 * time.Second

// runsAsOf reads e (a LauncherRunsAsChanged event): "<launcher>: now runs
// as <to> (was <was>)", the Detail reviewersRunAsMe writes.
func runsAsOf(e events.Event) runsAsChange {
	c := runsAsChange{At: e.At, Who: recentWho(store.Who{Login: e.Agent}), Launcher: e.Launcher, Looser: true}
	a, rest := launcherWords(e.Detail)
	c.Role = launcherRole(a)
	to, ok := strings.CutPrefix(rest, ": now runs as ")
	if !ok || to == "" {
		return c
	}
	if i := strings.LastIndex(to, " (was "); i >= 0 && strings.HasSuffix(to, ")") {
		c.Was = strings.TrimSuffix(to[i+len(" (was "):], ")")
		to = to[:i]
	}
	c.To = to
	// From no one, from an account not said, or moved from one account to
	// another, it stays looser here: runsAsChanges reads a move against the
	// launchers (runsAsMoved).
	if to == runsAsNobody {
		c.Looser = false
	}
	return c
}

// runsAsNobody is how an event says a launcher runs as no one.
const runsAsNobody = "no one"

// runsAsChanges are repo's runs_as changes, roles changes
// (rolesChangeOf, #4496) and removals that made approvals count
// (removedChangeOf, #4924), newest first, with the time of the newest time
// an admin opened the Needs you item about them.
//
// A move from one account to another is read against the launchers
// (runsAsMoved), read once, only when there is one.
func (s *Server) runsAsChanges(repo string) (list []runsAsChange, seen time.Time) {
	var (
		ls           []launcher.Launcher
		read, loaded bool
	)
	for _, e := range s.Events.KeptLonger(repo) { // newest first
		switch e.Kind {
		case events.LauncherRunsAsChanged:
			c := runsAsOf(e)
			if c.moved() {
				if !loaded {
					loaded = true
					ls, read = s.runsAsLaunchers(repo)
				}
				c.Looser = runsAsMoved(c, ls, read)
			}
			list = append(list, c)
		case events.LauncherRolesChanged:
			list = append(list, rolesChangeOf(e))
		case events.LauncherRemoved:
			if c, ok := removedChangeOf(e); ok {
				list = append(list, c)
			}
		case events.LauncherRunsAsSeen:
			if e.At.After(seen) {
				seen = e.At
			}
		}
	}
	return list, seen
}

// runsAsLaunchers are repo's launchers for runsAsMoved; read false when
// they can't be read (no database, or the read failed).
func (s *Server) runsAsLaunchers(repo string) ([]launcher.Launcher, bool) {
	if s.Launch.Store == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), runsAsReadWait)
	defer cancel()
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("rules: couldn't read the launchers for a runs-as change", "repo", repo, "err", err)
		return nil, false
	}
	return ls, true
}

// withRunsAs adds repo's runs_as and roles changes to list (the saved
// settings' changes, newest first) in time order, and keeps the newest
// recentChangesShown. Words: "<who> · Reviewer · standard runs as: no
// one → octo · <when>", "<who> · Planner starts: builder → planner ·
// <when>". A launcher that is gone, or one whose tier can't be read, is
// named by its role alone.
func (s *Server) withRunsAs(ctx context.Context, repo string, list []recentChange) []recentChange {
	changes, _ := s.runsAsChanges(repo)
	if len(changes) == 0 {
		return list
	}
	if len(changes) > recentChangesShown {
		changes = changes[:recentChangesShown]
	}
	tiers := map[string]string{}
	if s.Launch.Store != nil {
		if ls, err := s.Launch.Store.RepoLaunchers(ctx, repo); err == nil {
			for _, l := range sizedLaunchers(ctx, s.Launch.Store, s.Log, repo, ls) {
				tiers[l.ID] = launcher.TierOf(l)
			}
		}
	}
	for _, c := range changes {
		line := recentChange{Who: c.Who, What: c.name(tiers[c.Launcher]) + " runs as", At: c.At, Change: "changed"}
		if c.Removed {
			line.What, line.Change = c.removedName(), "removed"
		} else if c.Roles {
			line.What = c.name(tiers[c.Launcher]) + " starts"
			if c.WasRoles != "" && c.Role != "" {
				line.Change = c.WasRoles + " → " + c.Role
			}
		} else if c.To != "" {
			was := c.Was
			if was == "" {
				was = "not known"
			}
			line.Change = was + " → " + c.To
		}
		list = append(list, line)
	}
	return newestChanges(list)
}

// removedName is a removed launcher in words: "Builder launcher",
// "Launcher" when the event doesn't say its roles.
func (c runsAsChange) removedName() string {
	if c.WasRoles == "" {
		return "Launcher"
	}
	return upperFirst(strings.ReplaceAll(c.WasRoles, " and ", " + ")) + " launcher"
}

// noun is "reviewer launcher", or "launcher" when the event doesn't say
// its role.
func (c runsAsChange) noun() string {
	if c.Role == "" {
		return "launcher"
	}
	return c.Role + " launcher"
}

// name is the launcher in words: "Reviewer · standard", "Launcher" when
// the event doesn't say its role.
func (c runsAsChange) name(tier string) string {
	n := "Launcher"
	if c.Role != "" {
		n = upperFirst(strings.ReplaceAll(c.Role, " and ", " + "))
	}
	if tier != "" {
		n += " · " + tier
	}
	return n
}

// recentRestorable reports, for each change of list, whether Restore can
// put back the value from before it: only the change that made its
// setting's version now (an older one would silently undo the later
// change), and only one planRestore allows and the level's checks
// (checkLevelChange: a lock from above, an "only stricter" level, the
// repository's level being moved) would let be saved, so Restore never
// fails only on save (#3405). It saves nothing; "Looser:" is asked on
// Restore. Whether the person may make it is the page's to say (an admin,
// asked fresh again on Restore).
func (s *Server) recentRestorable(ctx context.Context, repo string, list []store.RecentChange) []bool {
	return recentRestorableWith(ctx, s, recentCall(ctx, s, repo, len(list)), list)
}

// recentCall is the repository's level as Restore reads it; nil when there
// is nothing to restore (no changes, no settings levels, or a level that
// can't be read).
func recentCall(ctx context.Context, s *Server, repo string, n int) *levelCall {
	if n == 0 || !s.levelsOn(ctx) {
		return nil
	}
	c := &levelCall{db: s.levelsStore()}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return nil
	}
	return c
}

func recentRestorableWith(ctx context.Context, s *Server, c *levelCall, list []store.RecentChange) []bool {
	out := make([]bool, len(list))
	if c == nil {
		return out
	}
	for i, ch := range list {
		d, ok := levels.Lookup(ch.Setting)
		if !ok || c.own == nil || ch.Version != c.own.Version(ch.Setting) {
			continue
		}
		change, p := s.planRestore(ctx, c, d, ch.Version)
		if p == nil {
			_, p = s.checkLevelChange(ctx, c, d, change)
		}
		out[i] = p == nil
	}
	return out
}

// ruleLines is a change of the house rules, or of the documents and skills,
// as one line for each rule that moved, each with its own Undo (ruleUndoable);
// nil for any other change, or when no rule can be named.
func ruleLines(ctx context.Context, s *Server, c *levelCall, d levels.Def, ch store.RecentChange) []recentChange {
	if d.Setting != levels.AgentRules && d.Setting != levels.References {
		return nil
	}
	var out []recentChange
	for _, m := range ruleMoves(ch.Before, ch.After) {
		line := recentChange{Who: recentWho(ch.By), What: d.Name, Change: string(m.kind) + " " + m.name, At: ch.At}
		if ruleUndoable(ctx, s, c, d, ch, m.key) {
			line.Setting, line.Version, line.Rule, line.Restore = string(d.Setting), ch.Version, m.key, "Undo"
		}
		out = append(out, line)
	}
	return out
}

// ruleUndoable reports whether the one rule of key, moved by change ch, can
// be put back now: it is as the change left it, and the level's checks
// (checkLevelChange) would let the list without that change be saved.
func ruleUndoable(ctx context.Context, s *Server, c *levelCall, d levels.Def, ch store.RecentChange, key string) bool {
	if c == nil || c.own == nil {
		return false
	}
	value, err := ruleUndo(ch.Before, ch.After, c.own.Level.Settings[d.Setting].Value, key)
	if err != nil {
		return false
	}
	_, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: value, Version: c.own.Version(d.Setting)})
	return p == nil
}

// planRuleUndo is planRestore for one rule: the change that puts back the
// rule of key as it was before the change that made version, and leaves
// every later change of the other rules as it is. When that rule changed
// again since it says so and changes nothing. It saves nothing.
func planRuleUndo(ctx context.Context, s *Server, c *levelCall, d levels.Def, version int64, key string) (store.Change, *levelProblem) {
	ldb, ok := locksStoreOf(c.db)
	if !ok {
		return store.Change{}, &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoDBText}
	}
	list, err := ldb.History(ctx, c.ref, d.Setting)
	if err != nil {
		s.Log.Warn("settings API: couldn't read history", "level", c.ref.Kind, "setting", d.Setting, "err", err)
		return store.Change{}, &levelProblem{code: http.StatusServiceUnavailable, detail: levelReadFailedText}
	}
	i := slices.IndexFunc(list, func(h store.HistoryEntry) bool { return h.Version == version })
	if i < 0 {
		return store.Change{}, &levelProblem{code: http.StatusNotFound, detail: d.Name + " has no earlier version here to put back."}
	}
	cur := c.own.Level.Settings[d.Setting].Value
	after := cur
	if i > 0 {
		after = list[i-1].ValueBefore
	}
	value, err := ruleUndo(list[i].ValueBefore, after, cur, key)
	switch {
	case errors.Is(err, agentrules.ErrChangedSince):
		return store.Change{}, &levelProblem{code: http.StatusConflict, detail: "that rule changed again since, so it is as it is now."}
	case err != nil:
		return store.Change{}, &levelProblem{code: http.StatusUnprocessableEntity, detail: "that rule can't be read, so nothing was put back."}
	}
	return store.Change{Setting: d.Setting, Op: store.SetValue, Value: value, Version: c.own.Version(d.Setting),
		Summary: d.Name + ": put one rule back for " + levelName(c.ref) + "."}, nil
}

// recentRestoreWords is the words of a change's Restore button.
func recentRestoreWords(setting levels.Setting) string {
	if setting == levels.Merge {
		return "Restore the earlier rules"
	}
	return "Restore"
}

// recentWho is who made a change: a person's login, or Mergepace itself.
func recentWho(w store.Who) string {
	if w.IsServer() {
		return "Mergepace"
	}
	if w.Login == "" {
		return "Someone"
	}
	return w.Login
}

// recentChangeText is "before → after" in words; a value that doesn't fit
// on a line gives only "changed".
func recentChangeText(c store.RecentChange) string {
	was, okWas := c.Before.(mergerule.Policy)
	now, okNow := c.After.(mergerule.Policy)
	if okWas && okNow {
		// From one level of care to another: both by name.
		from, _ := answerOf(was)
		to, _ := answerOf(now)
		if from != to && from != "" && to != "" {
			return answerTitles[from] + " → " + answerTitles[to]
		}
	}
	if t, only := riskyChangeText(c.Before, c.After); t != "" {
		// The merge rules don't fit on a line, but what risky files get
		// does, in What's on now's words (#5635).
		if !only {
			t += ", and other lines changed"
		}
		return t
	}
	if t := namedChanges(c.Before, c.After); t != "" {
		return t
	}
	if c.Setting == levels.Mode || c.Setting == levels.StopAfterBreak || c.Setting == levels.Train {
		return levelChangeText(c.Setting, c.Before) + " → " + levelChangeText(c.Setting, c.After)
	}
	words := recentValueText
	if c.Setting == levels.UsageBudgets || c.Setting == levels.QuietHours {
		words = func(v any) (string, bool) { return howMuchValueText(c.Setting, v) }
	}
	b, bok := words(c.Before)
	a, aok := words(c.After)
	if !bok || !aok {
		return "changed"
	}
	return b + " → " + a
}

// namedChanges is a change of the house rules, or of the documents and
// skills, by their titles: "added “No raw SQL”, removed “Old style”". ""
// for any other setting, or when nothing it can name moved. A rule that only
// got a new title is "renamed “Old” to “New”", one press that changes one
// rule is one change (agentrules.Diff).
func namedChanges(before, after any) string {
	moves := ruleMoves(before, after)
	var parts []string
	for _, kind := range []agentrules.ChangeKind{agentrules.Added, agentrules.Removed, agentrules.Changed, agentrules.Renamed} {
		var names []string
		for _, m := range moves {
			if m.kind == kind {
				names = append(names, m.name)
			}
		}
		if more := len(names) - 2; more > 0 {
			names = append(names[:2:2], strconv.Itoa(more)+" more")
		}
		if len(names) > 0 {
			parts = append(parts, string(kind)+" "+strings.Join(names, ", "))
		}
	}
	return strings.Join(parts, "; ")
}

// ruleMove is one rule that moved: what it did, its name in words (its title
// in quotes; for a rename both) and the key Undo finds it by.
type ruleMove struct {
	kind agentrules.ChangeKind
	name string
	key  string
}

// ruleMoves is what moved between two lists of house rules, or of documents
// and skills; none for any other value.
func ruleMoves(before, after any) []ruleMove {
	was, okWas := ruleList[agentrules.Block](before)
	now, okNow := ruleList[agentrules.Block](after)
	if okWas && okNow && (before != nil || after != nil) {
		return movesOf(agentrules.BlockShape, was, now)
	}
	refWas, okWas := ruleList[agentrules.Reference](before)
	refNow, okNow := ruleList[agentrules.Reference](after)
	if okWas && okNow && (before != nil || after != nil) {
		return movesOf(agentrules.ReferenceShape, refWas, refNow)
	}
	return nil
}

// ruleList is v as a list of T: nil is an empty one; ok is false for any
// other type.
func ruleList[T any](v any) ([]T, bool) {
	if v == nil {
		return nil, true
	}
	l, ok := v.([]T)
	return l, ok
}

func movesOf[T any](sh agentrules.Shape[T], was, now []T) []ruleMove {
	var out []ruleMove
	for _, ch := range agentrules.Diff(sh, was, now) {
		if ch.Title == "" && ch.OldTitle == "" {
			continue // nothing to name it by
		}
		name := "“" + clipUndoText(ch.Title) + "”"
		if ch.Kind == agentrules.Renamed {
			name = "“" + clipUndoText(ch.OldTitle) + "” to " + name
		}
		out = append(out, ruleMove{kind: ch.Kind, name: name, key: ch.Key})
	}
	return out
}

// ruleUndo is current with the one rule of key put back as it was before the
// change that made after from before, every other rule left as it is. The
// error is agentrules.ErrChangedSince when that rule isn't as the change left
// it, and another error when a value can't be read.
func ruleUndo(before, after, current any, key string) (any, error) {
	if out, ok, err := undoIn(agentrules.BlockShape, before, after, current, key); ok {
		return out, err
	}
	out, ok, err := undoIn(agentrules.ReferenceShape, before, after, current, key)
	if !ok {
		return nil, errors.New("the rules can't be read")
	}
	return out, err
}

func undoIn[T any](sh agentrules.Shape[T], before, after, current any, key string) (any, bool, error) {
	was, ok1 := ruleList[T](before)
	now, ok2 := ruleList[T](after)
	cur, ok3 := ruleList[T](current)
	if !ok1 || !ok2 || !ok3 || (before == nil && after == nil && current == nil) {
		return nil, false, nil
	}
	for _, ch := range agentrules.Diff(sh, was, now) {
		if ch.Key == key {
			out, err := agentrules.Undo(sh, cur, ch)
			return out, true, err
		}
	}
	return nil, true, agentrules.ErrChangedSince
}

// recentValueText is a value in words; ok is false when it doesn't fit on
// a line (the merge rules, instructions).
func recentValueText(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "not set", true
	case string:
		if utf8.RuneCountInString(x) > recentValueMax || strings.ContainsAny(x, "\r\n") {
			return "", false
		}
		return fmt.Sprintf("%q", x), true
	case bool:
		if x {
			return "on", true
		}
		return "off", true
	case int:
		return fmt.Sprint(x), true
	case int64:
		return fmt.Sprint(x), true
	case float64:
		return fmt.Sprintf("%g", x), true
	case levels.AgentRange:
		return fmt.Sprintf("Fewest %d · Most %d", x.Fewest, x.Most), true
	}
	return "", false
}
