package web

import (
	"context"
	"errors"
	"github.com/mergepace/mergepace/internal/safe"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// recordPending keeps add, settings saved stricter in repo's row by by,
// for its level to get before any decision reads it again (flushPending):
// while its level can't be read, or its save failed. They are kept in the
// database too (levelPendingStore), so a restart or another server copy
// still brings them to the level (#2837); while the database can't take
// them they are kept in this copy's memory only, as the row's own save
// then waits for the database too. When the repository has settings
// waiting already, the stricter of both is kept. It reports false when too
// many are kept already: the caller then says the save didn't reach the
// level. The mark is what dropPending takes back if the save fails.
func (s *Server) recordPending(ctx context.Context, repo string, by heldBy, add pendingHeld) (pendingMark, bool) {
	k := strings.ToLower(repo)
	by.versions = "" // read again when it is saved
	add.by, add.seq = by, 0
	s.levels.mu.Lock()
	prev, had := s.levels.pending[k]
	full := !had && len(s.levels.pending) >= levelsCacheMax
	s.levels.mu.Unlock()
	if full {
		return pendingMark{}, false
	}
	// The row gets everything this copy keeps for the repository, not only
	// add: a value kept here only (an earlier add the database couldn't
	// take) would otherwise be lost when the row replaces it.
	send := add
	if had {
		send = prev.merge(add)
		send.seq, send.local = 0, false
	}
	kept, fresh, inDB := add, !had, false
	kept.local = true
	var was store.LevelPending // the database's row before this add
	var seq int64              // the row's seq after this add
	if ps := pendingStoreOf(s.levelsStore()); ps != nil {
		ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
		sp, added, err := ps.AddLevelPending(ctx, send.toStore(k), func(w, add store.LevelPending) store.LevelPending {
			was = w
			return pendingFromStore(w).merge(pendingFromStore(add)).toStore(add.Repo)
		})
		cancel()
		switch {
		case errors.Is(err, store.ErrTooManyPending):
			return pendingMark{}, false
		case err != nil:
			s.Log.Warn("levels: couldn't keep a stricter setting waiting for its level in the database; only this server copy keeps it until its level has it", "repo", repo, "err", err)
		default:
			kept, fresh, inDB, seq = pendingFromStore(sp), fresh && added, true, sp.Seq
			if added {
				was = store.LevelPending{}
			}
		}
	}
	s.levels.mu.Lock()
	defer s.levels.mu.Unlock()
	p, ok := s.levels.pending[k]
	if !ok && len(s.levels.pending) >= levelsCacheMax {
		if fresh && kept.seq != 0 {
			// Refused after all (filled meanwhile): take back the row.
			safe.Go("drop refused level", func() { s.dropRefused(k, kept.seq) })
		}
		return pendingMark{}, false
	}
	if ok {
		merged := p.merge(kept)
		switch {
		case inDB:
			// Its row holds them all, unless memory changed since prev.
			merged.local = p.local && p != prev
		case merged.seq == 0:
			merged.seq = p.seq // the row kept for the repository already
		}
		kept, fresh = merged, false
	}
	if s.levels.pending == nil {
		s.levels.pending = map[string]pendingHeld{}
	}
	s.levels.pending[k] = kept
	s.levels.pendingGen++
	// What memory held just before this write is what a failed save puts
	// back: another save may have changed it since prev was read.
	return pendingMark{held: kept, fresh: fresh, prev: p, had: ok, inDB: inDB, seq: seq, was: was}, true
}

// flushPending brings what recordPending kept for repo to its level. It
// reports false while that can't be saved, or while the database's copy of
// it can't be read: nothing may be decided on the level until it is. A
// save refused for good (a lock above) drops it: the level above decides.
// Two server copies may both bring it: the level's versions let one save
// it, and the other then finds nothing left to make stricter. While the
// list read from the database is cut short (reloadPending), a repository
// this copy doesn't keep is looked up in the database first (#2858).
func (s *Server) flushPending(ctx context.Context, repo string) bool {
	s.levels.mu.Lock()
	partial := s.levels.pendingPartial
	s.levels.mu.Unlock()
	return s.flushPendingFrom(ctx, repo, partial)
}

// flushPendingFrom is flushPending, looking the repository up in the
// database when this copy keeps nothing for it if lookup is set.
func (s *Server) flushPendingFrom(ctx context.Context, repo string, lookup bool) bool {
	k := strings.ToLower(repo)
	s.levels.mu.Lock()
	orig, ok := s.levels.pending[k]
	s.levels.mu.Unlock()
	ps := pendingStoreOf(s.levelsStore())
	if !ok && (!lookup || ps == nil) {
		return true
	}
	p := orig
	if !ok {
		sp, found, err := ps.LevelPendingFor(ctx, k)
		if err != nil {
			s.Log.Warn("levels: couldn't read the stricter settings waiting for the repository's level; nothing is decided on its settings until they can be", "repo", repo, "err", err)
			return false
		}
		if !found {
			return true
		}
		p = pendingFromStore(sp)
	} else if ps != nil && (p.seq != 0 || p.local) {
		// The database's copy counts too: another copy may have brought it
		// to the level, or added a stricter value, meanwhile. Values kept
		// in this copy only (local) are merged with it, never replaced.
		sp, found, err := ps.LevelPendingFor(ctx, k)
		if err != nil {
			s.Log.Warn("levels: couldn't read the stricter settings waiting for the repository's level; nothing is decided on its settings until they can be", "repo", repo, "err", err)
			return false
		}
		switch {
		case !found && !p.local:
			s.forgetPending(k, orig)
			return true
		case !found:
			p.seq = 0 // nothing in the database to remove
		case p.local:
			p = p.merge(pendingFromStore(sp))
		case sp.Seq != p.seq:
			p = pendingFromStore(sp)
		}
	}
	var names []levels.Setting
	if p.mode != "" {
		names = append(names, levels.Mode)
	}
	if p.agents {
		names = append(names, levels.Agents)
	}
	err := s.heldFrom(ctx, repo, p.row(), p.by, names...)
	var held *heldSaveError
	// Another flush (a sweep, another request, another copy) saved first:
	// the level's version moved since this one read it. heldFrom reads the
	// level again, so a new try finds what is left to make stricter (often
	// nothing) instead of answering "still reading" for a save that lost a
	// race (#6646). A few tries only; a stricter value is never dropped.
	for try := 0; try < flushTries && errors.As(err, &held) && !held.final && held.code == http.StatusConflict; try++ {
		err = s.heldFrom(ctx, repo, p.row(), p.by, names...)
	}
	if err != nil && (!errors.As(err, &held) || !held.final) {
		s.Log.Warn("levels: couldn't save at its level a stricter setting saved while it couldn't be read; nothing is decided on the repository's settings until it is", "repo", repo, "err", err)
		return false
	}
	if err != nil {
		s.Log.Warn("levels: a stricter setting saved while the repository couldn't be read wasn't saved at its level", "repo", repo, "err", err)
	}
	if ps != nil && p.seq != 0 {
		if _, err := ps.DropLevelPending(ctx, k, p.seq); err != nil {
			// Its level has it now; brought again later, it finds nothing
			// left to make stricter.
			s.Log.Warn("levels: couldn't remove a stricter setting its level has now from the waiting list", "repo", repo, "err", err)
		}
	}
	if ok {
		s.forgetPending(k, orig)
	}
	return true
}

// dropRefused removes the database's row of a recordPending that was
// refused after it was written (seq).
func (s *Server) dropRefused(k string, seq int64) {
	ps := pendingStoreOf(s.levelsStore())
	if ps == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pageWait(heldSaveWait))
	defer cancel()
	if _, err := ps.DropLevelPending(ctx, k, seq); err != nil {
		s.Log.Warn("levels: couldn't remove a refused stricter setting from the waiting list", "repo", k, "err", err)
	}
}

// forgetPending removes what recordPending kept for the repository k
// (lower case) from memory, when it is still was.
func (s *Server) forgetPending(k string, was pendingHeld) {
	s.levels.mu.Lock()
	if cur, ok := s.levels.pending[k]; ok && cur == was {
		delete(s.levels.pending, k)
	}
	s.levels.mu.Unlock()
}

// dropPending takes back what recordPending kept for repo with mark (its
// save failed): only what that save added. Settings that were waiting
// already are put back as they were, in the database while its row is
// still this save's (a newer add since is kept as it is, so it only ever
// stays stricter: fail closed), and in this copy's memory while that is
// still what the save kept (#2858).
func (s *Server) dropPending(ctx context.Context, repo string, mark pendingMark) {
	k := strings.ToLower(repo)
	back, hadBack := mark.prev, mark.had
	if ps := pendingStoreOf(s.levelsStore()); ps != nil && mark.inDB && mark.seq != 0 {
		ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
		var done bool
		var err error
		if mark.was.Seq == 0 {
			done, err = ps.DropLevelPending(ctx, k, mark.seq)
		} else {
			var row store.LevelPending
			if row, done, err = ps.RestoreLevelPending(ctx, mark.was, mark.seq); done {
				back = pendingFromStore(row)
				if mark.had && mark.prev.local {
					back = mark.prev.merge(back) // values only this copy keeps stay
				}
				hadBack = true
			}
		}
		cancel()
		if err != nil {
			// Left waiting: brought to the level later, only stricter than
			// the row (the save the person asked for).
			s.Log.Warn("levels: couldn't take a stricter setting whose save failed back from the waiting list", "repo", repo, "err", err)
			return
		}
		if !done {
			return // changed since: the newer row stays, stricter
		}
	}
	s.levels.mu.Lock()
	defer s.levels.mu.Unlock()
	if cur, ok := s.levels.pending[k]; !ok || cur != mark.held {
		return
	}
	if hadBack {
		s.levels.pending[k] = back
	} else {
		delete(s.levels.pending, k)
	}
	s.levels.pendingGen++
}

// reloadPending reads the list of settings waiting for their levels from
// the database (after the settings version moved, and when this copy
// starts reading levels), so settings a restart or another copy recorded
// reach their levels before any decision reads them. Settings this copy
// keeps in memory only (the database couldn't take them) stay. It reports
// false when the list can't be read: nothing is decided on levels then.
func (s *Server) reloadPending(ctx context.Context, ps levelPendingStore) bool {
	st := &s.levels
	st.mu.Lock()
	gen := st.pendingGen
	st.mu.Unlock()
	list, more, err := ps.LevelsPending(ctx)
	if err != nil {
		s.Log.Warn("levels: couldn't read the stricter settings waiting for their levels; nothing is decided on settings at levels until they can be", "err", err)
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	next := make(map[string]pendingHeld, len(list))
	for k, p := range st.pending {
		// Kept in memory only (local: merged with the row below, never
		// replaced by it), or (when one was recorded during the read)
		// anything kept here: the read may predate it.
		if p.local || p.seq == 0 || st.pendingGen != gen {
			next[k] = p
		}
	}
	for _, sp := range list {
		k := strings.ToLower(sp.Repo)
		if _, ok := next[k]; !ok && len(next) >= levelsCacheMax {
			more = true
			continue
		}
		p := pendingFromStore(sp)
		if cur, ok := next[k]; ok {
			p = cur.merge(p)
			p.seq = sp.Seq
		}
		next[k] = p
	}
	st.pending = next
	// Cut short: a repository not kept here may still have settings
	// waiting, so flushPending looks it up before its level is read.
	st.pendingPartial = more
	return true
}

// Sweeping the settings waiting for their levels (#2858): a repository
// that is gone, or never read again, would otherwise keep its row for
// good, and count towards store.MaxLevelPending.
const (
	// flushTries is how many more times a flush that lost a version race
	// to another flush reads the level and tries again.
	flushTries = 3
	// levelsSweepEvery is how often a batch of the list is swept; the
	// first batch only this long after this copy starts reading levels,
	// so a start makes no burst.
	levelsSweepEvery = time.Minute
	// levelsSweepBatch is how many rows one sweep looks at.
	levelsSweepBatch = 20
	// levelsGoneAfter is how long a row of a repository with no saved row
	// is kept before it counts as gone: its row may still be being saved.
	levelsGoneAfter = 24 * time.Hour
)

// sweepPendingDue starts a sweep of the next batch of the settings waiting
// for their levels (sweepPending) in the background when levelsSweepEvery
// has passed since the last one (since the first call, at start), one at
// a time. It reports whether it started one.
func (s *Server) sweepPendingDue() bool {
	if pendingStoreOf(s.levelsStore()) == nil {
		return false
	}
	st := &s.levels
	now := s.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sweptAt.IsZero() {
		st.sweptAt = now
		return false
	}
	if st.sweeping || now.Sub(st.sweptAt) < levelsSweepEvery {
		return false
	}
	st.sweeping, st.sweptAt = true, now
	safe.Go("sweep pending levels", func() {
		defer func() {
			st.mu.Lock()
			st.sweeping = false
			st.mu.Unlock()
		}()
		s.sweepPending(context.Background())
	})
	return true
}

// sweepPending looks at the next levelsSweepBatch rows of the settings
// waiting for their levels, by name after the last batch (from the start
// again past the end): each is brought to its level as flushPending does
// (removed once the level has it), and a row whose repository is gone
// (DropLevelPendingGone, after levelsGoneAfter) is removed. Rows it can't
// bring yet and that aren't gone stay, so nothing gets looser.
func (s *Server) sweepPending(ctx context.Context) {
	ps := pendingStoreOf(s.levelsStore())
	if ps == nil {
		return
	}
	st := &s.levels
	st.mu.Lock()
	after := st.sweepAfter
	st.mu.Unlock()
	rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
	list, err := ps.LevelsPendingAfter(rctx, after, levelsSweepBatch)
	cancel()
	if err != nil {
		s.Log.Warn("levels: couldn't read the stricter settings waiting for their levels to tidy them", "err", err)
		return
	}
	next := ""
	if len(list) == levelsSweepBatch {
		next = list[len(list)-1].Repo
	}
	for _, sp := range list {
		rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
		if !s.flushPendingFrom(rctx, sp.Repo, true) {
			if _, err := ps.DropLevelPendingGone(rctx, sp.Repo, sp.Seq, s.Now().Add(-levelsGoneAfter)); err != nil {
				s.Log.Warn("levels: couldn't remove the stricter settings waiting for a repository that is gone", "repo", sp.Repo, "err", err)
			}
		}
		cancel()
	}
	st.mu.Lock()
	st.sweepAfter = next
	st.mu.Unlock()
}

// heldFromRow brings settings levels hold from repo's saved row to its
// repository level, as by, where the row's value is stricter than the
// level's own: the mode (towards Watch only) and agents at the same time
// (fewer). It is for the saves made to the row alone, while the level
// couldn't be read or before levels kept them: Mergepace's own Watch only
// and Small preset for a new repository, and a stricter mode a person
// picked while the repository's ID couldn't be read. It never makes the
// level looser. Without a database, or with nothing to bring, it does
// nothing.
func (s *Server) heldFromRow(ctx context.Context, repo string, by heldBy, names ...levels.Setting) error {
	if s.levelsStore() == nil {
		return nil
	}
	row, saved := s.Settings.Get(repo)
	if !saved {
		return nil
	}
	return s.heldFrom(ctx, repo, row, by, names...)
}

// heldFrom is heldFromRow with the values in row: the saved row, or the
// values kept waiting for the level (pendingHeld.row).
func (s *Server) heldFrom(ctx context.Context, repo string, row settings.Settings, by heldBy, names ...levels.Setting) error {
	db := s.levelsStore()
	if db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return heldUnreadable
	}
	chain, err := db.ReadChain(ctx, r)
	if err != nil {
		return heldUnreadable
	}
	if chain.Repo == nil {
		chain.Repo = &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Repo, ID: store.RepoKey(r.Host, r.RepoID), Name: r.Name}}}
	}
	own := chain.Repo.Level.Settings
	if slices.Contains(names, levels.Agents) {
		// Mergepace's own Small preset for a new repository sets Agent
		// starts a day and Reviewers at once with agents at the same time
		// (settings.Settings.StartNew): they come along, only ever lower.
		names = append(slices.Clone(names), levels.StartBudget, levels.ReviewParallel)
	}
	var changes []store.Change
	var moves []settingMove
	for _, n := range names {
		var want, was any
		switch n {
		case levels.Mode:
			cur, _ := own[n].Value.(string)
			if m := settings.StricterMode(row.ModeNow(), cur); m != settings.CleanMode(cur) || !own[n].IsSet() && m != settings.ModeFull {
				want = m
			}
		case levels.Agents:
			cur, ok := own[n].Value.(levels.AgentRange)
			if !ok || !own[n].IsSet() {
				cur = levels.AgentRange{Fewest: s.Settings.Base.Pace.MinAgents, Most: s.Settings.Base.Pace.MaxAgents}
			}
			next := levels.AgentRange{Fewest: min(cur.Fewest, row.MinAgents), Most: min(cur.Most, row.MaxAgents)}
			next.Fewest = min(next.Fewest, next.Most)
			if next != cur {
				want, was = next, cur
			}
		case levels.ApprovalCarriesOver:
			// A new repository's own start (#1319): the row's value is
			// brought as it is, when it is on and the level isn't yet.
			if cur, _ := own[n].Value.(bool); !cur && row.Merge != nil && row.Merge.CarryOn() {
				want, was = true, false
			}
		case levels.StartBudget, levels.ReviewParallel:
			rowN, def := row.DailyStarts, s.Settings.Base.Pace.DailyStarts
			if n == levels.ReviewParallel {
				rowN, def = row.ReviewParallel, settings.DefaultReviewParallel
			}
			cur, ok := own[n].Value.(int)
			if !ok || !own[n].IsSet() {
				cur = def
			}
			if rowN > 0 && (cur <= 0 || rowN < cur) {
				want, was = rowN, cur
			}
		}
		if want == nil {
			continue
		}
		d, _ := levels.Lookup(n)
		changes = append(changes, store.Change{Setting: n, Op: store.SetValue, Value: want, Version: chain.Repo.Version(n),
			Summary: d.Name + ": made stricter for this repository."})
		if n != levels.Mode {
			// The mode has its own line (ModeChanged).
			moves = append(moves, settingMove{name: settingName(d), was: settingWords(d, was), now: settingWords(d, want),
				looser: settingLooser(d, was, want)})
		}
	}
	if len(changes) == 0 {
		return nil
	}
	moving, err := s.levelsMoving(ctx, repo)
	switch {
	case err != nil:
		return heldUnreadable
	case moving:
		return errStillMoving
	}
	server, _ := s.serverLevel()
	changes, moves = heldAlongside(chain, server, changes, moves)
	if len(changes) == 0 {
		return nil
	}
	if err := heldAllowed(chain, server, changes); err != nil {
		return err
	}
	if _, err := heldSave(ctx, db, r, chain.Repo.Level.Ref, by, changes); err != nil {
		return heldSaveErr(s, repo, err)
	}
	s.LevelsChanged()
	s.addSettingChanged(repo, settingBy(by), moves, false)
	return nil
}

// heldAlongside is changes (and their moves) less the start budget and
// Reviewers at once that a level above doesn't let the repository set (a
// lock, or a lower "only stricter" value): the level above's is in force
// then, and agents at the same time is still brought. They only come along
// with agents at the same time (heldFrom), never on their own.
func heldAlongside(chain store.StoredChain, server levels.Level, changes []store.Change, moves []settingMove) ([]store.Change, []settingMove) {
	var outC []store.Change
	var outM []settingMove
	mi := 0
	for _, c := range changes {
		var m *settingMove
		if c.Setting != levels.Mode {
			m = &moves[mi]
			mi++
		}
		if c.Setting == levels.StartBudget || c.Setting == levels.ReviewParallel {
			var held *heldSaveError
			if err := heldAllowed(chain, server, []store.Change{c}); errors.As(err, &held) && held.final {
				continue
			}
		}
		outC = append(outC, c)
		if m != nil {
			outM = append(outM, *m)
		}
	}
	return outC, outM
}
