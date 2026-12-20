package web

import "github.com/mergepace/mergepace/internal/listcache"

// recoveryCacheGet is the entry kept under key in one of the helper's
// memories (approver summaries, task-files suggestions), read under the
// recovery memory's lock with no ask and no read of any other service.
func recoveryCacheGet[E any](rm *recoveryMem, cache func() *listcache.LRU[string, E], key string) (E, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return cache().Get(key)
}
