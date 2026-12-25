package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// JoinWorkspace moves the code account a out of the workspace Mergepace
// made for it by itself, which nobody has set up (notSetUp), into the
// workspace to, and deletes the one it leaves, in one transaction
// (docs/design/workspace, "One person, a big organization": after
// installing, "Add GitHub organization fabrikam to workspace Fabrikam").
// The workspace it leaves holds nothing else: no settings, projects, roles,
// invites or sign-in (notSetUp), so nothing of it is lost. Its sealing key
// stays with the account and is marked as to's (fillOrgIDs); the settings
// version moves on, so its repositories take to's rules at once.
//
// workspaces.ErrNotLinked when a is in no workspace; ErrLinkedElsewhere
// when its workspace was set up meanwhile (or is to itself: nothing to
// move); ErrNotFound when to is gone; ErrTooManyAccounts when to is full.
// Who may is the caller's to check: an owner of a on its host who is Admin
// of to, and the "Looser:" preview confirmed.
func (db *DB) JoinWorkspace(ctx context.Context, a workspaces.Account, to string, by workspaces.Person) (workspaces.Workspace, error) {
	if a.Host == "" || a.OwnerID == "" {
		return workspaces.Workspace{}, workspaces.ErrNoAccount
	}
	if !isUUID(to) {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	var o workspaces.Workspace
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// The workspace it joins is locked first, as LinkWorkspaceSource
		// does, so two joins at once can't pass the cap together.
		var err error
		o, err = scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, to))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		from, err := linkedWorkspace(ctx, tx, a.Host, a.OwnerID)
		if err != nil {
			return err
		}
		switch {
		case from == "":
			return workspaces.ErrNotLinked
		case strings.EqualFold(from, o.ID):
			return workspaces.ErrLinkedElsewhere
		}
		was, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, from))
		if err != nil {
			return err
		}
		var free bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces o WHERE o.id = $1 AND `+notSetUp+`)`, from).Scan(&free); err != nil {
			return err
		}
		if !free {
			return workspaces.ErrLinkedElsewhere
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_sources WHERE org_id = $1`, o.ID).Scan(&n); err != nil {
			return err
		}
		if n >= workspaces.MaxAccounts {
			return workspaces.ErrTooManyAccounts
		}
		if _, err := tx.Exec(ctx, `UPDATE workspace_sources SET org_id = $3, linked_by_id = $4, linked_by_login = $5
			WHERE host = $1 AND owner_id = $2`, a.Host, a.OwnerID, o.ID, by.ID, by.Login); err != nil {
			return err
		}
		if err := fillOrgIDs(ctx, tx, a.Host, a.OwnerID); err != nil {
			return err
		}
		// Nothing else is in it (notSetUp): its rows go with it.
		if _, err := tx.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, was.ID); err != nil {
			return err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "code account linked",
			fmt.Sprintf("Added %s to workspace %s, from the workspace Mergepace had made for it.", accountName(a), o.Name))
	})
	return o, err
}
