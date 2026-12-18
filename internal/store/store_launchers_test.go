package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
)

func TestLaunchers(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	b := testLauncher(t, "l-bbbbbbbbbbbb", "acme/other")
	b.Role, b.Tier, b.Created, b.RunsAs = launcher.RoleReviewer, "strong", a.Created.Add(time.Minute), "octo"
	for _, l := range []launcher.Launcher{a, b} {
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}

	// Only the sealed secret is stored, never the plain one, and only on
	// its connection (#3590).
	var stored []byte
	if err := db.pool.QueryRow(ctx, `SELECT sealed_secret FROM connections WHERE launcher_id = $1`, a.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) == 0 || strings.Contains(string(stored), "s3cret-token-value") {
		t.Fatal("the sealed secret isn't kept, or the plain one is in the database")
	}
	var old []byte
	if err := db.pool.QueryRow(ctx, `SELECT secret FROM launchers WHERE id = $1`, a.ID).Scan(&old); err != nil || old != nil {
		t.Fatalf("launchers.secret = %x, %v; want it empty", old, err)
	}
	plain := testLauncher(t, "l-cccccccccccc", "acme/app")
	plain.Sealed, plain.Secret = nil, "s3cret-token-value"
	if err := db.SaveLauncher(ctx, plain); err == nil || !strings.Contains(err.Error(), "seal") {
		t.Fatalf("saving a launcher without a sealed secret: %v", err)
	}
	short := testLauncher(t, "l-cccccccccccc", "acme/app")
	short.Sealed = short.Sealed[:10]
	if err := db.SaveLauncher(ctx, short); err == nil || !strings.Contains(err.Error(), "seal the secret again") {
		t.Fatalf("saving short sealed bytes: %v", err)
	}
	wrongVersion := testLauncher(t, "l-cccccccccccc", "acme/app")
	wrongVersion.Sealed[0] = 9
	if err := db.SaveLauncher(ctx, wrongVersion); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("saving sealed bytes of another version: %v", err)
	}
	bad := testLauncher(t, "l-dddddddddddd", "acme/app")
	bad.URL = "http://hooks.example.com"
	if err := db.SaveLauncher(ctx, bad); err == nil {
		t.Fatal("saved a launcher that doesn't validate")
	}

	got, err := db.LoadLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != a.ID || got[1].ID != b.ID {
		t.Fatalf("loaded %v", got)
	}
	g := got[0]
	if g.Repo != a.Repo || g.Kind != a.Kind || g.Role != a.Role || g.URL != a.URL || string(g.Sealed) != string(a.Sealed) ||
		g.Paused || g.Broken != "" || !g.Created.Equal(a.Created) || g.CreatedBy != "octo" || g.Secret != "" {
		t.Fatalf("loaded launcher differs: %+v", g)
	}
	s, _ := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if p, err := s.Open(g.ID, g.Sealed); err != nil || p != "s3cret-token-value" {
		t.Fatalf("opening the loaded secret: %q, %v", p, err)
	}
	if got[1].Role != launcher.RoleReviewer || got[1].RunsAs != "octo" || g.RunsAs != "" {
		t.Fatalf("second launcher's role or runs_as: %+v", got[1])
	}
	// A launcher saved with no tier is standard; a tier is kept.
	if g.Tier != "standard" || got[1].Tier != "strong" {
		t.Fatalf("tiers: %q, %q", g.Tier, got[1].Tier)
	}
	if ok, err := db.SetLauncherTier(ctx, "ACME/app", a.ID, "light"); !ok || err != nil {
		t.Fatalf("SetLauncherTier: %v, %v", ok, err)
	}
	if _, err := db.SetLauncherTier(ctx, "acme/app", a.ID, "huge"); err == nil {
		t.Fatal("SetLauncherTier took a bad tier")
	}
	if l, _ := db.RepoLaunchers(ctx, "acme/app"); len(l) != 1 || l[0].Tier != "light" {
		t.Fatalf("after SetLauncherTier: %+v", l)
	}

	// A launcher saved with one role loads with none listed (its role
	// only); one with several roles keeps them, and saving again changes
	// them (launch design, "Launchers serve several roles").
	if g.Roles != nil || g.MultiRole() {
		t.Fatalf("one-role launcher loaded with roles: %v", g.Roles)
	}
	b.Roles = []launcher.Role{launcher.RoleReviewer, launcher.RoleBuilder}
	if err := db.SaveLauncher(ctx, b); err != nil {
		t.Fatal(err)
	}
	if l, _ := db.RepoLaunchers(ctx, "acme/other"); len(l) != 1 || len(l[0].Roles) != 2 || l[0].Roles[0] != launcher.RoleReviewer || l[0].Roles[1] != launcher.RoleBuilder {
		t.Fatalf("several roles after save: %+v", l)
	}
	b.Roles = nil
	if err := db.SaveLauncher(ctx, b); err != nil {
		t.Fatal(err)
	}
	if l, _ := db.RepoLaunchers(ctx, "acme/other"); len(l) != 1 || l[0].Roles != nil || l[0].Role != launcher.RoleReviewer {
		t.Fatalf("back to one role: %+v", l)
	}
	c := testLauncher(t, "l-cccccccccccc", "acme/third")
	c.Roles = launcher.DefaultRoles(c.Kind)
	c.RunsAs = "octo" // several roles need runs_as (Validate)
	if err := db.AddLauncher(ctx, c); err != nil {
		t.Fatal(err)
	}
	if l, _ := db.RepoLaunchers(ctx, "acme/third"); len(l) != 1 || !l[0].ServesRole(launcher.RoleBuilder) || !l[0].ServesRole(launcher.RoleReviewer) {
		t.Fatalf("added with two roles: %+v", l)
	}
	if ok, err := db.DeleteLauncher(ctx, "acme/third", c.ID); !ok || err != nil {
		t.Fatalf("delete: %v, %v", ok, err)
	}

	// Saving again replaces it (pause it, mark it broken).
	a.Paused, a.Broken = true, "3 starts in a row never called in"
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, _ = db.LoadLaunchers(ctx)
	if len(got) != 2 || !got[0].Paused || got[0].Broken != a.Broken {
		t.Fatalf("after the change: %+v", got)
	}
	// A launcher can't move to another repository by reusing its ID.
	moved := a
	moved.Repo = "evil/repo"
	if err := db.SaveLauncher(ctx, moved); err == nil || !strings.Contains(err.Error(), "another repository") {
		t.Fatalf("moving a launcher: %v", err)
	}

	// Delete needs the right repository (any case).
	if ok, err := db.DeleteLauncher(ctx, "acme/other", a.ID); err != nil || ok {
		t.Fatalf("delete from the wrong repository: %v, %v", ok, err)
	}
	if got, _ = db.LoadLaunchers(ctx); len(got) != 2 {
		t.Fatalf("deleted from the wrong repository: %d left", len(got))
	}
	if ok, err := db.DeleteLauncher(ctx, "ACME/app", a.ID); err != nil || !ok {
		t.Fatalf("delete: %v, %v", ok, err)
	}
	if got, _ = db.LoadLaunchers(ctx); len(got) != 1 || got[0].ID != b.ID {
		t.Fatalf("after delete: %v", got)
	}
	// Deleting it again finds nothing.
	if ok, err := db.DeleteLauncher(ctx, "acme/app", a.ID); err != nil || ok {
		t.Fatalf("second delete: %v, %v", ok, err)
	}
}

// SetLauncherBroken and SetLauncherPaused change one field of one
// repository's launcher, answer false for a missing or removed one, and
// never touch the sealed secret.
func TestSetLauncherBrokenAndPaused(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	b := testLauncher(t, "l-bbbbbbbbbbbb", "acme/other")
	b.Created = a.Created.Add(time.Minute)
	for _, l := range []launcher.Launcher{a, b} {
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	load := func() map[string]launcher.Launcher {
		t.Helper()
		got, err := db.LoadLaunchers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]launcher.Launcher{}
		for _, l := range got {
			out[l.ID] = l
		}
		return out
	}

	if ok, err := db.SetLauncherBroken(ctx, "ACME/app", a.ID, launcher.BrokenReason); err != nil || !ok {
		t.Fatalf("broken: %v, %v", ok, err)
	}
	// Saving the same reason again changes nothing and says so, so a second
	// server copy doesn't record launcher_broken again.
	if ok, err := db.SetLauncherBroken(ctx, "acme/app", a.ID, launcher.BrokenReason); err != nil || ok {
		t.Fatalf("broken again: %v, %v", ok, err)
	}
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, true); err != nil || !ok {
		t.Fatalf("paused: %v, %v", ok, err)
	}
	got := load()
	if g := got[a.ID]; g.Broken != launcher.BrokenReason || !g.Paused || string(g.Sealed) != string(a.Sealed) || g.URL != a.URL {
		t.Fatalf("after both: %+v", g)
	}
	// A pause doesn't clear the broken reason, and the other repository's
	// launcher is untouched.
	if g := got[b.ID]; g.Broken != "" || g.Paused {
		t.Fatalf("the other repository's launcher changed: %+v", g)
	}
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, false); err != nil || !ok {
		t.Fatalf("resume: %v, %v", ok, err)
	}
	if ok, err := db.SetLauncherBroken(ctx, "acme/app", a.ID, ""); err != nil || !ok {
		t.Fatalf("fixed: %v, %v", ok, err)
	}
	if ok, err := db.SetLauncherBroken(ctx, "acme/app", a.ID, ""); err != nil || ok {
		t.Fatalf("fixed again: %v, %v", ok, err)
	}
	if g := load()[a.ID]; g.Broken != "" || g.Paused || string(g.Sealed) != string(a.Sealed) {
		t.Fatalf("after resume and fix: %+v", g)
	}

	// The wrong repository, a missing launcher and a removed one match nothing.
	for _, c := range []struct{ repo, id string }{{"acme/other", a.ID}, {"acme/app", "l-missing"}} {
		if ok, err := db.SetLauncherBroken(ctx, c.repo, c.id, "x"); err != nil || ok {
			t.Errorf("broken %s %s: %v, %v", c.repo, c.id, ok, err)
		}
		if ok, err := db.SetLauncherPaused(ctx, c.repo, c.id, true); err != nil || ok {
			t.Errorf("paused %s %s: %v, %v", c.repo, c.id, ok, err)
		}
	}
	if g := load()[a.ID]; g.Broken != "" || g.Paused {
		t.Fatalf("changed through the wrong repository: %+v", g)
	}
	if _, err := db.DeleteLauncher(ctx, "acme/app", a.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, true); err != nil || ok {
		t.Errorf("pausing a removed launcher: %v, %v", ok, err)
	}
	if ok, err := db.SetLauncherBroken(ctx, "acme/app", a.ID, "x"); err != nil || ok {
		t.Errorf("breaking a removed launcher: %v, %v", ok, err)
	}
	if _, ok := load()[a.ID]; ok {
		t.Fatal("a removed launcher came back")
	}
	if _, err := db.SetLauncherBroken(ctx, "acme/other", b.ID, "two\nlines"); err == nil {
		t.Error("a reason with a line break was saved")
	}
}

// AddLauncher adds a launcher and never replaces one: an ID already used,
// in any repository, gives ErrLauncherIDTaken.
func TestAddLauncher(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	if err := db.AddLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	same := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	same.Paused, same.URL = true, "https://hooks.example.com/other"
	if err := db.AddLauncher(ctx, same); !errors.Is(err, ErrLauncherIDTaken) {
		t.Fatalf("same ID, same repository: %v", err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-aaaaaaaaaaaa", "acme/other")); !errors.Is(err, ErrLauncherIDTaken) {
		t.Fatalf("same ID, another repository: %v", err)
	}
	got, err := db.RepoLaunchers(ctx, "acme/app")
	if err != nil || len(got) != 1 || got[0].Paused || got[0].URL != a.URL {
		t.Fatalf("the first launcher changed: %+v, %v", got, err)
	}
	if other, _ := db.RepoLaunchers(ctx, "acme/other"); len(other) != 0 {
		t.Fatalf("added to another repository: %+v", other)
	}
	plain := testLauncher(t, "l-bbbbbbbbbbbb", "acme/app")
	plain.Sealed, plain.Secret = nil, "s3cret-token-value"
	if err := db.AddLauncher(ctx, plain); err == nil {
		t.Fatal("added a launcher without a sealed secret")
	}
}

// AddLauncher keeps a repository at maxRepoLaunchers, even when adds run at
// once: the count and the insert hold the repository's lock.
func TestAddLauncherCap(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	// The organization's cap (#1539) is above the repository's here.
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Launchers: capOf(config.MaxOrgLimit)}))
	ctx := context.Background()
	for i := range maxRepoLaunchers - 2 {
		if err := db.AddLauncher(ctx, testLauncher(t, fmt.Sprintf("l-%012d", i), "acme/app")); err != nil {
			t.Fatal(err)
		}
	}
	// Sixteen adds at once with room for two: exactly two get in, whatever
	// the case of the repository name.
	const racers = 16
	errs := make(chan error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		repo := "acme/app"
		if i%2 == 1 {
			repo = "Acme/App"
		}
		l := testLauncher(t, fmt.Sprintf("l-race%08d", i), repo)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- db.AddLauncher(ctx, l)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	added, full := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			added++
		case errors.Is(err, ErrRepoLaunchersFull):
			full++
		default:
			t.Fatalf("add: %v", err)
		}
	}
	if added != 2 || full != racers-2 {
		t.Fatalf("added %d, full %d; want 2 and %d", added, full, racers-2)
	}
	var n int
	if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM launchers WHERE lower(repo) = 'acme/app'").Scan(&n); err != nil || n != maxRepoLaunchers {
		t.Fatalf("%d launchers, %v; want %d", n, err, maxRepoLaunchers)
	}
	// While another add holds a repository's lock (any case of its
	// name), an add there waits for it.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", launchersLockKey("ACME/Other")); err != nil {
		t.Fatal(err)
	}
	giveUp, cancel := context.WithCancel(ctx)
	defer cancel()
	late := make(chan error, 1)
	go func() { late <- db.AddLauncher(giveUp, testLauncher(t, "l-otherrepo00", "acme/other")) }()
	if !waitForAdvisoryWaiters(t, db, late, 1) {
		tx.Rollback(ctx)
		t.Fatalf("added while another add held the repository's lock: %v", <-late)
	}
	cancel()
	err = <-late
	tx.Rollback(ctx)
	if err == nil {
		t.Fatal("added while another add held the repository's lock")
	}
	// Another repository still can.
	if err := db.AddLauncher(ctx, testLauncher(t, "l-otherrepo01", "acme/other")); err != nil {
		t.Fatalf("another repository: %v", err)
	}
	if got, _ := db.RepoLaunchers(ctx, "acme/other"); len(got) != 1 || got[0].ID != "l-otherrepo01" {
		t.Fatalf("acme/other: %+v", got)
	}
}

func TestSetLauncherRunsAsID(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	read := launcherReader(t, db, "acme/app")
	a := testLauncher(t, "l-aaaaaaaaaaaa", "acme/app")
	a.RunsAs = "octo"
	if err := db.SaveLauncher(ctx, a); err != nil {
		t.Fatal(err)
	}
	// Paused by another server copy meanwhile: the backfill keeps it.
	if ok, err := db.SetLauncherPaused(ctx, "acme/app", a.ID, true); err != nil || !ok {
		t.Fatalf("pause: %v %v", ok, err)
	}
	if _, err := db.SetLauncherRunsAsID(ctx, "acme/app", a.ID, "octo", 0); err == nil {
		t.Fatal("account ID 0 accepted")
	}
	if ok, err := db.SetLauncherRunsAsID(ctx, "acme/app", a.ID, "other", 5); err != nil || ok {
		t.Fatalf("another login: %v %v, want no change", ok, err)
	}
	if ok, err := db.SetLauncherRunsAsID(ctx, "ACME/app", a.ID, "Octo", 7); err != nil || !ok {
		t.Fatalf("backfill: %v %v", ok, err)
	}
	if got := read(a.ID); got.RunsAsID != 7 || !got.Paused {
		t.Fatalf("after the backfill: id %d paused %v, want 7 and still paused", got.RunsAsID, got.Paused)
	}
	if ok, err := db.SetLauncherRunsAsID(ctx, "acme/app", a.ID, "octo", 8); err != nil || ok {
		t.Fatalf("second backfill: %v %v, want no change", ok, err)
	}
	if got := read(a.ID); got.RunsAsID != 7 {
		t.Fatalf("after a second backfill: %d, want 7 kept", got.RunsAsID)
	}
	b := testLauncher(t, "l-bbbbbbbbbbbb", "acme/app")
	if err := db.SaveLauncher(ctx, b); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetLauncherRunsAsID(ctx, "acme/app", b.ID, "", 3); err != nil || ok {
		t.Fatalf("no runs_as: %v %v, want no change", ok, err)
	}
}

// #5430: AddLauncherChecked refuses a second launcher of the same kind at
// the same address, and removes the launcher it replaces in the same
// transaction: of sixteen at once, one gets in.
func TestAddLauncherChecked(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	old := testLauncher(t, "l-oldoldoldold", "acme/app")
	if err := db.AddLauncher(ctx, old); err != nil {
		t.Fatal(err)
	}
	same := testLauncher(t, "l-samesamesame", "acme/app")
	same.URL = old.URL
	if err := db.AddLauncherChecked(ctx, same, ""); !errors.Is(err, ErrLauncherDuplicate) {
		t.Fatalf("same kind and address: %v", err)
	}
	if err := db.AddLauncherChecked(ctx, same, "l-missing00000"); !errors.Is(err, ErrLauncherGone) {
		t.Fatalf("replacing a launcher that isn't there: %v", err)
	}
	if got, _ := db.RepoLaunchers(ctx, "acme/app"); len(got) != 1 {
		t.Fatalf("a refused add changed the launchers: %+v", got)
	}
	// Replacing keeps the address: the old launcher doesn't count as a copy.
	const racers = 16
	errs := make(chan error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		l := testLauncher(t, fmt.Sprintf("l-race%08d", i), "acme/app")
		l.URL = old.URL
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- db.AddLauncherChecked(ctx, l, old.ID)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var ok, gone int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrLauncherGone):
			gone++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || gone != racers-1 {
		t.Fatalf("%d added, %d found it gone, want 1 and %d", ok, gone, racers-1)
	}
	if got, _ := db.RepoLaunchers(ctx, "acme/app"); len(got) != 1 || got[0].ID == old.ID {
		t.Fatalf("launchers after the race: %+v", got)
	}
}

// launcherReader returns a function that reads one of repo's saved
// launchers by ID, failing the test when it is missing.
func launcherReader(t *testing.T, db *DB, repo string) func(id string) launcher.Launcher {
	t.Helper()
	return func(id string) launcher.Launcher {
		t.Helper()
		ls, err := db.RepoLaunchers(context.Background(), repo)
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
}
