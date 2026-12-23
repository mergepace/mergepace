package web

import (
	"runtime"
	"testing"
	"time"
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
	got := 0
	deadline := time.Now().Add(30 * time.Second)
	for got < sites && time.Now().Before(deadline) {
		runtime.GC()
		for drained := false; !drained; {
			select {
			case <-freed:
				got++
			default:
				drained = true
			}
		}
		if got < sites {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if got != sites {
		t.Fatalf("%d of %d signed-in sites were freed", got, sites)
	}
}
