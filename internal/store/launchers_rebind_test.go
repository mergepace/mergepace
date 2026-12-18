package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #56: RebindLauncher moves a launcher saved for a replaced repository
// onto the repository at its name now, with a new secret when given, and
// nothing else: its pause stays. It refuses bad IDs and a level's launcher,
// and leaves a launcher whose ID or secret changed meanwhile as it is.
func TestRebindLauncher(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	read := func(id string) launcher.Launcher {
		t.Helper()
		ls, err := db.RepoLaunchers(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range ls {
			if l.ID == id {
				return l
			}
		}
		t.Fatalf("launcher %s not found", id)
		return launcher.Launcher{}
	}
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	a.Host, a.RepoID = "github.com", "41"
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, true); err != nil || !ok {
		t.Fatalf("pause: %v %v", ok, err)
	}
	a = read(a.ID)
	if a.UsableFor("acme/app", "github.com", "42") != launcher.ErrReplaced {
		t.Fatal("the test launcher isn't from a replaced repository")
	}
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, bad := range []LauncherRebind{
		{},
		{Host: "github.com"},
		{Host: "github.com", RepoID: launcher.RepoIDGone},
		{Host: "github.com", RepoID: "4 2"},
		{Host: "github.com", RepoID: "42", By: "oc\nto"},
		{Host: "github.com", RepoID: "42", Sealed: []byte("not sealed")},
	} {
		if _, err := db.RebindLauncher(ctx, "acme/app", a.ID, a, bad); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
	shared := a
	shared.Level, shared.LevelKey = launcher.LevelOrg, "github.com:7"
	if _, err := db.RebindLauncher(ctx, "acme/app", a.ID, shared, LauncherRebind{Host: "github.com", RepoID: "42"}); err == nil {
		t.Fatal("a level's launcher was moved")
	}
	// Read before another copy moved it: left as it is.
	stale := a
	stale.RepoID = "40"
	if ok, err := db.RebindLauncher(ctx, "acme/app", a.ID, stale, LauncherRebind{Host: "github.com", RepoID: "42"}); err != nil || ok {
		t.Fatalf("a launcher changed meanwhile: %v %v", ok, err)
	}
	// A secret changed meanwhile: nothing moves.
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	newSealed := s.Seal(a.ID, "a-new-token")
	other := a
	other.Sealed = newSealed
	if ok, err := db.RebindLauncher(ctx, "acme/app", a.ID, other, LauncherRebind{Host: "github.com", RepoID: "42", Sealed: newSealed, By: "octo", At: at}); err != nil || ok {
		t.Fatalf("a secret changed meanwhile: %v %v", ok, err)
	}
	if got := read(a.ID); got.RepoID != "41" {
		t.Fatalf("a refused move saved its ID: %+v", got)
	}

	if ok, err := db.RebindLauncher(ctx, "acme/app", a.ID, a, LauncherRebind{Host: "github.com", RepoID: "42", Sealed: newSealed, By: "octo", At: at}); err != nil || !ok {
		t.Fatalf("rebind: %v %v", ok, err)
	}
	got := read(a.ID)
	var key string
	if err := db.pool.QueryRow(ctx, `SELECT level_key FROM launchers WHERE id = $1`, a.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if got.Host != "github.com" || got.RepoID != "42" || key != RepoKey("github.com", "42") || !got.Paused || string(got.Sealed) != string(newSealed) {
		t.Fatalf("after the move: %+v", got)
	}
	if err := got.UsableFor("acme/app", "github.com", "42"); err != nil {
		t.Fatalf("not usable after the move: %v", err)
	}
	// Again: it is this repository's already, nothing changes.
	if ok, err := db.RebindLauncher(ctx, "acme/app", a.ID, got, LauncherRebind{Host: "github.com", RepoID: "42"}); err != nil || ok {
		t.Fatalf("a second move: %v %v", ok, err)
	}
	if again := read(a.ID); string(again.Sealed) != string(newSealed) {
		t.Fatal("a second move changed the secret")
	}
}
