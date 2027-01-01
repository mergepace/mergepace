package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// Shared reads of a repository and a branch's head (#1832).
//
// A page's first open asked GitHub about the same repository many times,
// mostly one call after another: its ID, its owner, the settings level, the
// host notice, the merge rules' files each read it for themselves. A caller
// that says an answer sharedFor old is fine (ShareRecent) shares one read
// with every other such call made with the same access at the same moment,
// and its answer is used again for sharedFor. Nothing else ever gets a kept
// answer: a call without the mark reads GitHub, as before, so a merge, an
// approval, an access check and anything that decides or writes reads
// fresh. Only repository metadata (GetRepo, DefaultBranch and what reads
// them) and branch heads (BranchHead) are shared.

const (
	// sharedFor is how long a shared answer is used again.
	sharedFor = 15 * time.Second
	// sharedMax caps the answers kept, sharedShare of them for one access
	// and owner, so one busy organization evicts only its own.
	sharedMax   = 2000
	sharedShare = 500
)

type shareCtx struct{}

// ShareRecent is ctx marked as a caller for whom a repository's metadata or
// a branch's head read up to 15 seconds ago, with the same access, is fine:
// a page being drawn. Never mark a context that merges, approves, checks
// access or writes.
func ShareRecent(ctx context.Context) context.Context {
	return context.WithValue(ctx, shareCtx{}, true)
}

// ReadFresh is ctx without ShareRecent's mark: every read made with it
// asks GitHub.
func ReadFresh(ctx context.Context) context.Context {
	if !sharing(ctx) {
		return ctx
	}
	return context.WithValue(ctx, shareCtx{}, false)
}

// sharing says whether ctx carries ShareRecent's mark.
func sharing(ctx context.Context) bool {
	ok, _ := ctx.Value(shareCtx{}).(bool)
	return ok
}

// sharedKey is one shared answer: whose access read it, the repository
// (lower case) and, for a branch's head, the branch ("" for the
// repository itself).
type sharedKey struct {
	access, repo, branch string
	head                 bool
}

// sharedValue is what a shared read answered.
type sharedValue struct {
	repo Repo
	sha  string
}

type sharedAnswer struct {
	v  sharedValue
	at time.Time
}

// sharedFlight is one read in flight that other calls wait for.
type sharedFlight struct {
	done  chan struct{}
	v     sharedValue
	err   error
	stale bool // an event dropped the repository while it ran: not kept
}

// sharedReads holds the kept answers and the reads in flight; its zero
// value is ready.
type sharedReads struct {
	mu      sync.Mutex
	kept    *listcache.LRU[sharedKey, sharedAnswer]
	flights map[sharedKey]*sharedFlight
	// onWait, when set (tests only, before the first read), runs each
	// time a call starts waiting for a read in flight.
	onWait func()
}

// errSharedRead is what calls waiting on a read get when it ended without
// an answer (it panicked).
var errSharedRead = errors.New("github: a shared read of the repository ended without an answer; try again")

// shareAccess names the access a read with ctx is made with: the person
// signed in (AsPerson), by login and a hash of their token, or the
// installation's own. Answers are shared only under the same name, so one
// person's answer never reaches another, nor the installation's a person.
func shareAccess(ctx context.Context) string {
	if p, _ := ctx.Value(personCtx{}).(person); p.token != "" {
		h := sha256.Sum256([]byte(p.token))
		return "person:" + strings.ToLower(p.login) + ":" + hex.EncodeToString(h[:8])
	}
	return "installation"
}

// sharedRepoKey is the key owner/name's shared answer is kept under on c.
func (c *Client) sharedRepoKey(ctx context.Context, owner, name, branch string, head bool) sharedKey {
	return sharedKey{
		access: c.BaseURL + "\x00" + shareAccess(ctx),
		repo:   strings.ToLower(owner + "/" + name),
		branch: branch,
		head:   head,
	}
}

// shared answers key from a kept answer younger than sharedFor, from a
// read another call already has in flight, or from read, whose answer it
// keeps unless it failed or an event dropped the repository meanwhile.
// Without ShareRecent's mark on ctx it is read alone.
func (c *Client) shared(ctx context.Context, key sharedKey, read func(context.Context) (sharedValue, error)) (sharedValue, error) {
	if !sharing(ctx) {
		return read(ctx)
	}
	s := &c.sharedRd
	now := c.now()
	s.mu.Lock()
	if s.kept == nil {
		s.kept = listcache.NewLRU[sharedKey, sharedAnswer](sharedMax, sharedShare, func(k sharedKey) string {
			owner, _, _ := strings.Cut(k.repo, "/")
			return k.access + "\x00" + owner
		})
	}
	if a, ok := s.kept.Get(key); ok {
		if age := now.Sub(a.at); age >= 0 && age < sharedFor {
			s.mu.Unlock()
			return a.v, nil
		}
		s.kept.Delete(key)
	}
	if f, ok := s.flights[key]; ok {
		onWait := s.onWait
		s.mu.Unlock()
		if onWait != nil {
			onWait()
		}
		return c.waitShared(ctx, f, read)
	}
	f := &sharedFlight{done: make(chan struct{})}
	if s.flights == nil {
		s.flights = map[sharedKey]*sharedFlight{}
	}
	s.flights[key] = f
	s.mu.Unlock()

	finished := false
	defer func() {
		s.mu.Lock()
		if s.flights[key] == f {
			delete(s.flights, key)
		}
		if !finished {
			f.err = errSharedRead
		} else if f.err == nil && !f.stale {
			s.kept.Put(key, sharedAnswer{v: f.v, at: c.now()})
		}
		s.mu.Unlock()
		close(f.done)
	}()
	f.v, f.err = read(ctx)
	finished = true
	return f.v, f.err
}

// waitShared is f's answer once it ends, or ctx's error when ctx ends
// first. When f ended only because its own caller's context did, and ctx
// is still live, it reads alone.
func (c *Client) waitShared(ctx context.Context, f *sharedFlight, read func(context.Context) (sharedValue, error)) (sharedValue, error) {
	select {
	case <-f.done:
	case <-ctx.Done():
		return sharedValue{}, ctx.Err()
	}
	if f.err != nil && ctx.Err() == nil &&
		(errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded) || errors.Is(f.err, errSharedRead)) {
		return read(ctx)
	}
	return f.v, f.err
}

// ForgetShared drops owner/name's shared answers, for every access: an
// event said the repository changed (renamed, transferred, its default
// branch or visibility changed, removed from the installation). With a
// branch, only that branch's head goes (a push to it). A read in flight
// for it isn't kept when it ends. A nil client has nothing to drop.
func (c *Client) ForgetShared(owner, name, branch string) {
	if c == nil || owner == "" || name == "" {
		return
	}
	repo := strings.ToLower(owner + "/" + name)
	match := func(k sharedKey) bool {
		return k.repo == repo && (branch == "" || k.head && k.branch == branch)
	}
	s := &c.sharedRd
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept != nil {
		s.kept.DeleteFunc(match)
	}
	for k, f := range s.flights {
		if match(k) {
			f.stale = true
		}
	}
}
