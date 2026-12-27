package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Saving the settings levels hold (#2810) --------------------------------
//
// Every page save of a setting levels hold (levels.Defs) writes the
// repository's level through LevelsStore.Save, in one transaction during the
// request, with the versions the page was shown with (heldField), before
// "Saved" shows (docs/design/projects/README.md, "Saving"). While the switch
// is off (levelsOn) the save also keeps repo_settings in step, so decisions,
// which still read repo_settings, change exactly as before. Settings levels
// don't hold (pauses, launchers, the start budget and the rest) are saved
// to repo_settings alone, as before. Without a database there are no levels:
// saves work as before.

// heldField is the form field a page sends with a save: the versions of its
// repository level's settings it was shown with (heldVersions). A save
// without it (a caller of the address itself) checks against the versions it
// reads at its start.
const heldField = "lv"

// heldSaveWait bounds the reads and the write of one save at levels.
const heldSaveWait = 10 * time.Second

// heldSaveError is a save refused at levels before anything was saved: code
// is its status, msg what to do (shown after "Nothing was saved: ").
type heldSaveError struct {
	code int
	msg  string
	// final: saving again won't help (a lock above, a value a level can't
	// take), unlike a newer version or a database that didn't answer.
	final bool
}

func (e *heldSaveError) Error() string { return e.msg }

// errAgentSave is a save sent with a token rather than a person's web
// sign-in: refused, nothing saved.
var errAgentSave = &heldSaveError{http.StatusForbidden, msgAgentsCantChangeSettings, true}

// heldUnreadable is the save refused while the repository or its levels
// can't be read: nothing is saved rather than one place only.
var heldUnreadable = &heldSaveError{http.StatusServiceUnavailable,
	"Mergepace can't read this repository's settings just now, so nothing was changed. Try again in a minute.", false}

// heldRefused is err as a page shows a refused save, with its status:
// a refusal at levels after "Nothing was saved: " (ok true), anything else
// as it is, with code.
func heldRefused(err error, code int) (int, string, bool) {
	var held *heldSaveError
	if errors.As(err, &held) {
		return held.code, "Nothing was saved: " + held.msg, true
	}
	return code, err.Error(), false
}

// heldVersions is l's versions as a page sends them back: "agents:3,mode:1"
// in name order, "-" for a level with no saved setting.
func heldVersions(l *store.StoredLevel) string {
	if l == nil || len(l.Versions) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(l.Versions))
	for name, v := range l.Versions {
		parts = append(parts, string(name)+":"+strconv.FormatInt(v, 10))
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// parseHeldVersions reads heldVersions' text. ok is false when it can't be
// read.
func parseHeldVersions(text string) (map[levels.Setting]int64, bool) {
	out := map[levels.Setting]int64{}
	if text == "-" {
		return out, true
	}
	if text == "" || len(text) > 4096 {
		return nil, false
	}
	for _, part := range strings.Split(text, ",") {
		name, num, ok := strings.Cut(part, ":")
		v, err := strconv.ParseInt(num, 10, 64)
		if !ok || name == "" || err != nil || v < 0 {
			return nil, false
		}
		if _, dup := out[levels.Setting(name)]; dup {
			return nil, false
		}
		out[levels.Setting(name)] = v
	}
	return out, true
}

// levelsStore is the database settings at levels are kept in, or nil
// without one (or while it isn't connected).
func (s *Server) levelsStore() LevelsStore {
	if s.LevelsDB == nil {
		return nil
	}
	db := s.LevelsDB()
	if v := reflect.ValueOf(db); db == nil || v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return s.keptChainsOf(db)
}

// keptChainsOf is db with given-up saved rows put at their repositories'
// levels (keptChains).
func (s *Server) keptChainsOf(db LevelsStore) LevelsStore {
	if k, ok := db.(keptChains); ok {
		return k
	}
	base := s.Config
	if s.Settings != nil {
		base = s.Settings.Base
	}
	return keptChains{LevelsStore: db, base: base}
}

// heldShown is the versions of repo's level a page's forms send back with a
// save (heldField): "" without a database, or while they can't be read (the
// save then reads them itself).
func (s *Server) heldShown(ctx context.Context, repo string) string {
	db := s.levelsStore()
	if db == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return ""
	}
	chain, err := db.ReadChain(ctx, r)
	if err != nil {
		return ""
	}
	return heldVersions(chain.Repo)
}

// heldBy is who saves, and the versions their page was shown with
// (heldField as posted; "" when not sent).
type heldBy struct {
	login    string
	id       int64
	versions string
	// server: a change Mergepace makes on its own (asServer), recorded as
	// the server (store.ServerWho), never as a person.
	server bool
	// agent: the request carried a token (agentCall), not a person's web
	// sign-in: updateHeld refuses it, whatever the route.
	agent bool
	// reset: the save is resetHeld's: a value put back to the server's
	// follows the level above again, rather than being a pick of it.
	reset bool
}

// asServer is who saves a change Mergepace makes on its own, such as a new
// repository's Watch only and Small preset: only ever stricter than what it
// replaces.
var asServer = heldBy{server: true}

// heldByOf is the person saving with r, and the versions r sent.
func (s *Server) heldByOf(r *http.Request) heldBy {
	login, id := s.userID(r)
	return heldBy{login: login, id: id, versions: r.PostFormValue(heldField), agent: agentCall(r)}
}

// who is by as levels record a change: the account's ID and login, or
// "someone on the pages" on a server without sign-in.
func (by heldBy) who() store.Who {
	if by.server {
		return store.ServerWho
	}
	w := store.Who{Login: pagePauseBy(by.login)}
	if by.id != 0 {
		w.ID = strconv.FormatInt(by.id, 10)
	}
	return w
}

// updateHeld is s.Settings.Update for a save by a person that may change
// settings levels hold. With a database it first works out what edit
// changes at the repository's level, and refuses (nothing saved) when a
// level above locks one of them, when a level above lets it only get
// stricter and the new value isn't, when the page was shown an older
// version of one (a *heldSaveError with the conflict's sentence), while the
// repository or its levels can't be read, or while its saved settings are
// still being moved to levels (errStillMoving). Then it writes the level in
// one transaction, and repo_settings after it; if repo_settings refuses the
// save, or changed meanwhile, the level is put back. edit may run more than
// once: it sets its outputs afresh each time.
//
// Until this copy reads levels (levelsOn), edit works on the saved row and
// the row keeps every change, so decisions, which read it, change as
// before. From then on edit works on the row with the settings levels hold
// taken from the level (levels.Overlay), and the row keeps only the
// settings levels don't hold: its copies of the others stay as they were at
// the copy (docs/design/projects/README.md, "Moving today's settings
// across"). before and after are then the settings as the level gives them.
//
// A save that changed something adds one What happened line naming who and
// before → after (settingSaved, #3128); one that changed nothing adds none.
func (s *Server) updateHeld(ctx context.Context, by heldBy, repo string, edit func(*settings.Settings)) (before, after settings.Settings, err error) {
	before, after, err = s.saveHeld(ctx, by, repo, edit)
	if err == nil {
		s.settingSaved(repo, by, before, after)
	}
	return before, after, err
}

// readHeldChain reads the levels for a save. Where a given-up row can't be
// used it reads them without it and returns why (kept): the settings levels
// hold are then read-only, the others are saved as usual. An error is already
// logged.
func readHeldChain(ctx context.Context, log *slog.Logger, db LevelsStore, repo string, r store.Repository) (store.StoredChain, *keptError, error) {
	chain, err := db.ReadChain(ctx, r)
	var kept *keptError
	if errors.As(err, &kept) {
		if k, ok := db.(keptChains); ok {
			chain, err = k.LevelsStore.ReadChain(ctx, r)
			if err == nil && chain.Kept == nil {
				err = kept // copied meanwhile: read again
			}
		}
	}
	if err != nil {
		log.Warn("levels: couldn't read the repository's settings, so a save waits", "repo", repo, "err", err)
	}
	return chain, kept, err
}

// saveHeld is updateHeld's save, adding no event.
func (s *Server) saveHeld(ctx context.Context, by heldBy, repo string, edit func(*settings.Settings)) (before, after settings.Settings, err error) {
	if by.agent {
		// Only people on the web pages change settings (settingsUI); this
		// holds for any route that reaches here.
		return settings.Settings{}, settings.Settings{}, errAgentSave
	}
	db := s.levelsStore()
	if db == nil {
		return s.Settings.Update(repo, edit)
	}
	none := settings.Settings{}
	// The saved row now (nothing is saved).
	var row settings.Settings
	if _, _, err := s.Settings.Update(repo, func(st *settings.Settings) { row = *st }); err != nil {
		return none, none, err
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	on := s.levelsOn(ctx)
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		s.Log.Warn("levels: couldn't read the repository from the code host, so a save waits", "repo", repo, "err", err)
		return none, none, heldUnreadable
	}
	chain, kept, err := readHeldChain(ctx, s.Log, db, repo, r)
	if err != nil {
		return none, none, heldUnreadable
	}
	ensureRepoLevel(&chain.Repo, r)
	ref, lvl := chain.Repo.Level.Ref, chain.Repo.Level
	base := s.Settings.Base
	server, _ := s.serverLevel()
	var followed map[levels.Setting]any
	above := ""
	if on {
		// None while the levels above can't be used: heldAllowed then
		// refuses every change of a setting levels hold.
		followed, _ = levels.Followed(chain.Chain(), server)
		above = modeAbove(chain, server)
	}
	// shown is the row as the save starts from it: with the settings
	// levels hold as the pages show them once this copy reads levels (the
	// level's, else the workspace's), and the mode in force when a level
	// above decides it, so a pick is checked against what the page showed.
	shown := func(st settings.Settings) settings.Settings {
		if !on {
			return st
		}
		st = levels.Overlay(st, levels.Over(lvl, followed), base)
		if above != "" {
			st.Mode = above
		}
		return st
	}
	cur := shown(row)
	planned := cur
	edit(&planned)
	changes, was, err := heldChanges(ref, cur.Clean(), planned.Clean(), base, chain.Repo)
	if err != nil {
		return none, none, err
	}
	if on {
		changes = onlyOwnChanges(changes, was, planned, lvl, followed, base, by.reset)
		changes = checklistChange(changes, was, planned, lvl)
	}
	if len(changes) > 0 {
		moving, err := s.levelsMoving(ctx, repo)
		switch {
		case err != nil:
			s.Log.Warn("levels: couldn't read whether the repository's settings are still being moved, so a save waits", "repo", repo, "err", err)
			return none, none, heldUnreadable
		case moving:
			return none, none, errStillMoving
		case chain.Kept != nil && kept != nil:
			return none, none, &heldSaveError{http.StatusConflict, "This repository's settings can't be changed yet: " + kept.why, true}
		case chain.Kept != nil:
			return none, none, errGivenUpReadOnly
		}
		if on {
			// The row's checks of what levels hold, which the row's own
			// save no longer sees: the labels in force together.
			if err := planned.Clean().ValidateOver(cur.Clean(), base); err != nil {
				return none, none, err
			}
		}
		versions := chain.Repo.Versions
		if by.versions != "" {
			v, ok := parseHeldVersions(by.versions)
			if !ok {
				return none, none, &heldSaveError{http.StatusConflict, (&store.ConflictError{}).Error(), false}
			}
			versions = v
		}
		for i := range changes {
			changes[i].Version = versions[changes[i].Setting]
		}
		if err := heldAllowed(chain, server, changes); err != nil {
			return none, none, err
		}
		if _, err := heldSave(ctx, db, r, ref, by, changes); err != nil {
			return none, none, heldSaveErr(s, repo, err)
		}
		s.LevelsChanged()
	}
	if on {
		planned = heldAfter(planned, lvl, changes, followed, base)
	}
	if on && sameSaved(levels.KeepHeld(planned, row).Clean(), row.Clean()) {
		// Nothing the row keeps changed: no row is written (one written
		// now would stop a repository with none following the server).
		return cur, planned, nil
	}
	// repo_settings: every change while decisions still read it, only the
	// settings levels don't hold once they read levels; only over the row
	// the change was worked out on.
	var moved bool
	var movedAt time.Time
	before, after, err = s.Settings.Update(repo, func(st *settings.Settings) {
		moved = false
		if !sameSaved(*st, row) {
			moved, movedAt = true, st.UpdatedAt
			return
		}
		if !on {
			edit(st)
			return
		}
		e := shown(*st)
		edit(&e)
		*st = levels.KeepHeld(e, *st)
	})
	if err == nil && moved {
		err = &heldSaveError{http.StatusConflict, (&store.ConflictError{ChangedAt: movedAt}).Error(), false}
	}
	if err != nil && len(changes) > 0 {
		s.putHeldBack(repo, db, ref, by, changes, was)
	}
	if on && err == nil {
		before, after = levels.KeepHeld(before, cur), levels.KeepHeld(after, planned)
	}
	return before, after, err
}

// onlyOwnChanges is changes with a reset's taken away or the picked values
// kept, the ones that follow already dropped, and was (what a refused save
// puts back) given the level's own values, never the workspace's as its own.
func onlyOwnChanges(changes []store.Change, was levels.Level, planned settings.Settings, lvl levels.Level, followed map[levels.Setting]any, base config.Config, reset bool) []store.Change {
	if reset {
		changes = resetChanges(changes, lvl)
	} else {
		keepPicked(changes, planned, base, followed)
	}
	changes = slices.DeleteFunc(changes, func(c store.Change) bool {
		_, ok := followed[c.Setting]
		return ok && c.Op == store.UseParent && !lvl.Settings[c.Setting].IsSet() // it follows already
	})
	for x := range followed {
		if e := lvl.Settings[x]; e.IsSet() {
			was.Settings[x] = e
		} else {
			delete(was.Settings, x)
		}
	}
	return changes
}

// checklistChange is changes with the pull request checklist's worked out from
// the level's own value. Comparing with the server's, as the others are, can't
// tell a value equal to it from none: a repository couldn't keep a line on that
// its workspace turns off, or stop doing so.
func checklistChange(changes []store.Change, was levels.Level, planned settings.Settings, lvl levels.Level) []store.Change {
	d, _ := levels.Lookup(levels.PRChecklist)
	changes = slices.DeleteFunc(changes, func(c store.Change) bool { return c.Setting == d.Setting })
	own := lvl.Settings[d.Setting]
	if own.IsSet() {
		was.Settings[d.Setting] = own
	} else {
		delete(was.Settings, d.Setting)
	}
	if planned.PRChecklist == nil || planned.PRChecklist.IsZero() {
		if own.IsSet() {
			changes = append(changes, followAgain(d))
		}
		return changes
	}
	if next := planned.PRChecklist.Clean(); !own.IsSet() || !sameJSON(own.Value, next) {
		changes = append(changes, store.Change{Setting: d.Setting, Op: store.SetValue, Value: next, Summary: d.Name + ": changed for this repository."})
	}
	return changes
}

// resetSettings are the followed settings resetHeld clears.
var resetSettings = []levels.Setting{levels.Label, levels.Agents, levels.AimHours, levels.ClaimMinutes, levels.Instructions,
	levels.Planner, levels.Improver, levels.Ideas, levels.QA, levels.QAURL, levels.StartBudget, levels.ReviewParallel}

// resetChanges is changes, a reset's, with every value of resetSettings that
// lvl sets taken away: one equal to the server's own too, which comparing
// values can't tell from one not set.
func resetChanges(changes []store.Change, lvl levels.Level) []store.Change {
	out := slices.DeleteFunc(changes, func(c store.Change) bool { return slices.Contains(resetSettings, c.Setting) })
	for _, x := range resetSettings {
		if lvl.Settings[x].IsSet() {
			d, _ := levels.Lookup(x)
			out = append(out, followAgain(d))
		}
	}
	return out
}

// resetHeld is the Settings form's reset ("Use the server's settings") of
// the settings levels hold that the page shows: each back to the server's
// value, which at the repository's level is "use the level above's". The
// merge rules, agent detection and the mode are kept, as the reset keeps
// them in the saved row.
func resetHeld(repo string, base config.Config) func(*settings.Settings) {
	return func(st *settings.Settings) {
		d := settings.From(repo, base)
		st.Label, st.MinAgents, st.MaxAgents, st.TargetMergeHours, st.ClaimMinutes = d.Label, d.MinAgents, d.MaxAgents, d.TargetMergeHours, d.ClaimMinutes
		st.Instructions, st.Planner, st.Improver, st.Ideas, st.RiskyFoundOff = d.Instructions, d.Planner, d.Improver, d.Ideas, d.RiskyFoundOff
		st.QA, st.QAURL = d.QA, d.QAURL
		st.DailyStarts, st.ReviewParallel = d.DailyStarts, d.ReviewParallel
	}
}

// repoServerSaver saves a change Mergepace makes on its own at a
// repository's level noting its owner and name
// (store.DB.SaveRepoAsServer), so a lock above lists it.
type repoServerSaver interface {
	SaveRepoAsServer(ctx context.Context, repo store.Repository, changes []store.Change) (int64, error)
}

// heldSave saves changes at ref, repository r's level, for by: as the
// server for a change Mergepace makes on its own, else as the person. When
// the store notes them, the save notes r's owner and name on the rows it
// writes (SaveRepo, SaveRepoAsServer), so an organization's lock preview
// lists the repository even when it is in no project (#3010).
//
// No change here may let the helper see the text of errors from the app
// (appErrorsTextIn): these saves (the Settings page's row, copies and
// put-backs, Mergepace's own) never offer it, and none of them asks
// whether who saves is an organization admin, so it is refused (#577).
func heldSave(ctx context.Context, db LevelsStore, r store.Repository, ref levels.Ref, by heldBy, changes []store.Change) (int64, error) {
	if err := appErrorsTextIn(changes); err != nil {
		return 0, err
	}
	if r.Host != "" && r.OwnerID != "" && r.RepoID != "" && ref.Kind == levels.Repo && strings.EqualFold(ref.ID, store.RepoKey(r.Host, r.RepoID)) {
		inner := db
		if k, ok := inner.(keptChains); ok {
			inner = k.LevelsStore
		}
		if rs, ok := inner.(repoServerSaver); ok && by.server {
			return rs.SaveRepoAsServer(ctx, r, changes)
		}
		if rs, ok := inner.(repoSaver); ok && !by.server {
			return rs.SaveRepo(ctx, r, by.who(), changes)
		}
	}
	if by.server {
		return db.SaveAsServer(ctx, ref, changes)
	}
	return db.Save(ctx, ref, by.who(), changes)
}

// sameSaved reports whether a and b are the same saved settings, apart from
// the repository's IDs (filled in by a save meanwhile).
func sameSaved(a, b settings.Settings) bool {
	a.Host, a.RepoID, b.Host, b.RepoID = "", "", "", ""
	return reflect.DeepEqual(a, b)
}

// heldChanges is what saving next over cur changes at the repository's
// level (ref): a value for each setting levels hold whose value at the level
// (levels.Copy) differs, or "use the level above's" for one the level no
// longer sets. was is cur's level, to put back. When cur can't be copied
// (a value saved before that a level can't use), the stored level stands in.
func heldChanges(ref levels.Ref, cur, next settings.Settings, base config.Config, stored *store.StoredLevel) ([]store.Change, levels.Level, error) {
	now, err := levels.Copy(ref, next, base)
	if err != nil {
		return nil, levels.Level{}, &heldSaveError{http.StatusUnprocessableEntity, err.Error(), true}
	}
	was, err := levels.Copy(ref, cur, base)
	if err != nil {
		was = stored.Level
	}
	var out []store.Change
	for _, d := range levels.Defs() {
		w, wok := was.Settings[d.Setting]
		n, nok := now.Settings[d.Setting]
		wok, nok = wok && w.IsSet(), nok && n.IsSet()
		if wok == nok && (!wok || sameJSON(w.Value, n.Value)) {
			continue
		}
		if nok {
			out = append(out, store.Change{Setting: d.Setting, Op: store.SetValue, Value: n.Value,
				Summary: d.Name + ": changed for this repository."})
		} else {
			out = append(out, followAgain(d))
		}
	}
	return out, was, nil
}

// modeAbove is the mode in force when it comes from the repository's
// workspace, "" when it is the repository's own or the server's,
// or can't be worked out (heldAllowed then refuses the save).
func modeAbove(chain store.StoredChain, server levels.Level) string {
	eff, err := levels.Resolve(chain.Chain(), server)
	if err != nil || !modeSetAbove(eff) {
		return ""
	}
	mode, _ := eff.Get(levels.Mode).Value.(string)
	return mode
}

// heldAfter is planned as it is in force once changes are saved at lvl: a
// setting that follows the workspace again has the workspace's value, not
// the server's, so What happened names the right one.
func heldAfter(planned settings.Settings, lvl levels.Level, changes []store.Change, followed map[levels.Setting]any, base config.Config) settings.Settings {
	next := levels.Over(lvl, nil) // its own copy
	for _, c := range changes {
		e := next.Settings[c.Setting]
		if e.Value = nil; c.Op == store.SetValue {
			e.Value = c.Value
		}
		next.Settings[c.Setting] = e
	}
	after := levels.Overlay(planned, levels.Over(next, followed), base)
	after.Mode, after.Merge, after.MergeFollows = planned.Mode, planned.Merge, planned.MergeFollows
	return after
}

// keepPicked turns each "use the level above's" in changes that would put
// another value in force (followed, the workspace's) into the value picked:
// heldChanges gives it for a value equal to the server's own, which without
// a workspace's value comes to the same. An emptied text still follows.
func keepPicked(changes []store.Change, planned settings.Settings, base config.Config, followed map[levels.Setting]any) {
	for i, c := range changes {
		over, ok := followed[c.Setting]
		if !ok || c.Op != store.UseParent {
			continue
		}
		v, ok := levels.Picked(c.Setting, planned, base)
		if !ok || sameJSON(v, over) {
			continue
		}
		d, _ := levels.Lookup(c.Setting)
		changes[i] = store.Change{Setting: c.Setting, Op: store.SetValue, Value: v,
			Summary: d.Name + ": changed for this repository."}
	}
}

// followAgain is the change that takes the repository's own value of d away.
func followAgain(d levels.Def) store.Change {
	return store.Change{Setting: d.Setting, Op: store.UseParent, Summary: d.Name + ": this repository now follows the level above."}
}

// sameJSON reports whether a and b are saved the same (as levels compare
// them: as JSON).
func sameJSON(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(x) == string(y)
}

// heldAllowed refuses changes a level above doesn't allow: a value set
// where a level above locks the setting, or set looser than a level above's
// "only stricter" lets it be. "Use the level above's value" is always
// allowed: it never gets looser than a lock. So is pausing starts (Starting
// agents paused on), whatever is locked above: pausing is never blocked, a
// lock only stops un-pausing (projects design). Settings that can't be
// resolved refuse too (fail closed).
func heldAllowed(chain store.StoredChain, server levels.Level, changes []store.Change) error {
	trial := chain.Chain()
	own := levels.Level{Ref: trial.Repo.Ref, Settings: map[levels.Setting]levels.Entry{}}
	for k, v := range trial.Repo.Settings {
		own.Settings[k] = v
	}
	// Only the values this save sets are checked: one saved before stays
	// as it is.
	set := levels.Level{Ref: own.Ref, Settings: map[levels.Setting]levels.Entry{}}
	for _, c := range changes {
		e := own.Settings[c.Setting]
		if c.Op == store.UseParent {
			e.Value = nil
		} else {
			e.Value = c.Value
			set.Settings[c.Setting] = levels.Entry{Value: c.Value}
		}
		own.Settings[c.Setting] = e
	}
	if err := set.Validate(); err != nil {
		return &heldSaveError{http.StatusUnprocessableEntity, err.Error(), true}
	}
	trial.Repo = &own
	eff, err := levels.Resolve(trial, server)
	if err != nil {
		return &heldSaveError{http.StatusServiceUnavailable, "the settings above this repository can't be used just now (" + err.Error() + ")", false}
	}
	for _, c := range changes {
		if c.Op != store.SetValue {
			continue
		}
		if on, _ := c.Value.(bool); on && c.Setting == levels.StartsPaused {
			continue // pausing is never blocked
		}
		d, _ := levels.Lookup(c.Setting)
		res := eff.Get(c.Setting)
		if res.LockedBy != nil && res.LockedBy.Kind != levels.Repo && keptBelowLock(c.Setting) {
			// Rules for agents and references: removing or keeping them
			// under the lock is allowed, adding or changing one isn't.
			if err := levels.BelowLock(chain.Chain(), server, own.Ref, c.Setting, chain.Repo.Level.Settings[c.Setting].Value, c.Value); err != nil {
				return &heldSaveError{http.StatusConflict, err.Error(), true}
			}
			continue
		}
		if res.LockedBy != nil && res.LockedBy.Kind != levels.Repo {
			return &heldSaveError{http.StatusConflict, heldLockedText(d, *res.LockedBy), true}
		}
		if len(res.Floors) > 0 && res.From.Kind == levels.Repo && c.Setting == levels.RiskyFoundOff {
			// Only an entry this save newly turns off is checked against
			// the floor: turning one back on is stricter, and one turned
			// off before the floor was set stays as it is (the floor
			// already treats it as risky in force).
			if newlyOffRefused(chain.Repo.Level.Settings[c.Setting].Value, c.Value, res.Value) {
				f := res.Floors[len(res.Floors)-1].Level
				return &heldSaveError{http.StatusConflict, fmt.Sprintf("This repository may only make %s stricter (from %s): %s. Pick a stricter value.",
					strings.ToLower(d.Name), heldPlace(f), d.StricterWay), true}
			}
			continue
		}
		if len(res.Floors) > 0 && res.From.Kind == levels.Repo && heldClamped(c.Setting) && !sameJSON(res.Value, c.Value) {
			f := res.Floors[len(res.Floors)-1].Level
			return &heldSaveError{http.StatusConflict, fmt.Sprintf("This repository may only make %s stricter (from %s): %s. Pick a stricter value.",
				strings.ToLower(d.Name), heldPlace(f), d.StricterWay), true}
		}
	}
	return nil
}

// newlyOffRefused reports whether a save of the found entries turned off
// from was to next turns off an entry the floor doesn't allow: one in next
// but not in was, missing from allowed (next as the floor lets it be).
// Lists compare case folded, as the levels do. A list that can't be read
// refuses (fail closed): was as none, so every entry counts as new; next
// or allowed, as refused outright.
func newlyOffRefused(was, next, allowed any) bool {
	w, _ := foundOffList(was)
	n, nok := foundOffList(next)
	a, aok := foundOffList(allowed)
	if !nok || !aok {
		return true
	}
	in := func(list []string, p string) bool {
		return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(p)) })
	}
	for _, p := range n {
		if !in(w, p) && !in(a, p) {
			return true
		}
	}
	return false
}

// foundOffList is v, a risky_found_off value, as a list: nil reads as
// none; ok is false for anything else that isn't a list of text.
func foundOffList(v any) ([]string, bool) {
	switch l := v.(type) {
	case nil:
		return nil, true
	case []string:
		return l, true
	case []any:
		out := make([]string, 0, len(l))
		for _, x := range l {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// heldClamped reports whether a "stricter" floor changes a looser value of s
// in force (the lowest number, the stricter choice, the accounts in both
// lists), so a value that comes out different was looser than the floor.
// The merge rules (each set decided apart), risky files, agent detection and
// one pull request at a time (added to the floor's) never are: the floor
// applies on top of them.
func heldClamped(s levels.Setting) bool {
	switch s {
	case levels.Merge, levels.RiskyFiles, levels.AgentDetection, levels.OneAtATime:
		return false
	}
	return true
}

// heldLockedText is the save check's sentence for d locked by lock, a
// level above the repository.
func heldLockedText(d levels.Def, lock levels.Ref) string {
	return fmt.Sprintf("%s is locked by %s, so this repository can't change it. %s", d.Name, heldPlace(lock), heldUnlocker(lock))
}

// heldPlace names a level as the screens do.
func heldPlace(r levels.Ref) string {
	switch r.Kind {
	case levels.Server:
		return "this server"
	case levels.Org:
		return "the workspace"
	case levels.Group:
		return "group " + r.Name
	}
	return "this repository"
}

// heldUnlocker says who can unlock at r.
func heldUnlocker(r levels.Ref) string {
	switch r.Kind {
	case levels.Server:
		return levelServerNote
	case levels.Org:
		return levelWorkspaceNote
	}
	return levelWorkspaceNote
}

// heldSaveErr is a refused Save as the page says it: a newer version with
// the conflict's sentence, anything else as "try again".
func heldSaveErr(s *Server, repo string, err error) error {
	if p := appErrorsProblem(err); p != nil {
		return &heldSaveError{p.code, p.detail, true}
	}
	var c *store.ConflictError
	if errors.As(err, &c) {
		return &heldSaveError{http.StatusConflict, c.Error(), false}
	}
	s.Log.Warn("levels: couldn't save the repository's settings", "repo", repo, "err", err)
	return &heldSaveError{http.StatusServiceUnavailable, "Mergepace couldn't save this repository's settings just now, so nothing was changed. Try again in a minute.", false}
}

// putHeldBack writes was's values back over changes, after repo_settings
// refused the save the level already took: the level then says what is in
// force again. A setting changed again since (its value isn't the one this
// save wrote) is left as it is. A failure is logged and is false; the level holds the
// refused values until the next save, and nothing reads them while the
// switch is off.
func (s *Server) putHeldBack(repo string, db LevelsStore, ref levels.Ref, by heldBy, changes []store.Change, was levels.Level) bool {
	ctx, cancel := context.WithTimeout(context.Background(), pageWait(heldSaveWait))
	defer cancel()
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	var chain store.StoredChain
	if err == nil {
		chain, err = db.ReadChain(ctx, r)
	}
	if err == nil && chain.Repo == nil {
		chain.Repo = &store.StoredLevel{}
	}
	if err == nil {
		back := make([]store.Change, 0, len(changes))
		for _, c := range changes {
			e := chain.Repo.Level.Settings[c.Setting]
			mine := c.Op == store.SetValue && e.IsSet() && sameJSON(e.Value, c.Value) || c.Op == store.UseParent && !e.IsSet()
			if !mine {
				continue // changed again since
			}
			b := store.Change{Setting: c.Setting, Op: store.UseParent, Version: chain.Repo.Version(c.Setting),
				Summary: "Put back: the save before was refused."}
			if e, ok := was.Settings[c.Setting]; ok && e.IsSet() {
				b.Op, b.Value = store.SetValue, e.Value
			}
			back = append(back, b)
		}
		if len(back) == 0 {
			return true
		}
		_, err = heldSave(ctx, db, r, ref, by, back)
	}
	if err != nil {
		s.Log.Warn("levels: couldn't put the repository's level back after a refused save", "repo", repo, "err", err)
		return false
	}
	s.LevelsChanged()
	return true
}
