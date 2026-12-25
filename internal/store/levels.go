package store

// Settings at levels: organizations, projects and repositories, each with
// its own settings, a version per setting, history and an audit log
// (docs/design/projects/README.md, "Data": "Tables" and "Saving"). Every
// change is one database transaction during the request; a save that read
// an older version than the one stored is refused. The pages' saves of a
// repository's settings write its level (#2810); decisions read levels only
// once the switch is on (build step 6).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/levels"
)

// Limits on what the levels tables keep.
const (
	// HistoryKeep is how many earlier versions of one setting at one level
	// are kept.
	HistoryKeep = 20
	// AuditKeep is how long audit entries are kept.
	AuditKeep = 400 * 24 * time.Hour
	// MaxProjectName is the longest project name, in characters.
	MaxProjectName = 60
	// MaxProjects is the most projects one organization can have.
	MaxProjects = 1000
	// MaxProjectRepos is the most repositories one project can hold.
	MaxProjectRepos = 10000
	// DeletedProjectKeep is how long a deleted project is kept for "Undo the
	// delete".
	DeletedProjectKeep = 30 * 24 * time.Hour
	// maxSummary caps a history or audit summary, in characters.
	maxSummary = 500
	// maxDeletedPerRun caps how many deleted projects DeleteOldProjects
	// removes in one call, so one call stays short.
	maxDeletedPerRun = 500
)

// OrgKey is an organization's level key: its code host and the owner's
// stable ID there (never its login, which can change).
func OrgKey(host, ownerID string) string { return host + ":" + ownerID }

// RepoKey is a repository's level key: its code host and the repository's
// stable ID there (never its name, which can change).
func RepoKey(host, repoID string) string { return host + ":" + repoID }

// Who made a change: a person's account on the code host (its stable ID and
// login), ServerWho for the changes Mergepace makes on its own, or "code
// host" as the login with no ID.
type Who struct {
	ID    string
	Login string
}

// ServerID is the reserved account ID of ServerWho. It isn't an ID a code
// host gives (they have no ":"), and check refuses it, so no change made for
// a person can carry it: the audit tells the server from an account named
// "server" by it (IsServer).
const ServerID = "mergepace:server"

// ServerWho is who makes the changes Mergepace makes on its own.
var ServerWho = Who{ID: ServerID, Login: "server"}

// IsServer reports whether the change was Mergepace's own (ServerWho), not
// a person's.
func (w Who) IsServer() bool { return w.ID == ServerID }

// check refuses a change with no one who made it, or one claiming to be
// the server's.
func (w Who) check() error {
	if w.ID == "" && w.Login == "" {
		return errors.New("A change needs who made it. Sign in again.")
	}
	if w.IsServer() {
		return errors.New("Only Mergepace itself makes changes as the server. Sign in with your own account.")
	}
	return nil
}

// Repository names one repository by its code host's stable IDs, with the
// names people see.
type Repository struct {
	Host       string
	OwnerID    string
	RepoID     string
	OwnerLogin string // for display: "fabrikam"
	Name       string // for display: "fabrikam/app"
}

func (r Repository) check() error {
	if r.Host == "" || r.OwnerID == "" || r.RepoID == "" {
		return errors.New("A repository needs its code host, owner ID and repository ID. Read them from the code host again.")
	}
	return nil
}

// StoredLevel is one level as stored, with the version of each setting the
// level has a row for (a setting with no row has version 0). A save sends
// the versions it read.
type StoredLevel struct {
	Level    levels.Level
	Versions map[levels.Setting]int64
}

// Version is the stored version of setting s at this level (0: never set).
func (l *StoredLevel) Version(s levels.Setting) int64 {
	if l == nil {
		return 0
	}
	return l.Versions[s]
}

// StoredChain is a repository's levels as stored: its organization, its
// project (nil when it is in none) and itself, read in one snapshot, with
// the settings version counter read before the rows.
type StoredChain struct {
	Org, Project, Repo *StoredLevel
	// Slug is the address of the workspace the Org
	// level's code account is linked to (#5505), read with the chain: links
	// to the organization's pages are built from it, never from the
	// account's login, which another organization may later be named
	// after. "" when the code account is linked to no organization.
	Slug string
	// Workspace is that workspace's name, "" when linked to none (#682).
	Workspace string
	// SettingsVersion is the counter as it was before the rows were read, so
	// a cache entry made from them is never newer than its version.
	SettingsVersion int64
	// Shared are the workspace budgets the repository counts in
	// (readRepoWorkspaceBudgets): its budgets in force add them after its
	// project's place (#805). Read only for a repository's chain.
	Shared []WorkspaceBudget
	// Kept is the repository's saved row (repo_settings) when the one-time
	// copy gave it up (#2838): its settings stay in force from the row
	// until a later start copies it. nil when there is none: the copy moved
	// it, never tried it, or the repository has no saved row.
	Kept *KeptRow
}

// KeptRow is a saved row the one-time copy gave up, read with the chain:
// the one saved for the repository's ID, or else one saved under its name
// with no ID. Unreadable when this copy can't read it (fail closed).
type KeptRow struct {
	Name string // the row's key, lower-case owner/name
	SavedSettings
}

// Chain is the levels for levels.Resolve.
func (c StoredChain) Chain() levels.Chain {
	lv := func(s *StoredLevel) *levels.Level {
		if s == nil {
			return nil
		}
		l := s.Level
		return &l
	}
	return levels.Chain{Org: lv(c.Org), Project: lv(c.Project), Repo: lv(c.Repo)}
}

// ReadChain reads repo's organization, project and own settings, with
// their versions, in one consistent snapshot.
func (db *DB) ReadChain(ctx context.Context, repo Repository) (StoredChain, error) {
	if err := repo.check(); err != nil {
		return StoredChain{}, err
	}
	var out StoredChain
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = readChainTx(ctx, tx, repo)
		return err
	})
	if err != nil {
		return StoredChain{}, err
	}
	return out, nil
}

// readChainTx is ReadChain within tx.
func readChainTx(ctx context.Context, tx pgx.Tx, repo Repository) (StoredChain, error) {
	var out StoredChain
	if err := tx.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&out.SettingsVersion); err != nil {
		return StoredChain{}, err
	}
	var err error
	out.Org, err = orgLevel(ctx, tx, repo.Host, repo.OwnerID, repo.OwnerLogin, &out)
	if err != nil {
		return StoredChain{}, err
	}
	out.Repo = &StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}}}
	// One parent per level (docs/design/orgs, "Levels and values"): the
	// project applies only when it is in the organization the
	// repository's code account is linked to. A project of another
	// organization (the repository was transferred, or its code account
	// unlinked) doesn't apply, and a repository whose code account is
	// linked to no organization has no project (nor organization values:
	// orgSettingsKey finds no rows for it).
	var pid, pname string
	err = tx.QueryRow(ctx, `SELECT p.id::text, p.name FROM project_repos r JOIN projects p ON p.id = r.project_id
		JOIN workspace_sources l ON l.org_id = p.org_id AND l.host = $1 AND l.owner_id = $3
		WHERE r.host = $1 AND r.repo_id = $2`, repo.Host, repo.RepoID, repo.OwnerID).Scan(&pid, &pname)
	switch {
	case err == nil:
		out.Project = &StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Project, ID: pid, Name: pname}}}
	case !errors.Is(err, pgx.ErrNoRows):
		return StoredChain{}, err
	}
	for _, l := range []*StoredLevel{out.Org, out.Project, out.Repo} {
		if l == nil {
			continue
		}
		if err := readLevel(ctx, tx, l); err != nil {
			return StoredChain{}, err
		}
	}
	if out.Shared, err = readRepoWorkspaceBudgets(ctx, tx, repo); err != nil {
		return StoredChain{}, err
	}
	out.Kept, err = readKept(ctx, tx, repo)
	if err != nil {
		return StoredChain{}, err
	}
	return out, nil
}

// ReadOrgChain reads an organization's own settings (host, ownerID), with
// their versions, as a chain with only its Org level: for reading and
// changing the organization's level itself (the settings API, #215). The
// name is the one the organization was last seen with (orgs), else
// ownerLogin.
func (db *DB) ReadOrgChain(ctx context.Context, host, ownerID, ownerLogin string) (StoredChain, error) {
	if host == "" || ownerID == "" {
		return StoredChain{}, errors.New("An organization needs its code host and owner ID. Read them from the code host again.")
	}
	var out StoredChain
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&out.SettingsVersion); err != nil {
			return err
		}
		org, err := orgLevel(ctx, tx, host, ownerID, ownerLogin, &out)
		if err != nil {
			return err
		}
		out.Org = org
		return readLevel(ctx, tx, out.Org)
	})
	if err != nil {
		return StoredChain{}, err
	}
	return out, nil
}

// ReadProjectChain reads a project's own settings and its organization's,
// with their versions, in one snapshot: a chain with Org and Project and no
// Repo, and the project. ErrProjectNotFound when there is no such project.
// The organization's name is the one it was last seen with (orgs), else "".
func (db *DB) ReadProjectChain(ctx context.Context, id string) (StoredChain, Project, error) {
	if !isUUID(id) {
		return StoredChain{}, Project{}, ErrProjectNotFound
	}
	var out StoredChain
	var p Project
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&out.SettingsVersion); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id::text, host, owner_id, name, made_by_id, made_by_login, made_at FROM projects WHERE id = $1`, id).
			Scan(&p.ID, &p.Host, &p.OwnerID, &p.Name, &p.MadeBy.ID, &p.MadeBy.Login, &p.MadeAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProjectNotFound
		}
		if err != nil {
			return err
		}
		if out.Org, err = orgLevel(ctx, tx, p.Host, p.OwnerID, "", &out); err != nil {
			return err
		}
		out.Project = &StoredLevel{Level: levels.Level{Ref: p.Ref()}}
		for _, l := range []*StoredLevel{out.Org, out.Project} {
			if err := readLevel(ctx, tx, l); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return StoredChain{}, Project{}, err
	}
	return out, p, nil
}

// orgLevel is the organization (host, ownerID) as an empty level, named as
// it was last seen (orgs), else fallback. The slug and name of the workspace
// its code account is linked to ("" when none) go into out: one read.
func orgLevel(ctx context.Context, tx pgx.Tx, host, ownerID, fallback string, out *StoredChain) (*StoredLevel, error) {
	var login string
	err := tx.QueryRow(ctx, `SELECT COALESCE(h.owner_login, ''), COALESCE(o.slug, ''), COALESCE(o.name, '')
		FROM (SELECT 1) x
		LEFT JOIN host_owners h ON h.host = $1 AND h.owner_id = $2
		LEFT JOIN workspace_sources l ON l.host = $1 AND l.owner_id = $2
		LEFT JOIN workspaces o ON o.id = l.org_id`, host, ownerID).Scan(&login, &out.Slug, &out.Workspace)
	if err != nil {
		return nil, err
	}
	name := fallback
	if login != "" {
		name = login
	}
	return &StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID), Name: name}}}, nil
}

// givenUpJoin joins a given-up try t (not copied since) to the saved row s
// it gave up: by the repository's stable ID once the try is linked to it
// (linkGivenUp), so a rename (RenameRepo moves the row, not the try) keeps
// them together and a later repository under the old name isn't taken for
// it; by name only while the try has no ID ("-": none can be known, it
// joins nothing).
const givenUpJoin = `levels_copy_tries t JOIN repo_settings s
	ON (t.repo_id = '' AND t.repo = s.repo) OR (t.repo_id NOT IN ('', '-') AND t.host = s.host AND t.repo_id = s.repo_id)
	WHERE t.given_up_at IS NOT NULL AND t.copied_at IS NULL`

// linkGivenUp links each given-up try with no ID yet (name only: all of
// them when name is "") to the stable ID of the row saved under its name,
// so it follows that row through a rename. A try whose name has no saved
// row any more (renamed or deleted before it was linked) gets "-": which
// row it was can't be known, and a row saved later under that name is
// another repository's, never kept for it.
func linkGivenUp(ctx context.Context, tx pgx.Tx, name string) error {
	if _, err := tx.Exec(ctx, `UPDATE levels_copy_tries t SET host = s.host, repo_id = s.repo_id
		FROM repo_settings s
		WHERE t.repo = s.repo AND ($1 = '' OR t.repo = $1) AND t.given_up_at IS NOT NULL AND t.copied_at IS NULL
			AND t.repo_id = '' AND s.host <> '' AND s.repo_id NOT IN ('', '-')`, name); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE levels_copy_tries t SET repo_id = '-'
		WHERE ($1 = '' OR t.repo = $1) AND t.given_up_at IS NOT NULL AND t.copied_at IS NULL AND t.repo_id = ''
			AND NOT EXISTS (SELECT 1 FROM repo_settings s WHERE s.repo = t.repo)`, name)
	return err
}

// LinkGivenUp links every given-up try not linked yet to its saved row's
// stable ID (linkGivenUp): for tries given up before tries were linked when
// given up. The copy runs it at each start before trying them again.
func (db *DB) LinkGivenUp(ctx context.Context) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error { return linkGivenUp(ctx, tx, "") })
}

// GivenUpRows maps each repository the copy gave up (and hasn't copied
// since), by the name its try was saved under, to the name its saved row
// has now: another one after a rename.
func (db *DB) GivenUpRows(ctx context.Context) (map[string]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT t.repo, s.repo FROM `+givenUpJoin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tried, now string
		if err := rows.Scan(&tried, &now); err != nil {
			return nil, err
		}
		out[tried] = now
	}
	return out, rows.Err()
}

// readKept reads repo's saved row inside tx when the one-time copy gave it
// up and hasn't copied it since (givenUpJoin): the row saved for repo's ID,
// or else the one saved under its name with no ID. nil when there is none.
func readKept(ctx context.Context, tx pgx.Tx, repo Repository) (*KeptRow, error) {
	var name, host, id string
	var b []byte
	var v int64
	err := tx.QueryRow(ctx, `SELECT s.repo, s.settings, s.host, s.repo_id, s.version
		FROM `+givenUpJoin+`
			AND ((s.host = $1 AND s.repo_id = $2) OR (s.repo = lower($3) AND s.repo_id = ''))
		ORDER BY s.repo_id = '', s.repo LIMIT 1`, repo.Host, repo.RepoID, repo.Name).Scan(&name, &b, &host, &id, &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st, ok := readSettingsRow(name, b, host, id)
	if !ok {
		return &KeptRow{Name: name, SavedSettings: SavedSettings{Version: v, Unreadable: true}}, nil
	}
	return &KeptRow{Name: name, SavedSettings: SavedSettings{Settings: st, Version: v}}, nil
}

// readLevel fills l's settings and versions from level_settings, with the
// values the workspace set on a repository (readWorkspaceValue). A setting
// this binary doesn't know (written by a newer one) is left out; a value
// that can't be read is an error, never dropped (dropping it could loosen a
// rule).
func readLevel(ctx context.Context, tx pgx.Tx, l *StoredLevel) error {
	key, err := orgSettingsKey(ctx, tx, l.Level.Ref)
	if err != nil {
		return err
	}
	// copied: the project a value the workspace set here was copied from
	// (migration 0216), with its name now, or as it was deleted.
	rows, err := tx.Query(ctx, `SELECT ls.setting, ls.value, ls.lock, ls.version, ls.workspace_set_by, ls.workspace_value, ls.workspace_lock,
			ls.workspace_from, coalesce(p.name, d.name, '')
		FROM level_settings ls
		LEFT JOIN projects p ON p.id = `+copiedFromID+`
		LEFT JOIN deleted_projects d ON d.id = `+copiedFromID+`
		WHERE ls.level_kind = $1 AND ls.level_key = $2`,
		string(l.Level.Ref.Kind), key)
	if err != nil {
		return err
	}
	defer rows.Close()
	l.Level.Settings = map[levels.Setting]levels.Entry{}
	l.Versions = map[levels.Setting]int64{}
	for rows.Next() {
		var name, lock, wsBy, wsLock, copied, copiedName string
		var raw, wsRaw []byte
		var version int64
		if err := rows.Scan(&name, &raw, &lock, &version, &wsBy, &wsRaw, &wsLock, &copied, &copiedName); err != nil {
			return err
		}
		s := levels.Setting(name)
		d, ok := levels.Lookup(s)
		if !ok {
			continue
		}
		e := levels.Entry{Lock: levels.Lock(lock)}
		if raw != nil {
			v, err := decodeValue(d, raw)
			if err != nil {
				return fmt.Errorf("The saved value of %s at %s %s can't be read (%v). Set it again.", s, l.Level.Ref.Kind, l.Level.Ref.Name, err)
			}
			e.Value = v
		}
		if e.Workspace, err = readWorkspaceValue(l.Level.Ref, d, wsBy, wsRaw, wsLock); err != nil {
			return err
		}
		if e.Workspace != nil && copied != "" {
			e.Workspace.CopiedFrom = &levels.Ref{Kind: levels.Project, ID: copied, Name: cmp.Or(copiedName, goneProjectName)}
		}
		l.Versions[s] = version
		if e.IsSet() || (e.Lock != "" && e.Lock != levels.Open) || e.Workspace != nil {
			l.Level.Settings[s] = e
		}
	}
	return rows.Err()
}

// copiedFromID is level_settings.workspace_from (ls) as a project's ID, so
// the join uses the projects' primary key; NULL when it names none.
const copiedFromID = `(CASE WHEN ls.workspace_from ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN ls.workspace_from::uuid END)`

// decodeValue reads a stored value into the setting's Go type.
func decodeValue(d levels.Def, raw []byte) (any, error) {
	p := reflect.New(d.Type())
	if err := json.Unmarshal(raw, p.Interface()); err != nil {
		return nil, err
	}
	return p.Elem().Interface(), nil
}

// Op is what a change does to one setting at one level.
type Op int

// The changes.
const (
	// SetValue sets the level's own value (Change.Value), keeping its lock.
	SetValue Op = iota
	// UseParent removes the level's own value ("Use the [parent] value"),
	// keeping its lock: the setting follows the level above again.
	UseParent
	// SetLock locks, unlocks or makes "only stricter" (Change.Lock), keeping
	// the level's value; with Change.Value, it also sets the value in the
	// same change (a lock needs a value at its level: the value in force
	// there is copied when the level sets none).
	SetLock
)

// Change is one change to one setting at one level.
type Change struct {
	Setting levels.Setting
	Op      Op
	Value   any         // SetValue (and SetLock, optional): the new value, in the setting's Go type
	Lock    levels.Lock // SetLock: the new lock
	// Version is the setting's version the change was made from (from
	// ReadChain; 0 when it had none). A newer stored version refuses the
	// change.
	Version int64
	// Summary is the one line history and the audit log show ("Agents at
	// the same time: 1 to 3, was 1 to 2"). Never a secret.
	Summary string
}

// ConflictError is a change refused because the setting changed since it
// was read.
type ConflictError struct {
	Setting   levels.Setting
	Level     levels.Ref
	ChangedAt time.Time
}

func (e *ConflictError) Error() string {
	if e.ChangedAt.IsZero() {
		// The setting has no row (it was read with a version it never had):
		// there is no time to show.
		return "This changed since you read it. Reload to see the latest, then make your change again."
	}
	return fmt.Sprintf("Someone else changed this at %s. Reload to see their change, then make yours again.", e.ChangedAt.UTC().Format("15:04"))
}

// Save makes changes at one level in one transaction: all of them or none.
// Each is checked against the version it was read at, and against the
// level's rules (levels.Level.Validate). Every change that changes
// something bumps its setting's version, adds a history row (the last
// HistoryKeep are kept) and an audit entry; the settings version counter is
// bumped once. A change that leaves the value and lock as they are does
// nothing. It returns the counter after the save.
func (db *DB) Save(ctx context.Context, level levels.Ref, who Who, changes []Change) (int64, error) {
	if err := who.check(); err != nil {
		return 0, err
	}
	return db.save(ctx, level, who, nil, changes, nil)
}

// BucketRebuild asks a save to rebuild the level's usage buckets when it
// sets the level's first usage budget or changes a budget's window or what
// it counts (SaveRebuilding), so the new budget starts from the usage
// already reported.
type BucketRebuild struct {
	// Counts says how each repository's reports count (BudgetCount).
	Counts func(repo string) (*BudgetCount, error)
	Now    time.Time
}

// SaveRebuilding is Save (at repo's level, noting repo, when it is not nil)
// that also rebuilds the level's usage buckets (RebuildBudgetBucketsTx) in
// the same transaction when a change sets the level's first usage budget
// or changes a budget's window or tier. The save and the rebuild commit or
// fail together: when the reports can't be read the save is refused.
func (db *DB) SaveRebuilding(ctx context.Context, level levels.Ref, who Who, repo *Repository, changes []Change, b *BucketRebuild) (int64, error) {
	if err := who.check(); err != nil {
		return 0, err
	}
	if repo != nil {
		if err := repo.check(); err != nil {
			return 0, err
		}
		level = levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}
	}
	return db.save(ctx, level, who, repo, changes, b)
}

// SaveRepo is Save at repo's level, noting its owner's ID and its name on
// the rows it writes, so a lock above lists the repository among the
// levels below it (LevelsBelow).
func (db *DB) SaveRepo(ctx context.Context, repo Repository, who Who, changes []Change) (int64, error) {
	if err := who.check(); err != nil {
		return 0, err
	}
	if err := repo.check(); err != nil {
		return 0, err
	}
	level := levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}
	return db.save(ctx, level, who, &repo, changes, nil)
}

// SaveAsServer is Save for a change Mergepace makes on its own (ServerWho),
// such as starting a new repository in Watch only with the Small preset:
// at a repository's level only, never an organization's or a project's.
// The caller makes only changes that are stricter than what it replaces.
func (db *DB) SaveAsServer(ctx context.Context, level levels.Ref, changes []Change) (int64, error) {
	if level.Kind != levels.Repo {
		return 0, errors.New("Mergepace changes settings on its own only at a repository.")
	}
	return db.save(ctx, level, ServerWho, nil, changes, nil)
}

// SaveRepoAsServer is SaveAsServer at repo's level, noting its owner's ID
// and its name on the rows it writes as SaveRepo does, so a lock above
// lists the repository among the levels below it (LevelsBelow).
func (db *DB) SaveRepoAsServer(ctx context.Context, repo Repository, changes []Change) (int64, error) {
	if err := repo.check(); err != nil {
		return 0, err
	}
	level := levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}
	return db.save(ctx, level, ServerWho, &repo, changes, nil)
}

// rowOwner is what a repository's rows note of it: its owner's ID and its
// owner/name ("" when not known).
type rowOwner struct {
	ownerID, name string
}

// repoRowOwner is what a save at a repository's level notes on its rows:
// repo's when given (SaveRepo), else what its rows already note, else its
// project's owner; its name is the level's.
func repoRowOwner(ctx context.Context, tx pgx.Tx, level levels.Ref, repo *Repository) (rowOwner, error) {
	if level.Kind != levels.Repo {
		return rowOwner{}, nil
	}
	if repo != nil {
		return rowOwner{ownerID: repo.OwnerID, name: repo.Name}, nil
	}
	o := rowOwner{name: level.Name}
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT owner_id FROM level_settings WHERE level_kind = 'repo' AND level_key = $1 AND owner_id <> '' LIMIT 1),
		(SELECT p.owner_id FROM project_repos r JOIN projects p ON p.id = r.project_id WHERE r.host || ':' || r.repo_id = $1), '')`, level.ID).Scan(&o.ownerID)
	return o, err
}

// ErrProjectNoBudgets refuses a project's usage budgets: a project's
// shared budget became a workspace budget for the same repositories
// (#805), and a project takes no new one (docs/design/workspace/README.md,
// "API and MCP").
var ErrProjectNoBudgets = errors.New("Projects no longer hold settings: set it on the workspace or the repository.")

// ErrProjectNoSettings refuses any setting at a project, in the same
// sentence: a project's settings, rules for agents and pauses were copied
// onto its repositories (migration 0216, #326), and a project takes no new
// one.
var ErrProjectNoSettings = ErrProjectNoBudgets

func (db *DB) save(ctx context.Context, level levels.Ref, who Who, repo *Repository, changes []Change, rebuild *BucketRebuild) (int64, error) {
	if err := checkLevel(level); err != nil {
		return 0, err
	}
	level = storedRef(level)
	if len(changes) == 0 {
		return 0, errors.New("Nothing to save.")
	}
	seen := map[levels.Setting]bool{}
	if level.Kind == levels.Project {
		return 0, ErrProjectNoSettings
	}
	for _, c := range changes {
		if seen[c.Setting] {
			return 0, fmt.Errorf("%s is changed twice in one save. Change it once.", c.Setting)
		}
		seen[c.Setting] = true
	}
	// The same order in every save, so two saves never wait on each other.
	sorted := append([]Change(nil), changes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Setting < sorted[j].Setting })
	var version int64
	queued := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		queued = false
		owner, err := repoRowOwner(ctx, tx, level, repo)
		if err != nil {
			return err
		}
		key, err := orgSettingsKeyMaking(ctx, tx, level)
		if err != nil {
			return err
		}
		changed, decides, buckets := false, false, false
		for _, c := range sorted {
			var before []byte
			if rebuild != nil && c.Setting == levels.UsageBudgets {
				// The version check in applyChange makes this the value
				// the change was made over.
				err := tx.QueryRow(ctx, `SELECT value FROM level_settings WHERE level_kind = $1 AND level_key = $2 AND setting = $3`,
					string(level.Kind), key, string(c.Setting)).Scan(&before)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			did, err := applyChange(ctx, tx, level, key, who, owner, c)
			if err != nil {
				return err
			}
			if did && rebuild != nil && c.Setting == levels.UsageBudgets && budgetsNeedRebuild(before, c) {
				buckets = true
			}
			changed = changed || did
			decides = decides || did && levels.ChangesDecisions(c.Setting)
		}
		if !changed {
			return tx.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&version)
		}
		if err := bumpVersion(ctx, tx, &version); err != nil {
			return err
		}
		if buckets {
			if err := rebuildSavedLevel(ctx, tx, level, rebuild); err != nil {
				return fmt.Errorf("the usage already reported couldn't be counted for the new budget: %w", err)
			}
		}
		if !decides {
			return nil // no merge decision reads what changed
		}
		queued = true
		return queueLevelRecheck(ctx, tx, level, version)
	})
	if err == nil && queued {
		db.rechecksQueued()
	}
	return version, err
}

// SetSetting sets one setting's value at a level (see Save).
func (db *DB) SetSetting(ctx context.Context, level levels.Ref, who Who, s levels.Setting, value any, version int64, summary string) (int64, error) {
	return db.Save(ctx, level, who, []Change{{Setting: s, Op: SetValue, Value: value, Version: version, Summary: summary}})
}

// UseParentValue removes one setting's value at a level, so it follows the
// level above (see Save).
func (db *DB) UseParentValue(ctx context.Context, level levels.Ref, who Who, s levels.Setting, version int64, summary string) (int64, error) {
	return db.Save(ctx, level, who, []Change{{Setting: s, Op: UseParent, Version: version, Summary: summary}})
}

// LockSetting sets one setting's lock at a level (see Save).
func (db *DB) LockSetting(ctx context.Context, level levels.Ref, who Who, s levels.Setting, lock levels.Lock, version int64, summary string) (int64, error) {
	return db.Save(ctx, level, who, []Change{{Setting: s, Op: SetLock, Lock: lock, Version: version, Summary: summary}})
}

// storedRef is level with its key as stored: a project's key is its ID as
// PostgreSQL prints a uuid (lower case).
func storedRef(level levels.Ref) levels.Ref {
	if level.Kind == levels.Project {
		level.ID = strings.ToLower(level.ID)
	}
	return level
}

// checkLevel refuses a level that isn't stored here.
func checkLevel(level levels.Ref) error {
	switch level.Kind {
	case levels.Org, levels.Project, levels.Repo:
	case levels.Server:
		return errors.New("The server's settings are in its file (.mergepace.yml); whoever runs the server changes them there.")
	default:
		return fmt.Errorf("Unknown level kind %q: use org, project or repo.", level.Kind)
	}
	if level.ID == "" {
		return errors.New("A level needs its key. Read it again from the code host.")
	}
	return nil
}

// applyChange makes one change inside tx, to level's rows kept under key
// (orgSettingsKey). It reports whether anything changed.
func applyChange(ctx context.Context, tx pgx.Tx, level levels.Ref, key string, who Who, owner rowOwner, c Change) (bool, error) {
	if level.Kind == levels.Project {
		return false, ErrProjectNoSettings
	}
	d, ok := levels.Lookup(c.Setting)
	if !ok {
		// Only known settings are stored: none of them holds a secret.
		return false, fmt.Errorf("Unknown setting %q. It can't be saved.", c.Setting)
	}
	var (
		before     []byte
		beforeLock = string(levels.Open)
		version    int64
		changedAt  time.Time
	)
	err := tx.QueryRow(ctx, `SELECT value, lock, version, updated_at FROM level_settings
		WHERE level_kind = $1 AND level_key = $2 AND setting = $3 FOR UPDATE`,
		string(level.Kind), key, string(c.Setting)).Scan(&before, &beforeLock, &version, &changedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if version != c.Version {
		return false, &ConflictError{Setting: c.Setting, Level: level, ChangedAt: changedAt}
	}
	// The entry after the change.
	e := levels.Entry{Lock: levels.Lock(beforeLock)}
	if before != nil {
		v, err := decodeValue(d, before)
		if err != nil {
			return false, fmt.Errorf("The saved value of %s at %s %s can't be read (%v). Use the parent value, then set it again.", c.Setting, level.Kind, level.Name, err)
		}
		e.Value = v
	}
	switch c.Op {
	case SetValue:
		if c.Value == nil {
			return false, fmt.Errorf("No value for %s. To follow the level above, use the parent value instead.", c.Setting)
		}
		e.Value = c.Value
	case UseParent:
		e.Value = nil
	case SetLock:
		e.Lock = c.Lock
		if e.Lock == "" {
			e.Lock = levels.Open
		}
		if c.Value != nil {
			e.Value = c.Value
		}
	default:
		return false, fmt.Errorf("Unknown change to %s.", c.Setting)
	}
	if level.Kind != levels.Repo && e.Lock != levels.Open && e.Value == nil {
		// A lock needs a value at its level (the projects design, "Locks"):
		// one without would lock whatever the levels above set later.
		if c.Op == UseParent {
			return false, UseParentUnderOwnLock(level, d.Name)
		}
		return false, lockNeedsValueError{fmt.Sprintf("A lock needs a value at its level: set %s here first, then lock it.", d.Name)}
	}
	check := e
	if c.Op == SetLock && c.Value == nil {
		// A lock-only change keeps the saved value as it is, so none of the
		// value's checks run (ranges, merge rules, hidden characters): it
		// was checked when it was set and is checked again when read, and
		// checks added since (hidden characters, #1992) apply only to new
		// text, as on the Settings page (NewHidden), so the lock can change
		// without typing the value again (#2017).
		check.Value = nil
	}
	if err := (levels.Level{Ref: level, Settings: map[levels.Setting]levels.Entry{c.Setting: check}}).Validate(); err != nil {
		return false, err
	}
	var after []byte
	if e.Value != nil {
		if after, err = json.Marshal(e.Value); err != nil {
			return false, fmt.Errorf("The value of %s can't be saved (%v). Set it again.", c.Setting, err)
		}
	}
	if same, err := sameEntry(ctx, tx, before, after, beforeLock, string(e.Lock)); err != nil || same {
		return false, err
	}
	next := version + 1
	var tag pgconn.CommandTag
	if version == 0 {
		// No row yet: a parallel save that also saw none makes one first,
		// and this one is refused like any other newer version.
		tag, err = tx.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version, updated_by_id, updated_by_login, updated_at, owner_id, repo_name)
			VALUES ($1, $2, $3, $4, $5, 1, $6, $7, now(), $8, $9) ON CONFLICT DO NOTHING`,
			string(level.Kind), key, string(c.Setting), jsonArg(after), string(e.Lock), who.ID, who.Login, owner.ownerID, owner.name)
	} else {
		// What isn't known now keeps what the row noted.
		tag, err = tx.Exec(ctx, `UPDATE level_settings SET value = $4, lock = $5, version = $6, updated_by_id = $7, updated_by_login = $8, updated_at = now(),
				owner_id = CASE WHEN $10 <> '' THEN $10 ELSE owner_id END, repo_name = CASE WHEN $11 <> '' THEN $11 ELSE repo_name END
			WHERE level_kind = $1 AND level_key = $2 AND setting = $3 AND version = $9`,
			string(level.Kind), key, string(c.Setting), jsonArg(after), string(e.Lock), next, who.ID, who.Login, version, owner.ownerID, owner.name)
	}
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		// Made or changed by a parallel save since this one read it.
		if err := tx.QueryRow(ctx, `SELECT updated_at FROM level_settings WHERE level_kind = $1 AND level_key = $2 AND setting = $3`,
			string(level.Kind), key, string(c.Setting)).Scan(&changedAt); err != nil {
			return false, err
		}
		return false, &ConflictError{Setting: c.Setting, Level: level, ChangedAt: changedAt}
	}
	summary := oneLine(c.Summary)
	if _, err := tx.Exec(ctx, `INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, at, summary)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now(), $9)`,
		string(level.Kind), key, string(c.Setting), next, jsonArg(before), beforeLock, who.ID, who.Login, summary); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM level_settings_history WHERE level_kind = $1 AND level_key = $2 AND setting = $3
		AND version <= $4`, string(level.Kind), key, string(c.Setting), next-HistoryKeep); err != nil {
		return false, err
	}
	return true, addAudit(ctx, tx, who, level, string(c.Setting), summary)
}

// capitalLevel is "Organization fabrikam", "Project Mobile app" or
// "Repository fabrikam/app".
// ErrLockNeedsValue is what errors.Is matches for a change refused
// because a lock needs a value at its level (the projects design,
// "Locks"): a lock without one, or "Use the parent value" at the level
// that locks. Its Error() is the refusal's sentence, saying what to do.
var ErrLockNeedsValue = errors.New("A lock needs a value at its level.")

// lockNeedsValueError is a refusal that is ErrLockNeedsValue, in its own
// words.
type lockNeedsValueError struct{ msg string }

func (e lockNeedsValueError) Error() string        { return e.msg }
func (e lockNeedsValueError) Is(target error) bool { return target == ErrLockNeedsValue }

// UseParentUnderOwnLock is the refusal of "Use the parent value" at a
// level (not a repository) that locks the setting named name: it is
// ErrLockNeedsValue.
func UseParentUnderOwnLock(level levels.Ref, name string) error {
	return lockNeedsValueError{fmt.Sprintf("%s locks %s, and a lock needs a value here. Unlock it first, then use the level above's value.", capitalLevel(level), name)}
}

func capitalLevel(r levels.Ref) string {
	switch r.Kind {
	case levels.Org:
		return "Organization " + r.Name
	case levels.Project:
		return "Project " + r.Name
	}
	return "Repository " + r.Name
}

// sameEntry reports whether a change leaves the stored value and lock as
// they are (values compared as JSON, ignoring spacing and key order).
func sameEntry(ctx context.Context, tx pgx.Tx, before, after []byte, beforeLock, afterLock string) (bool, error) {
	if beforeLock != afterLock || (before == nil) != (after == nil) {
		return false, nil
	}
	if before == nil {
		return true, nil
	}
	var same bool
	err := tx.QueryRow(ctx, `SELECT $1::jsonb = $2::jsonb`, string(before), string(after)).Scan(&same)
	return same, err
}

// jsonArg passes a JSON value, or SQL NULL for none.
func jsonArg(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

// bumpVersion adds one to the settings version counter.
func bumpVersion(ctx context.Context, tx pgx.Tx, out *int64) error {
	if err := tx.QueryRow(ctx, `UPDATE settings_version SET version = version + 1 RETURNING version`).Scan(out); err != nil {
		return err
	}
	// The other copies read the counter when told (delivered at commit).
	return notifyChangedTx(ctx, tx, ChangedSettings)
}

// MakeProjectWith is MakeProject that also moves repositories into the new
// project, in the same transaction (moves.To is ignored): the project is
// made only if the whole move holds (MoveProjectRepos).
func (db *DB) MakeProjectWith(ctx context.Context, host, ownerID, orgName, name string, who Who, moves *RepoMoves) (Project, error) {
	name, err := projectName(name)
	if err != nil {
		return Project{}, err
	}
	if err := who.check(); err != nil {
		return Project{}, err
	}
	if host == "" || ownerID == "" {
		return Project{}, errors.New("A project needs its organization's code host and owner ID. Read them from the code host again.")
	}
	id, err := newUUIDv7(time.Now())
	if err != nil {
		return Project{}, err
	}
	p := Project{ID: id, Host: host, OwnerID: ownerID, Name: name, MadeBy: who}
	var mv RepoMoves
	if moves != nil {
		mv = *moves
		mv.To = p.ID
		if err := mv.check(); err != nil {
			return Project{}, err
		}
	}
	moved := false
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// One organization's projects are counted under its own lock, so two
		// makes at once can't pass the cap together.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "projects:"+OrgKey(host, ownerID)); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE host = $1 AND owner_id = $2`, host, ownerID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxProjects {
			return &RefusedError{Msg: fmt.Sprintf("This organization already has %d projects, the most it can have. Delete one it no longer needs, then make this one.", MaxProjects)}
		}
		// In the organization the code account is linked to (one is made
		// for it when it has none).
		orgID, ensureErr := ensureWorkspace(ctx, tx, host, ownerID, orgName)
		if ensureErr != nil {
			return ensureErr
		}
		if err := tx.QueryRow(ctx, `INSERT INTO projects (id, host, owner_id, name, made_by_id, made_by_login, made_at, org_id)
			VALUES ($1, $2, $3, $4, $5, $6, now(), $7) RETURNING made_at`, id, host, ownerID, name, who.ID, who.Login, orgID).Scan(&p.MadeAt); err != nil {
			return nameErr(err, name)
		}
		org := levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID), Name: orgName}
		if err := addAudit(ctx, tx, who, org, "project made", fmt.Sprintf("Made project %s.", name)); err != nil {
			return err
		}
		if err := addAudit(ctx, tx, who, p.Ref(), "project made", fmt.Sprintf("Made project %s.", name)); err != nil {
			return err
		}
		if moves == nil {
			return nil
		}
		var err error
		moved, err = moveReposTx(ctx, tx, mv)
		return err
	})
	if err != nil {
		return Project{}, err
	}
	if moved {
		db.rechecksQueued()
	}
	return p, nil
}
