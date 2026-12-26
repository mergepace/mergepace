package agenttoken

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Issued is what the server keeps about a token it made, so it can be listed
// and cancelled. Nothing in it is secret: the token itself is never kept.
type Issued struct {
	Nonce       string
	Repo        string
	By          string // who made it ("" without sign-in)
	Issued      time.Time
	Expires     time.Time
	Cancelled   time.Time // zero while it works
	CancelledBy string    // who cancelled it, for display
	// CancelledByID is the account ID of who cancelled it (0 without
	// sign-in, or for a token cancelled before it was kept).
	CancelledByID int64
	// Owned: a repository-owned key (Claims.Owned).
	Owned bool
	// Kind, Role, Repos and Parent are the worker and start key fields
	// (Claims); MakerID the maker's account ID (0 for keys saved
	// before it was kept).
	Kind    string
	Role    string
	Repos   []string
	Parent  string
	MakerID int64
	// Host, RepoID and RepoIDs are the token's repository IDs (Claims).
	// For a token made before IDs were kept they are filled in from the
	// code host (FillRepoID), and CheckFor uses them in place of the
	// token's own.
	Host    string
	RepoID  string
	RepoIDs []string
	// Group is the key's setup group (Claims.Group; "" for a key that is
	// a group of its own).
	Group string
	// LostAdmin is when Mergepace first saw an owned key's maker without
	// admin access (zero while they have it). OwnedGrace later, the key
	// stops.
	LostAdmin time.Time
	// Name is what the key is for, given when it was made (CleanName;
	// DefaultName for a key made without one, or before names were kept).
	Name string
	// Shown is a short ID that tells keys apart on screen: the first
	// ShownLen characters of Nonce, which isn't secret. Nothing of the
	// key itself is ever shown again. "" for keys made before it was kept.
	Shown string
	// LastUsed is when the key was last checked successfully (zero:
	// never since it was kept), saved at most once per UsedEvery.
	LastUsed time.Time
}

// SelfKey is the key the self-review rule counts t as (Claims.SelfKey).
func (t Issued) SelfKey() string { return selfKey(t.Group, t.Kind, t.Parent, t.Nonce) }

// MadeBy reports whether the person with account ID id (login for
// display) made t. Logins can be renamed and taken by someone else, so a
// token that records its maker's account ID compares only that; one made
// before IDs were kept (MakerID 0) compares logins until it expires. Without
// sign-in (no login, no ID) nobody made it.
func (t Issued) MadeBy(id int64, login string) bool {
	if t.MakerID != 0 {
		return id != 0 && id == t.MakerID
	}
	return login != "" && strings.EqualFold(login, t.By)
}

// OwnedGrace is how long a repository-owned key keeps working after its
// maker loses admin access (docs/design/access).
const OwnedGrace = 7 * 24 * time.Hour

// Live reports whether the token still works at now (not cancelled, not
// expired).
func (t Issued) Live(now time.Time) bool {
	return t.Cancelled.IsZero() && now.Before(t.Expires)
}

// Limits on what a Registry holds. Both count every token that hasn't
// expired, cancelled ones included, so making and cancelling tokens over and
// over can't fill the server.
const (
	MaxPerRepo = 200    // tokens made per repository in the last Lifetime
	MaxHeld    = 100000 // tokens of all repositories
	// MaxLiveStarts is how many working start keys one worker key may
	// hold per repository (one per run it is running there).
	MaxLiveStarts = 10
	// MaxRecentStarts is how many start keys one worker key may have made
	// per repository within StartLifetime, ended ones included.
	MaxRecentStarts = 100
)

// TooManyStarts reports whether a worker key (or launcher) that already
// has live working and recent start keys on a repository may make no
// more under parent. A launcher's approval keys (#2375) aren't capped by
// MaxLiveStarts: each lasts its start's whole window, ended or not, so a
// reviewer launcher reviewing more than MaxLiveStarts pull requests in
// that window would get no key for the next run and its approvals would be
// refused (#3202). They are one per start (the start's once-record) and
// still capped by MaxRecentStarts.
func TooManyStarts(live, recent int, parent string) bool {
	if recent >= MaxRecentStarts {
		return true
	}
	return live >= MaxLiveStarts && !strings.HasPrefix(parent, LauncherParentPrefix)
}

// errNotSaved: a key held only in memory (its first save failed), so the
// Backend doesn't have it yet. It is wrapped as ErrUnavailable.
var errNotSaved = errors.New("the key isn't in the database yet")

// More errors from Registry.
var (
	ErrCancelled = errors.New("access key was cancelled")
	// ErrNotListed: the key isn't in the list of keys made (a server
	// without a database restarted since, or its record is gone), so it
	// can't be told from a cancelled one and is refused (fail closed). It
	// also matches ErrCancelled.
	ErrNotListed = notListed{}
	ErrNotRead   = errors.New("saved access keys haven't been read yet")
	// ErrCancelNotQueued: a cancel asked for before the saved keys are
	// read, when maxCancelQueue cancels are queued already, so it isn't
	// kept: the person asks again once they are read. It also matches
	// ErrNotRead (try again).
	ErrCancelNotQueued = notQueued{}
	ErrUnknown         = errors.New("no such access key")
	ErrRepoFull        = errors.New("this repository has made too many access keys")
	ErrServerFull      = errors.New("this server holds too many access keys")
	// ErrTooManyStarts: the worker key already has MaxLiveStarts working
	// start keys on the repository.
	ErrTooManyStarts = errors.New("this computer's key already has too many runs going on this repository")
)

// Registry is the list of tokens made and the ones cancelled. A nil
// *Registry holds none and cancels nothing. Safe for concurrent use. With a
// Backend (UseBackend), the list lives in the database every server copy
// shares and memory keeps a copy for lists.
type Registry struct {
	// Changed, when set, is called (without the lock) after a token is made
	// or cancelled, so it can be saved soon. Set it before use.
	Changed func()
	// CurrentID, when set, reads a repository's current code host and ID
	// from the code host (both "" when they can't be read: deleted, the app
	// not installed, or the code host unreachable). Check then refuses a
	// token whose repository isn't the one with that ID (CheckFor's
	// refusals), fail closed. Set it before use.
	CurrentID func(ctx context.Context, repo string) (host, id string)
	// Log, when set, gets what goes wrong with no one to answer (cancels
	// that couldn't be queued, once per wait); slog.Default() when nil.
	// Never a key. Set it before use.
	Log *slog.Logger
	// Requests is MERGEPACE_BACKGROUND=requests (#4895): no KeepFresh
	// timer runs, so a check whose keys were last refreshed
	// KeepFreshEvery or more ago refreshes them first (refreshIfStale).
	// Off (always mode), checks are unchanged. Set it before use.
	Requests bool
	// writeLimit, when set, replaces writeQueuedLimit (tests).
	writeLimit time.Duration
	// inCheck lets one check at a time refresh (refreshIfStale).
	inCheck sync.Mutex

	mu      sync.Mutex
	byNonce map[string]*Issued
	byRepo  map[string][]string // lower-case repository → nonces, for its limit
	// listed holds, by lower-case repository, the worker keys that list it
	// after their first one (byRepo holds them under their first), so
	// LiveFor reads one repository's keys without walking them all. It
	// holds only keys in memory: a key leaves it as it leaves memory
	// (unlistLocked) or stops listing a repository (moveLocked).
	listed  map[string][]string
	dirty   map[string]uint64 // nonce → version of its last change not saved yet
	version uint64
	waiting bool // saved tokens exist somewhere but haven't been read yet
	// ciGone holds CI start key parents (launchers) removed while saved
	// tokens weren't read yet: Restore cancels their keys as it reads them.
	ciGone map[string]cancelled
	// ciGoneAll is set when more launchers were removed meanwhile than
	// ciGone holds: Restore then cancels every CI start key made before
	// ciGoneAll.at, or at it (fail closed: a removed launcher's keys were all made
	// before it was removed).
	ciGoneAll *cancelled
	// cancelQueue holds cancels asked for while saved tokens weren't read
	// yet (CancelBy), by nonce: Restore applies them as it reads the
	// tokens, so a sign-in refused meanwhile leaves no key live. With a
	// Backend, a cancel whose key that read didn't return (another copy
	// saved it after the read began) stays queued: UseBackend writes it
	// to the Backend, and a key read later (a check's load, Refresh) gets
	// it, until cancelQueueKeep after it was asked.
	cancelQueue map[string]queuedCancel
	// fullLogged is set once a cancel refused because cancelQueue is
	// full was logged, so one wait logs it once (WaitForSaved clears it).
	fullLogged bool

	// be is where the keys live once UseBackend ran (nil: memory only);
	// memory then keeps a copy. synced is the Backend's clock at Refresh's
	// last read, fullAt when Refresh last read every key; readAt is the
	// wall clock at the last read and refreshing is set while a list
	// reads (freshen). refreshed is the caller's clock (now) at the last
	// read that worked (UseBackend's or Refresh's), for refreshIfStale.
	be         Backend
	synced     time.Time
	fullAt     time.Time
	readAt     time.Time
	refreshed  time.Time
	refreshing bool
}

// cancelled is who cancelled (for display) and when.
type cancelled struct {
	by string
	at time.Time
}

// maxCIGone bounds Registry.ciGone.
const maxCIGone = 1000

// queuedCancel is a cancel CancelBy queued for Restore: who (for display,
// and their account ID) and when. write is set until a Backend answered
// a write of it (writeQueued): one it couldn't write is tried again.
type queuedCancel struct {
	by    string
	byID  int64
	at    time.Time
	write bool
}

// maxCancelQueue bounds Registry.cancelQueue.
const maxCancelQueue = 1000

// cancelQueueKeep is how long a queued cancel whose key isn't read yet
// stays queued with a Backend (see Registry.cancelQueue).
const cancelQueueKeep = 24 * time.Hour

// ciGoneAll's CancelledBy, for display.
const ciGoneAllBy = "launchers removed while saved keys were being read"

// putLocked adds t (not held yet).
func (r *Registry) putLocked(t Issued) {
	if r.byNonce == nil {
		r.byNonce, r.byRepo, r.dirty = map[string]*Issued{}, map[string][]string{}, map[string]uint64{}
	}
	fillShown(&t)
	r.byNonce[t.Nonce] = &t
	k := repoKey(t.Repo, t.Kind, t.Repos)
	r.byRepo[k] = append(r.byRepo[k], t.Nonce)
	r.listLocked(&t)
}

// listLocked adds the worker key t to listed under each repository it
// lists after its first.
func (r *Registry) listLocked(t *Issued) {
	if t.Kind != KindWorker || len(t.Repos) < 2 {
		return
	}
	if r.listed == nil {
		r.listed = map[string][]string{}
	}
	for _, repo := range t.Repos[1:] {
		k := strings.ToLower(repo)
		if !slices.Contains(r.listed[k], t.Nonce) {
			r.listed[k] = append(r.listed[k], t.Nonce)
		}
	}
}

// unlistLocked removes the worker key t from listed under each repository
// it lists after its first: call it before t leaves memory or its
// repositories change.
func (r *Registry) unlistLocked(t *Issued) {
	if t.Kind != KindWorker || len(t.Repos) < 2 {
		return
	}
	for _, repo := range t.Repos[1:] {
		k := strings.ToLower(repo)
		ns, ok := r.listed[k]
		if !ok {
			continue
		}
		if ns = slices.DeleteFunc(ns, func(n string) bool { return n == t.Nonce }); len(ns) == 0 {
			delete(r.listed, k)
		} else {
			r.listed[k] = ns
		}
	}
}

// changedLocked marks nonce as changed, to be saved.
func (r *Registry) changedLocked(nonce string) {
	r.version++
	r.dirty[nonce] = r.version
}

// WaitForSaved says saved tokens exist (a database) and must be read before
// any access key is trusted: until Restore, Check answers ErrNotRead, so a
// token cancelled before a restart can't slip through.
func (r *Registry) WaitForSaved() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.waiting, r.fullLogged = true, false
	r.mu.Unlock()
}

// Waiting reports whether saved tokens still have to be read.
func (r *Registry) Waiting() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waiting
}

// checkTimeout bounds the repository ID reads of one Check.
const checkTimeout = 10 * time.Second

// Check verifies tok with s and refuses it if it was cancelled. With
// CurrentID set, it also refuses it when its repository isn't the one at
// its name now (CheckFor's refusals: ErrReplaced, ErrRepoIDUnknown,
// ErrNoRepoID; the last two also match ErrNotRead, since they may pass on
// their own: try again later), and the claims it returns carry the IDs recorded for the
// token. A worker key keeps only the repositories it may still serve
// (Repos and RepoIDs); it is refused when none is left: with a refusal
// that may pass on its own (ErrNotRead) while any of its repositories may
// still come back, else ErrReplaced if one was replaced.
func (r *Registry) Check(s *Signer, tok string, now time.Time) (Claims, error) {
	return r.CheckContext(context.Background(), s, tok, now)
}

// CheckContext is Check for a request: the repository ID reads end when
// ctx does (and after checkTimeout at most).
func (r *Registry) CheckContext(ctx context.Context, s *Signer, tok string, now time.Time) (Claims, error) {
	return r.checkContext(ctx, s, tok, now, true)
}

// CheckUnused is CheckContext without recording the key as used: for
// handing a key out (a sign-in), which isn't the key being used, so its
// "last used" stays as it was.
func (r *Registry) CheckUnused(ctx context.Context, s *Signer, tok string, now time.Time) (Claims, error) {
	return r.checkContext(ctx, s, tok, now, false)
}

// checkContext is CheckContext; record says whether a key that passes is
// recorded as used.
func (r *Registry) checkContext(ctx context.Context, s *Signer, tok string, now time.Time, record bool) (Claims, error) {
	used := func(nonce string) {
		if record {
			r.used(ctx, nonce, now)
		}
	}
	c, err := r.check(ctx, s, tok, now)
	if err != nil || r == nil {
		return c, err
	}
	if r.CurrentID == nil {
		used(c.Nonce)
		return c, nil
	}
	r.mu.Lock()
	r.recordedIDsLocked(&c)
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if c.Kind != KindWorker {
		host, id := r.CurrentID(ctx, c.Repo)
		if err := c.UsableFor(c.Repo, host, id); err != nil {
			return Claims{}, notYet(err)
		}
		used(c.Nonce)
		return c, nil
	}
	// A worker key: each repository on its own, so one replaced or gone
	// repository doesn't stop the others.
	var names, ids []string
	var first, replaced, later error
	for i, name := range c.Repos {
		bid := ""
		if i < len(c.RepoIDs) {
			bid = c.RepoIDs[i]
		}
		host, id := r.CurrentID(ctx, name)
		err := bound([]string{name}, []string{bid}, c.Host, name, host, id)
		switch {
		case err == nil:
			names, ids = append(names, name), append(ids, bid)
		case errors.Is(err, ErrRepoIDUnknown) || errors.Is(err, ErrNoRepoID):
			if later == nil {
				later = err
			}
		case errors.Is(err, ErrReplaced):
			replaced = err
		case first == nil:
			first = err
		}
	}
	if len(names) == 0 {
		// A repository that may come back wins: the key is refused for
		// now (try again), not for good, while it may still serve one.
		switch {
		case later != nil:
			return Claims{}, notYet(later)
		case replaced != nil:
			return Claims{}, replaced
		}
		return Claims{}, first
	}
	c.Repos, c.RepoIDs = names, ids
	used(c.Nonce)
	return c, nil
}

// notYet makes Check's refusals that may pass on their own also match
// ErrNotRead: ErrRepoIDUnknown (the code host can't be reached right now)
// and ErrNoRepoID (an old token whose ID isn't filled in yet). Callers then
// answer "try again later" rather than refuse the token for good, and don't
// count it as a failed sign-in. The text stays the original refusal's.
// ErrReplaced and the other refusals are returned as they are.
func notYet(err error) error {
	if errors.Is(err, ErrRepoIDUnknown) || errors.Is(err, ErrNoRepoID) {
		return pending{err}
	}
	return err
}

// pending is an error from notYet.
type pending struct{ err error }

func (p pending) Error() string   { return p.err.Error() }
func (p pending) Unwrap() []error { return []error{p.err, ErrNotRead} }

// check is Check without the repository ID check. With a Backend, it
// reads the key (and a start key's worker key) from it first, every time:
// a key cancelled on another server copy is refused at its next check.
// Every kind of key works only while it is in the list of keys made, so
// it can be cancelled: a key the list doesn't hold (made before a restart
// without a database, or with no record in the database) is refused with
// ErrNotListed (fail closed), as is every key when r is nil.
func (r *Registry) check(ctx context.Context, s *Signer, tok string, now time.Time) (Claims, error) {
	c, err := s.Check(tok, now)
	if err != nil {
		return c, err
	}
	if r == nil {
		// No list of keys made: nothing tells this key from a cancelled
		// one, so it is refused (fail closed), never taken on its
		// signature alone.
		return Claims{}, ErrNotListed
	}
	if err := r.refreshIfStale(ctx, now); err != nil {
		return Claims{}, err
	}
	if err := r.load(ctx, c); err != nil {
		return Claims{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiting {
		return Claims{}, ErrNotRead
	}
	t, ok := r.byNonce[c.Nonce]
	if !ok {
		return Claims{}, ErrNotListed
	}
	if !t.Cancelled.IsZero() {
		return Claims{}, ErrCancelled
	}
	switch {
	case c.noWorker():
		// A CI job's start key, or a reviewer's approval key, has no
		// worker key behind it.
		if t.Parent != c.Parent {
			return Claims{}, ErrCancelled
		}
	case c.Kind == KindStart:
		// A start key works only while its worker key works.
		p, ok := r.byNonce[c.Parent]
		if !ok {
			return Claims{}, ErrNotListed
		}
		if !p.Live(now) || t.Parent != c.Parent {
			return Claims{}, ErrCancelled
		}
	}
	return c, nil
}

// notQueued is ErrCancelNotQueued.
type notQueued struct{}

func (notQueued) Error() string {
	return "too many access keys were cancelled while saved keys were being read, so this cancel wasn't kept; cancel it again in a minute"
}
func (notQueued) Is(target error) bool { return target == ErrNotRead }

// notListed is ErrNotListed.
type notListed struct{}

func (notListed) Error() string {
	return "Mergepace has no record of this access key. Make a new one on the repository's Agents tab."
}
func (notListed) Is(target error) bool { return target == ErrCancelled }

// CheckFor is Check for a token used on repository repo, whose current
// code host and ID are host and id (read from the code host just now;
// empty when they couldn't be read). Besides Check's refusals, it refuses
// a token whose repository isn't the one with that ID (Claims.UsableFor):
// ErrReplaced when the name now belongs to another repository,
// ErrRepoIDUnknown when the ID isn't known (fail closed). A token made
// before IDs were kept is checked against the ID filled in on its record
// (FillRepoID), or its worker key's for a start key; without one it is
// refused (ErrNoRepoID).
func (r *Registry) CheckFor(s *Signer, tok, repo, host, id string, now time.Time) (Claims, error) {
	c, err := r.check(context.Background(), s, tok, now)
	if err != nil {
		return c, err
	}
	b := c
	if r != nil {
		r.mu.Lock()
		r.recordedIDsLocked(&b)
		r.mu.Unlock()
	}
	if err := b.UsableFor(repo, host, id); err != nil {
		return Claims{}, err
	}
	r.used(context.Background(), c.Nonce, now)
	return c, nil
}

// recordedIDsLocked fills in c's repository IDs, when the token itself has
// none, from the records filled in from the code host.
func (r *Registry) recordedIDsLocked(c *Claims) {
	t := r.byNonce[c.Nonce]
	if c.Kind == KindWorker {
		// The record is the same token (same nonce), so its names may
		// differ from the token's only by a rename since.
		if len(c.RepoIDs) == 0 && t != nil && t.Host != "" && len(t.RepoIDs) == len(c.Repos) {
			c.Host, c.RepoIDs = t.Host, t.RepoIDs
		}
		return
	}
	if c.RepoID != "" {
		return
	}
	if t != nil && t.RepoID != "" {
		c.Host, c.RepoID = t.Host, t.RepoID
		return
	}
	if p := r.byNonce[c.Parent]; c.Kind == KindStart && p != nil && p.Host != "" {
		for i, n := range p.Repos {
			if strings.EqualFold(n, c.Repo) && i < len(p.RepoIDs) && p.RepoIDs[i] != "" {
				c.Host, c.RepoID = p.Host, p.RepoIDs[i]
				return
			}
		}
	}
}

// FillRepoID records host and id, read from the code host, on the tokens
// for repo made before IDs were kept (none recorded yet), so CheckFor can
// use them. When the code host has no repository at that name, pass
// RepoIDGone: the tokens are then marked gone and never filled in, since a
// repository that later takes the name can't be told from the old one. It
// reports how many tokens changed; they are saved like any change.
func (r *Registry) FillRepoID(repo, host, id string) int {
	return r.FillRepoIDs(host, map[string]string{repo: id})
}

// FillRepoIDs is FillRepoID for many names at once (name, any case → ID,
// all on host), going over the tokens once. Names with an ID that can't be
// stored are skipped.
func (r *Registry) FillRepoIDs(host string, ids map[string]string) int {
	if r == nil || host == "" || len(ids) == 0 {
		return 0
	}
	byName := make(map[string]string, len(ids))
	for name, id := range ids {
		if id != "" && validRepoID(host, id) {
			byName[strings.ToLower(name)] = id
		}
	}
	if len(byName) == 0 {
		return 0
	}
	r.mu.Lock()
	n := 0
	for nonce, t := range r.byNonce {
		changed := false
		if t.Kind == KindWorker {
			if t.Host != "" && t.Host != host {
				continue
			}
			if len(t.RepoIDs) != 0 && len(t.RepoIDs) != len(t.Repos) {
				continue // can't be lined up with Repos: leave it unbound
			}
			// A new slice: copies handed out (All, Live) share the old one.
			got := make([]string, len(t.Repos))
			copy(got, t.RepoIDs)
			for i, name := range t.Repos {
				if id, ok := byName[strings.ToLower(name)]; ok && got[i] == "" {
					got[i], changed = id, true
				}
			}
			if changed {
				t.Host, t.RepoIDs = host, got
			}
		} else if id, ok := byName[strings.ToLower(t.Repo)]; ok && t.RepoID == "" && (t.Host == "" || t.Host == host) {
			t.Host, t.RepoID, changed = host, id, true
		}
		if changed {
			r.changedLocked(nonce)
			n++
		}
	}
	changedFn := r.Changed
	r.mu.Unlock()
	if n > 0 && changedFn != nil {
		changedFn()
	}
	return n
}

// Rename records that the repository with code host host and ID id is now
// called newName (a rename or transfer, from the code host's webhook): the
// tokens made for it are listed, limited and saved under the new name, and
// keep working (they are checked by ID). Tokens left under newName without
// an ID are marked gone (RepoIDGone), as store.DB.RenameRepo marks their
// rows: they were made for whatever had the name before, so no later fill
// may give them this repository's ID. It reports how many tokens changed;
// they are saved like any change.
func (r *Registry) Rename(host, id, newName string) int {
	if r == nil || host == "" || id == "" || id == RepoIDGone || newName == "" || !validRepoID(host, id) {
		return 0
	}
	r.mu.Lock()
	n := 0
	for nonce, t := range r.byNonce {
		changed := false
		if t.Kind == KindWorker {
			if len(t.Repos) == 0 || (t.Host != "" && t.Host != host) {
				continue
			}
			if len(t.RepoIDs) != 0 && len(t.RepoIDs) != len(t.Repos) {
				continue // can't be lined up with Repos: leave it unbound
			}
			// New slices: copies handed out (All, Live) share the old ones.
			repos := append([]string(nil), t.Repos...)
			ids := make([]string, len(t.Repos))
			copy(ids, t.RepoIDs)
			for i, name := range repos {
				switch {
				case t.Host == host && ids[i] == id && name != newName:
					repos[i], changed = newName, true
				case ids[i] == "" && strings.EqualFold(name, newName):
					ids[i], changed = RepoIDGone, true
				}
			}
			if changed {
				r.moveLocked(t, nonce, func() { t.Host, t.Repos, t.RepoIDs = host, repos, ids })
			}
		} else {
			switch {
			case t.Host == host && t.RepoID == id && t.Repo != newName:
				r.moveLocked(t, nonce, func() { t.Repo = newName })
				changed = true
			case t.RepoID == "" && (t.Host == "" || t.Host == host) && strings.EqualFold(t.Repo, newName):
				t.Host, t.RepoID, changed = host, RepoIDGone, true
			}
		}
		if changed {
			r.changedLocked(nonce)
			n++
		}
	}
	changedFn := r.Changed
	r.mu.Unlock()
	if n > 0 && changedFn != nil {
		changedFn()
	}
	return n
}

// moveLocked applies change to t (held under nonce) and moves it to the
// per-repository list its new name gives.
func (r *Registry) moveLocked(t *Issued, nonce string, change func()) {
	from := repoKey(t.Repo, t.Kind, t.Repos)
	r.unlistLocked(t) // a worker key's repositories may change
	change()
	r.listLocked(t)
	to := repoKey(t.Repo, t.Kind, t.Repos)
	if from == to {
		return
	}
	keep := r.byRepo[from][:0]
	for _, x := range r.byRepo[from] {
		if x != nonce {
			keep = append(keep, x)
		}
	}
	if len(keep) == 0 {
		delete(r.byRepo, from)
	} else {
		r.byRepo[from] = keep
	}
	r.byRepo[to] = append(r.byRepo[to], nonce)
}

// Add records a token just made. It refuses when the repository already
// made MaxPerRepo tokens that haven't expired (ErrRepoFull) or the server
// holds MaxHeld (ErrServerFull); the token must then not be handed out.
// With a Backend, the token is written there and the limits count every
// server copy's tokens; when it can't be written, Add answers
// ErrUnavailable (the token must not be handed out either). While saved
// tokens haven't been read yet (WaitForSaved), Add refuses with ErrNotRead
// (try again in a moment): the limits can't be counted until then, and a
// limit that can't be counted is the strictest (fail closed).
func (r *Registry) Add(c Claims, now time.Time) error {
	return r.AddNamed(c, DefaultName, now)
}

// AddNamed is Add for a key with a name (CleanName: ErrName when it can't
// be kept; "" is DefaultName).
func (r *Registry) AddNamed(c Claims, name string, now time.Time) error {
	if r == nil {
		return nil
	}
	name, err := CleanName(name)
	if err != nil {
		return err
	}
	t := issuedFrom(c)
	t.Name = name
	r.mu.Lock()
	if _, ok := r.byNonce[c.Nonce]; ok {
		r.mu.Unlock()
		return nil
	}
	if r.waiting {
		// The saved keys (and with a Backend, the database's per-repository
		// and per-organization counts) aren't read yet, so the limits can't
		// be counted: refuse rather than let a key past them.
		r.mu.Unlock()
		return ErrNotRead
	}
	if be := r.be; be != nil {
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		defer cancel()
		if err := be.Insert(ctx, t, now); err != nil {
			return unavailable(err)
		}
		r.mu.Lock()
		if _, ok := r.byNonce[t.Nonce]; !ok {
			if len(r.byNonce) >= MaxHeld {
				r.pruneLocked(now)
			}
			r.putLocked(t)
			r.version++
		}
		r.mu.Unlock()
		return nil
	}
	k := repoKey(c.Repo, c.Kind, c.Repos)
	if len(r.byRepo[k]) >= MaxPerRepo {
		r.pruneRepoLocked(k, now)
	}
	if c.Kind == KindStart {
		// One worker key holds at most MaxLiveStarts working start keys per
		// repository, so it can't fill the server.
		// Ended ones count until they expire too (MaxRecentStarts), so
		// making and ending start keys in a loop can't fill it either.
		live, recent := 0, 0
		for _, n := range r.byRepo[k] {
			if t := r.byNonce[n]; t != nil && t.Parent == c.Parent && now.Before(t.Expires) {
				recent++
				if t.Live(now) {
					live++
				}
			}
		}
		if TooManyStarts(live, recent, c.Parent) {
			r.mu.Unlock()
			return ErrTooManyStarts
		}
	} else if len(r.byRepo[k]) >= MaxPerRepo {
		r.mu.Unlock()
		return ErrRepoFull
	}
	if len(r.byNonce) >= MaxHeld {
		r.pruneLocked(now)
	}
	if len(r.byNonce) >= MaxHeld {
		r.mu.Unlock()
		return ErrServerFull
	}
	r.putLocked(t)
	r.changedLocked(c.Nonce)
	changed := r.Changed
	r.mu.Unlock()
	if changed != nil {
		changed()
	}
	return nil
}

// SetLostAdmin records when an owned key's maker was first seen without
// admin access (zero: they have it again). It keeps the first time seen
// and reports the time in force; unknown tokens give zero. With a Backend,
// a change is written there (memory, read from it by the check of the
// request that asks, already answers when nothing changes); when it can't
// be, it is kept here and saved later.
func (r *Registry) SetLostAdmin(nonce string, at time.Time) time.Time {
	if r == nil {
		return time.Time{}
	}
	r.mu.Lock()
	t, ok := r.byNonce[nonce]
	if ok && at.IsZero() == t.LostAdmin.IsZero() {
		lost := t.LostAdmin
		r.mu.Unlock()
		return lost
	}
	if be := r.be; be != nil && !r.waiting {
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		got, found, err := be.SetLostAdmin(ctx, nonce, at.UTC())
		cancel()
		r.mu.Lock()
		t, ok = r.byNonce[nonce]
		if err == nil && found {
			if ok && !t.LostAdmin.Equal(got) {
				t.LostAdmin = got
				r.version++
			}
			r.mu.Unlock()
			return got
		}
		if ok && at.IsZero() == t.LostAdmin.IsZero() {
			lost := t.LostAdmin
			r.mu.Unlock()
			return lost
		}
	}
	if !ok {
		r.mu.Unlock()
		return time.Time{}
	}
	t.LostAdmin = at
	r.changedLocked(nonce)
	changed := r.Changed
	r.mu.Unlock()
	if changed != nil {
		changed()
	}
	return at
}

// Get returns the token with nonce. With a Backend, a token memory doesn't
// hold (made on another server copy since the last Refresh) is read from
// it.
func (r *Registry) Get(nonce string) (Issued, bool) {
	if r == nil {
		return Issued{}, false
	}
	r.mu.Lock()
	t, ok := r.byNonce[nonce]
	be := r.be
	if ok || be == nil || r.waiting || nonce == "" {
		defer r.mu.Unlock()
		if !ok {
			return Issued{}, false
		}
		return *t, true
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
	defer cancel()
	list, err := be.Keys(ctx, []string{nonce})
	if err != nil {
		return Issued{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range list {
		r.mergeLocked(s)
	}
	if t, ok = r.byNonce[nonce]; !ok {
		return Issued{}, false
	}
	return *t, true
}

// MaxGetMany is the most keys one GetMany reads from the Backend.
const MaxGetMany = 32

// GetMany returns the tokens with these nonces that memory holds or the
// Backend has: the ones memory doesn't hold (made on another server copy
// since the last Refresh) are read in one query under ctx (and at most
// backendTimeout), at most MaxGetMany of them; the rest aren't read. A
// read that fails returns only what memory holds. Nonces not found are
// left out. ReadMany is the same with the read's error, for callers that
// must tell "not found" from "couldn't read".
func (r *Registry) GetMany(ctx context.Context, nonces []string) map[string]Issued {
	out, _ := r.ReadMany(ctx, nonces)
	return out
}

// ErrKeysUnread is ReadMany's error when some keys weren't looked for:
// the Backend's read failed or wasn't tried (ctx ended, the saved keys
// not read yet, more than MaxGetMany to read).
var ErrKeysUnread = errors.New("some access keys couldn't be read")

// ReadMany is GetMany, with an error (wrapping ErrKeysUnread) when some
// of the nonces memory doesn't hold weren't read from the Backend, so
// their absence from the answer doesn't mean they don't exist. What was
// found is returned either way: callers that fail closed count only that.
// A nil error means every nonce left out of the answer doesn't exist.
func (r *Registry) ReadMany(ctx context.Context, nonces []string) (map[string]Issued, error) {
	out := map[string]Issued{}
	if r == nil {
		return out, nil
	}
	r.mu.Lock()
	var missing []string
	skipped := 0 // past MaxGetMany: not read
	seen := map[string]bool{}
	for _, n := range nonces {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if t, ok := r.byNonce[n]; ok {
			out[n] = *t
		} else if len(missing) < MaxGetMany {
			missing = append(missing, n)
		} else {
			skipped++
		}
	}
	be, waiting := r.be, r.waiting
	r.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	if waiting {
		return out, fmt.Errorf("%w: the saved keys haven't been read yet", ErrKeysUnread)
	}
	if be == nil {
		// No Backend: memory holds every key, so the rest don't exist.
		return out, nil
	}
	if err := ctx.Err(); err != nil {
		return out, fmt.Errorf("%w: %w", ErrKeysUnread, err)
	}
	ctx, cancel := context.WithTimeout(ctx, backendTimeout)
	defer cancel()
	list, err := be.Keys(ctx, missing)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrKeysUnread, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range list {
		r.mergeLocked(s)
	}
	for _, n := range missing {
		if t, ok := r.byNonce[n]; ok {
			out[n] = *t
		}
	}
	if skipped > 0 {
		return out, fmt.Errorf("%w: %d past the %d read at once", ErrKeysUnread, skipped, MaxGetMany)
	}
	return out, nil
}

// Held returns the token with nonce as memory holds it, never reading the
// Backend: for callers inside a database transaction or a loop over many
// keys. A key made on another server copy since the last Refresh (or
// check of it here) isn't found.
func (r *Registry) Held(nonce string) (Issued, bool) {
	if r == nil {
		return Issued{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.byNonce[nonce]
	if !ok {
		return Issued{}, false
	}
	return *t, true
}

// Cancel stops the token with nonce from working, for good. by says who or
// what cancelled it, for display. Cancelling it twice keeps the first time.
func (r *Registry) Cancel(nonce, by string, now time.Time) (Issued, error) {
	return r.CancelBy(nonce, by, 0, now)
}

// CancelBy is Cancel by a person: by is their login (for display) and byID
// their account ID (0 without sign-in). With a Backend, the cancel is
// written there, so every server copy refuses the token at its next check.
// When the Backend can't be written, or doesn't have the token yet (held
// only here: its first save failed), a token held here is cancelled here
// and saved later, and the answer is ErrUnavailable (try again): the other
// copies may still take it until that save. Before saved tokens are read
// (WaitForSaved), the answer is ErrNotRead (try again) and the cancel is
// queued: Restore applies it as it reads the token, and meanwhile Check
// refuses every token anyway. When maxCancelQueue cancels are queued
// already, it isn't kept: the answer is ErrCancelNotQueued (also
// ErrNotRead: try again), and the first such refusal of a wait is logged.
func (r *Registry) CancelBy(nonce, by string, byID int64, now time.Time) (Issued, error) {
	if r == nil {
		return Issued{}, ErrUnknown
	}
	r.mu.Lock()
	if r.waiting {
		_, queued := r.cancelQueue[nonce]
		full := !queued && nonce != "" && len(r.cancelQueue) >= maxCancelQueue
		if !queued && !full && nonce != "" {
			if r.cancelQueue == nil {
				r.cancelQueue = map[string]queuedCancel{}
			}
			r.cancelQueue[nonce] = queuedCancel{by: by, byID: byID, at: now.UTC(), write: true}
		}
		logIt := full && !r.fullLogged
		if logIt {
			r.fullLogged = true
		}
		r.mu.Unlock()
		if logIt {
			r.logger().Warn("access keys: a cancel asked for while saved keys were being read couldn't be queued (too many queued); the person is asked to try again. Logged once per wait", "queued", maxCancelQueue)
		}
		if full {
			return Issued{}, ErrCancelNotQueued
		}
		return Issued{}, ErrNotRead
	}
	if be := r.be; be != nil {
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		got, found, err := be.Cancel(ctx, nonce, by, byID, now.UTC())
		cancel()
		r.mu.Lock()
		if err == nil && found {
			r.mergeLocked(got)
			out := *r.byNonce[nonce]
			r.mu.Unlock()
			return out, nil
		}
		// Not written (the Backend is unreachable, or the token is only
		// here yet): cancel it here; the next save writes it.
		out, cerr := r.cancelLocked(nonce, by, byID, now)
		changed := r.Changed
		r.mu.Unlock()
		if cerr == nil && changed != nil {
			changed()
		}
		switch {
		case err != nil:
			return out, unavailable(err)
		case cerr == nil:
			// Held only here: the other copies don't refuse it until the
			// save writes it, so the person tries again.
			return out, unavailable(errNotSaved)
		}
		return out, cerr
	}
	out, err := r.cancelLocked(nonce, by, byID, now)
	changed := r.Changed
	r.mu.Unlock()
	if err == nil && changed != nil {
		changed()
	}
	return out, err
}

// logger is r.Log, or slog.Default() when none is set.
func (r *Registry) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// cancelLocked cancels the token with nonce held in memory (Cancel) and
// marks it to be saved.
func (r *Registry) cancelLocked(nonce, by string, byID int64, now time.Time) (Issued, error) {
	t, ok := r.byNonce[nonce]
	if !ok {
		return Issued{}, ErrUnknown
	}
	if t.Cancelled.IsZero() {
		t.Cancelled, t.CancelledBy, t.CancelledByID = now.UTC(), by, byID
		r.changedLocked(nonce)
	}
	return *t, nil
}

// CancelCIStarts stops, for good, every start key CI jobs got through the
// launcher launcherID (Parent CIParentPrefix + launcherID), for when the
// launcher is removed: a key already given out must not outlive it. by says
// who or what cancelled them, for display. It reports how many it
// cancelled (keys cancelled already don't count). Before saved tokens are
// read (WaitForSaved), it cancels what it holds and Restore cancels the
// rest as it reads them. When too many launchers were removed meanwhile to
// remember each one, Restore cancels every CI start key made before the
// latest such removal instead: CI jobs of the launchers left sign in again.
// With a Backend that can't be written, it cancels what it holds, Refresh's
// next full read cancels the rest (other copies' keys included) and the
// next save writes them, and the answer is ErrUnavailable: until then the
// other copies may still take those keys.
func (r *Registry) CancelCIStarts(launcherID, by string, now time.Time) (int, error) {
	if r == nil || launcherID == "" {
		return 0, nil
	}
	parent := CIParentPrefix + launcherID
	r.mu.Lock()
	be := r.be
	if be != nil && !r.waiting {
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		nonces, err := be.CancelParent(ctx, parent, by, now.UTC())
		cancel()
		r.mu.Lock()
		if err == nil {
			// Written: memory's copies follow, and keys only held here
			// yet are cancelled here and saved.
			for _, nonce := range nonces {
				if t := r.byNonce[nonce]; t != nil && t.Cancelled.IsZero() {
					t.Cancelled, t.CancelledBy, t.CancelledByID = now.UTC(), by, 0
					r.version++
				}
			}
			n := len(nonces) + r.cancelParentLocked(parent, by, now.UTC())
			changed := r.Changed
			r.mu.Unlock()
			if changed != nil {
				changed()
			}
			return n, nil
		}
		// Not written: Refresh's next full read cancels them in memory,
		// other copies' keys included, and the next save writes them.
		r.ciGoneLocked(parent, by, now)
		n := r.cancelParentLocked(parent, by, now.UTC())
		changed := r.Changed
		r.mu.Unlock()
		if n > 0 && changed != nil {
			changed()
		}
		return n, unavailable(err)
	}
	if r.waiting {
		r.ciGoneLocked(parent, by, now)
	}
	n := r.cancelParentLocked(parent, by, now.UTC())
	changed := r.Changed
	r.mu.Unlock()
	if n > 0 && changed != nil {
		changed()
	}
	return n, nil
}

// ciGoneLocked remembers that the launcher behind parent was removed, for
// Restore or Refresh to cancel its CI start keys as they read them.
func (r *Registry) ciGoneLocked(parent, by string, now time.Time) {
	switch _, ok := r.ciGone[parent]; {
	case ok:
	case len(r.ciGone) < maxCIGone:
		if r.ciGone == nil {
			r.ciGone = map[string]cancelled{}
		}
		r.ciGone[parent] = cancelled{by: by, at: now.UTC()}
	case r.ciGoneAll == nil || now.UTC().After(r.ciGoneAll.at):
		r.ciGoneAll = &cancelled{by: ciGoneAllBy, at: now.UTC()}
	}
}

// cancelParentLocked cancels the working start keys whose Parent is
// parent, and reports how many.
func (r *Registry) cancelParentLocked(parent, by string, at time.Time) int {
	n := 0
	for nonce, t := range r.byNonce {
		if t.Kind != KindStart || t.Parent != parent || !t.Cancelled.IsZero() {
			continue
		}
		t.Cancelled, t.CancelledBy, t.CancelledByID = at, by, 0
		r.changedLocked(nonce)
		n++
	}
	return n
}

// Live returns the working tokens, newest first. With a Backend, memory's
// copy is read again first when it is older than listFresh.
func (r *Registry) Live(now time.Time) []Issued {
	if r == nil {
		return nil
	}
	r.freshen(now)
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Issued
	for _, t := range r.byNonce {
		if t.Live(now) {
			out = append(out, *t)
		}
	}
	sortNewest(out)
	return out
}

// LiveFor returns repo's working keys, newest first: its access keys and
// the worker keys that list it (start keys left out). Unlike Live, it reads
// only repo's keys. With a Backend, memory's copy is read again first when
// it is older than listFresh.
func (r *Registry) LiveFor(repo string, now time.Time) []Issued {
	if r == nil || repo == "" {
		return nil
	}
	r.freshen(now)
	r.mu.Lock()
	defer r.mu.Unlock()
	k := strings.ToLower(repo)
	var out []Issued
	for _, n := range r.byRepo[k] {
		if t := r.byNonce[n]; t != nil && t.Kind != KindStart && t.Live(now) {
			out = append(out, *t)
		}
	}
	for _, n := range r.listed[k] {
		// A key listing repo first as well is in byRepo[k]: counted once.
		// listLocked lists only keys with 2 or more repositories; one with
		// none here (a path that skipped moveLocked) is left out, not read.
		if t := r.byNonce[n]; t != nil && t.Live(now) && len(t.Repos) > 0 && !strings.EqualFold(t.Repos[0], repo) {
			out = append(out, *t)
		}
	}
	sortNewest(out)
	return out
}

// sortNewest sorts keys newest first (then by nonce).
func sortNewest(out []Issued) {
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Issued.Equal(out[j].Issued) {
			return out[i].Issued.After(out[j].Issued)
		}
		return out[i].Nonce < out[j].Nonce
	})
}

// Unsaved returns the tokens made or cancelled since they were last saved
// (expired ones left out), and a mark to pass to Saved once they are written.
func (r *Registry) Unsaved(now time.Time) ([]Issued, uint64) {
	if r == nil {
		return nil, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Issued
	for n := range r.dirty {
		if t := r.byNonce[n]; t != nil && now.Before(t.Expires) {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Nonce < out[j].Nonce })
	return out, r.version
}

// Saved records that what Unsaved returned with mark is written. A token
// changed after that call stays unsaved.
func (r *Registry) Saved(mark uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for n, v := range r.dirty {
		if v <= mark {
			delete(r.dirty, n)
		}
	}
}

// All returns every token that hasn't expired, cancelled ones included.
// With a Backend, memory's copy is read again first when it is older than
// listFresh.
func (r *Registry) All(now time.Time) []Issued {
	if r == nil {
		return nil
	}
	r.freshen(now)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Issued, 0, len(r.byNonce))
	for _, t := range r.byNonce {
		if now.Before(t.Expires) {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Nonce < out[j].Nonce })
	return out
}

// Version changes whenever a token is made or cancelled.
func (r *Registry) Version() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.version
}

// Restore merges tokens read from saved state: a token cancelled on either
// side stays cancelled, and what memory holds that the saved list doesn't
// (tokens made or cancelled meanwhile) stays to be saved. Cancels asked
// for meanwhile (CancelBy) are applied as it reads the tokens. It ends
// WaitForSaved, all under one lock, so a change made while it runs can't be
// missed.
func (r *Registry) Restore(list []Issued) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.restoreLocked(list)
	r.cancelQueue = nil // no Backend: a token not read now is never made
}

// restoreLocked is Restore under r.mu. The queued cancels it can't apply
// (their token isn't held) stay in r.cancelQueue.
func (r *Registry) restoreLocked(list []Issued) {
	if r.byNonce == nil {
		r.byNonce, r.byRepo, r.dirty = map[string]*Issued{}, map[string][]string{}, map[string]uint64{}
	}
	saved := make(map[string]bool, len(list))
	for _, s := range list {
		saved[s.Nonce] = true
		t, ok := r.byNonce[s.Nonce]
		if !ok {
			r.putLocked(s)
			continue
		}
		r.restoreOneLocked(t, s)
	}
	for n := range r.byNonce {
		if !saved[n] {
			r.changedLocked(n)
		}
	}
	// Launchers removed before the saved tokens were read: their CI start
	// keys read just now are cancelled too.
	r.applyCIGoneLocked()
	// Cancels asked for meanwhile: the earliest one asked is kept.
	for nonce := range r.cancelQueue {
		r.applyQueuedLocked(nonce)
	}
	r.waiting = false
}

// applyQueuedLocked applies the cancel queued for nonce (cancelQueue) to
// its token held here, marks it to be saved and takes it off the queue;
// it reports whether it did. A token not held keeps its cancel queued.
func (r *Registry) applyQueuedLocked(nonce string) bool {
	q, ok := r.cancelQueue[nonce]
	if !ok {
		return false
	}
	if _, err := r.cancelLocked(nonce, q.by, q.byID, q.at); err != nil {
		return false
	}
	delete(r.cancelQueue, nonce)
	if len(r.cancelQueue) == 0 {
		r.cancelQueue = nil
	}
	return true
}

// pruneQueueLocked drops the queued cancels asked for more than
// cancelQueueKeep before now: their token never showed up.
func (r *Registry) pruneQueueLocked(now time.Time) {
	for nonce, q := range r.cancelQueue {
		if now.Sub(q.at) > cancelQueueKeep {
			delete(r.cancelQueue, nonce)
		}
	}
	if len(r.cancelQueue) == 0 {
		r.cancelQueue = nil
	}
}

// restoreOneLocked merges s, read from saved state, into t (the same
// token held in memory): a token cancelled on either side stays cancelled,
// and one cancelled only here stays to be saved.
func (r *Registry) restoreOneLocked(t *Issued, s Issued) {
	t.Owned = t.Owned || s.Owned
	if t.RepoID == "" && len(t.RepoIDs) == 0 && (s.RepoID != "" || len(s.RepoIDs) > 0) {
		t.Host, t.RepoID, t.RepoIDs = s.Host, s.RepoID, append([]string(nil), s.RepoIDs...)
	}
	// The earliest loss of admin any copy saw wins (the stricter).
	if !s.LostAdmin.IsZero() && (t.LostAdmin.IsZero() || s.LostAdmin.Before(t.LostAdmin)) {
		t.LostAdmin = s.LostAdmin
	}
	// A name and short ID are set once, when the key is made; the latest
	// use any copy saw wins.
	if t.Name == "" {
		t.Name = s.Name
	}
	if t.Shown == "" {
		t.Shown = s.Shown
	}
	if s.LastUsed.After(t.LastUsed) {
		t.LastUsed = s.LastUsed
	}
	if t.Cancelled.IsZero() && !s.Cancelled.IsZero() {
		t.Cancelled, t.CancelledBy, t.CancelledByID = s.Cancelled, s.CancelledBy, s.CancelledByID
	} else if !t.Cancelled.IsZero() && s.Cancelled.IsZero() {
		r.changedLocked(t.Nonce)
	}
}

// applyCIGoneLocked cancels the CI start keys held of the launchers
// removed while saved tokens weren't read (ciGone, ciGoneAll), marks them
// to be saved, forgets those launchers and reports how many it cancelled.
func (r *Registry) applyCIGoneLocked() int {
	n := 0
	for parent, c := range r.ciGone {
		n += r.cancelParentLocked(parent, c.by, c.at)
	}
	if a := r.ciGoneAll; a != nil {
		for nonce, t := range r.byNonce {
			if t.Kind != KindStart || !strings.HasPrefix(t.Parent, CIParentPrefix) ||
				!t.Cancelled.IsZero() || t.Issued.After(a.at) {
				continue
			}
			t.Cancelled, t.CancelledBy, t.CancelledByID = a.at, a.by, 0
			r.changedLocked(nonce)
			n++
		}
	}
	r.ciGone, r.ciGoneAll = nil, nil
	return n
}

// pruneLocked forgets expired tokens: they fail Check on their own.
func (r *Registry) pruneLocked(now time.Time) {
	for k := range r.byRepo {
		r.pruneRepoLocked(k, now)
	}
}

// pruneRepoLocked forgets one repository's expired tokens.
func (r *Registry) pruneRepoLocked(k string, now time.Time) {
	keep := r.byRepo[k][:0]
	for _, n := range r.byRepo[k] {
		t := r.byNonce[n]
		if t != nil && now.Before(t.Expires) {
			keep = append(keep, n)
			continue
		}
		if t != nil {
			r.unlistLocked(t)
		}
		delete(r.byNonce, n)
		delete(r.dirty, n)
	}
	if len(keep) == 0 {
		delete(r.byRepo, k)
	} else {
		r.byRepo[k] = keep
	}
}

// repoKey is the per-repository limit's key: the repository, or for a
// worker key its first repository. Start keys have their own list per
// repository, so they never count towards access keys' MaxPerRepo.
func repoKey(repo, kind string, repos []string) string {
	switch {
	case kind == KindWorker && len(repos) > 0:
		return strings.ToLower(repos[0])
	case kind == KindStart:
		return "start:" + strings.ToLower(repo)
	}
	return strings.ToLower(repo)
}
