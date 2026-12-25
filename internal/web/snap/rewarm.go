package snap

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// Lister is a Store that can say which repositories' data for a page was
// read lately (store.DB's page_snaps).
type Lister interface {
	RecentPageSnapRepos(ctx context.Context, page string, since time.Time, limit int) ([]string, error)
}

// Locker is a Store that can keep two server copies from doing the same
// work: fn runs only for the copy that gets repo's lock for page; locked
// is false, with fn not run, for the others.
type Locker interface {
	WithPageSnapLock(ctx context.Context, repo, page string, fn func(ctx context.Context) error) (locked bool, err error)
}

// RecentPageSnapRepos is Lister for the in-memory store.
func (m *MemoryStore) RecentPageSnapRepos(_ context.Context, page string, since time.Time, limit int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type rec struct {
		repo string
		at   time.Time
	}
	var recs []rec
	for k, v := range m.m {
		if k[1] == page && !v.at.Before(since) {
			recs = append(recs, rec{k[0], v.at})
		}
	}
	for i := range recs { // newest first (few records)
		for j := i + 1; j < len(recs); j++ {
			if recs[j].at.After(recs[i].at) {
				recs[i], recs[j] = recs[j], recs[i]
			}
		}
	}
	var out []string
	for _, r := range recs {
		if len(out) == limit {
			break
		}
		out = append(out, r.repo)
	}
	return out, nil
}

// WithPageSnapLock is Locker for the in-memory store: copies that share it
// take turns, and one that finds the lock held skips.
func (m *MemoryStore) WithPageSnapLock(ctx context.Context, repo, page string, fn func(ctx context.Context) error) (bool, error) {
	key := [2]string{strings.ToLower(repo), page}
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[[2]string]bool{}
	}
	if m.locks[key] {
		m.mu.Unlock()
		return false, nil
	}
	m.locks[key] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.locks, key)
		m.mu.Unlock()
	}()
	return true, fn(ctx)
}

// RewarmOptions says which repositories Rewarm reads and how fast.
type RewarmOptions struct {
	// Since: only repositories whose data was read at or after it count as
	// opened lately. Max caps how many are read; Parallel is how many are
	// read at a time.
	Since         time.Time
	Max, Parallel int
	// Want reports whether repo is one of this server's (nil: all).
	Want func(repo string) bool
	// Held reports that the code host's limit is low: Rewarm reads no more
	// (nil: never).
	Held func(repo string) bool
}

// Rewarm reads again, in the background, the repositories whose saved data
// for the page has another shape than this code's (ErrShape: a deploy
// changed it) and was read lately, so the first visit finds current data
// instead of "Reading…". Data of the same shape is left alone. Data that
// only lacks fields is read again too: until then a visit may show it
// (EntryOlder). Any other is never shown. Each read is at Background
// priority, at most
// Parallel at a time, and each repository is read once however many
// copies start together (Locker). It returns how many it read.
func (p *Page[H, T]) Rewarm(ctx context.Context, h H, o RewarmOptions) (read int) {
	c := p.Cache(h)
	lister, ok := c.Store.(Lister)
	if !ok || o.Max <= 0 {
		return 0
	}
	repos, err := lister.RecentPageSnapRepos(ctx, p.Name, o.Since, o.Max)
	if err != nil {
		h.Log().Warn("page data: listing the repositories to read again", "page", p.Name, "err", err)
		return 0
	}
	par := max(o.Parallel, 1)
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		stop bool
		sem  = make(chan struct{}, par)
	)
	for _, repo := range repos {
		if ctx.Err() != nil || (o.Want != nil && !o.Want(repo)) || !p.shapeRefused(h, repo) {
			continue
		}
		sem <- struct{}{}
		mu.Lock()
		halt := stop
		mu.Unlock()
		if halt || (o.Held != nil && o.Held(repo)) {
			<-sem
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if p.rewarmOne(ctx, h, repo, o) {
				mu.Lock()
				read++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return read
}

// shapeRefused reports whether repo's saved data is of another shape.
func (p *Page[H, T]) shapeRefused(h H, repo string) bool {
	c := p.Cache(h)
	ctx, cancel := context.WithTimeout(context.Background(), SavedTimeout)
	defer cancel()
	data, at, found, err := c.Store.PageSnap(ctx, repo, p.Name)
	if err != nil || !found || at.IsZero() {
		return false
	}
	_, err = p.Decode(data)
	return errors.Is(err, ErrShape)
}

// rewarmOne reads repo's data once and saves it, under the lock that keeps
// another copy from reading it too. It reports whether it read.
func (p *Page[H, T]) rewarmOne(ctx context.Context, h H, repo string, o RewarmOptions) (did bool) {
	c := p.Cache(h)
	work := func(ctx context.Context) error {
		if !p.shapeRefused(h, repo) { // another copy just saved it
			return nil
		}
		rctx, cancel := context.WithTimeout(integration.WithPriority(integration.WithCaller(ctx, "page"), integration.Background), p.Timeout)
		defer cancel()
		d, unreadable := p.Read(h, rctx, repo)
		did = true
		p.Save(h, repo, d, unreadable, h.Now())
		return nil
	}
	if l, ok := c.Store.(Locker); ok {
		if _, err := l.WithPageSnapLock(ctx, repo, p.Name, work); err != nil {
			h.Log().Warn("page data: reading again after an update", "page", p.Name, "repo", repo, "err", err)
		}
		return did
	}
	_ = work(ctx)
	return did
}
