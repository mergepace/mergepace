package store

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/workspaces"
)

const (
	orgKeysTestKey  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	orgKeysOtherKey = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func hostedTestSealer(t *testing.T, key string, db *DB) *secret.Sealer {
	t.Helper()
	s, err := secret.NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	s.UseOrgKeys(db, true)
	return s
}

// Each organization gets one key, kept wrapped; two copies adding one at
// once end up with the same.
func TestOrgKeys(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, _, found, err := db.OrgKey(ctx, "acme"); found || err != nil {
		t.Fatalf("before any: %v, %v", found, err)
	}
	if _, _, err := db.AddOrgKey(ctx, "", "00", []byte{1}); err == nil {
		t.Error("a key without its organization was added")
	}
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Go(func() {
			id := string(rune('a'+i)) + "0"
			got, w, err := db.AddOrgKey(ctx, "ACME", id, []byte(id))
			if err != nil || string(w) != got {
				t.Errorf("AddOrgKey: %q %q %v", got, w, err)
			}
			ids[i] = got
		})
	}
	wg.Wait()
	for _, id := range ids[1:] {
		if id != ids[0] {
			t.Fatalf("two keys for one organization: %v", ids)
		}
	}
	id, w, found, err := db.OrgKey(ctx, "Acme")
	if err != nil || !found || id != ids[0] || string(w) != id {
		t.Fatalf("OrgKey = %q, %q, %v, %v", id, w, found, err)
	}
	if w, found, err := db.OrgKeyByID(ctx, id); err != nil || !found || string(w) != id {
		t.Fatalf("OrgKeyByID = %q, %v, %v", w, found, err)
	}
	if _, found, err := db.OrgKeyByID(ctx, "nope"); found || err != nil {
		t.Errorf("an unknown ID: %v, %v", found, err)
	}
}

// Rotating the server key re-wraps every organization's key, all or none,
// and their secrets keep opening with the new key.
func TestRewrapOrgKeys(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	old := hostedTestSealer(t, orgKeysTestKey, db)
	next := hostedTestSealer(t, orgKeysOtherKey, db)
	sealed := map[string][]byte{}
	for _, org := range []string{"acme", "beta", "gamma"} {
		b, err := old.SealOrg(ctx, org, "l-"+org, org+"-secret")
		if err != nil {
			t.Fatal(err)
		}
		sealed[org] = b
	}
	// One that can't be re-wrapped stops it, and nothing changes.
	calls := 0
	if _, err := db.RewrapOrgKeys(ctx, now, func(id string, w []byte) ([]byte, error) {
		if calls++; calls == 2 {
			return nil, secret.ErrCantOpen
		}
		return old.RewrapKey(id, w, next)
	}); !errors.Is(err, secret.ErrCantOpen) {
		t.Fatalf("a failed re-wrap: %v", err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM org_keys WHERE rewrapped IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d keys re-wrapped by a failed run (%v)", n, err)
	}
	got, err := db.RewrapOrgKeys(ctx, now, func(id string, w []byte) ([]byte, error) { return old.RewrapKey(id, w, next) })
	if err != nil || got != 3 {
		t.Fatalf("RewrapOrgKeys = %d, %v", got, err)
	}
	// A fresh sealer (no keys in memory) with the new server key opens
	// every secret; one with the old key no longer does.
	fresh := hostedTestSealer(t, orgKeysOtherKey, db)
	stale := hostedTestSealer(t, orgKeysTestKey, db)
	for org, b := range sealed {
		if plain, err := fresh.OpenContext(ctx, "l-"+org, b); err != nil || plain != org+"-secret" {
			t.Errorf("%s with the new key: %q, %v", org, plain, err)
		}
		if _, err := stale.OpenContext(ctx, "l-"+org, b); !errors.Is(err, secret.ErrCantOpen) {
			t.Errorf("%s still opens with the old key: %v", org, err)
		}
	}
	// A copy still on the old server key (a rolling deploy) adds a key
	// after the re-wrap: the new key can't seal with it, and running the
	// re-wrap again re-wraps only that one.
	delta, err := hostedTestSealer(t, orgKeysTestKey, db).SealOrg(ctx, "delta", "l-delta", "delta-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hostedTestSealer(t, orgKeysOtherKey, db).SealOrg(ctx, "delta", "l-x", "x"); !errors.Is(err, secret.ErrOrgKeyOtherServerKey) {
		t.Fatalf("sealing with a key on the old server key: %v", err)
	}
	got, err = db.RewrapOrgKeys(ctx, now, func(id string, w []byte) ([]byte, error) { return old.RewrapKey(id, w, next) })
	if err != nil || got != 1 {
		t.Fatalf("RewrapOrgKeys again = %d, %v; want 1", got, err)
	}
	again := hostedTestSealer(t, orgKeysOtherKey, db)
	if plain, err := again.OpenContext(ctx, "l-delta", delta); err != nil || plain != "delta-secret" {
		t.Errorf("delta after the second re-wrap: %q, %v", plain, err)
	}
	if _, err := again.SealOrg(ctx, "delta", "l-x", "x"); err != nil {
		t.Errorf("sealing for delta after the second re-wrap: %v", err)
	}
	for org, b := range sealed {
		if plain, err := again.OpenContext(ctx, "l-"+org, b); err != nil || plain != org+"-secret" {
			t.Errorf("%s after the second re-wrap: %q, %v", org, plain, err)
		}
	}
}

// RewrapOrgKeys takes the keys' lock alone: adding a key waits for it.
func TestRewrapOrgKeysHoldsTheLock(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	inside, release := make(chan struct{}), make(chan struct{})
	if _, _, err := db.AddOrgKey(ctx, "acme", "a0", []byte("w")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.RewrapOrgKeys(ctx, time.Now(), func(_ string, w []byte) ([]byte, error) {
			close(inside)
			<-release
			return w, nil
		})
		done <- err
	}()
	<-inside
	added := make(chan error, 1)
	go func() {
		_, _, err := db.AddOrgKey(ctx, "beta", "b0", []byte("w"))
		added <- err
	}()
	// The add waits for the keys' lock the re-wrap holds.
	if !waitForAdvisoryWaiters(t, db, added, 1) {
		t.Fatalf("a key was added while the keys were re-wrapped: %v", <-added)
	}
	// A second re-wrap can't take the lock meanwhile either.
	var locked bool
	if err := db.pool.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, orgSealKeysLock).Scan(&locked); err != nil || locked {
		t.Errorf("the keys' lock was free during a re-wrap: %v, %v", locked, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-added; err != nil {
		t.Fatal(err)
	}
}

// The organizations' secrets still sealed with the server key are found
// by table, and moved onto their organization's key only if unchanged.
func TestResealOrgSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	for _, l := range []struct{ id, repo string }{{"l-1", "Acme/app"}, {"l-2", "beta/web"}} {
		if err := db.SaveLauncher(ctx, testLauncher(t, l.id, l.repo)); err != nil {
			t.Fatal(err)
		}
	}
	// Already on its organization's key: not listed.
	moved := testLauncher(t, "l-3", "acme/api")
	var err error
	if moved.Sealed, err = hosted.SealOrg(ctx, "acme", moved.ID, "s3cret-token-value"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLauncher(ctx, moved); err != nil {
		t.Fatal(err)
	}
	c := testConnection("c-1", "github.com:41", now)
	c.SealedSecret = hosted.Seal(c.ID, `{"token":"t0p"}`)
	if err := db.AddConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	server := testConnection("c-2", "server", now)
	server.Level, server.Repo, server.SealedSecret = "server", "", hosted.Seal("c-2", `{}`)
	if err := db.AddConnection(ctx, server); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ServerSealedOrgSecrets(ctx, "agent_tokens", "", 10); err == nil {
		t.Error("another table was read")
	}
	ls, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10)
	if err != nil || len(ls) != 2 || ls[0].ID != "l-1" || ls[0].Org != "acme" || ls[1].Org != "beta" {
		t.Fatalf("launchers: %+v, %v", ls, err)
	}
	if page, _ := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "l-1", 10); len(page) != 1 || page[0].ID != "l-2" {
		t.Errorf("after l-1: %+v", page)
	}
	cs, err := db.ServerSealedOrgSecrets(ctx, ServerSealedConnections, "", 10)
	if err != nil || len(cs) != 1 || cs[0].ID != "c-1" || cs[0].Org != "acme" {
		t.Fatalf("connections (the server's left out): %+v, %v", cs, err)
	}
	for _, s := range append(ls, cs...) {
		plain, err := hosted.OpenContext(ctx, s.ID, s.Sealed)
		if err != nil {
			t.Fatal(err)
		}
		b, err := hosted.SealOrg(ctx, s.Org, s.ID, plain)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := db.ResealOrgSecret(ctx, s, b); !ok || err != nil {
			t.Fatalf("reseal %s: %v, %v", s.ID, ok, err)
		}
		// Changed meanwhile (here: already moved): left as it is.
		if ok, err := db.ResealOrgSecret(ctx, s, hosted.Seal(s.ID, "other")); ok || err != nil {
			t.Errorf("a changed secret was replaced: %v, %v", ok, err)
		}
	}
	if _, err := db.ResealOrgSecret(ctx, ls[0], []byte{9}); err == nil {
		t.Error("bytes that aren't a sealed secret were saved")
	}
	if left, _ := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10); len(left) != 0 {
		t.Errorf("still on the server key: %+v", left)
	}
	all, err := db.LoadLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range all {
		if plain, err := hosted.OpenContext(ctx, l.ID, l.Sealed); err != nil || plain != "s3cret-token-value" {
			t.Errorf("%s after resealing: %q, %v", l.ID, plain, err)
		}
	}
}

// Deleting an organization's data deletes its key among the secrets, so
// its secrets can't be opened even where a copy is left; other
// organizations' keep opening.
func TestDeleteOrgDeletesItsKey(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	acme, err := hosted.SealOrg(ctx, "acme", "l-1", "acme-secret")
	if err != nil {
		t.Fatal(err)
	}
	beta, err := hosted.SealOrg(ctx, "beta", "l-2", "beta-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	// The first batch already took the key, before anything is counted.
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, found, err := db.OrgKey(ctx, "acme"); found || err != nil {
		t.Fatalf("acme's key is still there after the first batch: %v", err)
	}
	fresh := hostedTestSealer(t, orgKeysTestKey, db)
	if _, err := fresh.OpenContext(ctx, "l-1", acme); !errors.Is(err, secret.ErrCantOpen) {
		t.Errorf("a deleted organization's secret opened: %v", err)
	}
	if plain, err := fresh.OpenContext(ctx, "l-2", beta); err != nil || plain != "beta-secret" {
		t.Errorf("another organization's secret: %q, %v", plain, err)
	}
}

// A repository moved to another organization: its launcher's secret,
// sealed with the previous organization's key, is listed until it is
// re-sealed with the new organization's key, so each organization's
// secrets stay on its own key (deleting one's data destroys only its own).
func TestResealOrgSecretsAfterAMove(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	l := testLauncher(t, "l-moved", "acme/app")
	l.Host, l.RepoID = "github.com", "77"
	var err error
	if l.Sealed, err = hosted.SealOrg(ctx, "acme", l.ID, "s3cret-token-value"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	// The other organization's key exists already.
	if _, err := hosted.SealOrg(ctx, "beta", "other", "x"); err != nil {
		t.Fatal(err)
	}
	if left, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10); err != nil || len(left) != 0 {
		t.Fatalf("on its own organization's key, yet listed: %+v, %v", left, err)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "77", "Beta/app"); err != nil {
		t.Fatal(err)
	}
	ls, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10)
	if err != nil || len(ls) != 1 || ls[0].ID != "l-moved" || ls[0].Org != "beta" {
		t.Fatalf("after the move: %+v, %v", ls, err)
	}
	plain, err := hosted.OpenContext(ctx, ls[0].ID, ls[0].Sealed)
	if err != nil {
		t.Fatal(err)
	}
	b, err := hosted.SealOrg(ctx, ls[0].Org, ls[0].ID, plain)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ResealOrgSecret(ctx, ls[0], b); !ok || err != nil {
		t.Fatalf("reseal: %v, %v", ok, err)
	}
	if left, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10); err != nil || len(left) != 0 {
		t.Errorf("re-sealed, yet listed: %+v, %v", left, err)
	}
	// The previous organization's key is no longer needed to open it.
	acme, _, _, err := db.OrgKey(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM org_keys WHERE id = $1`, acme); err != nil {
		t.Fatal(err)
	}
	fresh := hostedTestSealer(t, orgKeysTestKey, db)
	all, err := db.LoadLaunchers(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("launchers: %+v, %v", all, err)
	}
	if got, err := fresh.OpenContext(ctx, all[0].ID, all[0].Sealed); err != nil || got != "s3cret-token-value" {
		t.Errorf("after the previous organization's key was deleted: %q, %v", got, err)
	}
}

// finishOrgDelete runs the due deletions' batches until none is left.
// orgDeleteBatchCap bounds the tests' loops over DeleteOrgBatch: enough
// for a few organizations at any batch size (each batch counts one stage
// and deletes from the next ones, then a last pass over all of them), and
// it grows with orgDeleteStages, so a new table needs no change here.
var orgDeleteBatchCap = 8 * len(orgDeleteStages)

func finishOrgDelete(t *testing.T, db *DB, now time.Time) {
	t.Helper()
	for range orgDeleteBatchCap {
		d, ok, err := db.DeleteOrgBatch(context.Background(), now, MaxOrgDeleteBatch)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return
		}
		if d.WaitsForHost {
			t.Fatalf("the deletion waits for its code host: %+v", d)
		}
	}
	t.Fatal("the deletion didn't finish")
}

// Another server copy deletes an organization's data while this one keeps
// its key in memory: until the deletion has finished nothing can be
// sealed for the organization (no key is made, and the deleted one isn't
// used); after it, a new key is.
func TestSealOrgAfterAnotherCopyDeletedItsData(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	this := hostedTestSealer(t, orgKeysTestKey, db)
	other := hostedTestSealer(t, orgKeysTestKey, db)
	old, err := this.SealOrg(ctx, "acme", "l-1", "acme-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*secret.Sealer{"this copy": this, "another copy": other} {
		if b, err := s.SealOrg(ctx, "Acme", "l-2", "x"); !errors.Is(err, secret.ErrOrgDeleting) || b != nil {
			t.Errorf("%s sealed while acme's data is deleted: %x, %v", name, b, err)
		}
	}
	if _, _, found, err := db.OrgKey(ctx, "acme"); found || err != nil {
		t.Fatalf("a key for acme was made during its deletion: %v, %v", found, err)
	}
	if _, _, err := db.AddOrgKey(ctx, "acme", "a1", []byte("w")); !errors.Is(err, secret.ErrOrgDeleting) {
		t.Errorf("AddOrgKey during the deletion: %v", err)
	}
	finishOrgDelete(t, db, now)
	b, err := this.SealOrg(ctx, "acme", "l-3", "new")
	if err != nil {
		t.Fatalf("sealing after the deletion finished: %v", err)
	}
	if string(b[1:1+secret.KeyIDSize]) == string(old[1:1+secret.KeyIDSize]) {
		t.Fatal("sealed with the deleted key")
	}
	if got, err := other.OpenContext(ctx, "l-3", b); err != nil || got != "new" {
		t.Errorf("the new key on the other copy: %q, %v", got, err)
	}
}

// A key added while the deletion's keys' stage runs waits for it and is
// then refused, so no key is left for an organization whose data was
// deleted.
func TestAddOrgKeyRacingTheDelete(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	added := make(chan error, 1)
	o := orgBatchOpts{stageRan: func(stage int) {
		if stage != 0 {
			return
		}
		go func() {
			_, _, err := db.AddOrgKey(ctx, "acme", "a0", []byte("w"))
			added <- err
		}()
		// Wait until it waits for the stage's lock, or has finished.
		waitForAdvisoryWaiters(t, db, added, 1)
	}}
	if _, ok, err := db.deleteOrgBatch(ctx, now, 1, o); !ok || err != nil {
		t.Fatalf("the first batch: %v, %v", ok, err)
	}
	if err := <-added; !errors.Is(err, secret.ErrOrgDeleting) {
		t.Errorf("AddOrgKey racing the deletion: %v", err)
	}
	finishOrgDelete(t, db, now)
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM org_keys`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d keys left after the deletion (%v)", n, err)
	}
}

// A repository moved to another organization before the previous
// organization's data is deleted, and before the re-seal moved its
// secrets: they still open, the previous organization's own secrets go
// with its data, and once the re-seal moved them the previous key goes.
func TestDeleteOrgKeepsAMovedRepositorysSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	moved := testLauncher(t, "l-moved", "acme/app")
	moved.Host, moved.RepoID = "github.com", "77"
	stays := testLauncher(t, "l-stays", "acme/web")
	stays.Host, stays.RepoID = "github.com", "78"
	var err error
	for _, l := range []*launcher.Launcher{&moved, &stays} {
		if l.Sealed, err = hosted.SealOrg(ctx, "acme", l.ID, "s3cret-"+l.ID); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveLauncher(ctx, *l); err != nil {
			t.Fatal(err)
		}
	}
	c := testConnection("c-moved", RepoKey("github.com", "77"), now)
	if c.SealedSecret, err = hosted.SealOrg(ctx, "acme", c.ID, `{"token":"t0p"}`); err != nil {
		t.Fatal(err)
	}
	if err := db.AddConnection(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "77", "Beta/app"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	if _, _, found, err := db.OrgKey(ctx, "acme"); found || err != nil {
		t.Fatalf("acme still has a key after its data was deleted: %v", err)
	}
	fresh := hostedTestSealer(t, orgKeysTestKey, db)
	all, err := db.LoadLaunchers(ctx)
	if err != nil || len(all) != 1 || all[0].ID != "l-moved" || all[0].Repo != "Beta/app" {
		t.Fatalf("launchers after the deletion: %+v, %v", all, err)
	}
	if got, err := fresh.OpenContext(ctx, all[0].ID, all[0].Sealed); err != nil || got != "s3cret-l-moved" {
		t.Errorf("the moved repository's launcher: %q, %v", got, err)
	}
	conns, err := db.LevelConnections(ctx, "repo", c.LevelID)
	if err != nil || len(conns) != 1 || conns[0].Repo != "Beta/app" {
		t.Fatalf("connections after the deletion: %+v, %v", conns, err)
	}
	if got, err := fresh.OpenContext(ctx, c.ID, conns[0].SealedSecret); err != nil || got != `{"token":"t0p"}` {
		t.Errorf("the moved repository's connection: %q, %v", got, err)
	}
	// Nothing is sealed with the kept key: acme's next one is new.
	if _, err := fresh.SealOrg(ctx, "acme", "l-new", "x"); err != nil {
		t.Fatal(err)
	}
	if id, _, _, _ := db.OrgKey(ctx, "acme"); id == hexKeyID(moved.Sealed) {
		t.Error("acme was given its deleted key back")
	}
	// The re-seal moves both onto beta's key; then the kept key goes, and
	// with it acme's own secret, wherever a copy was left.
	for _, table := range []string{ServerSealedLaunchers, ServerSealedConnections} {
		page, err := db.ServerSealedOrgSecrets(ctx, table, "", 10)
		if err != nil || len(page) != 1 || page[0].Org != "beta" {
			t.Fatalf("%s to re-seal: %+v, %v", table, page, err)
		}
		plain, err := fresh.OpenContext(ctx, page[0].ID, page[0].Sealed)
		if err != nil {
			t.Fatal(err)
		}
		b, err := fresh.SealOrg(ctx, "beta", page[0].ID, plain)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := db.ResealOrgSecret(ctx, page[0], b); !ok || err != nil {
			t.Fatalf("reseal %s: %v, %v", page[0].ID, ok, err)
		}
	}
	if _, found, err := db.OrgKeyByID(ctx, hexKeyID(moved.Sealed)); found || err != nil {
		t.Errorf("the previous key is kept after the re-seal: %v, %v", found, err)
	}
	last := hostedTestSealer(t, orgKeysTestKey, db)
	if _, err := last.OpenContext(ctx, stays.ID, stays.Sealed); !errors.Is(err, secret.ErrCantOpen) {
		t.Errorf("acme's own secret still opens: %v", err)
	}
	all, _ = db.LoadLaunchers(ctx)
	if got, err := last.OpenContext(ctx, all[0].ID, all[0].Sealed); err != nil || got != "s3cret-l-moved" {
		t.Errorf("the moved launcher after the re-seal: %q, %v", got, err)
	}
}

// hexKeyID is the ID of the organization key sealed was sealed with.
func hexKeyID(sealed []byte) string {
	return hex.EncodeToString(sealed[1 : 1+secret.KeyIDSize])
}

// Moving a repository out of an organization waits while that
// organization's deletion is at its keys' stage (holding its key lock).
func TestRenameRepoWaitsForTheKeysStage(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	l := testLauncher(t, "l-1", "acme/app")
	l.Host, l.RepoID = "github.com", "77"
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+orgKeyLock+`)`, "acme"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.RenameRepo(ctx, "github.com", "77", "beta/app")
		done <- err
	}()
	if !waitForAdvisoryWaiters(t, db, done, 1) {
		t.Fatalf("moved during the keys' stage: %v", <-done)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A deleted organization's key kept for a moved repository goes at the
// next re-seal once nothing uses it, even when the moved repository's
// secrets were deleted rather than re-sealed; one still used stays.
func TestDropUnusedMovedKeys(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	var sealed [2][]byte
	for i, org := range []string{"acme", "gamma"} {
		l := testLauncher(t, "l-"+org, org+"/app")
		l.Host, l.RepoID = "github.com", fmt.Sprint(77+i)
		var err error
		if l.Sealed, err = hosted.SealOrg(ctx, org, l.ID, "s3cret-"+l.ID); err != nil {
			t.Fatal(err)
		}
		sealed[i] = l.Sealed
		if err := db.SaveLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
		if _, err := db.RenameRepo(ctx, "github.com", l.RepoID, "beta/"+org); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: org, Host: "github.com", OwnerID: fmt.Sprint(7 + i), By: "octo"}, now); err != nil {
			t.Fatal(err)
		}
	}
	finishOrgDelete(t, db, now)
	for i := range sealed {
		if _, found, err := db.OrgKeyByID(ctx, hexKeyID(sealed[i])); !found || err != nil {
			t.Fatalf("key %d not kept for the moved repository: %v, %v", i, found, err)
		}
	}
	// acme's moved launcher is deleted before the re-seal moved it.
	if ok, err := db.DeleteLauncher(ctx, "beta/acme", "l-acme"); !ok || err != nil {
		t.Fatalf("deleting the moved launcher: %v, %v", ok, err)
	}
	if err := db.DropUnusedMovedKeys(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := db.OrgKeyByID(ctx, hexKeyID(sealed[0])); found || err != nil {
		t.Errorf("acme's key, which nothing uses, is still there: %v, %v", found, err)
	}
	if _, found, err := db.OrgKeyByID(ctx, hexKeyID(sealed[1])); !found || err != nil {
		t.Errorf("gamma's key, still used by a moved launcher, was deleted: %v, %v", found, err)
	}
}

// Moving a repository out of an organization whose data is being deleted
// is refused (its key may be gone already), and nothing moves; a rename
// back within the organization afterwards puts it in the deletion again;
// once the deletion has finished it can be moved.
func TestRenameRepoRefusedDuringItsOrgsDeletion(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	l := testLauncher(t, "l-1", "acme/app")
	l.Host, l.RepoID = "github.com", "77"
	var err error
	if l.Sealed, err = hosted.SealOrg(ctx, "acme", l.ID, "s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	// The first batch runs the keys' stage: acme's key is gone.
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	if n, err := db.RenameRepo(ctx, "github.com", "77", "Beta/app"); !errors.Is(err, ErrMoveOrgDeleting) || n != 0 {
		t.Fatalf("moved during the deletion: %d, %v", n, err)
	}
	all, err := db.LoadLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range all {
		if got.Repo != "acme/app" {
			t.Errorf("the refused move changed the launcher: %+v", got)
		}
	}
	// A rename within the organization isn't a move out of it: the
	// repository is in it again, so its launcher goes with its data.
	if _, err := db.RenameRepo(ctx, "github.com", "77", "acme/app2"); err != nil {
		t.Errorf("a rename within the organization: %v", err)
	}
	finishOrgDelete(t, db, now)
	if all, err := db.LoadLaunchers(ctx); err != nil || len(all) != 0 {
		t.Errorf("launchers of a repository in the organization left after its deletion: %+v, %v", all, err)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "77", "Beta/app"); err != nil {
		t.Errorf("after the deletion finished: %v", err)
	}
}

// Task webhooks' secrets still on the server key are listed and re-sealed
// with their repository's organization's key (sealed for TaskHookSealID,
// not the row's ID); one on another organization's key is listed too,
// and deleting that organization's data keeps its key until the secret
// is re-sealed.
func TestResealTaskHookSecrets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	server, err := secret.NewSealer(orgKeysTestKey)
	if err != nil {
		t.Fatal(err)
	}
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	plain, _, err := db.MakeTaskHookSecret(ctx, "Acme/App", server, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.MakeTaskHookSecret(ctx, "acme/web", hosted, now); err != nil {
		t.Fatal(err)
	}
	// beta/api's secret on acme's key, as if the repository had moved.
	moved, err := hosted.SealOrg(ctx, "acme", TaskHookSealID("beta/api"), "moved-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO task_hook_secrets (id, secret, made_at) VALUES ('beta/api', $1, $2)`, moved, now); err != nil {
		t.Fatal(err)
	}
	page, err := db.ServerSealedOrgSecrets(ctx, ServerSealedTaskHooks, "", 10)
	if err != nil || len(page) != 2 || page[0].ID != "acme/app" || page[0].Org != "acme" || page[1].ID != "beta/api" || page[1].Org != "beta" {
		t.Fatalf("task webhooks to re-seal: %+v, %v", page, err)
	}
	if page[0].SealID() != TaskHookSealID("acme/app") {
		t.Fatalf("sealed for %q", page[0].SealID())
	}
	if page, err := db.ServerSealedOrgSecrets(ctx, ServerSealedTaskHooks, "acme/app", 10); err != nil || len(page) != 1 || page[0].ID != "beta/api" {
		t.Errorf("after acme/app: %+v, %v", page, err)
	}
	reseal := func(s ServerSealed, want string) {
		t.Helper()
		got, err := hosted.OpenContext(ctx, s.SealID(), s.Sealed)
		if err != nil || got != want {
			t.Fatalf("open %s: %v, same %v", s.ID, err, got == want)
		}
		b, err := hosted.SealOrg(ctx, s.Org, s.SealID(), got)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := db.ResealOrgSecret(ctx, s, b); !ok || err != nil {
			t.Fatalf("reseal %s: %v, %v", s.ID, ok, err)
		}
	}
	reseal(page[0], plain)
	if got, _, err := db.OpenTaskHookSecret(ctx, "acme/app", hosted); err != nil || got != plain {
		t.Errorf("acme/app after the re-seal: %v, same %v", err, got == plain)
	}
	// acme's data deleted: its key stays while beta/api's secret uses it.
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	if _, found, err := db.OrgKeyByID(ctx, hexKeyID(moved)); !found || err != nil {
		t.Fatalf("the key beta/api's secret is sealed with was deleted: %v", err)
	}
	reseal(page[1], "moved-secret")
	if _, found, err := db.OrgKeyByID(ctx, hexKeyID(moved)); found || err != nil {
		t.Errorf("the deleted organization's key is kept after the re-seal: %v, %v", found, err)
	}
	if got, found, err := db.OpenTaskHookSecret(ctx, "beta/api", hosted); err != nil || !found || got != "moved-secret" {
		t.Errorf("beta/api after the re-seal: found %v, %v", found, err)
	}
	if left, err := db.ServerSealedOrgSecrets(ctx, ServerSealedTaskHooks, "", 10); err != nil || len(left) != 0 {
		t.Errorf("still to re-seal: %+v, %v", left, err)
	}
	// acme's own went with its data.
	for _, repo := range []string{"acme/app", "acme/web"} {
		if _, found, err := db.OpenTaskHookSecret(ctx, repo, hosted); found || err != nil {
			t.Errorf("%s after acme's data was deleted: found %v, %v", repo, found, err)
		}
	}
}

// Launchers at an organization and shared ones (#220, #806) keep their
// organization's login as repo: sealed with the server key, they are
// listed for that organization and re-sealed with its key, so deleting
// the organization's data makes them unreadable (#3587).
func TestResealLevelLaunchers(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	for _, l := range []launcher.Launcher{
		levelLauncher(t, "l-org", launcher.LevelOrg, "github.com:"+appRepo.OwnerID),
		levelLauncher(t, "l-shared", launcher.LevelShared, "github.com:"+appRepo.OwnerID),
	} {
		l.Repo = "FABRIKAM" // as the code host spells it: still its organization
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	ls, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10)
	if err != nil || len(ls) != 2 || ls[0].ID != "l-org" || ls[1].ID != "l-shared" || ls[0].Org != appRepo.OwnerLogin || ls[1].Org != appRepo.OwnerLogin {
		t.Fatalf("level launchers on the server key: %+v, %v", ls, err)
	}
	resealed := map[string][]byte{}
	for _, s := range ls {
		plain, err := hosted.OpenContext(ctx, s.SealID(), s.Sealed)
		if err != nil {
			t.Fatal(err)
		}
		b, err := hosted.SealOrg(ctx, s.Org, s.SealID(), plain)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := db.ResealOrgSecret(ctx, s, b); !ok || err != nil {
			t.Fatalf("reseal %s: %v, %v", s.ID, ok, err)
		}
		resealed[s.ID] = b
	}
	if left, err := db.ServerSealedOrgSecrets(ctx, ServerSealedLaunchers, "", 10); len(left) != 0 || err != nil {
		t.Fatalf("still listed after the re-seal: %+v, %v", left, err)
	}
	id, _, found, err := db.OrgKey(ctx, "fabrikam")
	if !found || err != nil {
		t.Fatalf("fabrikam's key: %v, %v", found, err)
	}
	all, err := db.LoadLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range all {
		if l.Sealed[0] != 2 || hex.EncodeToString(l.Sealed[1:1+secret.KeyIDSize]) != id {
			t.Errorf("%s isn't on fabrikam's key", l.ID)
		}
		if plain, err := hosted.OpenContext(ctx, l.ID, l.Sealed); err != nil || plain != "s3cret-token-value" {
			t.Errorf("%s after resealing: %q, %v", l.ID, plain, err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "fabrikam", Host: "github.com", OwnerID: appRepo.OwnerID, By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DeleteOrgBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	fresh := hostedTestSealer(t, orgKeysTestKey, db)
	for lid, b := range resealed {
		if _, err := fresh.OpenContext(ctx, lid, b); !errors.Is(err, secret.ErrCantOpen) {
			t.Errorf("%s opened after its organization's data was deleted: %v", lid, err)
		}
	}
}

// testLinkedOrg makes organization name and links the code accounts logins
// (github.com, IDs 1001, 1002, … in order) to it.
func testLinkedOrg(t *testing.T, db *DB, name string, base int, logins ...string) workspaces.Workspace {
	t.Helper()
	ctx := context.Background()
	by := workspaces.Person{ID: "77", Login: "alice"}
	o, err := db.MakeWorkspace(ctx, name, workspaces.SlugFrom(name), by)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range logins {
		id := fmt.Sprint(base + i)
		if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', $1, $2)`, id, l); err != nil {
			t.Fatal(err)
		}
		if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: id, Login: l}, by); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

// #5096: sealing keys are per organization: the code accounts linked to
// one share its key; one unlinked gets a key of its own.
func TestOrgKeyPerOrganization(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	a, err := hosted.SealOrg(ctx, "acme", "l-a", "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := hosted.SealOrg(ctx, "Beta", "l-b", "b")
	if err != nil {
		t.Fatal(err)
	}
	if hexKeyID(a) != hexKeyID(b) {
		t.Fatalf("two code accounts of one organization have keys %s and %s", hexKeyID(a), hexKeyID(b))
	}
	var keyOrg string
	if err := db.pool.QueryRow(ctx, `SELECT coalesce(org_id::text, '') FROM org_keys WHERE id = $1`, hexKeyID(a)).Scan(&keyOrg); err != nil || keyOrg != o.ID {
		t.Fatalf("the key is marked %q, %v; want the organization %s", keyOrg, err, o.ID)
	}
	if err := db.UnlinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: "1002", Login: "beta"}, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	b2, err := hostedTestSealer(t, orgKeysTestKey, db).SealOrg(ctx, "beta", "l-b", "b")
	if err != nil {
		t.Fatal(err)
	}
	if hexKeyID(b2) == hexKeyID(a) {
		t.Error("an unlinked code account still seals with the organization's key")
	}
	// Its secrets on the organization's key are listed to be re-sealed
	// with its own.
	if _, err := db.pool.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, repo, sealed_secret, added_by, at, changed) VALUES ('c-b', 'repo', 'beta/app', 'webhook', 'beta/app', $1, 'alice', now(), now())`, b); err != nil {
		t.Fatal(err)
	}
	list, err := db.ServerSealedOrgSecrets(ctx, ServerSealedConnections, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != "c-b" {
		t.Errorf("to re-seal: %+v, %v", list, err)
	}
}

// #5096: deleting an organization deletes its key first, in the same
// step: none of its code accounts' secrets opens any more; another
// organization's still does.
func TestDeleteOrgWithDataDeletesItsKeyFirst(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	testLinkedOrg(t, db, "Other", 2001, "else")
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	sealed := map[string][]byte{}
	for _, login := range []string{"acme", "beta", "else"} {
		s, err := hosted.SealOrg(ctx, login, "l-"+login, login+"-secret")
		if err != nil {
			t.Fatal(err)
		}
		sealed[login] = s
	}
	if _, err := db.DeleteWorkspaceWithData(ctx, o.ID, workspaces.Person{ID: "77", Login: "alice"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// No batch of the deletion has run yet: the key is gone already.
	fresh := hostedTestSealer(t, orgKeysTestKey, db)
	for _, login := range []string{"acme", "beta"} {
		if _, err := fresh.OpenContext(ctx, "l-"+login, sealed[login]); !errors.Is(err, secret.ErrCantOpen) {
			t.Errorf("%s's secret opened after its organization was deleted: %v", login, err)
		}
	}
	if plain, err := fresh.OpenContext(ctx, "l-else", sealed["else"]); err != nil || plain != "else-secret" {
		t.Errorf("another organization's secret: %q, %v", plain, err)
	}
}

// #5096: deleting an organization keeps a key of it that a repository
// that moved to another code account is still sealed with, detached, so
// that secret opens until it is re-sealed.
func TestDeleteOrgKeepsAKeyAMovedRepositoryUses(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	hosted := hostedTestSealer(t, orgKeysTestKey, db)
	s, err := hosted.SealOrg(ctx, "acme", "c-moved", "moved-secret")
	if err != nil {
		t.Fatal(err)
	}
	// The repository moved to "else", not re-sealed yet.
	if _, err := db.pool.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, repo, sealed_secret, added_by, at, changed) VALUES ('c-moved', 'repo', 'else/app', 'webhook', 'else/app', $1, 'alice', now(), now())`, s); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWorkspace(ctx, o.ID, workspaces.Person{ID: "77", Login: "alice"}); err != nil {
		t.Fatal(err)
	}
	if plain, err := hostedTestSealer(t, orgKeysTestKey, db).OpenContext(ctx, "c-moved", s); err != nil || plain != "moved-secret" {
		t.Errorf("a moved repository's secret: %q, %v", plain, err)
	}
	if _, _, found, err := db.OrgKey(ctx, "acme"); found || err != nil {
		t.Errorf("the deleted organization's code account still has a key: %v, %v", found, err)
	}
}
