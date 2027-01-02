package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Settings at levels (projects design, "Resolving" and "Restarts and
// database outages"; #208) ----
//
// Once the switch from #207 is on (Server.LevelsOn), the decisions read the
// settings in force from levels (levels.Resolve's Effective), never one
// level directly: routing (route.Router.Effective), agent detection, the
// instructions and the merge decision. Settings levels don't hold yet stay
// as the repository's saved settings give them. While the switch is off, or
// the server has no database (LevelsDB nil), nothing here runs: the saved
// settings are read as before, with the server's floor.

// LevelsStore is where settings at levels are read and saved: *store.DB.
type LevelsStore interface {
	// ReadChain reads a repository's organization, project and own
	// settings in one snapshot, with the settings version counter read
	// before them.
	ReadChain(ctx context.Context, repo store.Repository) (store.StoredChain, error)
	// SettingsVersion is the counter bumped with every change at any level.
	SettingsVersion(ctx context.Context) (int64, error)
	// Save makes changes at one level in one transaction, each checked
	// against the version it was read at: all of them or none.
	Save(ctx context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error)
	// SaveAsServer is Save for a change Mergepace makes on its own
	// (store.ServerWho), at a repository's level only.
	SaveAsServer(ctx context.Context, level levels.Ref, changes []store.Change) (int64, error)
}

// Limits of reading settings at levels.
const (
	// levelsCacheMax bounds the effective settings kept (levels.Cache),
	// and the owners and waiting settings kept, one per repository.
	levelsCacheMax = levels.CacheMax
	// levelsCheckEvery is how often the settings version counter is read:
	// a change made on another server copy is used within about this long.
	levelsCheckEvery = levels.CheckEvery
	// levelsStale is how old the last version read that worked may be for
	// kept settings to be used (levels.Stale).
	levelsStale = levels.Stale
	// levelsOwnerFor is how long a repository's owner, read from the code
	// host for its organization's level, is reused.
	levelsOwnerFor = 10 * time.Minute
	// levelsReadWait bounds one read of a repository's levels.
	levelsReadWait = 10 * time.Second
)

// levelsState is what this server copy keeps of settings at levels: the
// effective settings per repository with the version they were read at
// (cache), and each repository's owner.
type levelsState struct {
	// cache is the effective settings by repository level key
	// (store.RepoKey), with the settings version counter as last read. It
	// has its own lock: mu guards the rest.
	cache levels.Cache[levelsRead]
	mu    sync.Mutex
	// owners: each repository's IDs and owner, by lower-case name.
	// It is an LRU that gives up the busiest organization's oldest entry
	// when full (ownerCache), never starting again from empty.
	owners *listcache.LRU[string, levelsOwner]
	// refreshing: repositories whose owner is being read in the background.
	refreshing map[string]bool
	// server is the server's level, from its file (serverLevel), built once,
	// and serverKey its version in a decision's chain of versions.
	serverOnce sync.Once
	server     levels.Level
	serverKey  string
	// moving, when set, reports whether a repository's saved settings are
	// still being moved to levels by the one-time copy (UseLevelsMoving).
	moving func(ctx context.Context, repo string) (bool, error)
	// pending are settings saved stricter in a repository's saved row that
	// its level couldn't get yet (heldFromRow), by lower-case name: the
	// level gets them before any decision reads it again (readLevels).
	// The database keeps them too (level_pending), read again into here
	// whenever the settings version moves (reloadPending); pendingGen
	// counts recordPending's changes, so a read that began before one
	// doesn't drop it.
	pending    map[string]pendingHeld
	pendingGen uint64
	// pendingPartial is set while pending holds less than the database's
	// list (more rows than read, or than levelsCacheMax): flushPending
	// then looks up a repository it doesn't hold (#2858).
	pendingPartial bool
	// sweptAt is when the last sweep of the list started (at first, when
	// this copy first read levels), sweeping while one is under way, and
	// sweepAfter the name the next one starts after (sweepPendingDue).
	sweptAt    time.Time
	sweeping   bool
	sweepAfter string
}

// ownerCache is the owners cache, made when first used. Hold mu. Entries
// are grouped by the repository's owner, so one organization's many
// repositories never push out another's.
func (l *levelsState) ownerCache() *listcache.LRU[string, levelsOwner] {
	if l.owners == nil {
		l.owners = listcache.NewLRU[string, levelsOwner](levelsCacheMax, levelsCacheMax, func(k string) string {
			o, _, _ := strings.Cut(k, "/")
			return o
		})
	}
	return l.owners
}

// pendingHeld is what recordPending keeps for one repository: the
// stricter values to bring to its level, who saved them, and the database
// row's seq (0: kept in this copy's memory only).
type pendingHeld struct {
	// mode is the stricter mode, or "" when the mode isn't waiting.
	mode string
	// agents is set when agents at the same time is waiting: fewest and
	// most.
	agents       bool
	fewest, most int
	// starts and reviewers are the Agent starts a day and Reviewers at
	// once that come along with agents at the same time (Mergepace's own
	// Small preset for a new repository, heldFrom), 0 when not waiting.
	starts, reviewers int
	by                heldBy
	seq               int64
	// local is set when this copy keeps values its database row (seq)
	// may not have: an add the database couldn't take. They are merged
	// with the row, never replaced by it.
	local bool
}

// pendingMark is what recordPending kept for a save, for dropPending:
// fresh when nothing was waiting for the repository before it.
type pendingMark struct {
	held  pendingHeld
	fresh bool
	// prev is what this copy kept for the repository before the save
	// (had: anything). inDB is set when the save reached the database:
	// seq is its row's seq then, and was the row before it (Seq 0: none).
	prev pendingHeld
	had  bool
	inDB bool
	seq  int64
	was  store.LevelPending
}

// heldPendingOf is the values of names in row, to wait for the level.
func heldPendingOf(row settings.Settings, names ...levels.Setting) pendingHeld {
	var p pendingHeld
	for _, n := range names {
		switch n {
		case levels.Mode:
			p.mode = row.ModeNow()
		case levels.Agents:
			// The start budget and Reviewers at once come along (heldFrom).
			p.agents, p.fewest, p.most = true, row.MinAgents, row.MaxAgents
			p.starts, p.reviewers = max(row.DailyStarts, 0), max(row.ReviewParallel, 0)
		}
	}
	return p
}

// row is p's values as a saved row, for heldFrom.
func (p pendingHeld) row() settings.Settings {
	return settings.Settings{Mode: p.mode, MinAgents: p.fewest, MaxAgents: p.most, DailyStarts: p.starts, ReviewParallel: p.reviewers}
}

// fewerOf is the lower of a and b, two numbers waiting for the level
// where 0 is "not waiting": the other one then.
func fewerOf(a, b int) int {
	switch {
	case a <= 0:
		return max(b, 0)
	case b <= 0:
		return a
	}
	return min(a, b)
}

// merge is the stricter of p and q, saved by q's saver, with q's seq;
// local when either is.
func (p pendingHeld) merge(q pendingHeld) pendingHeld {
	out := q
	out.local = p.local || q.local
	if p.mode != "" {
		out.mode = p.mode
		if q.mode != "" {
			out.mode = settings.StricterMode(p.mode, q.mode)
		}
	}
	if p.agents {
		out.agents, out.fewest, out.most = true, p.fewest, p.most
		if q.agents {
			out.fewest, out.most = min(p.fewest, q.fewest), min(p.most, q.most)
		}
		out.fewest = min(out.fewest, out.most)
	}
	out.starts, out.reviewers = fewerOf(p.starts, q.starts), fewerOf(p.reviewers, q.reviewers)
	return out
}

// toStore is p as the database keeps it, for the repository k.
func (p pendingHeld) toStore(k string) store.LevelPending {
	return store.LevelPending{Repo: k, Mode: p.mode, Agents: p.agents, Fewest: p.fewest, Most: p.most,
		Starts: p.starts, Reviewers: p.reviewers, By: p.by.who(), Seq: p.seq}
}

// pendingFromStore is sp as recordPending keeps it.
func pendingFromStore(sp store.LevelPending) pendingHeld {
	by := asServer
	if !sp.By.IsServer() {
		by = heldBy{login: sp.By.Login}
		by.id, _ = strconv.ParseInt(sp.By.ID, 10, 64)
	}
	return pendingHeld{mode: sp.Mode, agents: sp.Agents, fewest: sp.Fewest, most: sp.Most,
		starts: sp.Starts, reviewers: sp.Reviewers, by: by, seq: sp.Seq}
}

// levelPendingStore is a LevelsStore that keeps the settings waiting for
// their levels (store.DB, #2837): kept there, they outlive a restart and
// reach every server copy.
type levelPendingStore interface {
	AddLevelPending(ctx context.Context, p store.LevelPending, merge func(was, add store.LevelPending) store.LevelPending) (store.LevelPending, bool, error)
	LevelPendingFor(ctx context.Context, name string) (store.LevelPending, bool, error)
	LevelsPending(ctx context.Context) ([]store.LevelPending, bool, error)
	LevelsPendingAfter(ctx context.Context, after string, n int) ([]store.LevelPending, error)
	DropLevelPending(ctx context.Context, name string, seq int64) (bool, error)
	RestoreLevelPending(ctx context.Context, was store.LevelPending, seq int64) (store.LevelPending, bool, error)
	DropLevelPendingGone(ctx context.Context, name string, seq int64, before time.Time) (bool, error)
}

// pendingStoreOf is db's levelPendingStore, or nil when it keeps none.
func pendingStoreOf(db LevelsStore) levelPendingStore {
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	if db == nil {
		return nil
	}
	ps, _ := db.(levelPendingStore)
	return ps
}

// keptChains is a LevelsStore whose chains carry a given-up saved row
// (store.StoredChain.Kept) at the repository's level (keepGivenUp, #2838):
// every read of settings at levels goes through it (levelsStore).
type keptChains struct {
	LevelsStore
	base config.Config // the server's settings, for levels.Copy
}

func (k keptChains) ReadChain(ctx context.Context, repo store.Repository) (store.StoredChain, error) {
	if v, ok := ctx.Value(pageChainsKey{}).(*pageChains); ok {
		return v.read(ctx, repo, k.readChain)
	}
	return k.readChain(ctx, repo)
}

func (k keptChains) readChain(ctx context.Context, repo store.Repository) (store.StoredChain, error) {
	c, err := k.LevelsStore.ReadChain(ctx, repo)
	if err != nil {
		return store.StoredChain{}, err
	}
	if err := keepGivenUp(&c, repo, k.base); err != nil {
		return store.StoredChain{}, err
	}
	return c, nil
}

// pageChains is what one page's build has read of its repositories'
// settings at levels, so every part of the page uses one read: Rules has
// about fifteen parts that each need them. An answer is used for
// levelsCheckEvery, as long as settings kept in memory go unchecked
// (levelsFresh); a failed read isn't kept.
type pageChains struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[store.Repository]pageChain
}

type pageChain struct {
	c  store.StoredChain
	at time.Time
}

type pageChainsKey struct{}

// onePageChains is ctx for building one page: its settings are read once.
// Never for a request that changes something.
func onePageChains(ctx context.Context, now func() time.Time) context.Context {
	return context.WithValue(ctx, pageChainsKey{}, &pageChains{now: now, m: map[store.Repository]pageChain{}})
}

func (p *pageChains) read(ctx context.Context, repo store.Repository, read func(context.Context, store.Repository) (store.StoredChain, error)) (store.StoredChain, error) {
	p.mu.Lock()
	defer p.mu.Unlock() // parts that ask together wait for the one read
	at := p.now()
	if k, ok := p.m[repo]; ok && at.Sub(k.at) < levelsCheckEvery {
		return copyChain(k.c), nil
	}
	c, err := read(ctx, repo)
	if err != nil {
		return store.StoredChain{}, err
	}
	p.m[repo] = pageChain{c: copyChain(c), at: at}
	return c, nil
}

// copyChain is c with levels of its own: a caller may name a level or set
// a value in the chain it read.
func copyChain(c store.StoredChain) store.StoredChain {
	if c.Project != nil {
		p := *c.Project
		c.Project = &p
	}
	for _, l := range []**store.StoredLevel{&c.Org, &c.Repo} {
		if *l != nil {
			own := **l
			own.Level.Settings = maps.Clone(own.Level.Settings)
			*l = &own
		}
	}
	return c
}

// keptError is why a given-up saved row (store.StoredChain.Kept) can't be
// used: nothing is decided on its repository's settings until it can be
// (fail closed). It is wrapped in a levelsUnusableError; a save of the
// settings levels hold answers errGivenUpReadOnly for it (updateHeld).
type keptError struct{ why string }

func (e *keptError) Error() string { return e.why }

var (
	// errKeptUnreadable: this copy of Mergepace can't read the row.
	errKeptUnreadable = &keptError{"its saved settings weren't moved to its level yet, and this version of Mergepace can't read them. Run the version of Mergepace that saved them (or a newer one): it moves them when it starts."}
	// errKeptNoID: the row names no repository ID. Mergepace fills it at
	// each start (when the code host answers), and the copy needs it.
	errKeptNoID = &keptError{"its saved settings weren't moved to its level yet, and Mergepace doesn't know yet which repository they were saved for. Check that Mergepace can see this repository, then restart Mergepace: it looks the repository up and moves them when it starts."}
)

// keptCopyError is a given-up row levels.Copy refuses (why, its words
// without their last sentence, which asks for a save the read-only
// repository can't take): the next step is the server's settings.
func keptCopyError(err error) *keptError {
	why := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(err.Error()), "Save the repository's settings again, then restart."))
	return &keptError{"its saved settings weren't moved to its level yet, and they can't be used there as they are: " + why + " Change that setting in the server's settings to the repository's saved value (or remove it there), then restart Mergepace: it moves them when it starts."}
}

// keepGivenUp puts the saved row the one-time copy gave up (c.Kept) at the
// repository's level of c, so it stays in force as it was before the move
// (#2838): each setting levels hold that the row sets, as the copy would
// write it (levels.Copy), where the level has no value of its own (one set
// at the level since is newer). A row that can't be read, that names no
// repository ID (before the move such a row was left out and the server's
// settings applied; now nothing says it is safe to leave out), or that
// levels.Copy refuses, is a levelsUnusableError with a keptError saying
// what unblocks it: fail closed. A row saved for another repository's ID
// is that repository's, not this one's, and is left out.
func keepGivenUp(c *store.StoredChain, repo store.Repository, base config.Config) error {
	k := c.Kept
	if k == nil {
		return nil
	}
	ensureRepoLevel(&c.Repo, repo)
	switch {
	case k.Unreadable:
		return &levelsUnusableError{err: errKeptUnreadable}
	case k.Settings.RepoID == "" || k.Settings.RepoID == settings.RepoIDGone:
		return &levelsUnusableError{err: errKeptNoID}
	}
	if k.Settings.RepoID != repo.RepoID || k.Settings.Host != "" && k.Settings.Host != repo.Host {
		c.Kept = nil
		return nil
	}
	lvl, err := levels.Copy(c.Repo.Level.Ref, k.Settings, base)
	if err != nil {
		return &levelsUnusableError{err: keptCopyError(err)}
	}
	own := make(map[levels.Setting]levels.Entry, len(c.Repo.Level.Settings)+len(lvl.Settings))
	for name, e := range lvl.Settings {
		own[name] = e
	}
	for name, e := range c.Repo.Level.Settings {
		own[name] = e
	}
	at := *c.Repo
	at.Level.Settings = own
	c.Repo = &at
	return nil
}

// errGivenUpReadOnly is a save of the settings levels hold refused for a
// repository whose saved settings the one-time copy gave up: they stay in
// force from the saved row, read-only, until a later start moves them.
var errGivenUpReadOnly = &heldSaveError{http.StatusConflict, givenUpNote, false}

type levelsOwner struct {
	repo store.Repository
	at   time.Time
}

// levelsRead is one repository's settings at levels, resolved.
type levelsRead struct {
	eff levels.Effective
	// key is the repository's chain of versions: the server file's, its
	// organization's, its project's and its own. Equal keys resolve the
	// same, so a merge decision made under another key is never reused,
	// and a change at another organization or project doesn't touch it.
	key string
	// given is true when the repository's saved settings are kept from a
	// copy Mergepace gave up (store.StoredChain.Kept): they stay in force,
	// read-only, until a later start moves them.
	given bool
	// project is the name of the repository's project, "" in none.
	project string
	// slug is the address of the organization the repository's code
	// account is linked to, "" when it is linked to none (#5505): links to
	// the organization's pages are built from it, never from the login.
	slug string
	// workspace is that workspace's name, "" when linked to none (#682).
	workspace string
}

// levelsUnusableError is settings at levels that can't be used: a locked or
// "only stricter" value that can't be read (levels.Resolve refuses, never
// falling back to a looser value). Nothing is decided on them (fail closed).
type levelsUnusableError struct{ err error }

func (e *levelsUnusableError) Error() string {
	return "Mergepace can't use this repository's settings, so nothing merges and no work is handed out until they are fixed: " + e.err.Error()
}
func (e *levelsUnusableError) Unwrap() error { return e.err }

// levelsNotRead reports whether err keeps a decision from being made on
// settings at levels: they haven't been read yet, or can't be used. A merge
// decision answers "not yet" with err's words then.
func levelsNotRead(err error) bool {
	var u *levelsUnusableError
	return errors.Is(err, route.ErrSettingsUnavailable) || errors.As(err, &u)
}

// UseLevels turns reading settings at levels on for this server copy: on is
// the switch (#207; nil or false reads the saved settings), db the database
// they are read from (nil: none, and repositories work as before; a func
// that gives nil while it isn't connected yet, when nothing is decided on
// levels). The router reads them too (route.Router.Effective), and the
// repository's open trial from the same database (route.Router.Trial).
func (s *Server) UseLevels(on func(context.Context) bool, db func() LevelsStore) {
	s.LevelsOn, s.LevelsDB = on, db
	if s.Router != nil {
		s.Router.Effective = s.routerEffective
		s.Router.Trial = routerTrial(s.levelsStore)
	}
}

// LevelsChanged drops the effective settings this copy keeps, after a change
// made on it: the change is used at once, not after the next version read.
func (s *Server) LevelsChanged() {
	s.levels.cache.Changed()
}

// UseLevelsMoving tells this copy how to read whether a repository's saved
// settings are still being moved to levels (the one-time copy, #207):
// while they are, saves of the settings levels hold are refused, so the
// copy can't write over a change made meanwhile.
func (s *Server) UseLevelsMoving(moving func(ctx context.Context, repo string) (bool, error)) {
	s.levels.mu.Lock()
	s.levels.moving = moving
	s.levels.mu.Unlock()
}

// levelsMoving is UseLevelsMoving's answer for repo: false when nothing
// is being moved.
func (s *Server) levelsMoving(ctx context.Context, repo string) (bool, error) {
	s.levels.mu.Lock()
	moving := s.levels.moving
	s.levels.mu.Unlock()
	if moving == nil {
		return false, nil
	}
	return moving(ctx, repo)
}

// levelsGivenUp reports whether repo's saved settings are kept from a copy
// Mergepace gave up: a save of the settings levels hold is refused
// (errGivenUpReadOnly), so pages draw them read-only. Read from the levels
// already cached (no extra read); false when they can't be read, as the
// page then says so itself.
func (s *Server) levelsGivenUp(ctx context.Context, repo string) bool {
	lr, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	return err == nil && lr != nil && lr.given
}

// givenUpNote is what a page says where a given-up repository's settings
// can't be changed (pages draw it with their GivenUpNote method).
const givenUpNote = "Mergepace couldn't move this repository's settings when it updated. They stay in force and can't be changed yet. It tries again each time it starts: check that Mergepace can still see this repository, then ask whoever runs Mergepace to restart it."

// givenUpReadOnly draws f read-only, as while Moving, when repo's settings
// are given up (levelsGivenUp): a save would be refused, so no field may
// look editable. Reports whether it did. Only for an admin's form that
// isn't already read-only for another reason (loading, moving).
func (s *Server) givenUpReadOnly(ctx context.Context, repo string, f *mergeForm) bool {
	if !f.CanEdit || f.Moving || f.Loading || !s.levelsGivenUp(ctx, repo) {
		return false
	}
	f.Moving = true
	if t := f.Tasks; t != nil && t.CanEdit {
		// "Where tasks come from" saves through the same refused path:
		// its switches and add forms are read-only too (#4908).
		c := *t
		c.CanEdit, c.EditNote = false, "These can't be changed yet: see the note at the top of this page."
		f.Tasks = &c
	}
	if f.Answers != nil {
		a := *f.Answers
		a.CanEdit = false
		// Numbered as answersViewFor numbers them for a form that can't
		// be edited.
		a.Lines = slices.Clone(a.Lines)
		markUnreadable(a.Lines, f.Policy, false)
		f.Answers = &a
	}
	return true
}

// errStillMoving is a save refused while the repository's saved settings
// are still being moved to levels.
var errStillMoving = &heldSaveError{http.StatusServiceUnavailable,
	"This repository's settings are still being moved. Try again in a few minutes.", false}

// levelsOn reports whether decisions read settings at levels now.
func (s *Server) levelsOn(ctx context.Context) bool {
	return s.LevelsOn != nil && s.LevelsDB != nil && s.LevelsOn(ctx)
}

// readLevels is the settings at levels in force for repo, the repository
// with the ID rid read: nil, nil while the switch is off or the server has
// no database. ErrSettingsUnavailable while they haven't been read (since
// this copy started, the database isn't connected, or the last version
// read that worked is older than levelsStale); a levelsUnusableError when
// they can't be used; settings.ErrRepoIDUnknown while the ID can't be read.
func (s *Server) readLevels(ctx context.Context, repo string, rid repoIDRead) (*levelsRead, error) {
	if !s.levelsOn(ctx) {
		return nil, nil
	}
	db := s.levelsStore()
	if db == nil {
		return nil, route.ErrSettingsUnavailable // not connected yet
	}
	if rid.byID && rid.id == "" {
		return nil, settings.ErrRepoIDUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
	defer cancel()
	if !s.levelsFresh(ctx, db) {
		return nil, route.ErrSettingsUnavailable
	}
	r, err := s.levelsRepo(ctx, repo, rid)
	if errors.Is(err, settings.ErrRepoIDUnknown) {
		return nil, err // a page with no owner kept yet (#3404)
	}
	if err != nil {
		s.Log.Warn("levels: couldn't read the repository's owner from the code host; nothing is decided on its settings until it can", "repo", repo, "err", err)
		return nil, route.ErrSettingsUnavailable
	}
	if !s.flushPending(ctx, repo) {
		return nil, route.ErrSettingsUnavailable
	}
	s.sweepPendingDue()
	key := store.RepoKey(r.Host, r.RepoID)
	if lr, ok := s.levels.cache.Get(key); ok {
		return &lr, nil
	}
	gen := s.levels.cache.Generation()
	chain, err := db.ReadChain(ctx, r)
	if err == nil && s.copyLater(ctx, db, repo, rid, r, chain) {
		s.LevelsChanged()
		gen = s.levels.cache.Generation()
		chain, err = db.ReadChain(ctx, r)
	}
	var unusable *levelsUnusableError
	if errors.As(err, &unusable) {
		s.Log.Warn("levels: can't use the repository's saved settings the move gave up; nothing is decided on them until they can be", "repo", repo, "err", err)
		return nil, unusable
	}
	if err != nil {
		s.Log.Warn("levels: couldn't read the repository's settings; nothing is decided on them until they can be", "repo", repo, "err", err)
		return nil, route.ErrSettingsUnavailable
	}
	server, serverKey := s.serverLevel()
	eff, err := levels.Resolve(chain.Chain(), server)
	if err != nil {
		return nil, &levelsUnusableError{err: err}
	}
	// The workspace budgets it counts in add to its budgets (#805).
	eff = store.AddShared(eff, chain.Shared)
	lr := levelsRead{eff: eff, key: serverKey + "|" + storedLevelKey(chain.Org) + "|" + projectKey(chain.Project) + "|" + storedLevelKey(chain.Repo) + keptKey(chain.Kept) + store.SharedKey(chain.Shared), given: chain.Kept != nil, slug: chain.Slug, workspace: chain.Workspace}
	if chain.Project != nil {
		lr.project = chain.Project.Name
	}
	s.levels.cache.Put(key, lr, chain.SettingsVersion, gen)
	return &lr, nil
}

// copyLater writes, once, repo's own saved values of the settings that
// joined levels after its saved settings were moved to them (levels.Later:
// Agent starts a day and Reviewers at once, #3700) at its repository level,
// as the server, read from chain. A setting the level has had a row for
// (set there, or "use the level above's" since) is never written over, and
// each change is made from version 0, so a change made meanwhile, here or
// on another server copy, wins (a conflict). One a level above doesn't let
// the repository set (a lock, a lower "only stricter" value) isn't written:
// that level's is in force. Nothing is written while the repository's
// saved settings are still being moved (the copy writes them then) or are
// kept from a given-up copy, nor without a saved row of the repository's
// own. It reports whether it wrote anything or lost to a change made
// meanwhile, so the levels are read again; a save that fails is logged and
// tried at the next read.
func (s *Server) copyLater(ctx context.Context, db LevelsStore, repo string, rid repoIDRead, r store.Repository, chain store.StoredChain) bool {
	if s.Settings == nil || chain.Kept != nil {
		return false
	}
	ensureRepoLevel(&chain.Repo, r)
	st, own, err := s.settingsAt(repo, rid)
	if err != nil || !own {
		return false
	}
	lvl := levels.CopyLater(chain.Repo.Level.Ref, st, s.Settings.Base, func(x levels.Setting) bool { return !ownRow(chain.Repo, x) })
	if len(lvl.Settings) == 0 {
		return false
	}
	if moving, err := s.levelsMoving(ctx, repo); err != nil || moving {
		return false
	}
	server, _ := s.serverLevel()
	var changes []store.Change
	for _, x := range levels.Later {
		e, ok := lvl.Settings[x]
		if !ok {
			continue
		}
		// A row that carries only the workspace's value has a version: the
		// copy is made over it.
		c := store.Change{Setting: x, Op: store.SetValue, Value: e.Value, Version: chain.Repo.Version(x), Summary: levels.CopySummary}
		if heldAllowed(chain, server, []store.Change{c}) != nil {
			continue
		}
		changes = append(changes, c)
	}
	if len(changes) == 0 {
		return false
	}
	if _, err := heldSave(ctx, db, r, chain.Repo.Level.Ref, asServer, changes); err != nil {
		var conflict *store.ConflictError
		if errors.As(err, &conflict) {
			return true // changed meanwhile: read what is there now
		}
		s.Log.Warn("levels: couldn't move the repository's saved Agent starts a day and Reviewers at once to its level; trying again at the next read", "repo", repo, "err", err)
		return false
	}
	s.Log.Info("levels: moved the repository's saved Agent starts a day and Reviewers at once to its level", "repo", repo, "settings", len(changes))
	return true
}

// levelsFresh reads the settings version counter when levelsCheckEvery has
// passed since the last try (one caller at a time), dropping every kept
// entry when it moved, and reports whether the last read that worked is
// recent enough (levelsStale) to decide on levels (levels.Cache.Check).
func (s *Server) levelsFresh(ctx context.Context, db LevelsStore) bool {
	read := func() (int64, error) {
		v, err := db.SettingsVersion(ctx)
		if err != nil {
			s.Log.Warn("levels: couldn't read the settings version", "err", err)
		}
		return v, err
	}
	// The settings waiting for their levels are read again with every move
	// of the version (recordPending moves it): until that works, the
	// version isn't taken, so it is tried again and, at start, nothing is
	// decided on levels (#2837).
	var moved func() error
	if ps := pendingStoreOf(db); ps != nil {
		moved = func() error {
			if !s.reloadPending(ctx, ps) {
				return errPendingUnread
			}
			return nil
		}
	}
	return s.levels.cache.CheckWithin(s.Now(), pageWait(levels.CheckWait), read, moved)
}

// errPendingUnread is levelsFresh's version read not taken, because the
// settings waiting for their levels couldn't be read with it.
var errPendingUnread = errors.New("the settings waiting for their levels couldn't be read")

// levelsRepo is repo's IDs and owner, for its levels: read from the code
// host and kept levelsOwnerFor. A repository whose ID isn't rid's (it was
// replaced since) is read again, and must then match.
func (s *Server) levelsRepo(ctx context.Context, repo string, rid repoIDRead) (store.Repository, error) {
	if s.levelsRepoOf != nil {
		return s.levelsRepoOf(ctx, repo, rid)
	}
	k := strings.ToLower(repo)
	now := s.Now()
	s.levels.mu.Lock()
	o, ok := s.levels.ownerCache().Get(k)
	s.levels.mu.Unlock()
	match := ok && (!rid.byID || o.repo.RepoID == rid.id)
	if match && now.Sub(o.at) < levelsOwnerFor {
		return o.repo, nil
	}
	if match && ctx.Value(pageChainsKey{}) != nil {
		// A page being built (onePageChains) uses the owner kept, as below.
		s.refreshOwner(repo, rid)
		return o.repo, nil
	}
	if keptIDs(ctx) {
		// A page never waits on the code host (#3404): it uses the owner
		// kept, however old, and one read in the background brings it up
		// to date for the next view. With none kept the ID counts as
		// unknown, as readRepoID does, so the page shows the mode saved
		// under the name.
		s.refreshOwner(repo, rid)
		if match {
			return o.repo, nil
		}
		return store.Repository{}, settings.ErrRepoIDUnknown
	}
	return s.readOwner(ctx, repo, rid)
}

// refreshOwner reads repo's owner from the code host in the background
// (readOwner), one read at a time per repository, so the next page view
// has it.
func (s *Server) refreshOwner(repo string, rid repoIDRead) {
	if s.GitHub == nil {
		return
	}
	k := strings.ToLower(repo)
	s.levels.mu.Lock()
	if s.levels.refreshing[k] || len(s.levels.refreshing) >= levelsCacheMax {
		s.levels.mu.Unlock()
		return
	}
	if s.levels.refreshing == nil {
		s.levels.refreshing = map[string]bool{}
	}
	s.levels.refreshing[k] = true
	s.levels.mu.Unlock()
	go func() {
		defer func() {
			s.levels.mu.Lock()
			delete(s.levels.refreshing, k)
			s.levels.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), pageWait(levelsReadWait))
		defer cancel()
		if _, err := s.readOwner(ctx, repo, rid); err != nil {
			s.Log.Warn("levels: couldn't read the repository's owner from the code host in the background", "repo", repo, "err", err)
		}
	}()
}

// readOwner reads repo's IDs and owner from the code host and keeps them.
func (s *Server) readOwner(ctx context.Context, repo string, rid repoIDRead) (store.Repository, error) {
	k := strings.ToLower(repo)
	now := s.Now()
	if src := sourceElsewhere(s.Router, repo); src != nil {
		r, err := ownerElsewhere(ctx, src, repo, rid)
		if err != nil {
			return store.Repository{}, err
		}
		s.levels.mu.Lock()
		s.levels.ownerCache().Put(k, levelsOwner{repo: r, at: now})
		s.levels.mu.Unlock()
		return r, nil
	}
	if s.GitHub == nil {
		return store.Repository{}, errors.New("no code host to read the repository from")
	}
	owner, name, _ := strings.Cut(repo, "/")
	g, err := s.GitHub.GetRepo(ctx, owner, name)
	if err != nil {
		return store.Repository{}, err
	}
	if g.ID == 0 || g.Owner.ID == 0 {
		return store.Repository{}, errors.New("the code host didn't give the repository's IDs")
	}
	id := strconv.FormatInt(g.ID, 10)
	if rid.byID && id != rid.id {
		return store.Repository{}, errors.New("the repository's ID changed while it was read")
	}
	host := rid.host
	if host == "" {
		host = s.GitHub.Host()
	}
	full := g.FullName
	if full == "" {
		full = repo
	}
	r := store.Repository{Host: host, OwnerID: strconv.FormatInt(g.Owner.ID, 10), RepoID: id, OwnerLogin: g.Owner.Login, Name: full}
	s.levels.mu.Lock()
	s.levels.ownerCache().Put(k, levelsOwner{repo: r, at: now})
	s.levels.mu.Unlock()
	return r, nil
}

// ownerElsewhere is repo's IDs and owner when src reads it from another code
// host: as its group's connection has them (hostsource.Repo).
func ownerElsewhere(ctx context.Context, src route.Source, repo string, rid repoIDRead) (store.Repository, error) {
	o, ok := src.(interface {
		Owner(ctx context.Context) (host, owner, id string, err error)
	})
	if !ok {
		return store.Repository{}, errors.New("its code host can't say whose the repository is")
	}
	host, owner, id, err := o.Owner(ctx)
	if err != nil {
		return store.Repository{}, err
	}
	if rid.byID && (id != rid.id || rid.host != "" && host != rid.host) {
		return store.Repository{}, errors.New("the repository's ID changed while it was read")
	}
	login, _, _ := strings.Cut(repo, "/")
	return store.Repository{Host: host, OwnerID: owner, RepoID: id, OwnerLogin: login, Name: repo}, nil
}

// storedLevelKey is one level's part of a chain of versions: its kind, key
// and the version of each setting it has a row for. "-" for a missing
// level.
// keptKey is a given-up saved row's part of a decision's chain of
// versions: "" when there is none.
func keptKey(k *store.KeptRow) string {
	if k == nil {
		return ""
	}
	return "|kept:" + k.Name + "@" + strconv.FormatInt(k.Version, 10)
}

// ownRow reports whether the repository's level has a row of its own for
// x: a version and its own value or lock. A row that only carries the value
// the workspace set on it (Entry.Workspace) isn't the repository's own.
func ownRow(l *store.StoredLevel, x levels.Setting) bool {
	if l.Version(x) == 0 {
		return false
	}
	e, ok := l.Level.Settings[x]
	return !ok || e.Workspace == nil || e.IsSet() || (e.Lock != "" && e.Lock != levels.Open)
}

// projectKey is the part of a cache key for the project a repository is
// in: it holds no settings, but its name is shown (levelsRead.project).
func projectKey(p *store.Project) string {
	if p == nil {
		return "-"
	}
	return "project:" + p.ID + "=" + p.Name
}

func storedLevelKey(l *store.StoredLevel) string {
	if l == nil {
		return "-"
	}
	names := make([]string, 0, len(l.Versions))
	for name, v := range l.Versions {
		names = append(names, string(name)+"="+strconv.FormatInt(v, 10))
	}
	slices.Sort(names)
	return string(l.Level.Ref.Kind) + ":" + l.Level.Ref.ID + "@" + strings.Join(names, ",")
}

// serverLevel is the server's level, from its file (Config), and its
// version for the chain of versions, built once.
func (s *Server) serverLevel() (levels.Level, string) {
	st := &s.levels
	st.serverOnce.Do(func() {
		// recovery.helper not set in the file: the hosted model on a
		// server that has one (askwho.Chooser.Default).
		st.server = serverLevelOf(s.asking().Default(s.Config))
		b, _ := json.Marshal(st.server)
		sum := sha256.Sum256(b)
		st.serverKey = "server:" + hex.EncodeToString(sum[:8])
	})
	return st.server, st.serverKey
}

// serverLevelOf is the server's file as a level: each setting's value as
// repositories get it today, with the locks of its lock: section. The merge
// rules stay open there: the server's floor (lock.merge) is decided with
// every chain apart, as it is without levels, so it applies even while
// levels can't be read (mergeChain).
func serverLevelOf(c config.Config) levels.Level {
	merge := c.Merge
	merge.Reviewers, merge.MaxPerHour, merge.StopAfterBreak, merge.FreshBase, merge.Found = nil, 0, "", nil, nil
	merge.ApprovalCarriesOver, merge.AutoRevert = nil, nil
	merge.Rules = slices.Clone(merge.Rules)
	v := map[levels.Setting]any{
		levels.Label:               c.Tasks.Label,
		levels.Agents:              levels.AgentRange{Fewest: c.Pace.MinAgents, Most: c.Pace.MaxAgents},
		levels.AimHours:            c.Pace.TargetMergeHours,
		levels.ClaimMinutes:        c.Leases.TTLMinutes,
		levels.Mode:                c.ServerMode(), // the file's mode: (Full when unset)
		levels.MaxPerHour:          c.Merge.MergesPerHour(),
		levels.StopAfterBreak:      c.Merge.StopAfter(),
		levels.FreshBase:           c.Merge.FreshBaseOn(),
		levels.ApprovalCarriesOver: c.Merge.CarryOn(),
		levels.AutoRevert:          c.Merge.AutoRevertOn(),
		levels.FoldersFirst:        c.FoldersFirstOn(),
		levels.RerunFailedOnMain:   c.CI.RerunFailedOnMain,
		levels.Planner:             c.PlannerLevel(),
		levels.PlannerTasks:        config.CleanPlannerTasks(c.Tasks.PlannerTasks),
		// must_read.not_received: send_back unless the file says otherwise.
		levels.MustReadNotReceived: c.MustReadNotReceivedIn(),
		levels.AboutCode:           config.CleanAboutCode(c.Prompts.AboutCode), // on unless the file turns it off
		levels.SaveWork:            config.CleanSaveWork(c.SaveWork),           // off unless the file turns it on
		levels.LeftoverBranches:    config.CleanLeftover(c.LeftoverBranches),   // off unless the file turns it on
		levels.Improver:            c.ImproverLevel(),
		levels.QA:                  c.QALevel(),
		levels.QAURL:               c.QAAddress(), // empty: the deploy fact's address
		levels.Security:            c.SecurityLevel(),
		levels.Triage:              c.TriageLevel(),
		levels.Ideas:               c.IdeasLevel(),
		// suggestions.apply: auto unless the file says ask (or something
		// Mergepace can't read, which counts as ask).
		levels.SuggestionsApply: c.SuggestionsApply(),
		// suggestions.ranges: the file's ranges that can be tried (#553);
		// none set tries nothing.
		levels.SuggestionsRanges: c.Suggestions.Ranges.Usable(),
		// Recovery (docs/design/recovery): the file's values in force.
		levels.RecoveryMode:    c.RecoveryMode(),
		levels.RecoveryHelper:  levels.HelperValue(c.RecoveryHelper()),
		levels.RecoveryAfter:   c.RecoveryAfterMinutes(),
		levels.RecoveryActions: c.RecoveryActionsADay(),
		levels.RecoveryChecks:  c.RecoveryChecksAMonth(),
		// Errors from the app (docs/design/errors): the file's values,
		// each the strictest when it can't be read.
		levels.AppErrorsAct: config.CleanAppErrorsAct(c.AppErrors.Act),
		// What the helper may see: always names at the server. Only an
		// organization admin lets it see an error's text, for its own
		// repositories (#577), so the server's file can't turn it on for
		// everyone.
		levels.AppErrorsHelperSees: config.AppErrorsNames,
		levels.AppErrorsTasksIn:    config.CleanAppErrorsTasksIn(c.AppErrors.TasksIn),
		levels.Merge:               merge,
		levels.ReviewParallel:      settings.DefaultReviewParallel, // the server's file has no Reviewers at once
		levels.StartsPaused:        false,
	}
	v[levels.Train], v[levels.TrainSize] = levels.TrainInForce(c)
	v[levels.TrainsAtOnce] = levels.TrainsAtOnceInForce(c)
	v[levels.TrustedStatuses] = levels.TrustedStatusesInForce(c) // none trusted unless the file lists some
	if n := c.Pace.DailyStarts; n >= 1 && n <= settings.MaxDailyStarts {
		// 0 is "not set" (the dispatcher's default then).
		v[levels.StartBudget] = n
	}
	if len(c.Merge.Reviewers) > 0 {
		v[levels.Reviewers] = slices.Clone(c.Merge.Reviewers)
	}
	if det := (levels.Detection{BranchPrefixes: slices.Clone(c.Agents.BranchPrefixes), Authors: slices.Clone(c.Agents.Authors)}); len(det.BranchPrefixes)+len(det.Authors) > 0 {
		v[levels.AgentDetection] = det
	}
	if c.Agents.BranchName != "" {
		v[levels.BranchName] = c.Agents.BranchName
	}
	if len(c.Agents.BranchTypes) > 0 {
		v[levels.BranchTypes] = maps.Clone(c.Agents.BranchTypes)
	}
	if len(c.Routing.OneAtATime) > 0 {
		v[levels.OneAtATime] = slices.Clone(c.Routing.OneAtATime)
	}
	if x := c.PRChecklist.Clean(); !x.IsZero() {
		v[levels.PRChecklist] = x
	}
	if len(c.Kinds) > 0 {
		// kinds: none unless the file lists some; they add up below.
		v[levels.Kinds] = slices.Clone(c.Kinds)
	}
	l := levels.Level{Ref: levels.Ref{Kind: levels.Server, Name: "this server"}, Settings: map[levels.Setting]levels.Entry{}}
	for name, val := range v {
		l.Settings[name] = levels.Entry{Value: val}
	}
	for _, ls := range config.LockSettings {
		name := levels.Setting(ls.Name)
		if _, ok := levels.Lookup(name); !ok {
			continue // a setting levels don't hold yet
		}
		e := l.Settings[name]
		switch c.Lock.Mode(ls.Name) {
		case config.LockOpen:
			continue
		case config.LockStricter:
			e.Lock = levels.Stricter
		default:
			e.Lock = levels.Locked // locked, or a mode Mergepace can't read
		}
		l.Settings[name] = e
	}
	return l
}

// effectiveConfig is cfg, the settings in force for a repository from its
// saved settings, with the settings levels hold replaced by eff's: the task
// label, agents at the same time, Agent starts a day, the merge aim, the
// claim length, agent
// detection, the planner, improver, QA tester (and its app address),
// security reviewer, triage agent and ideas, the merge train and its size,
// the trusted CI statuses (ci.trusted_statuses), one pull request at a time
// (routing.one_at_a_time), and the merge rules (the set
// in force, its risky-files list filled in, with its trusted reviewer
// accounts and the brake). off is the found risky files turned off in force.
// With no merge rules in force it refuses: nothing may merge on none.
func effectiveConfig(cfg config.Config, eff levels.Effective) (out config.Config, off []string, err error) {
	str := func(s levels.Setting) (string, bool) {
		r := eff.Get(s)
		v, ok := r.Value.(string)
		return v, r.Set && ok
	}
	if v, ok := str(levels.Label); ok {
		cfg.Tasks.Label = v
	}
	if r, ok := eff.Get(levels.Agents).Value.(levels.AgentRange); ok && eff.Get(levels.Agents).Set {
		cfg.Pace.MinAgents, cfg.Pace.MaxAgents = r.Fewest, r.Most
	}
	if h, ok := eff.Get(levels.AimHours).Value.(float64); ok && eff.Get(levels.AimHours).Set {
		cfg.Pace.TargetMergeHours = h
	}
	if m, ok := eff.Get(levels.ClaimMinutes).Value.(int); ok && eff.Get(levels.ClaimMinutes).Set {
		cfg.Leases.TTLMinutes = m
	}
	if n, ok := eff.Get(levels.StartBudget).Value.(int); ok && eff.Get(levels.StartBudget).Set {
		cfg.Pace.DailyStarts = n
	}
	if n, ok := eff.Get(levels.MaxOpenPerFolder).Value.(int); ok && eff.Get(levels.MaxOpenPerFolder).Set {
		cfg.Pace.MaxOpenPerFolder = n
	}
	// The server's is the first level of eff: never the saved row's, whose
	// copy isn't kept up to date once levels hold it.
	checklist, _ := eff.Get(levels.PRChecklist).Value.(prchecks.Settings)
	cfg.PRChecklist = checklist.Clean()
	det, _ := eff.Get(levels.AgentDetection).Value.(levels.Detection)
	cfg.Agents.BranchPrefixes, cfg.Agents.Authors = slices.Clone(det.BranchPrefixes), slices.Clone(det.Authors)
	if v, ok := str(levels.BranchName); ok && v != "" {
		cfg.Agents.BranchName = v
	}
	if r := eff.Get(levels.BranchTypes); r.Set {
		if m, ok := r.Value.(map[string]string); ok {
			merged := maps.Clone(cfg.Agents.BranchTypes)
			if merged == nil {
				merged = map[string]string{}
			}
			maps.Copy(merged, m)
			cfg.Agents.BranchTypes = merged
		}
	}
	if v, ok := str(levels.Planner); ok {
		cfg.Planner = v
	}
	if v, ok := str(levels.Improver); ok {
		cfg.Improver = v
	}
	if v, ok := str(levels.QA); ok {
		cfg.QA = v
	}
	if v, ok := str(levels.QAURL); ok {
		cfg.QAURL = v
	}
	if v, ok := str(levels.Security); ok {
		cfg.Security = v
	}
	if v, ok := str(levels.RecoveryMode); ok {
		cfg.Recovery.Mode = v
	}
	if v, ok := str(levels.RecoveryHelper); ok {
		cfg.Recovery.Helper, cfg.Recovery.Connection = levels.SplitHelper(v)
	}
	for set, to := range map[levels.Setting]*int{levels.RecoveryAfter: &cfg.Recovery.AfterMinutes,
		levels.RecoveryActions: &cfg.Recovery.ActionsADay, levels.RecoveryChecks: &cfg.Recovery.ChecksAMonth} {
		if r := eff.Get(set); r.Set {
			if n, ok := r.Value.(int); ok {
				*to = n
			}
		}
	}
	if v, ok := str(levels.AppErrorsAct); ok {
		cfg.AppErrors.Act = config.CleanAppErrorsAct(v)
	}
	if v, ok := str(levels.AppErrorsTasksIn); ok {
		cfg.AppErrors.TasksIn = config.CleanAppErrorsTasksIn(v)
	}
	// What the helper may see comes from the levels only, never from a
	// file: names unless a level an organization admin saved says text
	// (#577), and names for a value that can't be read.
	cfg.AppErrors.HelperSees = config.AppErrorsNames
	if v, ok := str(levels.AppErrorsHelperSees); ok {
		cfg.AppErrors.HelperSees = config.CleanAppErrorsSees(v)
	}
	if v, ok := str(levels.Triage); ok {
		cfg.Triage = v
	}
	if v, ok := str(levels.Ideas); ok {
		cfg.Ideas = v
	}
	if r := eff.Get(levels.Train); r.Set {
		// Resolve refuses nothing here: a value it can't read is off
		// already, and anything else counts as off too (fail closed).
		v, ok := r.Value.(string)
		if !ok {
			v = config.TrainOff
		}
		cfg.Train.Mode = v
	}
	if n, ok := eff.Get(levels.TrainSize).Value.(int); ok && eff.Get(levels.TrainSize).Set {
		cfg.Train.Size = n
	}
	if r := eff.Get(levels.TrainsAtOnce); r.Set {
		// A value that isn't one counts as 1 (fail closed).
		v, ok := r.Value.(string)
		if !ok || config.TrainsAtOnceError(v) != nil {
			v = "1"
		}
		cfg.Train.AtOnce = v
	}
	if r := eff.Get(levels.TrustedStatuses); r.Set {
		// Resolve gives a list it can't read as none already; anything
		// else that isn't a list trusts no status either (fail closed).
		l, _ := r.Value.([]config.TrustedStatus)
		cfg.CI.TrustedStatuses = config.TrustedStatusesIn(l)
	}
	if len(eff.MergeSets) == 0 {
		return config.Config{}, nil, &levelsUnusableError{err: errors.New("no merge rules are in force. Set them on the Merging page.")}
	}
	cfg.Merge = setPolicy(eff.MergeSets[len(eff.MergeSets)-1])
	if n, ok := eff.Get(levels.MaxPerHour).Value.(int); ok && eff.Get(levels.MaxPerHour).Set {
		cfg.Merge.MaxPerHour = n
	}
	if v, ok := str(levels.StopAfterBreak); ok {
		cfg.Merge.StopAfterBreak = v
	}
	if r := eff.Get(levels.FreshBase); r.Set {
		on, ok := r.Value.(bool)
		// Resolve refuses a value it can't use; one that isn't a yes or
		// no anyway counts as on (fail closed).
		on = on || !ok
		cfg.Merge.FreshBase = &on
	}
	if r := eff.Get(levels.FoldersFirst); r.Set {
		// Resolve refuses a value it can't use; one that isn't a yes or
		// no anyway counts as on (fail closed).
		on, ok := r.Value.(bool)
		on = on || !ok
		cfg.Routing.FoldersFirst = &on
	}
	if r := eff.Get(levels.RerunFailedOnMain); r.Set {
		// Resolve refuses a value it can't use; one that isn't a yes or
		// no anyway counts as off (fail closed): the re-run writes to the
		// repository's CI.
		on, ok := r.Value.(bool)
		cfg.CI.RerunFailedOnMain = on && ok
		// A level's value, on or off, leaves nothing to Mergepace's
		// default (#1918).
		cfg.CI.RerunFailedOnMainSet = true
	}
	cfg.CI.RerunFailedOnMainHeldOff = !cfg.CI.RerunFailedOnMain && heldOff(eff.Get(levels.RerunFailedOnMain))
	for k, field := range map[levels.Setting]**bool{levels.ApprovalCarriesOver: &cfg.Merge.ApprovalCarriesOver, levels.AutoRevert: &cfg.Merge.AutoRevert} {
		if r := eff.Get(k); r.Set {
			// Off by default (approval carry-over, auto-revert): Resolve
			// refuses a value it can't use; one that isn't a yes or no
			// anyway counts as off (fail closed).
			on, ok := r.Value.(bool)
			on = on && ok
			*field = &on
		}
	}
	if r := eff.Get(levels.OneAtATime); r.Set {
		l, _ := r.Value.([]string) // Resolve refuses a list it can't use
		cfg.Routing.OneAtATime = slices.Clone(l)
	}
	off, _ = eff.Get(levels.RiskyFoundOff).Value.([]string)
	return cfg, off, nil
}

// setPolicy is a merge set's rules as decided: its risky-files list filled
// in where they say @risky, and its trusted reviewer accounts.
func setPolicy(set levels.MergeSet) mergerule.Policy {
	p := set.Policy.WithRiskyFiles(set.RiskyFiles)
	p.Reviewers = slices.Clone(set.Reviewers)
	return p
}

// routerEffective is route.Router.Effective: cfg with the settings at levels
// in force for repo, read for its current ID.
func (s *Server) routerEffective(repo string, cfg config.Config) (config.Config, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pageWait(levelsReadWait))
	defer cancel()
	if !s.levelsOn(ctx) {
		return cfg, nil
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return cfg, err
	}
	out, _, err := effectiveConfig(cfg, lv.eff)
	return s.withServerAgents(out), err
}

// savedInForce is repoConfigSaved with the settings at levels in force
// once the switch is on (agent detection and the task label included),
// reading no found entries: for telling agents' pull requests from
// people's, and tasks by their label, as events come in.
func (s *Server) savedInForce(ctx context.Context, repo string) (config.Config, error) {
	if !s.levelsOn(ctx) {
		return s.repoConfigSaved(ctx, repo)
	}
	rid := s.readRepoID(ctx, repo)
	cfg := s.Config
	var err error
	if s.Settings != nil {
		if cfg, _, err = s.savedConfigAt(repo, rid); settingsStop(err) {
			return cfg, err
		}
	}
	lv, lerr := s.readLevels(ctx, repo, rid)
	if lerr != nil {
		return config.Config{}, lerr
	}
	if lv == nil {
		return cfg, err
	}
	out, _, lerr := effectiveConfig(cfg, lv.eff)
	if lerr != nil {
		return config.Config{}, lerr
	}
	return s.withServerAgents(out), err
}

// serverDetection is the server's agent lists (its .mergepace.yml).
func serverDetection(c config.Config) levels.Detection {
	return levels.Detection{BranchPrefixes: c.Agents.BranchPrefixes, Authors: c.Agents.Authors}
}

// withServerAgents is cfg, the settings in force at levels, with the
// server's agent lists added to the agent detection in force. A level
// keeps only what it adds to the server's lists (levels.Copy: "whoever
// reads levels adds the server's lists to the value in force"), so without
// this a repository that adds one prefix would stop counting the server's
// (claude/ and the rest) as agents': looser, and never asked for.
func (s *Server) withServerAgents(cfg config.Config) config.Config {
	d := serverDetection(s.Config).Add(levels.Detection{BranchPrefixes: cfg.Agents.BranchPrefixes, Authors: cfg.Agents.Authors})
	cfg.Agents.BranchPrefixes, cfg.Agents.Authors = d.BranchPrefixes, d.Authors
	return cfg
}

// heldOff reports whether a level holds a yes-or-no setting off, so the
// repository's own file can't turn it on: a lock on it, or a "stricter"
// level (the one the value is from, or one above) whose value is not a yes (fail closed: a value that isn't a
// yes counts as holding it off).
func heldOff(r levels.Resolved) bool {
	if r.LockedBy != nil || r.FromLock == levels.Stricter {
		return true
	}
	for _, f := range r.Floors {
		if on, ok := f.Value.(bool); !ok || !on {
			return true
		}
	}
	return false
}
