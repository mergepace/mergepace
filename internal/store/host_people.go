package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/hostpeople"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// hostPeopleStage deletes the lists that name an account's people when its data
// is deleted ("Delete this organization's data"): that of the workspace it is
// in, also one it shares with other accounts, whose people are read again.
var hostPeopleStage = orgDeleteStage{table: "workspace_host_people", key: "org_id::text", keys: orgWorkspaces}

func init() { orgDeleteStages = append(orgDeleteStages, hostPeopleStage) }

// orgWorkspaces is the ID of the workspace the organization is in.
func orgWorkspaces(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT org_id::text FROM workspace_sources WHERE host = $1 AND owner_id = $2`, d.Host, d.OwnerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// HostPeople is the workspace's saved list of who has access from its code
// hosts; the zero List when there is none.
func (db *DB) HostPeople(ctx context.Context, workspace string) (hostpeople.List, error) {
	var l hostpeople.List
	if !isUUID(workspace) {
		return l, workspaces.ErrNotFound
	}
	var raw []byte
	var read, changed *time.Time
	err := db.pool.QueryRow(ctx, `SELECT list, read_at, changed_at FROM workspace_host_people WHERE org_id = $1`, workspace).Scan(&raw, &read, &changed)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, nil
	}
	if err != nil || read == nil {
		return l, err
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return hostpeople.List{}, err
	}
	l.Read, l.Stale = *read, changed != nil && !changed.Before(*read)
	return l, nil
}

// ClaimHostPeople implements hostpeople.Store: one server copy at a time reads
// a list, and a copy that stopped is replaced at until.
func (db *DB) ClaimHostPeople(ctx context.Context, workspace string, now, until time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `INSERT INTO workspace_host_people AS p (org_id, claimed_until) SELECT id, $3 FROM workspaces WHERE id = $1
		ON CONFLICT (org_id) DO UPDATE SET claimed_until = EXCLUDED.claimed_until WHERE p.claimed_until IS NULL OR p.claimed_until <= $2`,
		workspace, now, until)
	return tag.RowsAffected() == 1, err
}

// SaveHostPeople keeps l, whose read started at started: what a host says
// changed after that marks it again. A list whose row went meanwhile (the
// workspace was deleted or an account disconnected) isn't kept. Another read may
// start a minute after this one did: many changes at once make one read.
func (db *DB) SaveHostPeople(ctx context.Context, workspace string, l hostpeople.List, started time.Time) error {
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `UPDATE workspace_host_people SET list = $2, read_at = $3, claimed_until = $3::timestamptz + interval '1 minute' WHERE org_id = $1 AND (read_at IS NULL OR read_at < $3)`,
		workspace, raw, started)
	return err
}

// HostPeopleChanged marks the list of the workspace the code account host,
// ownerID is in: its host said someone's access changed at at.
func (db *DB) HostPeopleChanged(ctx context.Context, host, ownerID string, at time.Time) error {
	_, err := db.pool.Exec(ctx, `UPDATE workspace_host_people p SET changed_at = $3 FROM workspace_sources s
		WHERE s.org_id = p.org_id AND s.host = $1 AND s.owner_id = $2 AND (p.changed_at IS NULL OR p.changed_at < $3)`, host, ownerID, at)
	return err
}
