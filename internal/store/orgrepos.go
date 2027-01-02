package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// orgReposLock is the first key of the advisory locks under which one
// organization's repositories are counted and added (the second is
// orgLockKey), apart from the keys' and launchers' locks.
const orgReposLock int32 = 0x6f727270 // "orrp"

// repoKey is repo's row key in org_repos (lower case), and its
// organization as written; an error when repo isn't owner/name.
func repoKey(repo string) (key, org string, err error) {
	org = orglimits.OrgOf(repo)
	key = strings.ToLower(strings.TrimSpace(repo))
	if org == "" || strings.HasSuffix(key, "/") {
		return "", "", fmt.Errorf("%q isn't owner/name", repo)
	}
	return key, org, nil
}

// TakeOnRepo records repo ("owner/name") as a repository Mergepace serves,
// counted against its organization's cap of repositories
// (orglimits.Repositories; launch design, "Limits per organization on a
// shared server"), and reports whether repo now holds a place. A
// repository already recorded is never refused, even above a lowered cap.
// A new one is counted and added in one transaction under its
// organization's advisory lock, so two server copies can't both add the
// last one; at the cap it is refused with *orglimits.FullError, naming
// repo's organization as written. Any other error means it couldn't be
// counted: the caller refuses the repository (fail closed).
//
// delivered is for a delivery from the code host: one for a repository
// freed by "Stop using Mergepace" (FreeRepo) doesn't take its place back
// (false, and *orglimits.FullError when its organization is full); it is
// taken back only when someone uses Mergepace there again.
func (db *DB) TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error) {
	return db.TakeOnRepoOwned(ctx, repo, 0, now, delivered)
}

// TakeOnRepoOwned is TakeOnRepo that also records ownerID, the account ID
// of repo's owner on the code host, when the caller knows it (0 when it
// doesn't): from a delivery that names it, never from a new call to the
// code host (#2052). It is recorded only on a row taken on as new (no row,
// or a dropped one: droppedRow) that has none yet, so a row keeps the
// first ID recorded for it: a repository already holding a place, one
// freed, or one recorded before migration 0068 (NULL) never gets one from
// here, and another account's ID never replaces it.
func (db *DB) TakeOnRepoOwned(ctx context.Context, repo string, ownerID int64, now time.Time, delivered bool) (bool, error) {
	key, org, err := repoKey(repo)
	if err != nil {
		return false, err
	}
	// Most calls are for a repository already recorded: one read, no lock.
	if held, freed, err := repoTaken(ctx, db.pool, key); err != nil || held {
		return held, err
	} else if freed && delivered {
		return false, db.roomFor(ctx, db.pool, org)
	}
	taken := false
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		keys, err := orgReposLockKeys(ctx, tx, org)
		if err != nil {
			return err
		}
		if err := lockOrgs(ctx, tx, orgReposLock, keys); err != nil {
			return err
		}
		// A new organization counts against the server-wide cap a day, so
		// one more lock keeps two copies from taking the last place.
		if db.limits().NewOrgsPerDay() > 0 {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, orgReposLock, newOrgsLock); err != nil {
				return err
			}
		}
		// Another copy may have added it while this one waited.
		held, freed, err := repoTaken(ctx, tx, key)
		if err != nil || held {
			taken = held
			return err
		}
		if err := db.newOrgRoom(ctx, tx, org, now); err != nil {
			return err
		}
		if err := db.roomFor(ctx, tx, org); err != nil || freed && delivered {
			return err
		}
		// A freed repository taken again keeps its first taken, so a
		// returning organization isn't counted as new today (newOrgRoom),
		// and records the take-on in dropped (lastBack); a dropped one is
		// taken as new, as if its row were gone.
		if _, err := tx.Exec(ctx, `INSERT INTO org_repos (repo, org, taken, owner_id) VALUES ($1, $2, $3, $4)
			ON CONFLICT (repo) DO UPDATE SET freed = NULL,
				dropped = CASE WHEN `+droppedRow+` THEN NULL ELSE EXCLUDED.taken END,
				taken = CASE WHEN `+droppedRow+` THEN EXCLUDED.taken ELSE org_repos.taken END,
				owner_id = CASE WHEN `+droppedRow+` THEN COALESCE(org_repos.owner_id, EXCLUDED.owner_id) ELSE org_repos.owner_id END`,
			key, strings.ToLower(org), now, ownerIDArg(ownerID)); err != nil {
			return err
		}
		// The name is in use here now: no longer an old name of a
		// repository that moved away, whose history deleting this
		// organization's data would keep (movedHistoryNames, #4246).
		if _, err := tx.Exec(ctx, `DELETE FROM moved_old_names WHERE name = $1`, key); err != nil {
			return err
		}
		taken = true
		return nil
	})
	return taken, err
}

// ownerIDArg is ownerID for a statement: NULL when it isn't known.
func ownerIDArg(ownerID int64) *int64 {
	if ownerID <= 0 {
		return nil
	}
	return &ownerID
}

// NoteRepoOwners records ownerID, their owner's account ID on the code
// host, for repos the app was just added to (a delivery naming its
// installation's account), so a repository taken on later from a page or
// a call has it too (#2052). As TakeOnRepoOwned, only rows that count as
// no row (droppedRow: UndropRepos leaves one for each) and have no ID yet
// get it: a row holding a place, a freed one, or one with an ID already
// is left as it is. Names that aren't owner/name are skipped; at most
// dropPage per statement, in the order of their names.
func (db *DB) NoteRepoOwners(ctx context.Context, repos []string, ownerID int64) error {
	if ownerID <= 0 {
		return nil
	}
	keys := orgRepoKeys(repos)
	for page := range slices.Chunk(keys, dropPage) {
		if _, err := db.pool.Exec(ctx, `UPDATE org_repos SET owner_id = $2
			WHERE repo IN (SELECT repo FROM org_repos WHERE repo = ANY($1) ORDER BY repo FOR UPDATE)
				AND owner_id IS NULL AND `+droppedRow, page, ownerID); err != nil {
			return err
		}
	}
	return nil
}

// FillRepoOwner records ownerID, the account ID of repo's owner, on repo's
// row when it has none (#325: taken on before migration 0068, or from a
// page or a call), and returns the ID the row has now: 0 when there is no
// row or nothing was recorded. The caller has it from a signed delivery
// that names the repository's own ID, repoID, on host. An ID is recorded
// once and never replaced, and none is recorded (fail closed) when
// something saved says the name may be somebody else's by now:
//   - settings, a connection or a key saved under repo's name are for
//     another repository ID, or for one that is gone: the owner renamed
//     and another account took the name;
//   - another repository of the account has another owner recorded.
//
// FillRepoOwnerWhy also says which of these held.
func (db *DB) FillRepoOwner(ctx context.Context, repo, host, repoID string, ownerID int64) (int64, error) {
	f, err := db.FillRepoOwnerWhy(ctx, repo, host, repoID, ownerID)
	return f.Owner, err
}

// OwnerFill is what FillRepoOwnerWhy found: the owner recorded now, and
// why none was recorded when it isn't the one asked for (#2006).
type OwnerFill struct {
	// Owner is the account ID repo's row has now: 0 when there is no row
	// or it has none.
	Owner int64
	// Taken: repo has a row in org_repos.
	Taken bool
	// OtherOwner: repo's row, or another repository of its account,
	// records an owner other than the one asked for.
	OtherOwner bool
	// Earlier names what is saved under repo's name for another
	// repository ID (an earlier repository with the same name, one that is
	// gone): "settings", "launcher", "access key", in that order.
	Earlier []string
}

// FillRepoOwnerWhy is FillRepoOwner, and says what it found: the same
// one statement, so what it reports is what decided.
func (db *DB) FillRepoOwnerWhy(ctx context.Context, repo, host, repoID string, ownerID int64) (OwnerFill, error) {
	var f OwnerFill
	key, org, err := repoKey(repo)
	if err != nil || ownerID <= 0 || host == "" || repoID == "" {
		return f, err
	}
	const others = ` AND repo_id <> '' AND (repo_id <> $5 OR host <> $4)`
	var settings, launchers, keys bool
	err = db.pool.QueryRow(ctx, `WITH why AS (SELECT
				EXISTS (SELECT 1 FROM org_repos WHERE repo = $1) AS taken,
				EXISTS (SELECT 1 FROM org_repos o WHERE o.org = $2 AND o.owner_id <> $3) AS other_owner,
				EXISTS (SELECT 1 FROM repo_settings WHERE lower(repo) = $1`+others+`) AS settings,
				EXISTS (SELECT 1 FROM launchers WHERE lower(repo) = $1 AND level_kind = 'repo'`+others+`) AS launchers,
				EXISTS (SELECT 1 FROM agent_tokens WHERE lower(repo) = $1`+others+`) AS keys),
			put AS (UPDATE org_repos SET owner_id = $3 FROM why
				WHERE org_repos.repo = $1 AND org_repos.owner_id IS NULL
					AND NOT (why.other_owner OR why.settings OR why.launchers OR why.keys)
				RETURNING org_repos.owner_id)
		SELECT COALESCE((SELECT owner_id FROM put), (SELECT owner_id FROM org_repos WHERE repo = $1), 0),
			taken, other_owner, settings, launchers, keys FROM why`,
		key, strings.ToLower(org), ownerID, host, repoID).Scan(&f.Owner, &f.Taken, &f.OtherOwner, &settings, &launchers, &keys)
	for _, e := range []struct {
		on   bool
		name string
	}{{settings, "settings"}, {launchers, "launcher"}, {keys, "access key"}} {
		if e.on {
			f.Earlier = append(f.Earlier, e.name)
		}
	}
	return f, err
}

// RepoOwners is what org_repos records of one organization's owner
// (OwnerIDOf).
type RepoOwners struct {
	// IDs are the distinct owner account IDs recorded on its rows,
	// smallest first; more than one means its login changed hands.
	IDs []int64
	// Unrecorded: at least one of its rows has none (taken on before
	// migration 0068, or with no delivery naming the owner).
	Unrecorded bool
}

// Owner is the one owner account ID every row of the organization
// records, and true; 0 and false when a row has none or they differ.
func (o RepoOwners) Owner() (int64, bool) {
	if len(o.IDs) != 1 || o.Unrecorded {
		return 0, false
	}
	return o.IDs[0], true
}

// maxOwnerIDs bounds the distinct IDs OwnerIDOf reads: two already say
// the rows disagree.
const maxOwnerIDs = 2

// OwnerIDOf reads the owner account IDs recorded for org's repositories
// (lower or mixed case), every row counted: held, freed and dropped. One
// read; no rows gives no IDs and Unrecorded false.
func (db *DB) OwnerIDOf(ctx context.Context, org string) (RepoOwners, error) {
	var out RepoOwners
	err := db.pool.QueryRow(ctx, `SELECT COALESCE((SELECT array_agg(o) FROM (SELECT DISTINCT owner_id o FROM org_repos
			WHERE org = $1 AND owner_id IS NOT NULL ORDER BY o LIMIT $2) d), '{}'),
		EXISTS (SELECT 1 FROM org_repos WHERE org = $1 AND owner_id IS NULL)`,
		strings.ToLower(strings.TrimSpace(org)), maxOwnerIDs).Scan(&out.IDs, &out.Unrecorded)
	return out, err
}

// droppedRow is true for a row of org_repos the app was removed from
// (DropRepos) or added back to (UndropRepos), which counts as no row. It
// is one of two kinds, told apart by its taken and dropped times:
//   - a removal mark (dropped >= taken, trustedDrop): the app was removed,
//     and any server copy may trust it (ReposDropped);
//   - an add-back mark (taken > dropped): the app was added back at taken.
//     It is trusted by nobody.
//
// A row holding a place (freed not set) may carry dropped too: the time
// it was last added back to or taken on again (lastBack), or a removal
// mark left by a copy older than migration 0064 taking it back. Either
// way it holds a place, so it isn't dropped.
//
// taken comes from the app's clock (TakeOnRepo), dropped from the
// database's: a skew between them only ever makes a removal untrusted
// (strict), never trusted.
const droppedRow = `(org_repos.dropped IS NOT NULL AND org_repos.freed IS NOT NULL)`

// droppedKept is how long a dropped row is kept: longer than a removal
// can be redelivered and acted on (the web package's hookRecentFor).
const droppedKept = 7 * 24 * time.Hour

// newOrgsLock is the second key, under orgReposLock, of the one lock that
// serializes taking a new organization (the cap per day is server-wide).
const newOrgsLock int32 = 0x6e656f72 // "neor"

// dayStart is midnight UTC of t's day.
func dayStart(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// newOrgRoom is nil unless org has no row in org_repos (freed ones count
// as known, dropped ones don't) and new_orgs_per_day organizations were
// already first taken on now's UTC day (not on a later day: now may be
// in the past, CheckRepoAt): then *orglimits.FullError of kind
// NewOrgsPerDay. With no cap it reads nothing.
func (db *DB) newOrgRoom(ctx context.Context, q queryRower, org string, now time.Time) error {
	c := db.limits().NewOrgsPerDay()
	if c <= 0 {
		return nil
	}
	var known bool
	var today int
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org_repos WHERE org = $1 AND NOT `+droppedRow+`),
		(`+newOrgsOnDay(2, 3)+`)`,
		strings.ToLower(org), dayStart(now), dayStart(now).Add(24*time.Hour)).Scan(&known, &today); err != nil {
		return err
	}
	if !known && today >= c {
		return &orglimits.FullError{Org: org, Kind: orglimits.NewOrgsPerDay, Cap: c, Support: db.limits().Support()}
	}
	return nil
}

// newOrgsOnDay counts the organizations first taken on in a UTC day,
// from parameter $from (midnight) to $to (the next): the count
// new_orgs_per_day caps (newOrgRoom, NewOrgsOn). Dropped rows count as
// no row.
func newOrgsOnDay(from, to int) string {
	return fmt.Sprintf(`SELECT count(*) FROM (SELECT org FROM org_repos WHERE NOT %s GROUP BY org
	HAVING min(taken) >= $%d AND min(taken) < $%d) n`, droppedRow, from, to)
}

// NewOrgsOn is how many organizations were first taken on in now's UTC
// day: what the cap on new organizations a day counts, for the server
// admin page (#1907).
func (db *DB) NewOrgsOn(ctx context.Context, now time.Time) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, newOrgsOnDay(1, 2), dayStart(now), dayStart(now).Add(24*time.Hour)).Scan(&n)
	return n, err
}

// OrgRow is one organization using this server, on the server admin page
// (#1907).
type OrgRow struct {
	// Org is its name, in lower case.
	Org string
	// Repos is how many of its repositories hold a place.
	Repos int
	// Added is when its first repository was taken on (a repository
	// taken back after it was freed keeps its first day).
	Added time.Time
}

// MaxOrgsPage bounds the organizations one OrgsPage call returns.
const MaxOrgsPage = 100

// OrgsPage lists up to limit (at most MaxOrgsPage) organizations with a
// repository on this server, by name, after the name after ("" for the
// first page), and whether more follow, in one read. One whose
// repositories were all freed is listed too, with Repos 0: its data stays
// until it is removed (#2132), and its rows go with it. Added counts freed
// repositories too, as the cap on new organizations a day does.
func (db *DB) OrgsPage(ctx context.Context, after string, limit int) ([]OrgRow, bool, error) {
	limit = min(max(limit, 1), MaxOrgsPage)
	rows, err := db.pool.Query(ctx, `SELECT org, count(*) FILTER (WHERE freed IS NULL), min(taken) FROM org_repos
		WHERE org > $1 AND NOT `+droppedRow+` GROUP BY org
		ORDER BY org LIMIT $2`, strings.ToLower(after), limit+1)
	if err != nil {
		return nil, false, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgRow, error) {
		var o OrgRow
		err := row.Scan(&o.Org, &o.Repos, &o.Added)
		return o, err
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// AgentsByOrg counts the agents holding a claim at now in each of orgs
// (lower case), each agent once per organization (by name and holder, as
// the Overview counts them), for the server admin page (#1907): one read,
// bounded by orgs (at most MaxOrgsPage). An organization with none is
// left out. A release mark (a "released-" row, kept a few minutes after
// an agent gave its claim back) isn't a claim and doesn't count.
func (db *DB) AgentsByOrg(ctx context.Context, orgs []string, now time.Time) (map[string]int, error) {
	out := map[string]int{}
	if len(orgs) == 0 {
		return out, nil
	}
	if len(orgs) > MaxOrgsPage {
		return nil, fmt.Errorf("store: AgentsByOrg: %d organizations, at most %d", len(orgs), MaxOrgsPage)
	}
	lower := make([]string, len(orgs))
	for i, o := range orgs {
		lower[i] = strings.ToLower(o)
	}
	rows, err := db.pool.Query(ctx, `SELECT lower(split_part(repo, '/', 1)) o, count(DISTINCT (agent, holder)) FROM leases
		WHERE expires > $1 AND lower(split_part(repo, '/', 1)) = ANY($2) AND id NOT LIKE 'released-%' GROUP BY o`, now, lower)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var org string
		var n int
		if err := rows.Scan(&org, &n); err != nil {
			return nil, err
		}
		out[org] = n
	}
	return out, rows.Err()
}

// orgReposCount counts the repositories holding a place in the
// organization code account $1 (its login in lower case) is linked to
// (docs/design/orgs, "On a shared server": the limits count the
// organization's repositories, over all its code accounts), or in that
// code account alone when it is linked to none, and names that
// organization (empty for none). It is the count TakeOnRepo, CheckRepoAt and
// OrgUse's repositories compare with the cap.
const orgReposCount = `WITH o AS (SELECT org_id_of_login($1) AS id)
	SELECT (SELECT count(*) FROM org_repos r, o WHERE r.freed IS NULL AND (r.org = $1 OR (o.id IS NOT NULL AND r.org_id = o.id))),
		coalesce((SELECT g.name FROM workspaces g, o WHERE g.id = o.id), '')`

// roomFor is nil when org's organization (orgReposCount) has fewer
// repositories holding a place than org's cap, else
// *orglimits.FullError naming that organization (org itself when it is
// linked to none).
func (db *DB) roomFor(ctx context.Context, q queryRower, org string) error {
	var n int
	var name string
	if err := q.QueryRow(ctx, orgReposCount, strings.ToLower(org)).Scan(&n, &name); err != nil {
		return err
	}
	return db.reposFull(org, name, n)
}

// reposFull is *orglimits.FullError when n repositories reach org's cap
// of repositories, naming its organization (name, else org).
func (db *DB) reposFull(org, name string, n int) error {
	if c := db.limits().Cap(org, orglimits.Repositories); n >= c {
		return &orglimits.FullError{Org: cmp.Or(name, org), Kind: orglimits.Repositories, Cap: c}
	}
	return nil
}

// orgReposLockKeys are the keys lockOrgs takes before org's repositories
// are counted and one added: org's own and, when org is linked to an
// organization, that organization's, so two of its code accounts can't
// both take its last place. lockOrgs sorts them, so every caller takes
// them in one order.
func orgReposLockKeys(ctx context.Context, tx pgx.Tx, org string) ([]string, error) {
	var id *string
	if err := tx.QueryRow(ctx, `SELECT org_id_of_login($1)::text`, strings.ToLower(org)).Scan(&id); err != nil {
		return nil, err
	}
	if id == nil {
		return []string{org}, nil
	}
	return []string{org, "organization " + *id}, nil
}

// CheckRepoAt is TakeOnRepo at now without recording anything, with
// reads only and no lock: true when repo holds a place; false and nil when its
// organization has room for it; else *orglimits.FullError (or the error
// that kept it from being counted). now picks the UTC day whose new
// organizations count (newOrgRoom).
func (db *DB) CheckRepoAt(ctx context.Context, repo string, now time.Time) (bool, error) {
	key, org, err := repoKey(repo)
	if err != nil {
		return false, err
	}
	var held bool
	if err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org_repos WHERE repo = $1 AND freed IS NULL)`, key).Scan(&held); err != nil {
		return false, err
	}
	if held {
		return true, nil
	}
	if err := db.newOrgRoom(ctx, db.pool, org, now); err != nil {
		return false, err
	}
	return false, db.roomFor(ctx, db.pool, org)
}

// repoTaken says whether key (a lower-case owner/name) holds a place, or
// was freed by "Stop using Mergepace" (a dropped one is neither).
func repoTaken(ctx context.Context, q queryRower, key string) (held, freed bool, err error) {
	err = q.QueryRow(ctx, `SELECT freed IS NULL, freed IS NOT NULL AND dropped IS NULL FROM org_repos WHERE repo = $1`, key).Scan(&held, &freed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return held, freed, err
}

// FreeRepo gives repo's place back ("Stop using Mergepace"), so it counts
// for nothing: it is taken on again, against the cap, the next time
// someone uses Mergepace there. It stays marked as freed, so deliveries
// from the code host, which keep coming while the app is installed,
// don't take it back (TakeOnRepo's delivered).
func (db *DB) FreeRepo(ctx context.Context, repo string, now time.Time) error {
	key, org, err := repoKey(repo)
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `INSERT INTO org_repos (repo, org, taken, freed) VALUES ($1, $2, $3, $3)
		ON CONFLICT (repo) DO UPDATE SET freed = EXCLUDED.freed, dropped = NULL,
			taken = CASE WHEN `+droppedRow+` THEN EXCLUDED.taken ELSE org_repos.taken END`, key, strings.ToLower(org), now)
	return err
}

// trustedDrop is true for a dropped row whose removal any copy may trust
// (a removal mark, droppedRow).
const trustedDrop = `(` + droppedRow + ` AND org_repos.dropped >= org_repos.taken)`

// lastBack is when a row was last added back to, taken on again or freed,
// as far as it records it, else NULL (a removal mark): a removal read from
// the code host before then and written after it (another copy, #2074)
// mustn't leave a trusted mark (DropRepos).
//   - holding a place: the later of taken and dropped (the add-back or
//     take-on, UndropRepos and TakeOnRepo);
//   - freed: the later of taken and freed (UndropRepos moves freed on);
//   - an add-back mark: taken.
const lastBack = `(CASE WHEN org_repos.freed IS NULL THEN GREATEST(org_repos.taken, org_repos.dropped)
	WHEN org_repos.dropped IS NULL THEN GREATEST(org_repos.taken, org_repos.freed)
	WHEN org_repos.taken > org_repos.dropped THEN org_repos.taken END)`

// addedBackFor bounds how long after an add-back or take-on a removal
// read before it may still be written: longer than one delivery's reads
// and writes (the web package's hookConfirmWait and takeOnWait).
const addedBackFor = 10 * time.Minute

// DropRepos forgets repos (the app removed from them): they hold no place,
// and are taken on again, against the cap, the next time Mergepace serves
// them. Each is marked dropped (at the database's time), recorded before
// or not, so any server copy can tell it was (ReposDropped); with freed
// set too, so a copy older than that mark reads it as holding no place.
// One added back, taken on again or freed less than addedBackFor ago
// (lastBack) gets an add-back mark at that time instead: it holds no place
// either, but isn't trusted, so a redelivered removal is read from the
// code host again. One statement for the whole list, which also deletes
// the rows dropped more than droppedKept ago (deleteOldDropped). Names
// that aren't owner/name are skipped. Rows are written in the order of
// their names, so two overlapping calls don't wait on each other in turn.
func (db *DB) DropRepos(ctx context.Context, repos []string) error {
	keys := orgRepoKeys(repos)
	if len(keys) == 0 {
		return nil
	}
	recent := lastBack + ` > now() - make_interval(secs => $3)`
	_, err := db.pool.Exec(ctx, `WITH old AS (`+deleteOldDropped(2, `AND repo <> ALL($1)`)+`)
		INSERT INTO org_repos (repo, org, taken, freed, dropped)
			SELECT r, split_part(r, '/', 1), now(), now(), now() FROM unnest($1::text[]) r ORDER BY r
		ON CONFLICT (repo) DO UPDATE SET freed = now(),
			taken = CASE WHEN `+recent+` THEN `+lastBack+` ELSE org_repos.taken END,
			dropped = CASE WHEN `+recent+` THEN `+lastBack+` - interval '1 microsecond' ELSE now() END`,
		keys, droppedKept.Seconds(), addedBackFor.Seconds())
	return err
}

// deleteOldDropped deletes the dropped rows whose last mark (the later of
// dropped and taken) is older than droppedKept (in seconds, parameter
// $n), and that match and too. Both marks are compared on their own, so
// the org_repos_dropped index finds the rows instead of a scan of the
// table. The rows are locked in the order of their names, skipping any
// another statement holds (an upsert, or the same delete on another
// copy), so it never waits on one and can't deadlock with it: a skipped
// row goes on a later call.
func deleteOldDropped(n int, and string) string {
	return fmt.Sprintf(`DELETE FROM org_repos WHERE repo IN (SELECT repo FROM org_repos
		WHERE dropped IS NOT NULL AND freed IS NOT NULL
			AND dropped < now() - make_interval(secs => $%[1]d) AND taken < now() - make_interval(secs => $%[1]d) %[2]s
		ORDER BY repo FOR UPDATE SKIP LOCKED)`, n, and)
}

// DeleteOldDropped deletes the dropped rows marked more than droppedKept
// ago, so they are bounded by time even while nothing is dropped (#2074).
// It returns how many went.
func (db *DB) DeleteOldDropped(ctx context.Context) (int64, error) {
	tag, err := db.pool.Exec(ctx, deleteOldDropped(1, ``), droppedKept.Seconds())
	return tag.RowsAffected(), err
}

// orgRepoKeys is repos' distinct row keys, sorted, skipping names that
// aren't owner/name. Sorted, so statements that lock rows by them lock in
// the same order.
func orgRepoKeys(repos []string) []string {
	keys := make([]string, 0, len(repos))
	seen := map[string]bool{}
	for _, r := range repos {
		if key, _, err := repoKey(r); err == nil && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// ReposDropped says which of repos the app was removed from (DropRepos)
// and wasn't added back to or taken on again since: their lower-case
// names. An add-back mark (UndropRepos) doesn't count. One read for the
// whole list.
func (db *DB) ReposDropped(ctx context.Context, repos []string) (map[string]bool, error) {
	keys := orgRepoKeys(repos)
	if len(keys) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT repo FROM org_repos WHERE repo = ANY($1) AND `+trustedDrop, keys)
	if err != nil {
		return nil, err
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	dropped := make(map[string]bool, len(got))
	for _, r := range got {
		dropped[r] = true
	}
	return dropped, nil
}

// UndropRepos clears the removal mark of repos, the app added back to
// them, leaving an add-back mark (taken at the database's time, after
// dropped): it counts as no row, so they are taken on, against the cap,
// the next time Mergepace serves them. Every row records the add-back
// for DropRepos (lastBack), a row holding a place or freed without
// changing its place: in dropped (held) or freed (freed). A repository
// with no row gets an add-back mark too (a removal on another copy may be
// written just after), so each added repository leaves a row until
// droppedKept has passed. At most dropPage repositories per statement, in
// the order of their names, as DropRepos.
func (db *DB) UndropRepos(ctx context.Context, repos []string) error {
	keys := orgRepoKeys(repos)
	for page := range slices.Chunk(keys, dropPage) {
		if _, err := db.pool.Exec(ctx, `INSERT INTO org_repos (repo, org, taken, freed, dropped)
				SELECT r, split_part(r, '/', 1), now(), now(), now() - interval '1 microsecond' FROM unnest($1::text[]) r ORDER BY r
			ON CONFLICT (repo) DO UPDATE SET
				taken = CASE WHEN `+droppedRow+` THEN now() ELSE org_repos.taken END,
				dropped = CASE WHEN `+droppedRow+` THEN LEAST(org_repos.dropped, now() - interval '1 microsecond')
					WHEN org_repos.freed IS NULL THEN now() END,
				freed = CASE WHEN `+droppedRow+` OR org_repos.freed IS NULL THEN org_repos.freed
					ELSE GREATEST(org_repos.freed, now()) END`, page); err != nil {
			return err
		}
	}
	return nil
}

// dropPage bounds the repositories one UndropRepos statement writes (the
// web package pages DropRepos the same).
const dropPage = 1000

// MoveRepo follows a rename or transfer from one name to another. Within
// the same organization the repository keeps its place (or its freed
// mark) and its owner's account ID under the new name. Moved to another
// organization, the old place is freed and the new name is taken on,
// against the new organization's cap, the next time Mergepace serves it;
// in the same transaction the settings version moves on and the new
// name's open pull requests are queued for a recheck (movedRecheckKey),
// so they are held and checked again under the new organization's rules.
func (db *DB) MoveRepo(ctx context.Context, from, to string) error {
	return db.MoveRepoOwned(ctx, from, to, 0)
}

// MoveRepoOwned is MoveRepo for a delivery that names the account ID of
// the repository's owner under its new name (0 when it doesn't). Moved to
// another organization, the recorded ID goes with it only when it is that
// ID: the same account under a new login (an owner rename), not a
// transfer to another account. The new name then gets an add-back mark
// carrying it (it counts as no row and is trusted by nobody: UndropRepos),
// so it is taken on as before, against the cap, and keeps the ID
// (TakeOnRepoOwned); a row already under the new name gets it only if it
// counts as no row and has none (NoteRepoOwners). An ID is never
// replaced.
func (db *DB) MoveRepoOwned(ctx context.Context, from, to string, ownerID int64) error {
	fromKey, _, err := repoKey(from)
	if err != nil {
		return err
	}
	toKey, _, err := repoKey(to)
	if err != nil || fromKey == toKey {
		return err
	}
	rechecked := false
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		rechecked, err = moveRepoPlace(ctx, tx, from, to, ownerID)
		return err
	})
	if err == nil && rechecked {
		db.rechecksQueued()
	}
	return err
}

// moveRepoPlace is MoveRepoOwned's move inside tx, which RenameRepo uses
// too for a place a missed MoveRepo left under an old name (#4246). It
// reports whether it queued a recheck (a move to another organization):
// the caller kicks the rechecks once tx commits.
func moveRepoPlace(ctx context.Context, tx pgx.Tx, from, to string, ownerID int64) (bool, error) {
	fromKey, fromOrg, err := repoKey(from)
	if err != nil {
		return false, err
	}
	toKey, toOrg, err := repoKey(to)
	if err != nil || fromKey == toKey {
		return false, err
	}
	if !strings.EqualFold(fromOrg, toOrg) {
		// Another organization's rules apply to it now: its open pull
		// requests are held and checked again (docs/design/projects/
		// README.md, "Stable identities"), queued with the move.
		if _, err := tx.Exec(ctx, `WITH old AS (DELETE FROM org_repos WHERE repo = $1 RETURNING owner_id)
			INSERT INTO org_repos (repo, org, taken, freed, dropped, owner_id)
				SELECT $2, $3, now(), now(), now() - interval '1 microsecond', owner_id FROM old WHERE owner_id = $4
			ON CONFLICT (repo) DO UPDATE SET
				owner_id = CASE WHEN org_repos.owner_id IS NULL AND `+droppedRow+` THEN EXCLUDED.owner_id ELSE org_repos.owner_id END`,
			fromKey, toKey, strings.ToLower(toOrg), ownerIDArg(ownerID)); err != nil {
			return false, err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return false, err
		}
		return true, queueRecheck(ctx, tx, levels.Repo, movedRecheckKey(toKey), strings.TrimSpace(to), v)
	}
	// Two rows meet: the new name holds a place if either did, and is
	// dropped only if both were: then trusted only if both removals came
	// after both rows' taken (the later taken, the earlier dropped), so an
	// add-back on either side stays untrusted. Holding a place, it keeps the
	// later add-back or take-on (lastBack); freed, the later freed. A row
	// holding a place that lands on a dropped one keeps its own taken, so
	// the organization's first day stays right; the dropped row's last mark
	// (the later of its taken and dropped) goes into dropped, so lastBack
	// is never earlier than before.
	// The owner's account ID goes with it; a row already under the new
	// name keeps its own (an ID is never replaced).
	_, err = tx.Exec(ctx, `WITH old AS (DELETE FROM org_repos WHERE repo = $1 RETURNING org, taken, freed, dropped, owner_id)
		INSERT INTO org_repos (repo, org, taken, freed, dropped, owner_id) SELECT $2, org, taken, freed, dropped, owner_id FROM old
		ON CONFLICT (repo) DO UPDATE SET
			owner_id = COALESCE(org_repos.owner_id, EXCLUDED.owner_id),
			freed = CASE WHEN org_repos.freed IS NULL OR EXCLUDED.freed IS NULL THEN NULL ELSE GREATEST(org_repos.freed, EXCLUDED.freed) END,
			taken = CASE WHEN `+bothDropped+` THEN GREATEST(org_repos.taken, EXCLUDED.taken)
				WHEN `+heldOntoDropped+` THEN EXCLUDED.taken ELSE org_repos.taken END,
			dropped = CASE WHEN `+bothDropped+` THEN LEAST(org_repos.dropped, EXCLUDED.dropped)
				WHEN `+heldOntoDropped+` THEN GREATEST(org_repos.dropped, org_repos.taken, EXCLUDED.dropped)
				WHEN org_repos.freed IS NULL OR EXCLUDED.freed IS NULL THEN GREATEST(org_repos.dropped, EXCLUDED.dropped) END`,
		fromKey, toKey)
	return false, err
}

// movedRecheckKey is the key of the recheck MoveRepo queues for a
// repository moved to another organization, from its new name's row key:
// MoveRepo knows names only, so it is one made from the name, which is
// never another level's key (those are host:ID). The recheck covers the
// repository by its name (levels.Recheck.Name).
func movedRecheckKey(toKey string) string { return "name:" + toKey }

// bothDropped is true, in MoveRepo's ON CONFLICT, when both rows are
// dropped (droppedRow).
const bothDropped = `(` + droppedRow + ` AND EXCLUDED.dropped IS NOT NULL AND EXCLUDED.freed IS NOT NULL)`

// heldOntoDropped is true, in MoveRepo's ON CONFLICT, when the moved row
// holds a place and the row it lands on is dropped (droppedRow).
const heldOntoDropped = `(` + droppedRow + ` AND EXCLUDED.freed IS NULL)`

// TakenRepos lists up to limit repositories holding a place (lower case,
// by the day each was first taken, latest first: a repository taken back
// after it was freed keeps its first day): a server copy loads them once,
// so they keep working while the database can't be read.
func (db *DB) TakenRepos(ctx context.Context, limit int) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo FROM org_repos WHERE freed IS NULL ORDER BY taken DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
