package operator

import (
	"context"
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
