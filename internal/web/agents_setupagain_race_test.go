package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// racingLaunchers is a launcher store that makes the checks of
// store.DB.AddLauncherChecked in one step, like the database does, after
// both racers have passed the page's own checks: the first call waits at
// the gate for the second.
type racingLaunchers struct {
	*fakeLaunchers
	gate sync.WaitGroup
}

func newRacingLaunchers(f *fakeLaunchers, racers int) *racingLaunchers {
	r := &racingLaunchers{fakeLaunchers: f}
	r.gate.Add(racers)
	return r
}

func (r *racingLaunchers) AddLauncherChecked(_ context.Context, l launcher.Launcher, replaces string) error {
	r.gate.Done()
	r.gate.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	if replaces != "" {
		if _, ok := r.saved[replaces]; !ok {
			return store.ErrLauncherGone
		}
		delete(r.saved, replaces)
	}
	for _, have := range r.saved {
		if have.Kind == l.Kind && have.URL == l.URL && strings.EqualFold(have.Repo, l.Repo) {
			return store.ErrLauncherDuplicate
		}
	}
	r.saved[l.ID] = l
	return nil
}

// postTwice sends two forms to the routine form at once.
func postTwice(t *testing.T, e *handoverEnv, v url.Values) (codes []int, bodies []string) {
	t.Helper()
	codes, bodies = make([]int, 2), make([]string, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _, bodies[i] = postRoutine(t, e.c, e.site, "", v)
		}()
	}
	wg.Wait()
	return codes, bodies
}

// #5430: two admins pressing Set up again on one stopped launcher at once
// leave one new launcher; the second is told to refresh.
func TestSetUpAgainTwiceAtOnce(t *testing.T) {
	t.Parallel()

	e, old := handoverSite(t)
	e.app.Launch.Store = newRacingLaunchers(e.db, 2)
	codes, bodies := postTwice(t, e, url.Values{"url": {old.URL}, "token": {"tok-NEW"}, "tier": {"strong"}, "replaces": {"l-old"}})
	var ok, refused int
	for i, c := range codes {
		switch c {
		case http.StatusSeeOther:
			ok++
		case http.StatusConflict:
			refused++
			has(t, bodies[i], setUpAgainRaced)
		default:
			t.Fatalf("answer %d: %d\n%s", i, c, bodies[i])
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("answers %v, want one saved and one refused", codes)
	}
	if _, there := e.db.saved["l-old"]; there || len(e.db.saved) != 2 {
		t.Fatalf("%d launchers, want l-ok and one new one", len(e.db.saved))
	}
}

// #5430: two plain adds of the same address at once leave one launcher.
func TestAddSameAddressTwiceAtOnce(t *testing.T) {
	t.Parallel()

	e, _ := handoverSite(t)
	e.app.Launch.Store = newRacingLaunchers(e.db, 2)
	const addr = "https://hooks.example.com/routines/trig_new/fire"
	codes, bodies := postTwice(t, e, url.Values{"url": {addr}, "token": {"tok-NEW"}})
	var ok, refused int
	for i, c := range codes {
		switch c {
		case http.StatusSeeOther:
			ok++
		case http.StatusConflict:
			refused++
			has(t, bodies[i], "is already connected")
		default:
			t.Fatalf("answer %d: %d\n%s", i, c, bodies[i])
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("answers %v, want one saved and one refused", codes)
	}
	n := 0
	for _, l := range e.db.saved {
		if l.URL == addr {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d launchers at %s, want 1", n, addr)
	}
}
