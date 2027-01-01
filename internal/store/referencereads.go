package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Must-read skills and documents (docs/design/mustread/README.md, "One
// version for one task", "What counts as received" and "Data"): the
// versions of a reference still used by an open claim or pull request
// (reference_versions, reference_version_uses), and what each run received
// (reference_reads). Both go with the organization's data when it is
// deleted (orgDeleteStages).

// MaxReferenceVersions is the most versions of one reference kept for the
// claims and pull requests that use them.
const MaxReferenceVersions = 3

// ReferenceReadsKeep is how long a saved read is kept: as long as the
// history of claims (90 days).
const ReferenceReadsKeep = 90 * 24 * time.Hour

// The ways a run receives a reference (ReferenceReceipt.How).
const (
	// ReadByCall: get_reference answered with the whole text.
	ReadByCall = "read"
	// ReadInPlace: a worker put the skill in place before the agent started.
	ReadInPlace = "in_place"
)

// VersionUse is one version of a reference a claim or pull request uses,
// with the text it is served.
type VersionUse struct {
	ReferenceID int64
	Version     string
	Text        string
}

// VersionMove is a use moved to a newer version because its reference
// already kept MaxReferenceVersions: the claim or pull request (UsedBy) of
// repo now gets To instead of From.
type VersionMove struct {
	Repo        string
	UsedBy      string
	ReferenceID int64
	From, To    string
}

// KeepReferenceVersions saves that usedBy (a claim's or a pull request's
// key, as the caller names it) of repo uses each version in uses, keeping
// its text while any use holds it. One claim uses one version of each
// reference: a later use of another version of the same reference replaces
// the earlier one. Past MaxReferenceVersions of a reference, the oldest
// version (the one least recently used) goes, and its uses move to the
// version just kept; the moves are returned, so the caller can say so.
func (db *DB) KeepReferenceVersions(ctx context.Context, repo, usedBy string, uses []VersionUse, now time.Time) ([]VersionMove, error) {
	repo = strings.ToLower(repo)
	if repo == "" || usedBy == "" {
		return nil, errors.New("store: a kept version needs its repository and who uses it")
	}
	var moves []VersionMove
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		moves = nil
		for _, u := range uses {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referenceLock+`)`, u.ReferenceID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO reference_versions (reference_id, version, text, size, added_at, last_used)
				VALUES ($1, $2, $3, $4, $5, $5)
				ON CONFLICT (reference_id, version) DO UPDATE SET last_used = EXCLUDED.last_used`,
				u.ReferenceID, u.Version, u.Text, len(u.Text), now.UTC()); err != nil {
				return err
			}
			// A new use joins the open pull request its task's other uses
			// already name (NoteReferencePull).
			if _, err := tx.Exec(ctx, `INSERT INTO reference_version_uses (repo, used_by, reference_id, version, since, pull)
				VALUES ($1, $2, $3, $4, $5, COALESCE((SELECT max(pull) FROM reference_version_uses WHERE repo = $1 AND used_by = $2), 0))
				ON CONFLICT (repo, used_by, reference_id) DO UPDATE SET version = EXCLUDED.version, since = EXCLUDED.since
				WHERE reference_version_uses.version <> EXCLUDED.version`,
				repo, usedBy, u.ReferenceID, u.Version, now.UTC()); err != nil {
				return err
			}
			moved, err := capVersions(ctx, tx, u.ReferenceID, u.Version)
			if err != nil {
				return err
			}
			moves = append(moves, moved...)
		}
		return dropUnusedVersions(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	return moves, nil
}

// capVersions keeps at most MaxReferenceVersions versions of reference id:
// the uses of the least recently used ones move to newest, and those
// versions go.
func capVersions(ctx context.Context, tx pgx.Tx, id int64, newest string) ([]VersionMove, error) {
	rows, err := tx.Query(ctx, `SELECT version FROM reference_versions WHERE reference_id = $1 AND version <> $2
		ORDER BY last_used DESC, added_at DESC, version OFFSET $3`, id, newest, MaxReferenceVersions-1)
	if err != nil {
		return nil, err
	}
	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(old) == 0 {
		return nil, err
	}
	rows, err = tx.Query(ctx, `UPDATE reference_version_uses u SET version = $2
		FROM (SELECT repo, used_by, version FROM reference_version_uses WHERE reference_id = $1 AND version = ANY($3)) o
		WHERE u.reference_id = $1 AND u.repo = o.repo AND u.used_by = o.used_by
		RETURNING u.repo, u.used_by, o.version`, id, newest, old)
	if err != nil {
		return nil, err
	}
	moves, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (VersionMove, error) {
		m := VersionMove{ReferenceID: id, To: newest}
		err := r.Scan(&m.Repo, &m.UsedBy, &m.From)
		return m, err
	})
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM reference_versions WHERE reference_id = $1 AND version = ANY($2)`, id, old)
	return moves, err
}

// dropUnusedVersions deletes the kept versions no claim or pull request
// uses any more.
func dropUnusedVersions(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `DELETE FROM reference_versions v WHERE NOT EXISTS (
		SELECT 1 FROM reference_version_uses u WHERE u.reference_id = v.reference_id AND u.version = v.version)`)
	return err
}

// NoteReferencePull saves that pull request pr of repo is open for the
// tasks whose kept versions are saved under usedBy (the keys its branch
// and its description name), so a task closed meanwhile keeps them
// (EndTaskReferenceUses) until pr merges or closes (EndPullReferenceUses).
// A key pr no longer names lets go of it. Uses not kept yet are left
// alone: a later keep joins pr (KeepReferenceVersions).
func (db *DB) NoteReferencePull(ctx context.Context, repo string, pr int, usedBy []string) error {
	if pr <= 0 {
		return errors.New("store: a pull request that uses kept versions needs its number")
	}
	repo = strings.ToLower(repo)
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE reference_version_uses SET pull = 0
			WHERE repo = $1 AND pull = $2 AND NOT used_by = ANY($3)`, repo, pr, nonNil(usedBy)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE reference_version_uses SET pull = $2
			WHERE repo = $1 AND used_by = ANY($3) AND pull <> $2`, repo, pr, nonNil(usedBy))
		return err
	})
}

// EndPullReferenceUses ends the uses pull request pr of repo was the work
// of, as it merged or closed: those saved under usedBy (the keys its
// branch and its description name) and those NoteReferencePull tied to
// pr, and deletes the versions nothing uses any more. A pull request
// reopened after it gets the versions pinned then.
func (db *DB) EndPullReferenceUses(ctx context.Context, repo string, pr int, usedBy []string) error {
	return db.endReferenceUses(ctx, `repo = $1 AND (used_by = ANY($2) OR ($3 > 0 AND pull = $3))`,
		strings.ToLower(repo), nonNil(usedBy), pr)
}

// EndTaskReferenceUses ends the uses saved under usedBy in repo as its
// task closed, and deletes the versions nothing uses any more. A use
// whose pull request is open (NoteReferencePull) is kept: its reviewers
// still read that version, and its merge or close ends it.
func (db *DB) EndTaskReferenceUses(ctx context.Context, repo, usedBy string) error {
	return db.endReferenceUses(ctx, `repo = $1 AND used_by = $2 AND pull = 0`, strings.ToLower(repo), usedBy)
}

// endReferenceUses deletes the uses where picks (with args), then the
// versions no use holds any more.
func (db *DB) endReferenceUses(ctx context.Context, where string, args ...any) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM reference_version_uses WHERE `+where, args...)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return dropUnusedVersions(ctx, tx)
	})
}

// UsedReferenceVersions are the versions usedBy of repo uses, by
// reference ID.
func (db *DB) UsedReferenceVersions(ctx context.Context, repo, usedBy string) (map[int64]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT reference_id, version FROM reference_version_uses WHERE repo = $1 AND used_by = $2`,
		strings.ToLower(repo), usedBy)
	if err != nil {
		return nil, err
	}
	out := map[int64]string{}
	var id int64
	var v string
	_, err = pgx.ForEachRow(rows, []any{&id, &v}, func() error {
		out[id] = v
		return nil
	})
	return out, err
}

// ReferenceVersionText is the kept text of reference id at version; ok is
// false when it isn't kept.
func (db *DB) ReferenceVersionText(ctx context.Context, id int64, version string) (text string, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT text FROM reference_versions WHERE reference_id = $1 AND version = $2`, id, version).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return text, err == nil, err
}

// ReferenceReceipt is one saved receipt: run (a claim or a start, as the
// caller names it) of Repo received reference ReferenceID at Version, How
// (ReadByCall or ReadInPlace), At.
type ReferenceReceipt struct {
	Repo        string
	Run         string
	ReferenceID int64
	Version     string
	How         string
	At          time.Time
}

// SaveReferenceReceipt saves r once for each run and version: a later read of
// the same version by the same run keeps the first one.
func (db *DB) SaveReferenceReceipt(ctx context.Context, r ReferenceReceipt) error {
	if r.Repo == "" || r.Run == "" || r.Version == "" {
		return errors.New("store: a read needs its repository, its run and the version read")
	}
	if r.How != ReadInPlace {
		r.How = ReadByCall
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO reference_reads (repo, run, reference_id, version, how, at)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`,
		strings.ToLower(r.Repo), r.Run, r.ReferenceID, r.Version, r.How, r.At.UTC())
	return err
}

// ReferenceReceipts are the receipts run of repo has, oldest first.
func (db *DB) ReferenceReceipts(ctx context.Context, repo, run string) ([]ReferenceReceipt, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, run, reference_id, version, how, at FROM reference_reads
		WHERE repo = $1 AND run = $2 ORDER BY at, reference_id, version`, strings.ToLower(repo), run)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReferenceReceipt, error) {
		var r ReferenceReceipt
		err := row.Scan(&r.Repo, &r.Run, &r.ReferenceID, &r.Version, &r.How, &r.At)
		r.At = r.At.UTC()
		return r, err
	})
}

// ReferenceUse is what the saved receipts say of one repository since a
// time: how many runs received anything (Runs), and how many received each
// reference (Sent, by reference ID).
type ReferenceUse struct {
	Runs int
	Sent map[int64]int
}

// ReferenceUses is, for the Knowledge pages, the use of each of repos since
// since, by repository (lower case), in one query. A repository with no
// receipt in that time has no entry: that is "not known", never a use of 0.
func (db *DB) ReferenceUses(ctx context.Context, repos []string, since time.Time) (map[string]ReferenceUse, error) {
	low := make([]string, 0, len(repos))
	for _, r := range repos {
		low = append(low, strings.ToLower(r))
	}
	// The rows with no reference ID are each repository's runs of all.
	rows, err := db.pool.Query(ctx, `SELECT repo, reference_id, count(DISTINCT run) FROM reference_reads
		WHERE repo = ANY($1) AND at >= $2 GROUP BY GROUPING SETS ((repo, reference_id), (repo))`, nonNil(low), since.UTC())
	if err != nil {
		return nil, err
	}
	out := map[string]ReferenceUse{}
	var repo string
	var id *int64
	var n int
	_, err = pgx.ForEachRow(rows, []any{&repo, &id, &n}, func() error {
		u := out[repo]
		if id == nil {
			u.Runs = n
		} else {
			if u.Sent == nil {
				u.Sent = map[int64]int{}
			}
			u.Sent[*id] = n
		}
		out[repo] = u
		return nil
	})
	return out, err
}

// DeleteOldReferenceReceipts deletes the receipts saved before before, and
// returns how many went.
func (db *DB) DeleteOldReferenceReceipts(ctx context.Context, before time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM reference_reads WHERE at < $1`, before.UTC())
	return tag.RowsAffected(), err // a failed delete's tag counts 0
}
