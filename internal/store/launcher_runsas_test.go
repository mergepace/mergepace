package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

func TestSetLauncherRunsAs(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	read := launcherReader(t, db, "acme/app")
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	a.Role, a.CreatedBy = launcher.RoleReviewer, ""
	b := testLauncher(t, "l-bbbbbbbbbbbb", "acme/app")
	b.Role, b.RunsAs, b.RunsAsID = launcher.RoleReviewer, "other", 9
	for _, l := range []launcher.Launcher{a, b} {
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	// Paused by another server copy meanwhile: the change keeps it.
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, true); err != nil || !ok {
		t.Fatalf("pause: %v %v", ok, err)
	}
	for _, bad := range []struct {
		login string
		id    int64
	}{{"", 7}, {"octo", 0}, {"oc\nto", 7}} {
		if _, err := db.SetLauncherRunsAs(ctx, "acme/app", a.ID, bad.login, bad.id); err == nil {
			t.Fatalf("%q %d accepted", bad.login, bad.id)
		}
	}
	if ok, err := db.SetLauncherRunsAs(ctx, "ACME/app", a.ID, "octo", 7); err != nil || !ok {
		t.Fatalf("set: %v %v", ok, err)
	}
	got := read(a.ID)
	if got.RunsAs != "octo" || got.RunsAsID != 7 || got.CreatedBy != "octo" || got.CreatedByID != 7 || !got.Paused {
		t.Fatalf("after: runs_as %q/%d maker %q/%d paused %v, want octo/7 as both and still paused",
			got.RunsAs, got.RunsAsID, got.CreatedBy, got.CreatedByID, got.Paused)
	}
	// Runs as someone now: never changed again, by anyone.
	if ok, err := db.SetLauncherRunsAs(ctx, "acme/app", a.ID, "mallory", 8); err != nil || ok {
		t.Fatalf("set again: %v %v, want no change", ok, err)
	}
	if ok, err := db.SetLauncherRunsAs(ctx, "acme/app", b.ID, "octo", 7); err != nil || ok {
		t.Fatalf("another login's launcher: %v %v, want no change", ok, err)
	}
	if got := read(b.ID); got.RunsAs != "other" || got.RunsAsID != 9 || got.CreatedBy != "octo" || got.CreatedByID != 0 {
		t.Fatalf("another login's launcher changed: %+v", got)
	}
	if got := read(a.ID); got.RunsAs != "octo" || got.CreatedByID != 7 {
		t.Fatalf("changed by a second call: %+v", got)
	}
	if ok, err := db.SetLauncherRunsAs(ctx, "acme/other", a.ID, "octo", 7); err != nil || ok {
		t.Fatalf("another repository: %v %v, want no change", ok, err)
	}
}

// A launcher saved before makers' account IDs were kept gets its maker's
// ID once, and its runs_as ID too when asked and it runs as the same login
// with none yet; a non-zero ID is never overwritten, and a launcher whose
// maker is now another login is left alone (#5342).
func TestSetLauncherAdderID(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	read := launcherReader(t, db, "acme/app")
	same := testLauncher(t, "l-same0000000", "acme/app") // made by octo, runs as octo
	same.RunsAs = "Octo"
	other := testLauncher(t, "l-other000000", "acme/app") // made by octo, runs as bot
	other.RunsAs = "bot"
	kept := testLauncher(t, "l-kept0000000", "acme/app") // octo's ID already kept
	kept.CreatedByID = 4
	carol := testLauncher(t, "l-carol000000", "acme/app")
	carol.CreatedBy = "carol"
	norun := testLauncher(t, "l-norun000000", "acme/app") // runs as octo, not asked to keep it
	norun.RunsAs = "octo"
	for _, l := range []launcher.Launcher{same, other, kept, carol, norun} {
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []struct {
		login string
		id    int64
	}{{"", 7}, {" ", 7}, {"octo", 0}, {"octo", -1}} {
		if _, err := db.SetLauncherAdderID(ctx, same.ID, bad.login, bad.id, true); err == nil {
			t.Fatalf("%q %d accepted", bad.login, bad.id)
		}
	}
	if ok, err := db.SetLauncherAdderID(ctx, same.ID, "OCTO", 7, true); err != nil || !ok {
		t.Fatalf("set: %v %v", ok, err)
	}
	if got := read(same.ID); got.CreatedByID != 7 || got.RunsAsID != 7 || got.CreatedBy != "octo" || got.RunsAs != "Octo" {
		t.Fatalf("after: maker %q/%d runs_as %q/%d, want octo/7 and Octo/7", got.CreatedBy, got.CreatedByID, got.RunsAs, got.RunsAsID)
	}
	// Kept once: another account for the same login (it changed hands)
	// never overwrites it.
	if ok, err := db.SetLauncherAdderID(ctx, same.ID, "octo", 8, true); err != nil || ok {
		t.Fatalf("set again: %v %v, want no change", ok, err)
	}
	if got := read(same.ID); got.CreatedByID != 7 || got.RunsAsID != 7 {
		t.Fatalf("overwritten: %+v", got)
	}
	if ok, err := db.SetLauncherAdderID(ctx, other.ID, "octo", 7, true); err != nil || !ok {
		t.Fatalf("runs as another login: %v %v", ok, err)
	}
	if got := read(other.ID); got.CreatedByID != 7 || got.RunsAsID != 0 {
		t.Fatalf("runs as another login: maker %d runs_as %d, want 7 and 0", got.CreatedByID, got.RunsAsID)
	}
	if ok, err := db.SetLauncherAdderID(ctx, kept.ID, "octo", 7, true); err != nil || ok {
		t.Fatalf("a kept ID: %v %v, want no change", ok, err)
	}
	if got := read(kept.ID); got.CreatedByID != 4 {
		t.Fatalf("a kept ID was overwritten: %d", got.CreatedByID)
	}
	if ok, err := db.SetLauncherAdderID(ctx, carol.ID, "octo", 7, true); err != nil || ok {
		t.Fatalf("another maker: %v %v, want no change", ok, err)
	}
	if ok, err := db.SetLauncherAdderID(ctx, norun.ID, "octo", 7, false); err != nil || !ok {
		t.Fatalf("maker only: %v %v", ok, err)
	}
	if got := read(norun.ID); got.CreatedByID != 7 || got.RunsAsID != 0 {
		t.Fatalf("maker only: maker %d runs_as %d, want 7 and 0", got.CreatedByID, got.RunsAsID)
	}
}

func TestChangeLauncher(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	read := launcherReader(t, db, "acme/app")
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	a.Kind, a.Role, a.Roles, a.RunsAs, a.RunsAsID, a.CreatedByID = "claudecode", launcher.RoleBuilder, []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, "octo", 7, 7
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	a = read(a.ID)
	// Paused by another server copy meanwhile: the change keeps it.
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, true); err != nil || !ok {
		t.Fatalf("pause: %v %v", ok, err)
	}
	for _, bad := range []LauncherChange{
		{Tier: "strong"},
		{Roles: []launcher.Role{"boss"}, Tier: "strong"},
		{Roles: []launcher.Role{launcher.RoleReviewer}, Tier: "huge"},
		{Roles: []launcher.Role{launcher.RoleReviewer}, Tier: "strong", RunsAs: "oc\nto"},
		{Roles: []launcher.Role{launcher.RoleReviewer}, Tier: "strong", RunsAs: "octo", Sealed: []byte("not sealed")},
	} {
		if _, err := db.ChangeLauncher(ctx, "acme/app", a.ID, a, bad); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
	if got := read(a.ID); !slices.Equal(got.Serves(), a.Serves()) || got.Tier != "standard" {
		t.Fatalf("a refused change saved something: %+v", got)
	}

	// The reviewer alone, strong, on another account, with a new secret.
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	newSealed := s.Seal(a.ID, "a-new-token")
	at := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	to := LauncherChange{Roles: []launcher.Role{launcher.RoleReviewer}, Tier: "strong", RunsAs: "mona", RunsAsID: 9, By: "admin", ByID: 3, Sealed: newSealed, At: at}
	if ok, err := db.ChangeLauncher(ctx, "ACME/app", a.ID, a, to); err != nil || !ok {
		t.Fatalf("change: %v %v", ok, err)
	}
	got := read(a.ID)
	if got.Role != launcher.RoleReviewer || len(got.Roles) != 0 || got.Tier != "strong" || got.RunsAs != "mona" || got.RunsAsID != 9 ||
		got.CreatedBy != "admin" || got.CreatedByID != 3 || !got.Paused || !slices.Equal(got.Sealed, newSealed) {
		t.Fatalf("after: %+v", got)
	}
	if plain, err := s.Open(a.ID, got.Sealed); err != nil || plain != "a-new-token" {
		t.Fatalf("the new secret opens as %q, %v", plain, err)
	}

	// From a stale read (the roles, the secret or runs_as changed since):
	// nothing changes.
	again := LauncherChange{Roles: []launcher.Role{launcher.RoleBuilder}, Tier: "light", RunsAs: "mona", By: "admin", ByID: 3}
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, a, again); err != nil || ok {
		t.Fatalf("stale roles: %v %v, want no change", ok, err)
	}
	stale := got
	stale.Sealed = a.Sealed
	again.Sealed = s.Seal(a.ID, "third")
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, stale, again); err != nil || ok {
		t.Fatalf("stale secret: %v %v, want no change", ok, err)
	}
	if now := read(a.ID); now.Tier != "strong" || now.Role != launcher.RoleReviewer || !slices.Equal(now.Sealed, newSealed) {
		t.Fatalf("a stale change saved something: %+v", now)
	}
	if ok, err := db.ChangeLauncher(ctx, "acme/other", a.ID, got, again); err != nil || ok {
		t.Fatalf("another repository: %v %v, want no change", ok, err)
	}

	// Same runs_as (any case), no secret: the maker and the secret stay.
	same := LauncherChange{Roles: []launcher.Role{launcher.RoleReviewer, launcher.RolePlanner}, Tier: "light", RunsAs: "Mona", By: "someone", ByID: 5}
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, got, same); err != nil || !ok {
		t.Fatalf("same account: %v %v", ok, err)
	}
	now := read(a.ID)
	if !slices.Equal(now.Serves(), same.Roles) || now.Role != launcher.RoleReviewer || now.Tier != "light" || now.RunsAsID != 9 ||
		now.CreatedBy != "admin" || now.CreatedByID != 3 || !slices.Equal(now.Sealed, newSealed) {
		t.Fatalf("after the same account: %+v", now)
	}
	if err := now.Validate(); err != nil {
		t.Fatalf("the saved launcher isn't valid: %v", err)
	}
}

// A new address saves only with a new secret in the same change (#843),
// only while the address is still the one read, and only a plain https://
// one.
func TestChangeLauncherAddress(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	read := launcherReader(t, db, "acme/app")
	a := testLauncher(t, "l-addr0000000", "acme/app")
	a.Role, a.URL = launcher.RoleBuilder, "https://old.example.com/start"
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	a = read(a.ID)
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	base := LauncherChange{Roles: []launcher.Role{launcher.RoleBuilder}, Tier: "standard", By: "admin", ByID: 3, At: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}

	noSecret := base
	noSecret.URL = "https://new.example.com/start"
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, a, noSecret); !errors.Is(err, ErrAddressNeedsSecret) || ok {
		t.Fatalf("a new address without a secret: %v %v, want ErrAddressNeedsSecret", ok, err)
	}
	bad := base
	bad.URL, bad.Sealed = "http://new.example.com/start", s.Seal(a.ID, "t")
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, a, bad); err == nil || ok {
		t.Fatalf("a plain http address: %v %v, want refused", ok, err)
	}
	if got := read(a.ID); got.URL != a.URL || !slices.Equal(got.Sealed, a.Sealed) {
		t.Fatalf("a refused address saved something: %+v", got)
	}

	// The same address, given again, needs no secret.
	same := base
	same.URL, same.Tier = a.URL, "light"
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, a, same); err != nil || !ok {
		t.Fatalf("the same address: %v %v", ok, err)
	}
	a = read(a.ID)

	to := base
	to.Tier = "light"
	to.URL, to.Sealed = "https://new.example.com/start", s.Seal(a.ID, "new-token")
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, a, to); err != nil || !ok {
		t.Fatalf("a new address: %v %v", ok, err)
	}
	got := read(a.ID)
	if got.URL != to.URL || !slices.Equal(got.Sealed, to.Sealed) {
		t.Fatalf("after: url %q, want %q with the new secret", got.URL, to.URL)
	}

	// From a read made before the address changed: nothing changes, even
	// with the secret it has now.
	stale := a
	stale.Sealed = got.Sealed
	again := base
	again.Tier = "light"
	again.URL, again.Sealed = "https://third.example.com/start", s.Seal(a.ID, "third")
	if ok, err := db.ChangeLauncher(ctx, "acme/app", a.ID, stale, again); err != nil || ok {
		t.Fatalf("a stale address: %v %v, want no change", ok, err)
	}
	if now := read(a.ID); now.URL != to.URL {
		t.Fatalf("a stale change saved the address %q", now.URL)
	}
}
