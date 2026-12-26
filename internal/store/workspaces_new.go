package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// New workspace with a code account Mergepace already gave a workspace of
// its own (#681). Mergepace makes one by itself for every code account it
// sees (ensureWorkspace), so a person's account is hardly ever free. While
// nobody has set that workspace up, New workspace takes it: it gets the
// name the person typed and them as its maker. Its settings stay as they
// are, so nothing gets looser, and its old address redirects.

// notSetUp is the condition on workspaces o that nobody has set it up:
// Mergepace made it, for one code account, and it has no projects (nor
// deleted ones waiting), no settings of its own, no role given or invite
// made there, no company sign-in and nothing from the server file.
const notSetUp = `o.made_by_id = '' AND o.made_by_login = ''
	AND (SELECT count(*) FROM workspace_sources l WHERE l.org_id = o.id) = 1
	AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.org_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM deleted_projects p WHERE p.org_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM level_settings v WHERE v.level_kind = 'org' AND v.level_key = o.id::text)
	AND NOT EXISTS (SELECT 1 FROM level_settings_history v WHERE v.level_kind = 'org' AND v.level_key = o.id::text)
	AND NOT EXISTS (SELECT 1 FROM grants g WHERE g.level = 'org' AND (g.level_id = o.id::text
		OR g.level_id IN (SELECT l.host || ':' || l.owner_id FROM workspace_sources l WHERE l.org_id = o.id)))
	AND NOT EXISTS (SELECT 1 FROM invites i WHERE i.level = 'org' AND (i.level_id = o.id::text
		OR i.level_id IN (SELECT l.host || ':' || l.owner_id FROM workspace_sources l WHERE l.org_id = o.id)))
	AND NOT EXISTS (SELECT 1 FROM company_signins c WHERE c.org_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM org_pending_links f WHERE f.org_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM org_file_projects f WHERE f.org_id = o.id)`

// WorkspaceNotSetUp says whether workspace id is one Mergepace made for a
// code account by itself and nobody has set up (TakeNewWorkspace).
func (db *DB) WorkspaceNotSetUp(ctx context.Context, id string) (bool, error) {
	if !isUUID(id) {
		return false, workspaces.ErrNotFound
	}
	var yes bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces o WHERE o.id = $1 AND `+notSetUp+`)`, id).Scan(&yes)
	return yes, err
}

// TakeNewWorkspace makes the workspace of the code account a by's own new
// one, named name at slug (or the first free workspaces.WithSuffix of it),
// while nobody has set it up: else workspaces.ErrLinkedElsewhere, and
// workspaces.ErrNotLinked when a has none. The name must be free, and by
// below the cap on workspaces one person may make, as for MakeWorkspace.
// The caller checks that by owns a on its code host.
func (db *DB) TakeNewWorkspace(ctx context.Context, a workspaces.Account, name, slug string, by workspaces.Person, now time.Time) (workspaces.Workspace, error) {
	name, err := workspaces.CheckName(name)
	if err != nil {
		return workspaces.Workspace{}, err
	}
	if a.Host == "" || a.OwnerID == "" {
		return workspaces.Workspace{}, workspaces.ErrNoAccount
	}
	var o workspaces.Workspace
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, orgNamesLock); err != nil {
			return err
		}
		id, err := linkedWorkspace(ctx, tx, a.Host, a.OwnerID)
		if err != nil {
			return err
		}
		if id == "" {
			return workspaces.ErrNotLinked
		}
		was, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		var free, taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces o WHERE o.id = $1 AND `+notSetUp+`
				AND EXISTS (SELECT 1 FROM workspace_sources l WHERE l.org_id = o.id AND l.host = $3 AND l.owner_id = $4)),
			EXISTS (SELECT 1 FROM workspaces WHERE lower(name) = lower($2) AND id <> $1)`, id, name, a.Host, a.OwnerID).Scan(&free, &taken); err != nil {
			return err
		}
		switch {
		case !free:
			return workspaces.ErrLinkedElsewhere
		case taken:
			return workspaces.ErrNameTaken
		}
		if err := db.workspacesMadeRoom(ctx, tx, by); err != nil {
			return err
		}
		if _, err := renameMadeWorkspaceTx(ctx, tx, was, name, slug, by, now); err != nil {
			return err
		}
		o, err = scanWorkspace(tx.QueryRow(ctx, `UPDATE workspaces SET made_by_id = $2, made_by_login = $3, made_at = $4 WHERE id = $1 RETURNING `+workspaceCols,
			id, by.ID, by.Login, now.UTC()))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "organization made", fmt.Sprintf("Made workspace %s with %s.", o.Name, accountName(a)))
	})
	return o, err
}
