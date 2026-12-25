package store

// The dispatcher's storage: the per-repository lock, a start's outcome, and
// which repositories have launchers. Design: docs/design/launch/README.md
// ("When Mergepace starts an agent", "No duplicates").

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/launcher"
)

// lockTimeout bounds each database call of the dispatcher's lock (the
// connect, the lock and the unlock). A var so tests can shorten it.
var lockTimeout = 5 * time.Second

// lockConn is the lock connection: a *pgx.Conn, or a fake in tests.
type lockConn interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Close(ctx context.Context) error
	IsClosed() bool
}

// repoLocks holds the dispatcher's repository locks of one DB on a single
// connection of its own, outside the pool. Advisory locks belong to the
// connection that took them, so the connection has to stay with them for
// the whole run; keeping them all on one connection means runs never take
// the pool's few connections away from the queries they make while they
// hold the lock. The connection is opened by the first lock and kept until
// nobody has used it for lockIdle (lockconn.go), so a scale-to-zero database
// can still sleep.
//
// PostgreSQL gives a lock again to the connection that already holds it, so
// held refuses a second holder within this server copy; other copies have
// their own connection and PostgreSQL refuses them.
//
// Every database call made while mu is held has a time limit (lockTimeout),
// and none uses a caller's context as is: pgx closes a connection whose
// query is cancelled, which would drop every repository's lock of this
// copy. Each RepoLock keeps the connection it was taken on, so a lock whose
// connection has since closed or been replaced is known to be gone
// (RepoLock.Held), whoever opened the new one.
type repoLocks struct {
	mu   sync.Mutex
	conn lockConn
	held map[int64]bool
	// connect opens the lock connection; nil: a pgx connection to the
	// DB's database. Tests set it.
	connect func(ctx context.Context) (lockConn, error)

	// idle closes the connection once it has rested for lockIdle; rests
	// counts the rests, so a timer that is too late does nothing. stopped:
	// it no longer rests (stop).
	idle    *time.Timer
	rests   int
	stopped bool
	// dialFails is how many connections in a row were refused, dialErr the
	// last one's error, and dialAfter when the next may be tried.
	dialFails int
	dialAfter time.Time
	dialErr   error
}

// lockState is db's repoLocks, made by the first lock taken. Two callers
// racing to make it end up with the same one.
func (db *DB) lockState() *repoLocks {
	if l := db.repoLocks.Load(); l != nil {
		return l
	}
	db.repoLocks.CompareAndSwap(nil, &repoLocks{held: map[int64]bool{}})
	return db.repoLocks.Load()
}

// RepoLockKey is the advisory lock key of repo's dispatcher run: a hash of
// the lower-case repository name, so Acme/App and acme/app share one lock.
func RepoLockKey(repo string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace dispatch " + strings.ToLower(repo)))
	return int64(h.Sum64())
}

// RepoLock is one repository's dispatcher lock, from TryRepoLock.
type RepoLock struct {
	l    *repoLocks
	key  int64
	conn lockConn // the connection it was taken on
	once sync.Once
}

// TryLockRepo is TryRepoLock for callers that only need to let go of the
// lock: unlock is the lock's Unlock.
func (db *DB) TryLockRepo(ctx context.Context, repo string) (unlock func(), ok bool, err error) {
	lock, ok, err := db.TryRepoLock(ctx, repo)
	if !ok {
		return nil, false, err
	}
	return lock.Unlock, true, nil
}

// TryRepoLock takes the dispatcher's lock for repo without waiting. ok is
// false, with no error, when another run holds it (in this server copy or
// another one). When ok is true, call the lock's Unlock once the run is
// over; calling it again does nothing.
//
// The whole call takes at most lockTimeout, and cancelling ctx once it has
// begun doesn't cut its database calls short (see repoLocks).
//
// If the lock's connection breaks, PostgreSQL lets go of its locks, and so
// another run (in another copy) may take the repository's lock. What keeps
// two runs from sending the same start is the lock itself: a run asks
// Held before recording each start, and stops once its lock is gone.
func (db *DB) TryRepoLock(ctx context.Context, repo string) (*RepoLock, bool, error) {
	return db.tryLock(ctx, RepoLockKey(repo))
}

// tryLock takes advisory lock key on the lock connection without waiting,
// as TryRepoLock says. Every lock of one DB (the dispatcher's, the stats
// refresh's, the background loops' and the merge checks') lives on that one
// connection.
func (db *DB) tryLock(ctx context.Context, key int64) (*RepoLock, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	l := db.lockState()
	// The time limit starts before waiting for mu, so the whole call is
	// bounded.
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockTimeout)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropClosed()
	if l.held[key] {
		return nil, false, nil
	}
	rested := l.conn != nil && len(l.held) == 0
	got, err := l.ask(qctx, db, key)
	if err != nil && rested && l.conn == nil && qctx.Err() == nil {
		// The connection died while it rested: ask again on a new one.
		got, err = l.ask(qctx, db, key)
	}
	if err != nil {
		return nil, false, err
	}
	if !got {
		l.rest()
		return nil, false, nil
	}
	l.held[key] = true
	return &RepoLock{l: l, key: key, conn: l.conn}, true, nil
}

// ask asks for lock key on the lock connection, opening it when there is
// none. After an error with no lock held, the connection is closed. l.mu
// must be held.
func (l *repoLocks) ask(ctx context.Context, db *DB, key int64) (got bool, err error) {
	if err := l.open(ctx, db); err != nil {
		return false, err
	}
	if err := l.conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&got); err != nil {
		l.dropClosed()
		if len(l.held) == 0 {
			l.closeConn()
		}
		return false, err
	}
	return got, nil
}

// dial makes a connection for the locks. l.mu must be held.
func (l *repoLocks) dial(ctx context.Context, db *DB) (lockConn, error) {
	if l.connect != nil {
		return l.connect(ctx)
	}
	conn, err := pgx.ConnectConfig(ctx, db.pool.Config().ConnConfig.Copy())
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// Held reports whether the lock is still held: not let go, and its
// connection is the one it was taken on and still open. A run asks before
// each start it records.
func (k *RepoLock) Held() bool {
	l := k.l
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conn != nil && l.conn == k.conn && !l.conn.IsClosed() && l.held[k.key]
}

// Unlock lets go of the lock, within lockTimeout. Calling it again does
// nothing. A lock already gone with its connection is only forgotten.
func (k *RepoLock) Unlock() {
	k.once.Do(func() {
		l := k.l
		ctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
		defer cancel()
		l.mu.Lock()
		defer l.mu.Unlock()
		l.dropClosed()
		if !l.held[k.key] || l.conn != k.conn {
			l.rest()
			return
		}
		delete(l.held, k.key)
		if _, err := l.conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", k.key); err != nil {
			// The lock is gone with the connection either way, and so are
			// the others on it: their runs see it in Held.
			l.closeConn()
		}
		l.rest()
	})
}

// dropClosed forgets a lock connection that has closed, and the locks on
// it: PostgreSQL let go of them. l.mu must be held.
func (l *repoLocks) dropClosed() {
	if l.conn != nil && l.conn.IsClosed() {
		l.conn = nil
		clear(l.held)
	}
}

// closeConn closes the lock connection, within lockTimeout, and forgets
// the locks on it. l.mu must be held.
func (l *repoLocks) closeConn() {
	if l.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
		l.conn.Close(ctx) //nolint:errcheck
		cancel()
		l.conn = nil
	}
	clear(l.held)
}

// maxRunID caps a start's saved run ID, in bytes.
const maxRunID = 200

// SetStartOutcome records what a start's request answered: its result,
// the run's ID when the platform gave one, and what happened in plain
// words (never a secret or a response body). The detail is cleaned like a
// start reason (one line, at most launcher.MaxReason bytes). A run ID
// longer than maxRunID bytes or with control characters isn't kept: the
// result and detail are still saved, without it, so the start doesn't stay
// pending. It reports whether a start was updated (false: repo has no
// start with that ID, or it is a waiting-worker start that was already
// sent or failed).
func (db *DB) SetStartOutcome(ctx context.Context, repo, startID string, result launcher.Result, runID, detail string) (bool, error) {
	if !result.Valid() {
		return false, fmt.Errorf("%q isn't a start result", result)
	}
	if !validRunID(runID) {
		runID = ""
	}
	// A waiting-worker start that already went to a worker, or failed,
	// keeps the outcome its acknowledgement or the sweep gave it
	// (workerstarts.go). A refused fire (limited or failed) started
	// nothing: its usage reservations are released in the same
	// transaction (releaseRefusedTx); a pending one keeps them.
	var saved bool
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		refused := result == launcher.ResultLimited || result == launcher.ResultFailed
		if refused {
			if err := (usageRun{repo: repo, start: startID}).lock(ctx, tx); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE launcher_starts SET result = $3, run_id = $4, detail = $5
			WHERE lower(repo) = lower($1) AND id = $2 AND state NOT IN ('sent', 'failed')`,
			repo, startID, string(result), runID, launcher.CleanReason(detail))
		if err != nil {
			return err
		}
		saved = tag.RowsAffected() > 0
		if !saved || !refused {
			return nil
		}
		_, err = releaseRefusedTx(ctx, tx, repo, startID)
		return err
	})
	if err != nil {
		return false, err
	}
	return saved, nil
}

// SetStartRetryAt saves until when the launcher that answered 429 to
// repo's start startID waits (launcher.Start.RetryAt, #5014), so a restart
// or another server copy reads it back instead of waiting the full hour.
// A zero until clears it. No such start changes nothing.
func (db *DB) SetStartRetryAt(ctx context.Context, repo, startID string, until time.Time) error {
	var at *time.Time
	if !until.IsZero() {
		at = &until
	}
	_, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET retry_until = $3
		WHERE lower(repo) = lower($1) AND id = $2`, repo, startID, at)
	return err
}

// validRunID reports whether runID can be saved: at most maxRunID bytes,
// no control characters.
func validRunID(runID string) bool {
	return len(runID) <= maxRunID && strings.IndexFunc(runID, unicode.IsControl) < 0
}

// StartOutcome reads back what SetStartOutcome saved: the run ID and the
// detail of repo's start startID. ok is false when there is no such start.
func (db *DB) StartOutcome(ctx context.Context, repo, startID string) (runID, detail string, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT run_id, detail FROM launcher_starts WHERE lower(repo) = lower($1) AND id = $2`,
		repo, startID).Scan(&runID, &detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return runID, detail, err == nil, err
}

// StartTier is the tier of the launcher that made repo's start startID
// (#82). ok is false when there is no such start or its launcher was
// removed.
func (db *DB) StartTier(ctx context.Context, repo, startID string) (tier string, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT l.tier FROM launcher_starts s
		JOIN launchers l ON `+launcherOfStart+`
		WHERE lower(s.repo) = lower($1) AND s.id = $2`, repo, startID).Scan(&tier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return tier, err == nil, err
}

// maxRepoLaunchers caps RepoLaunchers.
const maxRepoLaunchers = 100

// RepoLaunchers returns repo's launchers (any case of its name), with
// their secrets still sealed, oldest first: at most maxRepoLaunchers
// (100).
func (db *DB) RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+launcherColumns+`
		FROM launchers WHERE lower(repo) = lower($1) AND level_kind = 'repo' ORDER BY created, id LIMIT $2`, repo, maxRepoLaunchers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLauncher)
}

// MaxLauncherIDs is the most IDs one RepoLaunchersWithIDs reads.
const MaxLauncherIDs = 100

// ErrTooManyLauncherIDs is RepoLaunchersWithIDs' error when asked for more
// than MaxLauncherIDs launchers: none is read.
var ErrTooManyLauncherIDs = errors.New("too many launcher IDs to read at once")

// RepoLaunchersWithIDs returns those of repo's launchers (any case of its
// name) whose IDs are in ids, with their secrets still sealed, oldest
// first. Unlike RepoLaunchers it finds each one however many launchers
// the repository has (#1750). An ID with no launcher is left out; more
// than MaxLauncherIDs IDs (after dropping repeats) give
// ErrTooManyLauncherIDs.
func (db *DB) RepoLaunchersWithIDs(ctx context.Context, repo string, ids []string) ([]launcher.Launcher, error) {
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > MaxLauncherIDs {
		return nil, ErrTooManyLauncherIDs
	}
	rows, err := db.pool.Query(ctx, `SELECT `+launcherColumns+`
		FROM launchers WHERE lower(repo) = lower($1) AND level_kind = 'repo' AND id = ANY($2) ORDER BY created, id`, repo, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLauncher)
}

// RepoLaunchersByID returns the launchers not paused of the repository
// with code host host and ID id, whatever name they were saved under, with
// their secrets still sealed, oldest first: at most maxRepoLaunchers
// (100). Only those not paused, so the cap never hides one still running
// behind paused ones: a transfer pauses what it gets and reads again until
// none is left (#2338). Launchers saved before IDs were kept aren't among
// them until FillRepoIDs fills theirs in.
func (db *DB) RepoLaunchersByID(ctx context.Context, host, id string) ([]launcher.Launcher, error) {
	if host == "" || id == "" {
		return nil, launcher.ErrRepoIDUnknown
	}
	rows, err := db.pool.Query(ctx, `SELECT `+launcherColumns+`
		FROM launchers WHERE host = $1 AND repo_id = $2 AND NOT paused
		ORDER BY created, id LIMIT $3`, host, id, maxRepoLaunchers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLauncher)
}

// maxLauncherRepos caps LauncherRepos.
const maxLauncherRepos = 10000

// LauncherRepos returns the repositories that have at least one launcher
// of their own (not one set at their organization or project: LauncherOwners)
// that is neither paused nor broken, sorted without case, each once (as
// its oldest such launcher writes it): at most maxLauncherRepos (10,000).
// The dispatcher's once-a-minute backstop runs these.
func (db *DB) LauncherRepos(ctx context.Context) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo FROM (
			SELECT DISTINCT ON (lower(repo)) repo FROM launchers
			WHERE NOT paused AND broken = '' AND level_kind = 'repo'
			ORDER BY lower(repo), created, id
		) r ORDER BY lower(repo) LIMIT $1`, maxLauncherRepos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Caps of HeadStarts.
const (
	maxStartHeads = 200
	maxHeadStarts = 1000
)

// HeadStarts returns repo's reviewer, merger, CI-failing and planner starts (rules
// "review", "merge", "ci_failing" and "planner"; a planner start's head is its
// issue's ref, as "#7") made for any of heads, whatever their age, newest first: at
// most maxHeadStarts (1,000). Only the first maxStartHeads (200) heads are
// looked up. The dispatcher passes the pull requests' newest heads, so a
// start made more than a day ago for a head that is still the newest isn't
// sent again. Each start is read whole (scanStart), its end included.
func (db *DB) HeadStarts(ctx context.Context, repo string, heads []string) ([]launcher.Start, error) {
	var want []string
	for _, h := range heads {
		if h != "" && !slices.Contains(want, h) {
			want = append(want, h)
		}
		if len(want) == maxStartHeads {
			break
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE lower(repo) = lower($1) AND rule IN ('review', 'merge', 'ci_failing', 'planner') AND head = ANY($2)
		ORDER BY at DESC, id LIMIT $3`, repo, want, maxHeadStarts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}
