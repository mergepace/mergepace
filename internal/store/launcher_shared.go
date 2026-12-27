package store

// Shared launchers (#806; docs/design/workspace/README.md, "Moving today's
// data across", step 3): a project's launcher became one launcher shared by
// the repositories the project held (launcher.LevelShared; which ones in
// launcher_repos, migration 0213). It stays one record, so its secret is
// stored once and never opened to be copied.

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

// ErrNotSharedHere is RemoveSharedLauncher's refusal when the launcher
// isn't one shared with the repository.
var ErrNotSharedHere = errors.New("this connection isn't shared with this repository, so it can't be removed from it here. Reload Agents to see the connections that serve it")

// RemoveSharedLauncher removes the shared launcher id from the repository
// r (named by its code host and ID): it no longer serves r, and r's "Pause
// here" of it goes too. The other repositories it is shared with keep it
// as it is; once no repository is left, the launcher is removed, with its
// secret. last reports that. It refuses with ErrNotSharedHere when id
// isn't shared with r, and with ErrLauncherLevelsUnknown while r's ID
// can't be read, so nothing is removed from the wrong repository.
func (db *DB) RemoveSharedLauncher(ctx context.Context, r LauncherRepo, id string) (last bool, err error) {
	if r.Host == "" || r.RepoID == "" || r.RepoID == launcher.RepoIDGone {
		return false, ErrLauncherLevelsUnknown
	}
	queued := false
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		queued = false
		// The launcher's row first, so two removals of its last two
		// repositories never both leave it behind.
		var kind string
		err := tx.QueryRow(ctx, `SELECT level_kind FROM launchers WHERE id = $1 FOR UPDATE`, id).Scan(&kind)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && kind != launcher.LevelShared) {
			return ErrNotSharedHere
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM launcher_repos WHERE launcher_id = $1 AND host = $2 AND repo_id = $3`, id, r.Host, r.RepoID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotSharedHere
		}
		if _, err := tx.Exec(ctx, `DELETE FROM launcher_paused_here WHERE launcher_id = $1 AND repo_key = $2`, id, RepoKey(r.Host, r.RepoID)); err != nil {
			return err
		}
		dropped, err := dropEmptySharedLock(ctx, tx, r)
		if err != nil {
			return err
		}
		queued = queued || dropped
		var left bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM launcher_repos WHERE launcher_id = $1)`, id).Scan(&left); err != nil {
			return err
		}
		if left {
			return nil
		}
		// Its secret (the connection bound to it) goes with it.
		if _, err := tx.Exec(ctx, `DELETE FROM launchers WHERE id = $1`, id); err != nil {
			return err
		}
		last = true
		return nil
	})
	if err == nil && queued {
		db.rechecksQueued()
	}
	return last, err
}

// dropEmptySharedLock deletes the lock on r's shared launchers (its own
// "launchers" row, see sharedLauncherLock) once no launcher is shared with
// r any more, so the lock doesn't outlive what it was on and r's own
// launchers work. r is queued for a recheck when a lock went (reported).
func dropEmptySharedLock(ctx context.Context, tx pgx.Tx, r LauncherRepo) (bool, error) {
	key := RepoKey(r.Host, r.RepoID)
	tag, err := tx.Exec(ctx, `DELETE FROM level_settings WHERE level_kind = 'repo' AND level_key = $1 AND setting = $2
		AND NOT EXISTS (SELECT 1 FROM launcher_repos WHERE host = $3 AND repo_id = $4)`, key, LaunchersSetting, r.Host, r.RepoID)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return false, err
	}
	return true, queueRecheck(ctx, tx, levels.Repo, key, r.Name, v)
}

// sharedRepo is one repository a shared launcher serves (launcher_repos).
type sharedRepo struct{ host, repoID, name string }

// sharedReposOf is the repositories the shared launcher id serves.
func sharedReposOf(ctx context.Context, tx pgx.Tx, id string) ([]sharedRepo, error) {
	rows, err := tx.Query(ctx, `SELECT host, repo_id, repo_name FROM launcher_repos WHERE launcher_id = $1 ORDER BY host, repo_id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (sharedRepo, error) {
		var r sharedRepo
		err := row.Scan(&r.host, &r.repoID, &r.name)
		return r, err
	})
}

// shareWith makes the launcher id serve repos too.
func shareWith(ctx context.Context, tx pgx.Tx, id string, repos []sharedRepo) error {
	for _, r := range repos {
		if _, err := tx.Exec(ctx, `INSERT INTO launcher_repos (launcher_id, host, repo_id, repo_name) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, id, r.host, r.repoID, r.name); err != nil {
			return err
		}
	}
	return nil
}
