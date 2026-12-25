package store

// Connected groups of a code host (host_connections; internal/hostconnect).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/workspaces"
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
// working. Its organization's history says by connected it. Whether they may
// is the caller's to check. It answers the repositories it had that aren't
// in c any more: their webhooks are the caller's to take away.
func (db *DB) SaveHostConnection(ctx context.Context, c hostconnect.Connection, pair, hookKey []byte, by workspaces.Person) (out []hostconnect.Repo, err error) {
	if err := errors.Join(c.Check(), secret.CheckSealed(pair), secret.CheckSealed(hookKey)); err != nil {
		return nil, err
	}
	ids, paths := make([]string, len(c.Repos)), make([]string, len(c.Repos))
	for i, r := range c.Repos {
		ids[i], paths[i] = r.ID, r.Path
	}
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Held, so unlinking the owner waits and then takes this with it.
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM workspace_sources WHERE host = $1 AND owner_id = $2 FOR KEY SHARE`, c.Host, c.OwnerID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return hostconnect.ErrNotLinked
		}
		if err != nil {
			return err
		}
		// The owner's name, for what is kept by it: its limits, plan and
		// data, and deleting them.
		if _, err := tx.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ($1, $2, $3)
			ON CONFLICT (host, owner_id) DO UPDATE SET owner_login = EXCLUDED.owner_login`, c.Host, c.OwnerID, hostconnect.OwnerName(c.Host, c.Top())); err != nil {
			return err
		}
		if err := fillOrgIDs(ctx, tx, c.Host, c.OwnerID); err != nil {
			return err
		}
		// Connecting it is something happening: its webhooks are looked at.
		if _, err := tx.Exec(ctx, `INSERT INTO host_connections (id, host, group_id, group_path, owner_id, account_id, login, made_at, pair, hook_secret, active_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $8)
			ON CONFLICT (id) DO UPDATE SET group_path = $4, owner_id = $5, account_id = $6, login = $7, made_at = $8, pair = $9, ended_at = NULL,
				active_at = greatest(host_connections.active_at, $8)`,
			c.ID(), c.Host, c.GroupID, c.GroupPath, c.OwnerID, c.Account, c.Login, c.Made, pair, hookKey); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `DELETE FROM host_connection_repos WHERE connection_id = $1 AND repo_id <> ALL($2)
			RETURNING repo_id, repo_path`, c.ID(), ids)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[hostconnect.Repo]); err != nil {
			return err
		}
		// Those it keeps keep their webhook, looked at again soon.
		tag, err := tx.Exec(ctx, `INSERT INTO host_connection_repos (host, repo_id, repo_path, connection_id)
			SELECT $1, r.id, r.path, $2 FROM unnest($3::text[], $4::text[]) AS r (id, path)
			ON CONFLICT (host, repo_id) DO UPDATE SET repo_path = EXCLUDED.repo_path, hook_next = 'epoch'
				WHERE host_connection_repos.connection_id = $2`, c.Host, c.ID(), ids, paths)
		if err != nil {
			return err
		}
		if int(tag.RowsAffected()) != len(ids) {
			return hostconnect.ErrRepoTaken
		}
		return auditHostConnection(ctx, tx, c, by, "group connected", fmt.Sprintf("Connected %s on %s (repositories: %d).", c.GroupPath, c.Host, len(ids)))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// HostConnections lists the connected groups of the code account with
// one of ownerIDs on host, by path, each with its repositories.
func (db *DB) HostConnections(ctx context.Context, host string, ownerIDs []string) ([]hostconnect.Connection, error) {
	return db.hostConnections(ctx, `host = $1 AND owner_id = ANY($2)`, host, ownerIDs)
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

// ConnectedRepo is hostsource.Store's. Paths differ in more than case on every
// host, so case doesn't count. When one repository was moved and another took
// its path before the first was read again, two rows can have it: then neither
// is given, as which one is meant can't be told.
func (db *DB) ConnectedRepo(ctx context.Context, host, path string) (hostsource.Found, bool, error) {
	rows, err := db.pool.Query(ctx, `SELECT r.repo_id, c.group_id, c.owner_id FROM host_connection_repos r JOIN host_connections c ON c.id = r.connection_id
		WHERE r.host = $1 AND lower(r.repo_path) = lower($2) LIMIT 2`, host, path)
	if err != nil {
		return hostsource.Found{}, false, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[hostsource.Found])
	if err != nil || len(list) != 1 {
		return hostsource.Found{}, false, err
	}
	return list[0], true, nil
}

// LinkedAccounts is hostsource.Store's. The main host's sign-in is known by its
// user ID; one that is on two accounts (the server moved to another main host)
// is refused, as whose it is can't be told.
func (db *DB) LinkedAccounts(ctx context.Context, user int64, host string) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT subject FROM identities WHERE provider_config = $3 AND account_id =
		(SELECT account_id FROM identities WHERE provider_config = $1 AND subject = $2::bigint::text) ORDER BY id`, auth.ProviderGitHub, user, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LinkedUsers are the main host's user IDs of the people who linked one of these
// accounts on host: LinkedAccounts the other way round.
func (db *DB) LinkedUsers(ctx context.Context, host string, accounts []string) ([]int64, error) {
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT main.subject::bigint FROM identities main JOIN identities there USING (account_id)
		WHERE main.provider_config = $1 AND there.provider_config = $2 AND there.subject = ANY($3) ORDER BY 1`, auth.ProviderGitHub, host, accounts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (db *DB) hostConnections(ctx context.Context, where string, args ...any) ([]hostconnect.Connection, error) {
	var list []hostconnect.Connection
	// Both reads see one moment, so a connection never comes with another
	// save's repositories.
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+hostConnectionCols+` FROM host_connections WHERE `+where+` ORDER BY group_path, id`, args...)
		if err != nil {
			return err
		}
		if list, err = pgx.CollectRows(rows, scanHostConnection); err != nil {
			return err
		}
		// One read for all of them, so a hundred groups cost what one does.
		ids := make([]string, len(list))
		at := make(map[string]int, len(list))
		for i := range list {
			ids[i] = list[i].ID()
			at[ids[i]] = i
		}
		rows, err = tx.Query(ctx, `SELECT connection_id, repo_id, repo_path FROM host_connection_repos WHERE connection_id = ANY($1) ORDER BY repo_path, repo_id`, ids)
		if err != nil {
			return err
		}
		var id string
		var r hostconnect.Repo
		_, err = pgx.ForEachRow(rows, []any{&id, &r.ID, &r.Path}, func() error {
			list[at[id]].Repos = append(list[at[id]].Repos, r)
			return nil
		})
		if err != nil {
			return err
		}
		return nil
	})
	return list, err
}

// AdminWorkspaces lists up to two organizations the person is an Admin of
// through Mergepace itself: one they made, or one with a role of admin or
// owner granted to the account. Two means "more than one": the caller
// doesn't guess between them.
func (db *DB) AdminWorkspaces(ctx context.Context, who workspaces.Person, account int64) ([]workspaces.Workspace, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+prefixed("w", workspaceCols)+` FROM workspaces w
		WHERE ($1 <> '' AND w.made_by_id = $1)
		OR EXISTS (SELECT 1 FROM grants g WHERE g.level = 'org' AND g.level_id = w.id::text AND g.grantee_kind = 'account'
			AND g.grantee = $2 AND g.role IN ('admin', 'owner'))
		ORDER BY w.made_at, w.id LIMIT 2`, who.ID, strconv.FormatInt(account, 10))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (workspaces.Workspace, error) { return scanWorkspace(row) })
}

// HostHookKey is the sealed hook key of the connection named id; ok is false
// when there is no such connection.
func (db *DB) HostHookKey(ctx context.Context, id string) ([]byte, bool, error) {
	return sealedPair(ctx, db.pool, `SELECT hook_secret FROM host_connections WHERE id = $1`, id)
}

// DeleteHostConnection disconnects a group: its tokens, hook key and
// repositories go, and its organization's history says by did it. It reports
// whether there was one.
func (db *DB) DeleteHostConnection(ctx context.Context, id string, by workspaces.Person) (bool, error) {
	found := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM host_connections WHERE id = $1 RETURNING `+hostConnectionCols, id)
		if err != nil {
			return err
		}
		gone, err := pgx.CollectRows(rows, scanHostConnection)
		if err != nil || len(gone) == 0 {
			return err
		}
		found = true
		return auditHostConnection(ctx, tx, gone[0], by, "group disconnected", fmt.Sprintf("Disconnected %s on %s.", gone[0].GroupPath, gone[0].Host))
	})
	return found && err == nil, err
}

// auditHostConnection writes summary in the history of the organization c's
// group is linked to.
func auditHostConnection(ctx context.Context, tx pgx.Tx, c hostconnect.Connection, by workspaces.Person, what, summary string) error {
	id, err := linkedWorkspace(ctx, tx, c.Host, c.OwnerID)
	if err != nil {
		return err
	}
	o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1`, id))
	if err != nil {
		return err
	}
	return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), what, summary)
}

// KeepHostPicks keeps picks, what a person picked before the host asked them,
// under id until expires, and forgets those that expired by now.
func (db *DB) KeepHostPicks(ctx context.Context, id string, picks []byte, now, expires time.Time) error {
	if _, err := db.pool.Exec(ctx, `DELETE FROM host_connect_picks WHERE expires <= $1`, now); err != nil {
		return err
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO host_connect_picks (id, picks, expires) VALUES ($1, $2, $3)`, id, picks, expires)
	return err
}

// TakeHostPicks gives back what KeepHostPicks kept under id, once; ok is
// false when there is nothing, or it expired by now.
func (db *DB) TakeHostPicks(ctx context.Context, id string, now time.Time) (picks []byte, ok bool, err error) {
	var expires time.Time
	err = db.pool.QueryRow(ctx, `DELETE FROM host_connect_picks WHERE id = $1 RETURNING picks, expires`, id).Scan(&picks, &expires)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !expires.After(now) {
		return nil, false, nil
	}
	return picks, err == nil, err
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

// TakeDueHostHooks is hosthooks.Store's: each repository goes to one server
// copy only, until until.
func (db *DB) TakeDueHostHooks(ctx context.Context, connection string, now, until, activeSince time.Time, limit int) ([]hosthooks.Due, error) {
	rows, err := db.pool.Query(ctx, `WITH due AS (
			SELECT r.host, r.repo_id FROM host_connection_repos r JOIN host_connections c ON c.id = r.connection_id
			WHERE r.hook_next <= $2 AND c.pair IS NOT NULL AND ($1 = '' OR c.id = $1) AND ($1 <> '' OR c.active_at >= $5)
			ORDER BY r.hook_next, r.host, r.repo_id LIMIT $4 FOR UPDATE OF r SKIP LOCKED)
		UPDATE host_connection_repos r SET hook_next = $3 FROM due, host_connections c
		WHERE r.host = due.host AND r.repo_id = due.repo_id AND c.id = r.connection_id
		RETURNING r.host, r.repo_id, c.id, c.group_id, r.hook_at IS NULL, c.hook_secret`, connection, now, until, limit, activeSince)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[hosthooks.Due])
}

// SetHostHook is hosthooks.Store's. A repository another connection has by
// now is left as it is.
func (db *DB) SetHostHook(ctx context.Context, d hosthooks.Due, at time.Time, problem string, next time.Time) error {
	var in *time.Time
	if !at.IsZero() {
		in = &at
	}
	_, err := db.pool.Exec(ctx, `UPDATE host_connection_repos SET hook_at = coalesce($4, hook_at), hook_problem = $5, hook_next = $6
		WHERE host = $1 AND repo_id = $2 AND connection_id = $3`, d.Host, d.RepoID, d.Connection, in, problem, next)
	return err
}

// HostConnectionsActive is hosthooks.Store's: it says something happened at
// at for the connections with these IDs. One that was active in the hour
// before is left as it is, so a burst of events writes nothing.
func (db *DB) HostConnectionsActive(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := db.pool.Exec(ctx, `UPDATE host_connections SET active_at = $2 WHERE id = ANY($1) AND active_at < $2::timestamptz - interval '1 hour'`, ids, at)
	return err
}

// ConnectedPaths is hostsource.Store's.
func (db *DB) ConnectedPaths(ctx context.Context, host string, ids []string) (paths []string, err error) {
	err = db.pool.QueryRow(ctx, `SELECT coalesce(array_agg(repo_path ORDER BY repo_path), '{}') FROM host_connection_repos
		WHERE host = $1 AND repo_id = ANY($2)`, host, ids).Scan(&paths)
	return paths, err
}

// HostHookKeyOfRepo is hosthooks.Store's.
func (db *DB) HostHookKeyOfRepo(ctx context.Context, host, repoID string) (k hosthooks.HookKey, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT c.id, r.repo_path, c.hook_secret FROM host_connection_repos r JOIN host_connections c ON c.id = r.connection_id
		WHERE r.host = $1 AND r.repo_id = $2`, host, repoID).Scan(&k.Connection, &k.Path, &k.Key)
	if errors.Is(err, pgx.ErrNoRows) {
		return hosthooks.HookKey{}, false, nil
	}
	return k, err == nil, err
}

// HostHooksMissing says, for each connected group of one of ownerIDs on host
// that has them, the repositories whose webhook isn't in place, by group ID.
func (db *DB) HostHooksMissing(ctx context.Context, host string, ownerIDs []string) (map[string][]hostconnect.Missing, error) {
	rows, err := db.pool.Query(ctx, `SELECT c.group_id, r.repo_path, r.hook_problem FROM host_connection_repos r JOIN host_connections c ON c.id = r.connection_id
		WHERE c.host = $1 AND c.owner_id = ANY($2) AND (r.hook_at IS NULL OR r.hook_problem <> '') ORDER BY r.hook_problem = '', r.repo_path`, host, ownerIDs)
	if err != nil {
		return nil, err
	}
	out := map[string][]hostconnect.Missing{}
	var group string
	var m hostconnect.Missing
	_, err = pgx.ForEachRow(rows, []any{&group, &m.Path, &m.Why}, func() error {
		out[group] = append(out[group], m)
		return nil
	})
	return out, err
}

var (
	_ hosthooks.Store  = (*DB)(nil)
	_ hostsource.Store = (*DB)(nil)
)
