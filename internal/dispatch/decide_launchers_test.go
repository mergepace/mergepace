package dispatch

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// repoIDStore is the harness's store that also reads the repository's
// current code host and ID (RepoIDReader), counting the reads.
type repoIDStore struct {
	*fakeStore
	host, id string
	reads    *atomic.Int32
}

func (s repoIDStore) RepoIDOf(context.Context, string) (string, string) {
	s.reads.Add(1)
	return s.host, s.id
}

// #56: a launcher saved for an earlier repository of the same name starts
// nothing (the Today page says it isn't used): the other launcher starts,
// and alone the hold names it and the one fix. The ID is read once per
// run. A launcher of the current ID, or one with no ID yet, still starts,
// and nothing counts as replaced while the ID can't be read.
func TestRunReplacedLauncherStartsNothing(t *testing.T) {
	t.Parallel()
	reads := &atomic.Int32{}
	h := newHarness(t)
	old := h.addLauncher("l-old000000001", "acme/app", launcher.RoleBuilder)
	old.Host, old.RepoID = "git.example.com", "41"
	cur := h.addLauncher("l-cur000000001", "acme/app", launcher.RoleBuilder)
	cur.Host, cur.RepoID = "git.example.com", "42"
	h.runner.Store = repoIDStore{fakeStore: h.store, host: "git.example.com", id: "42", reads: reads}
	h.freeTask()
	h.run()
	if made := h.store.made(0); len(made) != 1 || made[0].LauncherID != "l-cur000000001" {
		t.Fatalf("starts %+v: want one, through the current repository's launcher", made)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("the repository's ID was read %d times in one run, want once", n)
	}

	// Alone, it starts nothing and the hold says why and what to do.
	h = newHarness(t)
	old = h.addLauncher("l-old000000001", "acme/app", launcher.RoleBuilder)
	old.Host, old.RepoID = "git.example.com", "41"
	ids := repoIDStore{fakeStore: h.store, host: "git.example.com", id: "42", reads: &atomic.Int32{}}
	h.runner.Store = ids
	h.freeTask()
	h.run()
	if made := h.store.made(0); len(made) != 0 {
		t.Fatalf("starts %+v: want none from the replaced repository's launcher", made)
	}
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldNoLauncher || !strings.Contains(held[0].Why, "Builder is "+ReplacedWhy) {
		t.Fatalf("held: %+v", held)
	}

	// While the ID can't be read, it isn't taken for replaced.
	ids.host, ids.id = "", ""
	h.runner.Store = ids
	h.clock.Add(time.Minute)
	h.run()
	if made := h.store.made(0); len(made) != 1 || made[0].LauncherID != "l-old000000001" {
		t.Fatalf("starts %+v while the ID can't be read: want the launcher", made)
	}
}

// replacedLaunchers names only the repository's own launchers whose ID is
// another one than the current: not one with no ID yet, nor one at an
// organization (found by the repository's ID already), and keeps the
// reasons it was given. With every launcher skipped, it reads no ID.
func TestReplacedLaunchers(t *testing.T) {
	t.Parallel()
	reads := &atomic.Int32{}
	r := &Runner{Store: repoIDStore{fakeStore: &fakeStore{}, host: "git.example.com", id: "42", reads: reads}}
	ls := []launcher.Launcher{
		{ID: "l-old", Repo: "acme/app", Host: "git.example.com", RepoID: "41"},
		{ID: "l-cur", Repo: "acme/app", Host: "git.example.com", RepoID: "42"},
		{ID: "l-none", Repo: "acme/app"},
		{ID: "l-org", Repo: "acme/app", Level: launcher.LevelOrg, LevelKey: "git.example.com:7", Host: "git.example.com", RepoID: "41"},
		{ID: "l-gone", Repo: "acme/app", Host: "git.example.com", RepoID: "41"},
	}
	got := r.replacedLaunchers(context.Background(), "acme/app", ls, map[string]string{"l-gone": "stopped"})
	want := map[string]string{"l-old": ReplacedWhy, "l-gone": "stopped"}
	if len(got) != len(want) || got["l-old"] != want["l-old"] || got["l-gone"] != want["l-gone"] {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := r.replacedLaunchers(context.Background(), "acme/app", ls[1:3], nil); got != nil || reads.Load() != 2 {
		t.Fatalf("current and unknown launchers: %v (reads %d)", got, reads.Load())
	}
	if got := r.replacedLaunchers(context.Background(), "acme/app", ls[2:3], nil); got != nil || reads.Load() != 2 {
		t.Fatalf("a launcher with no ID yet: %v, reads %d (want no new read)", got, reads.Load())
	}
	// A store that can't read IDs names none.
	plain := &Runner{Store: &fakeStore{}}
	if got := plain.replacedLaunchers(context.Background(), "acme/app", ls, nil); got != nil {
		t.Fatalf("without a way to read the ID: %v", got)
	}
}
