package lastbuilt

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// The last answer comes at once while a new one is made, once, behind it; too
// old a one, another key's and one not worth keeping are never shown.
func TestLastAnswerWhileANewOneIsMade(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := New[string, int](2, 2, nil)
		n, slow, keep := 0, time.Duration(0), true
		get := func(key string, oldest time.Duration) (int, time.Duration) {
			start := time.Now()
			b, ok := k.Get(t.Context(), key, Ask[int]{
				Build: func(context.Context) (int, bool) { n++; v := n; time.Sleep(slow); return v, keep },
				Go:    func(f func()) { go f() }, Limit: time.Minute, Now: time.Now, Oldest: oldest,
				Late: func() <-chan time.Time { return time.After(time.Second) },
			})
			if !ok {
				t.Fatalf("%s: no answer", key)
			}
			return b.V, time.Since(start)
		}
		want := func(what string, v int, took time.Duration, wantV int, wantTook time.Duration) {
			t.Helper()
			if v != wantV || took != wantTook {
				t.Errorf("%s: answer %d after %s, want %d after %s", what, v, took, wantV, wantTook)
			}
		}
		v, took := get("a", time.Hour)
		want("first", v, took, 1, 0)
		slow = 10 * time.Second
		v, took = get("a", time.Hour)
		want("a slow new one", v, took, 1, time.Second)
		v, took = get("a", 0)
		want("the new one asked for (joins it)", v, took, 2, 9*time.Second)
		v, took = get("b", time.Hour)
		want("another key", v, took, 3, 10*time.Second)
		time.Sleep(2 * time.Hour)
		keep = false
		v, took = get("a", time.Hour)
		want("too old", v, took, 4, 10*time.Second)
		v, took = get("a", 3*time.Hour)
		want("the last kept", v, took, 2, time.Second)
		time.Sleep(time.Minute) // the build behind it ends
	})
}
