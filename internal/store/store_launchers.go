package store

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// ErrStartIDTaken is returned by AddStart when the repository already has a
// start with that ID: make a new ID and try again.
var ErrStartIDTaken = errors.New("this repository already has a start with that ID; make a new one with launcher.NewStartID")

// KeepStarts is how long start records are kept unless retention.raw_days
// says otherwise: runs need a start as long as its reports.
const KeepStarts = 400 * 24 * time.Hour

// ErrLauncherIDTaken is returned by AddLauncher when a launcher (in any
// repository) already has that ID: make a new ID and try again.
var ErrLauncherIDTaken = errors.New("a launcher already has this ID; make a new one with launcher.NewID")

// ErrRepoLaunchersFull is returned by AddLauncher when the repository
// already has maxRepoLaunchers launchers: remove one, then add.
var ErrRepoLaunchersFull = fmt.Errorf("the repository already has %d launchers, the most it can have; remove one, then add", maxRepoLaunchers)

// launchersLockKey is the advisory lock key for adding a launcher to repo:
// a hash of the lower-case repository name, so Acme/App and acme/app share
// one lock (as RepoLaunchers matches them).
func launchersLockKey(repo string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace launchers " + strings.ToLower(repo)))
	return int64(h.Sum64())
}

// ErrLauncherDuplicate is returned by AddLauncherChecked when the repository
// already has a launcher of the same kind at the same address.
var ErrLauncherDuplicate = errors.New("the repository already has a launcher of this kind at this address")

// ErrLauncherGone is returned by AddLauncherChecked when the launcher it was
// to replace is already gone: someone else replaced or removed it first.
var ErrLauncherGone = errors.New("the launcher to replace is already gone")

// AddLauncher adds a new launcher and never replaces one: an ID already
// used gives ErrLauncherIDTaken, and a repository that already has
// maxRepoLaunchers gives ErrRepoLaunchersFull. The count and the insert
// run in one transaction under a lock for the repository alone, so two
// adds at once can't go past the cap. It checks the launcher as
// SaveLauncher does.
func (db *DB) AddLauncher(ctx context.Context, l launcher.Launcher) error {
	return db.addLauncher(ctx, l, false, "")
}

// AddLauncherChecked is AddLauncher with two more checks made in the same
// transaction, under the same lock: a repository launcher of the same kind
// at the same address (other than replaces) gives ErrLauncherDuplicate, so
// two adds at once leave one. When replaces isn't "", that launcher of the
// same repository is removed in the same transaction (Set up again), and
// ErrLauncherGone is returned, with nothing added, when it is already gone,
// so two replaces at once leave one new launcher.
func (db *DB) AddLauncherChecked(ctx context.Context, l launcher.Launcher, replaces string) error {
	return db.addLauncher(ctx, l, true, replaces)
}

func (db *DB) addLauncher(ctx context.Context, l launcher.Launcher, checked bool, replaces string) error {
	if err := secret.CheckSealed(l.Sealed); err != nil {
		return err
	}
	if err := l.Validate(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		lockOf, countSQL, args := l.Repo, "SELECT count(*) FROM launchers WHERE lower(repo) = lower($1) AND level_kind = 'repo'", []any{l.Repo}
		if l.Shared() {
			// A level's launchers are counted at that level, under its
			// own lock.
			lockOf = l.Level + " " + l.LevelKey
			countSQL, args = "SELECT count(*) FROM launchers WHERE level_kind = $1 AND level_key = $2", []any{l.Level, l.LevelKey}
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", launchersLockKey(lockOf)); err != nil {
			return err
		}
		var sharedWith []sharedRepo
		if replaces != "" && l.Level == launcher.LevelShared {
			// Set up again of a shared launcher serves the same
			// repositories as the one it replaces (#806).
			var err error
			if sharedWith, err = sharedReposOf(ctx, tx, replaces); err != nil {
				return err
			}
		}
		if replaces != "" {
			tag, err := tx.Exec(ctx, `DELETE FROM launchers WHERE lower(repo) = lower($1) AND id = $2 AND level_kind = $3`, l.Repo, replaces, l.LevelOf())
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrLauncherGone
			}
		}
		if checked && l.URL != "" && !l.Shared() {
			var dup bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM launchers WHERE lower(repo) = lower($1) AND level_kind = 'repo' AND kind = $2 AND url = $3)`,
				l.Repo, l.Kind, l.URL).Scan(&dup); err != nil {
				return err
			}
			if dup {
				return ErrLauncherDuplicate
			}
		}
		var n int
		if err := tx.QueryRow(ctx, countSQL, args...).Scan(&n); err != nil {
			return err
		}
		if n >= maxRepoLaunchers {
			return ErrRepoLaunchersFull
		}
		if err := db.checkOrgLaunchers(ctx, tx, l); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, paused, broken, created, created_by, tier, runs_as, host, repo_id, runs_as_id, roles, created_by_id, level_kind, level_key)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
			ON CONFLICT (id) DO NOTHING`,
			l.ID, l.Repo, l.Kind, string(l.Role), l.URL, l.Paused, l.Broken, l.Created, l.CreatedBy, launcher.TierOf(l), l.RunsAs, l.Host, l.RepoID, l.RunsAsID, roleNames(l.Roles), l.CreatedByID, l.LevelOf(), levelKeyOf(l))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLauncherIDTaken
		}
		if err := shareWith(ctx, tx, l.ID, sharedWith); err != nil {
			return err
		}
		return saveLauncherSecret(ctx, tx, l)
	})
}

// checkOrgLaunchers refuses l (*orglimits.FullError) when its organization
// already has its cap of launchers, counted under the organization's lock
// in tx, so two copies can't both add the last one. Worker launchers,
// which Mergepace makes by itself for a waiting worker (their worker key
// counts against the keys' cap), neither count nor are refused.
func (db *DB) checkOrgLaunchers(ctx context.Context, tx pgx.Tx, l launcher.Launcher) error {
	org := orglimits.OrgOf(l.Repo)
	if l.Shared() {
		org = l.Repo // the organization's login
	}
	if org == "" || l.Kind == launcher.KindWorker {
		return nil
	}
	if err := lockOrgs(ctx, tx, orgLaunchersLock, []string{org}); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM launchers WHERE lower(split_part(repo, '/', 1)) = $1 AND kind <> $2`,
		strings.ToLower(org), launcher.KindWorker).Scan(&n); err != nil {
		return err
	}
	if c := db.limits().Cap(org, orglimits.Launchers); n >= c {
		return &orglimits.FullError{Org: org, Kind: orglimits.Launchers, Cap: c}
	}
	return nil
}

// SaveLauncher adds the launcher or replaces the one with its ID (in the
// same repository: a launcher never moves to another one). Only its sealed
// secret is stored: a launcher without one, or with bytes that can't be a
// sealed secret, is refused.
func (db *DB) SaveLauncher(ctx context.Context, l launcher.Launcher) error {
	if err := secret.CheckSealed(l.Sealed); err != nil {
		return err
	}
	if err := l.Validate(); err != nil {
		return err
	}
	// A launcher stays with its repository: same name, and the same ID
	// once one is recorded (an ID once recorded never changes). The
	// runs_as account ID is kept while runs_as stays the same, so a save
	// without it never goes back to comparing by login (#796).
	// A launcher stays at its level too: a repository's never becomes an
	// organization's or a project's, nor one level's another's.
	// Its secret is kept in the credential store (saveLauncherSecret), in
	// the same transaction.
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, paused, broken, created, created_by, tier, runs_as, host, repo_id, runs_as_id, roles, created_by_id, level_kind, level_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		ON CONFLICT (id) DO UPDATE SET kind = EXCLUDED.kind, role = EXCLUDED.role, roles = EXCLUDED.roles, tier = EXCLUDED.tier,
			url = EXCLUDED.url, secret = NULL, paused = EXCLUDED.paused, broken = EXCLUDED.broken, runs_as = EXCLUDED.runs_as,
			runs_as_id = CASE WHEN EXCLUDED.runs_as_id = 0 AND lower(EXCLUDED.runs_as) = lower(launchers.runs_as) THEN launchers.runs_as_id ELSE EXCLUDED.runs_as_id END,
			host = CASE WHEN launchers.repo_id = '' AND launchers.level_kind = 'repo' THEN EXCLUDED.host ELSE launchers.host END,
			repo_id = CASE WHEN launchers.repo_id = '' THEN EXCLUDED.repo_id ELSE launchers.repo_id END,
			level_key = CASE WHEN launchers.level_kind = 'repo' AND launchers.repo_id = '' THEN EXCLUDED.level_key ELSE launchers.level_key END
		WHERE lower(launchers.repo) = lower(EXCLUDED.repo) AND launchers.level_kind = EXCLUDED.level_kind
			AND (launchers.level_kind = 'repo' OR launchers.level_key = EXCLUDED.level_key)
			AND (launchers.repo_id = '' OR EXCLUDED.repo_id = '' OR (launchers.host = EXCLUDED.host AND launchers.repo_id = EXCLUDED.repo_id))`,
			l.ID, l.Repo, l.Kind, string(l.Role), l.URL, l.Paused, l.Broken, l.Created, l.CreatedBy, launcher.TierOf(l), l.RunsAs, l.Host, l.RepoID, l.RunsAsID, roleNames(l.Roles), l.CreatedByID, l.LevelOf(), levelKeyOf(l))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("Launcher %s belongs to another repository. Add a new launcher to %s instead.", l.ID, l.Repo)
		}
		return saveLauncherSecret(ctx, tx, l)
	})
}

// DeleteLauncher removes repo's launcher id. Its starts are kept. It
// reports whether a launcher was deleted (false: no such launcher in repo).
func (db *DB) DeleteLauncher(ctx context.Context, repo, id string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM launchers WHERE lower(repo) = lower($1) AND id = $2`, repo, id)
	return tag.RowsAffected() > 0, err
}

// SetLauncherBroken saves why repo's launcher id is skipped (reason), or
// that it works again (reason empty). It changes only that field, so it
// can't bring back a launcher removed meanwhile or undo a pause made by
// another server copy. It reports whether it changed the field (false: no
// such launcher in repo, or it already had that value), so when two server
// copies save the same change only one of them reports it.
func (db *DB) SetLauncherBroken(ctx context.Context, repo, id, reason string) (bool, error) {
	if strings.IndexFunc(reason, unicode.IsControl) >= 0 {
		return false, errors.New("the broken reason can't contain control characters; write it on one line")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET broken = $3 WHERE lower(repo) = lower($1) AND id = $2 AND broken <> $3`, repo, id, reason)
	return tag.RowsAffected() > 0, err
}

// SetLauncherPaused pauses or resumes repo's launcher id. Like
// SetLauncherBroken it changes only that field. It reports whether a
// launcher matched (false: no such launcher in repo).
func (db *DB) SetLauncherPaused(ctx context.Context, repo, id string, paused bool) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET paused = $3 WHERE lower(repo) = lower($1) AND id = $2`, repo, id, paused)
	return tag.RowsAffected() > 0, err
}

// SetLauncherTier changes repo's launcher id's tier ("light", "standard"
// or "strong") and nothing else. It reports whether a launcher matched.
func (db *DB) SetLauncherTier(ctx context.Context, repo, id, tier string) (bool, error) {
	if !launcher.ValidTier(tier) || tier == "" {
		return false, fmt.Errorf("the tier must be \"light\", \"standard\" or \"strong\"")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET tier = $3 WHERE lower(repo) = lower($1) AND id = $2`, repo, id, tier)
	return tag.RowsAffected() > 0, err
}

// SetLauncherRoles changes only repo's launcher id's roles, from the roles
// it serves now to to, and nothing else, so it can't undo a pause, a
// broken mark or a removal made meanwhile (a removed launcher is not
// added again). It changes the launcher only while it still serves
// exactly from (launcher.Launcher.Serves: roles, or its one role), so a
// launcher whose roles changed meanwhile keeps its own. It reports whether
// a launcher changed.
func (db *DB) SetLauncherRoles(ctx context.Context, repo, id string, from, to []launcher.Role) (bool, error) {
	if len(to) == 0 {
		return false, fmt.Errorf("a launcher needs at least one role")
	}
	for _, r := range to {
		if !r.Valid() {
			return false, fmt.Errorf("%q isn't a role a launcher can serve", string(r))
		}
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET roles = $4
		WHERE lower(repo) = lower($1) AND id = $2
			AND (CASE WHEN cardinality(roles) = 0 THEN ARRAY[role] ELSE roles END) = $3::text[]`,
		repo, id, roleNames(from), roleNames(to))
	return tag.RowsAffected() > 0, err
}

// SetLauncherRunsAsID keeps accountID as repo's launcher id's runs_as
// account (launcher.Launcher.RunsAsID) for a launcher saved before
// launchers kept one (#909), and changes nothing else, so it can't undo a
// pause or a broken mark saved at the same time. It changes only a
// launcher that still has no account ID and still runs as login (any
// case): a launcher whose runs_as changed meanwhile keeps its own. It
// reports whether a launcher changed.
func (db *DB) SetLauncherRunsAsID(ctx context.Context, repo, id, login string, accountID int64) (bool, error) {
	if accountID <= 0 {
		return false, fmt.Errorf("the account ID must be above 0")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET runs_as_id = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND runs_as_id = 0 AND runs_as <> '' AND lower(runs_as) = lower($3)`,
		repo, id, login, accountID)
	return tag.RowsAffected() > 0, err
}

// maxLaunchers caps LoadLaunchers.
const maxLaunchers = 10000

// LoadLaunchers returns every repository's launchers, with their secrets
// still sealed, oldest first: at most maxLaunchers (10,000), the oldest
// ones, so a bigger table loads only partly.
func (db *DB) LoadLaunchers(ctx context.Context) ([]launcher.Launcher, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+launcherColumns+`
		FROM launchers ORDER BY created, id LIMIT $1`, maxLaunchers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLauncher)
}

// launcherColumns are what scanLauncher reads, in its order, from a
// query of the launchers table (not aliased): the sealed secret is its
// connection's (launcherSecretColumn), never launchers.secret.
const launcherColumns = `id, repo, kind, role, url, ` + launcherSecretColumn + `, paused, broken, created, created_by, tier, runs_as, host, repo_id, runs_as_id, roles, created_by_id, level_kind, level_key`

func scanLauncher(row pgx.CollectableRow) (launcher.Launcher, error) {
	var l launcher.Launcher
	var role, level, key string
	var roles []string
	err := row.Scan(&l.ID, &l.Repo, &l.Kind, &role, &l.URL, &l.Sealed, &l.Paused, &l.Broken, &l.Created, &l.CreatedBy, &l.Tier, &l.RunsAs, &l.Host, &l.RepoID, &l.RunsAsID, &roles, &l.CreatedByID, &level, &key)
	if level != launcher.LevelRepo {
		// A repository's launcher is named by its Host and RepoID, as
		// before levels: its stored key is only for finding it by level.
		l.Level, l.LevelKey = level, key
	}
	l.Role = launcher.Role(role)
	for _, r := range roles {
		l.Roles = append(l.Roles, launcher.Role(r))
	}
	return l, err
}

// levelKeyOf is l's level key as stored: an organization's or a
// project's own, or a repository's code host and ID (RepoKey; "" while its
// ID isn't known, or is gone).
func levelKeyOf(l launcher.Launcher) string {
	if l.Shared() {
		return l.LevelKey
	}
	if l.Host == "" || l.RepoID == "" || l.RepoID == launcher.RepoIDGone {
		return ""
	}
	return RepoKey(l.Host, l.RepoID)
}

// roleNames is roles as stored: never NULL, empty for a launcher with one
// role (launcher.Launcher.Roles).
func roleNames(roles []launcher.Role) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		out = append(out, string(r))
	}
	return out
}

// AddStart records a start at once, before its request is sent. A start ID
// the repository already used gives ErrStartIDTaken.
func (db *DB) AddStart(ctx context.Context, s launcher.Start) error {
	return insertStart(ctx, db.pool, s)
}

// startExecer is what insertStart writes with: the pool or a transaction.
type startExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// insertStart is AddStart on db, which may be a transaction.
func insertStart(ctx context.Context, db startExecer, s launcher.Start) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if !s.Result.Valid() {
		return fmt.Errorf("start %s has no valid result (got %q); record it as %q before sending", s.ID, s.Result, launcher.ResultPending)
	}
	var calledIn *time.Time
	if !s.CalledIn.IsZero() {
		c := s.CalledIn
		calledIn = &c
	}
	_, err := db.Exec(ctx, `INSERT INTO launcher_starts (repo, id, launcher_id, role, rule, reason, task, pr, head, review_id, at, called_in, result, work_tier, kind)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		s.Repo, s.ID, s.LauncherID, string(s.Role), s.Rule, s.Reason, s.Task, s.PR, s.Head, s.ReviewID, s.At, calledIn, string(s.Result), s.WorkTier, s.Kind)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
		return ErrStartIDTaken
	}
	return err
}

// SetStartResult records what happened to a start's request. It reports
// whether a start was updated (false: repo has no start with that ID).
func (db *DB) SetStartResult(ctx context.Context, repo, startID string, result launcher.Result) (bool, error) {
	if !result.Valid() {
		return false, fmt.Errorf("%q isn't a start result", result)
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET result = $3 WHERE lower(repo) = lower($1) AND id = $2`, repo, startID, string(result))
	return tag.RowsAffected() > 0, err
}

// MarkCalledInBy records that the run started as startID called Mergepace
// at at. Only the first call-in is kept. It reports whether a start was
// marked.
//
// login is the connector session's GitHub login when the call came through
// the connector and its launcher runs as that login ("" otherwise): kept as
// the start's MCP login the first time one comes, even after the start was
// called in without one (#486). id is that session's account ID (0 when
// unknown), kept with the login (launcher.Start.MCPID, #796): set with the
// login, or added later by a call from the same login when the first one
// didn't know it. Once set, it never changes. ok is true when any of them
// changed.
func (db *DB) MarkCalledInBy(ctx context.Context, repo, startID string, at time.Time, login string, id int64) (bool, error) {
	if login == "" {
		id = 0
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET called_in = COALESCE(called_in, $3),
			mcp_id = CASE WHEN mcp_login = '' OR (mcp_id = 0 AND lower(mcp_login) = lower($4)) THEN $5 ELSE mcp_id END,
			mcp_login = CASE WHEN mcp_login = '' THEN $4 ELSE mcp_login END
		WHERE lower(repo) = lower($1) AND id = $2 AND (called_in IS NULL OR (mcp_login = '' AND $4 <> '')
			OR (mcp_id = 0 AND $5 <> 0 AND lower(mcp_login) = lower($4)))`, repo, startID, at, login, id)
	return tag.RowsAffected() == 1, err
}

// MarkStartEnded records that the run started as startID ended (it sent
// its final usage report) at at, so the start stops counting as running on
// every server copy. Only the first end is kept, so a report sent again
// changes nothing. The start ID matches in any case, as the usage report
// accepts it. It reports whether a start was marked.
func (db *DB) MarkStartEnded(ctx context.Context, repo, startID string, at time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET ended = $3
		WHERE lower(repo) = lower($1) AND lower(id) = lower($2) AND ended IS NULL`, repo, startID, at)
	return tag.RowsAffected() == 1, err
}

// StartsKeepOtherAccount reports whether any of repo's starts made by
// launcher launcherID keeps a connector account (mcp_id) other than
// accountID under the login the launcher runs as now (runs_as, any case).
// Starts that called in as another login, from before the launcher's
// runs_as changed, don't count: they don't block the new login.
func (db *DB) StartsKeepOtherAccount(ctx context.Context, repo, launcherID string, accountID int64) (bool, error) {
	var other bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM launcher_starts s
		JOIN launchers l ON `+launcherOfStart+`
		WHERE lower(s.repo) = lower($1) AND s.launcher_id = $2 AND lower(s.mcp_login) = lower(l.runs_as)
			AND s.mcp_id <> 0 AND s.mcp_id <> $3)`, repo, launcherID, accountID).Scan(&other)
	return other, err
}

// Start returns repo's start startID; ok is false when there is none.
func (db *DB) Start(ctx context.Context, repo, startID string) (launcher.Start, bool, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE lower(repo) = lower($1) AND id = $2`, repo, startID)
	if err != nil {
		return launcher.Start{}, false, err
	}
	starts, err := pgx.CollectRows(rows, scanStart)
	if err != nil || len(starts) == 0 {
		return launcher.Start{}, false, err
	}
	return starts[0], true, nil
}

// StartLauncherKind is the kind of the connection (launcher) that made
// repo's start startID, at any level: how a claim made with the start's key
// knows which agent it runs when no worker said (#1800). ok is false when
// the start or its connection is gone. One row, read by its keys.
func (db *DB) StartLauncherKind(ctx context.Context, repo, startID string) (kind string, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT l.kind FROM launcher_starts s JOIN launchers l ON l.id = s.launcher_id
		WHERE lower(s.repo) = lower($1) AND s.id = $2 LIMIT 1`, repo, startID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return kind, err == nil, err
}

// NoteStartRefused records why start_info refused a run asking for repo's
// start startID (#2447): why is one of launcher.Refusal's values. Only a
// start that hasn't called in changes (a refused start never counts as
// called in, and one that did is no longer judged by its refusals), except
// for launcher.RefusedNoCode, which only a run that called in can say. ok
// reports whether the start changed.
func (db *DB) NoteStartRefused(ctx context.Context, repo, startID string, why launcher.Refusal) (bool, error) {
	if !why.Known() {
		return false, fmt.Errorf("unknown start refusal %q", why)
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET refused = $3
		WHERE lower(repo) = lower($1) AND id = $2 AND (called_in IS NULL OR $3 = $4) AND refused <> $3`, repo, startID, string(why), string(launcher.RefusedNoCode))
	return tag.RowsAffected() > 0, err
}

// maxStartsByID caps StartsByID's n.
const maxStartsByID = 20

// StartsByID returns the starts with ID startID in any repository (start
// IDs are unique per repository only), newest first: at most n (at most
// maxStartsByID).
func (db *DB) StartsByID(ctx context.Context, startID string, n int) ([]launcher.Start, error) {
	n = min(max(n, 1), maxStartsByID)
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE id = $1 ORDER BY at DESC LIMIT $2`, startID, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}

// BindStart binds repo's start startID to holder, its first asker
// (start_info, #662): ok is true when the start was free or is already
// holder's, false when another holder has it or there is no such start.
// heldBy is the worker key the caller read the start as answered to
// (launcher.Start.Holder, "" for none): the bind fails when that has
// changed since, e.g. the start was offered again and answered to another
// worker (#2203). The checks and the change are one statement, so two
// server copies can't both bind it.
func (db *DB) BindStart(ctx context.Context, repo, startID, holder, heldBy string) (bool, error) {
	if holder == "" {
		return false, errors.New("a start is bound to a holder; got none")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET bound_to = $3
		WHERE lower(repo) = lower($1) AND id = $2 AND (bound_to = '' OR bound_to = $3) AND holder = $4`, repo, startID, holder, heldBy)
	return tag.RowsAffected() > 0, err
}

// maxRecentStarts caps RecentStarts (launcher.MaxStartsRead is the same
// number for the readers that must notice a capped answer).
const maxRecentStarts = launcher.MaxStartsRead

// CountStarts counts repo's starts made at or after since that use up the
// daily budget (dispatch.StartsUsed): all but test starts and the failed
// starts of the launchers in waiting. It counts in the database, so it
// stays right when more starts than RecentStarts answers with are in the
// window (a daily limit above 1,000).
func (db *DB) CountStarts(ctx context.Context, repo string, since time.Time, waiting []string) (int, error) {
	if waiting == nil {
		waiting = []string{}
	}
	var n int
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM launcher_starts
		WHERE lower(repo) = lower($1) AND at >= $2 AND rule <> $3
		AND NOT (result = $4 AND launcher_id = ANY($5))`,
		repo, since, "test", string(launcher.ResultFailed), waiting).Scan(&n)
	return n, err
}

// RecentStarts returns repo's starts made at or after since, newest first:
// at most maxRecentStarts (1,000), the newest ones. Callers pass a short
// since (the dispatcher's no-duplicates window), so the cap isn't reached
// in practice. The stats worker reads a longer window: StatsStarts.
func (db *DB) RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE lower(repo) = lower($1) AND at >= $2 ORDER BY at DESC, id LIMIT $3`, repo, since, maxRecentStarts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}

// MaxStatsStarts caps StatsStarts: well above a busy repository's stats
// window (about 51 hours; a start every minute all day is about 3,100),
// so the stats worker counts every start, while one read's memory stays
// bounded (about 20,000 short rows). Past it the oldest starts are left
// out (#3316).
const MaxStatsStarts = 20000

// StatsStarts returns repo's starts made at or after since, newest first,
// for the stats worker: at most MaxStatsStarts, the newest ones. Unlike
// RecentStarts (capped at 1,000 for the pages' short lists), it reads
// every start of the stats window, so no run counts nowhere on the Report
// (#3316).
func (db *DB) StatsStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE lower(repo) = lower($1) AND at >= $2 ORDER BY at DESC, id LIMIT $3`, repo, since, MaxStatsStarts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}

// startColumns are what scanStart reads, in its order.
const startColumns = "repo, id, launcher_id, role, rule, reason, task, pr, head, review_id, at, called_in, result, mcp_login, mcp_id, ended, holder, bound_to, held_by, held_file, held_main, claim_granted, refused, work_tier, held_claim, held_person, retry_until, silent_end, last_words, held_pace, kind, program, machine"

// scanStart reads a start row (startColumns): with its end, the worker
// key it was answered to (holder), who took it through start_info
// (bound_to) and why its claim was refused (held_by, held_file,
// held_main, #3481; held_claim, held_person, #4393) and why start_info
// refused its run (refused, #2447), and the tier of the work it was made
// for (work_tier, #4089), and until when its launcher waits after a 429
// (retry_until, #5014), and whether its run ended without a fix or an
// answer (silent_end, last_words, #6617), and whether its claim was
// refused for the pace target (held_pace, #816), and the kind of reviewer
// it was made for (kind, #1233), and the program its worker said it runs
// and the machine it runs on (program and machine, #1800), so every read of a start
// carries them (#2055).
func scanStart(row pgx.CollectableRow) (launcher.Start, error) {
	var s launcher.Start
	var role, result, refused string
	var calledIn, ended, retryUntil, silentEnd *time.Time
	err := row.Scan(&s.Repo, &s.ID, &s.LauncherID, &role, &s.Rule, &s.Reason, &s.Task, &s.PR, &s.Head, &s.ReviewID, &s.At, &calledIn, &result, &s.MCPLogin, &s.MCPID, &ended, &s.Holder, &s.BoundTo, &s.HeldBy, &s.HeldFile, &s.HeldMain, &s.ClaimGranted, &refused, &s.WorkTier, &s.HeldClaim, &s.HeldPerson, &retryUntil, &silentEnd, &s.LastWords, &s.HeldPace, &s.Kind, &s.Program, &s.Machine)
	s.Role, s.Result, s.Refused = launcher.Role(role), launcher.Result(result), launcher.Refusal(refused)
	if calledIn != nil {
		s.CalledIn = *calledIn
	}
	if ended != nil {
		s.Ended = *ended
	}
	if retryUntil != nil {
		s.RetryAt = *retryUntil
	}
	if silentEnd != nil {
		s.SilentEnd = *silentEnd
	}
	return s, err
}

// NoteStartSilentEnd records that the run of repo's start startID ended
// without a fix or an answer at at (#6617), with the end of its final
// message, words (cleaned again here: launcher.LastWords). Only a builder
// start fixing a pull request (rules "changes" and "ci_failing") whose
// claim was granted changes, and only once: ok is true for the one call
// that saved it, so Mergepace posts on the pull request once per start.
func (db *DB) NoteStartSilentEnd(ctx context.Context, repo, startID string, at time.Time, words string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET silent_end = $3, last_words = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND role = 'builder' AND rule IN ('changes', 'ci_failing')
			AND claim_granted AND pr > 0 AND silent_end IS NULL`, repo, startID, at, launcher.LastWords(words))
	return tag.RowsAffected() == 1, err
}

// maxLastStarts caps LastStarts' n.
const maxLastStarts = 100

// LastStarts returns the newest n (at most maxLastStarts) starts of each of
// repo's launchers that count for its health (launcher.Broken): those that
// called in, and those sent or pending. launcherID limits it to that one
// launcher; "" reads every launcher's. Newest first.
func (db *DB) LastStarts(ctx context.Context, repo, launcherID string, n int) ([]launcher.Start, error) {
	n = min(max(n, 1), maxLastStarts)
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+` FROM (
			SELECT *, row_number() OVER (PARTITION BY launcher_id ORDER BY at DESC, id) AS nth
			FROM launcher_starts
			WHERE lower(repo) = lower($1) AND ($2 = '' OR launcher_id = $2)
				AND (called_in IS NOT NULL OR result IN ($4, $5))
		) s WHERE nth <= $3 ORDER BY at DESC, id LIMIT $6`,
		repo, launcherID, n, string(launcher.ResultSent), string(launcher.ResultPending), n*maxRepoLaunchers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}

// How long the stats rows are kept (docs/design/stats/README.md, "What is
// stored for the numbers"): pull requests and tasks KeepStats after they
// ended (open ones stay), days (daily numbers, files, blockers) for
// KeepStats, breaks of main KeepStats after main passed again (or after it
// started failing, when it never did), and agent runs KeepStatsRuns after
// they ended (or started, when they never did).
const (
	KeepStats     = 90 * 24 * time.Hour
	KeepStatsRuns = 30 * 24 * time.Hour
)

// DeleteOldStats deletes the stats rows past their keep time and says how
// many went.
func (db *DB) DeleteOldStats(ctx context.Context, now time.Time) (int64, error) {
	old := now.Add(-KeepStats)
	day := time.Date(old.UTC().Year(), old.UTC().Month(), old.UTC().Day(), 0, 0, 0, 0, time.UTC)
	var n int64
	for _, d := range []struct {
		sql string
		arg time.Time
	}{
		{`DELETE FROM stats_pulls WHERE ended < $1`, old},
		{`DELETE FROM stats_tasks WHERE ended < $1`, old},
		{`DELETE FROM stats_daily WHERE day < $1`, day},
		{`DELETE FROM stats_files WHERE day < $1`, day},
		{`DELETE FROM stats_blockers WHERE day < $1`, day},
		{`DELETE FROM stats_breaks WHERE coalesce(failing_to, failing_from) < $1`, old},
		{`DELETE FROM stats_runs WHERE coalesce(ended, started) < $1`, now.Add(-KeepStatsRuns)},
	} {
		tag, err := db.pool.Exec(ctx, d.sql, d.arg)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// DeleteOldStarts deletes starts older than keep, in batches of RawBatch,
// and says how many went.
func (db *DB) DeleteOldStarts(ctx context.Context, now time.Time, keep time.Duration) (int64, error) {
	return db.deleteBatched(ctx, "launcher_starts", "at < $1", now.Add(-keep))
}
