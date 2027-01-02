package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// dueHolder names this server copy in the due-work leases it takes: its
// host name and a random part, different for each copy and start.
func dueHolder() string {
	host, _ := os.Hostname()
	if host == "" {
		host = "mergepace"
	}
	return host + "-" + rand.Text()[:12]
}

// dueWorkDB is the due-work scheduler's store: the database once it is
// open, else every call fails and the work waits for the next run.
type dueWorkDB struct{ conn func() *store.DB }

var _ duework.Store = dueWorkDB{}

func (d dueWorkDB) db() (*store.DB, error) {
	if db := d.conn(); db != nil {
		return db, nil
	}
	return nil, errDatabaseNotOpen
}

func (d dueWorkDB) SyncDueWork(ctx context.Context, job string, repos []string, now time.Time) (int64, int64, error) {
	db, err := d.db()
	if err != nil {
		return 0, 0, err
	}
	return db.SyncDueWork(ctx, job, repos, now)
}

func (d dueWorkDB) WakeDueWork(ctx context.Context, job, repo string, at time.Time) error {
	db, err := d.db()
	if err != nil {
		return err
	}
	return db.WakeDueWork(ctx, job, repo, at)
}

func (d dueWorkDB) DueWork(ctx context.Context, jobs []string, now time.Time, n int) ([]store.DuePair, error) {
	db, err := d.db()
	if err != nil {
		return nil, err
	}
	return db.DueWork(ctx, jobs, now, n)
}

func (d dueWorkDB) TakeDueWork(ctx context.Context, job, repo, holder string, now, until time.Time) (bool, int, error) {
	db, err := d.db()
	if err != nil {
		return false, 0, err
	}
	return db.TakeDueWork(ctx, job, repo, holder, now, until)
}

func (d dueWorkDB) DoneDueWork(ctx context.Context, job, repo, holder string, ran, next time.Time, failures int) (bool, error) {
	db, err := d.db()
	if err != nil {
		return false, err
	}
	return db.DoneDueWork(ctx, job, repo, holder, ran, next, failures)
}

// shareWaits lets this server copy's waiting workers get starts decided
// on other copies, and counts their limits over every copy (#921): the
// waits go to the database, and one connection listens for the starts
// other copies offer, at MERGEPACE_DATABASE_LISTEN_URL (a direct address,
// not through a pooler; default: DATABASE_URL). Set it to off to read the
// offered starts every 2 seconds instead.
func shareWaits(ctx context.Context, later func(func()), app *web.Server, conn func() *store.DB, url string, getenv func(string) string, mode duework.Mode, log *slog.Logger) {
	listenURL := strings.TrimSpace(getenv("MERGEPACE_DATABASE_LISTEN_URL"))
	if listenURL == "" {
		listenURL = url
	}
	// In requests mode no connection stays open between requests: the
	// offered starts are read from the database (#4904).
	listen := !strings.EqualFold(listenURL, "off") && mode != duework.Requests
	app.ShareWaits(copyWaits{conn}, listen)
	if listen {
		// The same connection hears about work passed to the repositories
		// this copy leads (#3953).
		got := func(channel, payload string) {
			switch channel {
			case store.HandoffChannel:
				app.HandoffNotified(payload)
			case store.ChangedChannel:
				app.ChangedNotified(payload)
			default:
				app.OfferNotified(payload)
			}
		}
		connected := func() {
			app.OffersListening()
			app.HandoffsListening()
			app.ChangedListening()
		}
		later(func() {
			go store.Listen(ctx, listenURL, []string{store.OfferChannel, store.HandoffChannel, store.ChangedChannel}, got, connected, func(err error) {
				app.OffersLost() // meanwhile the offered starts are read every 2 seconds
				app.HandoffsLost()
				app.ChangedLost() // meanwhile the settings version and dropped IDs are read every few seconds
				log.Warn("listening for starts offered on other server copies; trying again (set MERGEPACE_DATABASE_LISTEN_URL to a direct, non-pooled address, or to off)", "err", err)
			})
		})
	}
}

// copyWaits is the waits of every server copy (web.CopyWaits): the
// database, or web.ErrNoDatabase while it isn't connected.
type copyWaits struct{ conn func() *store.DB }

func (c copyWaits) db() (*store.DB, error) {
	if db := c.conn(); db != nil {
		return db, nil
	}
	return nil, web.ErrNoDatabase
}

func (c copyWaits) SeeCopy(ctx context.Context, copy string, now time.Time) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	return db.SeeCopy(ctx, copy, now)
}

func (c copyWaits) JoinWait(ctx context.Context, w store.Wait, perRepo int, now time.Time) (bool, store.Full, error) {
	db, err := c.db()
	if err != nil {
		return false, store.Full{}, err
	}
	return db.JoinWait(ctx, w, perRepo, now)
}

func (c copyWaits) EndWait(ctx context.Context, copy, nonce string, joined, until time.Time, slots int) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	return db.EndWait(ctx, copy, nonce, joined, until, slots)
}

func (c copyWaits) DropCopyWaits(ctx context.Context, copy string) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	return db.DropCopyWaits(ctx, copy)
}

func (c copyWaits) WaitsFor(ctx context.Context, copy, repo, role, tier string, paused []string, now time.Time) (bool, error) {
	db, err := c.db()
	if err != nil {
		return false, err
	}
	return db.WaitsFor(ctx, copy, repo, role, tier, paused, now)
}

func (c copyWaits) ExpireWaits(ctx context.Context, before time.Time) (int64, error) {
	db, err := c.db()
	if err != nil {
		return 0, err
	}
	return db.ExpireWaits(ctx, before)
}

func (c copyWaits) NotifyOffer(ctx context.Context, repo, launcherID string) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	return db.NotifyOffer(ctx, repo, launcherID)
}

// SaveComputer and ComputersLeft keep the computers workers waited from
// (#1860), so the Agents page of every copy lists one that left for a day,
// also after a restart.
func (c copyWaits) SaveComputer(ctx context.Context, w workerstate.Computer) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	return db.SaveComputer(ctx, w)
}

func (c copyWaits) ComputersLeft(ctx context.Context, repo string, now time.Time) ([]workerstate.Computer, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	return db.ComputersLeft(ctx, repo, now)
}

var (
	_ web.CopyWaits    = copyWaits{}
	_ workerstate.Book = copyWaits{}
)

// setupSaved is the Setup checker's saved results (setupcheck.Saved) in the
// database once it is open; until then each call fails, and the checker
// uses its own results.
type setupSaved struct{ db func() *store.DB }

func (s setupSaved) SaveSetup(ctx context.Context, res setupcheck.Result) error {
	db := s.db()
	if db == nil {
		return errDatabaseNotOpen
	}
	return db.SaveSetup(ctx, res)
}

func (s setupSaved) LoadSetup(ctx context.Context, repo string) (setupcheck.Result, bool, error) {
	db := s.db()
	if db == nil {
		return setupcheck.Result{}, false, errDatabaseNotOpen
	}
	return db.LoadSetup(ctx, repo)
}

func (s setupSaved) LoadSetups(ctx context.Context, repos []string) (map[string]setupcheck.Result, error) {
	db := s.db()
	if db == nil {
		return nil, errDatabaseNotOpen
	}
	return db.LoadSetups(ctx, repos)
}

func (s setupSaved) KeepSetup(ctx context.Context, repos []string) error {
	db := s.db()
	if db == nil {
		return errDatabaseNotOpen
	}
	return db.KeepSetup(ctx, repos)
}

// errDatabaseNotOpen: the database isn't open yet (or again), so whether
// another server copy holds a lock can't be told.
var errDatabaseNotOpen = errors.New("the database isn't open yet")
