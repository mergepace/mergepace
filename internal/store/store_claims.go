package store

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/usage"
)

// Claims is the database as the claims' backend (lease.Backend): every
// server copy reads and changes the same claims, so a task goes to one
// agent only, across copies. Each change is one transaction holding the
// repository's advisory transaction lock, and expiry is a plain
// comparison with expires, so no copy's ticker has to be the one that
// runs.
type Claims struct{ db *DB }

// Claims returns db as the claims' backend.
func (db *DB) Claims() *Claims { return &Claims{db: db} }

var (
	_ lease.Backend = (*Claims)(nil)
	_ lease.Ender   = (*Claims)(nil)
)

// claimsLock is the first key of the repositories' advisory locks (the
// second is the repository's), apart from the migration lock's single key.
const claimsLock int32 = 0x636c6d73 // "clms"

// repoLockKey is repo's second advisory lock key: a hash of its name in
// lower case, as GitHub names ignore case. Two repositories sharing a hash
// only wait for each other.
func repoLockKey(repo string) int32 {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(repo)))
	return int32(h.Sum32())
}

const leaseColumns = `id, repo, agent, task, paths, granted, expires, holder, last_seen, renewed, program, machine`

func scanLease(row pgx.CollectableRow) (lease.Lease, error) {
	var l lease.Lease
	var paths []byte
	var seen, renewed *time.Time
	if err := row.Scan(&l.ID, &l.Repo, &l.Agent, &l.Task, &paths, &l.Granted, &l.Expires, &l.Holder, &seen, &renewed, &l.Program, &l.Machine); err != nil {
		return l, err
	}
	l.Granted, l.Expires = l.Granted.UTC(), l.Expires.UTC()
	if seen != nil {
		l.LastSeen = seen.UTC()
	}
	if renewed != nil {
		l.Renewed = renewed.UTC()
	}
	if err := json.Unmarshal(paths, &l.Paths); err != nil {
		return l, err
	}
	if len(l.Paths) == 0 {
		l.Paths = nil
	}
	return l, nil
}

// Change runs fn in one transaction holding repo's advisory transaction
// lock, with repo's claims (expired ones too) locked for update, oldest
// first, then writes what fn returns.
func (c *Claims) Change(ctx context.Context, repo string, fn func(list []lease.Lease) (lease.Changes, error)) error {
	return pgx.BeginFunc(ctx, c.db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, claimsLock, repoLockKey(repo)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+leaseColumns+` FROM leases WHERE lower(repo) = lower($1) ORDER BY granted, id FOR UPDATE`, repo)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanLease)
		if err != nil {
			return err
		}
		ch, err := fn(list)
		if err != nil {
			return err
		}
		if len(ch.Delete) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM leases WHERE id = ANY($1)`, ch.Delete); err != nil {
				return err
			}
		}
		for _, l := range ch.Put {
			paths, err := json.Marshal(l.Paths)
			if err != nil {
				return err
			}
			if l.Paths == nil {
				paths = []byte("[]")
			}
			if _, err := tx.Exec(ctx, `INSERT INTO leases (`+leaseColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
				ON CONFLICT (id) DO UPDATE SET repo = EXCLUDED.repo, agent = EXCLUDED.agent, task = EXCLUDED.task,
				paths = EXCLUDED.paths, granted = EXCLUDED.granted, expires = EXCLUDED.expires, holder = EXCLUDED.holder,
				last_seen = EXCLUDED.last_seen, renewed = EXCLUDED.renewed, program = EXCLUDED.program, machine = EXCLUDED.machine`,
				l.ID, l.Repo, l.Agent, l.Task, paths, l.Granted, l.Expires, l.Holder, nullTime(l.LastSeen), nullTime(l.Renewed), agentname.Program(l.Program), agentname.Program(l.Machine)); err != nil {
				return err
			}
		}
		// Why claims ended (#2752), in the change that ends them.
		if err := putClaimEnds(ctx, tx, ch.End); err != nil {
			return err
		}
		// Records taken back only if still the ones the caller read.
		for _, r := range ch.DropEnds {
			if _, err := tx.Exec(ctx, `DELETE FROM claim_ends WHERE id = $1 AND reason = $2 AND ended_at = $3`,
				r.ID, r.Reason, r.At); err != nil {
				return err
			}
		}
		// A reservation made for the claim (or moved to it from the claims
		// it takes over) is written in this same transaction, so a claim
		// under a usage budget is never saved without it, nor it without
		// the claim (docs/design/usage/README.md, "Claims under a budget
		// write through").
		if ch.Within != nil {
			if err := ch.Within(ctx, tx); err != nil {
				return err
			}
		}
		return endClaimReservations(ctx, tx, repo, ch.Delete)
	})
}

// endClaimReservations ends the open reservations of agents that poll (no
// start ID) whose claims ended (claim_end), in the transaction that ends
// them: such a reservation lasts as long as its claim ("When reservations
// end", rule 5). A run's reservations (with a start ID) stay: they end with
// its final report or its assumed row. Only lowering what is reserved, it
// needs no budget level's lock (a check that read before saw more
// reserved, the stricter). Reservations a take-over moved were already
// ended (takeover_moved) by Within, before this runs.
func endClaimReservations(ctx context.Context, tx pgx.Tx, repo string, claims []string) error {
	if len(claims) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE usage_reservations SET released_at = now(), released_why = $3
		WHERE lower(repo) = lower($1) AND claim_id = ANY($2) AND claim_id <> '' AND start_id = '' AND released_at IS NULL`,
		repo, claims, usage.ReleasedClaimEnd)
	return err
}

// putClaimEnds writes the end records of claims a change ends (see
// lease.End). A record for the same claim replaces the older one.
func putClaimEnds(ctx context.Context, tx pgx.Tx, ends []lease.End) error {
	for _, e := range ends {
		if _, err := tx.Exec(ctx, `INSERT INTO claim_ends (`+claimEndColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
			ON CONFLICT (id) DO UPDATE SET repo = EXCLUDED.repo, agent = EXCLUDED.agent, task = EXCLUDED.task,
			holder = EXCLUDED.holder, reason = EXCLUDED.reason, ended_at = EXCLUDED.ended_at, expires = EXCLUDED.expires`,
			e.ID, e.Repo, e.Agent, e.Task, e.Holder, e.Reason, e.At, e.Expires); err != nil {
			return err
		}
	}
	return nil
}

const claimEndColumns = `id, repo, agent, task, holder, reason, ended_at, expires`

func scanClaimEnd(row pgx.CollectableRow) (lease.End, error) {
	var e lease.End
	err := row.Scan(&e.ID, &e.Repo, &e.Agent, &e.Task, &e.Holder, &e.Reason, &e.At, &e.Expires)
	e.At, e.Expires = e.At.UTC(), e.Expires.UTC()
	return e, err
}

// Ended is the end record of the claim with id, if it runs past now.
func (c *Claims) Ended(ctx context.Context, id string, now time.Time) (lease.End, bool, error) {
	rows, err := c.db.pool.Query(ctx, `SELECT `+claimEndColumns+` FROM claim_ends WHERE id = $1 AND expires > $2`, id, now)
	if err != nil {
		return lease.End{}, false, err
	}
	e, err := pgx.CollectExactlyOneRow(rows, scanClaimEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return lease.End{}, false, nil
	}
	return e, err == nil, err
}

// Ends is repo's end records that run past now, oldest first.
func (c *Claims) Ends(ctx context.Context, repo string, now time.Time) ([]lease.End, error) {
	rows, err := c.db.pool.Query(ctx, `SELECT `+claimEndColumns+` FROM claim_ends
		WHERE lower(repo) = lower($1) AND expires > $2 ORDER BY ended_at, id`, repo, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanClaimEnd)
}

// Active is repo's claims ("" for every repository's) that run past now,
// oldest first. It takes no lock.
func (c *Claims) Active(ctx context.Context, repo string, now time.Time) ([]lease.Lease, error) {
	q := `SELECT ` + leaseColumns + ` FROM leases WHERE expires > $1 AND ($2 = '' OR lower(repo) = lower($2)) ORDER BY granted, id`
	rows, err := c.db.pool.Query(ctx, q, now, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLease)
}

// Get is the claim with id, expired or not.
func (c *Claims) Get(ctx context.Context, id string) (lease.Lease, bool, error) {
	rows, err := c.db.pool.Query(ctx, `SELECT `+leaseColumns+` FROM leases WHERE id = $1`, id)
	if err != nil {
		return lease.Lease{}, false, err
	}
	l, err := pgx.CollectExactlyOneRow(rows, scanLease)
	if errors.Is(err, pgx.ErrNoRows) {
		return lease.Lease{}, false, nil
	}
	return l, err == nil, err
}

// Expire deletes the claims that ran out by now and returns them. A claim
// a change holds locked is left to that change, which sees it expired; a
// claim deleted here is gone for every other copy, so each is returned
// once.
func (c *Claims) Expire(ctx context.Context, now time.Time) ([]lease.Lease, error) {
	var gone []lease.Lease
	err := pgx.BeginFunc(ctx, c.db.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM leases WHERE id IN (
			SELECT id FROM leases WHERE expires <= $1 FOR UPDATE SKIP LOCKED) RETURNING `+leaseColumns, now)
		if err != nil {
			return err
		}
		if gone, err = pgx.CollectRows(rows, scanLease); err != nil {
			return err
		}
		// The reservations of agents that poll end with their claims, in
		// the same transaction.
		byRepo := map[string][]string{}
		for _, l := range gone {
			k := strings.ToLower(l.Repo)
			byRepo[k] = append(byRepo[k], l.ID)
		}
		for repo, ids := range byRepo {
			if err := endClaimReservations(ctx, tx, repo, ids); err != nil {
				return err
			}
		}
		// End records that ran out go with them (lease.End).
		_, err = tx.Exec(ctx, `DELETE FROM claim_ends WHERE expires <= $1`, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(gone, func(i, j int) bool { return gone[i].Granted.Before(gone[j].Granted) })
	return gone, nil
}

// TaskClaims returns the claim_granted events of tasks in repo (names
// compared without case), newest first, at most limit: who claimed the
// work behind a pull request (#481), with their paths (as ClaimsActive),
// so a claim read back after a restart still links by text (#2055).
func (db *DB) TaskClaims(ctx context.Context, repo string, tasks []string, limit int) ([]events.Event, error) {
	lower := make([]string, 0, len(tasks))
	for _, t := range tasks {
		if t = strings.TrimSpace(t); t != "" {
			lower = append(lower, strings.ToLower(t))
		}
	}
	if len(lower) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, paths, program, machine FROM events
		WHERE kind = 'claim_granted' AND lower(repo) = lower($1) AND lower(task) = ANY($2)
		ORDER BY at DESC, id DESC LIMIT $3`, repo, lower, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (events.Event, error) {
		var e events.Event
		var paths []string
		err := row.Scan(&e.At, &e.Repo, &e.Kind, &e.Agent, &e.Task, &e.PR, &e.Detail, &e.MakerID, &e.Maker, &e.Holder, &e.Launcher, &e.AccountID, &paths, &e.Program, &e.Machine)
		e.At, e.Paths = e.At.UTC(), events.ClaimPaths(paths)
		return e, err
	})
}

// ClaimsActive returns repo's claim_granted events, with their paths
// (#1634), that were active at some time from from to to and that keep
// says to keep: granted at or before to, and no more than
// events.ClaimLookBack before from, with no claim_released, claim_expired
// or claim_done of the same agent (trimmed, any case) and task at or after
// the grant and before from. Newest first; it stops once it has limit of
// them. It reads in pages of claimsPage (keyset on time and ID), so the
// claims keep leaves out don't count toward limit; once it has read more
// than scan claims without finishing, it is events.ErrTooManyClaims. A
// claim saved without paths gets events.AllPaths (every file). It reads
// the events_repo_at index (the window bounds it), and events_repo_task
// for the ends.
func (db *DB) ClaimsActive(ctx context.Context, repo string, from, to time.Time, keep func(events.Event) bool, limit, scan int) ([]events.Event, error) {
	var out []events.Event
	var afterAt *time.Time // the last row read: the next page starts after it
	var afterID int64
	scanned := 0
	for {
		rows, err := db.pool.Query(ctx, `SELECT g.id, g.at, g.repo, g.kind, g.agent, g.task, g.pr, g.detail, g.maker_id, g.maker, g.holder, g.launcher_id, g.account_id, g.paths, g.program, g.machine FROM events g
		WHERE g.kind = 'claim_granted' AND lower(g.repo) = lower($1) AND g.at <= $3 AND g.at >= $4
		AND ($7::timestamptz IS NULL OR (g.at, g.id) < ($7, $8))
		AND NOT EXISTS (SELECT 1 FROM events e WHERE lower(e.repo) = lower($1) AND e.task = g.task AND e.task <> ''
			AND e.at >= g.at AND e.at < $2 AND e.kind = ANY($6)
			AND lower(btrim(e.agent)) = lower(btrim(g.agent)))
		ORDER BY g.at DESC, g.id DESC LIMIT $5`,
			strings.TrimSpace(repo), from, to, from.Add(-events.ClaimLookBack), claimsPage, events.ClaimEndKinds(), afterAt, afterID)
		if err != nil {
			return nil, err
		}
		n := 0
		for rows.Next() {
			var e events.Event
			var paths []string
			var id int64
			if err := rows.Scan(&id, &e.At, &e.Repo, &e.Kind, &e.Agent, &e.Task, &e.PR, &e.Detail, &e.MakerID, &e.Maker, &e.Holder, &e.Launcher, &e.AccountID, &paths, &e.Program, &e.Machine); err != nil {
				rows.Close()
				return nil, err
			}
			n++
			at := e.At
			afterAt, afterID = &at, id
			e.At = e.At.UTC()
			e.Paths = events.ClaimPaths(paths)
			if keep == nil || keep(e) {
				out = append(out, e)
				if len(out) >= limit {
					rows.Close()
					return out, nil
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		scanned += n
		if n < claimsPage {
			return out, nil
		}
		if scanned >= scan {
			return nil, events.ErrTooManyClaims
		}
	}
}

// claimsPage is how many claims ClaimsActive reads at a time.
const claimsPage = 500

// AgentClaimed says whether agent ever took a claim in repo (the event log),
// under any start ID: names compare by stable name, trimmed and
// case-insensitive. A stored name matches when it is the base name itself,
// or the base name, "-s-" and a start ID's hex. The base name keeps its case
// (agentname.Base) so PostgreSQL's lower() lowers both sides the same way,
// whatever the database's character type: an agent asking under exactly the
// name it claimed with always matches. The start ID is read after the
// lowered base name's length, since lower() can change a name's length
// (ICU lowers "İ" to two characters). No pattern is built from the name:
// it is compared as text, and only the fixed agentname.StartIDHexPattern is
// matched against the rest.
func (db *DB) AgentClaimed(ctx context.Context, repo, agent string) (bool, error) {
	stable := agentname.Base(agent)
	var yes bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE kind = 'claim_granted' AND lower(repo) = lower($1)
		AND (lower(btrim(agent)) = lower($2)
			OR ($2 <> '' AND right($2, 1) <> '/' -- nothing before a start ID: octo/-s-1111 is a whole name (launcher.StartIDFromAgent)
				AND starts_with(lower(btrim(agent)), lower($3)) AND substr(lower(btrim(agent)), char_length(lower($3)) + 1) ~ $4)))`,
		repo, stable, stable+agentname.StartIDSuffix, agentname.StartIDHexPattern).Scan(&yes)
	return yes, err
}

// StartClaimed says whether an agent name ending in start ID startID
// ("builder-1-s-7f3c", the format launcher.StartIDFromAgent reads) ever took
// a claim in repo (the event log), under any name before it (#662). The
// start ID is compared as text, never as a pattern; a name with nothing
// before it, or only an owner ("octo/-s-7f3c"), carries no start ID.
func (db *DB) StartClaimed(ctx context.Context, repo, startID string) (bool, error) {
	if _, id, ok := launcher.StartIDFromAgent("x-" + strings.TrimSpace(startID)); !ok || id != strings.ToLower(strings.TrimSpace(startID)) {
		return false, nil
	}
	tail := "-" + strings.ToLower(strings.TrimSpace(startID))
	var yes bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE kind = 'claim_granted' AND lower(repo) = lower($1)
		AND char_length(btrim(agent)) > char_length($2) AND right(lower(btrim(agent)), char_length($2)) = $2
		AND substr(btrim(agent), char_length(btrim(agent)) - char_length($2), 1) <> '/')`,
		repo, tail).Scan(&yes)
	return yes, err
}

// RepoClaimed says whether any agent took a claim in repo within the event
// log (KeepEvents, beyond the 30 days RecentEvents restores): the first
// run's last step stays done after a restart (#651). It reads the
// events_claims index.
func (db *DB) RepoClaimed(ctx context.Context, repo string) (bool, error) {
	var yes bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE kind = 'claim_granted' AND lower(repo) = lower($1))`,
		strings.TrimSpace(repo)).Scan(&yes)
	return yes, err
}

// RepoHasEvents says whether the event log keeps any event of repo, of
// any kind and age (KeepEvents, beyond the 30 days RecentEvents restores),
// so a repository Mergepace has worked in before isn't taken for a new one
// after a restart (#1334). It reads the events_repo_at index.
func (db *DB) RepoHasEvents(ctx context.Context, repo string) (bool, error) {
	var yes bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE lower(repo) = lower($1))`,
		strings.TrimSpace(repo)).Scan(&yes)
	return yes, err
}

// accountClaimedSQL is AccountClaimed's query. Its conditions match the
// events_claim_maker index (migration 0045), so it reads only that
// account's claims in the repository.
const accountClaimedSQL = `SELECT EXISTS (SELECT 1 FROM events WHERE kind = 'claim_granted' AND lower(repo) = lower($1) AND maker_id = $2)`

// AccountClaimed says whether the GitHub account accountID took a claim in
// repo (the event log): a claim whose maker is that account
// (events.Event.MakerID), through its own connector session or a key it
// made. It reads that account's claims in repo only (the
// events_claim_maker index), so it stays cheap however many repositories
// and claims there are. Claims saved before makers were kept have none and
// never match; accountID 0 or less matches nothing.
func (db *DB) AccountClaimed(ctx context.Context, repo string, accountID int64) (bool, error) {
	if accountID <= 0 {
		return false, nil
	}
	var yes bool
	err := db.pool.QueryRow(ctx, accountClaimedSQL, strings.TrimSpace(repo), accountID).Scan(&yes)
	return yes, err
}

// KeyClaimed says whether the key with nonce (events.Event.Holder) ever
// took a claim in repo (the event log), under any name (#520). nonce may
// also be a connector account's holder ("account:<id>") or the server-wide
// access key's ("shared"), which claims record as holder since #1633.
// Claims saved before that have no holder; for those two they match by
// maker: the account's ID, or none (0) for the server-wide key. That is
// stricter, never looser: such an old claim of any key without a maker
// also matches "shared". Other claims saved before keys were kept have no
// nonce and never match; an empty nonce matches nothing. Each part reads
// its own index (events_claim_holder, events_claim_maker).
func (db *DB) KeyClaimed(ctx context.Context, repo, nonce string) (bool, error) {
	if strings.TrimSpace(nonce) == "" {
		return false, nil
	}
	legacy := int64(-1) // the maker an old claim with no holder matches; -1 none
	if nonce == "shared" {
		legacy = 0
	} else if rest, ok := strings.CutPrefix(nonce, "account:"); ok {
		if id, err := strconv.ParseInt(rest, 10, 64); err == nil && id > 0 {
			legacy = id
		}
	}
	var yes bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE kind = 'claim_granted' AND holder <> '' AND lower(repo) = lower($1) AND holder = $2)
		OR ($3::bigint >= 0 AND EXISTS (SELECT 1 FROM events WHERE kind = 'claim_granted' AND lower(repo) = lower($1) AND maker_id = $3::bigint AND holder = ''))`,
		repo, nonce, legacy).Scan(&yes)
	return yes, err
}
