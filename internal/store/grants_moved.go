package store

// What Owners see once after roles given on projects moved to their
// workspace (#808; docs/design/workspace/README.md, "Moving today's data
// across", step 4): migration 0214_workspace_roles.sql counts, for each
// workspace whose people changed, who now sees every project and whose
// project role is now lower, and each Owner sees it once on People.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// RolesMoved is what moving a workspace's project roles changed: SeesMore
// people and groups had no role on the workspace and now see every project
// in it; Capped had a project Admin or Owner role that is now lower.
type RolesMoved struct {
	SeesMore int
	Capped   int
}

// RolesMovedNotice is what moving project roles changed in the workspace
// of key (a code account's key, OrgKey, or a workspace's ID), when account
// hasn't seen it yet: ok is true only the first time, and it is marked
// seen for account in the same statement, so each person sees it once
// however many pages ask at the same time.
func (db *DB) RolesMovedNotice(ctx context.Context, key string, account int64, now time.Time) (RolesMoved, bool, error) {
	if key == "" || account <= 0 {
		return RolesMoved{}, false, errors.New("store: the notice of moved roles needs a workspace and an account")
	}
	var m RolesMoved
	err := db.pool.QueryRow(ctx, `WITH k AS (SELECT n.key, n.sees_more, n.capped FROM workspace_roles_moved n
			WHERE n.key = $1 OR n.key = (SELECT s.org_id::text FROM workspace_sources s WHERE s.host || ':' || s.owner_id = $1)
			ORDER BY n.key LIMIT 1),
		seen AS (INSERT INTO workspace_roles_moved_seen (key, account, at) SELECT k.key, $2, $3 FROM k
			ON CONFLICT DO NOTHING RETURNING key)
		SELECT k.sees_more, k.capped FROM k JOIN seen USING (key)`, key, account, now.UTC()).Scan(&m.SeesMore, &m.Capped)
	if errors.Is(err, pgx.ErrNoRows) {
		return RolesMoved{}, false, nil
	}
	if err != nil {
		return RolesMoved{}, false, err
	}
	return m, true, nil
}
