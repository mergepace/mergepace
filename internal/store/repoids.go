package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// Repository IDs (#389): settings, launchers and agent tokens record the
// code host and the repository's stable ID next to its name, so a name
// freed and taken by another repository doesn't hand it the old one's.
// Rows saved before IDs were kept get theirs from FillRepoIDs; a rename or
// transfer (same ID, new name) is RenameRepo.

// maxFillNames caps how many names one FillRepoIDs looks up.
const maxFillNames = 10000

// FillResult is what FillRepoIDs did.
type FillResult struct {
	Names   int   // names looked up
	Missing int   // names the code host doesn't have
	Rows    int64 // rows given their repository's ID
	Gone    int64 // rows marked gone (settings.RepoIDGone): never filled in
	// Skipped counts the names whose lookup failed: left without an ID,
	// and looked up again on the next run.
	Skipped int
}

// ErrFillSkipped is FillRepoIDs' error when it skipped names whose lookup
// failed: everything else was filled in; run it again later for those.
var ErrFillSkipped = errors.New("some repositories' IDs couldn't be read; they are tried again on the next run")

// FillRepoIDs fills in the code host and repository ID of the rows saved
// before IDs were kept (settings, launchers, agent tokens), for each name
// asking lookup for the ID the repository at that name has now on host:
// the installation's repository is the one those rows were made for.
// lookup returns "" and no error when the code host has no such repository:
// those rows are marked gone (settings.RepoIDGone) and are never used or
// filled in again, because the code host gives the same answer for "gone"
// and "not installed", so a repository that later takes the name can't be
// told from the one the rows were made for. A name whose lookup fails
// otherwise is skipped (counted in Skipped) and the names after it are
// still looked up: a refusal can be for good (SAML, 451), so failures
// never stop the run, or one refused name (or several in a row) would keep
// every name after it from being filled in on every run. The result's
// error then wraps ErrFillSkipped and the last lookup error, so the caller
// runs it again later for those. It stops early, keeping what was filled
// in so far, when ctx ends or on a database error: the caller bounds a run
// with ctx and spaces lookups out in lookup, which also bounds what an
// unreachable code host is asked. It looks up at most 10,000 names a run,
// and is safe to run again or from two server copies at once.
func (db *DB) FillRepoIDs(ctx context.Context, host string, lookup func(ctx context.Context, repo string) (string, error)) (FillResult, error) {
	var res FillResult
	if host == "" || lookup == nil {
		return res, errors.New("FillRepoIDs needs the code host and a way to look up IDs")
	}
	// Names with the most recently saved settings first: when two names
	// get one ID (an old name the code host still answers for), the newest
	// settings keep it and the others are marked gone, the rule
	// settings.Store and SaveSettings use too.
	rows, err := db.pool.Query(ctx, `SELECT repo FROM (
			SELECT DISTINCT ON (lower(repo)) repo, at FROM (
				SELECT repo, updated_at AS at FROM repo_settings WHERE repo_id = ''
				UNION ALL SELECT repo, NULL FROM launchers WHERE repo_id = '' AND level_kind = 'repo'
				UNION ALL SELECT repo, NULL FROM agent_tokens WHERE kind <> 'worker' AND repo_id = '' AND repo <> ''
				UNION ALL SELECT r, NULL FROM agent_tokens t, unnest(t.repos) WITH ORDINALITY AS u(r, n)
					WHERE t.kind = 'worker' AND (cardinality(t.repo_ids) <> cardinality(t.repos) OR t.repo_ids[u.n] = '')
			) names ORDER BY lower(repo), at DESC NULLS LAST
		) d ORDER BY at DESC NULLS LAST, lower(repo) LIMIT $1`, maxFillNames)
	if err != nil {
		return res, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return res, err
	}
	var lastErr error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		id, err := lookup(ctx, name)
		if err != nil {
			if ctx.Err() != nil {
				return res, err
			}
			res.Skipped++
			lastErr = err
			continue
		}
		res.Names++
		if id == "" {
			res.Missing++
			id = settings.RepoIDGone
		}
		if len(id) > 100 || len(host) > 100 || strings.ContainsAny(host+id, " /\t\r\n") {
			return res, errors.New("the code host gave a repository ID Mergepace can't store; nothing more was filled in")
		}
		var n, gone int64
		err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
			var e error
			n, gone, e = setRepoID(ctx, tx, host, name, id)
			return e
		})
		if err != nil {
			return res, err
		}
		if id == settings.RepoIDGone {
			res.Gone += n
		} else {
			res.Rows += n - gone
			res.Gone += gone
		}
	}
	if res.Skipped > 0 {
		return res, fmt.Errorf("%w (%d skipped; last: %w)", ErrFillSkipped, res.Skipped, lastErr)
	}
	return res, nil
}

// setRepoID records host and id on name's rows that have no ID yet. id
// settings.RepoIDGone marks them gone: recorded, so never filled in, and
// matching no repository. Settings whose ID another name already holds
// are marked gone too: gone counts those, n all rows changed.
func setRepoID(ctx context.Context, tx pgx.Tx, host, name, id string) (n, gone int64, err error) {
	err = func() error {
		// Settings: one row per repository (gone ones aside), and the
		// copy inside the settings gets the ID too. When another name
		// already holds the ID (an old name the code host redirects to
		// the same repository), this row is marked gone: left without an
		// ID, a later fill could give it to a repository that takes the
		// name.
		rows, err := tx.Query(ctx, `UPDATE repo_settings s SET host = $1, repo_id = c.v, version = s.version + 1,
				settings = s.settings || jsonb_build_object('host', $1::text, 'repo_id', c.v)
			FROM (SELECT CASE WHEN EXISTS (SELECT 1 FROM repo_settings o WHERE o.host = $1 AND o.repo_id = $2 AND $2 <> $4)
				THEN $4::text ELSE $2::text END AS v) c
			WHERE lower(s.repo) = lower($3) AND s.repo_id = ''
			RETURNING s.repo_id`, host, id, name, settings.RepoIDGone)
		if err != nil {
			return err
		}
		set, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, v := range set {
			n++
			if v == settings.RepoIDGone && id != settings.RepoIDGone {
				gone++
			}
		}
		if len(set) > 0 {
			// Every server copy reads the settings again (#919).
			if err := bumpSettingsChanges(ctx, tx); err != nil {
				return err
			}
		}
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, `UPDATE launchers SET host = $1, repo_id = $2,
				level_key = CASE WHEN $2 = '`+launcher.RepoIDGone+`' THEN '' ELSE $1 || ':' || $2 END
			WHERE lower(repo) = lower($3) AND repo_id = '' AND level_kind = 'repo'`, host, id, name)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		tag, err = tx.Exec(ctx, `UPDATE agent_tokens SET host = $1, repo_id = $2, changed = clock_timestamp()
			WHERE kind <> 'worker' AND lower(repo) = lower($3) AND repo_id = '' AND host IN ('', $1)`, host, id, name)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// Worker keys: the ID goes in repo_ids at the name's place. Lists
		// that don't line up with repos (only written by Mergepace, so
		// never expected) start again from empty.
		tag, err = tx.Exec(ctx, `UPDATE agent_tokens t SET host = $1, changed = clock_timestamp(), repo_ids = (
				SELECT array_agg(CASE
					WHEN lower(u.r) = lower($3) AND COALESCE(t.repo_ids[u.n], '') = '' THEN $2
					WHEN cardinality(t.repo_ids) = cardinality(t.repos) THEN t.repo_ids[u.n]
					ELSE '' END ORDER BY u.n)
				FROM unnest(t.repos) WITH ORDINALITY AS u(r, n))
			WHERE t.kind = 'worker' AND t.host IN ('', $1)
				AND EXISTS (SELECT 1 FROM unnest(t.repos) WITH ORDINALITY AS u(r, n)
					WHERE lower(u.r) = lower($3)
						AND (cardinality(t.repo_ids) <> cardinality(t.repos) OR t.repo_ids[u.n] = ''))`, host, id, name)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		return nil
	}()
	return n, gone, err
}

// ErrMoveOrgDeleting is RenameRepo's answer for a repository moving out of
// an organization whose data is being deleted: nothing moved, the
// deletion leaves the repository's launchers, connections and settings
// (org_delete_moves), and the move can be applied again once that
// deletion has finished.
var ErrMoveOrgDeleting = errors.New("this repository's previous organization's data is being deleted, so its move can't be saved until that deletion has finished; the repository's launchers, connections and settings are kept for it meanwhile")

// RenameRepo records that the repository with code host host and ID id is
// now called newName (a rename or transfer): its settings, launchers,
// connections, agent tokens, project row and CI launcher offer keep
// working under the new name, its task webhook's secret needs a new one
// there (moveTaskHookSecret: it was sealed for the old name, and the old
// name keeps none), and the organization it is in now is saved
// (moved_repos) with the names it had (moved_old_names), so deleting one
// it moved out of keeps its usage and history.
// Settings and an offer saved under newName for another repository (one
// that had the name before) are removed: the name is this repository's
// now, so they could never be used again. Launchers and agent tokens left under newName without an ID are
// marked gone (settings.RepoIDGone), so no later FillRepoIDs gives them to
// this repository. A move out of an organization whose data is being
// deleted is refused with ErrMoveOrgDeleting, and nothing moves: the
// repository is noted for that deletion, so it leaves the repository's
// launchers, connections and settings for the move to find once it has
// finished (#2615). It reports how many rows changed.
func (db *DB) RenameRepo(ctx context.Context, host, id, newName string) (int64, error) {
	return db.RenameRepoFrom(ctx, host, id, newName, "")
}

// RenameRepoFrom is RenameRepo for a caller that knows a name the
// repository had (the rename webhook's old name, #4268): it is saved in
// moved_old_names, and its organization counts as one the repository moves
// out of, even when no settings, launcher, connection, project row or
// access key is saved under it, so a repository with only history (claims,
// starts, events) keeps that history when the organization it left is
// deleted. oldName is owner/name; "" or one that isn't (or is the new name,
// in any case) is ignored, as the old names found from saved rows still
// count.
func (db *DB) RenameRepoFrom(ctx context.Context, host, id, newName, oldName string) (int64, error) {
	if host == "" || id == "" {
		return 0, errors.New("RenameRepo needs the repository's code host and ID")
	}
	owner, name, ok := strings.Cut(newName, "/")
	if !ok || owner == "" || name == "" || strings.ContainsAny(newName, " \t\r\n") || len(newName) > 201 {
		return 0, errors.New("the new name must be written as owner/name, e.g. acme/app")
	}
	var given []string
	if o := strings.ToLower(oldName); o != "" && o != strings.ToLower(newName) && len(o) <= 201 && !strings.ContainsAny(o, " \t\r\n") {
		if oo, on, ok := strings.Cut(o, "/"); ok && oo != "" && on != "" && !strings.Contains(on, "/") {
			given = []string{o}
		}
	}
	var n int64
	refused, rechecked := false, false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		n, refused, rechecked = 0, false, false
		// Moving to another organization: the key lock of each
		// organization its launchers and connections move out of, so the
		// deletion of that organization's data either sees them moved
		// (and keeps the key their secrets are sealed with until they are
		// re-sealed, orgKeysStage) or has already deleted that key.
		rows, err := tx.Query(ctx, `SELECT DISTINCT o FROM (
				SELECT lower(split_part(repo, '/', 1)) AS o FROM launchers WHERE host = $1 AND repo_id = $2
				UNION SELECT lower(split_part(repo, '/', 1)) FROM connections WHERE level = 'repo' AND level_id = $3
				UNION SELECT split_part(repo, '/', 1) FROM repo_settings WHERE host = $1 AND repo_id = $2
				UNION SELECT split_part(g, '/', 1) FROM unnest($5::text[]) g
			) old WHERE o <> '' AND o <> lower($4) ORDER BY o`, host, id, RepoKey(host, id), owner, given)
		if err != nil {
			return err
		}
		from, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, o := range from {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(`+orgKeyLock+`)`, o); err != nil {
				return err
			}
		}
		// Not while one of them is being deleted: its key may be gone
		// already (the keys' stage ran in an earlier batch), and nothing
		// detached it for this repository, so its secrets would no longer
		// open. Under the key lock, a deletion whose keys' stage ran is
		// seen as started here. The repository is noted for each such
		// deletion instead (committed), so its later stages leave this
		// repository's rows, by code host and ID, for the move to find
		// once it has finished (#2615).
		if len(from) > 0 {
			var deleting bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org_deletes WHERE org = ANY($1::text[]) AND started IS NOT NULL AND finished IS NULL)`, from).Scan(&deleting); err != nil {
				return err
			}
			if deleting {
				if _, err := tx.Exec(ctx, `INSERT INTO org_delete_moves (org, host, repo_id)
					SELECT org, $2, $3 FROM org_deletes WHERE org = ANY($1::text[]) AND started IS NOT NULL AND finished IS NULL
					ON CONFLICT DO NOTHING`, from, host, id); err != nil {
					return err
				}
				refused = true
				return nil
			}
		}
		// Its task webhook's secret, by the names its rows have before
		// they move (any that isn't the new one in lower case).
		rows, err = tx.Query(ctx, `SELECT DISTINCT r FROM (
				SELECT lower(repo) AS r FROM repo_settings WHERE host = $1 AND repo_id = $2
				UNION SELECT lower(repo) FROM launchers WHERE host = $1 AND repo_id = $2 AND level_kind = 'repo'
				UNION SELECT lower(repo) FROM connections WHERE level = 'repo' AND level_id = $3
				UNION SELECT lower(repo_name) FROM project_repos WHERE host = $1 AND repo_id = $2
				UNION SELECT lower(repo) FROM agent_tokens WHERE kind <> 'worker' AND host = $1 AND repo_id = $2
				UNION SELECT g FROM unnest($5::text[]) g
			) old WHERE r LIKE '%/%' AND r <> lower($4) ORDER BY r`, host, id, RepoKey(host, id), newName, given)
		if err != nil {
			return err
		}
		oldNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		moved, err := moveTaskHookSecret(ctx, tx, oldNames, newName)
		if err != nil {
			return err
		}
		n += moved
		// The repository is where this says now: a note that it left an
		// organization whose deletion is over, or that it is in again
		// (renamed within it, or back), is done with, so nothing of it
		// there is left out of a deletion.
		tag, err := tx.Exec(ctx, `DELETE FROM org_delete_moves m WHERE m.host = $1 AND m.repo_id = $2
			AND (m.org = lower($3) OR NOT EXISTS (SELECT 1 FROM org_deletes d WHERE d.org = m.org AND d.started IS NOT NULL AND d.finished IS NULL))`, host, id, owner)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		tag, err = tx.Exec(ctx, `DELETE FROM repo_settings WHERE repo = lower($3) AND NOT (host = $1 AND repo_id = $2)`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		gone, _, err := setRepoID(ctx, tx, host, newName, settings.RepoIDGone)
		if err != nil {
			return err
		}
		n += gone
		// A stricter save waiting for the level (level_pending, #2858) is
		// keyed by name, so it moves with the repository's saved row: the
		// sweep would otherwise find it only while the code host still
		// answers for the old name. Of several (one name per old name) and
		// one already under the new name, the newest by seq is kept; the
		// sweep applies it stricter-only, as for any other.
		tag, err = tx.Exec(ctx, `WITH old AS (
				SELECT DISTINCT repo FROM repo_settings WHERE host = $1 AND repo_id = $2 AND repo <> lower($3)),
			moved AS (
				DELETE FROM level_pending p USING old WHERE p.repo = old.repo AND p.seq <> 0
				RETURNING p.mode, p.agents, p.agents_fewest, p.agents_most, p.starts, p.reviewers, p.by_id, p.by_login, p.seq, p.updated_at)
			INSERT INTO level_pending (repo, mode, agents, agents_fewest, agents_most, starts, reviewers, by_id, by_login, seq, updated_at)
			SELECT lower($3), mode, agents, agents_fewest, agents_most, starts, reviewers, by_id, by_login, seq, updated_at
				FROM moved ORDER BY seq DESC LIMIT 1
			ON CONFLICT (repo) DO UPDATE SET mode = EXCLUDED.mode, agents = EXCLUDED.agents,
				agents_fewest = EXCLUDED.agents_fewest, agents_most = EXCLUDED.agents_most,
				starts = EXCLUDED.starts, reviewers = EXCLUDED.reviewers,
				by_id = EXCLUDED.by_id, by_login = EXCLUDED.by_login, seq = EXCLUDED.seq, updated_at = EXCLUDED.updated_at
			WHERE level_pending.seq < EXCLUDED.seq`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		tag, err = tx.Exec(ctx, `UPDATE repo_settings SET repo = lower($3), settings = settings || jsonb_build_object('repo', $3::text), version = version + 1
			WHERE host = $1 AND repo_id = $2 AND settings->>'repo' IS DISTINCT FROM $3`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// Every server copy reads the settings again (#919).
		if err := bumpSettingsChanges(ctx, tx); err != nil {
			return err
		}
		// Where the repository is now, so deleting an organization it
		// moved out of keeps its budget buckets even with nothing else
		// of it saved (orgBucketKeysLower, #3082).
		// Not counted: it changes nothing that works under the name.
		if _, err := tx.Exec(ctx, `INSERT INTO moved_repos (host, repo_id, owner, at) VALUES ($1, $2, lower($3), clock_timestamp())
			ON CONFLICT (host, repo_id) DO UPDATE SET owner = EXCLUDED.owner, at = EXCLUDED.at
			WHERE moved_repos.owner <> EXCLUDED.owner`, host, id, owner); err != nil {
			return err
		}
		// The names it had, so deleting an organization it moved out of
		// keeps its history under them (movedHistoryNames, #4246); a name
		// it takes now is no other repository's old name any more: rows
		// under it from now on are this one's, so they couldn't be told
		// apart. Not counted, as above.
		if _, err := tx.Exec(ctx, `DELETE FROM moved_old_names WHERE name = lower($3) AND NOT (host = $1 AND repo_id = $2)`, host, id, newName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO moved_old_names (host, repo_id, name, owner, at)
			SELECT $1, $2, r, split_part(r, '/', 1), clock_timestamp() FROM unnest($3::text[]) r
			ON CONFLICT (host, repo_id, name) DO UPDATE SET at = EXCLUDED.at`, host, id, oldNames); err != nil {
			return err
		}
		// Its place in its organization's cap goes with it, as MoveRepo
		// does, when a MoveRepo that failed or never came left it under an
		// old name: held there, it would keep the next repository served
		// under that name from being taken on (TakeOnRepoOwned), so that
		// repository's rows would be kept as this one's history (#4246).
		// Not a name another repository has saved settings under now.
		// Not counted, as above.
		rows, err = tx.Query(ctx, `SELECT r FROM unnest($3::text[]) r
			WHERE EXISTS (SELECT 1 FROM org_repos o WHERE o.repo = r)
				AND NOT EXISTS (SELECT 1 FROM repo_settings s WHERE s.repo = r AND NOT (s.host = $1 AND s.repo_id = $2))
			ORDER BY r`, host, id, oldNames)
		if err != nil {
			return err
		}
		places, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, old := range places {
			queued, err := moveRepoPlace(ctx, tx, old, newName, 0)
			if err != nil {
				return err
			}
			rechecked = rechecked || queued
		}
		tag, err = tx.Exec(ctx, `UPDATE launchers SET repo = $3 WHERE host = $1 AND repo_id = $2 AND repo <> $3`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// Its project row keeps its name too: usage budgets and plan
		// limits find the project's repositories by it where a key isn't
		// known (#2899).
		tag, err = tx.Exec(ctx, `UPDATE project_repos SET repo_name = $3 WHERE host = $1 AND repo_id = $2 AND repo_name <> $3`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// The repository's connections keep its name too: their secrets
		// belong to the organization it is in now (the re-seal moves them
		// onto its key), and deleting the previous organization's data
		// leaves them.
		tag, err = tx.Exec(ctx, `UPDATE connections SET repo = $2 WHERE level = 'repo' AND level_id = $1 AND repo <> $2`, RepoKey(host, id), newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// The CI launcher offer follows its repository (same ID only, #1477);
		// one left under the new name with another ID or none could never
		// be added there, so it goes. An offer saved without an ID stays
		// under its old name, and fails closed once IDs are read.
		tag, err = tx.Exec(ctx, `DELETE FROM ci_launcher_offers WHERE lower(repo) = lower($3) AND NOT (repo_host = $1 AND repo_id = $2)`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// A missed rename can leave this repository's offers under more
		// than one name. Only the newest for each file is kept (#1623), so
		// moving it can't clash with another under the new name and roll
		// the whole rename back.
		tag, err = tx.Exec(ctx, `DELETE FROM ci_launcher_offers o WHERE o.repo_host = $1 AND o.repo_id = $2
			AND EXISTS (SELECT 1 FROM ci_launcher_offers k WHERE k.repo_host = $1 AND k.repo_id = $2 AND k.workflow = o.workflow
				AND (k.created_at, lower(k.repo)) > (o.created_at, lower(o.repo)))`, host, id)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// Moved as delete and upsert, not UPDATE: an offer another
		// repository saves under the new name meanwhile then can't make the
		// move clash and roll the whole rename back. The upsert waits for
		// that save, and replaces it, unless it is this repository's own
		// and newer (made under the new name after the rename).
		tag, err = tx.Exec(ctx, `WITH moved AS (
				DELETE FROM ci_launcher_offers WHERE repo_host = $1 AND repo_id = $2 AND repo <> $3 AND lower(repo) <> lower($3)
				RETURNING repo_host, repo_id, login, account_id, workflow, file_sha, roles, tiers, created_at, failed, base_sha)
			INSERT INTO ci_launcher_offers (repo, repo_host, repo_id, login, account_id, workflow, file_sha, roles, tiers, created_at, failed, base_sha)
			SELECT $3, repo_host, repo_id, login, account_id, workflow, file_sha, roles, tiers, created_at, failed, base_sha FROM moved
			ON CONFLICT ((lower(repo)), workflow) DO UPDATE SET repo = EXCLUDED.repo, repo_host = EXCLUDED.repo_host, repo_id = EXCLUDED.repo_id,
				login = EXCLUDED.login, account_id = EXCLUDED.account_id, workflow = EXCLUDED.workflow, file_sha = EXCLUDED.file_sha,
				roles = EXCLUDED.roles, tiers = EXCLUDED.tiers, created_at = EXCLUDED.created_at, failed = EXCLUDED.failed,
				base_sha = EXCLUDED.base_sha
			WHERE NOT (ci_launcher_offers.repo_host = EXCLUDED.repo_host AND ci_launcher_offers.repo_id = EXCLUDED.repo_id
				AND ci_launcher_offers.created_at >= EXCLUDED.created_at)`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// A rename that only changes case keeps the row: no other
		// repository's offer can hold that name.
		tag, err = tx.Exec(ctx, `UPDATE ci_launcher_offers SET repo = $3 WHERE repo_host = $1 AND repo_id = $2 AND repo <> $3 AND lower(repo) = lower($3)`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// A run a person stopped stays stopped (#4240): its start moves to
		// the new name, from the names this repository had (oldNames, and
		// those its worker keys list for this ID), so a key for the renamed
		// repository still finds the stop. A start whose ID is already under
		// the new name stays where it is, so the move can't clash with the
		// unique index (start IDs are random, so this is a leftover).
		tag, err = tx.Exec(ctx, `UPDATE launcher_starts s SET repo = $4
			WHERE s.stopped IS NOT NULL AND lower(s.repo) <> lower($4)
				AND lower(s.repo) IN (
					SELECT unnest($3::text[])
					UNION SELECT lower(u.r) FROM agent_tokens t, unnest(t.repos, t.repo_ids) AS u(r, i)
						WHERE t.kind = 'worker' AND t.host = $1 AND u.i = $2)
				AND NOT EXISTS (SELECT 1 FROM launcher_starts k WHERE lower(k.repo) = lower($4) AND k.id = s.id)`, host, id, oldNames, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		tag, err = tx.Exec(ctx, `UPDATE agent_tokens SET repo = $3, changed = clock_timestamp() WHERE kind <> 'worker' AND host = $1 AND repo_id = $2 AND repo <> $3`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		tag, err = tx.Exec(ctx, `UPDATE agent_tokens t SET changed = clock_timestamp(), repos = (
				SELECT array_agg(CASE WHEN u.i = $2 THEN $3 ELSE u.r END ORDER BY u.n)
				FROM unnest(t.repos, t.repo_ids) WITH ORDINALITY AS u(r, i, n))
			WHERE t.kind = 'worker' AND t.host = $1 AND cardinality(t.repo_ids) = cardinality(t.repos)
				AND EXISTS (SELECT 1 FROM unnest(t.repos, t.repo_ids) AS u(r, i) WHERE u.i = $2 AND u.r <> $3)`, host, id, newName)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		// What was read of its issue templates is kept by name only, so
		// it is dropped under the old names and under the new one (it may
		// be an earlier repository's): the new name is read on first
		// sight (#3644). Not counted: it is read again, never lost.
		if _, err := tx.Exec(ctx, `DELETE FROM issue_templates WHERE lower(repo) = ANY($1::text[]) OR lower(repo) = lower($2)`, oldNames, newName); err != nil {
			return err
		}
		// What was saved of its CI (runs, jobs, events, pushes) and of its
		// commits moves to the new name, so it isn't read again and the
		// next repository to take an old name doesn't start with these.
		moved2, err := moveRepoHistory(ctx, tx, oldNames, newName)
		if err != nil {
			return err
		}
		n += moved2
		moved3, err := moveRepoReferences(ctx, tx, oldNames, newName)
		if err != nil {
			return err
		}
		n += moved3
		moved4, err := moveLearning(ctx, tx, oldNames, newName)
		if err != nil {
			return err
		}
		n += moved4
		moved5, err := moveRepoVisibility(ctx, tx, oldNames, newName)
		if err != nil {
			return err
		}
		n += moved5
		return nil
	})
	if err == nil && refused {
		return 0, ErrMoveOrgDeleting
	}
	if err == nil && rechecked {
		db.rechecksQueued()
	}
	return n, err
}

// moveTrials moves a renamed repository's trials (internal/learn) from
// the names it had to newName, also for a repository with no settings row.
// Trials saved under newName belonged to a repository that had that name
// before (its own trials moved when it was renamed), so they go first, and
// only when there are trials to move: the move then can't clash with
// trials_open and roll the rename back, and a rename that only changes case
// (oldNames lists no name then) keeps the repository's own.
func moveTrials(ctx context.Context, tx pgx.Tx, oldNames []string, newName string) (int64, error) {
	if len(oldNames) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM trials WHERE repo = lower($2)
		AND EXISTS (SELECT 1 FROM trials o WHERE o.repo = ANY($1::text[]))`, oldNames, newName); err != nil {
		return 0, err
	}
	// Open under more than one old name (renames saved before trials
	// moved): the newest goes on, the others stop, so the move keeps one
	// open trial for the repository.
	if _, err := tx.Exec(ctx, `UPDATE trials SET state = 'stopped', finished = clock_timestamp()
		WHERE repo = ANY($1::text[]) AND state IN ('trying', 'watching')
			AND id <> (SELECT id FROM trials WHERE repo = ANY($1::text[]) AND state IN ('trying', 'watching') ORDER BY started DESC, id DESC LIMIT 1)`, oldNames); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE trials SET repo = lower($2) WHERE repo = ANY($1::text[]) AND repo <> lower($2)`, oldNames, newName)
	return tag.RowsAffected(), err
}

// moveLearning moves what the learning loop saved by repository name (its
// trials and the improvers' Check lines) to newName, and reports how many
// rows moved.
func moveLearning(ctx context.Context, tx pgx.Tx, oldNames []string, newName string) (int64, error) {
	trials, err := moveTrials(ctx, tx, oldNames, newName)
	if err != nil {
		return 0, err
	}
	lines, err := moveCheckLines(ctx, tx, oldNames, newName)
	return trials + lines, err
}

// moveCheckLines moves a renamed repository's Check lines (check_lines,
// checklines.go) from the names it had to newName, as moveTrials moves its
// trials, so they are still answered under the new name. Lines saved
// under newName belonged to a repository that had that name before, so
// they go first, and only when there are lines to move; a rename that only
// changes case (oldNames lists no name then) keeps the repository's own.
// An issue's line saved under more than one old name keeps the newest
// seen, so the move can't clash and roll the rename back.
func moveCheckLines(ctx context.Context, tx pgx.Tx, oldNames []string, newName string) (int64, error) {
	if len(oldNames) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM check_lines WHERE repo = lower($2)
		AND EXISTS (SELECT 1 FROM check_lines o WHERE o.repo = ANY($1::text[]) AND o.repo <> lower($2))`, oldNames, newName); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM check_lines o WHERE o.repo = ANY($1::text[]) AND o.repo <> lower($2)
		AND EXISTS (SELECT 1 FROM check_lines k WHERE k.repo = ANY($1::text[]) AND k.repo <> lower($2) AND k.issue = o.issue
			AND (k.saved, k.repo) > (o.saved, o.repo))`, oldNames, newName); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE check_lines SET repo = lower($2) WHERE repo = ANY($1::text[]) AND repo <> lower($2)`, oldNames, newName)
	return tag.RowsAffected(), err
}

// movedHistory is a table kept by repository name in lower case whose rows
// follow a rename; key lists the columns that, with repo, make a row unique.
var movedHistory = []struct {
	table string
	key   []string
}{
	{"ci_runs", []string{"host", "run_id"}},
	{"ci_jobs", []string{"host", "job_id"}},
	{"ci_events", []string{"host"}},
	{"ci_pushes", []string{"host", "branch"}},
	{"commit_facts", []string{"api", "kind", "key"}},
	{"weak_days", []string{"day", "kind", "what"}},
	{"weak_repos", nil},
	// The computers its workers waited from (#1860).
	{"worker_computers", []string{"key_id"}},
}

// moveRepoHistory moves the rows movedHistory names from the old names
// (lower case) to newName in lower case. A row whose key already exists
// under the new name is dropped, as are repeats of a key among the old
// names, so the move never clashes and never fails the rename. It reports
// how many rows were moved.
func moveRepoHistory(ctx context.Context, tx pgx.Tx, oldNames []string, newName string) (int64, error) {
	if len(oldNames) == 0 {
		return 0, nil
	}
	var n int64
	for _, t := range movedHistory {
		same := func(a, b string) string {
			parts := []string{"true"} // a table with one row for each repository has no more key
			for _, k := range t.key {
				parts = append(parts, a+"."+k+" = "+b+"."+k)
			}
			return strings.Join(parts, " AND ")
		}
		// Already under the new name: those stay, the old ones go.
		if _, err := tx.Exec(ctx, `DELETE FROM `+t.table+` o WHERE o.repo = ANY($1::text[]) AND o.repo <> lower($2)
			AND EXISTS (SELECT 1 FROM `+t.table+` k WHERE k.repo = lower($2) AND `+same("k", "o")+`)`, oldNames, newName); err != nil {
			return n, err
		}
		// Under several old names: the first name keeps it.
		if _, err := tx.Exec(ctx, `DELETE FROM `+t.table+` o WHERE o.repo = ANY($1::text[]) AND o.repo <> lower($2)
			AND EXISTS (SELECT 1 FROM `+t.table+` k WHERE k.repo = ANY($1::text[]) AND k.repo < o.repo AND `+same("k", "o")+`)`, oldNames, newName); err != nil {
			return n, err
		}
		tag, err := tx.Exec(ctx, `UPDATE `+t.table+` SET repo = lower($2) WHERE repo = ANY($1::text[]) AND repo <> lower($2)`, oldNames, newName)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// moveRepoReferences moves the repository's references (agent_references,
// level 'repository') from the old names (lower case) to newName, with
// their pins, held versions and text, so the next settings save finds them
// under the new name and pins nothing again (#4540). One already under the
// new name with the same source and address is replaced by the moved one,
// which holds the pin a person accepted; repeats among the old names keep
// the first name's. Their organization (what the size cap counts against)
// becomes the new owner's. It reports how many rows were moved.
func moveRepoReferences(ctx context.Context, tx pgx.Tx, oldNames []string, newName string) (int64, error) {
	if len(oldNames) == 0 {
		return 0, nil
	}
	owner, _, _ := strings.Cut(strings.ToLower(newName), "/")
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referencesOrgLock+`)`, owner); err != nil {
		return 0, err
	}
	same := `k.level = 'repository' AND k.source = o.source AND k.address = o.address`
	// Under several old names: the first name keeps it.
	if _, err := tx.Exec(ctx, `DELETE FROM agent_references o WHERE o.level = 'repository' AND o.repo = ANY($1::text[]) AND o.repo <> lower($2)
		AND EXISTS (SELECT 1 FROM agent_references k WHERE k.repo = ANY($1::text[]) AND k.repo < o.repo AND `+same+`)`, oldNames, newName); err != nil {
		return 0, err
	}
	// The moved one replaces what was saved again under the new name.
	if _, err := tx.Exec(ctx, `DELETE FROM agent_references k USING agent_references o
		WHERE k.repo = lower($2) AND o.repo = ANY($1::text[]) AND o.repo <> lower($2) AND `+same+` AND o.level = 'repository'`, oldNames, newName); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_references SET repo = lower($2), org = $3
		WHERE level = 'repository' AND repo = ANY($1::text[]) AND repo <> lower($2)`, oldNames, newName, owner)
	return tag.RowsAffected(), err
}
