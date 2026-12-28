package store

// Launchers at a level (#220; docs/design/projects/README.md, "Launchers at
// a level"): a launcher set at an organization serves every repository
// below it that uses it, and a shared one (launcher.LevelShared: a
// project's, moved to its repositories, #806) the repositories saved with
// it in launcher_repos. The list in force for a repository is the nearest
// level's, as a whole (launcher.InForce), unless an organization locks it
// (its "launchers" row in level_settings) or the repository's shared
// launchers do (the repository's own "launchers" row: a project's lock,
// moved with its launchers). A launcher at a level is one row, so its
// secret is stored once; its broken state is that row's, and its starts
// are found in every repository by its ID (SharedStarts), so its hourly
// limit is shared.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/usage"
)

// LaunchersSetting is the launcher list's row in level_settings: only its
// lock is read (open or locked; the projects design's settings table,
// "Launchers"), at an organization, and at a repository for its shared
// launchers. Any lock other than open counts as locked.
const LaunchersSetting = "launchers"

// maxLevelLaunchers caps the launchers read at one organization and shared
// by one repository.
const maxLevelLaunchers = 2 * maxRepoLaunchers

// LauncherRepo is a repository whose launchers in force are read: its
// name (owner/name), and its code host and ID as read from the code host
// now ("" while they can't be read).
type LauncherRepo struct {
	Name   string
	Host   string
	RepoID string
}

// ErrLauncherLevelsUnknown is LaunchersInForce's refusal when the
// repository's organization has launchers or a lock at a level (or shared
// ones, or the repository a lock on them) but the
// repository's ID can't be read now, or its organization isn't known for
// sure: which list is in force can't be told, so none is used (fail
// closed) until it can.
var ErrLauncherLevelsUnknown = errors.New("Mergepace can't tell which launchers serve this repository right now: its organization has launchers or a lock at its level or shared by its repositories, and the repository's ID can't be read from the code host. Check that the code host is reachable and the Mergepace app is installed on the repository; agents start again once it is")

// LaunchersInForce returns the launchers in force for r (launcher.InForce
// over its organization's, those it shares and its own), with their secrets
// still sealed, oldest first within their level. Its own launchers are
// found by its name, as RepoLaunchers finds them. While nothing is set at
// a level of its organization (no launcher, no lock), that is the whole
// answer, as before levels, and r's IDs aren't needed. Otherwise its
// organization and shared launchers are found by its code host and ID: without
// them, or with two organizations of that name known on its code host, it
// gives ErrLauncherLevelsUnknown. Everything is read in one snapshot.
func (db *DB) LaunchersInForce(ctx context.Context, r LauncherRepo) ([]launcher.Launcher, error) {
	var out []launcher.Launcher
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = launchersInForceTx(ctx, tx, r)
		return err
	})
	return out, err
}

func launchersInForceTx(ctx context.Context, tx pgx.Tx, r LauncherRepo) ([]launcher.Launcher, error) {
	in, err := inForceAtLevelsTx(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	return pausedHereTx(ctx, tx, RepoKey(r.Host, r.RepoID), in)
}

// LauncherLevelsHere is what a repository's Agents page shows of its
// launchers in force: them as their own levels have them (Launchers:
// Paused is the level's own, not "paused here") and the IDs of those the
// repository paused for itself (PausedHere).
type LauncherLevelsHere struct {
	Launchers  []launcher.Launcher
	PausedHere map[string]bool
}

// LaunchersInForceHere is LaunchersInForce with "Pause here" kept apart
// (#4423), so a page can tell a launcher paused at its level from one this
// repository paused: LaunchersInForce merges the two. It fails as
// LaunchersInForce does, with ErrLauncherLevelsUnknown.
func (db *DB) LaunchersInForceHere(ctx context.Context, r LauncherRepo) (LauncherLevelsHere, error) {
	var out LauncherLevelsHere
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		in, err := inForceAtLevelsTx(ctx, tx, r)
		if err != nil {
			return err
		}
		out.Launchers = in
		marked, err := pausedHereTx(ctx, tx, RepoKey(r.Host, r.RepoID), in)
		if err != nil {
			return err
		}
		for i, l := range marked {
			if l.Paused && !in[i].Paused {
				if out.PausedHere == nil {
					out.PausedHere = map[string]bool{}
				}
				out.PausedHere[l.ID] = true
			}
		}
		return nil
	})
	return out, err
}

// inForceAtLevelsTx is the launchers in force for r with each level's own
// Paused.
func inForceAtLevelsTx(ctx context.Context, tx pgx.Tx, r LauncherRepo) ([]launcher.Launcher, error) {
	rows, err := tx.Query(ctx, `SELECT `+launcherColumns+` FROM launchers
		WHERE lower(repo) = lower($1) AND level_kind = 'repo' ORDER BY created, id LIMIT $2`, r.Name, maxRepoLaunchers)
	if err != nil {
		return nil, err
	}
	own, err := pgx.CollectRows(rows, scanLauncher)
	if err != nil {
		return nil, err
	}
	owner, _, ok := strings.Cut(r.Name, "/")
	if !ok || owner == "" {
		return own, nil
	}
	// Anything at a level of an organization of this name: its launchers
	// or shared ones (they keep its login), a lock on the list at it, or
	// a lock on this repository's shared launchers (found by its name too,
	// so a lock is never missed while its ID can't be read).
	var above bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM launchers WHERE level_kind <> 'repo' AND lower(repo) = lower($1))
		OR EXISTS (SELECT 1 FROM host_owners o JOIN level_settings ls ON ls.setting = $2 AND ls.lock <> 'open'
				AND ls.level_kind = 'org' AND ls.level_key IN (SELECT l.org_id::text FROM workspace_sources l WHERE l.host = o.host AND l.owner_id = o.owner_id)
			WHERE lower(o.owner_login) = lower($1))
		OR EXISTS (SELECT 1 FROM level_settings WHERE level_kind = 'repo' AND setting = $2 AND lock <> 'open'
			AND (lower(repo_name) = lower($3) OR level_key = $4))`, owner, LaunchersSetting, r.Name, RepoKey(r.Host, r.RepoID)).Scan(&above); err != nil {
		return nil, err
	}
	if !above {
		return own, nil
	}
	if r.Host == "" || r.RepoID == "" || r.RepoID == launcher.RepoIDGone {
		return nil, ErrLauncherLevelsUnknown
	}
	rows, err = tx.Query(ctx, `SELECT owner_id FROM host_owners WHERE host = $1 AND lower(owner_login) = lower($2) LIMIT 2`, r.Host, owner)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	repoKey := RepoKey(r.Host, r.RepoID)
	switch len(ids) {
	case 0:
		// No organization of this name on its code host: nothing above
		// applies to it, but a lock on its shared launchers still does.
		lock, err := sharedLauncherLock(ctx, tx, repoKey)
		if err != nil || lock == "" || lock == launcher.ListOpen {
			return own, err
		}
		return nil, nil
	case 1:
	default:
		// Two organizations with this name (a rename not seen yet): which
		// one owns the repository can't be told here.
		return nil, ErrLauncherLevelsUnknown
	}
	orgKey := OrgKey(r.Host, ids[0])
	// Settings at the organization are kept under its own ID.
	orgSettings, err := orgSettingsKey(ctx, tx, levels.Ref{Kind: levels.Org, ID: orgKey})
	if err != nil {
		return nil, err
	}
	org := launcher.LevelList{Level: launcher.LevelOrg}
	shared := launcher.LevelList{Level: launcher.LevelShared}
	// The organization's, and those shared with this repository, of the
	// same organization only (a repository moved to another one gets
	// none of its old organization's).
	rows, err = tx.Query(ctx, `SELECT `+launcherColumns+` FROM launchers
		WHERE level_key = $1 AND (level_kind = 'org'
			OR (level_kind = 'shared' AND id IN (SELECT launcher_id FROM launcher_repos WHERE host = $2 AND repo_id = $3)))
		ORDER BY created, id LIMIT $4`, orgKey, r.Host, r.RepoID, maxLevelLaunchers)
	if err != nil {
		return nil, err
	}
	atLevels, err := pgx.CollectRows(rows, scanLauncher)
	if err != nil {
		return nil, err
	}
	for _, l := range atLevels {
		if l.Level == launcher.LevelOrg {
			org.Launchers = append(org.Launchers, l)
		} else {
			shared.Launchers = append(shared.Launchers, l)
		}
	}
	err = tx.QueryRow(ctx, `SELECT lock FROM level_settings WHERE setting = $1 AND level_kind = 'org' AND level_key = $2 AND $2 <> ''`,
		LaunchersSetting, orgSettings).Scan(&org.Lock)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if shared.Lock, err = sharedLauncherLock(ctx, tx, repoKey); err != nil {
		return nil, err
	}
	in, _ := launcher.InForce(org, shared, launcher.LevelList{Level: launcher.LevelRepo, Launchers: own})
	return in, nil
}

// sharedLauncherLock is the lock on the shared launchers of the repository
// repoKey (RepoKey): its own "launchers" row in level_settings, where a
// project's lock moved with its launchers (#806). "" when it has none.
func sharedLauncherLock(ctx context.Context, tx pgx.Tx, repoKey string) (string, error) {
	var lock string
	err := tx.QueryRow(ctx, `SELECT lock FROM level_settings WHERE level_kind = 'repo' AND level_key = $1 AND setting = $2`,
		repoKey, LaunchersSetting).Scan(&lock)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return lock, err
}

// pausedHereTx marks the launchers at a level in in that the repository
// (its key, RepoKey) paused for itself (launcher.PausedHere): read from
// the database on every read, so a pause survives a restart and every
// server copy sees it. A paused launcher still counts as its level's list
// (InForce has already chosen it): nothing falls back to another level.
func pausedHereTx(ctx context.Context, tx pgx.Tx, repoKey string, in []launcher.Launcher) ([]launcher.Launcher, error) {
	var ids []string
	for _, l := range in {
		if l.Shared() {
			ids = append(ids, l.ID)
		}
	}
	if len(ids) == 0 {
		return in, nil
	}
	rows, err := tx.Query(ctx, `SELECT launcher_id FROM launcher_paused_here WHERE repo_key = $1 AND launcher_id = ANY($2)`, repoKey, ids)
	if err != nil {
		return nil, err
	}
	paused, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	here := make(map[string]bool, len(paused))
	for _, id := range paused {
		here[id] = true
	}
	return launcher.PausedHere(in, here), nil
}

// ErrPauseHereOwn refuses "Pause here" for a repository's own launcher.
var ErrPauseHereOwn = errors.New("this is the repository's own launcher, not one from its organization or group: pause it with its own Pause instead")

// ErrPauseHereNotInForce refuses "Pause here" for a launcher that isn't
// one from the repository's organization or project serving it now.
var ErrPauseHereNotInForce = errors.New("this launcher doesn't start agents for this repository now, so it can't be paused here: only a launcher from its organization or group that serves it can. Reload the Agents page to see the launchers that serve it")

// SetPausedHere pauses (paused true) or resumes (false) launcherID for the
// repository r only ("Pause here", #221): by is who did it. Only a
// launcher set at an organization or a project that is in force for r
// (LaunchersInForce) can be; a repository's own launcher is refused with
// ErrPauseHereOwn, any other with ErrPauseHereNotInForce, and when which
// launchers are in force can't be told, with ErrLauncherLevelsUnknown. No
// lock blocks it: a lock on the launcher list decides which list is in
// force, not whether a repository may pause one of its launchers for
// itself. Resuming here only takes this repository's pause away: a
// launcher paused at its own level stays paused. It reports whether
// anything changed (false: already paused, or not paused, here).
func (db *DB) SetPausedHere(ctx context.Context, r LauncherRepo, launcherID, by string, paused bool) (bool, error) {
	var changed bool
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// Hold the launcher, so it isn't removed between the check and
		// the write (its row here would have nothing to point at).
		var own bool
		err := tx.QueryRow(ctx, `SELECT level_kind = 'repo' AND lower(repo) = lower($2) FROM launchers WHERE id = $1 FOR KEY SHARE`, launcherID, r.Name).Scan(&own)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPauseHereNotInForce
		}
		if err != nil {
			return err
		}
		in, err := launchersInForceTx(ctx, tx, r)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(in, func(l launcher.Launcher) bool { return l.ID == launcherID })
		switch {
		case own:
			return ErrPauseHereOwn
		case i < 0 || !in[i].Shared():
			return ErrPauseHereNotInForce
		}
		key := RepoKey(r.Host, r.RepoID)
		var tag pgconn.CommandTag
		if paused {
			tag, err = tx.Exec(ctx, `INSERT INTO launcher_paused_here (repo_key, launcher_id, paused_by, paused_at)
				VALUES ($1, $2, $3, now()) ON CONFLICT (repo_key, launcher_id) DO NOTHING`, key, launcherID, by)
		} else {
			tag, err = tx.Exec(ctx, `DELETE FROM launcher_paused_here WHERE repo_key = $1 AND launcher_id = $2`, key, launcherID)
		}
		changed = tag.RowsAffected() > 0
		return err
	})
	return changed, err
}

// SharedStarts returns the starts made at or after since, in any
// repository, by the launchers with the given IDs, newest first: at most
// maxRecentStarts (1,000), the newest ones, and only for the first
// MaxLauncherIDs IDs in sorted order (after dropping repeats; none for
// none). The
// dispatcher passes the launchers at a level in force for a repository,
// whose hourly limit and broken state are shared by every repository
// using them.
func (db *DB) SharedStarts(ctx context.Context, launcherIDs []string, since time.Time) ([]launcher.Start, error) {
	ids := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(launcherIDs))), func(id string) bool { return id == "" })
	if len(ids) > MaxLauncherIDs {
		ids = ids[:MaxLauncherIDs]
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE launcher_id = ANY($1) AND at >= $2 ORDER BY at DESC, id LIMIT $3`, ids, since, maxRecentStarts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}

// SentStarts counts repo's starts a launcher accepted, made at or after
// since. It counts in the database, so a share worked out from it stays right
// past the maxRecentStarts (1,000) that RecentStarts answers with.
func (db *DB) SentStarts(ctx context.Context, repo string, since time.Time) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM launcher_starts
		WHERE lower(repo) = lower($1) AND at >= $2 AND result = $3`, repo, since, string(launcher.ResultSent)).Scan(&n)
	return n, err
}

// launcherLockKey is the advisory lock key of a launcher's shared limit.
const launcherLockKey = `hashtextextended('launcher:' || $1::text, 0)`

// WithLauncherLock runs fn while holding launcher id's lock, which every
// server copy and every repository shares: it waits for the lock (until
// ctx ends), so two repositories using one launcher at an organization or
// a project check its hourly limit, or its trial, and record the start one
// after the other. fn reads and records the start (SharedStarts, AddStart)
// and takes no other launcher's lock; keep it short, as the lock is held
// until it returns. The lock goes with its transaction, so a copy that
// dies lets go of it. An error from fn is returned as it is.
func (db *DB) WithLauncherLock(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+launcherLockKey+`)`, id); err != nil {
		return err
	}
	if err := fn(ctx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SharedCodeHostLimits returns, for each of the launchers with the given
// IDs (as SharedStarts takes them) that has a start whose run reported the
// code host's API limit in a report received from since on, in any
// repository, until when it waits: the latest end among its starts, each
// counted as in CodeHostLimits (the start's latest report with an end
// decides). Until times already past are returned too: the caller compares
// with its own clock.
func (db *DB) SharedCodeHostLimits(ctx context.Context, launcherIDs []string, since time.Time) (map[string]time.Time, error) {
	ids := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(launcherIDs))), func(id string) bool { return id == "" })
	if len(ids) > MaxLauncherIDs {
		ids = ids[:MaxLauncherIDs]
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT s.launcher_id, latest.received_at, latest.resets_at FROM (
			SELECT DISTINCT ON (lower(u.repo), u.start_id) u.repo, u.start_id, u.received_at, u.resets_at FROM usage_reports u
			WHERE u.received_at >= $2 AND u.end_reason = 'code_host_limit' AND u.start_id <> '' AND u.ignored_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM usage_reports l
				WHERE lower(l.repo) = lower(u.repo) AND l.start_id = u.start_id AND l.start_id <> '' AND l.ignored_at IS NULL
				AND l.end_reason <> '' AND l.end_reason <> 'code_host_limit' AND (l.received_at, l.id) > (u.received_at, u.id))
			ORDER BY lower(u.repo), u.start_id, u.received_at DESC, u.id DESC) latest
		JOIN launcher_starts s ON lower(s.repo) = lower(latest.repo) AND s.id = latest.start_id
		WHERE s.launcher_id = ANY($1)
		ORDER BY latest.received_at DESC
		LIMIT $3`, ids, since.UTC(), maxCodeHostLimits)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		var resets *time.Time
		if err := rows.Scan(&id, &at, &resets); err != nil {
			return nil, err
		}
		r := usage.Report{End: usage.EndCodeHostLimit}
		if resets != nil {
			r.ResetsAt = resets.UTC().Format(time.RFC3339)
		}
		if until, ok := r.CodeHostLimitUntil(at.UTC()); ok && until.After(out[id]) {
			out[id] = until
		}
	}
	return out, rows.Err()
}

// SetSharedBroken saves why the launcher id set at an organization or a
// project is skipped (reason), or "" when it works again, for every
// repository using it. Like SetLauncherBroken it changes nothing else, and
// reports whether it changed (false: no such launcher at a level, or it
// already had that value), so only one server copy records the change.
func (db *DB) SetSharedBroken(ctx context.Context, id, reason string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET broken = $2 WHERE id = $1 AND level_kind <> 'repo' AND broken <> $2`, id, reason)
	return tag.RowsAffected() > 0, err
}

// maxLauncherOwners caps LauncherOwners.
const maxLauncherOwners = 10000

// LauncherOwners returns the organizations (their logins, in lower case,
// sorted) that have a launcher not paused at their level or one of their
// projects': at most maxLauncherOwners (10,000). Their repositories may be
// served by it, so the dispatcher runs them on their events too.
func (db *DB) LauncherOwners(ctx context.Context) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT lower(repo) FROM launchers
		WHERE level_kind <> 'repo' AND NOT paused ORDER BY 1 LIMIT $1`, maxLauncherOwners)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// launcherOfStart is the SQL condition that launcher l made start s: the
// same ID, and l is s's repository's own launcher (by name) or one set at
// a level of its organization (it keeps the organization's login).
const launcherOfStart = `l.id = s.launcher_id AND (lower(l.repo) = lower(s.repo)
	OR (l.level_kind <> 'repo' AND lower(l.repo) = lower(split_part(s.repo, '/', 1))))`

// LauncherOrg is the organization (its login, in lower case) whose key
// seals l's secret: a repository's owner, or, for a launcher at an
// organization or a project, the organization's login it keeps as Repo
// (launcher.Launcher.Shared). "" when l names none.
func LauncherOrg(l launcher.Launcher) string {
	if l.Shared() {
		if strings.Contains(l.Repo, "/") {
			return "" // not a login: no organization can be told
		}
		return strings.ToLower(strings.TrimSpace(l.Repo))
	}
	return strings.ToLower(orglimits.OrgOf(l.Repo))
}

// errNoLauncherOrg refuses to seal the secret of a launcher at an
// organization or a project that names no organization.
var errNoLauncherOrg = errors.New("a launcher at an organization or a group keeps its organization's login as its repository, e.g. acme; add it again from its organization's page")

// SealLauncherSecret seals plain, l's secret, bound to l's ID, with the
// key of its organization (LauncherOrg; secret.Sealer.SealOrg: the server
// key when organizations have no keys of their own), so a launcher at an
// organization or a project is on its organization's key from the start,
// as a repository's is. When that key can't be read or made it fails, and
// nothing is sealed with another key instead; a launcher at a level that
// names no organization is refused, never sealed with the server key.
func SealLauncherSecret(ctx context.Context, s *secret.Sealer, l launcher.Launcher, plain string) ([]byte, error) {
	if s == nil {
		return nil, errors.New("store: no sealer for the launcher's secret: set MERGEPACE_TOKEN_KEY")
	}
	org := LauncherOrg(l)
	if org == "" && l.Shared() {
		return nil, errNoLauncherOrg
	}
	return s.SealOrg(ctx, org, l.ID, plain)
}
