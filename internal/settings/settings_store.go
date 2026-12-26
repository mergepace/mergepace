package settings

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/wording"
)

// ErrFull means no more repositories can have settings saved.
var ErrFull = errors.New("This server keeps settings for at most 10,000 repositories. Use the defaults for a repository you no longer use, then try again.")

// Store holds every repository's saved settings in memory. It is safe for
// concurrent use.
type Store struct {
	// Base is the server's defaults (.mergepace.yml).
	Base config.Config
	// Changed, when set, is called after every change (outside the lock), so
	// a change can be written to the database soon.
	Changed func()
	// CurrentID, when set, reads a repository's current code host and ID
	// from the code host (both "" when they can't be read). Set and Update
	// then record them on what they save, and refuse to save while they
	// can't be read (ErrRepoIDUnknown): settings saved without knowing
	// whose they are could later be used for another repository. Set it
	// before use.
	CurrentID func(ctx context.Context, repo string) (host, id string)
	// Fresh, when set, is called with a repository's name before Set,
	// Update or ResetKeeping change its settings, outside the lock: it
	// brings the row saved in the database in (Adopt), so a change another
	// server copy saved seconds ago isn't overwritten with an older copy
	// (#919). Set it before use.
	Fresh func(repo string)
	// Write, when set, is called after Set, Update or ResetKeeping
	// changed settings, outside the lock: it writes the changes made here
	// to the database at once, so the next page, on any server copy,
	// shows them (#1520). What it can't write is written later as before
	// (Changed). Set it before use.
	Write func()

	mu     sync.Mutex
	byRepo map[string]Settings  // lower-case repository → settings
	byID   map[string]string    // host + " " + repository ID → key in byRepo
	resets map[string]time.Time // lower-case repository → when its settings were cleared
	ver    uint64
	// dirty: repositories whose settings changed here and aren't written
	// to the database yet (Unwritten), each with ver at its last change.
	dirty map[string]uint64
	// base: for each repository in dirty, its settings before the first
	// change not written yet (as last read from or written to the
	// database), so a change can be merged onto a newer row another copy
	// saved meanwhile (Rebase).
	base map[string]savedRow
}

// savedRow is one repository's settings, or none (ok false).
type savedRow struct {
	st Settings
	ok bool
}

// touchLocked notes k's settings as they are before a change, unless an
// earlier change not written yet already did; s.mu is held. Call it
// before changing byRepo[k], then markLocked.
func (s *Store) touchLocked(k string) {
	if _, dirty := s.dirty[k]; dirty {
		return
	}
	if s.base == nil {
		s.base = map[string]savedRow{}
	}
	st, ok := s.byRepo[k]
	s.base[k] = savedRow{st, ok}
}

// markLocked notes that k's settings changed here; s.mu is held and s.ver
// already raised.
func (s *Store) markLocked(k string) {
	if s.dirty == nil {
		s.dirty = map[string]uint64{}
	}
	s.dirty[k] = s.ver
}

// fresh calls Fresh for repo, when set.
func (s *Store) fresh(repo string) {
	if s.Fresh != nil {
		s.Fresh(repo)
	}
}

// ReadFresh brings repo's row saved in the database in (Fresh), for a
// read that must show a change another server copy saved just now, such
// as the page shown right after a save (#1520). A change made here and
// not written yet stays (Adopt), and a row that can't be read leaves
// memory as it is, so the read is never looser than what was saved.
func (s *Store) ReadFresh(repo string) { s.fresh(repo) }

func key(repo string) string { return strings.ToLower(repo) }

// Get returns repo's saved settings, if any.
func (s *Store) Get(repo string) (Settings, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.byRepo[key(repo)]
	return st.FollowBase(s.Base), ok
}

// For returns the settings in force for repo: saved ones, or the defaults.
func (s *Store) For(repo string) Settings {
	if st, ok := s.Get(repo); ok {
		return st
	}
	return From(repo, s.Base)
}

// Config returns the full settings in force for repo.
func (s *Store) Config(repo string) config.Config {
	if st, ok := s.Get(repo); ok {
		return st.Apply(s.Base)
	}
	return s.Base
}

// Set saves st after checking it. It never changes StartsPaused, Paused,
// PausedAgents, OnlyKnownAgents, MergeStop or Mode for a repository with saved settings: the saved values
// are kept, whatever st says, so a copy read before a pause (or a resume,
// or a change of mode) can't quietly undo it. Only Update and
// ResetKeeping change them; Set never adds a pause or a mode either. Nor
// does it add a trusted CI status: it keeps only the pairs in force before
// (FewerTrustedStatuses), and a list it can't read trusts none.
func (s *Store) Set(st Settings) error {
	st = st.Clean()
	if st.FollowsMerge() {
		if old, had := s.Get(st.Repo); !had || !old.FollowsMerge() || mergeChanged(old.Merge, st.Merge) {
			st.MergeFollows = boolPtr(false) // someone changed the merge rules: they are the repository's own now
		}
	}
	if st.TrustedStatuses != nil && config.TrustedStatusesError(*st.TrustedStatuses) != nil {
		st.TrustedStatuses = &[]config.TrustedStatus{}
	}
	if err := st.Validate(); err != nil {
		// Merge rules left as saved may keep a rule saved before unreadable
		// file patterns were refused (it lets nothing merge): the other
		// settings still save.
		old, had := s.Get(st.Repo)
		if !had || !reflect.DeepEqual(old.Merge, st.Merge) || st.validSaved() != nil {
			return err
		}
		// Rules left as saved are kept; changed rules must fit.
		if rulesChanged(old, st) {
			if err := st.checkAgentRules(); err != nil {
				return err
			}
		}
	}
	if err := st.ValidateOver(s.For(st.Repo), s.Base); err != nil {
		return err
	}
	if s.CurrentID != nil {
		host, id, err := s.currentID(st.Repo)
		if err != nil {
			return err
		}
		st.Host, st.RepoID = host, id
	}
	s.fresh(st.Repo)
	s.mu.Lock()
	st.Paused, st.PausedAgents, st.MergeStop, st.Mode, st.Away = nil, nil, nil, "", nil
	was, ok := s.byRepo[key(st.Repo)]
	if s.CurrentID != nil {
		// Only the repository's own: not the settings of one that had
		// the name before (as Update).
		was, ok = s.ownLocked(st.Repo, st.Host, st.RepoID)
	}
	if ok {
		st.StartsPaused, st.Paused, st.MergeStop, st.Mode, st.Away = was.StartsPaused, was.Paused, was.MergeStop, was.Mode, was.Away
		st.PausedAgents, st.OnlyKnownAgents = was.PausedAgents, was.OnlyKnownAgents
		st.TrustedStatuses = FewerTrustedStatuses(was.TrustedStatuses, st.TrustedStatuses, s.Base.CI.TrustedStatuses)
	} else {
		st.TrustedStatuses = FewerTrustedStatuses(nil, st.TrustedStatuses, s.Base.CI.TrustedStatuses)
	}
	if err := s.setLocked(st); err != nil {
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	s.saved()
	return nil
}

// Update changes repo's settings in force (saved ones, or the defaults)
// with edit and saves them, in one step under the store's lock: a change
// saved meanwhile through Update or ResetKeeping isn't lost. edit gets a
// copy; nothing is saved when the result is invalid or the same apart
// from UpdatedBy and UpdatedAt (and, while nothing is saved for repo,
// apart from the code host and ID Update records). A change that only
// pauses starts (StartsPaused false to true) skips the check against the
// server's settings (ValidateWith), so a server default changed since
// can't block it; it is still checked on its own (Validate), as Restore checks saved
// rows, so a saved pause always comes back after a restart. It returns
// the settings before and after the change.
//
// With CurrentID set and the repository's ID unreadable just now, only a
// change that makes things stricter (onlyStricter: pausing starts or
// everything, recording a stop after a bad merge, or a stricter mode) is saved, on the
// settings saved under the name, keeping the ID they record; anything
// else is refused with ErrRepoIDUnknown, so a pause is never blocked by a
// code host that can't be reached.
func (s *Store) Update(repo string, edit func(*Settings)) (before, after Settings, err error) {
	before, after, _, err = s.update(repo, edit, anySettings)
	return before, after, err
}

// UpdateSaved is Update for a repository with saved settings only: with
// none saved it changes nothing and gives saved false, so a record kept
// for the repository's own use (such as a merge stop's Checked) never
// writes a row that would stop it following the server's settings.
func (s *Store) UpdateSaved(repo string, edit func(*Settings)) (before, after Settings, saved bool, err error) {
	return s.update(repo, edit, onlySaved)
}

// UpdateNew is Update for a repository with no saved settings of its own
// only (#1448): edit starts from the defaults, and with settings already
// saved it changes nothing and gives done false. The check and the save
// are one step under the store's lock, so a row saved meanwhile (or
// brought in from the database by Fresh) is never overwritten. done is
// true when a row was saved.
func (s *Store) UpdateNew(repo string, edit func(*Settings)) (after Settings, done bool, err error) {
	before, after, saved, err := s.update(repo, edit, onlyNew)
	if err != nil || saved || same(before, after) {
		return after, false, err
	}
	return after, true, nil
}

// Which settings update changes.
const (
	anySettings = iota // saved ones, or the defaults
	onlySaved          // saved ones only
	onlyNew            // the defaults only: none saved yet
)

func (s *Store) update(repo string, edit func(*Settings), which int) (before, after Settings, saved bool, err error) {
	s.fresh(repo)
	var host, id string
	var idErr error
	known := s.CurrentID != nil
	if known {
		if host, id, idErr = s.currentID(repo); idErr != nil {
			known = false
		}
	}
	s.mu.Lock()
	before, saved = s.byRepo[key(repo)]
	if known {
		before, saved = s.ownLocked(repo, host, id)
	}
	before = before.FollowBase(s.Base)
	if saved && which == onlyNew {
		s.mu.Unlock()
		return before, before, true, nil
	}
	if !saved {
		if which == onlySaved {
			s.mu.Unlock()
			return Settings{}, Settings{}, false, nil
		}
		before = From(repo, s.Base)
	}
	after = before
	after.Repo = repo
	after.Merge = copyPolicy(before.Merge) // an edit in place must not change before's too
	edit(&after)
	keepFollowing(before, &after)
	if known {
		after.Host, after.RepoID = host, id
	}
	after = after.Clean()
	numberRules(before, &after)
	if same(before, after) {
		s.mu.Unlock()
		return before, after, saved, nil
	}
	if err := after.Away.tooLong(before.Away); err != nil {
		s.mu.Unlock()
		return before, before, saved, err
	}
	if !saved && same(before, idAs(after, before)) {
		// Nothing saved yet and nothing changed but the ID added above:
		// no row is written, so the repository keeps following the
		// server's settings.
		s.mu.Unlock()
		return before, before, saved, nil
	}
	if idErr != nil && !onlyStricter(before, after) {
		s.mu.Unlock()
		return Settings{}, Settings{}, saved, idErr
	}
	check := after.Validate
	if saved && reflect.DeepEqual(before.Merge, after.Merge) {
		// The merge rules aren't changed here: a rule saved before
		// unreadable file patterns were refused stays as it is (it lets
		// nothing merge), so a pause or any other change still saves.
		check = func() error {
			if rulesChanged(before, after) {
				if err := after.checkAgentRules(); err != nil {
					return err
				}
			}
			return after.validSaved()
		}
	}
	if err = check(); err == nil && !onlyPauses(before, after) && !onlyMergeStop(before, after) && !onlyMode(before, after) && !onlyAway(before, after) {
		err = after.ValidateOver(before, s.Base)
	}
	if err == nil {
		err = s.setLocked(after)
	}
	s.mu.Unlock()
	if err != nil {
		return before, before, saved, err
	}
	s.saved()
	return before, after, saved, nil
}

// copyPolicy returns a copy of p that shares no slice or pointer with it, so
// an edit that changes the merge rules in place leaves p as it was.
func copyPolicy(p *mergerule.Policy) *mergerule.Policy {
	if p == nil {
		return nil
	}
	c := *p
	c.Rules = slices.Clone(p.Rules)
	for i := range c.Rules {
		w := &c.Rules[i].When
		w.Touches, w.OnlyIn, w.Labels = slices.Clone(w.Touches), slices.Clone(w.OnlyIn), slices.Clone(w.Labels)
	}
	c.Reviewers = slices.Clone(p.Reviewers)
	c.NeedsNoTests = slices.Clone(p.NeedsNoTests)
	c.Found = slices.Clone(p.Found)
	for _, b := range []**bool{&c.FreshBase, &c.ApprovalCarriesOver, &c.AutoRevert} {
		if *b != nil {
			v := **b
			*b = &v
		}
	}
	return &c
}

// idTimeout bounds one read of a repository's current ID.
const idTimeout = 10 * time.Second

// currentID reads repo's current code host and ID through CurrentID.
func (s *Store) currentID(repo string) (host, id string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), idTimeout)
	defer cancel()
	host, id = s.CurrentID(ctx, repo)
	if host == "" || id == "" || id == RepoIDGone || checkLen(host, id) {
		return "", "", ErrRepoIDUnknown
	}
	return host, id, nil
}

// ownLocked is the repository's own saved settings, whose current code
// host and ID are host and id: the ones with that ID (under its old name
// after a rename), or the ones under its name not filled in yet (made
// for the repository at the name, as FillIDs assumes). Settings of a
// repository that had the name before aren't its own. s.mu is held.
func (s *Store) ownLocked(repo, host, id string) (Settings, bool) {
	k, ok := s.ownKeyLocked(repo, host, id)
	if !ok {
		return Settings{}, false
	}
	st := s.byRepo[k]
	st.Repo = repo
	return st, true
}

// ownKeyLocked is the key in byRepo of ownLocked's settings. s.mu is held.
func (s *Store) ownKeyLocked(repo, host, id string) (string, bool) {
	if k, ok := s.byID[idKey(host, id)]; ok {
		return k, true
	}
	if st, ok := s.byRepo[key(repo)]; ok && st.RepoID == "" {
		return key(repo), true
	}
	return "", false
}

// onlyPauses reports whether after is before with starting agents paused,
// everything paused (Paused set, or changed while set), or more agents
// paused (PausedAgents: none taken off), and nothing else changed (apart
// from who saved it when). Pausing only makes things stricter, so it isn't
// checked against the server's settings: a clash with server defaults
// changed since can't block an emergency pause. A resume (Paused cleared,
// or an agent taken off PausedAgents) is checked as any change is.
func onlyPauses(before, after Settings) bool {
	starts := !before.StartsPaused && after.StartsPaused
	known := !before.OnlyKnownAgents && after.OnlyKnownAgents
	all := after.Paused != nil && !reflect.DeepEqual(before.Paused, after.Paused)
	agents := onlyAgentsAdded(before.PausedAgents, after.PausedAgents)
	if !starts && !known && !all && !agents {
		return false
	}
	if known {
		after.OnlyKnownAgents = false
	}
	if agents {
		after.PausedAgents = before.PausedAgents
	}
	// The name and IDs are filled in by Update itself (from the code host
	// when CurrentID is set), not by the change.
	if starts {
		after.StartsPaused = false
	}
	after.Paused = before.Paused
	after.Repo, after.Host, after.RepoID = before.Repo, before.Host, before.RepoID
	return same(before, after)
}

// onlyStricter reports whether after is before with only a pause added
// (starts paused, everything paused where nothing was, or more agents
// paused), a stop after
// a bad merge recorded where none was, or a stricter mode: changes that only make things
// stricter, so Update saves them even while the repository's ID can't be
// read.
func onlyStricter(before, after Settings) bool {
	switch {
	case onlyPauses(before, after):
		return before.Paused == nil || reflect.DeepEqual(before.Paused, after.Paused)
	case onlyMergeStop(before, after):
		// A stop that holds merges, where none was; a record that holds
		// nothing (a red checked as not bad) isn't stricter.
		return before.MergeStop == nil && after.MergeStop.On()
	case onlyMode(before, after):
		return ModeRank(after.Mode) < ModeRank(before.Mode)
	}
	return false
}

// onlyAway reports whether after is before with away mode set, changed or
// ended, and with it at most its stricter choices (SetAway): a pause where
// there was none, or a stricter mode. Like a pause, it isn't checked
// against the server's settings, so a clash with server defaults changed
// since can't block it. It is not onlyStricter: while the repository's ID
// can't be read it is refused, as any change that isn't a pause is.
func onlyAway(before, after Settings) bool {
	if reflect.DeepEqual(before.Away, after.Away) {
		return false
	}
	after.Away = before.Away
	if reflect.DeepEqual(before.Paused, after.Paused) && CleanMode(before.Mode) == CleanMode(after.Mode) {
		after.Repo, after.Host, after.RepoID = before.Repo, before.Host, before.RepoID
		return same(before, after)
	}
	if !reflect.DeepEqual(before.Paused, after.Paused) && after.Paused == nil {
		return false // a resume is checked as any change is
	}
	if ModeRank(after.Mode) > ModeRank(before.Mode) {
		return false
	}
	after.Paused, after.Mode = before.Paused, before.Mode
	after.Repo, after.Host, after.RepoID = before.Repo, before.Host, before.RepoID
	return same(before, after)
}

// onlyMode reports whether after is before with only its mode changed.
func onlyMode(before, after Settings) bool {
	if CleanMode(before.Mode) == CleanMode(after.Mode) {
		return false
	}
	after.Mode = before.Mode
	after.Repo, after.Host, after.RepoID = before.Repo, before.Host, before.RepoID
	return same(before, after)
}

// onlyMergeStop reports whether after is before with only its stop after a
// bad merge (MergeStop) changed. That is Mergepace's record of what
// happened, not a rule, so it isn't checked against the server's settings:
// a clash with server defaults changed since can't keep a stop from being
// kept, nor one from ending.
func onlyMergeStop(before, after Settings) bool {
	if reflect.DeepEqual(before.MergeStop, after.MergeStop) {
		return false
	}
	after.MergeStop = before.MergeStop
	after.Repo, after.Host, after.RepoID = before.Repo, before.Host, before.RepoID
	return same(before, after)
}

// idAs is st with the code host and ID of other.
func idAs(st, other Settings) Settings {
	st.Host, st.RepoID = other.Host, other.RepoID
	return st
}

// same reports whether a and b are the same settings, whoever saved them
// when.
// keepFollowing ends after's following of the server's merge rules
// (MergeFollows) once an edit changes them, the approval carrying over
// aside: they are the repository's own from then on. An edit that turns it
// on (WithCarryOver, for a new repository) keeps it.
func keepFollowing(before Settings, after *Settings) {
	switch {
	case after.Merge == nil:
		after.MergeFollows = nil
	case before.FollowsMerge() && after.FollowsMerge() && mergeChanged(before.Merge, after.Merge):
		after.MergeFollows = boolPtr(false)
	}
}

func same(a, b Settings) bool {
	a.UpdatedBy, a.UpdatedAt, b.UpdatedBy, b.UpdatedAt = "", time.Time{}, "", time.Time{}
	return reflect.DeepEqual(a, b)
}

// setLocked saves st, already checked; s.mu is held. It refuses text
// that adds an invisible or control character to what is saved now
// (NewHidden).
func (s *Store) setLocked(st Settings) error {
	if s.byRepo == nil {
		s.byRepo = map[string]Settings{}
	}
	k := key(st.Repo)
	prev, had := s.byRepo[k]
	if st.RepoID != "" && st.RepoID != RepoIDGone {
		// Only the repository's own (as Set and update compare with): under
		// its old name after a rename, and never the settings of another
		// repository that had the name before.
		prev, had = s.ownLocked(st.Repo, st.Host, st.RepoID)
	}
	if !had {
		prev = From(st.Repo, s.Base)
	}
	numberRules(prev, &st)
	if err := st.NewHidden(prev); err != nil {
		return err
	}
	if _, ok := s.byRepo[k]; !ok && len(s.byRepo) >= maxRepos {
		return ErrFull
	}
	if was, ok := s.byRepo[k]; ok && st.RepoID == "" && was.RepoID != "" {
		// An ID once recorded is kept when what is saved has none, so it
		// can't be filled in again with another repository's.
		st.Host, st.RepoID = was.Host, was.RepoID
	}
	if st.RepoID != "" && st.RepoID != RepoIDGone {
		// The repository was renamed: settings saved under its old name
		// are these ones now.
		if old, ok := s.byID[idKey(st.Host, st.RepoID)]; ok && old != k {
			s.touchLocked(old)
			delete(s.byRepo, old)
			s.ver++
			s.markLocked(old)
		}
	}
	s.touchLocked(k)
	s.byRepo[k] = st
	s.reindexLocked()
	s.ver++
	s.markLocked(k)
	return nil
}

// RepoIDGone is the repository ID recorded on settings, launchers and agent
// tokens whose name the code host didn't have when their ID was filled in
// (deleted, or the app not installed): they are used for no repository and
// never filled in again, so a repository that later takes the name can't
// inherit them (it gets ErrReplaced). No code host gives this ID.
const RepoIDGone = "-"

// Errors from Checked.
var (
	// ErrReplaced: the settings saved under this name were for another
	// repository (different ID), so the defaults are used.
	ErrReplaced = errors.New(wording.RepoReplaced)
	// ErrNoRepoID: settings saved before repository IDs were kept, not
	// filled in yet: they aren't used, and neither are the defaults.
	ErrNoRepoID = errors.New("This repository's saved settings don't record which repository they belong to yet, so they aren't used. Mergepace fills that in from the code host; try again in a few minutes, or save the settings again.")
	// ErrRepoIDUnknown: the repository's current ID couldn't be read, so
	// neither its saved settings nor the defaults are used (fail closed).
	ErrRepoIDUnknown = errors.New("Mergepace can't read this repository's ID from the code host right now, so its settings aren't used. Check that the code host is reachable, then try again.")
)

// Checked returns the settings in force for repo, whose current code host
// and ID are host and id (read from the code host just now; empty when
// they couldn't be read). Saved settings are used only for the repository
// with their ID: kept through a rename or transfer (same ID, new name),
// never handed to another repository that later takes the name.
//
// With a nil error, the settings are the repository's own or, when it has
// none, the defaults. ErrReplaced also comes with the defaults: what was
// saved under the name belonged to another repository, which this one
// mustn't inherit. With ErrNoRepoID or ErrRepoIDUnknown the returned
// settings must not be used, nor the defaults (which may be looser than
// the saved ones): the caller stops work for the repository until the ID
// is known (fail closed).
func (s *Store) Checked(repo, host, id string) (Settings, error) {
	st, _, err := s.CheckedSaved(repo, host, id)
	return st, err
}

// CheckedSaved is Checked, also reporting whether the settings returned
// are the repository's own saved ones (false for the defaults, and on any
// error).
func (s *Store) CheckedSaved(repo, host, id string) (Settings, bool, error) {
	if host == "" || id == "" {
		return Settings{}, false, ErrRepoIDUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, ok := s.byID[idKey(host, id)]; ok {
		st := s.byRepo[k].FollowBase(s.Base)
		st.Repo = repo // renamed: name it as it is now
		return st, true, nil
	}
	if st, ok := s.byRepo[key(repo)]; ok {
		if st.RepoID == "" {
			return Settings{}, false, ErrNoRepoID
		}
		return From(repo, s.Base), false, ErrReplaced
	}
	return From(repo, s.Base), false, nil
}

// ConfigChecked is Checked as the full settings in force; on an error
// other than ErrReplaced it must not be used.
func (s *Store) ConfigChecked(repo, host, id string) (config.Config, error) {
	st, err := s.Checked(repo, host, id)
	if err != nil && !errors.Is(err, ErrReplaced) {
		return config.Config{}, err
	}
	if errors.Is(err, ErrReplaced) {
		return s.Base, err
	}
	return st.Apply(s.Base), nil
}

// Rename moves the settings of the repository with host and id to its new
// name (a rename or transfer), dropping anything saved under the new name
// for another repository. It reports whether settings moved.
func (s *Store) Rename(host, id, newName string) bool {
	if host == "" || id == "" || id == RepoIDGone {
		return false
	}
	s.mu.Lock()
	old, ok := s.byID[idKey(host, id)]
	k := key(newName)
	if !ok || (old == k && s.byRepo[old].Repo == newName) {
		s.mu.Unlock()
		return false
	}
	st := s.byRepo[old]
	s.touchLocked(old)
	s.touchLocked(k)
	delete(s.byRepo, old)
	st.Repo = newName
	s.byRepo[k] = st
	s.reindexLocked()
	s.ver++
	s.markLocked(old)
	s.markLocked(k)
	s.mu.Unlock()
	s.changed()
	return true
}

// FillIDs records host and id on repo's saved settings that don't have an
// ID yet (saved before IDs were kept), with id read from the code host. When
// the code host has no repository at that name, pass RepoIDGone: the
// settings are then marked gone and never filled in, since a repository
// that later takes the name can't be told from the old one. When other
// settings already have id, these are marked gone too (the first name
// filled in keeps the ID). Settings are filled in once. It reports whether settings changed.
func (s *Store) FillIDs(repo, host, id string) bool {
	if host == "" || id == "" || checkLen(host, id) {
		return false
	}
	s.mu.Lock()
	k := key(repo)
	st, ok := s.byRepo[k]
	_, taken := s.byID[idKey(host, id)]
	if !ok || st.RepoID != "" {
		s.mu.Unlock()
		return false
	}
	if taken {
		// Another name holds the ID (an old name the code host redirects
		// to the same repository): one repository has one set of
		// settings, and these, left without an ID, could later be filled
		// in for a repository that takes the name. Mark them gone.
		id = RepoIDGone
	}
	st.Host, st.RepoID = host, id
	s.touchLocked(k)
	s.byRepo[k] = st
	s.reindexLocked()
	s.ver++
	s.markLocked(k)
	s.mu.Unlock()
	s.changed()
	return true
}

// FillIDsFrom is FillIDs for many settings at once (as read back from the
// database after its IDs were filled in): each of list's settings with an
// ID gives it to the settings saved under its name that have none. It
// reports how many settings changed.
func (s *Store) FillIDsFrom(list []Settings) int {
	s.mu.Lock()
	n := 0
	for _, from := range list {
		if from.Host == "" || from.RepoID == "" || checkLen(from.Host, from.RepoID) {
			continue
		}
		k := key(from.Repo)
		st, ok := s.byRepo[k]
		if !ok || st.RepoID != "" {
			continue
		}
		id := from.RepoID
		if other, taken := s.byID[idKey(from.Host, id)]; taken && other != k && id != RepoIDGone {
			id = RepoIDGone // as FillIDs: one repository, one set of settings
		}
		st.Host, st.RepoID = from.Host, id
		s.byRepo[k] = st
		s.ver++ // read from the database: nothing to write
		if id != RepoIDGone {
			if s.byID == nil {
				s.byID = map[string]string{}
			}
			s.byID[idKey(from.Host, id)] = k
		}
		n++
	}
	if n > 0 {
		s.reindexLocked()
	}
	s.mu.Unlock()
	if n > 0 {
		s.changed()
	}
	return n
}

func checkLen(host, id string) bool {
	return len(host) > maxRepoID || len(id) > maxRepoID || hasControl(host, false) || hasControl(id, false) || strings.ContainsAny(host+id, " /")
}

func idKey(host, id string) string { return host + " " + id }

// reindexLocked rebuilds byID from byRepo. When two names hold one ID
// (read back from an older copy), the most recently updated wins.
func (s *Store) reindexLocked() {
	s.byID = make(map[string]string, len(s.byRepo))
	for k, st := range s.byRepo {
		if st.RepoID == "" || st.RepoID == RepoIDGone {
			continue
		}
		ik := idKey(st.Host, st.RepoID)
		if other, ok := s.byID[ik]; ok {
			ot := s.byRepo[other].UpdatedAt
			if ot.After(st.UpdatedAt) || (ot.Equal(st.UpdatedAt) && other < k) {
				continue
			}
		}
		s.byID[ik] = k
	}
}

// Reset clears repo's saved settings, so the defaults apply again. As
// ResetKeeping, it keeps a saved pause of everything (Paused): clearing
// settings never quietly resumes.
func (s *Store) Reset(repo string, at time.Time) error {
	return s.ResetKeeping(repo, at, func(Settings) (Settings, bool) { return Settings{}, false })
}

// ResetKeeping clears repo's saved settings as Reset does, in one step
// under the store's lock, unless keep, given the saved settings, returns
// settings to save instead (with ok true): then those are checked and
// saved as Set does. keep isn't called when nothing is saved for repo.
// A saved pause of everything (Paused), the paused agents (PausedAgents),
// a stop after a bad merge (MergeStop, on or ended) and the mode (Mode)
// are kept whatever keep says: clearing settings never quietly resumes or
// changes the mode. The next number for principles (AgentRulesNext) is
// kept too, so a number used before is never handed out again. A
// MergeStop that only records a red that wasn't a bad merge (Checked, no
// Since) doesn't keep the row by itself.
//
// With CurrentID set, only the repository's own settings count (as for
// Update): settings saved under the name for a repository that had it
// before are neither handed to keep nor cleared. It refuses with
// ErrRepoIDUnknown while the repository's ID can't be read.
func (s *Store) ResetKeeping(repo string, at time.Time, keep func(old Settings) (st Settings, ok bool)) error {
	s.fresh(repo)
	var host, id string
	if s.CurrentID != nil {
		var err error
		if host, id, err = s.currentID(repo); err != nil {
			return err
		}
	}
	s.mu.Lock()
	k, saved := key(repo), false
	if s.CurrentID != nil {
		k, saved = s.ownKeyLocked(repo, host, id)
	} else {
		_, saved = s.byRepo[k]
	}
	if saved {
		old := s.byRepo[k]
		old.Repo = repo
		st, ok := keep(old)
		_, nextRule := agentrules.Number(old.AgentRules, old.AgentRulesNext, nil)
		if !ok && (nextRule > 0 || old.Paused != nil || len(old.PausedAgents) > 0 || old.OnlyKnownAgents || old.MergeStop.real() || old.ModeNow() != ModeFull || old.Away != nil || old.TrustedStatuses != nil) {
			// A repository's own trusted CI statuses are kept too: none
			// of its own would be the server's, which may trust more.
			st, ok = From(repo, s.Base), true
			st.UpdatedBy, st.UpdatedAt = old.UpdatedBy, at.UTC()
		}
		if ok {
			st.Repo = repo
			if s.CurrentID != nil {
				st.Host, st.RepoID = host, id
			}
			st.Paused, st.MergeStop, st.Mode, st.Away = old.Paused, old.MergeStop, old.Mode, old.Away
			st.PausedAgents, st.OnlyKnownAgents = old.PausedAgents, old.OnlyKnownAgents
			st.TrustedStatuses = FewerTrustedStatuses(old.TrustedStatuses, st.TrustedStatuses, s.Base.CI.TrustedStatuses)
			st.AgentRulesNext = nextRule
			st = st.Clean()
			err := st.Validate()
			if err == nil {
				err = st.ValidateOver(old, s.Base)
			}
			if err == nil {
				err = s.setLocked(st)
			}
			s.mu.Unlock()
			if err != nil {
				return err
			}
			s.saved()
			return nil
		}
	}
	had := false
	if _, other := s.byRepo[key(repo)]; saved || !other {
		// The own settings, or nothing under the name: noted either way,
		// so saved settings read later (Restore) don't come back. Another
		// repository's settings under the name are left alone. With
		// nothing of its own in memory the reset is noted under the name
		// itself (ownKeyLocked gives no key then).
		if !saved {
			k = key(repo)
		}
		had = s.resetLocked(k, at)
	}
	s.mu.Unlock()
	if had {
		s.saved()
	}
	return nil
}

// resetLocked clears repo's saved settings and notes when; s.mu is held.
// It reports whether any were saved.
func (s *Store) resetLocked(repo string, at time.Time) bool {
	k := key(repo)
	_, had := s.byRepo[k]
	if had {
		s.touchLocked(k)
	}
	delete(s.byRepo, k)
	s.reindexLocked()
	if s.resets == nil {
		s.resets = map[string]time.Time{}
	}
	if len(s.resets) < maxRepos {
		s.resets[k] = at
	}
	if had {
		s.ver++
		s.markLocked(k)
	}
	return had
}

// saved is changed for a change made through Set, Update or ResetKeeping,
// outside the lock: the change is written now (Write), and Changed is
// told, so whatever Write left is written soon.
func (s *Store) saved() {
	if s.Write != nil {
		s.Write()
	}
	s.changed()
}

func (s *Store) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

// All returns every repository's saved settings, by name.
func (s *Store) All() []Settings {
	s.mu.Lock()
	out := make([]Settings, 0, len(s.byRepo))
	for _, st := range s.byRepo {
		out = append(out, st.FollowBase(s.Base))
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return key(out[i].Repo) < key(out[j].Repo) })
	return out
}

// Version changes whenever the saved settings do.
func (s *Store) Version() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ver
}

// Restore brings back saved settings read from the database. A repository's
// settings changed or cleared here since are newer and are kept. It returns
// how many were brought back and whether memory now differs from what was
// read (so the database needs writing). A saved row that no longer passes
// Validate (limits tightened since it was saved) is dropped whole, with
// all its other settings, not just the field that fails: the repository
// goes back to the server's settings, as for every field today.
func (s *Store) Restore(list []Settings) (n int, differs bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byRepo == nil {
		s.byRepo = map[string]Settings{}
	}
	seen := map[string]bool{}
	for _, st := range list {
		st = st.Clean()
		k := key(st.Repo)
		seen[k] = true
		if st.validSaved() != nil {
			differs = true // drop it, so the database doesn't keep it either
			continue
		}
		if mine, ok := s.byRepo[k]; ok && !st.UpdatedAt.After(mine.UpdatedAt) {
			if !reflect.DeepEqual(mine, st) {
				differs = true
			}
			continue
		}
		if at, ok := s.resets[k]; ok && !st.UpdatedAt.After(at) {
			differs = true
			continue
		}
		s.byRepo[k] = st // saved rows always come back, even past the limit
		warnUnreadable(st)
		n++
	}
	for k := range s.byRepo {
		if !seen[k] {
			differs = true // set here before the database was read
		}
	}
	s.reindexLocked()
	if n > 0 {
		s.ver++
	}
	s.resets = nil // the saved copy has been read; clears made since are in byRepo
	return n, differs
}

// Change is one repository's settings changed here and not written to
// the database yet (Unwritten).
type Change struct {
	Key      string   // the repository, in lower case
	Settings Settings // what to save, when Saved
	Saved    bool     // false: cleared, so its row is deleted
	ver      uint64
}

// Unwritten lists the settings changed here and not written yet: clears
// first, so a renamed repository's old row is gone before its new one is
// written, then by name.
func (s *Store) Unwritten() []Change {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Change, 0, len(s.dirty))
	for k, v := range s.dirty {
		st, ok := s.byRepo[k]
		out = append(out, Change{Key: k, Settings: st, Saved: ok, ver: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Saved != out[j].Saved {
			return !out[i].Saved
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Written notes that c was written. If its repository's settings changed
// again since Unwritten listed it, that later change is still to write,
// now based on c.
func (s *Store) Written(c Change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.dirty[c.Key]
	if !ok {
		return
	}
	if v == c.ver {
		delete(s.dirty, c.Key)
		delete(s.base, c.Key)
		return
	}
	if s.base == nil {
		s.base = map[string]savedRow{}
	}
	s.base[c.Key] = savedRow{c.Settings, c.Saved}
}

// Rebase moves the changes made here to repo's settings and not written
// yet onto the row another server copy saved meanwhile (st, or none when
// ok is false), which the database refused to overwrite (#919). Nothing is
// dropped: each setting changed here takes this copy's value, each other
// one the saved row's, and where both copies changed the same setting the
// saved row's wins, except a pause, a stop after a bad merge, starts
// paused and the mode, where the stricter wins, so a pause either copy
// made is never undone; this copy's edit the saved row's value won over
// is named in dropped, for the caller to log. Memory then holds the
// merge, based on that row: what is left to write (merged, true) is
// written next, on that row's version; merged false when the saved row
// already holds everything.
//
// A merge that doesn't pass Validate (e.g. Fewest raised there, Most
// lowered here) starts from the saved row instead, keeps the pause, stop,
// starts paused and mode made here, the stricter way, then puts back each
// other setting of the merge, one at a time, that still passes Validate;
// only those that don't fit are dropped and named in dropped, for the
// caller to log.
//
// Changes made while this copy held repo paused because its row couldn't
// be read (ChangedOnHold) were made on the hold, not on the saved row: the
// saved row's value is kept wherever it differs from the hold (the safe
// direction: a pause, stop, starts paused or mode still merge the stricter
// way), and the changes made here it drops are named in dropped too.
//
// A saved row that is there but doesn't pass Validate (ok with settings
// this copy can't read) is never taken as none: memory and what is left
// to write stay as they are (merged false, dropped nil), and the caller
// must not write over that row (fail closed).
func (s *Store) Rebase(repo string, st Settings, ok bool) (merged bool, dropped []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(repo)
	theirs := s.cleanRow(k, savedRow{st, ok})
	if ok && !theirs.ok {
		return false, nil // unreadable here: keep memory, write nothing over it
	}
	if _, dirty := s.dirty[k]; !dirty {
		if s.adoptLocked(k, theirs.st, theirs.ok) {
			s.reindexLocked()
			s.ver++
		}
		return false, nil
	}
	mine, mineOK := s.byRepo[k]
	base := s.base[k]
	now := time.Now()
	out := s.merge3(base, savedRow{mine, mineOK}, theirs, now)
	if out.ok && out.st.validSaved() != nil {
		fit := s.keepSafety(base, mine, theirs.st, now)
		if fit.validSaved() != nil {
			fit = theirs.st
		}
		fit = reapply(fit, out.st)
		if !same(fit, theirs.st) && mine.UpdatedAt.After(theirs.st.UpdatedAt) {
			fit.UpdatedBy, fit.UpdatedAt = mine.UpdatedBy, mine.UpdatedAt
		}
		out = savedRow{fit, true}
		dropped = droppedFields(s.baseOf(base, mine), mine, out.st, nil)
	}
	if !heldRow(base) && out.ok {
		// Both copies changed the same setting: the saved row's value won
		// (merge3), so name this copy's edit too, for the caller to log.
		// The safety settings merged the stricter way aren't edits lost.
		for _, f := range droppedFields(s.baseOf(base, mine), mine, out.st, safetyFields) {
			if !slices.Contains(dropped, f) {
				dropped = append(dropped, f)
			}
		}
	}
	if heldRow(base) && out.ok {
		// The changes were made on a hold, not on a row read from the
		// database: where the saved row differs from the hold, merge3
		// took the saved row's value over the one made here (the hold
		// only stood in for it). Name those too, for the caller to log.
		for _, f := range droppedFields(base.st, mine, out.st, nil) {
			if !slices.Contains(dropped, f) {
				dropped = append(dropped, f)
			}
		}
	}
	if out.ok {
		if s.byRepo == nil {
			s.byRepo = map[string]Settings{}
		}
		s.byRepo[k] = out.st
	} else {
		delete(s.byRepo, k)
	}
	s.reindexLocked()
	s.ver++
	if out.ok == theirs.ok && (!out.ok || reflect.DeepEqual(out.st, theirs.st)) {
		delete(s.dirty, k)
		delete(s.base, k)
		return false, dropped
	}
	s.dirty[k] = s.ver
	s.base[k] = theirs
	return true, dropped
}
