package web

import (
	"runtime"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/mergepace/mergepace/internal/route"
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

// The planner's lists are the server's own: the same ones each time, others
// for another server, and new ones when the server is given another router.
func TestPlannerListsFollowTheServer(t *testing.T) {
	t.Parallel()
	r := &route.Router{}
	a, b := &Server{Router: r}, &Server{Router: r}
	first := questionsOf(a)
	if questionsOf(a) != first {
		t.Fatal("a server's lists changed between two asks")
	}
	if questionsOf(b) == first {
		t.Fatal("two servers share lists")
	}
	a.Router = &route.Router{}
	if q := questionsOf(a); q == first || q.q.Router != a.Router {
		t.Fatal("the lists still read through the router the server had before")
	}
}

// Nothing keeps a server that is no longer used once its lists were asked
// for. A package variable did, so a long test run held every server it had
// made and ran out of memory (#1534).
func TestPlannerListsLetTheServerGo(t *testing.T) {
	t.Parallel()
	router := func() weak.Pointer[route.Router] {
		s := &Server{Router: &route.Router{}}
		questionsOf(s)
		return weak.Make(s.Router)
	}()
	for end := time.Now().Add(10 * time.Second); router.Value() != nil; {
		if time.Now().After(end) {
			t.Fatal("the router of a server nobody uses is still held")
		}
		runtime.GC()
	}
}
