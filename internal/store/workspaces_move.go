package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// MoveWorkspaceSource moves the code account a from the workspace from to the
// workspace to, in one transaction (docs/design/workspace, "Connected
// source"; #1199), so a failed move changes nothing:
//
//   - its sealing key and its places go with it (fillOrgIDs), and so do its
//     launchers and this period's counts, which are kept under the account;
//   - its repositories keep their own changes and leave from's projects;
//   - roles, invites and stops of group roles stay with from: they belong to
//     it, not to its accounts (workspace_people.go);
//   - the settings version moves on, so its repositories take to's rules at
//     once, and each workspace's history says what happened, neither naming
//     the other: its readers may not know of it.
//
// workspaces.ErrNotLinked when a isn't in from (moved meanwhile),
// ErrLinkedElsewhere when from and to are the same, ErrNotFound when either
// is gone and ErrTooManyAccounts when to is full. Who may is the caller's to
// check: an Admin of both (workspaces.MayMove), after the preview.
func (db *DB) MoveWorkspaceSource(ctx context.Context, from, to string, a workspaces.Account, by workspaces.Person) (workspaces.Workspace, error) {
	switch {
	case a.Host == "" || a.OwnerID == "":
		return workspaces.Workspace{}, workspaces.ErrNoAccount
	case !isUUID(from) || !isUUID(to):
		return workspaces.Workspace{}, workspaces.ErrNotFound
	case strings.EqualFold(from, to):
		return workspaces.Workspace{}, workspaces.ErrLinkedElsewhere
	}
	var joined workspaces.Workspace
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Both rows, always in the order of their IDs: two moves the other
		// way round never wait on each other, and two into one workspace
		// can't pass the cap together.
		rows, err := tx.Query(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`, []string{from, to})
		if err != nil {
			return err
		}
		both, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.Workspace, error) { return scanWorkspace(r) })
		if err != nil {
			return err
		}
		if len(both) != 2 {
			return workspaces.ErrNotFound
		}
		was, o := both[0], both[1]
		if !strings.EqualFold(was.ID, from) {
			was, o = o, was
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_sources WHERE org_id = $1`, o.ID).Scan(&n); err != nil {
			return err
		}
		if n >= workspaces.MaxAccounts {
			return workspaces.ErrTooManyAccounts
		}
		// One Mergepace made by itself and nobody set up holds nothing else:
		// left with no account, nobody could ever open it, so it goes too.
		var fresh bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces o WHERE o.id = $1 AND `+notSetUp+`)`, was.ID).Scan(&fresh); err != nil {
			return err
		}
		// It leaves as Disconnect has it leave: its projects, its key's mark
		// and the settings version, with from's history.
		if err := unlinkTx(ctx, tx, was, a, whoOf(by), func(left int64) string {
			what := fmt.Sprintf("Moved %s to another workspace.", accountName(a))
			if left > 0 {
				what += fmt.Sprintf(" %d repositories left their projects.", left)
			}
			return what
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id, linked_by_id, linked_by_login) VALUES ($1, $2, $3, $4, $5)`,
			a.Host, a.OwnerID, o.ID, by.ID, by.Login); err != nil {
			return err
		}
		if err := fillOrgIDs(ctx, tx, a.Host, a.OwnerID); err != nil {
			return err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		if fresh {
			if _, err := tx.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, was.ID); err != nil {
				return err
			}
		}
		joined = o
		return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "code account linked",
			fmt.Sprintf("Moved %s here from another workspace.", accountName(a)))
	})
	if err != nil {
		return workspaces.Workspace{}, err
	}
	return joined, nil
}
