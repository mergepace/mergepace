package web

import (
	"sync"
	"testing"
)

// A Server made as &Server{} gets its own state, and two servers never
// share one (#406).
func TestPerServerStateIsOwnedByItsServer(t *testing.T) {
	t.Parallel()
	a, b := &Server{}, &Server{}
	if a.limits() != a.limits() || a.train() != a.train() || a.flow() != a.flow() {
		t.Fatal("a server's state changed between two asks")
	}
	if a.limits() == b.limits() || a.train() == b.train() || a.roleMemo() == b.roleMemo() {
		t.Fatal("two servers share state")
	}
	if a.mainFollowing() == b.mainFollowing() || a.stoppedMemo() == b.stoppedMemo() {
		t.Fatal("two servers share state")
	}
}

func TestLazyMakesOneUnderRace(t *testing.T) {
	t.Parallel()
	var l lazy[int]
	var wg sync.WaitGroup
	got := make([]*int, 16)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = l.get(func() *int { return new(int) })
		}()
	}
	wg.Wait()
	for _, p := range got {
		if p != got[0] {
			t.Fatal("racing callers got different values")
		}
	}
	l.clear()
	if l.peek() != nil {
		t.Fatal("clear left a value")
	}
}
