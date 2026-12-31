package route

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/savework"
)

// Invalidate drops the cached view of repo, so the next decision reads the
// git host again (prerequisites known to be closed excepted), and the next
// page too, without waiting for a burst to settle. A released claim or a
// saved setting calls it; webhooks call Changed, which drops only what
// they change.
func (r *Router) Invalidate(repo string) {
	defer r.SaveWaiting() // runs after the unlock below
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen == nil {
		r.gen = map[string]uint64{}
	}
	r.gen[strings.ToLower(repo)]++ // a read in flight now won't be cached
	r.forgetMainChecksLocked(repo)
	// Every part of the snapshot changed, at once: no burst to wait for.
	p := r.partsFor(strings.ToLower(repo))
	before := p.gen
	for i := range p.gen {
		p.gen[i]++
	}
	p.plain = p.gen[partPulls]
	p.settle, p.urgent = r.now(), true
	r.dropSavedLocked(strings.ToLower(repo), before, p.settle) // and the saved parts
	delete(r.tasks, strings.ToLower(repo))
	// Prerequisites read as closed stay closed unless reopened, which the
	// "reopened" webhook forgets one by one (RestoreTask), with closedFor as
	// a backstop. Keeping them lets decisions spend their few reads on the
	// refs not read yet, however often webhooks arrive; open and unreadable
	// ones are read again. A number the git host says doesn't exist is kept
	// the same way (closedFor at most), so a burst of webhooks doesn't read
	// the same 404 again each time (#5174).
	r.dropOpenStates(strings.ToLower(repo))
	delete(r.allOpen, strings.ToLower(repo))
	if r.cache != nil {
		r.cache.DeleteFunc(func(k string) bool { return strings.EqualFold(k, repo) })
	}
}

// The parts of a snapshot, each read from the git host on its own, so a
// webhook drops only what it changes (Changed, #3501).
const (
	partInfo   = iota // the repository: its default branch
	partPulls         // the open pull requests
	partRecent        // the pull requests active in the last 24 hours
	partQueue         // the CI queue
	partMain          // the default branch's runs
	nParts
)

// partGens counts the changes to each part of a repository's snapshot.
type partGens [nParts]uint64

func (g partGens) sum() uint64 {
	var n uint64
	for _, v := range g {
		n += v
	}
	return n
}

const (
	// changeSettle is how long pages and the dispatcher wait after a
	// webhook change before they read the changed parts again, so a burst
	// (a CI run's jobs finishing one after another) makes one read.
	changeSettle = 10 * time.Second
	// maxCarried caps the pull requests kept from webhooks per repository
	// until the open list is read again; past it, the list is read again.
	maxCarried = 50
)

// repoParts is what changed in one repository's snapshot.
type repoParts struct {
	gen partGens
	// plain is the open list's change count at its last change no pull
	// request came with (it must be listed again); pend holds the pull
	// requests webhooks carried with a count above floor.
	plain, floor uint64
	pend         []pendPull
	// settle: from then pages and the dispatcher read the changed parts
	// again (zero: nothing changed since the last read). urgent: an
	// Invalidate, which doesn't wait. followed: a caller was told to follow
	// up at settle (Changed).
	settle           time.Time
	urgent, followed bool
}

// pendPull is a pull request as a webhook carried it, with the open list's
// change count it made.
type pendPull struct {
	gen uint64
	pr  codehost.Change
}

// partsFor is key's repoParts, made on first use. The caller holds r.mu.
func (r *Router) partsFor(key string) *repoParts {
	if r.parts == nil {
		r.parts = map[string]*repoParts{}
	}
	p := r.parts[key]
	if p == nil {
		p = &repoParts{}
		r.parts[key] = p
	}
	return p
}

// snapGen is key's snapshot generation: every change to its parts added
// up. The caller holds r.mu.
func (r *Router) snapGen(key string) uint64 {
	if p := r.parts[key]; p != nil {
		return p.gen.sum()
	}
	return 0
}

// changedLocked reports whether a webhook changed a part of s since it was
// read. The caller holds r.mu.
func (r *Router) changedLocked(key string, s *snapshot) bool {
	p := r.parts[key]
	return p != nil && p.gen != s.parts
}

// settledLocked reports whether key's changes may be read again by pages
// and the dispatcher: the burst they came in has settled, or an
// Invalidate asked for them at once. The caller holds r.mu.
func (r *Router) settledLocked(key string, now time.Time) bool {
	p := r.parts[key]
	return p == nil || p.urgent || !now.Before(p.settle)
}

// readDone notes that snap was cached for key: the pull requests it holds
// are no longer kept, and with nothing changed since its read, no burst is
// waiting. The caller holds r.mu.
func (r *Router) readDone(key string, snap *snapshot) {
	p := r.partsFor(key)
	if g := snap.parts[partPulls]; g > p.floor {
		kept := p.pend[:0]
		for _, e := range p.pend {
			if e.gen > g {
				kept = append(kept, e)
			}
		}
		clear(p.pend[len(kept):])
		p.pend, p.floor = kept, g
	}
	if p.gen == snap.parts {
		p.settle, p.urgent, p.followed = time.Time{}, false, false
	}
}

// Change is what one webhook says changed in a repository (Changed).
type Change struct {
	// Tasks: the ready task list (an issue changed, or a merge, which docs
	// and release-notes tasks follow).
	Tasks bool
	// Issue: this issue's or pull request's open state, as a prerequisite
	// (After:), is read again.
	Issue int
	// Pull: this pull request as the webhook carried it, put in the open
	// list in place of listing them all again (State other than "open":
	// taken out). Its files are read again only when its head moved.
	Pull *codehost.Change
	// Pulls: the open pull requests are listed again.
	Pulls bool
	// Merged: a pull request closed, so the last 24 hours' list is read
	// again.
	Merged bool
	// Queue: the CI queue; Main: the default branch's runs.
	Queue, Main bool
	// Follow: the caller acts on the change (runs the dispatcher) once its
	// burst settles; Changed says when.
	Follow bool
}

// Changed drops only what c says changed in repo's cached view (#3501),
// where Invalidate drops it all. A decision (Next, Claim) reads the changed
// parts again at once; pages and the dispatcher keep the last read until
// the burst settles (Settle after its first change), then read them once.
// With c.Follow, the first such change of a burst gets follow true and
// how long until the burst settles: the caller acts then (the others of
// the burst are covered by that).
func (r *Router) Changed(repo string, c Change) (wait time.Duration, follow bool) {
	key := strings.ToLower(repo)
	now := r.now()
	defer r.SaveWaiting() // runs after the unlock below
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changedAt == nil {
		r.changedAt = listcache.NewLRU[string, time.Time](maxLast, maxLast, repoOwner)
	}
	r.changedAt.Put(key, now)
	if c.Tasks || c.Issue > 0 || c.Pull != nil || c.Pulls {
		// Tasks, the question label's list and prerequisites read now
		// aren't cached (they follow r.gen).
		if r.gen == nil {
			r.gen = map[string]uint64{}
		}
		r.gen[key]++
	}
	if c.Tasks {
		delete(r.tasks, key)
		delete(r.allOpen, key)
	}
	if c.Issue > 0 {
		// Read as closed stays closed unless reopened (RestoreTask).
		if st, ok := r.stateOf(key, c.Issue); ok && st.state != refClosed {
			r.forgetState(key, c.Issue)
		}
		delete(r.allOpen, key)
	}
	p := r.partsFor(key)
	before := p.gen
	if c.Pull != nil && !fromSaved(*c.Pull) {
		p.gen[partPulls]++
		if r.cachedLocked(key) == nil && r.last[key] == nil || len(p.pend) >= maxCarried {
			// Nothing to put it in (the next read lists them all), or too
			// many kept: list them again.
			p.plain = p.gen[partPulls]
			p.pend, p.floor = nil, p.gen[partPulls]
		} else {
			p.pend = append(p.pend, pendPull{gen: p.gen[partPulls], pr: *c.Pull})
		}
	}
	if c.Pulls {
		p.gen[partPulls]++
		p.plain = p.gen[partPulls]
	}
	if c.Merged {
		p.gen[partRecent]++
	}
	if c.Queue {
		p.gen[partQueue]++
	}
	if c.Main {
		p.gen[partMain]++
	}
	if p.gen == before {
		return 0, c.Follow // nothing in the snapshot changed: no burst to wait for
	}
	r.dropSavedLocked(key, before, now) // the changed parts' saved rows too
	if !p.urgent && (p.settle.IsZero() || !now.Before(p.settle)) {
		settle := r.Settle
		if settle == 0 {
			settle = changeSettle
		}
		// A new burst: the one before was read, or is due to be.
		p.settle, p.followed = now.Add(max(settle, 0)), false
	}
	if !c.Follow || p.followed {
		return 0, false
	}
	p.followed = true
	return max(p.settle.Sub(now), 0), true
}

// fromSaved reports whether p was opened from a saved branch of its own
// repository (savework.Named): a run's unfinished edits, not work handed in.
func fromSaved(p codehost.Change) bool { return !p.FromFork && savework.Named(p.Head) }

// withoutSaved is open without the pull requests someone opened from a saved
// branch: they hold no files, count as nobody's work and get no reviewer.
func withoutSaved(open []codehost.Change) []codehost.Change {
	return slices.DeleteFunc(slices.Clone(open), fromSaved)
}

// newestCarried is each carried pull request's newest copy (latest updated,
// then latest arrived), and their numbers in the order they came.
func newestCarried(carried []pendPull) (newest map[int]codehost.Change, order []int) {
	newest = map[int]codehost.Change{}
	for _, e := range carried {
		old, ok := newest[e.pr.Number]
		if !ok {
			order = append(order, e.pr.Number)
		}
		if !ok || !e.pr.Updated.Before(old.Updated) {
			newest[e.pr.Number] = e.pr
		}
	}
	return newest, order
}

// carryPulls is open with the pull requests webhooks carried put in: for
// each number the newest one (latest updated, then latest arrived), unless
// the list already holds a newer copy. An open one replaces its copy or
// joins the list (newest created first, as the git host lists them); a
// closed one leaves it. open isn't changed.
func carryPulls(open []codehost.Change, carried []pendPull) []codehost.Change {
	newest, order := newestCarried(carried)
	out := slices.Clone(open)
	for _, n := range order {
		pr := newest[n]
		i := slices.IndexFunc(out, func(p codehost.Change) bool { return p.Number == n })
		if i >= 0 && out[i].Updated.After(pr.Updated) {
			continue // the list's copy is newer: this delivery came late
		}
		switch {
		case pr.State != codehost.ChangeOpen:
			if i >= 0 {
				out = slices.Delete(out, i, i+1)
			}
		case i >= 0:
			out[i] = pr
		default:
			at := slices.IndexFunc(out, func(p codehost.Change) bool { return p.Created.Before(pr.Created) })
			if at < 0 {
				at = len(out)
			}
			out = slices.Insert(out, at, pr)
		}
	}
	return out
}

// carryEnded is ended (when each pull request was told merged or closed)
// with the carried deliveries put in: a pull request whose newest copy is
// closed is added at now (an earlier time stays), one whose newest copy is
// open again is dropped. ended isn't changed.
func carryEnded(ended map[int]time.Time, carried []pendPull, now time.Time) map[int]time.Time {
	newest, order := newestCarried(carried)
	out := make(map[int]time.Time, len(ended)+len(order))
	maps.Copy(out, ended)
	for _, n := range order {
		if newest[n].State == codehost.ChangeOpen {
			delete(out, n)
		} else if _, ok := out[n]; !ok {
			out[n] = now
		}
	}
	return out
}

// cachedSnapshot is repo's snapshot if one was read within CacheFor, or
// nil. It never calls the git host.
func (r *Router) cachedSnapshot(repo string) *snapshot {
	ttl := r.CacheFor
	if ttl == 0 {
		ttl = time.Minute
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.ToLower(repo)
	if s := r.cachedLocked(key); s != nil && s.settingsErr == nil && r.now().Sub(s.at) < ttl && !r.changedLocked(key, s) {
		return s
	}
	return nil
}

// snapshot reads open pull requests and pace signals, reusing a read made
// within CacheFor (within dispatchReuse for a dispatcher run, see
// Dispatch). Callers asking at the same time share one read.
func (r *Router) snapshot(ctx context.Context, repo string) (*snapshot, error) {
	ttl := r.CacheFor
	if ttl == 0 {
		ttl = time.Minute
	}
	if reuse, _ := ctx.Value(dispatchKey{}).(bool); reuse && ttl > 0 {
		ttl = max(ttl, dispatchReuse)
	}
	key := strings.ToLower(repo) // one cache entry however the name is spelled
	if s := r.reusableSnapshot(ctx, repo, key, ttl); s != nil {
		return s, nil
	}
	r.mu.Lock()
	gen := r.snapGen(key)
	r.mu.Unlock()
	// The key holds the generation: a decision made after a webhook or a
	// released claim (Changed, Invalidate) never joins a read that started
	// before it, so it sees the pull request just opened.
	kind := "snap"
	if r.longReuse(ctx) {
		kind = "snap+" // never shared with a decision's read (shorter reuse)
	}
	v, err := r.reads.do(ctx, readKey(kind, key, gen), func(ctx context.Context) (any, error) {
		// A caller that looked just before another read ended and asked just
		// after it gets that read's stored answer, not a second read.
		if s := r.reusableSnapshot(ctx, repo, key, ttl); s != nil {
			return s, nil
		}
		return r.readSnapshot(ctx, repo)
	})
	if err != nil {
		return nil, err
	}
	snap := v.(*snapshot)
	if !r.usable(repo, snap) {
		// A shared read that started while the settings couldn't be
		// read, and they can be now: read once more, on them.
		return r.readSnapshot(ctx, repo)
	}
	return snap, nil
}

// reusableSnapshot returns repo's stored snapshot when it may be served
// to ctx now (read within ttl, not changed by a webhook the caller must see,
// read on the settings in force), or nil. The caller must not hold r.mu.
func (r *Router) reusableSnapshot(ctx context.Context, repo, key string, ttl time.Duration) *snapshot {
	decide, _ := ctx.Value(decideKey{}).(bool)
	now := r.now()
	r.mu.Lock()
	s := r.cachedLocked(key)
	ok := s != nil
	// Parts a webhook changed are read again at once for a decision; pages
	// and the dispatcher wait for the burst to settle (Changed), so many
	// events make one read.
	reuse := ok && (!r.changedLocked(key, s) || !decide && !r.settledLocked(key, now))
	r.mu.Unlock()
	if reuse && now.Sub(s.at) < ttl && r.usable(repo, s) {
		return s
	}
	return nil
}

// usable reports whether s may still be served for repo: it was read on
// the settings in force, or they still can't be read. A snapshot read
// without them (settingsErr) is never served once they can be read again,
// so nothing (the dispatcher's pace target included) is worked out on the
// server's settings after the repository's own are back. The caller must
// not hold r.mu: reading the settings may call the git host.
func (r *Router) usable(repo string, s *snapshot) bool {
	if s.settingsErr == nil {
		return true
	}
	_, err := r.cfg(repo)
	return err != nil
}

// longReuse reports whether ctx is a dispatcher run's (Dispatch), not a
// decision's: only it may reuse unchanged parts for longer (partTTL).
func (r *Router) longReuse(ctx context.Context) bool {
	reuse, _ := ctx.Value(dispatchKey{}).(bool)
	decide, _ := ctx.Value(decideKey{}).(bool)
	return reuse && !decide
}

// partTTL is how long rebuild reuses a part no webhook changed since its
// read. A dispatcher run reuses it for dispatch.BackstopLive, the pace of
// the backstop that catches a missed webhook (it can't be shorter without
// reading what an event would have told), as long as webhooks for repo
// arrive (Changed within dispatch.WebhookSilence). Otherwise, and for
// decisions, pages and saved parts, it is ttl (CacheFor). The caller holds
// r.mu.
func (r *Router) partTTL(ctx context.Context, key string, ttl time.Duration, now time.Time) time.Duration {
	if ttl <= 0 || !r.longReuse(ctx) {
		return ttl
	}
	if r.changedAt != nil {
		if at, ok := r.changedAt.Get(key); ok && now.Sub(at) < dispatch.WebhookSilence {
			return max(ttl, dispatch.BackstopLive)
		}
	}
	return ttl
}

// decisionSnapshot is the snapshot a decision (Next, Claim) is made on:
// one read within CacheFor, even with a Dispatch ctx (a dispatcher run's
// longer reuse is for Status alone). See decideOn.
func (r *Router) decisionSnapshot(ctx context.Context, repo string) (*snapshot, error) {
	ctx = context.WithValue(ctx, decideKey{}, true)
	return r.decideOn(context.WithValue(ctx, dispatchKey{}, false), repo)
}

// decideKey marks a decision's ctx (decisionSnapshot): it reads the parts
// a webhook changed at once, never waiting for a burst to settle.
type decideKey struct{}

// decideOn is the snapshot a decision is made on; its caller has just read
// the settings in force. A snapshot read while they couldn't be
// (settingsErr) is never decided on: it is dropped and read again once,
// and if that read still couldn't read them, its error is returned. A git
// host error is a HostError.
func (r *Router) decideOn(ctx context.Context, repo string) (*snapshot, error) {
	snap, err := r.snapshot(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	if snap.settingsErr == nil {
		return snap, nil
	}
	r.dropUnknown(repo)
	if snap, err = r.snapshot(ctx, repo); err != nil {
		return nil, hostErr(err)
	}
	if snap.settingsErr != nil {
		return nil, snap.settingsErr
	}
	return snap, nil
}

// dropUnknown forgets repo's cached and last snapshots read while the
// settings in force couldn't be (settingsErr), so the next read is fresh.
func (r *Router) dropUnknown(repo string) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.cachedLocked(key); s != nil && s.settingsErr != nil {
		r.cache.Delete(key)
	}
	if s := r.last[key]; s != nil && s.settingsErr != nil {
		delete(r.last, key)
	}
}

// Quiet repositories (#573): a page shows a repository's last snapshot
// while one fresh read runs in the background; it asks for that read once
// the snapshot is older than CacheFor, or quietFor when nothing is going on
// (no claims, no open agent pull requests, main green, and no webhook since
// the read). A webhook (Invalidate) wakes it at once: the next view waits
// for one fresh, shared read, except a page's (ShowLast), which shows the
// last snapshot meanwhile. A snapshot older than staleMax is never
// shown either.
const (
	quietRefresh = 5 * time.Minute
	staleMax     = 15 * time.Minute
	maxLast      = 5000 // repositories whose last snapshot is kept
)

// readKey is the shared-read key of kind for repo (lower case) at
// generation gen (see Invalidate).
func readKey(kind, repo string, gen uint64) string {
	return kind + "\x00" + repo + "\x00" + strconv.FormatUint(gen, 10)
}

// LastRead is when repo was last read from the git host in full (its
// snapshot), zero if never since start. It never calls the git host.
func (r *Router) LastRead(repo string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.last[strings.ToLower(repo)]; s != nil {
		return s.at
	}
	return time.Time{}
}

type freshKey struct{}

// Fresh makes Status, Queue and OpenPulls called with ctx read like a
// decision (a snapshot at most CacheFor old, read again after a webhook)
// instead of the quiet back-off pages get. The dispatcher uses it: it
// decides whether to start agents, so it shouldn't act on a snapshot
// minutes old; reads of unchanged lists cost GitHub nothing (304s).
func Fresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshKey{}, true)
}

// dispatchReuse is how long a dispatcher run (Dispatch) reuses a snapshot:
// just over the dispatcher's one-minute backstop tick, so a tick with
// nothing new reuses the read of the tick before instead of reading the
// git host again in full (#3355).
const dispatchReuse = 90 * time.Second

type dispatchKey struct{}

// Dispatch is Fresh for a dispatcher run: Status, Queue and OpenPulls with
// ctx reuse a snapshot read within dispatchReuse (or CacheFor, if longer)
// as long as no webhook or released claim dropped it since (Invalidate);
// a CacheFor below zero still reuses nothing. Next, Claim and the other
// decisions keep CacheFor whatever ctx says.
func Dispatch(ctx context.Context) context.Context {
	return context.WithValue(Fresh(ctx), dispatchKey{}, true)
}

// OpenPulls is repo's open pull requests from the same snapshot as Status
// (see view and Fresh), so callers don't list them again (#573). The list
// is a copy, slices of each pull request included (Files, Closes, Fixes,
// PartOf), so
// changing the result never changes the snapshot.
func (r *Router) OpenPulls(ctx context.Context, repo string) ([]codehost.Change, error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	out := slices.Clone(snap.open)
	for i := range out {
		out[i].Files = slices.Clone(out[i].Files)
		out[i].Closes = slices.Clone(out[i].Closes)
		out[i].Fixes = slices.Clone(out[i].Fixes)
		out[i].ClosingRefs = slices.Clone(out[i].ClosingRefs)
		out[i].PartOf = slices.Clone(out[i].PartOf)
		out[i].Labels = slices.Clone(out[i].Labels)
	}
	return out, nil
}

// WaitReads returns once no git host read of the Router is in flight,
// background refreshes included. The simulator calls it between its steps,
// so a refresh never races the changes its next step makes and the same
// seed gives the same run (#2339). Nothing that serves requests needs it.
func (r *Router) WaitReads() {
	r.reads.wait()
}

// view is the snapshot pages and status show: repo's last snapshot,
// refreshed in the background when it is due (see quietRefresh), so many
// tabs and agents asking cause at most one git host read per repository.
// Only with no recent snapshot does the caller wait for a read, or after a
// webhook changed it, unless ctx is a page's (ShowLast).
func (r *Router) view(ctx context.Context, repo string) (*snapshot, error) {
	if fresh, _ := ctx.Value(freshKey{}).(bool); fresh {
		return r.snapshot(ctx, repo)
	}
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	s := r.last[key]
	gen := r.snapGen(key)
	changed := s != nil && r.changedLocked(key, s) && r.settledLocked(key, now)
	r.mu.Unlock()
	if changed && showLast(ctx) && now.Sub(s.at) < staleMax && r.usable(repo, s) {
		// A page (ShowLast) after a webhook: the last snapshot now, the
		// fresh read in the background, and OnRebuilt once it is in.
		r.rebuildBehind(ctx, repo, key, gen)
		return s, nil
	}
	if s == nil || changed || now.Sub(s.at) >= staleMax || !r.usable(repo, s) {
		// None yet, too old, a webhook said it changed (and its burst
		// settled), or read without the settings that can be read now:
		// wait for a fresh read (shared with everyone else asking).
		return r.snapshot(ctx, repo)
	}
	due := r.CacheFor
	if due == 0 {
		due = time.Minute
	}
	if len(r.Leases.Active(repo, now)) == 0 && s.signals.OpenPulls == 0 && !s.signals.MainRed {
		due = max(due, quietRefresh)
	}
	if now.Sub(s.at) >= due {
		r.reads.background(ctx, readKey("snap", key, gen), func(ctx context.Context) (any, error) {
			return r.refresh(ctx, repo, s)
		})
	}
	return s, nil
}

type showLastKey struct{}

// ShowLast makes Status, Queue, OpenPulls and the other reads of the
// snapshot pages show (view) called with ctx return the last snapshot at
// once after a webhook changed it, while the fresh read runs in the
// background (one per repository, shared with anyone else asking), instead
// of waiting for it. OnRebuilt hears when that read is in. Only for what a
// page displays: a decision (Next, Claim, a merge, Fresh, Dispatch) never
// uses it and still waits for the read after a webhook. Fresh wins over it.
// Without any snapshot, one too old (staleMax) or read on other settings,
// the caller still waits.
func ShowLast(ctx context.Context) context.Context {
	return context.WithValue(ctx, showLastKey{}, true)
}

func showLast(ctx context.Context) bool {
	v, _ := ctx.Value(showLastKey{}).(bool)
	return v
}

// OnRebuilt sets f, called (outside the Router's locks, never twice for one
// read) with the repository whose fresh snapshot a ShowLast caller didn't
// wait for is now read, so open pages can ask again. Set it once, before
// serving; nil calls nothing.
func (r *Router) OnRebuilt(f func(repo string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rebuilt = f
}

// rebuildBehind starts, or joins, the shared read of repo at generation gen
// that a waiting caller (snapshot) would make, without waiting for it, and
// calls OnRebuilt once it ends well. Many callers while it runs: one read,
// one call.
func (r *Router) rebuildBehind(ctx context.Context, repo, key string, gen uint64) {
	fkey := readKey("snap", key, gen)
	c, _ := r.reads.start(integration.WithCaller(ctx, "refresher"), fkey, func(ctx context.Context) (any, error) {
		return r.readSnapshot(ctx, repo)
	})
	r.mu.Lock()
	if r.telling[fkey] {
		r.mu.Unlock()
		return
	}
	if r.telling == nil {
		r.telling = map[string]bool{}
	}
	r.telling[fkey] = true
	r.mu.Unlock()
	r.reads.running.Add()
	go func() {
		defer r.reads.running.Done()
		<-c.done
		r.mu.Lock()
		delete(r.telling, fkey)
		f := r.rebuilt
		r.mu.Unlock()
		if c.err == nil && f != nil {
			f(repo)
		}
	}()
}

// refresh is view's background read of repo, due because s is old. Another
// read may have finished between the caller looking at s and this one
// starting: when r.last is now newer than s (read later, or after a
// webhook), it is not due any more and the git host isn't read.
func (r *Router) refresh(ctx context.Context, repo string, s *snapshot) (*snapshot, error) {
	r.mu.Lock()
	cur := r.last[strings.ToLower(repo)]
	r.mu.Unlock()
	if cur != nil && newer(cur, s) {
		return cur, nil
	}
	return r.readSnapshot(ctx, repo)
}

// newer reports whether snapshot a replaces b as a repository's last: a
// later generation (read after a webhook), or the same generation read
// later. Reads can finish out of order, so a slow one that started first
// never replaces a read that started after it.
func newer(a, b *snapshot) bool {
	if a.gen != b.gen {
		return a.gen > b.gen
	}
	if !a.at.Equal(b.at) {
		return a.at.After(b.at)
	}
	return a.built.After(b.built)
}

// snapCacheLocked returns r.cache, made on first use: at most maxLast
// snapshots, evicted per organization like r.changedAt. The caller holds
// r.mu.
func (r *Router) snapCacheLocked() *listcache.LRU[string, *snapshot] {
	if r.cache == nil {
		r.cache = listcache.NewLRU[string, *snapshot](maxLast, maxLast, repoOwner)
	}
	return r.cache
}

// cachedLocked is repo key's (lower case) cached snapshot, nil when none.
// The caller holds r.mu.
func (r *Router) cachedLocked(key string) *snapshot {
	if r.cache == nil {
		return nil
	}
	s, _ := r.cache.Get(key)
	return s
}

// repoOwner is the owner part of a repository name, lower case: the group
// the per-organization caches evict by.
func repoOwner(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner
}

// evictLast makes room in r.last for a snapshot of key: the oldest snapshot
// of the organization with the most (the one that is full of its own, never
// another's). The caller holds r.mu.
func (r *Router) evictLast(key string) {
	counts := map[string]int{}
	for k := range r.last {
		counts[repoOwner(k)]++
	}
	big := ""
	for o, n := range counts {
		if n > counts[big] || n == counts[big] && o < big {
			big = o
		}
	}
	victim, oldest := "", time.Time{}
	for k, s := range r.last {
		if repoOwner(k) != big || k == key {
			continue
		}
		if victim == "" || s.at.Before(oldest) || s.at.Equal(oldest) && k < victim {
			victim, oldest = k, s.at
		}
	}
	if victim != "" {
		delete(r.last, victim)
	}
}

// keepLast makes snap repo key's last snapshot unless the one kept is
// newer. The caller holds r.mu.
func (r *Router) keepLast(key string, snap *snapshot) {
	if r.last == nil {
		r.last = map[string]*snapshot{}
	}
	if len(r.last) >= maxLast && r.last[key] == nil {
		r.evictLast(key)
	}
	if old := r.last[key]; old == nil || old == snap || !newer(old, snap) {
		r.last[key] = snap
	}
}

// readSnapshot reads repo from the git host and caches the result: only
// the parts a webhook changed or that are older than CacheFor (rebuild).
func (r *Router) readSnapshot(ctx context.Context, repo string) (*snapshot, error) {
	return r.rebuild(ctx, repo, false)
}

// rebuild reads repo's snapshot again: every part when full is set, or
// when there is no usable snapshot to build on; otherwise the parts a
// webhook changed since it (Changed) and those read more than CacheFor ago,
// keeping the others. A pull request a webhook carried is put in the open
// list as it came, without listing them again. What follows from the open
// list (files, agent pull requests, those waiting for review), the runner
// wait and the merge ceiling is worked out again each time, from their own
// caches.
func (r *Router) rebuild(ctx context.Context, repo string, full bool) (*snapshot, error) {
	now := r.now()
	key := strings.ToLower(repo)
	ttl := r.CacheFor
	if ttl == 0 {
		ttl = time.Minute
	}
	// Which pull requests are agents', and the CI runners, follow the
	// settings in force. While those can't be read (ConfigFor) the board is
	// still read, on the server's settings with no listed agent accounts,
	// and marked so that nothing is decided on it (settingsErr).
	cfg, cfgErr := r.cfg(repo)
	if cfgErr != nil {
		cfg = r.Config
	}
	if !full && cfgErr == nil {
		r.loadSaved(ctx, repo, ttl) // a new copy: start from the saved parts
	}
	r.mu.Lock()
	p := r.partsFor(key)
	cur := p.gen
	base := r.cachedLocked(key)
	if l := r.last[key]; base == nil || l != nil && newer(l, base) {
		base = l
	}
	if seed := r.takeSeed(key); base == nil {
		base = seed // the saved parts, read before start: their change counts are zero
	}
	if full || cfgErr != nil || base != nil && base.settingsErr != nil {
		base = nil // read on other settings, or none wanted: read it all
	}
	ttl = r.partTTL(ctx, key, ttl, now)
	need := func(part int) bool {
		// Main's runs that couldn't be read are read again at the next
		// decision, not kept as read until the part is due.
		return base == nil || base.parts[part] != cur[part] || now.Sub(base.partAt[part]) >= ttl ||
			(part == partMain && !base.mainKnown)
	}
	// The open list changed only by pull requests webhooks carried, all of
	// them kept: put those in it instead of listing them again.
	var carried []pendPull
	patch := need(partPulls) && base != nil && now.Sub(base.partAt[partPulls]) < ttl &&
		p.plain <= base.parts[partPulls] && p.floor <= base.parts[partPulls]
	if patch {
		for _, e := range p.pend {
			if e.gen > base.parts[partPulls] {
				carried = append(carried, e)
			}
		}
	}
	r.mu.Unlock()

	owner, name, _ := strings.Cut(repo, "/")
	snap := &snapshot{repo: repo, built: now, gen: cur.sum(), parts: cur, settingsErr: cfgErr}
	var fresh [nParts]bool // the parts read from the git host now, to be saved
	if need(partInfo) {
		branch, err := r.SrcOf(repo).DefaultBranch(ctx, owner, name)
		if err != nil {
			return nil, err
		}
		snap.branch, snap.partAt[partInfo] = branch, now
		fresh[partInfo] = true
	} else {
		snap.branch, snap.partAt[partInfo] = base.branch, base.partAt[partInfo]
	}
	var open []codehost.Change
	var was map[string]int // branches open when saved, checked against this fresh list
	switch {
	case patch:
		open, snap.partAt[partPulls] = carryPulls(base.open, carried), base.partAt[partPulls]
		snap.endedPulls = carryEnded(base.endedPulls, carried, now)
	case need(partPulls):
		var err error
		if open, err = r.SrcOf(repo).OpenChanges(ctx, owner, name); err != nil {
			return nil, err
		}
		open = withoutSaved(open)
		snap.partAt[partPulls] = now
		fresh[partPulls] = true
		r.mu.Lock()
		was = r.takeWas(key)
		r.mu.Unlock()
	default:
		open, snap.partAt[partPulls] = base.open, base.partAt[partPulls]
		snap.endedPulls = base.endedPulls
	}
	snap.open = open
	agentOpen := 0
	var agentPulls []codehost.Change
	allFiles, err := r.pullsFiles(ctx, repo, open)
	if err != nil {
		return nil, err
	}
	for i, p := range open {
		files := allFiles[i]
		isAgent := replay.IsAgent(p, cfg)
		if !isAgent && r.AgentPull != nil {
			isAgent = r.AgentPull(ctx, repo, p, cfg)
		}
		// A hand-off's pull request, opened by Mergepace's own App, is its
		// builder's as a listed author's is (ListedPull, #6643).
		listed := cfgErr == nil && (ListedAuthor(cfg.Agents.Authors, p.AuthorLogin) || (r.ListedPull != nil && r.ListedPull(ctx, repo, p, cfg)))
		snap.inFlight = append(snap.inFlight, InFlight{Source: "PR #" + strconv.Itoa(p.Number), Paths: files,
			PR: p.Number, Branch: p.Head, closes: p.Closes, fixes: p.Fixes, partOf: p.PartOf, fork: p.FromFork,
			author: p.AuthorLogin, listed: listed, agent: isAgent, opened: p.Created})
		if isAgent {
			agentOpen++
			agentPulls = append(agentPulls, p)
		}
	}
	r.forgetClosed(repo, open)
	if cfgErr == nil {
		snap.signals.Unreviewed = r.unreviewedPulls(ctx, repo, agentPulls)
	}

	mergedNums := map[int]bool{} // pull requests the recent read shows merged
	if need(partRecent) {
		recent, err := r.SrcOf(repo).ChangesActiveSince(ctx, owner, name, now.Add(-24*time.Hour))
		if err != nil {
			return nil, err
		}
		var opened, merged []time.Time
		for _, p := range recent {
			if !p.Merged.IsZero() {
				mergedNums[p.Number] = true
			}
			if !p.Merged.IsZero() && now.Sub(p.Merged) < 24*time.Hour {
				opened, merged = append(opened, p.Created), append(merged, p.Merged)
			}
		}
		// Time while everything was paused isn't merge time (#5622).
		hours := r.mergeHoursOf(ctx, repo, opened, merged, now)
		sort.Float64s(hours)
		if len(hours) > 0 {
			snap.signals.MergeHours = hours[len(hours)/2]
		}
		snap.merged = mergedInto(recent, snap.branch)
		snap.endedBranches = endedBranchesOf(recent)
		snap.partAt[partRecent] = now
		fresh[partRecent] = true
	} else {
		snap.signals.MergeHours, snap.partAt[partRecent] = base.signals.MergeHours, base.partAt[partRecent]
		snap.merged = base.merged
		snap.endedBranches = base.endedBranches
		if base.branch != snap.branch {
			snap.merged = nil // merges into another branch don't count
		}
	}
	reopened, known := r.reopensFor(ctx, repo, snap.merged)
	markDoneElsewhere(snap.inFlight, snap.merged, reopened, known)
	if was != nil {
		r.releaseClosedBranches(repo, was, open, func(pr int) bool {
			if mergedNums[pr] {
				return true
			}
			for _, m := range snap.merged {
				if m.pr == pr {
					return true
				}
			}
			return false
		})
	}
	snap.signals.OpenPulls = agentOpen
	// The oldest open agent pull request's age (#6458): the pace reason
	// names a stall that the merge time, of merged ones only, can't show.
	snap.signals.OldestOpenHours = 0
	for _, p := range agentPulls {
		if !p.Created.IsZero() && now.After(p.Created) {
			snap.signals.OldestOpenHours = max(snap.signals.OldestOpenHours, now.Sub(p.Created).Hours())
		}
	}
	snap.signals.Runners = cfg.CI.Runners
	if need(partQueue) {
		if q, err := r.SrcOf(repo).QueuedRuns(ctx, owner, name); err == nil {
			snap.signals.CIQueue = q
			fresh[partQueue] = true
		}
		snap.partAt[partQueue] = now
	} else {
		snap.signals.CIQueue, snap.partAt[partQueue] = base.signals.CIQueue, base.partAt[partQueue]
	}
	snap.runnerWait, snap.runnerWaitKnown = r.runnerWait(ctx, repo, now)
	snap.signals.Merge, snap.signals.Merges = r.mergeRead(ctx, repo, snap.branch, now)
	if need(partMain) || base.branch != snap.branch {
		if runs, err := r.mainRuns(ctx, owner, name, snap.branch); err == nil {
			going, rerunOn := r.mainRerunsFor(ctx, repo, runs)
			runs = withReruns(runs, going)
			var left []QuarantinedFailure
			snap.failing, left = r.leaveQuarantined(ctx, repo, failingRuns(runs))
			r.quarantinedFailed(ctx, repo, left)
			snap.greenAt = breakStart(runs)
			snap.redFrom = redStart(runs)
			snap.signals.MainRed = len(snap.failing) > 0
			snap.mainKnown, snap.mainUntested = true, len(runs) == 0
			snap.lost = r.runnerLost(ctx, repo, snap.failing)
			snap.mainFixRunning = mainFixRunning(runs, snap.failing, going, rerunOn, now)
			snap.deployOnly = !failedAgain(runs, snap.failing) && r.onlyDeploys(ctx, repo, snap.failing)
			r.noteMain(repo, snap.branch, snap.signals.MainRed, now)
			fresh[partMain] = true
		}
		snap.partAt[partMain] = now
	} else {
		snap.failing, snap.greenAt, snap.redFrom = base.failing, base.greenAt, base.redFrom
		snap.signals.MainRed, snap.mainKnown, snap.lost = base.signals.MainRed, base.mainKnown, base.lost
		snap.mainFixRunning, snap.partAt[partMain] = base.mainFixRunning, base.partAt[partMain]
		snap.deployOnly, snap.mainUntested = base.deployOnly, base.mainUntested
	}
	snap.at = snap.partAt[0]
	for _, at := range snap.partAt[1:] {
		if at.Before(snap.at) {
			snap.at = at
		}
	}

	r.mu.Lock()
	// A slow read that finishes last never replaces a newer cached one. One
	// read before a change is still cached: the parts it changed show as
	// changed (changedLocked), and are read again.
	if old := r.cachedLocked(key); old == nil || !newer(old, snap) {
		r.snapCacheLocked().Put(key, snap)
		r.readDone(key, snap)
		r.noteSavedLocked(key, snap, fresh)
	}
	// Shown by view until a newer read, webhook or not. A read that was
	// slow and started before a webhook, or before another read of the
	// same generation, must not replace the one that finished first.
	r.keepLast(key, snap)
	r.mu.Unlock()
	r.SaveWaiting()
	return snap, nil
}
