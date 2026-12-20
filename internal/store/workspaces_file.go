package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// ---- The server file's orgs: (#5557; docs/design/orgs, "Server file, API and MCP") ----
//
// ApplyFileWorkspaces makes the organizations the file lists (or takes over the
// ones it names), links the code accounts Mergepace knows by login
// (host_owners) and keeps the others as pending links (org_pending_links)
// until the code host gives their owner ID: ownerSeen, which every
// installation event and the one-time copy pass through, links them then
// (applyPendingLink). The file's projects are saved (org_file_projects)
// and set as soon as their code accounts are linked and their
// repositories known (setFileProjectsTx); a repository path not known yet
// waits, and nothing is served through it.

var _ workspaces.FileStore = (*DB)(nil)

// fileWho is who the audit says made the file's changes.
var fileWho = ServerWho

// FileWorkspaceError is the server file's orgs: refused by what the database
// holds, with a sentence that says what to change.
type FileWorkspaceError struct{ Msg string }

func (e *FileWorkspaceError) Error() string { return e.Msg }

// heldError is a code account linked to another organization that has
// its own settings, projects or maker: the file doesn't move it, since
// its repositories could lose rules there (nothing gets looser silently).
type heldError struct {
	account string
	held    workspaces.Workspace
}

func (e *heldError) Error() string {
	return fmt.Sprintf("code account %s is linked to organization %s (/w/%s), which has its own settings, projects or a person who made it, so the file doesn't move it. Give slug: %s to take that organization over, or unlink the code account on its page first.",
		e.account, e.held.Name, e.held.Slug, e.held.Slug)
}

// ApplyFileWorkspaces applies the server file's organizations (workspaces.FileStore),
// all or nothing, under the names' lock: list is workspaces.CleanFile's. It
// replaces the pending links and file projects saved before.
func (db *DB) ApplyFileWorkspaces(ctx context.Context, list []workspaces.FileWorkspace) error {
	changed := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		changed = false
		if _, err := tx.Exec(ctx, orgNamesLock); err != nil {
			return err
		}
		for _, q := range []string{`DELETE FROM org_pending_links`, `DELETE FROM org_file_projects`} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		found, err := matchFileOrgs(ctx, tx, list)
		if err != nil {
			return err
		}
		now, err := dbNowTx(ctx, tx)
		if err != nil {
			return err
		}
		for i, fo := range list {
			o, ok := found[i]
			if !ok {
				if o, err = makeWorkspaceTx(ctx, tx, fo.Name, fo.Slug, workspaces.Person{}); err != nil {
					return fileErr(fo, err)
				}
			} else if o, err = renameMadeWorkspaceTx(ctx, tx, o, fo.Name, fo.Slug, workspaces.Person{}, now); err != nil {
				return fileErr(fo, err)
			}
			for _, a := range fo.Accounts {
				did, err := linkFileAccountTx(ctx, tx, o, a)
				if err != nil {
					return fileErr(fo, err)
				}
				changed = changed || did
			}
			for _, p := range fo.Projects {
				repos := p.Repos
				if repos == nil {
					repos = []string{}
				}
				if _, err := tx.Exec(ctx, `INSERT INTO org_file_projects (org_id, name, repos) VALUES ($1, $2, $3)`, o.ID, p.Name, repos); err != nil {
					return err
				}
			}
			did, err := setFileProjectsTx(ctx, tx, o, true, nil)
			if err != nil {
				return fileErr(fo, err)
			}
			changed = changed || did
		}
		return nil
	})
	if err == nil && changed {
		db.rechecksQueued()
	}
	return err
}

// fileErr is err from applying fo, as the log says it.
func fileErr(fo workspaces.FileWorkspace, err error) error {
	var held *heldError
	var fe *FileWorkspaceError
	switch {
	case errors.As(err, &fe):
		return err
	case errors.As(err, &held), errors.Is(err, workspaces.ErrNameTaken), errors.Is(err, workspaces.ErrSlugTaken),
		errors.Is(err, workspaces.ErrTooManyAccounts):
		return &FileWorkspaceError{Msg: fmt.Sprintf("orgs: %s: %s", fo.Name, err.Error())}
	}
	var refused *RefusedError
	var taken *ProjectNameTakenError
	if errors.As(err, &refused) || errors.As(err, &taken) {
		return &FileWorkspaceError{Msg: fmt.Sprintf("orgs: %s: %s", fo.Name, err.Error())}
	}
	return err
}

// matchFileOrgs finds the organization each file entry names, by its
// index: the one at its slug, else the one with its name (any letter
// case), else one Mergepace made for one of its code accounts (the move
// from today's data, an installation) that holds none of the file's
// other organizations' accounts and no account the entry doesn't list:
// renamed, it keeps its settings, so moving to the file loses nothing.
// Entries with none get a new organization. Two entries never match one
// organization; another organization that has an entry's name refuses
// the file.
func matchFileOrgs(ctx context.Context, tx pgx.Tx, list []workspaces.FileWorkspace) (map[int]workspaces.Workspace, error) {
	found := map[int]workspaces.Workspace{}
	taken := map[string]bool{}
	for i, fo := range list {
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE slug = $1 FOR UPDATE`, fo.Slug))
		if errors.Is(err, pgx.ErrNoRows) {
			o, err = scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE lower(name) = lower($1) FOR UPDATE`, fo.Name))
		}
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if taken[o.ID] {
			return nil, &FileWorkspaceError{Msg: fmt.Sprintf("orgs: %s: organization %s (/w/%s) is named by another entry too. Give each entry its own name and slug.", fo.Name, o.Name, o.Slug)}
		}
		taken[o.ID] = true
		found[i] = o
	}
	for i, fo := range list {
		if _, ok := found[i]; ok {
			continue
		}
		for _, a := range fo.Accounts {
			var id string
			err := tx.QueryRow(ctx, `SELECT l.org_id::text FROM host_owners h JOIN workspace_sources l ON l.host = h.host AND l.owner_id = h.owner_id
				JOIN workspaces o ON o.id = l.org_id
				WHERE h.host = $1 AND lower(h.owner_login) = $2 AND o.made_by_id = ''
				ORDER BY h.owner_id LIMIT 1`, a.Host, a.Owner).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && taken[id]) {
				continue
			}
			if err != nil {
				return nil, err
			}
			ok, err := onlyListedLinks(ctx, tx, id, fo.Accounts)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, id))
			if err != nil {
				return nil, err
			}
			taken[id] = true
			found[i] = o
			break
		}
	}
	for i, fo := range list {
		var other workspaces.Workspace
		o, ok := found[i]
		err := tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE lower(name) = lower($1) AND id::text <> $2`, fo.Name, o.ID).
			Scan(&other.ID, &other.Name, &other.Slug, &other.MadeBy.ID, &other.MadeBy.Login, &other.MadeAt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !ok || !taken[other.ID] {
			return nil, &FileWorkspaceError{Msg: fmt.Sprintf("orgs: %s: another organization on this server, at /w/%s, has that name. Give slug: %s to take it over, or rename it on its page.", fo.Name, other.Slug, other.Slug)}
		}
	}
	return found, nil
}

// onlyListedLinks is true when every code account linked to organization
// id is one of accounts (known by login).
func onlyListedLinks(ctx context.Context, tx pgx.Tx, id string, accounts []workspaces.FileAccount) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT l.host, lower(coalesce(h.owner_login, '')) FROM workspace_sources l
		LEFT JOIN host_owners h ON h.host = l.host AND h.owner_id = l.owner_id WHERE l.org_id = $1 LIMIT $2`, id, workspaces.MaxAccounts+1)
	if err != nil {
		return false, err
	}
	linked, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.FileAccount, error) {
		var a workspaces.FileAccount
		err := r.Scan(&a.Host, &a.Owner)
		return a, err
	})
	if err != nil {
		return false, err
	}
	for _, l := range linked {
		listed := false
		for _, a := range accounts {
			listed = listed || a == l
		}
		if !listed {
			return false, nil
		}
	}
	return true, nil
}

// linkFileAccountTx links the file's code account a to organization o
// when Mergepace knows its owner ID (host_owners, by login), else saves
// it as a pending link. It answers whether a link changed.
func linkFileAccountTx(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, a workspaces.FileAccount) (bool, error) {
	var ownerID, login string
	err := tx.QueryRow(ctx, `SELECT owner_id, owner_login FROM host_owners WHERE host = $1 AND lower(owner_login) = $2
		ORDER BY owner_id LIMIT 1`, a.Host, a.Owner).Scan(&ownerID, &login)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err := tx.Exec(ctx, `INSERT INTO org_pending_links (host, owner_login, org_id) VALUES ($1, $2, $3)
			ON CONFLICT (host, owner_login) DO UPDATE SET org_id = EXCLUDED.org_id`, a.Host, a.Owner, o.ID)
		return false, err
	}
	if err != nil {
		return false, err
	}
	return linkKnownTx(ctx, tx, o, workspaces.Account{Host: a.Host, OwnerID: ownerID, Login: login})
}

// linkKnownTx links the code account a to o for the server file: nothing
// when it is linked to o already; moved from another organization only
// when Mergepace made that one and nothing is set there (no settings
// with a value or a lock, no projects), so its repositories lose nothing;
// otherwise *heldError.
func linkKnownTx(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, a workspaces.Account) (bool, error) {
	held, err := linkedWorkspace(ctx, tx, a.Host, a.OwnerID)
	if err != nil {
		return false, err
	}
	if held == strings.ToLower(o.ID) {
		return false, nil
	}
	// Room in o first, so a refusal leaves the code account where it is.
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_sources WHERE org_id = $1`, o.ID).Scan(&n); err != nil {
		return false, err
	}
	if n >= workspaces.MaxAccounts {
		return false, workspaces.ErrTooManyAccounts
	}
	if held != "" {
		x, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, held))
		if err != nil {
			return false, err
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT $2 <> ''
			OR EXISTS (SELECT 1 FROM level_settings WHERE level_kind = 'org' AND level_key = $1 AND (value IS NOT NULL OR lock <> 'open'))
			OR EXISTS (SELECT 1 FROM projects WHERE org_id::text = $1)
			OR EXISTS (SELECT 1 FROM deleted_projects WHERE org_id::text = $1)`, x.ID, x.MadeBy.ID).Scan(&busy); err != nil {
			return false, err
		}
		if busy {
			return false, &heldError{account: accountName(a), held: x}
		}
		if err := unlinkTx(ctx, tx, x, a, fileWho, func(int64) string {
			return fmt.Sprintf("Unlinked %s from organization %s: the server file links it to %s.", accountName(a), x.Name, o.Name)
		}); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id, linked_by_id, linked_by_login) VALUES ($1, $2, $3, $4, $5)`,
		a.Host, a.OwnerID, o.ID, fileWho.ID, fileWho.Login); err != nil {
		return false, err
	}
	if err := fillOrgIDs(ctx, tx, a.Host, a.OwnerID); err != nil {
		return false, err
	}
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return false, err
	}
	return true, addAudit(ctx, tx, fileWho, orgLevelRef(o), "code account linked", fmt.Sprintf("Linked %s to organization %s, as the server file says.", accountName(a), o.Name))
}

// applyPendingLink links the code account (host, ownerID), just seen with
// login, to the organization the server file named it for, when it has a
// pending link. A code
// account the file can't move (heldError) or that its organization has
// no room for stays pending: nothing is served through the file's
// organization for it, and the event that brought it goes on.
func applyPendingLink(ctx context.Context, tx pgx.Tx, host, ownerID, login string) error {
	shown := strings.TrimSpace(login)
	login = strings.ToLower(shown)
	if host == "" || ownerID == "" || login == "" {
		return nil
	}
	var orgID string
	err := tx.QueryRow(ctx, `SELECT org_id::text FROM org_pending_links WHERE host = $1 AND owner_login = $2 FOR UPDATE`, host, login).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR SHARE`, orgID))
	if err != nil {
		return err
	}
	_, err = linkKnownTx(ctx, tx, o, workspaces.Account{Host: host, OwnerID: ownerID, Login: shown})
	var held *heldError
	if errors.As(err, &held) || errors.Is(err, workspaces.ErrTooManyAccounts) {
		return nil // stays pending: the event itself goes on
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM org_pending_links WHERE host = $1 AND owner_login = $2`, host, login)
	return err
}

// installedPending is the app installed on the code account (host,
// ownerID) with login: when Mergepace has no row for it yet (so ownerSeen
// doesn't run) and the server file named it, it is linked to the file's
// organization now (applyPendingLink). Its repositories join the file's
// projects once Mergepace has its row and their IDs (ownerSeen).
func installedPending(ctx context.Context, tx pgx.Tx, host, ownerID, login string) error {
	var known bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM host_owners WHERE host = $1 AND owner_id = $2)`, host, ownerID).Scan(&known); err != nil || known {
		return err
	}
	return applyPendingLink(ctx, tx, host, ownerID, login)
}

// setFileProjectsOf is setFileProjectsTx for organization id, when the
// server file lists projects for it.
func setFileProjectsOf(ctx context.Context, tx pgx.Tx, id string) error {
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org_file_projects WHERE org_id::text = $1)`, id).Scan(&has); err != nil || !has {
		return err
	}
	o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR SHARE`, id))
	if err != nil {
		return err
	}
	_, err = setFileProjectsTx(ctx, tx, o, false, nil)
	return err
}

// maxSeenRepos bounds the repositories one fileReposSeen takes: an
// installation lists at most this many at once.
const maxSeenRepos = 10000

// seenRepos is the repository IDs the code host just listed for one code
// account (host, ownerID), by lower-case full name: setFileProjectsTx
// takes a file project's path from them before what Mergepace saved
// (whose name may be stale after a rename), so a repository joins the
// file's project by its ID without waiting for a settings row.
type seenRepos struct {
	host, ownerID, login string
	ids                  map[string]string
}

// id is the ID the code host listed for path under acct, if any.
func (s *seenRepos) id(acct workspaces.Account, path string) (string, bool) {
	if s == nil || acct.Host != s.host || acct.OwnerID != s.ownerID {
		return "", false
	}
	id, ok := s.ids[strings.ToLower(path)]
	return id, ok
}

// fileReposSeen gives the server file's projects of the organization the
// code account (host, ownerID) is linked to the repositories the code
// host just listed for it (an installation made, or repositories added
// to it): those the file names join its project by their ID, saved in
// the project (project_repos), so a restart or another server copy needs
// no read. Repositories the file doesn't name, or listed under another
// code account's name (login), are left alone. It answers whether
// anything changed.
func fileReposSeen(ctx context.Context, tx pgx.Tx, host, ownerID, login string, repos []Repository) (bool, error) {
	login = strings.ToLower(strings.TrimSpace(login))
	seen := &seenRepos{host: host, ownerID: ownerID, login: login, ids: map[string]string{}}
	for _, r := range repos {
		if len(seen.ids) >= maxSeenRepos {
			break
		}
		if r.RepoID == "" || r.RepoID == settings.RepoIDGone || workspaces.RepoOwner(strings.ToLower(r.Name)) != login {
			continue
		}
		seen.ids[strings.ToLower(r.Name)] = r.RepoID
	}
	if host == "" || ownerID == "" || login == "" || len(seen.ids) == 0 {
		return false, nil
	}
	id, err := linkedWorkspace(ctx, tx, host, ownerID)
	if err != nil || id == "" {
		return false, err
	}
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org_file_projects WHERE org_id::text = $1)`, id).Scan(&has); err != nil || !has {
		return false, err
	}
	o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR SHARE`, id))
	if err != nil {
		return false, err
	}
	return setFileProjectsTx(ctx, tx, o, false, seen)
}

// OrgPendingLinks lists the code accounts the server file names for the
// organization that wait for their code host (host and login), at most
// workspaces.MaxAccounts.
func (db *DB) OrgPendingLinks(ctx context.Context, id string) ([]workspaces.FileAccount, error) {
	if !isUUID(id) {
		return nil, workspaces.ErrNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT host, owner_login FROM org_pending_links WHERE org_id = $1
		ORDER BY host, owner_login LIMIT $2`, id, workspaces.MaxAccounts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.FileAccount, error) {
		var a workspaces.FileAccount
		err := r.Scan(&a.Host, &a.Owner)
		return a, err
	})
}

// PendingLink is a code account the server file names for an
// organization that waits for its code host to confirm it (an
// installation): its host and login, and the organization's name.
type PendingLink struct {
	Host, Owner, Org string
}

// PendingLinks lists the server file's pending links of every
// organization, by organization name then login, at most max (and
// whether there are more), for the Setup row that says what to do next.
func (db *DB) PendingLinks(ctx context.Context, max int) ([]PendingLink, bool, error) {
	if max <= 0 {
		return nil, false, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT p.host, p.owner_login, o.name FROM org_pending_links p JOIN workspaces o ON o.id = p.org_id
		ORDER BY lower(o.name), p.host, p.owner_login LIMIT $1`, max+1)
	if err != nil {
		return nil, false, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PendingLink, error) {
		var l PendingLink
		err := r.Scan(&l.Host, &l.Owner, &l.Org)
		return l, err
	})
	if err != nil {
		return nil, false, err
	}
	if len(list) > max {
		return list[:max], true, nil
	}
	return list, false, nil
}

// setFileProjectsTx sets organization o's projects as the server file
// lists them (org_file_projects). A project holds one code account's
// repositories (workspaces.CleanFile keeps each file project to one): the
// file's project is o's project of that name when it is under that code
// account, else made there; while that code account isn't linked to o
// yet, it waits. A project with no repositories takes o's project of
// that name under any code account, else is made in o's first linked
// one. Its repositories are set to exactly those of the file's paths
// Mergepace knows (their ID saved): the others leave it, the new ones
// leave any other project. Of several projects of that name, the one
// under the file's repositories' code account comes first. o's project of that name under another code
// account than the file's repositories' is never set: strict (applying
// the file at start) refuses the file with a sentence naming both; an
// event (ownerSeen) leaves that project as it is and goes on. A path seen
// lists (the code host's IDs, just read) takes that ID before any saved
// one. It answers whether anything changed.
func setFileProjectsTx(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, strict bool, seen *seenRepos) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT name, repos FROM org_file_projects WHERE org_id = $1 ORDER BY lower(name)`, o.ID)
	if err != nil {
		return false, err
	}
	fps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.FileProject, error) {
		var p workspaces.FileProject
		err := r.Scan(&p.Name, &p.Repos)
		return p, err
	})
	if err != nil || len(fps) == 0 {
		return false, err
	}
	rows, err = tx.Query(ctx, `SELECT l.host, l.owner_id, lower(coalesce(h.owner_login, '')) FROM workspace_sources l
		LEFT JOIN host_owners h ON h.host = l.host AND h.owner_id = l.owner_id
		WHERE l.org_id = $1 ORDER BY l.host, l.owner_id LIMIT $2`, o.ID, workspaces.MaxAccounts)
	if err != nil {
		return false, err
	}
	linked, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.Account, error) {
		var a workspaces.Account
		err := r.Scan(&a.Host, &a.OwnerID, &a.Login)
		return a, err
	})
	if err != nil {
		return false, err
	}
	if len(linked) == 0 {
		return false, nil
	}
	for i, a := range linked {
		// A code account installed just now has no saved login yet: the
		// code host's listing gives it.
		if seen != nil && a.Login == "" && a.Host == seen.host && a.OwnerID == seen.ownerID {
			linked[i].Login = seen.login
		}
	}
	byLogin := map[string][]workspaces.Account{}
	for _, a := range linked {
		if a.Login != "" {
			byLogin[a.Login] = append(byLogin[a.Login], a)
		}
	}
	changed := false
	for _, fp := range fps {
		var acct workspaces.Account
		resolved := false
		owner := ""
		if len(fp.Repos) > 0 {
			owner = workspaces.RepoOwner(fp.Repos[0])
			if as := byLogin[owner]; len(as) == 1 {
				acct, resolved = as[0], true
			}
		} else {
			acct, resolved = linked[0], true
		}
		var p Project
		var pLogin string
		err := tx.QueryRow(ctx, `SELECT p.id::text, p.host, p.owner_id, p.name, lower(coalesce(h.owner_login, '')) FROM projects p
			LEFT JOIN host_owners h ON h.host = p.host AND h.owner_id = p.owner_id
			WHERE p.org_id = $1 AND lower(p.name) = lower($2)
			ORDER BY (p.host = $3 AND p.owner_id = $4) DESC, (lower(coalesce(h.owner_login, '')) = $5) DESC, p.id
			LIMIT 1 FOR UPDATE OF p`, o.ID, fp.Name, acct.Host, acct.OwnerID, owner).Scan(&p.ID, &p.Host, &p.OwnerID, &p.Name, &pLogin)
		found := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if found && owner != "" {
			other := (resolved && (p.Host != acct.Host || p.OwnerID != acct.OwnerID)) ||
				(!resolved && pLogin != "" && pLogin != owner)
			if other {
				if !strict {
					continue // fail closed: the project keeps what it holds
				}
				return false, &RefusedError{Msg: fmt.Sprintf("its project %s is under code account %s, but the file lists %s's repositories in it. A project holds one code account's repositories: give the file's project another name, or rename the project %s on its page.",
					p.Name, cmp.Or(pLogin, p.OwnerID), owner, p.Name)}
			}
		}
		if !resolved {
			continue // its code account isn't linked yet (or is ambiguous): waits
		}
		var want []Repository
		for _, path := range fp.Repos {
			if repoID, ok := seen.id(acct, path); ok {
				want = append(want, Repository{Host: acct.Host, OwnerID: acct.OwnerID, RepoID: repoID, OwnerLogin: acct.Login, Name: path})
				continue
			}
			var repoID string
			err := tx.QueryRow(ctx, `SELECT repo_id FROM (
					SELECT repo_id, 1 AS o FROM project_repos WHERE host = $1 AND lower(repo_name) = $2
					UNION ALL SELECT repo_id, 2 FROM repo_settings WHERE host = $1 AND lower(repo) = $2 AND repo_id NOT IN ('', '-')
				) k ORDER BY o LIMIT 1`, acct.Host, path).Scan(&repoID)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // not known yet: waits
			}
			if err != nil {
				return false, err
			}
			want = append(want, Repository{Host: acct.Host, OwnerID: acct.OwnerID, RepoID: repoID, OwnerLogin: acct.Login, Name: path})
		}
		made := false
		if !found {
			if p, err = makeFileProjectTx(ctx, tx, o, acct.Host, acct.OwnerID, fp.Name); err != nil {
				return false, err
			}
			made = true
		}
		did, err := setFileProjectTx(ctx, tx, p, want)
		if err != nil {
			return false, err
		}
		changed = changed || made || did
	}
	return changed, nil
}

// setFileProjectTx is setFileProjectsTx for one project p: its
// repositories set to exactly want (all of p's code account).
func setFileProjectTx(ctx context.Context, tx pgx.Tx, p Project, want []Repository) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT host, repo_id, repo_name FROM project_repos WHERE project_id = $1 ORDER BY host, repo_id FOR UPDATE`, p.ID)
	if err != nil {
		return false, err
	}
	cur, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Repository, error) {
		var x Repository
		err := r.Scan(&x.Host, &x.RepoID, &x.Name)
		return x, err
	})
	if err != nil {
		return false, err
	}
	wanted := map[string]bool{}
	for _, r := range want {
		wanted[RepoKey(r.Host, r.RepoID)] = true
	}
	has := map[string]bool{}
	var added, removed, touched []Repository
	for _, r := range cur {
		has[RepoKey(r.Host, r.RepoID)] = true
		if wanted[RepoKey(r.Host, r.RepoID)] {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM project_repos WHERE host = $1 AND repo_id = $2`, r.Host, r.RepoID); err != nil {
			return false, err
		}
		removed = append(removed, r)
	}
	for _, r := range want {
		if has[RepoKey(r.Host, r.RepoID)] {
			continue
		}
		var from string
		err := tx.QueryRow(ctx, `SELECT project_id::text FROM project_repos WHERE host = $1 AND repo_id = $2 FOR UPDATE`, r.Host, r.RepoID).Scan(&from)
		switch {
		case err == nil:
			if _, err := tx.Exec(ctx, `DELETE FROM project_repos WHERE host = $1 AND repo_id = $2`, r.Host, r.RepoID); err != nil {
				return false, err
			}
			var fromName string
			if err := tx.QueryRow(ctx, `SELECT name FROM projects WHERE id = $1`, from).Scan(&fromName); err != nil {
				return false, err
			}
			if err := addAudit(ctx, tx, fileWho, levels.Ref{Kind: levels.Project, ID: from, Name: fromName}, "repository moved",
				fmt.Sprintf("Moved %s to project %s, as the server file says.", r.Name, p.Name)); err != nil {
				return false, err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ($1, $2, $3, $4)`,
			r.Host, r.RepoID, p.ID, r.Name); err != nil {
			return false, err
		}
		added = append(added, r)
	}
	if len(added) > 0 {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_repos WHERE project_id = $1`, p.ID).Scan(&n); err != nil {
			return false, err
		}
		if n > MaxProjectRepos {
			return false, &RefusedError{Msg: fmt.Sprintf("project %s would hold more than %d repositories, the most one project can hold. List fewer.", p.Name, MaxProjectRepos)}
		}
	}
	touched = append(append(touched, added...), removed...)
	if len(touched) == 0 {
		return false, nil
	}
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return false, err
	}
	var words []string
	if len(added) > 0 {
		words = append(words, "added "+repoNames(added))
	}
	if len(removed) > 0 {
		words = append(words, "removed "+repoNames(removed))
	}
	if err := addAudit(ctx, tx, fileWho, p.Ref(), "repositories set", fmt.Sprintf("The server file set project %s's repositories: %s.", p.Name, strings.Join(words, "; "))); err != nil {
		return false, err
	}
	for _, r := range touched {
		if err := queueRecheck(ctx, tx, levels.Repo, RepoKey(r.Host, r.RepoID), r.Name, v); err != nil {
			return false, err
		}
	}
	return true, nil
}

// repoNames joins the repositories' names.
func repoNames(rs []Repository) string {
	names := make([]string, len(rs))
	for i, r := range rs {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// dbNowTx is the database's clock, read within tx: the server file is
// applied at start, before any server clock is handed to the store.
func dbNowTx(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now.UTC(), err
}

// makeFileProjectTx makes the server file's project name in organization
// o, under code account (host, ownerID), by Mergepace: at most
// MaxProjects per code account, as MakeProject.
func makeFileProjectTx(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, host, ownerID, name string) (Project, error) {
	name, err := projectName(name)
	if err != nil {
		return Project{}, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "projects:"+OrgKey(host, ownerID)); err != nil {
		return Project{}, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE host = $1 AND owner_id = $2`, host, ownerID).Scan(&n); err != nil {
		return Project{}, err
	}
	if n >= MaxProjects {
		return Project{}, &RefusedError{Msg: fmt.Sprintf("it already has %d projects, the most it can have, so the file's project %s can't be made. Delete one it no longer needs.", MaxProjects, name)}
	}
	now, err := dbNowTx(ctx, tx)
	if err != nil {
		return Project{}, err
	}
	id, err := newUUIDv7(now)
	if err != nil {
		return Project{}, err
	}
	p := Project{ID: id, Host: host, OwnerID: ownerID, Name: name, MadeBy: fileWho}
	if err := tx.QueryRow(ctx, `INSERT INTO projects (id, host, owner_id, name, made_by_id, made_by_login, made_at, org_id)
		VALUES ($1, $2, $3, $4, $5, $6, now(), $7) RETURNING made_at`, id, host, ownerID, name, fileWho.ID, fileWho.Login, o.ID).Scan(&p.MadeAt); err != nil {
		return Project{}, nameErr(err, name)
	}
	what := fmt.Sprintf("Made project %s, as the server file says.", name)
	if err := addAudit(ctx, tx, fileWho, orgLevelRef(o), "project made", what); err != nil {
		return Project{}, err
	}
	return p, addAudit(ctx, tx, fileWho, p.Ref(), "project made", what)
}
