package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/safe"
)

// Host is the code host name stored next to a repository's ID: "github.com"
// for the public API, or the server's host name for GitHub Enterprise
// Server (e.g. "ghe.example.com"). It is "" when the API address can't be
// read.
func (c *Client) Host() string { return HostOf(c.BaseURL) }

// PublicHost is Host for GitHub's own service (github.com), not a server
// someone runs themselves.
const PublicHost = "github.com"

// HostOf is Host for an API address.
func HostOf(apiURL string) string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if h == "api.github.com" {
		return PublicHost
	}
	return h
}

// RepoID returns a repository's stable ID as text (the form stored with
// settings, launchers and access keys). A repository GitHub doesn't show (deleted,
// or the app isn't installed on it) gives ErrNoRepo.
func (c *Client) RepoID(ctx context.Context, owner, name string) (string, error) {
	id, _, err := c.RepoIDCreated(ctx, owner, name)
	return id, err
}

// RepoIDCreated is RepoID with the repository's creation time from the same
// answer (zero when GitHub gave none).
func (c *Client) RepoIDCreated(ctx context.Context, owner, name string) (string, time.Time, error) {
	if !ValidRepo(owner, name) {
		return "", time.Time{}, ErrNoRepo
	}
	r, err := c.GetRepo(ctx, owner, name)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return "", time.Time{}, ErrNoRepo
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if r.ID <= 0 {
		return "", time.Time{}, errors.New("github: the repository's ID was missing from GitHub's answer; try again later")
	}
	return strconv.FormatInt(r.ID, 10), r.CreatedAt, nil
}

// RepoByID reads the repository with id (as RepoID gives it) by its ID,
// whatever its name is now: a name another repository took over, or a
// rename, can't make it answer for another repository. A repository GitHub
// doesn't show (deleted, or the app isn't installed on it) and an id that
// isn't one give ErrNoRepo; an answer for another ID is an error.
func (c *Client) RepoByID(ctx context.Context, id string) (Repo, error) {
	return readByID(id, func(path string, out any) error { return c.get(ctx, path, out) })
}

// RepoByIDAs is RepoByID read with the token of the repository owner/name,
// the name id was found under. With a GitHub App only that token sees a
// private repository: read by its ID alone, it isn't there.
func (c *Client) RepoByIDAs(ctx context.Context, owner, name, id string) (Repo, error) {
	return readByID(id, func(path string, out any) error { return c.getForRepo(ctx, owner, name, path, out) })
}

// readByID is the repository with id, as get reads its path.
func readByID(id string, get func(path string, out any) error) (Repo, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
	if err != nil || n <= 0 {
		return Repo{}, ErrNoRepo
	}
	var r Repo
	err = get("/repositories/"+strconv.FormatInt(n, 10), &r)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return Repo{}, ErrNoRepo
	}
	if err != nil {
		return Repo{}, err
	}
	if r.ID != n {
		return Repo{}, errors.New("github: the answer named another repository than the ID asked for; try again later")
	}
	return r, nil
}

// Errors from RepoID and RepoIDs.Current.
var (
	ErrNoRepo = errors.New("github: no such repository, or the Mergepace app isn't installed on it")
	// ErrIDUnknown: the repository's current ID couldn't be read. Its
	// settings, launchers and access keys must not be used until it can (fail
	// closed).
	ErrIDUnknown = errors.New("Mergepace can't read this repository's ID from GitHub right now, so its settings, launchers and access keys aren't used. Check that GitHub is reachable and the app is installed, then try again.")
)

// Limits of RepoIDs.
const (
	// RepoIDTTL is how long an ID read from GitHub is trusted before it is
	// read again, so a repository deleted and replaced under the same name
	// is seen within this time even without a webhook. IDs don't change,
	// and the webhooks that say one might (a repository deleted, renamed
	// or transferred, the app removed from it) drop it at once (Forget,
	// ForgetID, Set), so it is long: few reads, and settings, launchers
	// and merges keep working while GitHub's API budget is low.
	RepoIDTTL = time.Hour
	// NoRepoTTL is how long "no such repository" is kept, so calls for a
	// name GitHub doesn't show don't each ask GitHub again. It is short:
	// a repository the app was just installed on is seen soon even when
	// no webhook says so.
	NoRepoTTL = time.Minute
	// MaxRepoIDs bounds the names kept; the oldest are dropped first.
	MaxRepoIDs = 10000
	// maxRepoIDLoads bounds the reads from GitHub running at once.
	maxRepoIDLoads = 16

	// UnsharedTTL is how long a kept ID is trusted while this copy can't
	// read the IDs the other server copies dropped (Shared set, and no
	// SyncDrops succeeded within DropSyncedFor): as long as IDs were kept
	// before webhooks dropped them, so a copy cut off from the database
	// sees a repository replaced under the same name as soon as it did
	// then.
	UnsharedTTL = 5 * time.Minute
	// DropSyncEvery is about how often RunDrops reads the IDs the other
	// copies dropped, spread by up to a quarter either way.
	DropSyncEvery = 5 * time.Second
	// DropSyncedFor is how long after a SyncDrops that succeeded a kept ID
	// older than UnsharedTTL may still be used.
	DropSyncedFor = 30 * time.Second
	// DropLookback: each SyncDrops reads the drops written since the last
	// one that succeeded, less this, so a drop committed late or written
	// by a copy whose clock is a little behind is still seen.
	DropLookback = 2 * time.Minute
	// DropBackstop is about how often RunDrops reads the dropped IDs while
	// this copy is told of drops (Listening, Wake): the read only makes up
	// for a notice that was lost, spread by up to a quarter either way.
	DropBackstop = time.Minute
	// DropSyncedForListening is DropSyncedFor while told of drops: three
	// backstop reads may fail before a kept ID older than UnsharedTTL stops
	// being used.
	DropSyncedForListening = 3 * DropBackstop
	// dropPage is the most drops one read returns, and maxDropPages the
	// most reads one SyncDrops makes; past that it fails (fail closed:
	// kept IDs are trusted only for UnsharedTTL until one succeeds).
	dropPage     = 1000
	maxDropPages = 50
	// dropPruneEvery is about how often RunDrops deletes drops too old to
	// matter (older than RepoIDTTL and DropLookback: no copy trusts an ID
	// read before them).
	dropPruneEvery = 10 * time.Minute
)

// RepoIDDrop is one dropped repository name or ID, shared between server
// copies (#3163): a webhook reaches one copy, and every other copy must
// forget the kept ID too.
type RepoIDDrop struct {
	// Seq orders the drops (set by the store).
	Seq int64
	// Name is the repository (owner/name), or "" when only ID is dropped.
	Name string
	// ID is the repository's ID, or "" when only Name is dropped.
	ID string
	// At is when it was dropped.
	At time.Time
}

// RepoIDDropStore keeps the dropped names and IDs every server copy reads
// (one code host's: the caller binds the host).
type RepoIDDropStore interface {
	// AddRepoIDDrops writes drops.
	AddRepoIDDrops(ctx context.Context, drops []RepoIDDrop) error
	// RepoIDDropsSince returns at most max drops with At at or after since
	// and Seq after afterSeq, by Seq.
	RepoIDDropsSince(ctx context.Context, since time.Time, afterSeq int64, max int) ([]RepoIDDrop, error)
	// DeleteRepoIDDropsBefore deletes the drops with At before before.
	DeleteRepoIDDropsBefore(ctx context.Context, before time.Time) error
}

// RepoIDs maps repository names (owner/name, any case) to their current
// IDs on one code host, read from GitHub and kept for RepoIDTTL. It fails
// closed: Current never answers with an ID it couldn't confirm within
// RepoIDTTL, so a name taken over by another repository can't use the old
// repository's settings, launchers or tokens. Safe for concurrent use.
type RepoIDs struct {
	// Fetch reads a repository's current ID (Client.RepoID).
	Fetch func(ctx context.Context, owner, name string) (string, error)
	// FetchCreated, when set, is used instead of Fetch and also gives the
	// repository's creation time (zero when the host gives none), kept with
	// the ID for Created. Nil: no creation time is known.
	FetchCreated func(ctx context.Context, owner, name string) (string, time.Time, error)
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// Shared, when set (several server copies share a database), carries
	// the names and IDs dropped (Drop) to every copy (SyncDrops). While
	// this copy can't read them, a kept ID is trusted only for
	// UnsharedTTL (fail closed). Nil: this copy is the only one.
	Shared RepoIDDropStore
	// Log gets DropsDue's failures to delete old drops (slog.Default
	// when nil).
	Log *slog.Logger

	mu      sync.Mutex
	byName  map[string]repoIDEntry
	loading map[string]*repoIDLoad
	slots   chan struct{} // one per read from GitHub running
	// synced is when the last SyncDrops that succeeded started (zero
	// before one did).
	synced time.Time
	// applied is the drops SyncDrops already acted on (Seq to At), so a
	// drop read again isn't acted on twice; those older than the next
	// read's start are let go.
	applied map[int64]time.Time
	// listening: this copy is told when other copies drop IDs (Wake), so
	// it reads them every DropBackstop and trusts a read for
	// DropSyncedForListening.
	listening bool
	// wake asks RunDrops to read the drops now (made on first use).
	wake chan struct{}
	// pruneAt is when DropsDue next deletes drops too old to matter
	// (zero before its first run).
	pruneAt time.Time

	syncMu sync.Mutex // one SyncDrops at a time
}

type repoIDEntry struct {
	id   string    // "" for "no such repository" (ErrNoRepo)
	name string    // as GitHub writes it
	at   time.Time // when it was read
	// created is the repository's creation time, known only when
	// createdKnown (read with the ID; zero then means the host gave none).
	created      time.Time
	createdKnown bool
	// exp is when it is read again: RepoIDTTL after at, less up to a fifth
	// at random, so names read together aren't all read again at once.
	exp time.Time
}

func (e repoIDEntry) fresh(now time.Time) bool { return now.Before(e.exp) && !e.at.After(now) }

// usableLocked says whether e may be used now: fresh and, with Shared,
// read within UnsharedTTL or the other copies' drops read within
// DropSyncedFor. "No such repository" needs no such check: it refuses.
func (r *RepoIDs) usableLocked(e repoIDEntry, now time.Time) bool {
	if !e.fresh(now) {
		return false
	}
	if r.Shared == nil || e.id == "" || now.Sub(e.at) < UnsharedTTL {
		return true
	}
	synced := DropSyncedFor
	if r.listening {
		synced = DropSyncedForListening
	}
	return !r.synced.IsZero() && now.Sub(r.synced) < synced && !r.synced.Before(e.at)
}

type repoIDLoad struct {
	done chan struct{}
	id   string
	err  error
	// stale: Set or Forget changed the name while this read ran, so its
	// answer may be older than theirs and isn't kept.
	stale bool
}

func (r *RepoIDs) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Current returns repo's current ID. It reads it from GitHub when the kept
// one is older than RepoIDTTL (or can't be used: see Shared); when that fails it returns ErrNoRepo (no
// such repository, kept for NoRepoTTL) or ErrIDUnknown, never an older ID.
func (r *RepoIDs) Current(ctx context.Context, repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !ValidRepo(owner, name) {
		return "", ErrNoRepo
	}
	k := strings.ToLower(repo)
	r.mu.Lock()
	if e, ok := r.byName[k]; ok && r.usableLocked(e, r.now()) {
		r.mu.Unlock()
		if e.id == "" {
			return "", ErrNoRepo
		}
		return e.id, nil
	}
	if r.loading == nil {
		r.loading = map[string]*repoIDLoad{}
		r.slots = make(chan struct{}, maxRepoIDLoads)
	}
	l, waiting := r.loading[k]
	if !waiting {
		l = &repoIDLoad{done: make(chan struct{})}
		r.loading[k] = l
	}
	r.mu.Unlock()
	if !waiting {
		safe.Go("repository ID", func() { r.load(k, owner, name, l) })
	}
	select {
	case <-l.done:
		return l.id, l.err
	case <-ctx.Done():
		return "", ErrIDUnknown
	}
}

// Cached is repo's kept ID, without reading GitHub: the ID when one read
// within RepoIDTTL is kept, ErrNoRepo when "no such repository" is kept,
// else ErrIDUnknown. For pages that must not read the code host (Your
// repositories); like Current, it never answers with an older ID.
func (r *RepoIDs) Cached(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !ValidRepo(owner, name) {
		return "", ErrNoRepo
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byName[strings.ToLower(repo)]
	switch {
	case !ok || !r.usableLocked(e, r.now()):
		return "", ErrIDUnknown
	case e.id == "":
		return "", ErrNoRepo
	}
	return e.id, nil
}

// load reads one name's ID, once for every caller waiting on it.
// errRepoIDPanicked is a read of a repository's ID that panicked.
var errRepoIDPanicked = errors.New("github: reading the repository ID panicked")

func (r *RepoIDs) load(k, owner, name string, l *repoIDLoad) {
	defer close(l.done)
	var id string
	var created time.Time
	err := errors.New("github: no way to read repository IDs is set")
	if r.Fetch != nil || r.FetchCreated != nil {
		// Its own time limit, so one caller giving up doesn't fail the
		// others waiting on the same answer.
		// Waiting for a free slot counts towards it.
		// Urgent: settings, launchers, access keys and merge checks all
		// need the ID, so it is read in the budget's last 5% too (one call
		// per name per RepoIDTTL); it is still trusted only for RepoIDTTL.
		ctx, cancel := context.WithTimeout(integration.WithPriority(context.Background(), integration.Urgent), time.Minute)
		select {
		case r.slots <- struct{}{}:
			// A read that panics gives its slot back and answers its
			// waiters "ID unknown", like any failed read.
			if safe.Do("repository ID", func() {
				if r.FetchCreated != nil {
					id, created, err = r.FetchCreated(ctx, owner, name)
				} else {
					id, err = r.Fetch(ctx, owner, name)
				}
			}) {
				id, err = "", errRepoIDPanicked
			}
			<-r.slots
		case <-ctx.Done():
			err = ctx.Err()
		}
		cancel()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.loading, k)
	switch {
	case l.stale:
		// Set or Forget said newer: keep theirs, answer with it.
		if e, ok := r.byName[k]; ok && r.usableLocked(e, r.now()) && e.id != "" {
			l.id = e.id
		} else {
			l.err = ErrIDUnknown
		}
	case errors.Is(err, ErrNoRepo):
		r.noRepoLocked(k, owner+"/"+name)
		l.err = ErrNoRepo
	case err != nil || id == "":
		// The kept ID (if any) is too old to trust: forget it.
		delete(r.byName, k)
		l.err = ErrIDUnknown
	default:
		// Other names with this ID stay: GitHub answers for an old name
		// of a renamed repository too, and both are that repository.
		r.setLocked(k, owner+"/"+name, id, false)
		if r.FetchCreated != nil {
			e := r.byName[k]
			e.created, e.createdKnown = created, true
			r.byName[k] = e
		}
		l.id = id
	}
}

// Set records that repo has id now, as GitHub just said (the installation's
// repository list, or a repository webhook). Another name holding the same
// ID is dropped: a repository has one name at a time.
func (r *RepoIDs) Set(repo, id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := strings.ToLower(repo)
	r.staleLocked(k)
	// The creation time read for this ID stays: it is the same repository.
	prev := r.byName[k]
	r.setLocked(k, repo, id, true)
	if prev.id == id && prev.createdKnown {
		e := r.byName[k]
		e.created, e.createdKnown = prev.created, true
		r.byName[k] = e
	}
}

// Created is when repo was created, from what is kept (never a wait on the
// code host): known is false while it isn't kept, and a read of it then
// starts in the background, so a later call knows. Without FetchCreated no
// creation time is ever known, and it answers (zero, true): nothing to
// compare with, as before. A zero time with known true: the host gave none.
func (r *RepoIDs) Created(repo string) (created time.Time, known bool) {
	if r.FetchCreated == nil {
		return time.Time{}, true
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !ValidRepo(owner, name) {
		return time.Time{}, false
	}
	k := strings.ToLower(repo)
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.byName[k]; ok && e.id != "" && e.createdKnown && r.usableLocked(e, r.now()) {
		return e.created, true
	}
	if _, waiting := r.loading[k]; !waiting {
		if r.loading == nil {
			r.loading = map[string]*repoIDLoad{}
			r.slots = make(chan struct{}, maxRepoIDLoads)
		}
		l := &repoIDLoad{done: make(chan struct{})}
		r.loading[k] = l
		safe.Go("repository ID", func() { r.load(k, owner, name, l) })
	}
	return time.Time{}, false
}

// HistorySince is the earliest time a saved event can be repo's own (#346).
// known is false while its creation time isn't kept yet (a read of it has
// started): a page then shows no history, as none of it can be told from
// another repository's. A nil r, or a zero time with known: nothing to cut.
func (r *RepoIDs) HistorySince(repo string) (since time.Time, known bool) {
	if r == nil {
		return time.Time{}, true
	}
	return r.Created(repo)
}

// staleLocked marks a read of k running now as older than what was just
// said about k.
func (r *RepoIDs) staleLocked(k string) {
	if l := r.loading[k]; l != nil {
		l.stale = true
	}
}

// setLocked keeps id for k; dropOthers drops other names with the same ID.
func (r *RepoIDs) setLocked(k, name, id string, dropOthers bool) {
	if r.byName == nil {
		r.byName = map[string]repoIDEntry{}
	}
	if dropOthers {
		for other, e := range r.byName {
			if e.id != "" && e.id == id && other != k {
				delete(r.byName, other)
			}
		}
	}
	if _, ok := r.byName[k]; !ok && len(r.byName) >= MaxRepoIDs {
		r.dropOldestLocked()
	}
	now := r.now()
	ttl := RepoIDTTL - time.Duration(rand.Int64N(int64(RepoIDTTL/5)+1))
	r.byName[k] = repoIDEntry{id: id, name: name, at: now, exp: now.Add(ttl)}
}

// noRepoLocked keeps "no such repository" for k, for NoRepoTTL.
func (r *RepoIDs) noRepoLocked(k, name string) {
	if r.byName == nil {
		r.byName = map[string]repoIDEntry{}
	}
	if _, ok := r.byName[k]; !ok && len(r.byName) >= MaxRepoIDs {
		r.dropOldestLocked()
	}
	now := r.now()
	r.byName[k] = repoIDEntry{name: name, at: now, exp: now.Add(NoRepoTTL)}
}

// dropOldestLocked forgets the names too old to be used, or else the one
// read longest ago.
func (r *RepoIDs) dropOldestLocked() {
	n := len(r.byName)
	now := r.now()
	for k, e := range r.byName {
		if !e.fresh(now) {
			delete(r.byName, k)
		}
	}
	if len(r.byName) < n {
		return
	}
	var oldest string
	var at time.Time
	for k, e := range r.byName {
		if oldest == "" || e.at.Before(at) {
			oldest, at = k, e.at
		}
	}
	delete(r.byName, oldest)
}

// Forget drops what is kept about repo (it was deleted, renamed away or the
// app was removed from it), so the next Current reads GitHub again. Only
// this copy forgets it: Drop tells the others too.
func (r *RepoIDs) Forget(repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgetLocked([]string{repo}, nil)
}

// ForgetID drops every name kept with id: the repository with that ID was
// deleted, renamed, transferred or the app was removed from it. GitHub
// still answers for a renamed repository's old names, so they may hold the
// ID too; each is read again on its next Current. An empty id drops
// nothing. Only this copy forgets it: Drop tells the others too.
func (r *RepoIDs) ForgetID(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgetLocked(nil, map[string]bool{id: true})
}

// forgetLocked drops names and every name kept with one of ids, in one
// pass over the kept names however many IDs there are. Empty IDs drop
// nothing.
func (r *RepoIDs) forgetLocked(names []string, ids map[string]bool) {
	for _, n := range names {
		k := strings.ToLower(n)
		r.staleLocked(k)
		delete(r.byName, k)
	}
	delete(ids, "")
	if len(ids) == 0 {
		return
	}
	for k, e := range r.byName {
		if ids[e.id] {
			r.staleLocked(k)
			delete(r.byName, k)
		}
	}
}

// Drop forgets names and the names kept with ids here, at once, and with
// Shared writes them for the other server copies, which forget them on
// their next SyncDrops. They are forgotten here even when the write fails;
// the error then says the other copies may still use them, so the caller
// can have the change sent again. Empty names and IDs are left out.
func (r *RepoIDs) Drop(ctx context.Context, names, ids []string) error {
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	r.mu.Lock()
	r.forgetLocked(names, set)
	now := r.now()
	r.mu.Unlock()
	if r.Shared == nil {
		return nil
	}
	var drops []RepoIDDrop
	for _, n := range names {
		if n != "" {
			drops = append(drops, RepoIDDrop{Name: n, At: now})
		}
	}
	for _, id := range ids {
		if id != "" {
			drops = append(drops, RepoIDDrop{ID: id, At: now})
		}
	}
	if len(drops) == 0 {
		return nil
	}
	if err := r.Shared.AddRepoIDDrops(ctx, drops); err != nil {
		return fmt.Errorf("github: couldn't tell the other server copies to forget repository IDs: %w", err)
	}
	return nil
}

// SyncDrops forgets here what the other server copies dropped (Drop) since
// the last SyncDrops that succeeded, less DropLookback (at most RepoIDTTL
// back: no kept ID is older). Each drop is acted on once. While it fails,
// kept IDs are trusted only for UnsharedTTL (usableLocked). Without Shared
// it does nothing.
func (r *RepoIDs) SyncDrops(ctx context.Context) error {
	if r.Shared == nil {
		return nil
	}
	r.syncMu.Lock()
	defer r.syncMu.Unlock()
	start := r.now()
	since := start.Add(-RepoIDTTL)
	r.mu.Lock()
	if !r.synced.IsZero() {
		since = later(since, r.synced.Add(-DropLookback))
	}
	r.mu.Unlock()
	var after int64
	for page := 0; ; page++ {
		if page == maxDropPages {
			return fmt.Errorf("github: more than %d repository IDs dropped since %s; kept IDs are trusted for %s until they can all be read", dropPage*maxDropPages, since.UTC().Format(time.RFC3339), UnsharedTTL)
		}
		drops, err := r.Shared.RepoIDDropsSince(ctx, since, after, dropPage)
		if err != nil {
			return fmt.Errorf("github: couldn't read the repository IDs other server copies dropped: %w", err)
		}
		r.applyDrops(drops)
		if len(drops) < dropPage {
			break
		}
		after = drops[len(drops)-1].Seq
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.synced = start
	// The next read starts at start less DropLookback: older drops it
	// can't return again.
	for seq, at := range r.applied {
		if at.Before(start.Add(-DropLookback)) {
			delete(r.applied, seq)
		}
	}
	return nil
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// applyDrops forgets the drops not acted on yet.
func (r *RepoIDs) applyDrops(drops []RepoIDDrop) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.applied == nil {
		r.applied = map[int64]time.Time{}
	}
	var names []string
	ids := map[string]bool{}
	for _, d := range drops {
		if _, done := r.applied[d.Seq]; done {
			continue
		}
		r.applied[d.Seq] = d.At
		if d.Name != "" {
			names = append(names, d.Name)
		}
		if d.ID != "" {
			ids[d.ID] = true
		}
	}
	r.forgetLocked(names, ids)
}

// Wake makes RunDrops read the drops now: another copy said it dropped
// some (a notice on the "changed" channel, store.ChangedRepoIDs).
func (r *RepoIDs) Wake() {
	r.mu.Lock()
	ch := r.wakeLocked()
	r.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *RepoIDs) wakeLocked() chan struct{} {
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

// Listening says whether this copy is told when other copies drop IDs.
// While it is, RunDrops reads them every DropBackstop and a read is
// trusted for DropSyncedForListening; when it isn't (the connection that
// carries the notices is lost), DropSyncEvery and DropSyncedFor hold again
// (fail closed). Either way the drops are read now: after a gap a notice
// may have been missed.
func (r *RepoIDs) Listening(on bool) {
	r.mu.Lock()
	r.listening = on
	r.mu.Unlock()
	// Lost: read now too, so the short trust window (DropSyncedFor) is met
	// without waiting out the backstop.
	r.Wake()
}

// RunDrops runs SyncDrops about every DropSyncEvery (DropBackstop while
// Listening, and when woken: Wake), and deletes drops too
// old to matter about every dropPruneEvery, until ctx ends. Failures are
// logged when they start and when they end, not on every try. Without
// Shared it returns at once. In requests mode (MERGEPACE_BACKGROUND)
// DropsDue takes its place.
func (r *RepoIDs) RunDrops(ctx context.Context, log *slog.Logger) {
	if r.Shared == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	failing := false
	nextPrune := firstDropPrune(r.now())
	for {
		err := r.SyncDrops(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			failing = true
			log.Warn("repository IDs: can't read what other server copies dropped; kept IDs are trusted for 5 minutes until it can", "err", err)
		case err == nil && failing:
			failing = false
			log.Info("repository IDs: reading what other server copies dropped again")
		}
		if now := r.now(); !now.Before(nextPrune) {
			nextPrune = nextDropPrune(now)
			r.pruneDrops(ctx, now, log)
		}
		r.mu.Lock()
		every, wake := DropSyncEvery, r.wakeLocked()
		if r.listening {
			every = DropBackstop
		}
		r.mu.Unlock()
		t := time.NewTimer(every*3/4 + time.Duration(rand.Int64N(int64(every/2))))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// firstDropPrune is when the first deletion of old drops is due after a
// start at now: within dropPruneEvery, at random, so copies started
// together don't all delete at once.
func firstDropPrune(now time.Time) time.Time {
	return now.Add(time.Duration(rand.Int64N(int64(dropPruneEvery))))
}

// nextDropPrune is when the next deletion of old drops is due after one
// at now: about dropPruneEvery later, spread by up to half of it either way.
func nextDropPrune(now time.Time) time.Time {
	return now.Add(dropPruneEvery/2 + time.Duration(rand.Int64N(int64(dropPruneEvery))))
}

// pruneDrops deletes the drops too old to matter at now (older than
// RepoIDTTL and DropLookback: no copy trusts an ID read before them). A
// failure is logged and tried again at the next deletion.
func (r *RepoIDs) pruneDrops(ctx context.Context, now time.Time, log *slog.Logger) {
	if err := r.Shared.DeleteRepoIDDropsBefore(ctx, now.Add(-RepoIDTTL-DropLookback)); err != nil && ctx.Err() == nil {
		log.Warn("repository IDs: couldn't delete old dropped IDs; tried again later", "err", err)
	}
}

// DropsJobName names the job that reads the repository IDs other server
// copies dropped in requests mode (MERGEPACE_BACKGROUND, #4895): a
// server-wide job (one pair, repository ""), run by DropsDue. The server
// registers it as a duework.Job, as the other jobs' packages do.
const DropsJobName = "repo-id-drops"

// DropsDue is the drops job's Run (duework.Job.Run's signature): in
// requests mode the scheduler calls it instead of RunDrops's timer. It
// runs SyncDrops once, deletes drops too old to matter about every
// dropPruneEvery (as RunDrops does), and is next due DropSyncEvery later,
// RunDrops's pace. A SyncDrops that fails is returned, so the scheduler
// backs it off and logs it; meanwhile, as when RunDrops's read fails, a
// kept ID is trusted only within DropSyncedFor of the last SyncDrops that
// worked or UnsharedTTL of its read, then read from GitHub again (fail
// closed). Without Shared it does nothing and is never due again (zero:
// this copy is the only one, so there is nothing to read).
func (r *RepoIDs) DropsDue(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	if r.Shared == nil {
		return time.Time{}, nil
	}
	err := r.SyncDrops(ctx)
	r.mu.Lock()
	if r.pruneAt.IsZero() {
		r.pruneAt = firstDropPrune(now)
	}
	prune := !now.Before(r.pruneAt)
	if prune {
		r.pruneAt = nextDropPrune(now)
	}
	r.mu.Unlock()
	if prune {
		log := r.Log
		if log == nil {
			log = slog.Default()
		}
		r.pruneDrops(ctx, now, log)
	}
	return now.Add(DropSyncEvery), err
}
