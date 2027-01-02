package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/levels"
)

// "Delete this organization's data" (#1906; trust design, section 13):
// what Mergepace keeps about one organization (or personal account) goes,
// in batches, sealed secrets first. Nothing on the code host changes. What
// goes is orgDeleteStages, its own audit rows included (#5094); an asked
// deletion leaves nothing of the organization behind (owner, 2026-12-25):
// once its stages are done, its own settings, their history and its code
// account go too, as after an uninstall (dropAskedOrg).

// Why an organization's data is deleted (org_deletes.reason).
const (
	// OrgDeleteAsked: someone pressed "Delete this organization's data".
	OrgDeleteAsked = "asked"
	// OrgDeleteUninstalled: the App was uninstalled from every repository
	// of the organization; deleting starts OrgDeleteWait later.
	OrgDeleteUninstalled = "uninstalled"
)

// OrgDeleteWait is how long after the App is uninstalled everywhere the
// organization's data is deleted; installing it again before then keeps
// everything.
const OrgDeleteWait = 30 * 24 * time.Hour

// OrgDeleteBy is the "cancelled by" of the access keys deleting an
// organization's data cancels.
const OrgDeleteBy = "Delete this organization's data"

// OrgDelete is one organization whose data is being deleted, or will be.
type OrgDelete struct {
	// Org is its login on the code host, in lower case.
	Org string
	// Host and OwnerID are its code host and stable ID there, for its
	// projects and settings, which are kept by ID; empty when unknown
	// (then those are left, never another organization's deleted).
	Host, OwnerID string
	// Reason is OrgDeleteAsked or OrgDeleteUninstalled; By who asked.
	Reason, By string
	// Asked is when it was asked for (or the App was uninstalled); Due
	// when deleting starts.
	Asked, Due time.Time
	// Started and Finished are zero until then.
	Started, Finished time.Time
	// Done rows were deleted, of about Total.
	Done, Total int64
	// Counting: the total is still being counted, one stage per batch,
	// or a stage took too long to count (orgDeleteCountTime): Total isn't
	// one to show.
	Counting bool
	// Repos are, for an uninstall, the repositories the App was removed
	// from (at most MaxOrgUninstallRepos): before the deletion starts, the
	// code host is asked again whether the App reaches any of them
	// (OrgUninstallsToCheck, OrgUninstallChecked).
	Repos []string
	// Checked is when the code host last confirmed, for an uninstall, that
	// the App reaches none of Repos (zero: never; see UninstallConfirmed).
	Checked time.Time
	// Fails is how many of its batches in a row failed or waited for its
	// code host (0 once one goes through), for the back-off, and
	// RetryAfter when the next is tried (zero: at once). Failed says its
	// last batch really failed: a wait for its code host isn't a failure
	// (#2437). The database keeps them, so every server copy reads the
	// same.
	Fails      int
	RetryAfter time.Time
	Failed     bool
	// WaitsForHost, on a deletion DeleteOrgBatch answers, says the batch
	// went over every stage that doesn't need the organization's code
	// host and the rest waits for it (errOrgNoHost): the deletion waits
	// as after a failure (Fails, RetryAfter; not Failed), and the other
	// due deletions go on.
	WaitsForHost bool
	// levelKeys are the level keys of its projects and repositories, read
	// when the deletion starts, before the launchers they're also found
	// through are gone.
	levelKeys []string
	// byteOrder is whether the database sorts text byte by byte
	// (DB.byteOrdered): only then is the key scan bounded above.
	byteOrder bool
}

// Deleting says the deletion has started and isn't finished.
func (d OrgDelete) Deleting() bool { return !d.Started.IsZero() && d.Finished.IsZero() }

// UninstallConfirmed says whether, at now, the code host's check lets a
// deletion after an uninstall start at the next batch: it confirmed the
// App reaches none of Repos once the deletion fell due, within the last
// orgUninstallCheckFor (as DeleteOrgBatch picks it). Never checked, or
// checked too long ago, is false: the deletion waits for the check.
func (d OrgDelete) UninstallConfirmed(now time.Time) bool {
	if d.Checked.IsZero() {
		return false
	}
	since := now.Add(-orgUninstallCheckFor)
	if d.Due.After(since) {
		since = d.Due
	}
	return !d.Checked.Before(since)
}

// Retrying says its last batch failed: it tries again on its own after
// RetryAfter. A batch that waited for its code host didn't fail (#2437).
func (d OrgDelete) Retrying() bool { return d.Failed }

// orgDeleteKey is an organization's login as org_deletes keeps it: lower case,
// and only a login that can be the first part of a repository name.
func orgDeleteKey(org string) (string, error) {
	org = strings.ToLower(strings.TrimSpace(org))
	if org == "" || strings.ContainsAny(org, "/ \t\r\n") {
		return "", errors.New("no organization to delete: its login is needed")
	}
	return org, nil
}

const orgDeleteColumns = `org, host, owner_id, reason, by_login, asked_at, due, started, finished, done, total, repos, (count_stage IS NOT NULL OR total_unknown), checked, fails, retry_after, failed`

func scanOrgDelete(row pgx.Row) (OrgDelete, error) {
	var d OrgDelete
	var started, finished, checked, retry *time.Time
	err := row.Scan(d.scanTo(&started, &finished, &checked, &retry)...)
	d.setTimes(started, finished, checked, retry)
	return d, err
}

// scanTo is where orgDeleteColumns are scanned to, in order; the times
// that may be NULL go to the pointers, for setTimes.
func (d *OrgDelete) scanTo(started, finished, checked, retry **time.Time) []any {
	return []any{&d.Org, &d.Host, &d.OwnerID, &d.Reason, &d.By, &d.Asked, &d.Due, started, finished, &d.Done, &d.Total, &d.Repos, &d.Counting, checked, &d.Fails, retry, &d.Failed}
}

// setTimes sets the times scanTo read (nil: zero).
func (d *OrgDelete) setTimes(started, finished, checked, retry *time.Time) {
	for _, t := range []struct {
		from *time.Time
		to   *time.Time
	}{{started, &d.Started}, {finished, &d.Finished}, {checked, &d.Checked}, {retry, &d.RetryAfter}} {
		if t.from != nil {
			*t.to = *t.from
		}
	}
}

// AskOrgDelete starts deleting d.Org's data now (d.Reason is set to
// OrgDeleteAsked). One already under way carries on as it is; one waiting
// for its 30 days after an uninstall starts now; one that finished before
// starts again, for what was saved since.
func (db *DB) AskOrgDelete(ctx context.Context, d OrgDelete, now time.Time) (OrgDelete, error) {
	return askOrgDelete(ctx, db.pool, d, now)
}

// orgDeleteQ is what askOrgDelete runs on: the pool, or a transaction
// (DeleteWorkspaceWithData asks one deletion for each code account).
type orgDeleteQ interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// askOrgDelete is AskOrgDelete on q.
func askOrgDelete(ctx context.Context, q orgDeleteQ, d OrgDelete, now time.Time) (OrgDelete, error) {
	org, err := orgDeleteKey(d.Org)
	if err != nil {
		return OrgDelete{}, err
	}
	row := q.QueryRow(ctx, `INSERT INTO org_deletes (org, host, owner_id, reason, by_login, asked_at, due)
		VALUES ($1, $2, $3, 'asked', $4, $5, $5)
		ON CONFLICT (org) DO UPDATE SET
			host = CASE WHEN org_deletes.host = '' THEN EXCLUDED.host ELSE org_deletes.host END,
			owner_id = CASE WHEN org_deletes.owner_id = '' THEN EXCLUDED.owner_id ELSE org_deletes.owner_id END,
			reason = 'asked', by_login = EXCLUDED.by_login, asked_at = EXCLUDED.asked_at, due = EXCLUDED.due,
			started = NULL, finished = NULL, stage = 0, keys = '{}', level_keys = '{}', done = 0, total = 0,
			count_stage = NULL, total_unknown = false, last_pass = false, retry_after = NULL, fails = 0, failed = false
		WHERE org_deletes.finished IS NOT NULL OR org_deletes.started IS NULL
		RETURNING `+orgDeleteColumns, org, d.Host, d.OwnerID, strings.TrimSpace(d.By), now.UTC())
	out, err := scanOrgDelete(row)
	if errors.Is(err, pgx.ErrNoRows) {
		// Under way already: it carries on, with the code host and owner
		// it was missing, if any, and at once rather than after a
		// failure's wait (its failures in a row start again from none,
		// so the page doesn't say it is retrying). It goes over every
		// stage again from the first, so the stages that found nothing
		// (or were passed over) without them find the organization's
		// rows now (DeleteOrgBatch). A total
		// already counted left those rows out, so it is unknown from now
		// on (the pages show no number rather than "12 of 9").
		if _, err := q.Exec(ctx, `UPDATE org_deletes SET
				host = CASE WHEN host = '' THEN $2 ELSE host END,
				owner_id = CASE WHEN owner_id = '' THEN $3 ELSE owner_id END,
				stage = 0, keys = '{}', last_pass = false,
				total_unknown = total_unknown OR started IS NOT NULL,
				retry_after = NULL, fails = 0, failed = false
			WHERE org = $1 AND ((host = '' AND $2 <> '') OR (owner_id = '' AND $3 <> ''))`, org, d.Host, d.OwnerID); err != nil {
			return OrgDelete{}, err
		}
		out, err = scanOrgDelete(q.QueryRow(ctx, `SELECT `+orgDeleteColumns+` FROM org_deletes WHERE org = $1`, org))
		if errors.Is(err, pgx.ErrNoRows) {
			return OrgDelete{}, nil
		}
	}
	return out, err
}

// OrgUninstalled notes that the App was uninstalled from every repository
// of org at at: its data is deleted OrgDeleteWait later, unless the App is
// installed again before (OrgInstalled). A deletion asked for or already
// waiting keeps its time (a repeated uninstall never puts it off). repos
// are the repositories it was removed from (the first
// MaxOrgUninstallRepos are kept): the deletion starts only once the code
// host confirms again that the App reaches none of them
// (OrgUninstallsToCheck).
func (db *DB) OrgUninstalled(ctx context.Context, org, host, ownerID string, repos []string, at time.Time) error {
	org, err := orgDeleteKey(org)
	if err != nil {
		return err
	}
	if len(repos) == 0 {
		return errors.New("no repositories the App was removed from: nothing is scheduled")
	}
	repos = repos[:min(len(repos), MaxOrgUninstallRepos)]
	_, err = db.pool.Exec(ctx, `INSERT INTO org_deletes (org, host, owner_id, reason, asked_at, due, repos)
		VALUES ($1, $2, $3, 'uninstalled', $4, $5, $6)
		ON CONFLICT (org) DO UPDATE SET
			host = EXCLUDED.host, owner_id = EXCLUDED.owner_id, reason = 'uninstalled', by_login = '',
			asked_at = EXCLUDED.asked_at, due = EXCLUDED.due, repos = EXCLUDED.repos, checked = NULL,
			started = NULL, finished = NULL, stage = 0, keys = '{}', level_keys = '{}', done = 0, total = 0,
			count_stage = NULL, total_unknown = false, last_pass = false, retry_after = NULL, fails = 0, failed = false
		WHERE org_deletes.finished IS NOT NULL`, org, host, ownerID, at.UTC(), at.UTC().Add(OrgDeleteWait), repos)
	return err
}

// MaxOrgUninstallRepos is how many of the repositories the App was
// removed from an uninstall keeps, to ask the code host about again
// before the deletion starts.
const MaxOrgUninstallRepos = 100

// orgUninstallCheckFor is how long the code host's answer that the App
// reaches none of an organization's repositories lets its deletion start.
const orgUninstallCheckFor = time.Hour

// OrgUninstallsToCheck lists, up to limit, the deletions after an
// uninstall that are due and haven't started, whose check with the code
// host (OrgUninstallChecked) is missing or older than an hour: they start
// only once the code host confirms again that the App reaches none of
// their repositories (fail closed: a reinstall whose delivery was lost
// keeps everything).
func (db *DB) OrgUninstallsToCheck(ctx context.Context, now time.Time, limit int) ([]OrgDelete, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+orgDeleteColumns+` FROM org_deletes
		WHERE reason = 'uninstalled' AND started IS NULL AND finished IS NULL AND due <= $1
			AND (checked IS NULL OR checked < GREATEST(due, $2))
		ORDER BY due, org LIMIT $3`, now.UTC(), now.UTC().Add(-orgUninstallCheckFor), max(limit, 1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrgDelete
	for rows.Next() {
		d, err := scanOrgDelete(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// OrgUninstallChecked notes that, at now, the code host confirmed the App
// reaches none of org's repositories: its deletion after the uninstall
// may start within the next hour.
func (db *DB) OrgUninstallChecked(ctx context.Context, org string, now time.Time) error {
	org, err := orgDeleteKey(org)
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `UPDATE org_deletes SET checked = $2
		WHERE org = $1 AND reason = 'uninstalled' AND started IS NULL`, org, now.UTC())
	return err
}

// OrgInstalled notes that the App was installed again on org: a deletion
// waiting for its 30 days after an uninstall is called off, and reports
// whether there was one. One that started (or was asked for) carries on.
func (db *DB) OrgInstalled(ctx context.Context, org string) (bool, error) {
	org, err := orgDeleteKey(org)
	if err != nil {
		return false, err
	}
	tag, err := db.pool.Exec(ctx, `DELETE FROM org_deletes WHERE org = $1 AND reason = 'uninstalled' AND started IS NULL`, org)
	return tag.RowsAffected() > 0, err
}

// OrgDeleteOf reads org's deletion, if there is one.
func (db *DB) OrgDeleteOf(ctx context.Context, org string) (OrgDelete, bool, error) {
	org, err := orgDeleteKey(org)
	if err != nil {
		return OrgDelete{}, false, err
	}
	d, err := scanOrgDelete(db.pool.QueryRow(ctx, `SELECT `+orgDeleteColumns+` FROM org_deletes WHERE org = $1`, org))
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgDelete{}, false, nil
	}
	return d, err == nil, err
}

// OrgDeletesOf reads the deletions of orgs (at most MaxOrgsPage, any
// case), by organization in lower case, in one read: for the server admin
// page (#2132). An organization with none is left out.
func (db *DB) OrgDeletesOf(ctx context.Context, orgs []string) (map[string]OrgDelete, error) {
	out := map[string]OrgDelete{}
	if len(orgs) == 0 {
		return out, nil
	}
	if len(orgs) > MaxOrgsPage {
		return nil, fmt.Errorf("store: OrgDeletesOf: %d organizations, at most %d", len(orgs), MaxOrgsPage)
	}
	keys := make([]string, 0, len(orgs))
	for _, o := range orgs {
		if k, err := orgDeleteKey(o); err == nil {
			keys = append(keys, k)
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT `+orgDeleteColumns+` FROM org_deletes WHERE org = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgDelete, error) { return scanOrgDelete(row) })
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		out[d.Org] = d
	}
	return out, nil
}

// orgDeleteStage is one kind of rows deleting an organization's data
// deletes, in order.
type orgDeleteStage struct {
	table string
	// key is the expression an index of table starts with (lower(repo)
	// or repo): the keys of org's rows are read from the index, a few
	// probes per repository on the server, and the rows deleted by them.
	// Empty: org's rows are found by match instead (small tables).
	key   string
	match string
	// keys, when set, reads the keys itself (rows kept by ID, not name),
	// for rows whose column key is in them.
	keys func(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error)
	// only narrows the rows further (a level's kind: an organization's
	// level key may equal a repository's, as both are host:ID).
	only string
	// cancel is a statement ($1 org, $2 now, $3 OrgDeleteBy) run once
	// instead of deleting: access keys are cancelled before their rows go,
	// so every copy refuses them at once, and org's repositories are taken
	// out of worker keys shared with another organization.
	cancel string
	// keepNoHost: the stage waits while the organization's code host
	// isn't known, as the stages that need it find their rows through
	// these (the level keys of its repositories in repo_settings, its
	// account ID in org_repos).
	keepNoHost bool
	// uncounted: the rows aren't counted in the total shown (nor in the
	// rows done): they are bookkeeping, not the organization's data.
	uncounted bool
	// before, when set, runs in the batch's transaction each time the
	// stage runs, before its rows are deleted (the keys' stage:
	// orgKeysStage).
	before func(ctx context.Context, tx pgx.Tx, d OrgDelete) error
	// bump, when set, tells every server copy that settings changed, in
	// the batch that deleted some of table's rows (each copy reads
	// settings again only when the counter moves). requeued reports
	// whether it queued a recheck of open pull requests (the server copy
	// is woken for it once the batch commits).
	bump func(ctx context.Context, tx pgx.Tx, d OrgDelete) (requeued bool, err error)
	// keep, when set, is the condition (with @org for the organization)
	// that a row belongs to a repository that moved out of the
	// organization: during the deletion (org_delete_moves, RenameRepo),
	// so the move finds it once the deletion has finished (#2615), or,
	// for its history, before it too (movedHistoryNames, #4246). That row
	// stays.
	keep string
}

// keepMoved builds a stage's keep: cond matches the row to m, a
// repository noted in org_delete_moves for the organization's deletion.
func keepMoved(cond string) string {
	return `EXISTS (SELECT 1 FROM org_delete_moves m WHERE m.org = @org AND ` + cond + `)`
}

// keepWhere is st's keep as a condition on the rows to delete, with the
// organization as parameter $p ("" when st keeps nothing).
func (st orgDeleteStage) keepWhere(p int) string {
	if st.keep == "" {
		return ""
	}
	return ` AND NOT ` + strings.ReplaceAll(st.keep, "@org", fmt.Sprintf("$%d", p))
}

// keepMovedHistory keeps a moved repository's history rows in table (its
// repo column is the repository's name, which the history rows keep and
// RenameRepo doesn't rename), by the names movedHistoryNames lists. The
// list is read once per statement (ARRAY of a subquery that doesn't
// depend on the row), not for each row of the big history tables.
// Showing that history under the new name is not done here.
func keepMovedHistory(table string) string {
	return `lower(` + table + `.repo) = ANY (ARRAY(` + movedHistoryNames + `))`
}

// movedHistoryNames are the names, in lower case, whose history rows the
// deletion of @org's data keeps, as they belong to a repository that
// moved out of it:
//   - during the deletion (org_delete_moves): the names it has in its
//     saved settings and launchers, which stay for the move (#4224);
//   - before it (#4246): the old names RenameRepo saved for it
//     (moved_old_names) in the organization, when the organization it is
//     in now (moved_repos) is another one. An old name another
//     repository has taken is dropped, its rows going with the
//     organization's as they can't be told apart: by RenameRepo and
//     TakeOnRepo when that repository moves there or is first served
//     under it, and here, in every batch, when settings are saved
//     under it for another repository (#4269).
const movedHistoryNames = `SELECT lower(rs.repo) FROM org_delete_moves m JOIN repo_settings rs ON rs.host = m.host AND rs.repo_id = m.repo_id WHERE m.org = @org
		UNION SELECT lower(l.repo) FROM org_delete_moves m JOIN launchers l ON l.host = m.host AND l.repo_id = m.repo_id WHERE m.org = @org
		UNION SELECT o.name FROM moved_old_names o JOIN moved_repos r ON r.host = o.host AND r.repo_id = o.repo_id
			WHERE o.owner = @org AND r.owner <> @org
			AND NOT EXISTS (SELECT 1 FROM repo_settings s WHERE s.repo = o.name AND NOT (s.host = o.host AND s.repo_id = o.repo_id))`

// keepLevel keeps a moved repository's rows in a level table (its level
// key is store.RepoKey).
func keepLevel(table string) string {
	return keepMoved(table + `.level_kind = 'repo' AND ` + table + `.level_key = m.host || ':' || m.repo_id`)
}

// keepUsageBucket keeps a moved repository's budget buckets: they match
// its level key in lower case and under both kinds a repository's level
// has had (repository, repo), as the stage that deletes them does, so no
// bucket the deletion finds by the key is deleted for a difference of
// case or kind.
var keepUsageBucket = keepMoved(`usage_buckets.level_kind IN ('repository', 'repo') AND lower(usage_buckets.level_key) = lower(m.host || ':' || m.repo_id)`)

// bumpLevelSettings raises the counter of changes to settings at every
// level (settings_version) and, as any change that can change merge
// decisions does (docs/design/projects/README.md, "After a change: recheck
// open pull requests"), queues the recheck of the organization's
// repositories in the same transaction: their "may merge" results are
// held first, so none decided under the removed settings stays posted.
func bumpLevelSettings(ctx context.Context, tx pgx.Tx, d OrgDelete) (bool, error) {
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return false, err
	}
	if err := queueRecheck(ctx, tx, levels.Org, orgRecheckKey(d), d.Org, v); err != nil {
		return false, fmt.Errorf("queueing the recheck: %w", err)
	}
	return true, nil
}

// orgRecheckKey is the key of the organization's recheck: its level key
// (host:ID), as its own settings changes queue it; without its ID, one
// made from its login, so it is never one of another organization's.
func orgRecheckKey(d OrgDelete) string {
	if d.OwnerID != "" {
		return d.Host + ":" + d.OwnerID
	}
	return d.Host + ":login:" + d.Org
}

// bumpRepoSettings is bumpSettingsChanges as a stage's bump.
func bumpRepoSettings(ctx context.Context, tx pgx.Tx, _ OrgDelete) (bool, error) {
	return false, bumpSettingsChanges(ctx, tx)
}

// levelBelowOrg keeps the organization's own level out of a level table
// (a project's rows are its history only: projects hold no settings).
const levelBelowOrg = `level_kind IN ('project', 'repo')`

// levelOrg is the organization's own level in a level table.
const levelOrg = `level_kind = 'org'`

// orgOf matches a repository name of org ($1) in a table without an index
// for it.
const orgOf = `lower(split_part(repo, '/', 1)) = $1`

// keyHasOrg matches a worker key (no repo, its repositories in
// repos) naming one of org's ($1) repositories, through the index on
// repo_orgs(repos); keyHasOther one naming a repository of another
// organization.
const (
	keyHasOrg   = `repo_orgs(repos) @> ARRAY[$1::text]`
	keyHasOther = `EXISTS (SELECT 1 FROM unnest(repos) AS r WHERE lower(split_part(r, '/', 1)) <> $1)`
)

// keyDropOrg takes org's ($1) repositories (and their IDs) out of the
// worker keys that also name another organization's. Such a key was
// cancelled with the others (the key itself names its repositories, so
// it can't be narrowed while it works); a key made since is cancelled
// here. The other organization keeps the row, without org's names.
const keyDropOrg = `UPDATE agent_tokens SET
		repos = ARRAY(SELECT r FROM unnest(repos) WITH ORDINALITY AS u(r, i) WHERE lower(split_part(r, '/', 1)) <> $1 ORDER BY i),
		repo_ids = CASE WHEN cardinality(repo_ids) = cardinality(repos)
			THEN ARRAY(SELECT x FROM unnest(repos, repo_ids) WITH ORDINALITY AS u(r, x, i) WHERE lower(split_part(r, '/', 1)) <> $1 ORDER BY i)
			ELSE repo_ids END,
		cancelled = COALESCE(cancelled, $2),
		cancelled_by = CASE WHEN cancelled IS NULL THEN $3 ELSE cancelled_by END,
		cancelled_by_id = CASE WHEN cancelled IS NULL THEN 0 ELSE cancelled_by_id END,
		changed = clock_timestamp()
	WHERE ` + keyHasOrg + ` AND ` + keyHasOther

// orgDeleteStages are what goes, in order: sealed secrets first (the
// organization's own sealing key, which alone destroys every secret sealed
// with it (#983); kept, detached from the organization, only while a
// repository that moved to another organization still has secrets sealed
// with it, until the re-seal moves them: orgKeysStage), then launchers'
// secrets, task webhooks' secrets, CI launcher offers, connections, access keys waiting to be
// shown once),
// access keys cancelled next (worker keys naming any of org's
// repositories included), then settings below the
// organization, the organization's own under its code account's key, and projects, roles and invite links given there, claims,
// usage, stats and history, the
// access keys' rows (worker keys naming only org's repositories; org's
// repositories out of the others), and last each repository's settings and place.
var orgDeleteStages = []orgDeleteStage{
	// The organization's key: kept, detached from it, while a repository
	// that moved to another organization still has secrets sealed with it
	// (orgKeysStage).
	{table: "org_keys", match: `org = $1`, before: orgKeysStage},
	{table: "launchers", key: "lower(repo)", keep: keepMoved(`launchers.host = m.host AND launchers.repo_id = m.repo_id`)},
	// Task webhooks' secrets, by the repository in lower case (#254).
	{table: "task_hook_secrets", key: "id"},
	{table: "ci_launcher_offers", key: "lower(repo)", keep: keepMoved(`ci_launcher_offers.repo_host = m.host AND ci_launcher_offers.repo_id = m.repo_id`)},
	// Connections keep their level's key (store.RepoKey for a
	// repository) and the repository's name: their sealed secrets go with
	// the launchers' (#346), found by either. A shared one (a project's,
	// moved to its repositories, #806) keeps its project's ID.
	{table: "connections", only: `level IN ('shared', 'repo')`, key: "level_id", keys: orgLevelKeys, keep: keepConnection},
	{table: "connections", match: `level = 'repo' AND ` + orgOf, keep: keepConnection},
	{table: "new_keys", match: orgOf},
	{table: "agent_tokens", cancel: `UPDATE agent_tokens SET cancelled = $2, cancelled_by = $3, cancelled_by_id = 0, changed = clock_timestamp()
		WHERE (` + orgOf + ` OR ` + keyHasOrg + `) AND cancelled IS NULL`},
	{table: "level_settings_history", only: levelBelowOrg, key: "level_key", keys: orgLevelKeys, keep: keepLevel("level_settings_history")},
	{table: "level_settings", only: levelBelowOrg, key: "level_key", keys: orgLevelKeys, bump: bumpLevelSettings, keep: keepLevel("level_settings")},
	{table: "audit", only: levelBelowOrg, key: "level_key", keys: orgLevelKeys, keep: keepLevel("audit")},
	// The organization's own audit rows kept under its code account's key
	// (host:ID, from before organizations were made in Mergepace; #5094).
	// Those under the ID of a workspace go when it
	// is deleted (DeleteWorkspaceWithData).
	{table: "audit", only: levelOrg, key: "level_key", keys: orgGrantKeys},
	// The organization's own settings and their history kept under its
	// code account's key (host:ID, from before organizations were made in
	// Mergepace). Those under the ID of its workspace go once the stages
	// are done, for an asked deletion (dropAskedOrg).
	{table: "level_settings_history", only: levelOrg, key: "level_key", keys: orgGrantKeys},
	{table: "level_settings", only: levelOrg, key: "level_key", keys: orgGrantKeys, bump: bumpLevelSettings},
	// Budget buckets name a repository by its level key (store.RepoKey,
	// #2899) or, when its key wasn't known, its name (kept 8 days), the
	// organization by its login or level key. A
	// repository that moved out during the deletion keeps those under its
	// key, of either kind and in any case (keepUsageBucket).
	{table: "usage_buckets", match: `level_kind IN ('repository', 'repo') AND lower(split_part(level_key, '/', 1)) = $1`},
	{table: "usage_buckets", only: `level_kind IN ('repository', 'repo')`, key: "lower(level_key)", keys: orgBucketKeysLower, keep: keepUsageBucket},
	{table: "usage_buckets", only: `level_kind IN ('organization', 'org')`, key: "lower(level_key)", keys: orgOwnKeys},
	// A workspace budget's spending (#805) whose repositories are all the
	// organization's (orgSharedBudgets).
	{table: "usage_buckets", only: `level_kind = 'shared'`, key: "lower(level_key)", keys: orgSharedBudgets},
	// Roles given at the organization (#4372; grants, migration 0139; a
	// project holds none since migration 0214).
	{table: "grants", only: `level = 'org'`, key: "level_id", keys: orgPeopleKeys},
	// Invite links made at the organization, open, used or withdrawn
	// (#4419; invites, migration 0140, keyed as grants are).
	{table: "invites", only: `level = 'org'`, key: "level_id", keys: orgPeopleKeys},
	{table: "projects", key: "id::text", keys: orgProjects, bump: bumpLevelSettings},
	{table: "deleted_projects", key: "id::text", keys: orgDeletedProjects},
	// An old name of a moved repository that another repository's
	// settings are saved under now isn't kept for (movedHistoryNames):
	// before the history stages, which read them (#4246).
	{table: "moved_old_names", match: `owner = $1 AND EXISTS (SELECT 1 FROM repo_settings s
		WHERE s.repo = moved_old_names.name AND NOT (s.host = moved_old_names.host AND s.repo_id = moved_old_names.repo_id))`, uncounted: true},
	{table: "leases", key: "lower(repo)", keep: keepMovedHistory("leases")},
	{table: "claim_ends", key: "lower(repo)", keep: keepMovedHistory("claim_ends")}, // why claims ended (#2752)
	{table: "worker_waits", match: orgOf},
	// The computers its workers waited from, kept a day (#1860).
	{table: "worker_computers", match: orgOf},
	{table: "launcher_starts", key: "lower(repo)", keep: keepMovedHistory("launcher_starts")},
	{table: "usage_reservations", match: orgOf},
	{table: "usage_assumed", key: "lower(repo)", keep: keepMovedHistory("usage_assumed")},
	{table: "usage_reports", key: "lower(repo)", keep: keepMovedHistory("usage_reports")},
	{table: "usage_runs", key: "lower(repo)", keep: keepMovedHistory("usage_runs")},
	{table: "usage_tasks", key: "lower(repo)", keep: keepMovedHistory("usage_tasks")},
	{table: "usage_daily", key: "lower(repo)", keep: keepMovedHistory("usage_daily")},
	{table: "usage_estimates", key: "lower(repo)", keep: keepMovedHistory("usage_estimates")},
	{table: "stats_daily", key: "lower(repo)", keep: keepMovedHistory("stats_daily")},
	{table: "stats_pulls", key: "lower(repo)", keep: keepMovedHistory("stats_pulls")},
	{table: "stats_tasks", key: "lower(repo)", keep: keepMovedHistory("stats_tasks")},
	{table: "stats_runs", key: "lower(repo)", keep: keepMovedHistory("stats_runs")},
	{table: "stats_files", key: "lower(repo)", keep: keepMovedHistory("stats_files")},
	{table: "stats_blockers", key: "lower(repo)", keep: keepMovedHistory("stats_blockers")},
	{table: "stats_breaks", key: "lower(repo)", keep: keepMovedHistory("stats_breaks")},
	// Code host reviews name reviewers' accounts (#2581).
	{table: "stats_host_reviews", key: "lower(repo)", keep: keepMovedHistory("stats_host_reviews")},
	// The flow facts' daily roll-up, kept by the repository in lower case
	// (#6464), like the other stats rows.
	{table: "flow_facts_daily", key: "repo", keep: keepMovedHistory("flow_facts_daily")},
	{table: "replays", key: "lower(repo)", keep: keepMovedHistory("replays")},
	{table: "events", key: "lower(repo)", keep: keepMovedHistory("events")},
	{table: "event_once", key: "lower(repo)", keep: keepMovedHistory("event_once")},
	// The connections' read and write log, by the organization it keeps.
	{table: "connection_log", match: `org = $1`},
	{table: "connection_log_counts", match: `org = $1`},
	// GitHub's cached answers hold bodies of the organization's pull
	// requests, issues and files; they are kept by installation
	// ("installation:<login>", as the GitHub client's keyFor builds it).
	{table: "github_cache", match: `installation = 'installation:' || $1::text`},
	// Recent CI runs and jobs, kept by the repository in lower case (#3500).
	{table: "ci_runs", key: "repo"},
	{table: "ci_jobs", key: "repo"},
	{table: "ci_events", key: "repo"},
	// The last push to each repository branch, kept as ci_runs (#3895).
	{table: "ci_pushes", key: "repo"},
	// When each repository's security alerts last changed (alert_marks).
	{table: "alert_marks", key: "repo"},
	// The apps whose check suites stay empty in each repository (#169).
	{table: "ci_noruns", key: "repo"},
	// Answers about the repository's commits (accounts, changed files),
	// kept by the repository in lower case (#3509).
	{table: "commit_facts", key: "repo"},
	{table: "approvals", key: "repo"},
	// Whether a new head carries an approval, by the repository in lower
	// case (#5061).
	{table: "approval_carries", key: "repo"},
	// What a kind's approval needs to stay after a new commit, by the
	// repository in lower case (#1235).
	{table: "approval_kind_moves", key: "repo"},
	{table: "approval_kind_versions", key: "repo"},
	// Kinds' change requests, by the repository in lower case (#1514).
	{table: "change_requests", key: "repo"},
	{table: "agents_seen", key: "repo"},
	{table: "dispatch_holds", key: "repo"},
	{table: "found_entries", key: "repo"},
	// Issue templates' names, files and labels (#1753).
	{table: "issue_templates", key: "lower(repo)"},
	{table: "setup_results", key: "lower(repo)"},
	{table: "notifications", match: orgOf},
	{table: "pr_follows", key: "lower(repo)"},
	// Follow-ups keep their repository in lower case (#2403).
	{table: "follow_ups", key: "repo"},
	{table: "follow_up_drops", key: "repo"},
	// Decisions keep their repository in lower case, the logins of who
	// recorded and struck each, and outside text (#4937).
	{table: "decisions", key: "repo"},
	// Task allows keep their repository in lower case and the login of the
	// person who allowed the task (#2669).
	{table: "task_allows", key: "repo"},
	// The signatures of task webhook requests acted on, by the repository
	// in lower case (#254).
	{table: "task_hook_seen", key: "repo_key"},
	// Agent checks keep their repository in lower case and the names of
	// the agents that reported them (#154).
	{table: "agent_checks", key: "repo"},
	// Principle results keep their repository in lower case (#3491).
	{table: "principle_results", key: "repo"},
	{table: "principle_review_answers", key: "repo"},
	// Principle waivers keep their repository in lower case and the login
	// and account ID of the admin who gave each (#3741).
	{table: "principle_waivers", key: "repo"},
	// Security findings keep their repository in lower case, sealed
	// (#5351).
	{table: "security_findings", key: "repo"},
	// Triage notes and their issues' state keep their repository in lower
	// case (#5597, #5833).
	{table: "triage_notes", key: "repo"},
	{table: "triage_issues", key: "repo"},
	// Hidden Needs you items keep their repository in lower case and the
	// login of who hid each (#5656).
	{table: "needs_you_hidden", key: "repo"},
	// The code and test patterns in force keep their repository in lower
	// case and the logins of the admins who accepted or ignored one (#3677).
	{table: "principle_patterns", key: "repo"},
	// Closed prerequisites keep their repository in lower case (#3696).
	{table: "issue_states", key: "repo"},
	// The merge-check sweep's facts keep their repository in lower case
	// (#3697).
	{table: "sweep_repos", key: "repo"},
	{table: "sweep_pulls", key: "repo"},
	// Tasks waiting for an open pull request keep their repository in
	// lower case (#3522).
	{table: "task_waits", key: "repo"},
	// So do the pushed branches waiting for their pull requests (#6256).
	{table: "pending_handoffs", key: "repo"},
	{table: "interrupted_tasks", key: "repo"},
	// Accounts held for credits, by the repository whose stop made the
	// hold (#1468).
	{table: "account_holds", key: "repo"},
	// And the tasks given back as already done (#64).
	{table: "already_done", key: "repo"},
	// So do the paths kept for tasks with no Paths line (#4123).
	{table: "task_paths", key: "repo"},
	// Review rounds per task and the "Hand it out again" marks, with the
	// login of the person who pressed it, by the repository in lower case
	// (#316).
	{table: "task_rounds", key: "repo"},
	{table: "task_round_marks", key: "repo"},
	// Claims given back per task, by the repository in lower case
	// (#5114).
	{table: "task_givebacks", key: "repo"},
	// Tasks held for builder starts on their way, by the repository in
	// lower case (#5876).
	{table: "start_holds", key: "repo"},
	// Since when open pull requests' review states are unknown, by the
	// repository in lower case (#5925).
	{table: "unknown_since", key: "repo"},
	// Repositories' references and the text read for them, by the
	// repository in lower case (#4540); the server's (repo '') stay.
	{table: "agent_references", key: "repo"},
	// Skills waiting for an admin, keyed as agent_references (#179).
	{table: "skill_reviews", key: "repo"},
	// Must-read: the versions the repositories' claims and pull requests
	// use, and what their runs received, by the repository in lower case
	// (#1226); then the kept texts nothing uses any more, the
	// organization's own documents' among them.
	{table: "reference_version_uses", key: "repo"},
	{table: "reference_reads", key: "repo"},
	{table: "reference_versions", match: `$1::text <> '' AND NOT EXISTS (SELECT 1 FROM reference_version_uses u
		WHERE u.reference_id = reference_versions.reference_id AND u.version = reference_versions.version)`},
	// Quarantined flaky tests and the failed tests read for them keep
	// their repository in lower case (#3940).
	{table: "quarantine", key: "repo"},
	{table: "quarantine_reads", key: "repo"},
	// Each person's last visit to Today keeps its repository in lower case
	// (#3273).
	{table: "last_visits", key: "repo"},
	// The router's saved snapshot parts keep their repository in lower
	// case (#3698).
	{table: "router_snapshots", key: "repo"},
	// The deploy fact keeps its repository in lower case and the
	// environment's address (#860).
	{table: "deploy_facts", key: "repo"},
	// Whether CI runs on the merge queue's event keeps its repository in
	// lower case (#4790).
	{table: "merge_queue_facts", key: "repo"},
	// Work passed to a repository's leader copy keeps its repository in
	// lower case and webhook bodies (#3953).
	{table: "leader_handoffs", key: "repo"},
	// Pushes to task branches keep their repository in lower case (#4220).
	{table: "branch_pushes", key: "repo"},
	// So do the leftover branches' heads and looks (#1647).
	{table: "leftover_heads", key: "repo"},
	{table: "leftover_looks", key: "repo"},
	// So do Mergepace's tries to update pull requests' branches (#4706).
	{table: "branch_tries", key: "repo"},
	// And what each repository was told about settings on by default (#1916).
	{table: "new_defaults_told", key: "repo"},
	// So do the heads Mergepace added to the merge queue (#4839).
	{table: "merge_queued", key: "repo"},
	// And Mergepace's own merge trains (#5870).
	{table: "merge_trains", key: "repo"},
	// And the pull requests those trains left out (#5975).
	{table: "merge_train_left", key: "repo"},
	// And what Mergepace knows of each pull request for its trains (#6452).
	{table: "train_marks", key: "repo"},
	// And the due background work of each repository (#4898; server-wide
	// rows, repo '', name no organization and stay).
	{table: "due_work", key: "repo"},
	// And the webhook work waiting for later (#4907).
	{table: "webhook_work", key: "repo"},
	// The ticks auto suggestions held on and the changes Mergepace made
	// for them keep their repository in lower case (#4933).
	{table: "suggestion_ticks", key: "repo"},
	{table: "suggestions_applied", key: "repo"},
	// And each repository's routing.first as last seen (#4987).
	{table: "suggestion_first_seen", key: "repo"},
	{table: "repo_viewers", key: "lower(repo)"},
	// Whether each repository is private, for what pages say (#1756), by
	// the repository in lower case.
	{table: "repo_visibility", key: "repo"},
	{table: "ci_logins", key: "lower(repo)"},
	// The repository's own task list and its change counter (titles,
	// files and who changed them), and its improvement proposals (#3402).
	// account_writes stays: it names only code host accounts, never an
	// organization or a repository, and is cleaned up by age.
	{table: "own_tasks", key: "lower(repo)"},
	{table: "own_task_rate", key: "repo"},
	{table: "proposals", key: "repo"},
	// Repeated review findings (file patterns, no text), the Report reads
	// and the "may merge" results hold a repository's name and pull
	// requests (#3402). The reads and results key on repo_key.
	{table: "review_findings", key: "repo"},
	{table: "review_findings_given", key: "repo"},
	// Not now on Today's "Make this a rule?", by the repository in lower
	// case (#1550).
	{table: "findings_not_now", key: "repo"},
	{table: "replay_jobs", key: "repo_key"},
	{table: "merge_check_yes", key: "repo_key"},
	{table: "posted_checks", key: "repo_key"},
	// Each repository's merged pull requests and their changed files
	// (#6195), by the repository in lower case.
	{table: "merged_pull_files", key: "repo_key"},
	{table: "agent_tokens", match: `(` + orgOf + ` OR (` + keyHasOrg + ` AND NOT ` + keyHasOther + `))`},
	{table: "agent_tokens", cancel: keyDropOrg},
	{table: "repo_settings", key: "repo", bump: bumpRepoSettings, keepNoHost: true,
		keep: keepMoved(`repo_settings.host = m.host AND repo_settings.repo_id = m.repo_id`)},
	{table: "org_repos", match: `org = $1`, keepNoHost: true},
	// Where org's repositories are now (RenameRepo): after the budget
	// buckets, which a row naming another owner keeps.
	{table: "moved_repos", match: `owner = $1`},
	// The old names in org of its repositories (RenameRepo), after the
	// history they keep (#4246); those of a repository in another
	// organization now stay, for its history under them.
	{table: "moved_old_names", match: `owner = $1 AND NOT EXISTS (SELECT 1 FROM moved_repos r
		WHERE r.host = moved_old_names.host AND r.repo_id = moved_old_names.repo_id AND r.owner <> $1)`, uncounted: true},
}

// keepConnection keeps a moved repository's connections.
var keepConnection = keepMoved(`connections.level = 'repo' AND connections.level_id = m.host || ':' || m.repo_id`)

// deleteSome deletes at most limit of org's rows in st's table, by keys
// when it has a key.
func (st orgDeleteStage) deleteSome(ctx context.Context, tx pgx.Tx, org string, keys []string, limit int) (int64, error) {
	where, arg := st.match, any(org)
	if st.key != "" {
		where, arg = st.key+` = ANY($1)`, keys
	}
	if st.only != "" {
		where += ` AND ` + st.only
	}
	args := []any{arg, limit}
	if st.keep != "" {
		where += st.keepWhere(3)
		args = append(args, org)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM `+st.table+` WHERE ctid IN (SELECT ctid FROM `+st.table+` WHERE `+where+` LIMIT $2)`, args...)
	return tag.RowsAffected(), err
}

// count counts org's rows in st's table, for the total shown.
func (st orgDeleteStage) count(ctx context.Context, tx pgx.Tx, d OrgDelete) (int64, error) {
	if st.cancel != "" || st.uncounted {
		return 0, nil
	}
	where, arg := st.match, any(d.Org)
	if st.key != "" {
		keys, err := st.keysOf(ctx, tx, d)
		if err != nil || len(keys) == 0 {
			return 0, err
		}
		where, arg = st.key+` = ANY($1)`, keys
	}
	if st.only != "" {
		where += ` AND ` + st.only
	}
	args := []any{arg}
	if st.keep != "" {
		where += st.keepWhere(2)
		args = append(args, d.Org)
	}
	var n int64
	err := tx.QueryRow(ctx, `SELECT count(*) FROM `+st.table+` WHERE `+where, args...).Scan(&n)
	return n, err
}

// orgDeleteCountTime is how long counting one stage's rows (its keys
// and its count, all its statements together) may take, by default
// (orgBatchOpts.countTime in tests): a huge table would otherwise make the
// batch run out of time every time. A count that takes longer leaves the
// total unknown (Counting stays true, so the pages say "Deleting…" with no
// number), and the deletion goes on.
const orgDeleteCountTime = 15 * time.Second

// errCountSlow is why a count that ran past its deadline stopped before
// its next statement (deadlineTx).
var errCountSlow = errors.New("the count took too long")

// deadlineTx is a transaction whose statements all end by deadline: each
// runs with the statement timeout set to the time left, and none starts
// once it has passed (errCountSlow). It is the count's deadline as a
// time, not a context one: a context ended in the middle of a statement
// closes the connection (pgx), losing the batch's transaction with it,
// while a statement timeout only cancels that statement.
//
// Only Exec, Query and QueryRow are bounded: every other method (CopyFrom,
// SendBatch, Begin, Prepare, LargeObjects…) is pgx.Tx's own, with no
// statement timeout and no check of the deadline. A count (count, keysOf)
// must call only those three.
type deadlineTx struct {
	pgx.Tx
	deadline time.Time
}

// limit sets the statement timeout to the time left, or fails once there
// is none.
func (t deadlineTx) limit(ctx context.Context) error {
	left := time.Until(t.deadline)
	if left <= 0 {
		return errCountSlow
	}
	_, err := t.Tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, strconv.FormatInt(max(left.Milliseconds(), 1), 10))
	return err
}

func (t deadlineTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := t.limit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, sql, args...)
}

func (t deadlineTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := t.limit(ctx); err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, sql, args...)
}

func (t deadlineTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := t.limit(ctx); err != nil {
		return errRow{err}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

// errRow is a pgx.Row that fails with err.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// countWithin counts st's rows of d's organization, as count does, all
// within limit (deadlineTx): a count that takes longer is unknown (known
// false), not an error. It runs in a savepoint, always rolled back (it
// only reads), so the time limit ends with it and a count cut off leaves
// the batch's transaction usable.
func (st orgDeleteStage) countWithin(ctx context.Context, tx pgx.Tx, d OrgDelete, limit time.Duration) (n int64, known bool, err error) {
	if st.cancel != "" {
		return 0, true, nil
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() {
		if rerr := sp.Rollback(ctx); rerr != nil && err == nil {
			err = rerr
		}
	}()
	n, err = st.count(ctx, deadlineTx{Tx: sp, deadline: time.Now().Add(limit)}, d)
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, errOrgNoHost):
		// Its rows are deleted only once the code host is known: none
		// to count until then (the total grows to what's done).
		return 0, true, nil
	case errors.Is(err, errCountSlow), errors.As(err, &pgErr) && pgErr.Code == "57014" && ctx.Err() == nil:
		// Past the deadline, or the statement timeout: too long to
		// count.
		return 0, false, nil
	case err != nil:
		return 0, false, err
	}
	return n, true, nil
}

// orgSharedBudgets are the IDs, in lower case, of the workspace budgets
// that hold repositories and only the organization's own (by their code
// host and ID, as orgLevelKeys finds them): their spending counts go with
// the organization's data. A budget with a repository of another
// organization keeps its counts, so no other repository's budget counts
// less.
func orgSharedBudgets(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	mine, err := orgLevelKeys(ctx, tx, d)
	if err != nil {
		return nil, err
	}
	if mine == nil {
		mine = []string{}
	}
	rows, err := tx.Query(ctx, `SELECT lower(b.id::text) FROM workspace_budgets b
		WHERE EXISTS (SELECT 1 FROM workspace_budget_repos r WHERE r.budget_id = b.id)
			AND NOT EXISTS (SELECT 1 FROM workspace_budget_repos r WHERE r.budget_id = b.id
				AND NOT (r.host || ':' || r.repo_id = ANY($1::text[])))`, mine)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
