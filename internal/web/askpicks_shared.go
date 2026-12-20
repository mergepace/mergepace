package web

import "github.com/mergepace/mergepace/internal/listcache"

// helperMem is what one of the helper's uses (approver summaries,
// task-files suggestions) has made on this copy, and the keys being made.
type helperMem[E any] struct {
	cache  *listcache.LRU[string, E]
	making map[string]bool
}

// recoveryCacheGet is the entry kept under key in one of the helper's
// memories, read under the recovery memory's lock with no ask and no read
// of any other service. memory makes the memory when missing and is
// called with the lock held.
func recoveryCacheGet[E any](rm *recoveryMem, memory func(*recoveryMem) *helperMem[E], key string) (E, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return memory(rm).cache.Get(key)
}
