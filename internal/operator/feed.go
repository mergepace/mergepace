package operator

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/recovery"
)

// FeedRepos bounds the repositories a Feed remembers: one forgotten writes
// once more at its next run, which changes nothing saved.
const FeedRepos = 5000

// StuckStore saves stuck work as cases (store.DB.SyncStuckCases, through a
// small adapter).
type StuckStore interface {
	SyncStuckCases(ctx context.Context, repo string, due []Found, still map[string]bool, now time.Time) (opened []int64, err error)
}

// Feed turns each repository's stuck work into operator cases, from the
// dispatcher's runs ("What becomes a case": stuck work). Those runs come
// often, so it writes only when what is due or still stuck changed for
// that repository since its last write that worked, and once after a
// restart (nothing is remembered then). Safe for concurrent use; the zero
// value with a Store is ready.
type Feed struct {
	Store StuckStore
	// Opened, when set, is told the cases a write opened.
	Opened func(ctx context.Context, ids []int64)

	mu      sync.Mutex
	written *listcache.LRU[string, string] // repository (lower case) → what it last wrote
}

// Note saves repo's stuck items as they are at now: each still stuck
// StuckAfter after recoverAfter (StuckDue) joins or opens its case, and the
// cases of kinds no longer stuck there, or that never open one
// (OpensCase), close. next is when the next item
// becomes due (zero for none), for the dispatcher to run again then. Only a
// complete list may be given: a list or settings that couldn't be read
// must not be noted at all, so open cases stay open. A failed write is
// tried again at the next Note. A nil Feed, or one without a Store, saves
// nothing.
func (f *Feed) Note(ctx context.Context, repo string, items []recovery.Item, recoverAfter time.Duration, now time.Time) (next time.Time, err error) {
	if f == nil || f.Store == nil || strings.TrimSpace(repo) == "" {
		return time.Time{}, nil
	}
	due, next := StuckDue(items, recoverAfter, now)
	still := map[string]bool{}
	for _, it := range items {
		if it.Kind != "" && OpensCase(it.Kind) {
			still[it.Kind] = true
		}
	}
	key := strings.ToLower(strings.TrimSpace(repo))
	mark := feedMark(due, still)
	f.mu.Lock()
	if f.written == nil {
		f.written = listcache.NewLRU[string, string](FeedRepos, FeedRepos, nil)
	}
	last, ok := f.written.Get(key)
	f.mu.Unlock()
	if ok && last == mark {
		return next, nil
	}
	opened, err := f.Store.SyncStuckCases(ctx, repo, due, still, now)
	if err != nil {
		f.mu.Lock()
		f.written.Delete(key) // written again at the next Note
		f.mu.Unlock()
		return next, err
	}
	f.mu.Lock()
	f.written.Put(key, mark)
	f.mu.Unlock()
	if len(opened) > 0 && f.Opened != nil {
		f.Opened(ctx, opened)
	}
	return next, nil
}

// feedMark is what a write saves, as one string: the due things (sorted
// by StuckDue) and the kinds still stuck, sorted.
func feedMark(due []Found, still map[string]bool) string {
	var b strings.Builder
	for _, d := range due {
		b.WriteString(strconv.Quote(d.Kind))
		b.WriteByte(' ')
		b.WriteString(strconv.Quote(d.Ref))
		b.WriteByte(' ')
		b.WriteString(strconv.FormatInt(d.Since.UnixNano(), 10))
		b.WriteByte('\n')
	}
	b.WriteString("still")
	kinds := make([]string, 0, len(still))
	for k := range still {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	for _, k := range kinds {
		b.WriteByte(' ')
		b.WriteString(strconv.Quote(k))
	}
	return b.String()
}

// FixStore saves the fixes an operator may press (store.DB's operator
// fixes, through a small adapter).
type FixStore interface {
	SyncOperatorFixes(ctx context.Context, repo string, now []recovery.Candidate, at time.Time) error
	// TakeAsked hands repo's asked fixes to this server copy to run (one
	// copy each).
	TakeAsked(ctx context.Context, repo string) ([]Asked, error)
	EndOperatorFix(ctx context.Context, id int64, state FixState, result string, at time.Time) error
}

// OfferRewrite is how long a repository's unchanged fixes on offer go
// unsaved before a run saves them again, so one another server copy saved
// in between is put right.
const OfferRewrite = 10 * time.Minute

// Fixes saves the fixes on offer from the dispatcher's runs and runs the
// ones asked for (docs/design/operator/README.md, "What an operator may
// do": Unstick; #827). Like Feed, it writes the offers only when they
// changed for that repository since its last write that worked (or
// OfferRewrite ago, or since a fix ended). Safe for concurrent use; the
// zero value with a Store is ready.
type Fixes struct {
	Store FixStore

	mu      sync.Mutex
	written *listcache.LRU[string, offerMark] // repository (lower case) → what it last wrote
}

type offerMark struct {
	mark string
	at   time.Time
}

// Offer saves repo's fixes on offer as they are at now: offered are the
// safe actions that apply now, from facts that were read whole (with
// nothing counted as tried: a person's press may repeat what recovery
// tried). Facts that couldn't be read must not be offered at all, so the
// fixes on offer stay. A nil Fixes, or one without a Store, saves nothing.
func (x *Fixes) Offer(ctx context.Context, repo string, offered []recovery.Candidate, now time.Time) error {
	if x == nil || x.Store == nil || strings.TrimSpace(repo) == "" {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(repo))
	mark := offersMark(offered)
	x.mu.Lock()
	if x.written == nil {
		x.written = listcache.NewLRU[string, offerMark](FeedRepos, FeedRepos, nil)
	}
	last, ok := x.written.Get(key)
	x.mu.Unlock()
	if ok && last.mark == mark && now.Sub(last.at) < OfferRewrite {
		return nil
	}
	if err := x.Store.SyncOperatorFixes(ctx, repo, offered, now); err != nil {
		x.forget(key)
		return err
	}
	x.mu.Lock()
	x.written.Put(key, offerMark{mark: mark, at: now})
	x.mu.Unlock()
	return nil
}

func (x *Fixes) forget(key string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.written != nil {
		x.written.Delete(key)
	}
}

// offersMark is what an Offer saves, as one string: the fixes among
// offered, sorted.
func offersMark(offered []recovery.Candidate) string {
	var lines []string
	for _, c := range offered {
		if IsFix(c) {
			lines = append(lines, strconv.Quote(string(c.Action))+" "+strconv.Quote(c.Target)+" "+strconv.Quote(c.For))
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// RunIn is what Run needs from the dispatcher's run.
type RunIn struct {
	// Offered is what applies now (as given to Offer): a fix that isn't
	// among them moved on.
	Offered []recovery.Candidate
	// Mode reads the workspace's recovery mode and its actions a day
	// fresh, just before the fixes run.
	Mode func(ctx context.Context) (recovery.Mode, int, error)
	// Act runs c once under try key key, done by who, counted in perDay:
	// what was done in words, and whether it was.
	Act func(ctx context.Context, c recovery.Candidate, key, who string, perDay int) (did string, ok bool)
	// Done is told each fix that ran, for the repository's activity.
	Done func(a Asked, did string)
	Now  func() time.Time
}

// Run runs repo's asked fixes, each once, on one server copy: Mergepace
// checks each again before it does it. An operator's press runs only
// while the workspace is on "Fix what's safe", read fresh (MayRunAsked),
// and only on a target that still applies (in.Offered); otherwise it ends
// refused and says why, and nothing runs. Only a complete in.Offered may
// be given: with facts that couldn't be read, don't call Run. A mode that
// can't be read runs nothing: the fixes taken wait for another run
// (store.OperatorFixRetake). A nil Fixes, or one without a Store, runs
// nothing.
func (x *Fixes) Run(ctx context.Context, repo string, in RunIn) error {
	if x == nil || x.Store == nil || strings.TrimSpace(repo) == "" {
		return nil
	}
	asked, err := x.Store.TakeAsked(ctx, repo)
	if err != nil || len(asked) == 0 {
		return err
	}
	// Whatever ends, the next run saves the offers again: an ended fix
	// leaves its place free to be offered anew.
	defer x.forget(strings.ToLower(strings.TrimSpace(repo)))
	mode, perDay, err := in.Mode(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range asked {
		state, result := runAsked(ctx, a, mode, perDay, in)
		if state == FixDone && in.Done != nil {
			in.Done(a, result)
		}
		if err := x.Store.EndOperatorFix(ctx, a.ID, state, result, in.Now()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// runAsked checks a again and runs it: how it ended, and what was done or
// why it wasn't, in words.
func runAsked(ctx context.Context, a Asked, mode recovery.Mode, perDay int, in RunIn) (FixState, string) {
	c := a.Fix
	if !MayRunAsked(a, mode) {
		return FixRefused, "didn't " + c.String() + `: this workspace isn't on "Fix what's safe" any more, so nothing ran`
	}
	if !IsFix(c) || !slices.ContainsFunc(in.Offered, func(o recovery.Candidate) bool { return o.Action == c.Action && o.Target == c.Target }) {
		return FixRefused, "didn't " + c.String() + ": it no longer applies"
	}
	who, _ := By(a)
	did, ok := in.Act(ctx, c, TryKey(a.ID), who, perDay)
	if !ok {
		return FixRefused, did
	}
	return FixDone, did
}
