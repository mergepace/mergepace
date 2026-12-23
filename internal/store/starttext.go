package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// maxStartTextVersion bounds a saved role_text_version: start_info's are 12
// hex digits, so anything longer isn't one of them and isn't saved.
const maxStartTextVersion = 64

// SaveStartText saves version, the role_text_version start_info answered
// repo's start startID with (#549), unless the start already has one: the
// first version saved is kept, so a run that asks again after its text
// changed still shows what it started with. Only the version is saved,
// never the text. An empty or overlong version, or a start that doesn't
// exist, saves nothing and is no error.
func (db *DB) SaveStartText(ctx context.Context, repo, startID, version string) error {
	if version == "" || len(version) > maxStartTextVersion {
		return nil
	}
	_, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET role_text_version = $3
		WHERE lower(repo) = lower($1) AND id = $2 AND role_text_version = ''`, repo, startID, version)
	return err
}

// StartTextVersion is the role_text_version saved for repo's start startID
// ("" when its run never asked start_info, or asked before versions were
// saved), and whether there is such a start.
func (db *DB) StartTextVersion(ctx context.Context, repo, startID string) (string, bool, error) {
	var v string
	err := db.pool.QueryRow(ctx, `SELECT role_text_version FROM launcher_starts
		WHERE lower(repo) = lower($1) AND id = $2`, repo, startID).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}
