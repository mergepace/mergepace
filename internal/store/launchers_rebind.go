package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

// LauncherRebind is what RebindLauncher gives a launcher: the code host
// and ID of the repository at its name now and, when Sealed is set, a new
// sealed secret (sealed under the launcher's ID, SealLauncherSecret). By
// and At are who gave it and when, recorded with a new secret.
type LauncherRebind struct {
	Host   string
	RepoID string
	Sealed []byte
	By     string
	At     time.Time
}

// RebindLauncher moves repo's own launcher id, saved for an earlier
// repository of the same name (#56: launcher.ErrReplaced), onto the
// repository at that name now: its host, ID and level key become to's,
// and its secret to.Sealed when that is set. A person asks for it (the
// Agents page's "Use for this repository"); it is never done on its own. It
// changes the launcher only while it still records from's host and ID
// (and, with a new secret, still has from's sealed secret), so a launcher
// removed, moved or changed meanwhile is left as it is and ok is false.
// It changes nothing else: roles, tier, account, pause and broken mark
// stay as they are.
func (db *DB) RebindLauncher(ctx context.Context, repo, id string, from launcher.Launcher, to LauncherRebind) (ok bool, err error) {
	switch {
	case from.Shared():
		return false, errors.New("only a repository's own launcher can be moved to the repository at its name")
	case to.Host == "" || to.RepoID == "" || to.RepoID == launcher.RepoIDGone:
		return false, errors.New("the repository's code host and ID are needed")
	case len(to.Host) > launcher.MaxRepoID || len(to.RepoID) > launcher.MaxRepoID ||
		strings.ContainsFunc(to.Host+to.RepoID, func(r rune) bool { return r <= ' ' || r == '/' || r == 0x7f }):
		return false, fmt.Errorf("the code host and the repository ID must be at most %d characters, without spaces, slashes or control characters", launcher.MaxRepoID)
	case strings.ContainsFunc(to.By, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return false, errors.New("the login has control characters")
	case from.Host == to.Host && from.RepoID == to.RepoID:
		return false, nil // already this repository's: nothing to move
	}
	if to.Sealed != nil {
		if err := secret.CheckSealed(to.Sealed); err != nil {
			return false, err
		}
	}
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE launchers SET host = $5, repo_id = $6, level_key = $7
			WHERE lower(repo) = lower($1) AND id = $2 AND level_kind = 'repo' AND host = $3 AND repo_id = $4`,
			repo, id, from.Host, from.RepoID, to.Host, to.RepoID, RepoKey(to.Host, to.RepoID))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errLauncherMoved
		}
		if to.Sealed == nil {
			return nil
		}
		set := jsonMap(map[string]SecretSet{"secret": {At: to.At, By: to.By}})
		tag, err = tx.Exec(ctx, `UPDATE connections SET sealed_secret = $3, secrets_set = $4, changed_by = $5, changed = $6
			WHERE id = $1 AND launcher_id = $1 AND sealed_secret IS NOT DISTINCT FROM $2`,
			id, from.Sealed, to.Sealed, set, to.By, to.At)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errLauncherMoved
		}
		return nil
	})
	if errors.Is(err, errLauncherMoved) {
		return false, nil
	}
	return err == nil, err
}
