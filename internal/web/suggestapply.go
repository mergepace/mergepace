package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// Applying auto suggestions (docs/design/stats/README.md, "Suggestions
// that act", kind 2; #4933). The stats worker asks, after each refresh,
// for a repository's suggestions; for an auto one that held on two ticks
// it asks for the facts stats.Decide needs and, when Decide allows it, for
// the change. The change goes through the same saves the Rules page uses
// (checkLevelChange and commitLevelChangeAs at the repository's level for
// routing.one_at_a_time, saveHeld for routing.first), with the locks and
// "only stricter" checked again at that moment, saved by Mergepace itself.
// What happened names "Mergepace (suggestion <id>)" with the numbers, and a
// row saves what was changed (store.SuggestionApplied), once per
// repository, rule and target (the server turns stats.Worker.AutoApply on
// with stats.AutoApplies).

// Limits of applying.
const (
	// suggestApplyDays is the period the suggestions are read over: the
	// Report's own (statsDays' default).
	suggestApplyDays = 7
	// suggestUndoFor is how long Undo is offered after a change.
	suggestUndoFor = 7 * 24 * time.Hour
)

// firstName is routing.first's name in What happened.
const firstName = "Handed out first"

// SuggestApplyStore is what applying saves (*store.DB).
type SuggestApplyStore interface {
	ClaimSuggestion(ctx context.Context, repo string, key store.SuggestionKey, setting string, now time.Time) (store.SuggestionClaim, bool, error)
	NoteSuggestion(ctx context.Context, c store.SuggestionClaim, before, after any) error
	FinishSuggestion(ctx context.Context, c store.SuggestionClaim, before, after any, changed bool, because string, at, undoUntil time.Time) error
	DropSuggestionClaim(ctx context.Context, c store.SuggestionClaim, keepNote bool) error
	SuggestionsApplied(ctx context.Context, repo string) ([]store.SuggestionApplied, error)
	DropSuggestionApplied(ctx context.Context, repo string, id int64) (bool, error)
	MarkSuggestionNotified(ctx context.Context, repo string, id int64) error
	SeeFirst(ctx context.Context, repo string, list []config.FirstTask, lastSaved time.Time, added *config.FirstTask, now time.Time) (store.FirstSeen, error)
}

// errSuggestNoStore: no database is connected yet.
var errSuggestNoStore = errors.New("the database isn't connected yet")

// SuggestApplier is the stats worker's stats.Applier for this server: db
// gives the database, nil while it isn't connected (then nothing is
// applied).
//
// The same database is what the digest and the status issue read the
// changes made from (appliedRows).
func (s *Server) SuggestApplier(db func() SuggestApplyStore) stats.Applier {
	s.digests.applied.Store(&db)
	return suggestApplier{s: s, db: db}
}

type suggestApplier struct {
	s  *Server
	db func() SuggestApplyStore
}

func (a suggestApplier) store() SuggestApplyStore {
	if a.db == nil {
		return nil
	}
	return a.db()
}

// Suggestions are repo's suggestions over the Report's period, as the
// Report works them out from the saved rows: none while there aren't
// enough data. The worker asks for them first on each of repo's ticks
// (under its refresh lock), so first the notices of changes made whose
// delivery failed are delivered (notifyPending).
func (a suggestApplier) Suggestions(ctx context.Context, repo string, now time.Time) ([]stats.Suggestion, error) {
	a.notifyPending(ctx, repo, now)
	ans, err := a.s.readSeeableStats(ctx, []string{repo}, suggestApplyDays, now)
	if err != nil {
		return nil, err
	}
	return ans.suggested, nil
}

// byHandRead is byHandAt for repo, logging a failed read; ok is false then
// (a person decides).
func (a suggestApplier) byHandRead(ctx context.Context, c *levelCall, repo string, setting levels.Setting) (time.Time, bool) {
	at, err := byHandAt(ctx, c, setting)
	if err != nil {
		a.s.Log.Warn("suggestions: couldn't read who changed a setting", "repo", repo, "err", err)
		return time.Time{}, false
	}
	return at, true
}

// Facts reads what stats.Decide needs about repo's level and the setting t
// changes, fresh. Anything that can't be read gives the zero value (a
// person decides).
func (a suggestApplier) Facts(ctx context.Context, repo string, _ stats.Suggestion, t stats.AutoTarget, now time.Time) stats.ApplyFacts {
	db := a.store()
	if db == nil {
		return stats.ApplyFacts{}
	}
	c, eff, _, ok := a.s.repoLevelRead(ctx, repo)
	if !ok {
		return stats.ApplyFacts{}
	}
	f := stats.ApplyFacts{Read: true}
	f.Apply, _ = eff.Get(levels.SuggestionsApply).Value.(string)
	f.Tried = triedAt(a.s, repo, f.Apply)
	switch t.Setting {
	case stats.TargetOneAtATime:
		f.LockedAbove = a.s.lockedAbove(c, levels.OneAtATime)
		at, ok := a.byHandRead(ctx, c, repo, levels.OneAtATime)
		if !ok {
			return stats.ApplyFacts{}
		}
		f.SetByHand = at
	case stats.TargetFirst:
		// routing.first is the repository's own setting: no level holds
		// or locks it.
		at, err := a.firstByHand(ctx, db, repo, now)
		if err != nil {
			a.s.Log.Warn("suggestions: couldn't read who changed a setting", "repo", repo, "err", err)
			return stats.ApplyFacts{}
		}
		f.SetByHand = at
	case stats.TargetFoldersFirst:
		f.LockedAbove = a.s.lockedAbove(c, levels.FoldersFirst)
		at, ok := a.byHandRead(ctx, c, repo, levels.FoldersFirst)
		if !ok {
			return stats.ApplyFacts{}
		}
		f.SetByHand = at
	default:
		return stats.ApplyFacts{}
	}
	return f
}

// triedAt reports whether apply, suggestions.apply in force for repo, is
// try and the server offers it to repo's organization: then trials
// measure the changes that can be switched by day (stats.Measured).
func triedAt(s *Server, repo, apply string) bool {
	return config.CleanSuggestions(apply) == config.SuggestionsTry && s.Config.TryOffered(ownerOf(repo))
}

// lockedAbove reports whether a level above the call's repository (the
// workspace's value set on it, its organization or the server) locks
// setting, locked or "only stricter": Mergepace never applies a suggestion
// over a lock. A value the workspace set by a setter Mergepace doesn't know
// counts as locked.
func (s *Server) lockedAbove(c *levelCall, setting levels.Setting) bool {
	server, _ := s.serverLevel()
	ch := c.chain.Chain()
	if ch.Repo != nil {
		if w := ch.Repo.Settings[setting].Workspace; w != nil && (w.SetBy != levels.SetByWorkspace || (w.Lock != "" && w.Lock != levels.Open)) {
			return true
		}
	}
	for _, l := range []*levels.Level{&server, ch.Org} {
		if l == nil {
			continue
		}
		if lock := l.Settings[setting].Lock; lock != "" && lock != levels.Open {
			return true
		}
	}
	return false
}

// byHandAt is when a person last changed setting at the call's level (its
// kept history), zero when no one did; Mergepace's own changes don't
// count. An error: the history can't be read.
func byHandAt(ctx context.Context, c *levelCall, setting levels.Setting) (time.Time, error) {
	hs, ok := locksStoreOf(c.db)
	if !ok {
		return time.Time{}, errors.New("this server keeps no history of settings")
	}
	list, err := hs.History(ctx, c.ref, setting)
	if err != nil {
		return time.Time{}, err
	}
	for _, h := range list { // newest first
		if !h.By.IsServer() {
			return h.At, nil
		}
	}
	return time.Time{}, nil
}

// firstByHand is when a person last changed repo's routing.first, zero
// when no one did that is known of. routing.first keeps no history, so it
// is worked out from what is saved:
//   - a task added: its time is config.MaxFirstDays before its end; one
//     Mergepace added for a suggestion (and no one renewed since) doesn't
//     count;
//   - a task taken off: SeeFirst compares the list with the one it saw
//     last (and saves this one), never later than it was.
func (a suggestApplier) firstByHand(ctx context.Context, db SuggestApplyStore, repo string, now time.Time) (time.Time, error) {
	if !a.s.settingsReady() {
		return time.Time{}, errors.New("saved settings are still loading")
	}
	made, err := db.SuggestionsApplied(ctx, repo)
	if err != nil {
		return time.Time{}, err
	}
	a.s.Settings.ReadFresh(repo)
	st := a.s.Settings.For(repo)
	seen, err := db.SeeFirst(ctx, repo, st.First, st.UpdatedAt, nil, now)
	if err != nil {
		return time.Time{}, err
	}
	last := seen.RemovedAt
	for _, f := range st.First {
		added := f.Until.Add(-stats.FirstFor)
		ours := slices.ContainsFunc(seen.Ours, func(o config.FirstTask) bool {
			return strings.EqualFold(o.Ref, f.Ref) && o.Until.Equal(f.Until)
		}) || slices.ContainsFunc(made, func(m store.SuggestionApplied) bool {
			return m.Setting == stats.TargetFirst && m.Changed && strings.EqualFold(m.Target, f.Ref) &&
				m.AppliedAt.Sub(added).Abs() < time.Minute
		})
		if !ours && added.After(last) {
			last = added
		}
	}
	return last, nil
}

// suggestNote is an Apply's claim as its change sees it: what an earlier
// copy noted before it stopped without finishing (prior), and the note
// this copy saves before it saves the setting, so the value Undo needs
// survives a stop or a failed finish (#4987).
type suggestNote struct {
	prior store.SuggestionClaim
	save  func(before, after any) error
	wrote bool
}

// found reports whether an earlier copy's noted change is what is saved
// now (own: the repository's own value): it saved it and stopped before
// finishing. Then before and after are its noted values, and nothing is
// saved again. byUs is whether Mergepace saved the setting last: a person's
// same value set by hand is theirs, never taken as the noted change (Undo
// would put back the noted before and undo it).
func (n *suggestNote) found(own any, byUs bool) (before, after any, ok bool) {
	if n == nil || !n.prior.Noted || !byUs || !sameNoted(n.prior.After, own) {
		return nil, nil, false
	}
	return rawOrNil(n.prior.Before), rawOrNil(n.prior.After), true
}

// note saves before and after as this copy's change, before the setting
// is saved.
func (n *suggestNote) note(before, after any) error {
	if n == nil {
		return nil
	}
	n.wrote = true
	return n.save(before, after)
}

// sameNoted reports whether the noted JSON value (nil: none set) is v.
func sameNoted(noted json.RawMessage, v any) bool {
	if noted == nil {
		noted = json.RawMessage("null")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	var x, y any
	if json.Unmarshal(noted, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// rawOrNil is m as a value to save, nil (none set) when m is.
func rawOrNil(m json.RawMessage) any {
	if m == nil {
		return nil
	}
	return m
}

// Apply makes t's change at repo's level for sg, once: it claims the
// change's row first, so a second server copy makes none, notes the change
// before it saves it, and saves what changed. A failure gives the claim
// back, so the next tick tries again; a copy that takes over a claim left
// unfinished finishes it with the noted values when that change is in
// force.
func (a suggestApplier) Apply(ctx context.Context, repo string, sg stats.Suggestion, t stats.AutoTarget, now time.Time) (bool, error) {
	db := a.store()
	if db == nil {
		return false, errSuggestNoStore
	}
	// The database keeps microseconds: the notice sent now and one sent
	// later from the saved row have the same time, so the same key.
	now = now.UTC().Truncate(time.Microsecond)
	key := store.SuggestionKey{Rule: sg.ID, Target: t.Key()}
	c, ok, err := db.ClaimSuggestion(ctx, repo, key, t.Setting, now)
	if err != nil || !ok {
		return false, err
	}
	n := &suggestNote{prior: c, save: func(before, after any) error { return db.NoteSuggestion(ctx, c, before, after) }}
	name := "Mergepace (suggestion " + sg.ID + ")"
	because := suggestBecause(sg)
	var before, after any
	var changed bool
	switch t.Setting {
	case stats.TargetOneAtATime:
		before, after, changed, err = a.addOneAtATime(ctx, repo, t.Path, name, because, n)
	case stats.TargetFirst:
		before, after, changed, err = a.addFirst(ctx, db, repo, t.Ref, name, because, n, now)
	case stats.TargetFoldersFirst:
		before, after, changed, err = a.turnOnFoldersFirst(ctx, repo, name, because, n)
	default:
		err = errors.New("this suggestion changes no setting Mergepace knows")
	}
	if err != nil {
		// A note is kept: its change may be in force (the save may have
		// gone through), and the next copy checks.
		if derr := db.DropSuggestionClaim(ctx, c, c.Noted || n.wrote); derr != nil {
			a.s.Log.Warn("suggestions: couldn't give a claim back; it is taken again later", "repo", repo, "err", derr)
		}
		return false, err
	}
	row := store.SuggestionApplied{ID: c.ID, Repo: strings.ToLower(strings.TrimSpace(repo)), Rule: sg.ID, Target: key.Target, Setting: t.Setting,
		Changed: changed, Because: a.because(ctx, repo, sg, t), AppliedAt: now, UndoUntil: now.Add(suggestUndoFor)}
	if err := db.FinishSuggestion(ctx, c, before, after, changed, row.Because, row.AppliedAt, row.UndoUntil); err != nil {
		// The note stays: the copy that takes the claim over finishes it.
		return changed, err
	}
	if changed {
		a.s.Log.Info("suggestion applied", "repo", repo, "rule", sg.ID, "setting", t.Setting)
		a.s.notifyRow(ctx, db, row, now)
	}
	return changed, nil
}

// because is the numbers behind sg for its saved row (suggestNumbers);
// under try, a task handed out first adds that no trial measures it.
func (a suggestApplier) because(ctx context.Context, repo string, sg stats.Suggestion, t stats.AutoTarget) string {
	b := suggestNumbers(sg)
	if t.Setting != stats.TargetFirst {
		return b
	}
	if _, eff, _, ok := a.s.repoLevelRead(ctx, repo); ok {
		if apply, _ := eff.Get(levels.SuggestionsApply).Value.(string); triedAt(a.s, repo, apply) {
			b += ". " + stats.NotMeasured
		}
	}
	return b
}

// suggestBecause is the numbers behind sg on What happened's line.
func suggestBecause(sg stats.Suggestion) settingMove {
	parts := make([]string, 0, len(sg.Numbers))
	for _, n := range sg.Numbers {
		parts = append(parts, n.Label+": "+n.Value)
	}
	return settingMove{name: "because " + strings.Join(parts, ", ")}
}

// addOneAtATime adds path to routing.one_at_a_time at repo's level as the
// fold "One pull request at a time" does (saveOneAtATime), as Mergepace:
// read fresh, refused under a lock above or when anything would get looser.
// before and after are the level's own value (nil: none set); changed is
// false when path is in force already. n notes the change before it is
// saved; an earlier copy's noted change found saved is finished as is.
func (a suggestApplier) addOneAtATime(ctx context.Context, repo, path, name string, because settingMove, n *suggestNote) (before, after any, changed bool, err error) {
	s := a.s
	c, res, note, ok := s.oneAtATimeRead(ctx, repo)
	if !ok {
		return nil, nil, false, errors.New(note)
	}
	return s.applyLevelSetting(ctx, repo, name, because, n, c, levels.OneAtATime,
		func() bool { inForce, _ := res.Value.([]string); return slices.Contains(inForce, path) },
		func() (any, error) {
			kept, err := s.oneAtATimeKept(c, res)
			if err != nil {
				return nil, err
			}
			return append(oneAtATimeOwn(c, res, kept), path), nil
		})
}

// turnOnFoldersFirst turns routing.folders_first on at repo's level as the
// Rules page's box does, as Mergepace: read fresh, refused under a lock
// above. before and after are the level's own value (nil: none set);
// changed is false when it is on in force already. n notes the change
// before it is saved; an earlier copy's noted change found saved is
// finished as is.
func (a suggestApplier) turnOnFoldersFirst(ctx context.Context, repo, name string, because settingMove, n *suggestNote) (before, after any, changed bool, err error) {
	s := a.s
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return nil, nil, false, errors.New(note)
	}
	return s.applyLevelSetting(ctx, repo, name, because, n, c, levels.FoldersFirst,
		func() bool { on, _ := eff.Get(levels.FoldersFirst).Value.(bool); return on },
		func() (any, error) { return true, nil })
}

// applyLevelSetting saves one setting's new value at repo's level as
// Mergepace, for the suggestions that change a level's own value: before
// and after are that value (nil: none set), changed is false when
// inForce says the change is in force already. next works out the value to
// save. It is refused under a lock above or when anything would get
// looser. n notes the change before it is saved; an earlier copy's noted
// change found saved is finished as is.
func (s *Server) applyLevelSetting(ctx context.Context, repo, name string, because settingMove, n *suggestNote, c *levelCall, setting levels.Setting, inForce func() bool, next func() (any, error)) (before, after any, changed bool, err error) {
	d, _ := levels.Lookup(setting)
	if e := c.own.Level.Settings[d.Setting]; e.IsSet() {
		before = e.Value
	}
	if n != nil && n.prior.Noted {
		// A history that can't be read counts as a person's save (fail closed).
		if last, lerr := lastSavedByServer(ctx, c, setting); lerr == nil {
			if b, af, ok := n.found(before, last); ok {
				return b, af, true, nil
			}
		}
	}
	if s.lockedAbove(c, setting) {
		return nil, nil, false, errors.New("a level above locks it")
	}
	if inForce() {
		return before, before, false, nil
	}
	value, err := next()
	if err != nil {
		return nil, nil, false, err
	}
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: value, Version: c.own.Version(d.Setting)})
	if p != nil {
		return nil, nil, false, errors.New(p.detail)
	}
	if len(ck.allLooser()) > 0 {
		return nil, nil, false, errors.New("the change would let more through: " + strings.Join(ck.allLooser(), " "))
	}
	if err := n.note(before, value); err != nil {
		return nil, nil, false, err
	}
	if p, _ := s.commitLevelChangeAs(ctx, asServer, name, c, d, ck, because); p != nil {
		return nil, nil, false, errors.New(p.detail)
	}
	s.afterSettings(repo)
	return before, value, true, nil
}

// addFirst hands ref out first at repo for config.MaxFirstDays as the fold
// "Handed out first" does (saveFirst), as Mergepace. before and after are
// the saved list; changed is false when ref already goes first that long.
// n notes the change before it is saved (an earlier copy's noted change
// found saved is finished as is), and the list saved is what SeeFirst sees
// next, with ref as Mergepace's. A list changed meanwhile saves nothing:
// the next tick tries again.
func (a suggestApplier) addFirst(ctx context.Context, db SuggestApplyStore, repo, ref, name string, because settingMove, n *suggestNote, now time.Time) (before, after any, changed bool, err error) {
	s := a.s
	if !s.settingsReady() {
		return nil, nil, false, errors.New("saved settings are still loading")
	}
	now = now.UTC()
	s.Settings.ReadFresh(repo)
	was := slices.Clone(s.Settings.For(repo).First)
	if b, af, ok := n.found(was, s.Settings.For(repo).UpdatedBy == name); ok {
		a.seeFirstAdded(ctx, db, repo, ref, af, now)
		return b, af, true, nil
	}
	next, _, more := firstAdded(config.ActiveFirst(was, now), ref, now)
	if !more {
		return was, was, false, nil
	}
	if err := config.FirstError(next, now); err != nil {
		return nil, nil, false, err
	}
	if err := n.note(was, next); err != nil {
		return nil, nil, false, err
	}
	var moved bool
	_, _, err = s.saveHeld(ctx, asServer, repo, func(cur *settings.Settings) {
		if moved = !sameJSON(cur.First, was); moved {
			return
		}
		cur.First = next
		cur.UpdatedBy, cur.UpdatedAt = name, now
	})
	switch {
	case err != nil:
		return nil, nil, false, err
	case moved:
		return nil, nil, false, errors.New("the tasks handed out first changed meanwhile")
	}
	s.addSettingChanged(repo, name, []settingMove{{name: firstName, was: firstWords(config.ActiveFirst(was, now)), now: firstWords(next)}, because}, false)
	s.afterSettings(repo)
	a.seeFirstAdded(ctx, db, repo, ref, next, now)
	return was, next, true, nil
}

// seeFirstAdded tells SeeFirst that ref in list (the list saved) is
// Mergepace's. When that fails, only the tasks that ended and were dropped
// count as taken off by hand (firstByHand, fail closed): ref itself still
// matches the suggestion's saved row once the change is finished.
func (a suggestApplier) seeFirstAdded(ctx context.Context, db SuggestApplyStore, repo, ref string, list any, now time.Time) {
	var l []config.FirstTask
	switch v := list.(type) {
	case []config.FirstTask:
		l = v
	case json.RawMessage:
		if json.Unmarshal(v, &l) != nil {
			return
		}
	}
	if i := slices.IndexFunc(l, func(f config.FirstTask) bool { return strings.EqualFold(f.Ref, ref) }); i >= 0 {
		if _, err := db.SeeFirst(ctx, repo, l, time.Time{}, &l[i], now); err != nil {
			a.s.Log.Warn("suggestions: couldn't save the tasks handed out first as Mergepace saved them", "repo", repo, "err", err)
		}
	}
}

// lastSavedByServer reports whether Mergepace itself made setting's latest
// change at the call's level (its kept history, newest first).
func lastSavedByServer(ctx context.Context, c *levelCall, setting levels.Setting) (bool, error) {
	hs, ok := locksStoreOf(c.db)
	if !ok {
		return false, errors.New("this server keeps no history of settings")
	}
	list, err := hs.History(ctx, c.ref, setting)
	if err != nil || len(list) == 0 {
		return false, err
	}
	return list[0].By.IsServer(), nil
}

// firstWords is a routing.first list in words: its tasks, or none.
func firstWords(list []config.FirstTask) string {
	if len(list) == 0 {
		return "none"
	}
	refs := make([]string, len(list))
	for i, f := range list {
		refs[i] = f.Ref
	}
	return strings.Join(refs, ", ")
}

// notifyPending delivers repo's notices whose delivery failed
// (Server.notifyPending), while a database is connected.
func (a suggestApplier) notifyPending(ctx context.Context, repo string, now time.Time) {
	if db := a.store(); db != nil {
		a.s.notifyPending(ctx, db, repo, now)
	}
}

// What an applied change says, for the notice, the digest and the status
// issue (stats design, "Suggestions that act", kind 2).

// suggestWords is what Mergepace did for t, in plain words after
// "Mergepace", and what that does once made.
func suggestWords(t stats.AutoTarget) (did, does string) {
	switch t.Setting {
	case stats.TargetOneAtATime:
		return "added " + t.Path + " to “One pull request at a time”", "only one pull request at a time changes " + t.Path + "."
	case stats.TargetFirst:
		d := strconv.Itoa(config.MaxFirstDays)
		return "handed out " + t.Ref + " first for " + d + " days", "it handed out " + t.Ref + " first for " + d + " days."
	case stats.TargetFoldersFirst:
		return "turned on “Folders with nothing open first”", "tasks in folders with nothing open are handed out first."
	}
	return "", ""
}

// suggestDid is what Mergepace did for t, in plain words after "Mergepace".
func suggestDid(t stats.AutoTarget) string {
	did, _ := suggestWords(t)
	return did
}

// suggestNumbers is the numbers behind sg, after "because": its labelled
// numbers except the file or task itself, which "did" names. Waits on a
// task are one short line, not a list of every task waiting.
func suggestNumbers(sg stats.Suggestion) string {
	if sg.ID == stats.SuggestWaitsOnTask {
		return strconv.Itoa(len(sg.Numbers)) + " tasks waited on it for " + stats.Duration(sg.TimeInvolved) + " in total"
	}
	var parts []string
	for _, n := range sg.Numbers {
		if n.Label != "File" {
			parts = append(parts, n.Label+": "+n.Value)
		}
	}
	return strings.Join(parts, ", ")
}

// targetOf is the change a saved row made, as stats.Target makes it.
func targetOf(r store.SuggestionApplied) stats.AutoTarget {
	t := stats.AutoTarget{Setting: r.Setting}
	switch r.Setting {
	case stats.TargetOneAtATime:
		t.Path = r.Target
	case stats.TargetFoldersFirst: // no file or task
	default:
		t.Ref = r.Target
	}
	return t
}

// notifyRow gives the admins of r's repository the notice that its change
// was made, built from the saved row, so it says what the digest's and the
// status issue's lines say (appliedText), and saves it delivered: one per
// row (the claim makes the change once, however many copies run, and the
// notice's key holds the row's time). While away mode is on it is held,
// which counts as delivered: the digest says it. A failure leaves the row
// not notified, and the next tick delivers it (notifyPending).
func (s *Server) notifyRow(ctx context.Context, db SuggestApplyStore, r store.SuggestionApplied, now time.Time) {
	if s.Notify == nil {
		return // no notifications yet: delivered once they are, within Undo's window
	}
	d, ok := notify.SuggestionApplied(r.Repo, r.Rule, r.Target, suggestDid(targetOf(r)), r.Because, r.AppliedAt, s.notifyLinks())
	if ok {
		if _, err := notify.Deliver(ctx, s.Notify, d, s.notifyRecipients(), now); err != nil {
			s.notifyErr("delivering", err)
			return
		}
	}
	// A row no notice can be made of (a setting Mergepace doesn't know)
	// is marked too, so it isn't tried on every tick.
	if err := db.MarkSuggestionNotified(ctx, r.Repo, r.ID); err != nil {
		s.Log.Warn("suggestions: couldn't save that a notice was delivered; the next tick tries it again", "repo", r.Repo, "err", err)
	}
}

// notifyPending delivers the notices of repo's changes made whose delivery
// failed (notifyRow), once each. A change whose Undo window is over gets
// none: the digest has said it by then, and the notice's Undo would lead
// nowhere. Only Mergepace's own database is read.
func (s *Server) notifyPending(ctx context.Context, db SuggestApplyStore, repo string, now time.Time) {
	if s.Notify == nil {
		return
	}
	rows, err := db.SuggestionsApplied(ctx, repo)
	if err != nil {
		s.Log.Warn("suggestions: couldn't read the changes made", "repo", repo, "err", err)
		return
	}
	for _, r := range rows {
		if r.Changed && !r.Notified && r.UndoUntil.After(now) {
			s.notifyRow(ctx, db, r, now)
		}
	}
}

// appliedRows are the changes Mergepace made at repo that changed
// something, newest first, from the saved rows (nil while no database is
// connected or it can't be read: then no line is shown, never a wrong one).
func (s *Server) appliedRows(ctx context.Context, repo string) []store.SuggestionApplied {
	db := s.applyStore()
	if db == nil {
		return nil
	}
	rows, err := db.SuggestionsApplied(ctx, repo)
	if err != nil {
		s.Log.Warn("suggestions: couldn't read the changes made", "repo", repo, "err", err)
		return nil
	}
	return slices.DeleteFunc(rows, func(r store.SuggestionApplied) bool { return !r.Changed })
}

// appliedText is one made change as a line: what Mergepace did, and why.
func appliedText(r store.SuggestionApplied) string {
	did := suggestDid(targetOf(r))
	if did == "" {
		return ""
	}
	text := "Mergepace " + did
	if r.Because != "" {
		text += " because " + r.Because
	}
	return notify.CleanText(text, 300) + "."
}

// appliedLines are the changes made in [since, until) as the digest's lines
// "Mergepace did": each with Undo on the Report while its window is open.
func (s *Server) appliedLines(ctx context.Context, repo string, since, until, now time.Time) []digest.Line {
	var out []digest.Line
	for _, r := range s.appliedRows(ctx, repo) {
		if r.AppliedAt.Before(since) || !r.AppliedAt.Before(until) {
			continue
		}
		text := appliedText(r)
		if text == "" {
			continue
		}
		l := digest.Line{Text: text}
		if r.UndoUntil.After(now) {
			l.Link = s.mergepaceLink(weekrows.At(repoPath(repo), 0, "applied"))
		}
		out = append(out, l)
	}
	return out
}

// appliedWaiting are the status issue's lines for the changes whose Undo
// window is open: word for word the same until the window ends, so the
// issue is written when one appears and when it ends.
func (s *Server) appliedWaiting(ctx context.Context, repo string, now time.Time) []waitingLine {
	var out []waitingLine
	for _, r := range s.appliedRows(ctx, repo) {
		if !r.UndoUntil.After(now) {
			continue
		}
		if text := appliedText(r); text != "" {
			out = append(out, waitingLine{Text: text + " Undo it on the Report.", Link: s.mergepaceLink(weekrows.At(repoPath(repo), 0, "applied"))})
		}
	}
	return out
}

// ---- Shown afterwards, and Undo (#4935) -------------------------------------
//
// docs/design/stats/README.md, "Suggestions that act", kind 2: a change
// Mergepace made shows on the Report as "Mergepace did this on [date]:
// [what it did]. Undo" for 7 days (suggestUndoFor), and after that its
// suggestion as done. An auto suggestion shows as auto only where Mergepace
// would make it (stats.Decide: suggestions.apply auto, no lock above, no
// change by hand in the last 30 days); otherwise as ask. Undo, by anyone
// who may change the setting at the repository's level (the Rules page's
// check, mayEdit), restores the value as the person, which records
// setting_changed by them, and drops the saved row: the change by hand,
// kept in the setting's history, is what keeps the rule from being applied
// there again for 30 days (stats.WhySetByHand).

// Words of Undo.
const (
	msgUndoOnlyAdmins = "Only the repository's admins can undo this change. Ask one of them to press Undo on this Report."
	msgUndoGone       = "There is nothing to undo here any more: the change was undone already, or its 7 days are over. To change the setting now, open Merging or Agents."
	msgUndoNoStore    = "Nothing was undone: the database isn't connected just now. Try again in a minute."
	msgUndoFailed     = "Nothing was undone: Mergepace couldn't save just now. Try again in a minute."
	msgUndone         = "Undone: the setting is back as it was, and Mergepace won't make this change here again for 30 days."
)

// applyStore is the database applying saves to, nil while none is
// connected.
func (s *Server) applyStore() SuggestApplyStore {
	f := s.digests.applied.Load()
	if f == nil || *f == nil {
		return nil
	}
	return (*f)()
}

// suggestShown is how one repository's suggestions show on its pages now.
type suggestShown struct {
	// window are the changes made whose Undo is still offered, newest
	// first.
	window []store.SuggestionApplied
	// inWindow are the indexes of the suggestions one of them stands for:
	// the Report shows the change instead.
	inWindow map[int]bool
}

// shownAt sets the kind each of a's suggestions shows at repo (a has one
// repository): an auto one whose change was made is auto while its Undo is
// offered and done after it ("Mergepace does this: …"); one not made yet
// is auto only where Mergepace would make it, else ask (fail closed: facts
// that can't be read give ask).
func (s *Server) shownAt(ctx context.Context, repo string, a *statsAnswer, now time.Time) suggestShown {
	out := suggestShown{inWindow: map[int]bool{}}
	db := s.applyStore()
	var rows []store.SuggestionApplied
	if db != nil {
		var err error
		if rows, err = db.SuggestionsApplied(ctx, repo); err != nil {
			s.Log.Warn("suggestions: couldn't read the changes made", "repo", repo, "err", err)
			rows = nil
		}
	}
	for _, r := range rows {
		if r.Changed && r.UndoUntil.After(now) {
			out.window = append(out.window, r)
		}
	}
	ap := suggestApplier{s: s, db: s.applyStore}
	for i := range a.Suggestions {
		if i >= len(a.suggested) {
			break
		}
		sg := a.suggested[i]
		if sg.ShownKind() != stats.KindAuto {
			continue
		}
		t, ok := stats.Target(sg)
		if !ok {
			a.Suggestions[i].Kind = string(stats.KindAsk)
			continue
		}
		j := slices.IndexFunc(rows, func(r store.SuggestionApplied) bool {
			return r.Rule == sg.ID && strings.EqualFold(r.Target, t.Key())
		})
		switch {
		case j >= 0 && rows[j].Changed && rows[j].UndoUntil.After(now):
			out.inWindow[i] = true
		case j >= 0:
			// Made (or in force already) and no longer undone here.
			a.Suggestions[i].Kind = string(stats.KindDone)
			if d := suggestDoes(t); d != "" {
				a.Suggestions[i].Sentence = "Mergepace does this: " + d
			}
		default:
			_, why := stats.Decide(sg, nil, ap.Facts(ctx, repo, sg, t, now), now)
			if why != stats.WhyNotHeldTwice && why != stats.WhyTried {
				a.Suggestions[i].Kind = string(stats.KindAsk)
			}
			if why == stats.WhyTried {
				a.Suggestions[i].Sentence = triedSentence(a.Suggestions[i].Sentence)
			}
		}
	}
	return out
}

// turnsBackOn ends the sentence of a suggestion Mergepace would make at once.
const turnsBackOn = " Mergepace turns that back on."

// triedSentence is sentence for a suggestion that a trial tries first
// (stats.WhyTried): it says so, instead of that Mergepace makes the change
// itself (#960).
func triedSentence(sentence string) string {
	return strings.TrimSuffix(sentence, turnsBackOn) + " " + stats.WhyTried
}

// suggestDoes is what t's change does once made, in plain words.
func suggestDoes(t stats.AutoTarget) string {
	_, does := suggestWords(t)
	return does
}

// undoSuggestion is the Report's Undo (POST, a form field id: the saved
// change). Only someone who may change the repository's settings may; the
// change must still be in its 7 days.
func (s *Server) undoSuggestion(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	if ok, problem := s.mayEdit(ctx, r, repo); !ok {
		if problem != "" {
			http.Error(w, problem, http.StatusServiceUnavailable)
			return
		}
		http.Error(w, msgUndoOnlyAdmins, http.StatusForbidden)
		return
	}
	db := s.applyStore()
	if db == nil {
		w.Header().Set("Retry-After", "60")
		http.Error(w, msgUndoNoStore, http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, msgUndoGone, http.StatusConflict)
		return
	}
	rows, err := db.SuggestionsApplied(ctx, repo)
	if err != nil {
		s.Log.Warn("suggestions: couldn't read the changes made", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		http.Error(w, msgUndoNoStore, http.StatusServiceUnavailable)
		return
	}
	now := s.Now()
	i := slices.IndexFunc(rows, func(x store.SuggestionApplied) bool { return x.ID == id })
	if i < 0 || !rows[i].Changed || !rows[i].UndoUntil.After(now) {
		http.Error(w, msgUndoGone, http.StatusConflict)
		return
	}
	row := rows[i]
	var code int
	var problem string
	switch row.Setting {
	case stats.TargetOneAtATime:
		code, problem = s.undoOneAtATime(ctx, r, repo, row)
	case stats.TargetFirst:
		code, problem = s.undoFirst(ctx, r, repo, row, now)
	case stats.TargetFoldersFirst:
		code, problem = s.undoFoldersFirst(ctx, r, repo, row)
	default:
		code, problem = http.StatusConflict, msgUndoGone
	}
	if problem != "" {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		http.Error(w, problem, code)
		return
	}
	// The setting is back first, then the row goes: a row that can't be
	// dropped offers Undo again, which then changes nothing.
	if _, err := db.DropSuggestionApplied(ctx, repo, id); err != nil {
		s.Log.Warn("suggestions: couldn't save that a change was undone", "repo", repo, "err", err)
	}
	s.Log.Info("suggestion undone", "repo", repo, "by", s.user(r), "rule", row.Rule, "setting", row.Setting)
	days := ""
	if d, ok := statsDays(r.PostFormValue("days")); ok && r.PostFormValue("days") != "" {
		days = "days=" + strconv.Itoa(d) + "&"
	}
	http.Redirect(w, r, repoPath(repo)+"/report?"+days+"undone=1&open="+weekrows.Learned+"#learned", http.StatusSeeOther)
}

// undoOneAtATime takes row's file off routing.one_at_a_time at repo's
// level as the person on r: the value before Mergepace's change when the
// list is still as Mergepace left it, else the list without the file. A
// file a level above keeps can't be taken off here. code and problem say
// why nothing was undone ("" when it was, or nothing needed undoing).
func (s *Server) undoOneAtATime(ctx context.Context, r *http.Request, repo string, row store.SuggestionApplied) (code int, problem string) {
	if !s.settingsReady() {
		return http.StatusServiceUnavailable, "Nothing was undone: saved settings are still loading. Try again in a minute."
	}
	c, res, note, ok := s.oneAtATimeRead(ctx, repo)
	if !ok {
		return http.StatusServiceUnavailable, "Nothing was undone. " + note
	}
	d, _ := levels.Lookup(levels.OneAtATime)
	path := row.Target
	if inForce, _ := res.Value.([]string); !slices.Contains(inForce, path) {
		return 0, "" // taken off already
	}
	kept, err := s.oneAtATimeKept(c, res)
	if err != nil {
		return http.StatusServiceUnavailable, "Nothing was undone: Mergepace can't read the settings above this repository just now. Try again in a minute."
	}
	if at, ok := kept[path]; ok {
		return http.StatusConflict, "Nothing was undone: " + heldPlace(at) + " keeps " + path + " on the list, so it can't be removed here."
	}
	return s.undoLevelSetting(ctx, r, repo, c, d, row,
		func(raw json.RawMessage) (any, bool) {
			var before []string
			return before, json.Unmarshal(raw, &before) == nil && !slices.Contains(before, path)
		},
		func() any {
			next := slices.DeleteFunc(oneAtATimeOwn(c, res, kept), func(p string) bool { return p == path })
			if next == nil {
				next = []string{}
			}
			return next
		})
}

// undoFirst stops handing row's task out first at repo as the person on
// r: back to the time it had before Mergepace renewed it when that hasn't
// ended, else off the list.
func (s *Server) undoFirst(ctx context.Context, r *http.Request, repo string, row store.SuggestionApplied, now time.Time) (code int, problem string) {
	if !s.settingsReady() {
		return http.StatusServiceUnavailable, "Nothing was undone: saved settings are still loading. Try again in a minute."
	}
	now = now.UTC()
	var before []config.FirstTask
	_ = json.Unmarshal(row.Before, &before) // unreadable: none to go back to
	_, _, err := s.updateHeld(ctx, s.heldByOf(r), repo, func(cur *settings.Settings) {
		// What ended is dropped with this change, as on Rules; only this
		// task changes otherwise.
		list := slices.DeleteFunc(slices.Clone(cur.First), func(f config.FirstTask) bool { return !f.Until.After(now) })
		i := slices.IndexFunc(list, func(f config.FirstTask) bool { return strings.EqualFold(f.Ref, row.Target) })
		if i < 0 {
			return // not handed out first any more
		}
		if j := slices.IndexFunc(before, func(f config.FirstTask) bool { return strings.EqualFold(f.Ref, row.Target) }); j >= 0 &&
			before[j].Until.After(now) && before[j].Until.Before(list[i].Until) {
			list[i].Until = before[j].Until
		} else {
			list = slices.Delete(list, i, i+1)
		}
		cur.First = list
		cur.UpdatedBy, cur.UpdatedAt = s.user(r), now
	})
	if err != nil {
		if code, msg, held := heldRefused(err, http.StatusServiceUnavailable); held {
			return code, strings.Replace(msg, "Nothing was saved", "Nothing was undone", 1)
		}
		s.Log.Warn("suggestions: couldn't undo a change", "repo", repo, "err", err)
		return http.StatusServiceUnavailable, msgUndoFailed
	}
	s.afterSettings(repo)
	return 0, ""
}

// undoFoldersFirst turns routing.folders_first back as row's change found
// it, as the person on r: the value the level had before Mergepace's change
// (or none, so the level above's value applies again) when it is still as
// Mergepace left it, else off at this level, which is what the person
// undoing the change asks for. A level above that keeps it on can't be
// turned off here. code and problem say why nothing was undone ("" when it
// was, or nothing needed undoing).
func (s *Server) undoFoldersFirst(ctx context.Context, r *http.Request, repo string, row store.SuggestionApplied) (code int, problem string) {
	if !s.settingsReady() {
		return http.StatusServiceUnavailable, "Nothing was undone: saved settings are still loading. Try again in a minute."
	}
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return http.StatusServiceUnavailable, "Nothing was undone. " + note
	}
	d, _ := levels.Lookup(levels.FoldersFirst)
	if on, _ := eff.Get(levels.FoldersFirst).Value.(bool); !on {
		return 0, "" // off already
	}
	return s.undoLevelSetting(ctx, r, repo, c, d, row,
		func(raw json.RawMessage) (any, bool) {
			var before bool
			return before, json.Unmarshal(raw, &before) == nil
		},
		func() any { return false })
}

// undoLevelSetting puts one setting back at repo's level as the person on
// r, for the suggestions that changed a level's own value: when the level
// is still as Mergepace left it (row.After), the value it had before (none:
// the level above applies again; restore reads it from row.Before, false
// when it can't be used), else fallback's value. code and problem say why
// nothing was undone ("" when it was).
func (s *Server) undoLevelSetting(ctx context.Context, r *http.Request, repo string, c *levelCall, d levels.Def, row store.SuggestionApplied, restore func(json.RawMessage) (any, bool), fallback func() any) (code int, problem string) {
	change := store.Change{Setting: d.Setting, Version: c.own.Version(d.Setting)}
	var own any
	if e := c.own.Level.Settings[d.Setting]; e.IsSet() {
		own = e.Value
	}
	untouched := sameNoted(row.After, own)
	before, restorable := any(nil), false
	if untouched && row.Before != nil {
		before, restorable = restore(row.Before)
	}
	switch {
	case untouched && row.Before == nil:
		change.Op = store.UseParent // the level set none before
	case restorable:
		change.Op, change.Value = store.SetValue, before
	default:
		change.Op, change.Value = store.SetValue, fallback()
	}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p != nil {
		return p.code, "Nothing was undone: " + p.detail
	}
	if p, _ := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		return p.code, "Nothing was undone: " + p.detail
	}
	s.afterSettings(repo)
	return 0, ""
}
