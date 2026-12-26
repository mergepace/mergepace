package main

// Per-organization sealing keys (#983; access design, "Secrets"): the
// sealer reads and keeps the organizations' keys in the database, and on a
// hosted server the organizations' secrets still sealed with the server
// key are moved onto their organization's key, a batch at a time, on one
// server copy at a time.

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// orgKeysDB is the sealer's store of organization keys (secret.OrgKeys):
// the persister's database, or web.ErrNoDatabase while it isn't connected
// (then nothing is sealed with an organization's key, and nothing with
// another key in its place).
type orgKeysDB struct{ conn func() *store.DB }

var _ secret.OrgKeys = orgKeysDB{}

func (k orgKeysDB) db() (*store.DB, error) {
	if db := k.conn(); db != nil {
		return db, nil
	}
	return nil, web.ErrNoDatabase
}

func (k orgKeysDB) OrgKey(ctx context.Context, org string) (string, []byte, bool, error) {
	db, err := k.db()
	if err != nil {
		return "", nil, false, err
	}
	return db.OrgKey(ctx, org)
}

func (k orgKeysDB) OrgKeyByID(ctx context.Context, id string) ([]byte, bool, error) {
	db, err := k.db()
	if err != nil {
		return nil, false, err
	}
	return db.OrgKeyByID(ctx, id)
}

func (k orgKeysDB) AddOrgKey(ctx context.Context, org, id string, wrapped []byte) (string, []byte, error) {
	db, err := k.db()
	if err != nil {
		return "", nil, err
	}
	return db.AddOrgKey(ctx, org, id, wrapped)
}

// useOrgKeys gives sealer the organizations' keys in the database: it
// seals with them on a hosted server only, and opens what was sealed with
// them either way. Without a sealer (no MERGEPACE_TOKEN_KEY) it does
// nothing.
func useOrgKeys(sealer *secret.Sealer, conn func() *store.DB, hosted bool) {
	if sealer != nil {
		sealer.UseOrgKeys(orgKeysDB{conn}, hosted)
	}
}

// resealEvery is about how often the copy running it looks for
// organizations' secrets still sealed with the server key: all of them
// after the upgrade, then any a copy not yet upgraded saved meanwhile.
const resealEvery = time.Hour

// resealBatch is how many secrets one read takes, and resealPause the
// pause between two, so a large backlog doesn't hold the database.
const (
	resealBatch = 200
	resealPause = time.Second
)

// orgSecretsDB is what the re-seal reads and writes (store.DB).
type orgSecretsDB interface {
	ServerSealedOrgSecrets(ctx context.Context, table, after string, limit int) ([]store.ServerSealed, error)
	ResealOrgSecret(ctx context.Context, s store.ServerSealed, sealed []byte) (bool, error)
	DropUnusedMovedKeys(ctx context.Context) error
}

// orgReseal moves the organizations' secrets still sealed with the server
// key onto their organization's key (the re-seal migration), and those
// sealed with another organization's key, of a repository that moved to
// another organization since. It runs on a
// hosted server only, on one server copy at a time (jobReseal);
// should two ever run it at once, a secret is only replaced if it is still
// the one read, so nothing is lost.
type orgReseal struct {
	db     func() orgSecretsDB // nil while the database isn't open
	sealer *secret.Sealer
	sleep  func(context.Context, time.Duration) bool // false when ctx ends
	pause  time.Duration
	batch  int
	log    *slog.Logger
}

func newOrgReseal(db func() orgSecretsDB, sealer *secret.Sealer, log *slog.Logger) orgReseal {
	return orgReseal{db: db, sealer: sealer, sleep: sleepCtx, pause: resealPause, batch: resealBatch, log: log}
}

// once moves every secret it finds and reports how many it moved. One the
// server key can't open (sealed with an older key, or damaged) is left as
// it is: whoever uses it is asked to paste it again, as before. So are the
// secrets of an organization whose key was wrapped with another server key
// (secret.ErrOrgKeyOtherServerKey: trying again doesn't help, and they
// must not stop the others from moving). When an organization's key can't
// be read or made (the database), it stops until the next run.
func (r orgReseal) once(ctx context.Context) int {
	moved, left := 0, 0
	otherKey := map[string]bool{} // organizations already logged
	defer func() {
		if moved > 0 || left > 0 {
			r.log.Info("moved organizations' secrets onto their own keys", "moved", moved, "left on the server key (can't be opened)", left)
		}
	}()
	// A deleted organization's key kept for a moved repository goes once
	// nothing uses it, even when its secrets were deleted rather than
	// re-sealed (then no re-seal below drops it).
	if db := r.db(); db != nil {
		if err := db.DropUnusedMovedKeys(ctx); err != nil && ctx.Err() == nil {
			r.log.Warn("deleting a deleted organization's key no secret uses any more failed; trying again at the next run", "err", err)
		}
	}
	for _, table := range store.ServerSealedTables {
		after := ""
		for {
			db := r.db()
			if db == nil {
				return moved
			}
			page, err := db.ServerSealedOrgSecrets(ctx, table, after, r.batch)
			if err != nil {
				if ctx.Err() == nil {
					r.log.Warn("moving organizations' secrets onto their own keys: reading them failed; trying again at the next run", "table", table, "err", err)
				}
				return moved
			}
			for _, s := range page {
				plain, err := r.sealer.OpenContext(ctx, s.SealID(), s.Sealed)
				if err != nil {
					left++
					continue
				}
				sealed, err := r.sealer.SealOrg(ctx, s.Org, s.SealID(), plain)
				if errors.Is(err, secret.ErrOrgKeyOtherServerKey) {
					left++
					if !otherKey[s.Org] && len(otherKey) < 100 {
						otherKey[s.Org] = true
						r.log.Warn("moving organizations' secrets onto their own keys: this organization's key was wrapped with another MERGEPACE_TOKEN_KEY, so its secrets stay on the server key", "org", s.Org)
					}
					continue
				}
				if err != nil {
					r.log.Warn("moving organizations' secrets onto their own keys: an organization's key can't be read; trying again at the next run", "org", s.Org, "err", err)
					return moved
				}
				ok, err := db.ResealOrgSecret(ctx, s, sealed)
				if err != nil {
					if ctx.Err() == nil {
						r.log.Warn("moving organizations' secrets onto their own keys: saving failed; trying again at the next run", "table", table, "id", s.ID, "err", err)
					}
					return moved
				}
				if ok {
					moved++
				}
			}
			if len(page) < r.batch {
				break
			}
			after = page[len(page)-1].ID
			if !r.sleep(ctx, r.pause) {
				return moved
			}
		}
	}
	return moved
}
