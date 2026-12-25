package store

// The locks of work one server copy at a time does (claims.go): a named
// piece of background work, one pull request's check, and the lead of a
// repository.

import (
	"context"
	"hash/fnv"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AloneEvery is about how often a copy looks at the leads it holds and at
// the work nobody took (each wait is between half and one and a half of it,
// so copies started together don't ask together).
const AloneEvery = 30 * time.Second

// LoopLockKey is the lock key of background work name: a hash of
// the lower-case name, apart from the dispatcher's (RepoLockKey) and the
// stats refresh's (StatsLockKey).
func LoopLockKey(name string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace loop " + strings.ToLower(strings.TrimSpace(name))))
	return int64(h.Sum64())
}

// TryLoopLock takes background work name's lock without waiting: ok is
// false, with no error, when another copy (or this one) holds it.
func (db *DB) TryLoopLock(ctx context.Context, name string) (*RepoLock, bool, error) {
	return db.tryLock(ctx, LoopLockKey(name))
}

// TryCheckLock takes the lock of the merge rules check of pull request pr
// in repo without waiting, so one copy at a time checks it and posts the
// result.
func (db *DB) TryCheckLock(ctx context.Context, repo string, pr int) (*RepoLock, bool, error) {
	return db.tryLock(ctx, LoopLockKey("merge check "+strings.ToLower(repo)+"#"+strconv.Itoa(pr)))
}

// Spread is a wait of half to one and a half of d, so copies started
// together don't ask together.
func Spread(d time.Duration) time.Duration {
	return d/2 + rand.N(d)
}

// One leader copy per repository (#3953): every decision for a repository
// (merge checks and what they do: the brake, merges, branch updates) is
// made on the copy that holds its leader lock. A copy keeps the lock once
// it has taken it, and loses it when it stops or can't reach the
// database for claimTTL; work another copy is given for the repository is passed to the
// leader through leader_handoffs.

// TryLeadLock takes repo's leader lock without waiting: ok is false, with no
// error, when another copy (or this one) holds it.
func (db *DB) TryLeadLock(ctx context.Context, repo string) (*RepoLock, bool, error) {
	return db.tryLock(ctx, LoopLockKey("leader "+strings.ToLower(repo)))
}

// HandoffChannel is the channel HandOff notifies, with the repository's
// lower-case name as the payload, so its leader takes the work at once.
const HandoffChannel = "leader_handoff"

// Handoff is work passed to a repository's leader (leader_handoffs): a
// verified webhook delivery (Kind "webhook": Event, Delivery, Body) or a
// merge rules check (Kind "check": PR, FromEvent, Force).
type Handoff struct {
	ID        int64
	Repo      string // owner/name as given (taken by its lower case)
	Kind      string
	Event     string
	Delivery  string
	Body      []byte
	PR        int
	FromEvent bool
	Force     bool
	Tries     int
	Created   time.Time
}

// The kinds of Handoff.
const (
	HandoffWebhook = "webhook"
	HandoffCheck   = "check"
)

// HandOff saves h for its repository's leader, to take from notBefore,
// and notifies HandoffChannel in the same transaction.
func (db *DB) HandOff(ctx context.Context, h Handoff, notBefore time.Time) error {
	key := strings.ToLower(h.Repo)
	if h.Created.IsZero() {
		h.Created = notBefore
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO leader_handoffs
		(repo, name, kind, event, delivery, body, pr, from_event, force, tries, created_at, not_before)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		key, h.Repo, h.Kind, h.Event, h.Delivery, h.Body, h.PR, h.FromEvent, h.Force, h.Tries, h.Created, notBefore); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, HandoffChannel, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TakeHandoffs takes (deletes and returns) at most n handoffs of repos due
// by now, oldest first. Each is taken by one caller only, even when two
// copies ask at once.
func (db *DB) TakeHandoffs(ctx context.Context, repos []string, now time.Time, n int) ([]Handoff, error) {
	if len(repos) == 0 || n <= 0 {
		return nil, nil
	}
	lower := make([]string, len(repos))
	for i, r := range repos {
		lower[i] = strings.ToLower(r)
	}
	rows, err := db.pool.Query(ctx, `DELETE FROM leader_handoffs WHERE id IN (
		SELECT id FROM leader_handoffs WHERE repo = ANY($1) AND not_before <= $2
		ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING id, name, kind, event, delivery, body, pr, from_event, force, tries, created_at`, lower, now, n)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Handoff, error) {
		var h Handoff
		err := row.Scan(&h.ID, &h.Repo, &h.Kind, &h.Event, &h.Delivery, &h.Body, &h.PR, &h.FromEvent, &h.Force, &h.Tries, &h.Created)
		return h, err
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

// HandoffRepos lists at most n repositories (lower case) with a handoff
// due by now that was saved before waiting: work nobody has taken, so
// perhaps no copy leads them now.
func (db *DB) HandoffRepos(ctx context.Context, waiting, now time.Time, n int) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT repo FROM leader_handoffs
		WHERE not_before <= $1 AND created_at < $2 LIMIT $3`, now, waiting, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// DropOldHandoffs deletes handoffs saved before before (at most a batch).
func (db *DB) DropOldHandoffs(ctx context.Context, before time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM leader_handoffs WHERE id IN (
		SELECT id FROM leader_handoffs WHERE created_at < $1 LIMIT 1000)`, before)
	return tag.RowsAffected(), err
}
