package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each repository's merged pull requests and the files each changed
// (#6195), newest MergedKeep kept: the newest MergedRecent for the
// co-change list behind suggested files (pathsuggest.CoChanged), all of
// them for the tasks each kind of work called (BuilderKindResults, #1737).
// Saved on each merge Mergepace sees, so a restart or another server copy
// never reads them from the code host again.

// MergedKeep is how many merges are kept per repository (the newest):
// enough for stats.BuilderKindEnough tasks on each side of a kind that one
// merge in 30 calls, in a repository merging 20 a day over the 90 days
// counted (1800 merges). A merge keeps its file names only, about 1 kB, so
// a repository's rows stay near 2 MB.
const MergedKeep = 2000

// MergedRecent is how many of the newest merges MergedFiles lists, for the
// co-change list.
const MergedRecent = 200

// MaxMergedFiles bounds the files kept for one merge (the code host lists
// at most 3000 files for a pull request).
const MaxMergedFiles = 3000

// MergedPull is one saved merge: the pull request's number, when it
// merged and the files it changed.
type MergedPull struct {
	Number   int
	MergedAt time.Time
	Files    []string
}

// SaveMergedFiles keeps the files pull request pull of repo changed, merged
// at mergedAt. A merge already saved stays as it is (saved once), and the
// repository's merges past the newest MergedKeep are deleted.
func (db *DB) SaveMergedFiles(ctx context.Context, repo string, pull int, mergedAt time.Time, files []string) error {
	if repo == "" || pull <= 0 || mergedAt.IsZero() {
		return errors.New("store: a saved merge needs its repository, pull request number and merge time")
	}
	if len(files) > MaxMergedFiles {
		return errors.New("store: too many files to keep for one merge")
	}
	if files == nil {
		files = []string{}
	}
	key := strings.ToLower(repo)
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO merged_pull_files (repo_key, pull, merged_at, files) VALUES ($1, $2, $3, $4)
			ON CONFLICT (repo_key, pull) DO NOTHING`, key, pull, mergedAt, files)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM merged_pull_files WHERE repo_key = $1 AND (merged_at, pull) <= (
			SELECT merged_at, pull FROM merged_pull_files WHERE repo_key = $1
			ORDER BY merged_at DESC, pull DESC OFFSET $2 LIMIT 1)`, key, MergedKeep)
		return err
	})
}

// HasMergedFiles says whether pull request pull of repo's merge is saved.
func (db *DB) HasMergedFiles(ctx context.Context, repo string, pull int) (bool, error) {
	var has bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM merged_pull_files WHERE repo_key = $1 AND pull = $2)`,
		strings.ToLower(repo), pull).Scan(&has)
	return has, err
}

// WouldKeepMerged says whether a merge of pull request pull at mergedAt
// would stay saved: false when repo already holds MergedKeep newer merges
// (the trim would delete it again). Fewer than MergedKeep saved: true.
func (db *DB) WouldKeepMerged(ctx context.Context, repo string, pull int, mergedAt time.Time) (bool, error) {
	var keep bool
	err := db.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM (
			SELECT merged_at, pull FROM merged_pull_files WHERE repo_key = $1
			ORDER BY merged_at DESC, pull DESC OFFSET $4 LIMIT 1) last
		WHERE (last.merged_at, last.pull) >= ($3, $2))`,
		strings.ToLower(repo), pull, mergedAt, MergedKeep-1).Scan(&keep)
	return keep, err
}

// MergedFiles is repo's newest saved merges, newest first (at most
// MergedRecent).
func (db *DB) MergedFiles(ctx context.Context, repo string) ([]MergedPull, error) {
	rows, err := db.pool.Query(ctx, `SELECT pull, merged_at, files FROM merged_pull_files WHERE repo_key = $1
		ORDER BY merged_at DESC, pull DESC LIMIT $2`, strings.ToLower(repo), MergedRecent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MergedPull
	for rows.Next() {
		var m MergedPull
		if err := rows.Scan(&m.Number, &m.MergedAt, &m.Files); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
