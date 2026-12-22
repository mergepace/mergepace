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

// helperMakeOnce is the "made once" flow every use of the helper shares:
// return what is kept under key (or a try still too recent to repeat),
// let one caller at a time ask, and keep what the ask made. memory makes
// the use's memory when missing and is called with the lock held; retry is
// how long a failed ask waits before one more try. ask waits for the
// helper, so a caller runs this in the background. ok is false when there
// is nothing to show.
func helperMakeOnce[S any](s *Server, memory func(*recoveryMem) *helperMem[helperEntry[S]], key string, retry time.Duration, ask func() helperEntry[S]) (S, bool) {
	now := s.Now()
	rm := s.recoveryMemory()
	rm.mu.Lock()
	m := memory(rm)
	if e, ok := m.cache.Get(key); ok && (e.made || e.final || now.Sub(e.at) < retry) {
		rm.mu.Unlock()
		return e.sum, e.made
	}
	if m.making[key] {
		rm.mu.Unlock()
		var none S
		return none, false
	}
	m.making[key] = true
	rm.mu.Unlock()

	e := ask()
	e.at = now
	rm.mu.Lock()
	delete(m.making, key)
	m.cache.Put(key, e)
	rm.mu.Unlock()
	return e.sum, e.made
}

// helperTried says whether this copy asked for key already, or is asking,
// and it isn't time to try again (retry): a caller that would start work in
// the background for it then starts none. It asks and reads nothing.
func helperTried[S any](s *Server, memory func(*recoveryMem) *helperMem[helperEntry[S]], key string, retry time.Duration) bool {
	now := s.Now()
	rm := s.recoveryMemory()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	m := memory(rm)
	e, ok := m.cache.Get(key)
	return m.making[key] || ok && (e.made || e.final || now.Sub(e.at) < retry)
}

// helperMemoryOf returns *slot, making it (holding at most size answers)
// when missing. The caller holds recoveryMemory().mu.
func helperMemoryOf[E any](slot **helperMem[E], size int) *helperMem[E] {
	if *slot == nil {
		*slot = &helperMem[E]{
			cache:  listcache.NewLRU[string, E](size, size, func(string) string { return "" }),
			making: map[string]bool{},
		}
	}
	return *slot
}
