package store

// Projects and their repositories.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// Project is a group of repositories in one organization.
type Project struct {
	ID      string
	Host    string
	OwnerID string
	Name    string
	MadeBy  Who
	MadeAt  time.Time
}

// Ref is the project's level.
func (p Project) Ref() levels.Ref { return levels.Ref{Kind: levels.Project, ID: p.ID, Name: p.Name} }

// Errors from projects, in the screens' words.
var (
	ErrProjectNotFound = errors.New("This project doesn't exist any more. Reload the Projects tab.")
	ErrProjectName     = fmt.Errorf("A project's name is 1 to %d characters. Pick another name.", MaxProjectName)
)

// RefusedError is a change to projects refused for a reason people can act
// on, in the screens' words (a cap reached, another organization's
// repository).
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string { return e.Msg }

// ProjectNameTakenError is a project name already used in the
// organization (letter case aside).
type ProjectNameTakenError struct{ Name string }

func (e *ProjectNameTakenError) Error() string {
	return fmt.Sprintf("This organization already has a project named %q. Pick another name.", e.Name)
}

// InOtherProjectError is a repository already in another project: it can be
// in one project at most.
type InOtherProjectError struct{ Repo, Project string }

func (e *InOtherProjectError) Error() string {
	return fmt.Sprintf("%s is already in project %s. Move it from there instead.", e.Repo, e.Project)
}

// projectName checks and tidies a project name.
func projectName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxProjectName || strings.ContainsAny(name, "\r\n\t") {
		return "", ErrProjectName
	}
	return name, nil
}

// MakeProject makes a project in the organization (host, ownerID). An
// organization has at most MaxProjects.
func (db *DB) MakeProject(ctx context.Context, host, ownerID, orgName, name string, who Who) (Project, error) {
	return db.MakeProjectWith(ctx, host, ownerID, orgName, name, who, nil)
}

// nameErr turns a unique name violation into ProjectNameTakenError.
func nameErr(err error, name string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "projects_name" {
		return &ProjectNameTakenError{Name: name}
	}
	return err
}

// projectExists locks the project's row for the rest of tx (so it isn't
// deleted meanwhile) and says ErrProjectNotFound when it is gone.
func projectExists(ctx context.Context, tx pgx.Tx, id string) error {
	if !isUUID(id) {
		return ErrProjectNotFound
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM projects WHERE id = $1 FOR SHARE`, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrProjectNotFound
	}
	return err
}

// readProject reads one project, locking its row for update.
func readProject(ctx context.Context, tx pgx.Tx, id string) (Project, error) {
	if !isUUID(id) {
		return Project{}, ErrProjectNotFound
	}
	var p Project
	err := tx.QueryRow(ctx, `SELECT id::text, host, owner_id, name, made_by_id, made_by_login, made_at FROM projects WHERE id = $1 FOR UPDATE`, id).
		Scan(&p.ID, &p.Host, &p.OwnerID, &p.Name, &p.MadeBy.ID, &p.MadeBy.Login, &p.MadeAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrProjectNotFound
	}
	return p, err
}

// projectHolds refuses repo joining project p unless its code account is
// linked to p's organization (docs/design/orgs, "The model": a project
// holds only repositories of its organization's linked code accounts; a
// code account unlinked, or linked to another organization, gets none).
func projectHolds(ctx context.Context, tx pgx.Tx, p Project, repo Repository) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects p JOIN workspace_sources l ON l.org_id = p.org_id
		WHERE p.id = $1 AND l.host = $2 AND l.owner_id = $3)`, p.ID, repo.Host, repo.OwnerID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return &RefusedError{Msg: repo.Name + ": " + workspaces.ErrNotInWorkspace.Error()}
	}
	return nil
}

// Projects lists an organization's projects by name, at most MaxProjects.
func (db *DB) Projects(ctx context.Context, host, ownerID string) ([]Project, error) {
	// With the code account linked to an organization, its projects are
	// the organization's, whichever code account each was made under
	// (#5094; docs/design/orgs, "A project is in exactly one
	// organization").
	rows, err := db.pool.Query(ctx, `SELECT id::text, host, owner_id, name, made_by_id, made_by_login, made_at FROM projects
		WHERE (host = $1 AND owner_id = $2)
			OR org_id = (SELECT org_id FROM workspace_sources WHERE host = $1 AND owner_id = $2)
		ORDER BY lower(name), id LIMIT $3`, host, ownerID, MaxProjects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Host, &p.OwnerID, &p.Name, &p.MadeBy.ID, &p.MadeBy.Login, &p.MadeAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RenameProject renames a project.
func (db *DB) RenameProject(ctx context.Context, id, name string, who Who) error {
	name, err := projectName(name)
	if err != nil {
		return err
	}
	if err := who.check(); err != nil {
		return err
	}
	queued := false
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		queued = false
		p, err := readProject(ctx, tx, id)
		if err != nil {
			return err
		}
		if p.Name == name {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE projects SET name = $2 WHERE id = $1`, p.ID, name); err != nil {
			return nameErr(err, name)
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil { // names show in answers
			return err
		}
		// A check run says "from project <name>": recheck the project's
		// repositories so it shows the new name.
		if err := queueLevelRecheck(ctx, tx, p.Ref(), v); err != nil {
			return err
		}
		queued = true
		ref := p.Ref()
		ref.Name = name
		return addAudit(ctx, tx, who, ref, "project renamed", fmt.Sprintf("Renamed project %s to %s.", p.Name, name))
	})
	if err == nil && queued {
		db.rechecksQueued()
	}
	return err
}

// ErrDeletedProjectNotFound is a deleted project that is no longer kept.
var ErrDeletedProjectNotFound = errors.New("This deleted project is gone: deleted projects are kept 30 days. Reload the Projects tab.")

// DeleteProject deletes a project: its repositories leave it (they are then
// in no project) and its settings and locks stop applying. For
// DeletedProjectKeep (30 days) it is kept for "Undo the delete": its name,
// who made it and when, its organization and its list of repositories in
// deleted_projects, and each setting it had as a history row with its value
// and lock. DeletedProject reads it back; DeleteOldProjects removes it after
// the 30 days.
func (db *DB) DeleteProject(ctx context.Context, id string, who Who) error {
	return db.deleteProject(ctx, id, who, nil, "", nil)
}

// ErrProjectsChanged is a move or a delete whose preview no longer holds:
// the repository changed projects, or the project's repositories changed,
// since the preview was made.
var ErrProjectsChanged = errors.New("Something changed since this preview. Here is the new one.")

// DeleteProjectChecked is DeleteProject after a preview: repos are the
// level keys (RepoKey) of the repositories the preview showed in the
// project, and it is refused with ErrProjectsChanged unless the project
// holds exactly those now. note (the preview's lines, with any "Looser:"
// lines) follows the summary in the audit entries.
//
// versions are the settings versions the preview read: the delete is also
// refused with ErrProjectsChanged when any of them changed, compared under
// the same row locks as the delete (see LevelVersions).
func (db *DB) DeleteProjectChecked(ctx context.Context, id string, who Who, repos []string, note string, versions []LevelVersions) error {
	if repos == nil {
		repos = []string{}
	}
	return db.deleteProject(ctx, id, who, repos, note, versions)
}

// LevelVersions is a level and the version of each setting it had a row for
// when a preview was made.
type LevelVersions struct {
	Level    levels.Ref
	Versions map[levels.Setting]int64
}

// checkVersions refuses with ErrProjectsChanged unless every level still has
// exactly the versions in list. It first locks the settings version counter
// for the rest of tx. A save that changes anything takes that lock after it
// writes its rows (bumpVersion), so a save already writing waits to commit
// until this tx ends, and one that committed before is seen by the reads
// below. That covers a setting added at a level with no row yet, which a
// row lock can't. The level rows themselves aren't locked: a save holding one
// while it waits for the counter would deadlock with us. Nothing is locked
// when list is empty.
func checkVersions(ctx context.Context, tx pgx.Tx, list []LevelVersions) error {
	if len(list) == 0 {
		return nil
	}
	var counter int64
	if err := tx.QueryRow(ctx, `SELECT version FROM settings_version FOR UPDATE`).Scan(&counter); err != nil {
		return err
	}
	list = slices.Clone(list)
	for i := range list {
		list[i].Level = storedRef(list[i].Level)
	}
	slices.SortFunc(list, func(a, b LevelVersions) int {
		return strings.Compare(string(a.Level.Kind)+"|"+a.Level.ID, string(b.Level.Kind)+"|"+b.Level.ID)
	})
	for _, lv := range list {
		key, err := orgSettingsKey(ctx, tx, lv.Level)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT setting, version FROM level_settings WHERE level_kind = $1 AND level_key = $2 ORDER BY setting`,
			string(lv.Level.Kind), key)
		if err != nil {
			return err
		}
		now := map[levels.Setting]int64{}
		for rows.Next() {
			var name string
			var v int64
			if err := rows.Scan(&name, &v); err != nil {
				rows.Close()
				return err
			}
			if _, ok := levels.Lookup(levels.Setting(name)); ok { // as readLevel
				now[levels.Setting(name)] = v
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !maps.Equal(now, lv.Versions) {
			return ErrProjectsChanged
		}
	}
	return nil
}

// deleteProject deletes a project; want, when not nil, is the repositories
// it must hold (DeleteProjectChecked).
func (db *DB) deleteProject(ctx context.Context, id string, who Who, want []string, note string, versions []LevelVersions) error {
	if err := who.check(); err != nil {
		return err
	}
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		p, err := readProject(ctx, tx, id)
		if err != nil {
			return err
		}
		var keys []string
		if err := func() error {
			rows, err := tx.Query(ctx, `SELECT host || ':' || repo_id FROM project_repos WHERE project_id = $1`, p.ID)
			if err != nil {
				return err
			}
			keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}(); err != nil {
			return err
		}
		if want != nil && !sameKeys(want, keys) {
			return ErrProjectsChanged
		}
		if err := checkVersions(ctx, tx, versions); err != nil {
			return err
		}
		repos := len(keys)
		summary := fmt.Sprintf("Deleted project %s; its %d repositories are now in no project.", p.Name, repos)
		if repos == 1 {
			summary = fmt.Sprintf("Deleted project %s; its 1 repository is now in no project.", p.Name)
		}
		if note = strings.TrimSpace(note); note != "" {
			summary += " " + note
		}
		if _, err := tx.Exec(ctx, `INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, at, summary)
			SELECT level_kind, level_key, setting, version + 1, value, lock, $2, $3, now(), $4 FROM level_settings
			WHERE level_kind = 'project' AND level_key = $1`, p.ID, who.ID, who.Login, oneLine(summary)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM level_settings WHERE level_kind = 'project' AND level_key = $1`, p.ID); err != nil {
			return err
		}
		if _, err := dropLauncherSecrets(ctx, tx, "", []string{p.ID}); err != nil {
			return err
		}
		orgRef, err := orgRefOf(ctx, tx, p.Host, p.OwnerID)
		if err != nil {
			return err
		}
		if err := deleteProjectReferences(ctx, tx, orgRef.Name, p.ID); err != nil {
			return err
		}
		// Kept for "Undo the delete". A project deleted before with the same
		// ID (brought back, then deleted again) is replaced.
		if _, err := tx.Exec(ctx, `INSERT INTO deleted_projects (id, host, owner_id, name, made_by_id, made_by_login, made_at, deleted_by_id, deleted_by_login, deleted_at, org_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now(), (SELECT org_id FROM projects WHERE id = $1))
			ON CONFLICT (id) DO UPDATE SET host = EXCLUDED.host, owner_id = EXCLUDED.owner_id, name = EXCLUDED.name,
				made_by_id = EXCLUDED.made_by_id, made_by_login = EXCLUDED.made_by_login, made_at = EXCLUDED.made_at,
				deleted_by_id = EXCLUDED.deleted_by_id, deleted_by_login = EXCLUDED.deleted_by_login, deleted_at = EXCLUDED.deleted_at,
				org_id = EXCLUDED.org_id`,
			p.ID, p.Host, p.OwnerID, p.Name, p.MadeBy.ID, p.MadeBy.Login, p.MadeAt, who.ID, who.Login); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM deleted_project_repos WHERE project_id = $1`, p.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO deleted_project_repos (project_id, host, repo_id, repo_name)
			SELECT project_id, host, repo_id, repo_name FROM project_repos WHERE project_id = $1`, p.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM projects WHERE id = $1`, p.ID); err != nil { // project_repos go with it
			return err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		// Its repositories now follow their organization: recheck each.
		if _, err := tx.Exec(ctx, recheckUpsert(`SELECT 'repo', host || ':' || repo_id, repo_name, $2::bigint FROM deleted_project_repos WHERE project_id = $1`),
			p.ID, v); err != nil {
			return err
		}
		org, err := orgRefOf(ctx, tx, p.Host, p.OwnerID)
		if err != nil {
			return err
		}
		if err := addAudit(ctx, tx, who, org, "project deleted", summary); err != nil {
			return err
		}
		return addAudit(ctx, tx, who, p.Ref(), "project deleted", summary)
	})
	if err == nil {
		db.rechecksQueued()
	}
	return err
}

// dropLauncherSecrets deletes, at once, the secrets of the launchers set
// at the organization orgKey (OrgKey; "" for none) and at the projects
// projectIDs (projects design, "Launchers at a level": a project deleted,
// the app uninstalled from its organization): their connections (#3590),
// and an old value still in launchers.secret, so MoveLauncherSecrets
// never brings one back. The launchers stay, paused, so they come back
// paused and without secrets. It reports how many launchers lost a
// secret.
func dropLauncherSecrets(ctx context.Context, tx pgx.Tx, orgKey string, projectIDs []string) (int64, error) {
	const at = `((level_kind = 'org' AND level_key = $1 AND $1 <> '') OR (level_kind = 'project' AND level_key = ANY($2)))`
	if projectIDs == nil {
		projectIDs = []string{}
	}
	var n int64
	err := tx.QueryRow(ctx, `WITH gone AS (
			DELETE FROM connections WHERE launcher_id IN (SELECT id FROM launchers WHERE `+at+`) RETURNING launcher_id),
		old AS (SELECT id FROM launchers WHERE `+at+` AND secret IS NOT NULL),
		-- paused isn't read below, but PostgreSQL still runs it: it pauses
		-- the launchers and clears the old column. Don't remove it.
		paused AS (UPDATE launchers SET paused = true, secret = NULL WHERE `+at+` AND (NOT paused OR secret IS NOT NULL) RETURNING id)
		SELECT count(*) FROM (SELECT launcher_id FROM gone UNION SELECT id FROM old) lost`, orgKey, projectIDs).Scan(&n)
	return n, err
}

// orgRefOf is the organization's level, named by its stored login
// (orgs.owner_login; no name when there is no row for it).
func orgRefOf(ctx context.Context, tx pgx.Tx, host, ownerID string) (levels.Ref, error) {
	ref := levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID)}
	err := tx.QueryRow(ctx, `SELECT owner_login FROM host_owners WHERE host = $1 AND owner_id = $2`, host, ownerID).Scan(&ref.Name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return levels.Ref{}, err
	}
	return ref, nil
}

// DeletedProject is a project deleted less than DeletedProjectKeep ago, as
// it was when it was deleted.
type DeletedProject struct {
	Project
	DeletedBy Who
	DeletedAt time.Time
	// Repos are the repositories it had (some may be in another project by
	// now), by name, at most MaxProjectRepos.
	Repos []Repository
	// Level is its settings and locks, each with the version of its history
	// row from the delete. Only DeletedProject fills it, Repos and
	// Elsewhere.
	Level StoredLevel
	// Elsewhere are those of Repos that are in a project now (by their
	// level key, RepoKey, in lower case), with that project: "Undo the
	// delete" leaves them where they are.
	Elsewhere map[string]Project
}

// DeletedProject reads a deleted project back, for the preview of "Undo the
// delete": ErrDeletedProjectNotFound when there is none, or it was deleted
// more than DeletedProjectKeep ago.
func (db *DB) DeletedProject(ctx context.Context, id string) (DeletedProject, error) {
	if !isUUID(id) {
		return DeletedProject{}, ErrDeletedProjectNotFound
	}
	var d DeletedProject
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id::text, host, owner_id, name, made_by_id, made_by_login, made_at, deleted_by_id, deleted_by_login, deleted_at
			FROM deleted_projects WHERE id = $1 AND deleted_at > now() - make_interval(secs => $2)`, id, DeletedProjectKeep.Seconds()).
			Scan(&d.ID, &d.Host, &d.OwnerID, &d.Name, &d.MadeBy.ID, &d.MadeBy.Login, &d.MadeAt, &d.DeletedBy.ID, &d.DeletedBy.Login, &d.DeletedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDeletedProjectNotFound
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT host, repo_id, repo_name FROM deleted_project_repos WHERE project_id = $1
			ORDER BY lower(repo_name), repo_id LIMIT $2`, d.ID, MaxProjectRepos)
		if err != nil {
			return err
		}
		for rows.Next() {
			r := Repository{OwnerID: d.OwnerID}
			if err := rows.Scan(&r.Host, &r.RepoID, &r.Name); err != nil {
				rows.Close()
				return err
			}
			d.Repos = append(d.Repos, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if d.Elsewhere, err = deletedElsewhere(ctx, tx, d.ID); err != nil {
			return err
		}
		return readDeletedLevel(ctx, tx, &d)
	})
	if err != nil {
		return DeletedProject{}, err
	}
	return d, nil
}

// deletedElsewhere is the repositories of the deleted project id that are
// in a project now, by their level key in lower case, with that project.
func deletedElsewhere(ctx context.Context, tx pgx.Tx, id string) (map[string]Project, error) {
	rows, err := tx.Query(ctx, `SELECT lower(d.host || ':' || d.repo_id), p.id::text, p.host, p.owner_id, p.name
		FROM deleted_project_repos d JOIN project_repos r ON r.host = d.host AND r.repo_id = d.repo_id JOIN projects p ON p.id = r.project_id
		WHERE d.project_id = $1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Project{}
	for rows.Next() {
		var key string
		var p Project
		if err := rows.Scan(&key, &p.ID, &p.Host, &p.OwnerID, &p.Name); err != nil {
			return nil, err
		}
		out[key] = p
	}
	return out, rows.Err()
}

// readDeletedLevel fills d.Level from the history rows the delete wrote
// (they carry its time). As readLevel: a setting this binary doesn't know is
// left out, a value that can't be read is an error.
func readDeletedLevel(ctx context.Context, tx pgx.Tx, d *DeletedProject) error {
	d.Level = StoredLevel{
		Level:    levels.Level{Ref: d.Ref(), Settings: map[levels.Setting]levels.Entry{}},
		Versions: map[levels.Setting]int64{},
	}
	rows, err := tx.Query(ctx, `SELECT setting, value_before, lock_before, version FROM level_settings_history
		WHERE level_kind = 'project' AND level_key = $1 AND at = $2`, d.ID, d.DeletedAt)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, lock string
		var raw []byte
		var version int64
		if err := rows.Scan(&name, &raw, &lock, &version); err != nil {
			return err
		}
		s := levels.Setting(name)
		def, ok := levels.Lookup(s)
		if !ok {
			continue
		}
		e := levels.Entry{Lock: levels.Lock(lock)}
		if raw != nil {
			v, err := decodeValue(def, raw)
			if err != nil {
				return fmt.Errorf("The saved value of %s at deleted project %s can't be read (%v).", s, d.Name, err)
			}
			e.Value = v
		}
		d.Level.Versions[s] = version
		if e.IsSet() || (e.Lock != "" && e.Lock != levels.Open) {
			d.Level.Level.Settings[s] = e
		}
	}
	return rows.Err()
}

// DeletedProjects lists an organization's projects deleted less than
// DeletedProjectKeep ago, newest delete first, at most MaxProjects. Repos
// and Level are left empty (DeletedProject reads them).
func (db *DB) DeletedProjects(ctx context.Context, host, ownerID string) ([]DeletedProject, error) {
	rows, err := db.pool.Query(ctx, `SELECT id::text, host, owner_id, name, made_by_id, made_by_login, made_at, deleted_by_id, deleted_by_login, deleted_at
		FROM deleted_projects WHERE host = $1 AND owner_id = $2 AND deleted_at > now() - make_interval(secs => $3)
		ORDER BY deleted_at DESC, id LIMIT $4`, host, ownerID, DeletedProjectKeep.Seconds(), MaxProjects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeletedProject
	for rows.Next() {
		var d DeletedProject
		if err := rows.Scan(&d.ID, &d.Host, &d.OwnerID, &d.Name, &d.MadeBy.ID, &d.MadeBy.Login, &d.MadeAt, &d.DeletedBy.ID, &d.DeletedBy.Login, &d.DeletedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ProjectUndo is "Undo the delete" of a project, after its preview.
type ProjectUndo struct {
	// ID is the deleted project's, and DeletedAt when the preview read it
	// deleted: deleted again since (brought back, then deleted again) is a
	// change, refused with ErrProjectsChanged.
	ID        string
	DeletedAt time.Time
	Who       Who
	// Repos are the level keys (RepoKey) of the repositories the preview
	// brings back: those of its list in no project. The undo is refused
	// with ErrProjectsChanged unless exactly those are in no project now.
	Repos []string
	// Note is the preview's lines, with any "Looser:" lines, for the audit
	// entries.
	Note string
	// Versions are the settings versions the preview read; the undo is
	// refused with ErrProjectsChanged when any changed (checkVersions).
	Versions []LevelVersions
	// Buckets, when set, rebuilds the project's usage buckets in the undo's
	// transaction (RebuildBudgetBucketsTx), as a move does: set it when the
	// project has a usage budget of its own.
	Buckets *UndoBuckets
}

// UndoBuckets is how an undo rebuilds the project's usage buckets.
type UndoBuckets struct {
	Counts func(repo string) (*BudgetCount, error)
	Now    time.Time
}

// UndoProjectDelete brings back a project deleted less than
// DeletedProjectKeep ago, in one transaction: its name, who made it and
// when, its settings and locks (each a change at its level, in its
// history), and the repositories of its list that aren't in another project
// now. It is then no longer a deleted project. The settings version moves
// on, the repositories that came back are queued for a recheck, the
// organization and the project get an audit entry, and the project's usage
// buckets are rebuilt (u.Buckets).
//
// Refused: ErrDeletedProjectNotFound when it isn't kept (any more);
// RefusedError when another project of the organization has its name now,
// or the organization has MaxProjects; ErrProjectsChanged when what the
// preview read changed (u.DeletedAt, u.Repos, u.Versions).
func (db *DB) UndoProjectDelete(ctx context.Context, u ProjectUndo) (Project, error) {
	if err := u.Who.check(); err != nil {
		return Project{}, err
	}
	if !isUUID(u.ID) {
		return Project{}, ErrDeletedProjectNotFound
	}
	if u.Buckets != nil && (u.Buckets.Counts == nil || u.Buckets.Now.IsZero()) {
		return Project{}, errors.New("Rebuilding usage buckets needs how reports count and the time")
	}
	want := u.Repos
	if want == nil {
		want = []string{}
	}
	var p Project
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var host, ownerID string
		if err := tx.QueryRow(ctx, `SELECT host, owner_id FROM deleted_projects WHERE id = $1`, u.ID).Scan(&host, &ownerID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrDeletedProjectNotFound
			}
			return err
		}
		// The organization's projects are counted under its lock (as
		// MakeProject), taken before the deleted project's row, so the
		// order is the same as a make's.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "projects:"+OrgKey(host, ownerID)); err != nil {
			return err
		}
		// Locked for the rest of tx: no other undo, nor the 30 days' purge
		// (it skips locked rows), runs on it meanwhile.
		var deletedAt time.Time
		err := tx.QueryRow(ctx, `SELECT id::text, host, owner_id, name, made_by_id, made_by_login, made_at, deleted_at FROM deleted_projects
			WHERE id = $1 AND deleted_at > now() - make_interval(secs => $2) FOR UPDATE`, u.ID, DeletedProjectKeep.Seconds()).
			Scan(&p.ID, &p.Host, &p.OwnerID, &p.Name, &p.MadeBy.ID, &p.MadeBy.Login, &p.MadeAt, &deletedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDeletedProjectNotFound
		}
		if err != nil {
			return err
		}
		if !deletedAt.Equal(u.DeletedAt) {
			return ErrProjectsChanged
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE host = $1 AND owner_id = $2`, p.Host, p.OwnerID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxProjects {
			return &RefusedError{Msg: fmt.Sprintf("This organization already has %d projects, the most it can have. Delete one it no longer needs, then undo the delete of project %s.", MaxProjects, p.Name)}
		}
		var taken string
		err = tx.QueryRow(ctx, `SELECT name FROM projects WHERE host = $1 AND owner_id = $2 AND lower(name) = lower($3)`, p.Host, p.OwnerID, p.Name).Scan(&taken)
		if err == nil {
			return &RefusedError{Msg: fmt.Sprintf("This organization has another project named %q now, so project %s can't come back. Rename that project first, then undo the delete.", taken, p.Name)}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// It comes back into the organization its code account is linked
		// to now.
		orgID, err := ensureWorkspace(ctx, tx, p.Host, p.OwnerID, "")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, host, owner_id, name, made_by_id, made_by_login, made_at, org_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, p.ID, p.Host, p.OwnerID, p.Name, p.MadeBy.ID, p.MadeBy.Login, p.MadeAt, orgID); err != nil {
			var te *ProjectNameTakenError
			if errors.As(nameErr(err, p.Name), &te) {
				// Named so meanwhile by a rename, which doesn't take the
				// organization's lock.
				return &RefusedError{Msg: fmt.Sprintf("This organization has another project named %q now, so project %s can't come back. Rename that project first, then undo the delete.", p.Name, p.Name)}
			}
			return err
		}
		// The repositories of its list in no project come back. One in no
		// project locks no row: a move into a project meanwhile makes the
		// insert below fail, so the preview is stale.
		rows, err := tx.Query(ctx, `SELECT d.host || ':' || d.repo_id FROM deleted_project_repos d
			WHERE d.project_id = $1 AND NOT EXISTS (SELECT 1 FROM project_repos r WHERE r.host = d.host AND r.repo_id = d.repo_id)`, p.ID)
		if err != nil {
			return err
		}
		back, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if !sameKeys(want, back) {
			return ErrProjectsChanged
		}
		var had int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM deleted_project_repos WHERE project_id = $1`, p.ID).Scan(&had); err != nil {
			return err
		}
		if err := checkVersions(ctx, tx, u.Versions); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name)
			SELECT d.host, d.repo_id, d.project_id, d.repo_name FROM deleted_project_repos d
			WHERE d.project_id = $1 AND NOT EXISTS (SELECT 1 FROM project_repos r WHERE r.host = d.host AND r.repo_id = d.repo_id)`, p.ID); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrProjectsChanged
			}
			return err
		}
		summary := fmt.Sprintf("Brought back project %s with its settings and locks and %s.", p.Name, reposBack(len(back), had))
		if note := strings.TrimSpace(u.Note); note != "" {
			summary += " " + note
		}
		// Its settings and locks come back as they were when it was
		// deleted: each a change after the delete's own history row, which
		// carries the value it had.
		if _, err := tx.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version, updated_by_id, updated_by_login, updated_at)
			SELECT level_kind, level_key, setting, value_before, lock_before, version + 1, $3, $4, now() FROM level_settings_history
			WHERE level_kind = 'project' AND level_key = $1 AND at = $2 AND (value_before IS NOT NULL OR lock_before <> 'open')`,
			p.ID, deletedAt, u.Who.ID, u.Who.Login); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, at, summary)
			SELECT level_kind, level_key, setting, version, NULL, 'open', $2, $3, now(), $4 FROM level_settings
			WHERE level_kind = 'project' AND level_key = $1`, p.ID, u.Who.ID, u.Who.Login, oneLine(summary)); err != nil {
			return err
		}
		// No longer a deleted project: it can't be brought back twice.
		if _, err := tx.Exec(ctx, `DELETE FROM deleted_projects WHERE id = $1`, p.ID); err != nil { // its repository list goes with it
			return err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		// Its repositories now follow it again: recheck each.
		if err := queueLevelRecheck(ctx, tx, p.Ref(), v); err != nil {
			return err
		}
		org, err := orgRefOf(ctx, tx, p.Host, p.OwnerID)
		if err != nil {
			return err
		}
		if err := addAudit(ctx, tx, u.Who, org, "project brought back", summary); err != nil {
			return err
		}
		if err := addAudit(ctx, tx, u.Who, p.Ref(), "project brought back", summary); err != nil {
			return err
		}
		if u.Buckets != nil {
			rows, err := tx.Query(ctx, `SELECT repo_name FROM project_repos WHERE project_id = $1 ORDER BY lower(repo_name)`, p.ID)
			if err != nil {
				return err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			scopes := []BucketScope{{Level: BudgetLevel{Kind: BudgetProject, Key: p.ID}, Repos: names}}
			if err := RebuildBudgetBucketsTx(ctx, tx, scopes, u.Buckets.Counts, KeepUsageBuckets, u.Buckets.Now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Project{}, err
	}
	db.rechecksQueued()
	return p, nil
}

// reposBack is how many of its repositories an undo brought back, in the
// audit entry's words.
func reposBack(back, had int) string {
	switch {
	case had == 0:
		return "no repositories (it had none)"
	case back == 0:
		return "none of its repositories (they are in other projects now)"
	case back == had && had == 1:
		return "its 1 repository"
	case back == had:
		return fmt.Sprintf("its %d repositories", had)
	}
	return fmt.Sprintf("%d of its %d repositories (the others are in another project now)", back, had)
}

// PurgeFailure is a deleted project DeleteOldProjects couldn't remove. The
// others were still removed; it stays, and the next call that doesn't skip
// it tries again.
type PurgeFailure struct {
	ID   string
	Name string
	Err  error
}

// DeleteOldProjects removes the projects deleted more than
// DeletedProjectKeep ago (by the database's clock, as DeletedProject and
// DeletedProjects read it), with their repository lists and their settings
// history, each with an audit entry at its organization and at the project
// (by ServerWho). A deleted project that is a live project again (brought
// back by "Undo the delete") only loses its stale deleted row: its history
// is the live project's and stays, and there is no audit entry. One call
// handles at most 500 (oldest first), leaving out the IDs in skip and any
// another server copy is handling. A project that fails is left as it was
// and reported in the failures, and the call goes on with the others; it
// reports how many it removed, so a caller with more to do calls again
// (skipping the failures) until it reports 0 and no failures. The error is
// for a call that failed as a whole: then nothing was removed.
func (db *DB) DeleteOldProjects(ctx context.Context, skip []string) (int64, []PurgeFailure, error) {
	if skip == nil {
		skip = []string{} // NULL would match nothing
	}
	var removed int64
	var failed []PurgeFailure
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		removed, failed = 0, nil
		rows, err := tx.Query(ctx, `SELECT d.id::text, d.host, d.owner_id, d.name, EXISTS (SELECT 1 FROM projects p WHERE p.id = d.id)
			FROM deleted_projects d WHERE d.deleted_at <= now() - make_interval(secs => $1) AND NOT (d.id::text = ANY($3::text[]))
			ORDER BY d.deleted_at, d.id LIMIT $2 FOR UPDATE OF d SKIP LOCKED`, DeletedProjectKeep.Seconds(), maxDeletedPerRun, skip)
		if err != nil {
			return err
		}
		type oldProject struct {
			Project
			live bool
		}
		var old []oldProject
		for rows.Next() {
			var p oldProject
			if err := rows.Scan(&p.ID, &p.Host, &p.OwnerID, &p.Name, &p.live); err != nil {
				rows.Close()
				return err
			}
			old = append(old, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if afterOldProjectsRead != nil {
			afterOldProjectsRead()
		}
		for _, p := range old {
			// Each in its own savepoint, so one that fails is rolled back
			// alone and the others still go.
			err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error { return purgeOldProject(ctx, sp, p.Project, p.live) })
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failed = append(failed, PurgeFailure{ID: p.ID, Name: p.Name, Err: err})
				continue
			}
			removed++
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return removed, failed, nil
}

// purgeOldProject removes one deleted project for DeleteOldProjects; live
// is whether it was a live project again when DeleteOldProjects read it.
func purgeOldProject(ctx context.Context, tx pgx.Tx, p Project, live bool) error {
	if _, err := tx.Exec(ctx, `DELETE FROM deleted_projects WHERE id = $1`, p.ID); err != nil { // its repository list goes with it
		return err
	}
	if live {
		return nil
	}
	// Whether it is live again is read once more, in the same statement
	// (so with the same snapshot) as the history delete: a project brought
	// back since the read above keeps its history and gets no "project
	// gone" entry.
	var gone bool
	if err := tx.QueryRow(ctx, `WITH live AS (SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1::text::uuid) AS live),
		del AS (DELETE FROM level_settings_history WHERE level_kind = 'project' AND level_key = $1::text AND NOT (SELECT live FROM live))
		SELECT NOT live FROM live`, p.ID).Scan(&gone); err != nil {
		return err
	}
	if !gone {
		return nil
	}
	summary := fmt.Sprintf("Project %s was deleted more than 30 days ago and is now gone for good.", p.Name)
	org, err := orgRefOf(ctx, tx, p.Host, p.OwnerID)
	if err != nil {
		return err
	}
	if err := addAudit(ctx, tx, ServerWho, org, "project gone", summary); err != nil {
		return err
	}
	return addAudit(ctx, tx, ServerWho, p.Ref(), "project gone", summary)
}

// afterOldProjectsRead, set only by tests, runs when DeleteOldProjects has
// read the old deleted projects, before it removes any. Like
// afterAddConflict, a test that sets it must not run in parallel with any
// test that calls DeleteOldProjects.
var afterOldProjectsRead func()

// AddRepo puts a repository in a project. The repository must belong to the
// project's organization, and a repository already in another project is
// refused (InOtherProjectError): it is in one project at most. A project
// holds at most MaxProjectRepos. Adding it again to the same project only
// updates its name, if it changed.
func (db *DB) AddRepo(ctx context.Context, projectID string, repo Repository, who Who) error {
	if err := repo.check(); err != nil {
		return err
	}
	if err := who.check(); err != nil {
		return err
	}
	added := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		p, err := readProject(ctx, tx, projectID)
		if err != nil {
			return err
		}
		if p.Host != repo.Host || p.OwnerID != repo.OwnerID {
			return fmt.Errorf("%s isn't in project %s's organization. A project holds its own organization's repositories only.", repo.Name, p.Name)
		}
		if err := projectHolds(ctx, tx, p, repo); err != nil {
			return err
		}
		// readProject locked the project's row, so no other add to it runs
		// between this count and the insert.
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_repos WHERE project_id = $1`, p.ID).Scan(&n); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name)
			SELECT $1, $2, $3, $4 WHERE $5::int < $6::int ON CONFLICT DO NOTHING`,
			repo.Host, repo.RepoID, p.ID, repo.Name, n, MaxProjectRepos)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if afterAddConflict != nil {
				afterAddConflict()
			}
			var in, name, storedName string
			err := tx.QueryRow(ctx, `SELECT p.id::text, p.name, r.repo_name FROM project_repos r JOIN projects p ON p.id = r.project_id
				WHERE r.host = $1 AND r.repo_id = $2`, repo.Host, repo.RepoID).Scan(&in, &name, &storedName)
			switch {
			case errors.Is(err, pgx.ErrNoRows) && n >= MaxProjectRepos:
				return fmt.Errorf("Project %s already holds %d repositories, the most one project can hold. Remove one it no longer needs, or put %s in another project.", p.Name, MaxProjectRepos, repo.Name)
			case errors.Is(err, pgx.ErrNoRows):
				// Its other project was deleted, or it was removed from it,
				// after the insert found it there.
				return fmt.Errorf("%s changed projects while it was being added. Try again.", repo.Name)
			case err != nil:
				return err
			}
			if in != p.ID {
				return &InOtherProjectError{Repo: repo.Name, Project: name}
			}
			if repo.Name == "" || repo.Name == storedName {
				return nil
			}
			// Already in this project: keep its name up to date (it was
			// renamed on the code host).
			if _, err := tx.Exec(ctx, `UPDATE project_repos SET repo_name = $3 WHERE host = $1 AND repo_id = $2`, repo.Host, repo.RepoID, repo.Name); err != nil {
				return err
			}
			var v int64
			return bumpVersion(ctx, tx, &v) // names show in answers
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		// It now follows the project's settings.
		if err := queueRecheck(ctx, tx, levels.Repo, RepoKey(repo.Host, repo.RepoID), repo.Name, v); err != nil {
			return err
		}
		added = true
		summary := fmt.Sprintf("Added %s to project %s.", repo.Name, p.Name)
		if err := addAudit(ctx, tx, who, p.Ref(), "repository added", summary); err != nil {
			return err
		}
		return addAudit(ctx, tx, who, levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}, "repository added", summary)
	})
	if err == nil && added {
		db.rechecksQueued()
	}
	return err
}

// afterAddConflict, set only by tests, runs when AddRepo's insert found the
// repository already in a project, before it reads which one. It is one
// package-level hook shared by every test: a test that sets it must not run
// in parallel (no t.Parallel) with any test that calls AddRepo.
var afterAddConflict func()

// RemoveRepo takes a repository out of a project: it is then in no
// project. It reports whether the repository was in it.
func (db *DB) RemoveRepo(ctx context.Context, projectID string, repo Repository, who Who) (bool, error) {
	if err := repo.check(); err != nil {
		return false, err
	}
	if err := who.check(); err != nil {
		return false, err
	}
	removed := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		p, err := readProject(ctx, tx, projectID)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM project_repos WHERE host = $1 AND repo_id = $2 AND project_id = $3`, repo.Host, repo.RepoID, p.ID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		removed = true
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		// It now follows its organization's settings.
		if err := queueRecheck(ctx, tx, levels.Repo, RepoKey(repo.Host, repo.RepoID), repo.Name, v); err != nil {
			return err
		}
		summary := fmt.Sprintf("Removed %s from project %s.", repo.Name, p.Name)
		if err := addAudit(ctx, tx, who, p.Ref(), "repository removed", summary); err != nil {
			return err
		}
		return addAudit(ctx, tx, who, levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}, "repository removed", summary)
	})
	if err == nil && removed {
		db.rechecksQueued()
	}
	return removed, err
}

// sameKeys reports whether a and b hold the same keys, in any order and
// letter case.
func sameKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		x[i], y[i] = strings.ToLower(a[i]), strings.ToLower(b[i])
	}
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// RepoMove is a repository moved into a project, out of one, or from one
// to another, after its preview.
type RepoMove struct {
	Repo Repository
	// From is the project the preview found the repository in, To the one
	// it goes to; "" is "Not in a project". The move is refused with
	// ErrProjectsChanged when the repository isn't in From any more.
	From, To string
	Who      Who
	// Summary is the audit entries' text: the preview's lines, with any
	// "Looser:" lines.
	Summary string
	// Buckets, when set, rebuilds the usage buckets of the projects among
	// From and To that have a usage budget of their own, in the move's
	// transaction (RebuildBudgetBucketsTx), so their budgets count the
	// repository's usage where it is now.
	Buckets *MoveBuckets
	// Versions are the settings versions the preview read; the move is
	// refused with ErrProjectsChanged when any changed, under the same row
	// locks as the move.
	Versions []LevelVersions
}

// MoveBuckets is how a move rebuilds usage buckets.
type MoveBuckets struct {
	// Projects are the project IDs (From, To or both) with a usage budget
	// of their own; the others have no buckets to rebuild.
	Projects []string
	Counts   func(repo string) (*BudgetCount, error)
	Now      time.Time
}

// MovedRepo is one repository of a RepoMoves and the project the preview
// found it in ("" is "Not in a project").
type MovedRepo struct {
	Repo Repository
	From string
}

// RepoMoves is several repositories moved into one project (or one
// repository moved anywhere: MoveProjectRepo) after one preview.
type RepoMoves struct {
	Repos []MovedRepo
	// To is the project they go to; "" is "Not in a project" (one
	// repository only). MakeProjectWith sets it to the project it makes.
	To  string
	Who Who
	// Summary, Buckets and Versions are as in RepoMove.
	Summary  string
	Buckets  *MoveBuckets
	Versions []LevelVersions
}

// MoveProjectRepo moves a repository between projects (or into or out of one) in
// one transaction: it is refused unless the repository is in m.From now;
// it leaves From, joins To (the project's organization's repositories only,
// at most MaxProjectRepos), the settings version moves on, the repository
// is queued for a recheck, each project and the repository get an audit
// entry, and the budgets' buckets are rebuilt (m.Buckets).
func (db *DB) MoveProjectRepo(ctx context.Context, m RepoMove) error {
	return db.MoveProjectRepos(ctx, RepoMoves{Repos: []MovedRepo{{Repo: m.Repo, From: m.From}}, To: m.To,
		Who: m.Who, Summary: m.Summary, Buckets: m.Buckets, Versions: m.Versions})
}

// MoveProjectRepos is MoveProjectRepo for several repositories, all or
// none, in one transaction: the whole move is refused with
// ErrProjectsChanged unless every repository is in its From now and every
// version still holds.
func (db *DB) MoveProjectRepos(ctx context.Context, m RepoMoves) error {
	if err := m.check(); err != nil {
		return err
	}
	moved := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		moved, err = moveReposTx(ctx, tx, m)
		return err
	})
	if err == nil && moved {
		db.rechecksQueued()
	}
	return err
}

// check says what is wrong with m before anything is read.
func (m RepoMoves) check() error {
	if len(m.Repos) == 0 {
		return errors.New("No repository to move. Pick at least one.")
	}
	if m.To == "" && len(m.Repos) > 1 {
		return errors.New("Several repositories move into a project, not out of one. Name the project.")
	}
	for _, r := range m.Repos {
		if err := r.Repo.check(); err != nil {
			return err
		}
		if strings.EqualFold(r.From, m.To) {
			return errors.New("The repository is already there, so nothing moves. Pick another project.")
		}
	}
	if err := m.Who.check(); err != nil {
		return err
	}
	if m.Buckets != nil && (m.Buckets.Counts == nil || m.Buckets.Now.IsZero()) {
		return errors.New("Rebuilding usage buckets needs how reports count and the time")
	}
	return nil
}

// moveReposTx makes m in tx (see MoveProjectRepos).
func moveReposTx(ctx context.Context, tx pgx.Tx, m RepoMoves) (bool, error) {
	// Every project's row is locked, in a fixed order, so two moves at once
	// can't deadlock, and no project is deleted meanwhile.
	seen := map[string]bool{}
	var ids []string
	for _, id := range append([]string{m.To}, froms(m.Repos)...) {
		if id = strings.ToLower(id); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	got := map[string]Project{}
	for _, id := range ids {
		p, err := readProject(ctx, tx, id)
		if errors.Is(err, ErrProjectNotFound) {
			return false, ErrProjectsChanged
		}
		if err != nil {
			return false, err
		}
		for _, r := range m.Repos {
			if p.Host != r.Repo.Host || p.OwnerID != r.Repo.OwnerID {
				return false, &RefusedError{Msg: fmt.Sprintf("%s isn't in project %s's organization. A project holds its own organization's repositories only.", r.Repo.Name, p.Name)}
			}
		}
		if strings.EqualFold(id, m.To) {
			// Only where they go: a repository may always leave a project.
			for _, r := range m.Repos {
				if err := projectHolds(ctx, tx, p, r.Repo); err != nil {
					return false, err
				}
			}
		}
		got[id] = p
	}
	// Each repository's own membership row is locked in a fixed order too.
	order := slices.Clone(m.Repos)
	slices.SortFunc(order, func(a, b MovedRepo) int {
		return strings.Compare(RepoKey(a.Repo.Host, a.Repo.RepoID), RepoKey(b.Repo.Host, b.Repo.RepoID))
	})
	for i, r := range order {
		if i > 0 && RepoKey(r.Repo.Host, r.Repo.RepoID) == RepoKey(order[i-1].Repo.Host, order[i-1].Repo.RepoID) {
			return false, errors.New("A repository is listed twice. List each once.")
		}
		var cur string
		err := tx.QueryRow(ctx, `SELECT project_id::text FROM project_repos WHERE host = $1 AND repo_id = $2 FOR UPDATE`,
			r.Repo.Host, r.Repo.RepoID).Scan(&cur)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if !strings.EqualFold(cur, r.From) {
			return false, ErrProjectsChanged
		}
	}
	if err := checkVersions(ctx, tx, m.Versions); err != nil {
		return false, err
	}
	to := got[strings.ToLower(m.To)]
	for _, r := range order {
		if r.From != "" {
			if _, err := tx.Exec(ctx, `DELETE FROM project_repos WHERE host = $1 AND repo_id = $2`, r.Repo.Host, r.Repo.RepoID); err != nil {
				return false, err
			}
		}
	}
	if m.To != "" {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_repos WHERE project_id = $1`, to.ID).Scan(&n); err != nil {
			return false, err
		}
		if n+len(order) > MaxProjectRepos {
			if len(order) == 1 {
				return false, &RefusedError{Msg: fmt.Sprintf("Project %s already holds %d repositories, the most one project can hold. Remove one it no longer needs, or put %s in another project.", to.Name, MaxProjectRepos, order[0].Repo.Name)}
			}
			return false, &RefusedError{Msg: fmt.Sprintf("Project %s would hold more than %d repositories, the most one project can hold. Pick fewer, or remove ones it no longer needs.", to.Name, MaxProjectRepos)}
		}
		for _, r := range order {
			if _, err := tx.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ($1, $2, $3, $4)`,
				r.Repo.Host, r.Repo.RepoID, to.ID, r.Repo.Name); err != nil {
				// A repository in no project locks no row above: another move
				// of it got there first, so the preview is stale.
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "23505" {
					return false, ErrProjectsChanged
				}
				return false, err
			}
		}
	}
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return false, err
	}
	for _, r := range order {
		if err := queueRecheck(ctx, tx, levels.Repo, RepoKey(r.Repo.Host, r.Repo.RepoID), r.Repo.Name, v); err != nil {
			return false, err
		}
	}
	summary := strings.TrimSpace(m.Summary)
	if summary == "" {
		names := make([]string, len(m.Repos))
		for i, r := range m.Repos {
			names[i] = r.Repo.Name
		}
		if len(m.Repos) == 1 {
			summary = fmt.Sprintf("Moved %s from %s to %s.", names[0], projectLabel(got[strings.ToLower(m.Repos[0].From)]), projectLabel(to))
		} else {
			summary = fmt.Sprintf("Moved %s to %s.", strings.Join(names, ", "), projectLabel(to))
		}
	}
	// One entry for each project the move touches (no matter how many of
	// the repositories came from it), and one for each repository.
	for _, id := range ids {
		if err := addAudit(ctx, tx, m.Who, got[id].Ref(), "repository moved", summary); err != nil {
			return false, err
		}
	}
	for _, r := range order {
		if err := addAudit(ctx, tx, m.Who, levels.Ref{Kind: levels.Repo, ID: RepoKey(r.Repo.Host, r.Repo.RepoID), Name: r.Repo.Name}, "repository moved", summary); err != nil {
			return false, err
		}
	}
	if m.Buckets != nil {
		var scopes []BucketScope
		for _, id := range m.Buckets.Projects {
			p, ok := got[strings.ToLower(id)]
			if !ok {
				continue
			}
			rows, err := tx.Query(ctx, `SELECT repo_name FROM project_repos WHERE project_id = $1 ORDER BY lower(repo_name)`, p.ID)
			if err != nil {
				return false, err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return false, err
			}
			scopes = append(scopes, BucketScope{Level: BudgetLevel{Kind: BudgetProject, Key: p.ID}, Repos: names})
		}
		if len(scopes) > 0 {
			if err := RebuildBudgetBucketsTx(ctx, tx, scopes, m.Buckets.Counts, KeepUsageBuckets, m.Buckets.Now); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

// froms are the projects the repositories leave.
func froms(rs []MovedRepo) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.From
	}
	return out
}

// projectLabel is where a repository is, in the preview's words: project
// Mobile app, or "Not in a project".
func projectLabel(p Project) string {
	if p.ID == "" {
		return `"Not in a project"`
	}
	return "project " + p.Name
}

// ProjectRepos lists the repositories in a project (by their names), at most
// MaxProjectRepos.
func (db *DB) ProjectRepos(ctx context.Context, projectID string) ([]Repository, error) {
	if !isUUID(projectID) {
		return nil, ErrProjectNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT r.host, p.owner_id, r.repo_id, r.repo_name FROM project_repos r JOIN projects p ON p.id = r.project_id
		WHERE r.project_id = $1 ORDER BY lower(r.repo_name), r.repo_id LIMIT $2`, projectID, MaxProjectRepos)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Repository
	for rows.Next() {
		var r Repository
		if err := rows.Scan(&r.Host, &r.OwnerID, &r.RepoID, &r.Name); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// isUUID reports whether s is a UUID written as 8-4-4-4-12 hex digits.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// SettingsVersion reads the settings version counter.
func (db *DB) SettingsVersion(ctx context.Context) (int64, error) {
	var v int64
	err := db.pool.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&v)
	return v, err
}
