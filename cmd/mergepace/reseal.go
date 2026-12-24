package main

// Rotating MERGEPACE_TOKEN_KEY (#3289; trust design, "Rotating server
// secrets"): with MERGEPACE_TOKEN_KEY_OLD set, every server copy re-seals
// in the background what is still sealed with the old key (the values
// sealed with the server key, and the organizations' wrapped keys) with
// the new one, a batch at a time, and says when the old value can go.
//
// Every copy runs it, so each knows the answer for its own pages.
// Two copies at once are safe: a value is replaced only while it is still
// the one read (store.ResealValue), and one already on the new key is
// skipped. Nothing records how far it got: a restart looks again, and the
// values already on the new key are skipped.
//
// Its answer is saved (#4547): once a whole look finds nothing left on the
// old key, the server fact store.FactRotationFinished names the setting
// left to remove, so Today's Needs you tells server admins after a restart
// too, without looking again first. The fact is this rotation's only: it
// is saved with its name sealed with the new key (rotationFactID), and a
// copy counts it only when that opens with its own new key, so a fact
// from an earlier rotation (whose new key is now the old one) or from
// other keys never says a later rotation finished. A later look that finds a value on the
// old key clears it, and so does a start without MERGEPACE_TOKEN_KEY_OLD
// (forgetRotation).

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// rotationFinished is the line logged once the old key opens nothing
// that is kept any more.
const rotationFinished = "Rotation finished: remove " + tokenKeyOld

// tokenKeyOld is the setting a finished rotation of MERGEPACE_TOKEN_KEY
// leaves to remove: the name saved and shown, never its value.
const tokenKeyOld = "MERGEPACE_TOKEN_KEY_OLD"

// rotationFactID is what the saved fact's marker (tokenKeyOld sealed with
// the new key) is bound to (secret.Sealer.Seal's id).
const rotationFactID = "server-fact:" + store.FactRotationFinished

// The re-seal's pace: the first look starts at a random time within
// rotationStart (no burst when every copy starts at once), the next ones
// about every rotationEvery, then about every rotationDoneEvery once it is
// finished (to catch values a copy still on the old key saved since).
// Each read takes rotationBatch values, with rotationPause between two.
const (
	rotationStart     = 5 * time.Minute
	rotationEvery     = 10 * time.Minute
	rotationDoneEvery = time.Hour
	rotationBatch     = 200
	rotationPause     = time.Second
)

// sealIDs is how each table's values are bound to their row
// (secret.Sealer.Seal's id), from the row's ID, for each of its sealed
// columns (store.SealedColumns): the launcher's and the connection's own,
// and the prefixes of auth.sealID, web.cliCodeSealID, web.deviceSealID,
// web.newKeySealID, the connector's grants (oauth.Server),
// web.setupCodeSealID and web.setupKeysSealID. A value opened with another
// ID doesn't open, so a wrong one here would leave it on the old key: the
// tests check every sealed column has one.
var sealIDs = map[string]map[string]func(id string) string{
	store.SealedLaunchers:   {"secret": func(id string) string { return id }},
	store.SealedConnections: {"sealed_secret": func(id string) string { return id }},
	store.SealedSignIns:     {"token": func(id string) string { return "sign-in:" + id }},
	store.SealedCLICodes:    {"tokens": func(id string) string { return "cli-code:" + id }},
	store.SealedDeviceCodes: {"tokens": func(id string) string { return "device-code:" + id }},
	store.SealedNewKeys:     {"token": func(id string) string { return "new-key:" + id }},
	store.SealedOAuthGrants: {"last": func(id string) string { return "oauth-grant:" + id }},
	store.SealedTaskHooks:   {"secret": store.TaskHookSealID},
	store.SealedHostTokens:  {"pair": hosttoken.SealID},
	store.SealedHostConns:   {"pair": hosttoken.SealID, "hook_secret": hostconnect.HookKeySealID},
	store.SealedSetupCodes: {
		"code":   func(id string) string { return "setup-code:" + id },
		"tokens": func(id string) string { return "setup-keys:" + id },
	},
}

// resealDB is what the re-seal reads and writes (store.DB).
type resealDB interface {
	ServerSealedValues(ctx context.Context, table, after string, limit int) ([]store.SealedValue, error)
	ResealValue(ctx context.Context, v store.SealedValue, sealed []byte) (bool, error)
	RewrapOrgKeysAfter(ctx context.Context, after string, limit int, now time.Time, rewrap func(id string, wrapped []byte) ([]byte, error)) (int, string, bool, error)
}

// serverFactsDB saves and reads the facts about the server itself
// (store.DB).
type serverFactsDB interface {
	ServerFact(ctx context.Context, name string) (store.ServerFact, bool, error)
	SetServerFact(ctx context.Context, name string, f store.ServerFact) error
	ClearServerFact(ctx context.Context, name string) error
}

// rotationState is what the re-seal last found, for Today's item for
// whoever runs the server. It is safe for concurrent use.
type rotationState struct {
	mu       sync.Mutex
	finished bool
	at       time.Time // when it was found finished
}

// Finished reports whether the last full look found nothing kept still on
// the old key, so MERGEPACE_TOKEN_KEY_OLD can be removed, and since when.
func (s *rotationState) Finished() (bool, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished, s.at
}

// Left names the setting the finished rotation leaves to remove
// (MERGEPACE_TOKEN_KEY_OLD), for Today's Needs you item for server admins
// (web.Server.RotationLeft); "" while it isn't finished.
func (s *rotationState) Left() string {
	if done, _ := s.Finished(); done {
		return tokenKeyOld
	}
	return ""
}

// set records a full look's answer and reports whether it changed.
func (s *rotationState) set(finished bool, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished == finished {
		return false
	}
	s.finished, s.at = finished, at
	if !finished {
		s.at = time.Time{}
	}
	return true
}

// tokenKeyReseal moves what is sealed with the old MERGEPACE_TOKEN_KEY onto
// the new one. sealer has the new key and the old one (secret.Sealer.WithOld).
type tokenKeyReseal struct {
	db func() resealDB // nil while the database isn't open
	// facts saves the answer (nil: not saved; returns nil while the
	// database isn't open). loaded: the saved answer was read; saved and
	// savedDone: what was saved last, so an unchanged answer isn't saved
	// again.
	facts     func() serverFactsDB
	loaded    bool
	saved     bool
	savedDone bool
	sealer    *secret.Sealer
	state     *rotationState
	now       func() time.Time
	wait      func(time.Duration) time.Duration         // a random time from 0 to d
	sleep     func(context.Context, time.Duration) bool // false when ctx ends
	start     time.Duration
	every     time.Duration
	done      time.Duration
	pause     time.Duration
	batch     int
	log       *slog.Logger
}

func newTokenKeyReseal(db func() resealDB, sealer *secret.Sealer, log *slog.Logger) *tokenKeyReseal {
	return &tokenKeyReseal{db: db, sealer: sealer, state: &rotationState{}, now: time.Now, wait: jitter, sleep: sleepCtx,
		start: rotationStart, every: rotationEvery, done: rotationDoneEvery, pause: rotationPause, batch: rotationBatch, log: log}
}

// run looks at a random time within the start period, then again and
// again at random times around every period (the longer one once
// finished), until ctx ends.
func (r *tokenKeyReseal) run(ctx context.Context) {
	r.load(ctx)
	d := r.wait(r.start)
	for r.sleep(ctx, d) {
		every := r.every
		if r.once(ctx) {
			every = r.done
		}
		d = every/2 + r.wait(every)
	}
}

// resealPass counts what one look did.
type resealPass struct {
	moved    int  // re-sealed or re-wrapped with the new key
	changed  int  // changed by someone else meanwhile: looked at again next time
	cantOpen int  // no key opens it (an older key's, or damaged): left as it is
	complete bool // every table and every key was read to the end
}

// once looks at everything kept once and reports whether the rotation is
// finished: the whole look found nothing on the old key (so one that
// moves the last values isn't enough: a second look must find none, so a
// value a copy saved with the old key meanwhile isn't missed). It logs
// what it moved, and rotationFinished when the answer becomes yes.
func (r *tokenKeyReseal) once(ctx context.Context) bool {
	r.load(ctx)
	p := r.pass(ctx)
	if p.moved > 0 {
		r.log.Info("moving saved secrets onto the new MERGEPACE_TOKEN_KEY", "moved", p.moved, "can't be opened with either key", p.cantOpen)
	}
	finished := p.complete && p.moved == 0 && p.changed == 0
	if !p.complete {
		return false // the answer stays what it was until a full look
	}
	if r.state.set(finished, r.now()) {
		if finished {
			r.log.Info(rotationFinished)
		} else {
			r.log.Warn("secrets sealed with the old MERGEPACE_TOKEN_KEY were saved again: is a server copy still running with only the old key? Keep MERGEPACE_TOKEN_KEY_OLD until Mergepace says the rotation is finished again")
		}
	}
	r.save(ctx, finished)
	return finished
}

// load reads the saved answer once, so a copy that starts after the
// rotation finished says so at once, before its first look. A read that
// fails is tried again at the next look.
func (r *tokenKeyReseal) load(ctx context.Context) {
	if r.loaded || r.facts == nil {
		return
	}
	db := r.facts()
	if db == nil {
		return
	}
	f, ok, err := db.ServerFact(ctx, store.FactRotationFinished)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("reading whether the MERGEPACE_TOKEN_KEY rotation finished failed; trying again at the next look", "err", err)
		}
		return
	}
	r.loaded = true
	if ok && r.ours(f) {
		r.state.set(true, f.At)
		r.saved, r.savedDone = true, true
	}
}

// ours reports whether the saved fact f was found under this copy's keys:
// it names MERGEPACE_TOKEN_KEY_OLD and its marker opens with the current
// key itself, not only with the old one. Anything else (an earlier
// rotation's fact, other keys, no marker, a damaged one) counts as not
// finished, and the first full look decides (fail closed).
func (r *tokenKeyReseal) ours(f store.ServerFact) bool {
	if f.Value != tokenKeyOld || len(f.Sealed) == 0 || r.sealer.SealedWithOld(rotationFactID, f.Sealed) {
		return false
	}
	plain, err := r.sealer.Open(rotationFactID, f.Sealed)
	return err == nil && plain == tokenKeyOld
}

// save saves a full look's answer when it differs from what was saved
// last: finished saves the fact, not finished clears it. A save that fails
// is tried again at the next full look.
func (r *tokenKeyReseal) save(ctx context.Context, finished bool) {
	if r.facts == nil || (r.saved && r.savedDone == finished) {
		return
	}
	db := r.facts()
	if db == nil {
		return
	}
	var err error
	if finished {
		_, at := r.state.Finished()
		err = db.SetServerFact(ctx, store.FactRotationFinished, store.ServerFact{Value: tokenKeyOld, Sealed: r.sealer.Seal(rotationFactID, tokenKeyOld), At: at})
	} else {
		err = db.ClearServerFact(ctx, store.FactRotationFinished)
	}
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("saving whether the MERGEPACE_TOKEN_KEY rotation finished failed; trying again at the next look", "err", err)
		}
		return
	}
	r.saved, r.savedDone = true, finished
}

// forgetRotation clears the saved "rotation finished" fact when the server
// starts without MERGEPACE_TOKEN_KEY_OLD, so Today's item for server admins
// goes. While the database can't be reached it tries again every pause,
// until it is cleared or ctx ends.
func forgetRotation(ctx context.Context, facts func() serverFactsDB, pause time.Duration, sleep func(context.Context, time.Duration) bool, log *slog.Logger) {
	for {
		if db := facts(); db != nil {
			err := db.ClearServerFact(ctx, store.FactRotationFinished)
			if err == nil {
				return
			}
			if ctx.Err() == nil {
				log.Warn("clearing the finished MERGEPACE_TOKEN_KEY rotation failed; trying again soon", "err", err)
			}
		}
		if !sleep(ctx, pause) {
			return
		}
	}
}

// pass re-seals every value and re-wraps every organization key still on
// the old key, a batch at a time. It stops early when the database can't
// be read or written, or ctx ends (complete stays false).
func (r *tokenKeyReseal) pass(ctx context.Context) resealPass {
	var p resealPass
	for _, table := range store.SealedTables {
		binds := map[string]func(string) string{}
		for _, col := range store.SealedColumns(table) {
			if binds[col] = sealIDs[table][col]; binds[col] == nil {
				r.log.Warn("re-sealing with the new MERGEPACE_TOKEN_KEY: Mergepace doesn't know how this table's secrets are sealed, so the rotation can't finish; report this to Mergepace", "table", table, "column", col)
				return p
			}
		}
		after := ""
		for {
			db := r.db()
			if db == nil {
				return p
			}
			page, err := db.ServerSealedValues(ctx, table, after, r.batch)
			if err != nil {
				if ctx.Err() == nil {
					r.log.Warn("re-sealing with the new MERGEPACE_TOKEN_KEY: reading saved secrets failed; trying again soon", "table", table, "err", err)
				}
				return p
			}
			for _, v := range page {
				bind := binds[v.Column]
				if bind == nil {
					return p // not one of the table's sealed columns: never from store.DB
				}
				id := bind(v.ID)
				if !r.sealer.SealedWithOld(id, v.Sealed) {
					if _, err := r.sealer.Open(id, v.Sealed); err != nil {
						p.cantOpen++
					}
					continue
				}
				plain, err := r.sealer.Open(id, v.Sealed)
				if err != nil {
					p.cantOpen++
					continue
				}
				ok, err := db.ResealValue(ctx, v, r.sealer.Seal(id, plain))
				if err != nil {
					if ctx.Err() == nil {
						r.log.Warn("re-sealing with the new MERGEPACE_TOKEN_KEY: saving failed; trying again soon", "table", table, "err", err)
					}
					return p
				}
				if ok {
					p.moved++
				} else {
					p.changed++
				}
			}
			// A page holds a value for each sealed column of up to
			// batch rows: fewer values than that, fewer rows, so no more.
			if len(page) < r.batch {
				break
			}
			after = page[len(page)-1].ID
			if !r.sleep(ctx, r.pause) {
				return p
			}
		}
	}
	// The organizations' keys (a hosted server's): each re-wrapped with the
	// new key; the secrets sealed with them stay as they are.
	after := ""
	for {
		db := r.db()
		if db == nil {
			return p
		}
		cantOpen := 0
		n, last, more, err := db.RewrapOrgKeysAfter(ctx, after, r.batch, r.now(), func(id string, wrapped []byte) ([]byte, error) {
			w, err := r.sealer.RewrapKey(id, wrapped, r.sealer)
			if errors.Is(err, secret.ErrCantOpen) {
				cantOpen++
				return nil, nil
			}
			return w, err
		})
		if err != nil {
			if ctx.Err() == nil {
				r.log.Warn("re-sealing with the new MERGEPACE_TOKEN_KEY: re-wrapping organizations' keys failed; trying again soon", "err", err)
			}
			return p
		}
		p.moved += n
		p.cantOpen += cantOpen
		if !more {
			break
		}
		after = last
		if !r.sleep(ctx, r.pause) {
			return p
		}
	}
	p.complete = true
	return p
}
