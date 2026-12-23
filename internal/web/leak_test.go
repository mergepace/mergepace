package web

import (
	"runtime"
	"testing"
)

// TestSignedInSiteIsFreed: a signed-in test site (and the Router and Server
// in it) is freed once its test ends. A package variable that held every
// Router (#402) kept all of them.
func TestSignedInSiteIsFreed(t *testing.T) {
	const sites = 20
	freed := make(chan struct{}, sites)
	for i := 0; i < sites; i++ {
		t.Run("site", func(t *testing.T) {
			_, app, _, _ := signedInMergeSite(t)
			runtime.AddCleanup(app, func(struct{}) { freed <- struct{}{} }, struct{}{})
		})
	}
	// The cleanups run on their own goroutine after a collection, so collect
	// and yield until every one has reported. No clock: a broken run stops
	// after a fixed number of collections instead.
	got := 0
	for tries := 0; got < sites && tries < 5000; tries++ {
		runtime.GC()
		for drained := false; !drained; {
			select {
			case <-freed:
				got++
			default:
				drained = true
			}
		}
		runtime.Gosched()
	}
	if got != sites {
		t.Fatalf("%d of %d signed-in sites were freed", got, sites)
	}
}
