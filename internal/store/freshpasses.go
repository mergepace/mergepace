package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxFreshPerRepo bounds the fresh-base rows kept per repository
// (fresh_passes): passes, holds and notes together.
const MaxFreshPerRepo = 200

// ErrFreshFull is TakeFreshPass's answer when repo already keeps
// MaxFreshPerRepo passes that still count: the new one can't be saved, so
// it isn't let through (fail closed) until one expires or merges.
var ErrFreshFull = errors.New("store: too many fresh-base passes in this repository to save another")

// freshPassesLock is the first key of the fresh-base rule's advisory locks
// (the second is the repository's): one copy at a time takes a pass in a
// repository, so two copies never let two pull requests in one folder
// through together.
const freshPassesLock int32 = 0x66727368 // "frsh"

// FreshPass is a pull request the fresh-base rule let through (#3757,
// #3807): the folders it changes (All: every folder) and when.
type FreshPass struct {
	PR   int
	Dirs []string
	All  bool
	At   time.Time
}

// FreshHold is the fresh-base rule's answer for a pull request's head:
// held, with the check's title, why and what it needs, since Since (Moved:
// the base branch moved under it), or only a note that the rule let Head
// through (Held false).
type FreshHold struct {
	PR                int
	Head              string
	Held, Moved       bool
	Title, Why, Needs string
	Since             time.Time
}

// TakeFreshPass lets p.PR in repo through, unless another pull request's
// pass does block it (blocks says whether one does): then it returns the
// oldest such pass and false. Otherwise p is saved as p.PR's pass (a pass
// taken again keeps nothing of the old one) and it returns true. It runs
// in one transaction holding repo's lock, so two server copies never both
// let through two pull requests one blocks. Passes from at or before
// expired, and those of the pull requests in gone (merged), stop counting;
// repo's rows last written at or before kept are deleted. With
// MaxFreshPerRepo rows for repo already, a new pass replaces the oldest
// note, else the oldest hold that isn't a pass (a hold is worked out again
// on the next check); when every row is a pass that still counts, p.PR
// isn't let through unsaved: it returns ErrFreshFull (#4511).
func (db *DB) TakeFreshPass(ctx context.Context, repo string, p FreshPass, expired, kept time.Time, gone []int, blocks func(FreshPass) bool) (FreshPass, bool, error) {
	if repo == "" || p.PR <= 0 {
		return FreshPass{}, false, errors.New("store: a fresh-base pass needs a repository and a pull request")
	}
	key := strings.ToLower(repo)
	var other FreshPass
	taken := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := freshLock(ctx, tx, key, kept); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE fresh_passes SET passed_at = NULL
			WHERE repo_key = $1 AND passed_at IS NOT NULL AND (passed_at <= $2 OR pr = ANY($3))`,
			key, expired.UTC(), int32s(gone)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT pr, dirs, all_dirs, passed_at FROM fresh_passes
			WHERE repo_key = $1 AND passed_at IS NOT NULL AND pr <> $2 ORDER BY passed_at, pr`, key, p.PR)
		if err != nil {
			return err
		}
		passes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FreshPass, error) {
			var f FreshPass
			err := r.Scan(&f.PR, &f.Dirs, &f.All, &f.At)
			return f, err
		})
		if err != nil {
			return err
		}
		for _, f := range passes {
			if blocks(f) {
				other = f
				return nil // the cleanup above is kept
			}
		}
		if ok, err := freshRoom(ctx, tx, key, p.PR, true); err != nil {
			return err
		} else if !ok {
			return ErrFreshFull
		}
		taken = true
		dirs := p.Dirs
		if dirs == nil {
			dirs = []string{}
		}
		_, err = tx.Exec(ctx, `INSERT INTO fresh_passes (repo_key, pr, passed_at, dirs, all_dirs, noted_at)
			VALUES ($1, $2, $3, $4, $5, $3)
			ON CONFLICT (repo_key, pr) DO UPDATE SET passed_at = EXCLUDED.passed_at,
				dirs = EXCLUDED.dirs, all_dirs = EXCLUDED.all_dirs, noted_at = EXCLUDED.noted_at`,
			key, p.PR, p.At.UTC(), dirs, p.All)
		return err
	})
	if err != nil {
		return FreshPass{}, false, err
	}
	return other, taken, nil
}

// DropFreshPass ends pr's pass in repo when it was taken at or before upTo
// (#1804): the pull request was closed without merging, got a new commit
// at upTo, or is no longer allowed to merge. A pass taken after upTo (on
// the new commit, or after a reopen) is kept. ended says whether a pass
// ended; then waiting is the other pull requests of repo held for something other than a moved
// base branch (they may wait for pr), at most MaxFreshPerRepo, lowest
// first, so each is checked again once. A pass
// is never taken here, so it needs no lock: a copy taking one at the same
// moment sees pr's pass or not, and either only holds more.
func (db *DB) DropFreshPass(ctx context.Context, repo string, pr int, upTo time.Time) (ended bool, waiting []int, err error) {
	if repo == "" || pr <= 0 {
		return false, nil, errors.New("store: ending a fresh-base pass needs a repository and a pull request")
	}
	key := strings.ToLower(repo)
	tag, err := db.pool.Exec(ctx, `UPDATE fresh_passes SET passed_at = NULL
		WHERE repo_key = $1 AND pr = $2 AND passed_at IS NOT NULL AND passed_at <= $3`, key, pr, upTo.UTC())
	if err != nil || tag.RowsAffected() == 0 {
		return false, nil, err
	}
	rows, err := db.pool.Query(ctx, `SELECT pr FROM fresh_passes
		WHERE repo_key = $1 AND pr <> $2 AND held AND NOT moved ORDER BY pr LIMIT $3`, key, pr, MaxFreshPerRepo)
	if err != nil {
		return true, nil, err
	}
	waiting, err = pgx.CollectRows(rows, pgx.RowTo[int])
	return true, waiting, err
}

// NoteFreshHold saves h as the fresh-base answer for h.PR in repo at now,
// and returns since when h.Head has been held with h.Title: the saved
// Since when the same head was held with the same title already (by any
// copy), else now. A note (h.Held false) clears any hold. Rows last
// of repo written at or before kept are deleted. With MaxFreshPerRepo rows
// for repo already, a new one replaces a note; when every row is a pass or
// a hold it isn't saved (since is then now).
func (db *DB) NoteFreshHold(ctx context.Context, repo string, h FreshHold, now, kept time.Time) (time.Time, error) {
	if repo == "" || h.PR <= 0 || h.Head == "" {
		return time.Time{}, errors.New("store: a fresh-base hold needs a repository, a pull request and a head")
	}
	key := strings.ToLower(repo)
	since := now
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := freshLock(ctx, tx, key, kept); err != nil {
			return err
		}
		if ok, err := freshRoom(ctx, tx, key, h.PR, false); err != nil || !ok {
			return err
		}
		if !h.Held {
			h.Moved, h.Title, h.Why, h.Needs = false, "", "", ""
		}
		var held *time.Time
		if h.Held {
			held = &since
		}
		return tx.QueryRow(ctx, `INSERT INTO fresh_passes AS f (repo_key, pr, head, held, moved, title, why, needs, held_since, noted_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (repo_key, pr) DO UPDATE SET head = EXCLUDED.head, held = EXCLUDED.held,
				moved = EXCLUDED.moved, title = EXCLUDED.title, why = EXCLUDED.why, needs = EXCLUDED.needs,
				held_since = CASE WHEN EXCLUDED.held AND f.held AND f.head = EXCLUDED.head AND f.title = EXCLUDED.title
					THEN f.held_since ELSE EXCLUDED.held_since END,
				noted_at = EXCLUDED.noted_at
			RETURNING coalesce(held_since, $10)`,
			key, h.PR, h.Head, h.Held, h.Moved, h.Title, h.Why, h.Needs, held, now.UTC()).Scan(&since)
	})
	if err != nil {
		return time.Time{}, err
	}
	return since, nil
}

// FreshHold is the fresh-base answer saved for pr in repo (NoteFreshHold),
// if one is: held, or a note that its Head was let through.
func (db *DB) FreshHold(ctx context.Context, repo string, pr int) (FreshHold, bool, error) {
	h := FreshHold{PR: pr}
	var since *time.Time
	err := db.pool.QueryRow(ctx, `SELECT head, held, moved, title, why, needs, held_since FROM fresh_passes
		WHERE repo_key = $1 AND pr = $2 AND head <> ''`, strings.ToLower(repo), pr).
		Scan(&h.Head, &h.Held, &h.Moved, &h.Title, &h.Why, &h.Needs, &since)
	if errors.Is(err, pgx.ErrNoRows) {
		return FreshHold{}, false, nil
	}
	if err != nil {
		return FreshHold{}, false, err
	}
	if since != nil {
		h.Since = *since
	}
	return h, true, nil
}

// freshLock takes repo key's fresh-base lock for the transaction and
// deletes repo key's rows last written at or before kept: only the rows
// that lock covers, so two copies cleaning up never wait on each other's
// rows (#4511). Another repository's old rows go on its next write (at
// most MaxFreshPerRepo each).
func freshLock(ctx context.Context, tx pgx.Tx, key string, kept time.Time) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, freshPassesLock, repoLockKey(key)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM fresh_passes WHERE repo_key = $1 AND noted_at <= $2`, key, kept.UTC())
	return err
}

// freshRoom says whether pr's row fits in repo key's rows: it has one
// already, or there are fewer than MaxFreshPerRepo, or one was deleted to
// make room: the oldest that is only a note (no pass, no hold), or, for a
// pass (holds), the oldest hold that isn't a pass when there's no note.
// A pass that still counts is never deleted. The lock is held.
func freshRoom(ctx context.Context, tx pgx.Tx, key string, pr int, holds bool) (bool, error) {
	var have bool
	var n int
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM fresh_passes WHERE repo_key = $1 AND pr = $2),
		(SELECT count(*) FROM fresh_passes WHERE repo_key = $1)`, key, pr).Scan(&have, &n); err != nil {
		return false, err
	}
	if have || n < MaxFreshPerRepo {
		return true, nil
	}
	tag, err := tx.Exec(ctx, `DELETE FROM fresh_passes WHERE ctid = (SELECT ctid FROM fresh_passes
		WHERE repo_key = $1 AND passed_at IS NULL AND (NOT held OR $2) ORDER BY held, noted_at LIMIT 1)`, key, holds)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// int32s is prs as PostgreSQL integers.
func int32s(prs []int) []int32 {
	out := make([]int32, 0, len(prs))
	for _, p := range prs {
		out = append(out, int32(p))
	}
	return out
}

// nextToMergeLock is the first key of the "next to merge" slot's advisory
// locks (the second is the repository's): one copy at a time works out a
// repository's slot, so two copies never give it to two pull requests.
const nextToMergeLock int32 = 0x6e78746d // "nxtm"

// NextToMerge is a repository's "next to merge" slot (#5117): among
// approved pull requests behind their base branch, the one brought up to
// date now. PR took it at Since on Head; Progress is its last progress (an
// event about it), never before Since.
type NextToMerge struct {
	PR              int
	Head            string
	Since, Progress time.Time
}

// NextToMerge is repo's saved slot, if a pull request holds it.
func (db *DB) NextToMerge(ctx context.Context, repo string) (NextToMerge, bool, error) {
	var n NextToMerge
	err := db.pool.QueryRow(ctx, `SELECT pr, head, taken_at, progress_at FROM next_to_merge WHERE repo_key = $1`,
		strings.ToLower(repo)).Scan(&n.PR, &n.Head, &n.Since, &n.Progress)
	if errors.Is(err, pgx.ErrNoRows) {
		return NextToMerge{}, false, nil
	}
	if err != nil {
		return NextToMerge{}, false, err
	}
	return n, true, nil
}

// TakeNextToMerge works repo's slot out: pick is given the saved slot (held
// false: none) and answers the slot to keep (keep false: nobody holds it),
// which is saved and returned. It runs in one transaction holding repo's
// lock, so two server copies working it out at once see each other's
// answer and never give the slot to two pull requests. A kept slot needs a
// pull request; its Progress is never before its Since.
func (db *DB) TakeNextToMerge(ctx context.Context, repo string, pick func(cur NextToMerge, held bool) (NextToMerge, bool)) (NextToMerge, bool, error) {
	if repo == "" {
		return NextToMerge{}, false, errors.New("store: a next-to-merge slot needs a repository")
	}
	key := strings.ToLower(repo)
	var next NextToMerge
	keep := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, nextToMergeLock, repoLockKey(key)); err != nil {
			return err
		}
		var cur NextToMerge
		held := true
		err := tx.QueryRow(ctx, `SELECT pr, head, taken_at, progress_at FROM next_to_merge WHERE repo_key = $1`, key).
			Scan(&cur.PR, &cur.Head, &cur.Since, &cur.Progress)
		if errors.Is(err, pgx.ErrNoRows) {
			cur, held = NextToMerge{}, false
		} else if err != nil {
			return err
		}
		next, keep = pick(cur, held)
		if keep && next.PR <= 0 {
			return errors.New("store: a next-to-merge slot needs a pull request")
		}
		if !keep {
			next = NextToMerge{}
			_, err := tx.Exec(ctx, `DELETE FROM next_to_merge WHERE repo_key = $1`, key)
			return err
		}
		if next.Progress.Before(next.Since) {
			next.Progress = next.Since
		}
		next.Since, next.Progress = next.Since.UTC(), next.Progress.UTC()
		_, err = tx.Exec(ctx, `INSERT INTO next_to_merge (repo_key, pr, head, taken_at, progress_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (repo_key) DO UPDATE SET pr = EXCLUDED.pr, head = EXCLUDED.head,
				taken_at = EXCLUDED.taken_at, progress_at = EXCLUDED.progress_at`,
			key, next.PR, next.Head, next.Since, next.Progress)
		return err
	})
	if err != nil {
		return NextToMerge{}, false, err
	}
	return next, keep, nil
}
