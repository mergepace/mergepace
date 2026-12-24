package store

// Connected groups of a code host (host_connections; internal/hostconnect).

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
)

const hostConnectionCols = `host, group_id, group_path, owner_id, account_id, login, made_at, ended_at`

func scanHostConnection(row pgx.CollectableRow) (hostconnect.Connection, error) {
	var c hostconnect.Connection
	var ended *time.Time
	err := row.Scan(&c.Host, &c.GroupID, &c.GroupPath, &c.OwnerID, &c.Account, &c.Login, &c.Made, &ended)
	if ended != nil {
		c.Ended = *ended
	}
	return c, err
}

// SaveHostConnection saves c with its sealed token pair (for
// hosttoken.SealID(c.ID())) and, for a new one, its sealed hook key
// (hostconnect.HookKeySealID). Connecting a group again replaces its person,
// pair and repositories and keeps its hook key, so its webhooks go on
// working. Whether the person may connect it is the caller's to check.
func (db *DB) SaveHostConnection(ctx context.Context, c hostconnect.Connection, pair, hookKey []byte) error {
	if err := errors.Join(c.Check(), secret.CheckSealed(pair), secret.CheckSealed(hookKey)); err != nil {
		return err
	}
	ids, paths := make([]string, len(c.Repos)), make([]string, len(c.Repos))
	for i, r := range c.Repos {
		ids[i], paths[i] = r.ID, r.Path
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Held, so unlinking the owner waits and then takes this with it.
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM workspace_sources WHERE host = $1 AND owner_id = $2 FOR KEY SHARE`, c.Host, c.OwnerID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return hostconnect.ErrNotLinked
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO host_connections (id, host, group_id, group_path, owner_id, account_id, login, made_at, pair, hook_secret)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (id) DO UPDATE SET group_path = $4, owner_id = $5, account_id = $6, login = $7, made_at = $8, pair = $9, ended_at = NULL`,
			c.ID(), c.Host, c.GroupID, c.GroupPath, c.OwnerID, c.Account, c.Login, c.Made, pair, hookKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM host_connection_repos WHERE connection_id = $1`, c.ID()); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO host_connection_repos (host, repo_id, repo_path, connection_id)
			SELECT $1, r.id, r.path, $2 FROM unnest($3::text[], $4::text[]) AS r (id, path)
			ON CONFLICT (host, repo_id) DO NOTHING`, c.Host, c.ID(), ids, paths)
		if err != nil {
			return err
		}
		if int(tag.RowsAffected()) != len(ids) {
			return hostconnect.ErrRepoTaken
		}
		return nil
	})
}

// HostConnections lists the connected groups of the code account with
// ownerID on host, by path, each with its repositories.
func (db *DB) HostConnections(ctx context.Context, host, ownerID string) ([]hostconnect.Connection, error) {
	return db.hostConnections(ctx, `host = $1 AND owner_id = $2`, host, ownerID)
}

// HostConnectionOfRepo is the connection that has the repository with ID
// repoID on host; ok is false when none does.
func (db *DB) HostConnectionOfRepo(ctx context.Context, host, repoID string) (c hostconnect.Connection, ok bool, err error) {
	list, err := db.hostConnections(ctx, `id = (SELECT connection_id FROM host_connection_repos WHERE host = $1 AND repo_id = $2)`, host, repoID)
	if err != nil || len(list) == 0 {
		return c, false, err
	}
	return list[0], true, nil
}

func (db *DB) hostConnections(ctx context.Context, where, a, b string) ([]hostconnect.Connection, error) {
	var list []hostconnect.Connection
	// Both reads see one moment, so a connection never comes with another
	// save's repositories.
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+hostConnectionCols+` FROM host_connections WHERE `+where+` ORDER BY group_path, id`, a, b)
		if err != nil {
			return err
		}
		if list, err = pgx.CollectRows(rows, scanHostConnection); err != nil {
			return err
		}
		for i := range list {
			rows, err := tx.Query(ctx, `SELECT repo_id, repo_path FROM host_connection_repos WHERE connection_id = $1 ORDER BY repo_path, repo_id`, list[i].ID())
			if err != nil {
				return err
			}
			if list[i].Repos, err = pgx.CollectRows(rows, pgx.RowToStructByPos[hostconnect.Repo]); err != nil {
				return err
			}
		}
		return nil
	})
	return list, err
}

// HostHookKey is the sealed hook key of the connection named id; ok is false
// when there is no such connection.
func (db *DB) HostHookKey(ctx context.Context, id string) ([]byte, bool, error) {
	return sealedPair(ctx, db.pool, `SELECT hook_secret FROM host_connections WHERE id = $1`, id)
}

// DeleteHostConnection disconnects a group: its tokens, hook key and
// repositories go. It reports whether there was one.
func (db *DB) DeleteHostConnection(ctx context.Context, id string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM host_connections WHERE id = $1`, id)
	return err == nil && tag.RowsAffected() > 0, err
}

// HostConnectionTokens is where the connections' token pairs are kept, for a
// hosttoken.Keeper: Keeper.Token(ctx, the group's ID, the host's config ID).
// One the host refuses ends: the connection stays, to be connected again.
func (db *DB) HostConnectionTokens() hosttoken.Store { return hostConnectionTokens{db} }

type hostConnectionTokens struct{ db *DB }

func (t hostConnectionTokens) HostToken(ctx context.Context, id string) ([]byte, bool, error) {
	return sealedPair(ctx, t.db.pool, `SELECT pair FROM host_connections WHERE id = $1 AND pair IS NOT NULL`, id)
}

func (t hostConnectionTokens) RenewHostToken(ctx context.Context, id string, renew func([]byte) ([]byte, bool, error)) (bool, error) {
	return t.db.renewPair(ctx, pairSQL{
		lock: `SELECT pair FROM host_connections WHERE id = $1 AND pair IS NOT NULL FOR UPDATE`,
		save: `UPDATE host_connections SET pair = $2 WHERE id = $1`,
		drop: `UPDATE host_connections SET pair = NULL, ended_at = now() WHERE id = $1`,
	}, id, renew)
}
