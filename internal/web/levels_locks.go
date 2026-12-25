package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"net/http"
	"slices"
	"strings"
)

// Locks and restores of a setting at one level (the settings API, see levels.go).

// ---- Locks and restores (#216) ----

// Sentences of locks and restores.
const (
	levelLockBodyText     = `Send JSON: {"lock": "open", "locked" or "stricter", "versions": […]}. Take versions from the preview (POST …/lock/preview with the same lock), so a change made since isn't missed.`
	levelPreviewMovedText = "Something changed since this preview. Here is the new one."
	levelRepoLockText     = "A repository has no levels below it, so it has nothing to lock. Lock this setting at its project or organization."
	levelRestoreBodyText  = `Send JSON: {"version": …}: the setting's version now (version, from GET on the same address). Restoring it again with the version it then has undoes the restore.`
)

// levelLockBody is the body of a lock's preview and of the lock: the lock
// asked for and, for the lock, the versions the preview used.
type levelLockBody struct {
	Lock     string        `json:"lock"`
	Versions []lockVersion `json:"versions"`
}

// lockVersion is the version of the setting at one level a preview read.
type lockVersion struct {
	Level   string `json:"level"`
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

// lockPreviewOut is a lock's confirmation: its lines (levels.LockPreview),
// the levels below that set their own value, and the versions it used.
type lockPreviewOut struct {
	Setting string      `json:"setting"`
	Name    string      `json:"name"`
	Level   levelRefOut `json:"level"`
	// Lock is the lock now; To the lock asked for.
	Lock   string   `json:"lock"`
	To     string   `json:"to"`
	Lines  []string `json:"lines"`
	Looser bool     `json:"looser"`
	// Below are the lower levels that set their own value (at most
	// store.MaxBelow), More how many more.
	Below    []levelRefOut `json:"below"`
	More     int           `json:"more"`
	Versions []lockVersion `json:"versions"`
	// Blocked, for a person whose only role here is a grant, is why they
	// can't make this change ("" when they can): it would make a level
	// below looser, Mergepace can't tell, or it needs the code host role.
	Blocked string `json:"blocked,omitempty"`
}

// lockPlan is a lock change worked out: its preview, the value it copies
// to the level (nil when the level sets its own or none is needed), the
// value the lock holds (the level's own or the one copied; nil when none)
// and the levels below that set their own value.
type lockPlan struct {
	to      levels.Lock
	copy    any
	value   any
	below   store.Below
	preview lockPreviewOut
}

// levelLocksStore is what locks and restores read beyond a chain
// (store.DB).
type levelLocksStore interface {
	LevelsBelow(ctx context.Context, level levels.Ref, s levels.Setting) (store.Below, error)
	History(ctx context.Context, level levels.Ref, s levels.Setting) ([]store.HistoryEntry, error)
}

// locksStoreOf is db's levelLocksStore (under keptChains), if it has one.
func locksStoreOf(db LevelsStore) (levelLocksStore, bool) {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	l, ok := db.(levelLocksStore)
	return l, ok
}

// readLockBody reads a lock's body; versions are needed for the lock
// itself, not for its preview.
func readLockBody(w http.ResponseWriter, r *http.Request, needVersions bool) (levelLockBody, bool) {
	var body levelLockBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, levelBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || (needVersions && body.Versions == nil) {
		writeProblem(w, http.StatusBadRequest, levelLockBodyText, nil)
		return body, false
	}
	return body, true
}

// ownLock is the lock at the call's level ("open" when it has none).
func ownLock(c *levelCall, s levels.Setting) levels.Lock {
	if l := c.own.Level.Settings[s].Lock; l != "" {
		return l
	}
	return levels.Open
}

// chainTo is the call's chain down to its own level, without the levels
// below it.
func chainTo(c *levelCall) levels.Chain {
	ch := c.chain.Chain()
	switch c.ref.Kind {
	case levels.Org:
		ch.Project, ch.Repo = nil, nil
	case levels.Project:
		ch.Repo = nil
	}
	return ch
}

// valueAt is the value at level kind k in chain (the server's for
// levels.Server), as that level saved it: before floors.
func valueAt(ch levels.Chain, server levels.Level, k levels.Kind, s levels.Setting) any {
	var l *levels.Level
	switch k {
	case levels.Server:
		l = &server
	case levels.Org:
		l = ch.Org
	case levels.Project:
		l = ch.Project
	case levels.Repo:
		l = ch.Repo
	}
	if l == nil {
		return nil
	}
	return l.Settings[s].Value
}

// planLock works out changing d's lock at the call's level to to: refused
// at a repository, for "only stricter" on a setting without a stricter
// direction, and under a lock from above; a level that doesn't set the
// value copies the one in force there before floors (for risky files the
// nearest set list, not one with a floor's patterns added), so nothing
// changes at the moment of locking. Then the preview, from the levels
// below that set their own value.
func (s *Server) planLock(ctx context.Context, c *levelCall, d levels.Def, to string) (lockPlan, *levelProblem) {
	plan := lockPlan{to: levels.Lock(to)}
	switch plan.to {
	case levels.Open, levels.Locked, levels.Stricter:
	default:
		return plan, &levelProblem{code: http.StatusBadRequest, detail: levelLockBodyText}
	}
	if c.ref.Kind != levels.Org && c.ref.Kind != levels.Project {
		return plan, &levelProblem{code: http.StatusUnprocessableEntity, detail: levelRepoLockText}
	}
	if plan.to == levels.Stricter && !d.CanBeStricter() {
		return plan, &levelProblem{code: http.StatusUnprocessableEntity,
			detail: d.Name + " has no stricter direction, so lower levels can either change it or not: lock it, or leave it open."}
	}
	ldb, ok := locksStoreOf(c.db)
	if !ok {
		return plan, &levelProblem{code: http.StatusServiceUnavailable, detail: levelsNoDBText}
	}
	server, _ := s.serverLevel()
	ch := chainTo(c)
	eff, err := levels.Resolve(ch, server)
	if err != nil {
		return plan, &levelProblem{code: http.StatusServiceUnavailable,
			detail: "The settings above " + levelThis(c.ref.Kind) + " can't be used just now (" + err.Error() + "), so nothing was changed."}
	}
	res := eff.Get(d.Setting)
	if l := res.LockedBy; l != nil && levelRank(l.Kind) < levelRank(c.ref.Kind) {
		return plan, &levelProblem{code: http.StatusConflict,
			detail: fmt.Sprintf("%s is locked by %s, so %s can't lock or unlock it. %s", d.Name, heldPlace(*l), levelThis(c.ref.Kind), heldUnlocker(*l)),
			ext:    map[string]any{"locked_by": lockedByOf(l)}}
	}
	own := c.own.Level.Settings[d.Setting]
	value := own.Value
	if !own.IsSet() && res.Set {
		value = valueAt(ch, server, res.From.Kind, d.Setting)
	}
	if !own.IsSet() && plan.to != levels.Open {
		if value == nil {
			return plan, &levelProblem{code: http.StatusUnprocessableEntity,
				detail: d.Name + " isn't set anywhere yet, so there's no value to lock. Set it here first, then lock it."}
		}
		plan.copy = value
	}
	below, err := ldb.LevelsBelow(ctx, c.ref, d.Setting)
	if err != nil {
		s.Log.Warn("settings API: couldn't read the levels below", "level", c.ref.Kind, "setting", d.Setting, "err", err)
		return plan, &levelProblem{code: http.StatusServiceUnavailable, detail: levelReadFailedText}
	}
	plan.value, plan.below = value, below
	was := ownLock(c, d.Setting)
	change := levels.LockChange{Setting: d.Setting, At: c.ref, Was: was, Now: plan.to, Value: value, More: below.More}
	out := lockPreviewOut{Setting: string(d.Setting), Name: d.Name, Level: levelRefOf(c.ref), Lock: string(was), To: to,
		Below: []levelRefOut{}, More: below.More,
		Versions: []lockVersion{{Level: string(c.ref.Kind), ID: c.ref.ID, Version: c.own.Version(d.Setting)}}}
	if v, ok := fromVersion(c, res.From, d.Setting); ok {
		// The value copied (or shown) comes from a level above: a change
		// there since the preview is refused as one here is (#3010).
		out.Versions = append(out.Versions, v)
	}
	for _, b := range below.Values {
		change.Below = append(change.Below, levels.Held{Level: b.Level, Value: b.Value, Unusable: b.Unreadable})
		out.Below = append(out.Below, levelRefOf(b.Level))
		out.Versions = append(out.Versions, lockVersion{Level: string(b.Level.Kind), ID: b.Level.ID, Version: b.Version})
	}
	p := levels.LockPreview(change)
	out.Lines, out.Looser = p.Lines, p.Looser
	plan.preview = out
	return plan, nil
}

// fromVersion is the version of s at from, the level whose value is in
// force at the call's level, when that is an organization or project above
// it in the call's chain; not for the level itself (already in the
// preview's versions) or the server's (set in its file, with no version).
func fromVersion(c *levelCall, from levels.Ref, s levels.Setting) (lockVersion, bool) {
	if levelRank(from.Kind) >= levelRank(c.ref.Kind) {
		return lockVersion{}, false
	}
	var l *store.StoredLevel
	switch from.Kind {
	case levels.Org:
		l = c.chain.Org
	case levels.Project:
		l = c.chain.Project
	}
	if l == nil {
		return lockVersion{}, false
	}
	return lockVersion{Level: string(from.Kind), ID: from.ID, Version: l.Version(s)}, true
}

// sameVersions reports whether a lock was sent with exactly the versions
// its preview reads now.
func sameVersions(sent, now []lockVersion) bool {
	if len(sent) != len(now) {
		return false
	}
	want := make(map[lockVersion]bool, len(now))
	for _, v := range now {
		want[lockVersion{Level: v.Level, ID: strings.ToLower(v.ID), Version: v.Version}] = true
	}
	for _, v := range sent {
		k := lockVersion{Level: v.Level, ID: strings.ToLower(v.ID), Version: v.Version}
		if !want[k] {
			return false
		}
		delete(want, k)
	}
	return len(want) == 0
}

// apiLevelLockPreview is POST /api/v1/levels/settings/{setting}/lock/preview?…
// with {"lock": …}: the confirmation's lines and the versions they used,
// changing nothing. Only for people who may change the level, as the lock
// question is; for an Admin by grant, blocked says why they can't save it.
func (s *Server) apiLevelLockPreview(w http.ResponseWriter, r *http.Request, c *levelCall) {
	d, ok := settingOf(w, r)
	if !ok {
		return
	}
	body, ok := readLockBody(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	grant, ok := s.mayChangeSettings(ctx, w, r, c)
	if !ok {
		return
	}
	plan, p := s.planLock(ctx, c, d, body.Lock)
	if p != nil {
		writeProblem(w, p.code, p.detail, p.ext)
		return
	}
	if grant {
		if p := s.grantLockCheck(c, d, plan); p != nil {
			plan.preview.Blocked = p.detail
			plan.preview.Looser = true
		}
	}
	writeJSON(w, http.StatusOK, plan.preview)
}

// apiLevelLock is PUT /api/v1/levels/settings/{setting}/lock?… with
// {"lock": …, "versions": […]}: changes the lock, refused when any version
// its preview used has moved (the answer carries the new preview). Locking
// a setting the level doesn't set copies the value in force there in the
// same save. Values below are kept, never deleted. The save writes history
// and an audit entry with the preview's lines, and queues rechecks.
func (s *Server) apiLevelLock(w http.ResponseWriter, r *http.Request, c *levelCall) {
	d, ok := settingOf(w, r)
	if !ok {
		return
	}
	body, ok := readLockBody(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	grant, ok := s.mayChangeSettings(ctx, w, r, c)
	if !ok {
		return
	}
	plan, p := s.planLock(ctx, c, d, body.Lock)
	if p == nil && grant {
		p = s.grantLockCheck(c, d, plan)
	}
	if p != nil {
		writeProblem(w, p.code, p.detail, p.ext)
		return
	}
	if !sameVersions(body.Versions, plan.preview.Versions) {
		writeProblem(w, http.StatusConflict, levelPreviewMovedText, map[string]any{"preview": plan.preview})
		return
	}
	change := store.Change{Setting: d.Setting, Op: store.SetLock, Lock: plan.to, Value: plan.copy, Version: c.own.Version(d.Setting),
		Summary: strings.Join(append([]string{lockSummary(c.ref, d, plan.to)}, plan.preview.Lines...), " ")}
	login, id := s.userID(r)
	if _, err := s.saveAt(ctx, c, heldBy{login: login, id: id}.who(), []store.Change{change}); err != nil {
		if p := appErrorsProblem(err); p != nil {
			writeProblem(w, p.code, p.detail, nil)
			return
		}
		var conflict *store.ConflictError
		if errors.As(err, &conflict) {
			// Changed since the versions were compared: the next preview
			// shows it.
			writeProblem(w, http.StatusConflict, levelPreviewMovedText, nil)
			return
		}
		s.Log.Warn("settings API: couldn't save the lock", "level", c.ref.Kind, "setting", d.Setting, "err", err)
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, levelSaveFailedText, nil)
		return
	}
	s.LevelsChanged()
	again, ok := s.reread(ctx, r, c)
	out := levelSettingOut{Setting: string(d.Setting), Name: d.Name, Level: levelRefOf(c.ref)}
	if ok {
		if o, err := s.settingOut(again, d); err == nil {
			out = o
		}
	}
	out.Message = lockDone(plan.to)
	writeJSON(w, http.StatusOK, out)
}

// lockSummary is a lock change's first words in history and the audit
// log; the preview's lines follow.
func lockSummary(at levels.Ref, d levels.Def, to levels.Lock) string {
	switch to {
	case levels.Locked:
		return d.Name + ": locked by " + levelName(at) + "."
	case levels.Stricter:
		return d.Name + ": lower levels may only make it stricter (" + levelName(at) + ")."
	}
	return d.Name + ": unlocked by " + levelName(at) + "."
}

// lockDone is a lock change's answer.
func lockDone(to levels.Lock) string {
	switch to {
	case levels.Locked:
		return "Locked. Values set below are kept; they apply again if you unlock."
	case levels.Stricter:
		return "Saved. Lower levels can now only make it stricter."
	}
	return "Unlocked. Values set below apply again."
}

// apiLevelRestore is PUT /api/v1/levels/settings/{setting}/restore?… with
// {"version": …}: "Restore the previous version": the setting's value at
// the level goes back to what it was before the change that made version
// (the version now; any other is refused as changed). The restore is a
// change like any other, checked as a PUT of that value; restoring again
// with the version it made undoes it ("Undo the restore"). A change that
// was to the lock isn't restored here: the lock question changes it, with
// its confirmation. Only for people who may change the level, asked before
// anything of its history is read.
func (s *Server) apiLevelRestore(w http.ResponseWriter, r *http.Request, c *levelCall) {
	d, ok := settingOf(w, r)
	if !ok {
		return
	}
	var body struct {
		Version *int64 `json:"version"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, levelBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Version == nil {
		writeProblem(w, http.StatusBadRequest, levelRestoreBodyText, nil)
		return
	}
	// Refused first, as a lock is: someone who may not change the level
	// learns nothing of its history (#4358).
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	grant, ok := s.mayChangeSettings(ctx, w, r, c)
	if !ok {
		return
	}
	change, p := s.planRestore(ctx, c, d, *body.Version)
	if p != nil {
		if p.code == http.StatusServiceUnavailable && p.detail == levelReadFailedText {
			w.Header().Set("Retry-After", "60")
		}
		writeProblem(w, p.code, p.detail, p.ext)
		return
	}
	s.changeLevelAllowed(ctx, w, r, c, d, change, "Restored the previous version.", grant)
}

// planRestore is the restore both the API and the Rules page's Undo make
// (one function, so they never differ): the change that puts the value
// saved before version back at the call's level, or why it can't be. It
// saves nothing; checkLevelChange and saveLevelChange do the rest.
func (s *Server) planRestore(ctx context.Context, c *levelCall, d levels.Def, version int64) (store.Change, *levelProblem) {
	if version != c.own.Version(d.Setting) {
		return store.Change{}, &levelProblem{code: http.StatusConflict, detail: (&store.ConflictError{}).Error()}
	}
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
		return store.Change{}, &levelProblem{code: http.StatusNotFound, detail: d.Name + " has no earlier version here to restore."}
	}
	h := list[i]
	before := h.LockBefore
	if before == "" {
		before = levels.Open
	}
	if before != ownLock(c, d.Setting) {
		return store.Change{}, &levelProblem{code: http.StatusConflict, detail: d.Name + " was last changed here by its lock. Answer the lock question again instead of restoring."}
	}
	if mergeCarriesOwn(h.ValueBefore) {
		// Checked as a PUT of the same value is (apiLevelSet), #3010.
		return store.Change{}, &levelProblem{code: http.StatusUnprocessableEntity, detail: levelMergeOwnText}
	}
	change := store.Change{Setting: d.Setting, Op: store.SetValue, Value: h.ValueBefore, Version: version,
		Summary: d.Name + ": restored the version before for " + levelName(c.ref) + "."}
	if h.ValueBefore == nil {
		change.Op = store.UseParent
	}
	return change, nil
}
