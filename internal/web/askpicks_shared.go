package web

import (
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// helperMem is what one of the helper's uses (approver summaries,
// task-files suggestions) has made on this copy, and the keys being made.
type helperMem[E any] struct {
	cache  *listcache.LRU[string, E]
	making map[string]bool
}

// helperEntry is what one ask made: the summary or suggestion, when it
// was tried and whether to try again.
type helperEntry[S any] struct {
	sum  S
	made bool      // the answer is there; false: tried, none
	at   time.Time // when it was tried
	// final: nothing to retry (no helper offered, or an answer that could
	// not be shown); a failed ask is retried after the use's retry wait.
	final bool
}

// recoveryKept is the answer already made under key in one of the
// helper's memories, read under the recovery memory's lock with no ask
// and no read of any other service. memory makes the memory when missing
// and is called with the lock held. ok is false when none was made.
func recoveryKept[S any](rm *recoveryMem, memory func(*recoveryMem) *helperMem[helperEntry[S]], key string) (S, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	e, ok := memory(rm).cache.Get(key)
	return e.sum, ok && e.made
}
