package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Whether each repository is private, saved from every read of the code
// host and every webhook that says it (#1756), so what a page says about
// it ("Who gets it?": how many of a workspace's repositories are public)
// is the same after a restart and on every server copy. It is for pages
// only: every check that decides who gets a private file or a rule asks
// the code host as before, and never reads these rows.

// visibilityRefresh is how old a saved answer gets before the same answer
// is written again with its new time: an answer that didn't change isn't
// written each time it is learned, and an older answer of another copy
// still can't replace it for long.
const visibilityRefresh = time.Hour

// maxVisibilityRepos bounds the names one SavedPrivate call reads.
const maxVisibilityRepos = 10000

// SaveRepoVisibility keeps whether repo is private, learned at at. An
// answer learned before the saved one never replaces it, and the same
// answer is written again only once the saved one is visibilityRefresh
// old.
func (db *DB) SaveRepoVisibility(ctx context.Context, repo string, private bool, at time.Time) error {
	key := strings.ToLower(repo)
	if o, n, ok := strings.Cut(key, "/"); !ok || o == "" || n == "" || len(key) > 201 || at.IsZero() {
		return errors.New("store: a repository's visibility needs its owner/name and when it was learned")
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO repo_visibility (repo, private, at) VALUES ($1, $2, $3)
		ON CONFLICT (repo) DO UPDATE SET private = EXCLUDED.private, at = EXCLUDED.at
		WHERE repo_visibility.at < EXCLUDED.at
			AND (repo_visibility.private <> EXCLUDED.private OR repo_visibility.at <= EXCLUDED.at - make_interval(secs => $4))`,
		key, private, at, visibilityRefresh.Seconds())
	return err
}

// RepoVisibility is a saved answer: whether the repository is private, and
// when that was learned.
type RepoVisibility struct {
	Private bool
	At      time.Time
}

// SavedPrivate is, of repos, the saved answers (lower-case name → answer),
// read in one query. A repository with no saved answer isn't in it. At
// most 10,000 names are read.
func (db *DB) SavedPrivate(ctx context.Context, repos []string) (map[string]RepoVisibility, error) {
	keys := make([]string, 0, min(len(repos), maxVisibilityRepos))
	for _, r := range repos {
		if len(keys) == maxVisibilityRepos {
			break
		}
		keys = append(keys, strings.ToLower(r))
	}
	out := make(map[string]RepoVisibility, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT repo, private, at FROM repo_visibility WHERE repo = ANY($1::text[])`, keys)
	if err != nil {
		return nil, err
	}
	var repo string
	var v RepoVisibility
	_, err = pgx.ForEachRow(rows, []any{&repo, &v.Private, &v.At}, func() error {
		out[repo] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ForgetRepoVisibility deletes the saved answers of repos: deleted from
// the code host, or the app removed from them.
func (db *DB) ForgetRepoVisibility(ctx context.Context, repos []string) error {
	keys := make([]string, 0, len(repos))
	for _, r := range repos {
		keys = append(keys, strings.ToLower(r))
	}
	if len(keys) == 0 {
		return nil
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM repo_visibility WHERE repo = ANY($1::text[])`, keys)
	return err
}

// moveRepoVisibility moves a renamed repository's saved answer from the
// old names (lower case) to newName. Of the rows under those names and
// the new one, the newest answer stays, under the new name: a row under
// the new name is either this repository's, saved after the rename, or
// was another repository's that had the name before (and moved with it).
// A rename that only changes case (oldNames lists no name then) keeps the
// row as it is.
func moveRepoVisibility(ctx context.Context, tx pgx.Tx, oldNames []string, newName string) (int64, error) {
	if len(oldNames) == 0 {
		return 0, nil
	}
	var newest string
	err := tx.QueryRow(ctx, `SELECT repo FROM repo_visibility WHERE repo = ANY($1::text[]) OR repo = lower($2)
		ORDER BY at DESC, repo = lower($2) DESC, repo LIMIT 1`, oldNames, newName).Scan(&newest)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM repo_visibility WHERE (repo = lower($2) OR repo = ANY($1::text[])) AND repo <> $3`,
		oldNames, newName, newest); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE repo_visibility SET repo = lower($2) WHERE repo = $1 AND repo <> lower($2)`, newest, newName)
	return tag.RowsAffected(), err
}
