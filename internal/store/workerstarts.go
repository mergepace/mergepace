package store

// Starts through a waiting-worker launcher, on their way to a worker
// (#470; launcher/offer.go, docs/design/launch/README.md, "Delivery with
// acknowledgement"). Each change is one UPDATE that checks the state it
// starts from, so an acknowledgement and the sweep, or two server copies,
// can't both win.

import (
	"context"
	"errors"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// maxSweep caps the starts one sweep step reads or changes.
const maxSweep = 1000

// OfferStart marks repo's pending start startID as offered to waiting
// workers of tier. ok is false when there is no such start, or it was
// already offered or has its outcome.
func (db *DB) OfferStart(ctx context.Context, repo, startID, tier string, now time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET state = 'offered', tier = $3, state_at = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND state = '' AND result = 'pending'`, repo, startID, tier, now)
	return tag.RowsAffected() > 0, err
}

// AnswerStart claims repo's offered start startID for the worker key
// holder (its nonce): offered → answered. ok is false when it isn't
// offered (any more): another worker has it, or it has its outcome.
func (db *DB) AnswerStart(ctx context.Context, repo, startID, holder string, now time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET state = 'answered', holder = $3, offers = offers + 1, state_at = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND state = 'offered'`, repo, startID, holder, now)
	return tag.RowsAffected() > 0, err
}

// AckStart is the worker key holder confirming the start startID it was
// answered: answered → sent, with runID and detail as its outcome. ok is
// false (and nothing changes) unless the start is answered to holder now:
// after it went back to offered, or was confirmed once, it is refused.
func (db *DB) AckStart(ctx context.Context, startID, holder, runID, detail string, now time.Time) (launcher.Start, bool, error) {
	return db.AckStartAs(ctx, startID, holder, runID, detail, "", now)
}

// AckStartAs is AckStart saving program with the start: the program the
// worker said its agent runs (#1800; outside text, cut by
// agentname.Program here; "" when it said none).
func (db *DB) AckStartAs(ctx context.Context, startID, holder, runID, detail, program string, now time.Time) (launcher.Start, bool, error) {
	if !validRunID(runID) {
		runID = ""
	}
	// Start IDs are unique per repository: one ack changes one row at most.
	rows, err := db.pool.Query(ctx, `WITH one AS (
			SELECT repo, id FROM launcher_starts
			WHERE id = $1 AND holder = $2 AND state = 'answered' LIMIT 1 FOR UPDATE)
		UPDATE launcher_starts s SET state = 'sent', result = 'sent', run_id = $3, detail = $4, state_at = $5, program = $6
		FROM one WHERE s.repo = one.repo AND s.id = one.id AND s.holder = $2 AND s.state = 'answered'
		RETURNING `+offerColumnsOf("s."), startID, holder, runID, launcher.CleanReason(detail), now, agentname.Program(program))
	if err != nil {
		return launcher.Start{}, false, err
	}
	got, err := pgx.CollectRows(rows, scanOffer)
	if err != nil || len(got) == 0 {
		return launcher.Start{}, false, err
	}
	got[0].Program = agentname.Program(program)
	return got[0], true, nil
}

// FailStart gives repo's waiting-worker start startID the outcome failed,
// with detail, from any state but failed (e.g. a confirmed start whose
// start key couldn't be made). ok is false when there is no such start or
// it already failed.
func (db *DB) FailStart(ctx context.Context, repo, startID, detail string, now time.Time) (bool, error) {
	var failed bool
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE launcher_starts SET state = 'failed', result = 'failed', holder = '', detail = $3, state_at = $4
			WHERE lower(repo) = lower($1) AND id = $2 AND state IN ('offered', 'answered', 'sent')`, repo, startID, launcher.CleanReason(detail), now)
		if err != nil {
			return err
		}
		if failed = tag.RowsAffected() > 0; !failed {
			return nil
		}
		return releaseFailedTx(ctx, tx, repo, startID)
	})
	return failed && err == nil, err
}

// releaseFailedTx releases the open usage reservations of a
// waiting-worker start that just failed, in the transaction that failed
// it: no worker confirmed it, so the run never started and nothing is
// assumed for it, as for a launcher that refused the fire
// (releaseRefusedTx).
func releaseFailedTx(ctx context.Context, tx pgx.Tx, repo, startID string) error {
	if err := (usageRun{repo: repo, start: startID}).lock(ctx, tx); err != nil {
		return err
	}
	_, err := releaseRefusedTx(ctx, tx, repo, startID)
	return err
}

// ReofferStart takes back repo's start startID from the worker key holder
// when the worker can't run it after all (it was paused once the worker
// had it): a start answered or sent to holder that never called Mergepace
// goes back to offered, with its holder and run ID cleared, its outcome
// pending again and this offer not counted (offers - 1), so it doesn't
// fail for it. ok is false when the start isn't holder's, it called
// Mergepace, or it has another state.
func (db *DB) ReofferStart(ctx context.Context, repo, startID, holder string, now time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET state = 'offered', result = 'pending', holder = '', run_id = '', detail = '',
			offers = GREATEST(offers - 1, 0), state_at = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND holder = $3 AND holder <> '' AND state IN ('answered', 'sent') AND called_in IS NULL`,
		repo, startID, holder, now)
	return tag.RowsAffected() > 0, err
}

// ExpireAnswers takes back the starts answered before before and never
// confirmed: those answered launcher.MaxOffers times fail, with detail;
// the others are offered again (holder cleared). It returns them with the
// worker key they had been answered to as Holder and their new Offer
// state; at most maxSweep at a time.
func (db *DB) ExpireAnswers(ctx context.Context, before time.Time, detail string, now time.Time) ([]launcher.Start, error) {
	var got []launcher.Start
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH old AS (
				SELECT repo, id, holder FROM launcher_starts
				WHERE state = 'answered' AND state_at < $1
				ORDER BY state_at LIMIT $5 FOR UPDATE SKIP LOCKED)
			UPDATE launcher_starts s SET
				state = CASE WHEN s.offers >= $2 THEN 'failed' ELSE 'offered' END,
				result = CASE WHEN s.offers >= $2 THEN 'failed' ELSE s.result END,
				detail = CASE WHEN s.offers >= $2 THEN $3 ELSE s.detail END,
				holder = '', state_at = $4
			FROM old WHERE s.repo = old.repo AND s.id = old.id AND s.state = 'answered'
			RETURNING s.repo, s.id, s.launcher_id, s.role, s.reason, s.task, s.pr, s.tier, s.at, s.state, old.holder, s.offers, s.state_at`,
			before, launcher.MaxOffers, launcher.CleanReason(detail), now, maxSweep)
		if err != nil {
			return err
		}
		if got, err = pgx.CollectRows(rows, scanOffer); err != nil {
			return err
		}
		// A start the sweep turned failed releases its reservations in
		// the same transaction.
		for _, s := range got {
			if s.Offer == launcher.OfferFailed {
				if err := releaseFailedTx(ctx, tx, s.Repo, s.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return got, nil
}

// OfferedStarts returns the starts offered and waiting for a worker in
// repos (lower-case: the repositories a worker is waiting for), longest
// waiting first: at most maxSweep. Offered starts in other repositories
// wait without filling the cap, so they can't keep the ones a worker
// could take from being read.
func (db *DB) OfferedStarts(ctx context.Context, repos []string) ([]launcher.Start, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+offerColumns+` FROM launcher_starts
		WHERE state = 'offered' AND lower(repo) = ANY($1) ORDER BY state_at LIMIT $2`, repos, maxSweep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanOffer)
}

// maxSilentKeys caps SilentWorkerKeys.
const maxSilentKeys = 10000

// SilentWorkerKeys returns the worker keys (their nonces) whose last n
// confirmed starts since since were all silent: confirmed before
// silentBefore and never called Mergepace. At most maxSilentKeys.
func (db *DB) SilentWorkerKeys(ctx context.Context, since, silentBefore time.Time, n int) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT holder FROM (
			SELECT holder, called_in, state_at,
				row_number() OVER (PARTITION BY holder ORDER BY state_at DESC) AS k
			FROM launcher_starts WHERE state = 'sent' AND holder <> '' AND state_at >= $1) t
		WHERE k <= $3
		GROUP BY holder
		HAVING count(*) = $3 AND bool_and(called_in IS NULL AND state_at < $2)
		LIMIT $4`, since, silentBefore, n, maxSilentKeys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// offerColumns are what scanOffer reads, in its order.
var offerColumns = offerColumnsOf("")

func offerColumnsOf(p string) string {
	return p + "repo, " + p + "id, " + p + "launcher_id, " + p + "role, " + p + "reason, " + p + "task, " + p + "pr, " +
		p + "tier, " + p + "at, " + p + "state, " + p + "holder, " + p + "offers, " + p + "state_at"
}

func scanOffer(row pgx.CollectableRow) (launcher.Start, error) {
	var s launcher.Start
	var role, state string
	var at *time.Time
	err := row.Scan(&s.Repo, &s.ID, &s.LauncherID, &role, &s.Reason, &s.Task, &s.PR, &s.Tier, &s.At, &state, &s.Holder, &s.Offers, &at)
	s.Role, s.Offer, s.Result = launcher.Role(role), launcher.OfferState(state), launcher.OfferState(state).Result()
	if at != nil {
		s.OfferAt = *at
	}
	return s, err
}

// Waits on every server copy (#921; migration 0036). Each copy keeps its
// waits in memory and writes one row per wait and repository here when a
// wait begins (JoinWait) and when it ends (EndWait), so the limits count
// across copies and a copy deciding a start knows a worker waits on
// another (WaitsFor). The deciding copy then says so with NOTIFY
// (NotifyOffer); every copy listens (ListenOffers) and offers the start
// to its own waits.

// OfferChannel is the channel NotifyOffer and ListenOffers use; the
// payload is the repository's ID (its lower-case name when it has none).
const OfferChannel = "work_offer"

// CopySeenWithin is how lately a server copy must have been seen (SeeCopy)
// for its waits to count on the other copies: three of its sweeps (every
// 10 s). A copy that died without DropCopyWaits stops counting by then.
const CopySeenWithin = 30 * time.Second

// SeeCopy records that copy is alive at now, and that it holds its locks as
// claims (claims.go), which a copy of an older version doesn't say.
func (db *DB) SeeCopy(ctx context.Context, copy string, now time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO worker_copies (copy, seen, locks) VALUES ($1, $2, true)
		ON CONFLICT (copy) DO UPDATE SET seen = greatest(worker_copies.seen, EXCLUDED.seen), locks = true`, copy, now)
	return err
}

// Wait is one open wait of a worker key on a server copy.
type Wait struct {
	Copy  string   // the server copy holding it
	Nonce string   // the worker key's nonce
	Role  string   // the key's role
	Tiers []string // the tiers it serves
	Repos []string // lower-case repositories it waits for
	Slots int      // free slots it carries (at least 1)
	Ready bool     // its agent is ready to take work
	Until time.Time
}

// Full is what a refused wait (JoinWait) would overfill: at most one of
// a repository or an organization, both lower case; neither when the wait
// was taken.
type Full struct {
	Repo string // a repository over its cap of waiting slots (perRepo)
	Org  string // an organization (an owner) over its cap (orglimits.WaitingSlots)
}

// Any says whether f names something full.
func (f Full) Any() bool { return f.Repo != "" || f.Org != "" }

// JoinWait records w as open until w.Until (the wait's ID for EndWait:
// give it in whole microseconds, as the database keeps them), replacing the
// key's earlier rows. elsewhere is true (and nothing changes) when the key has an open
// wait on another copy seen within CopySeenWithin; full.Repo names a
// repository that would then hold more than perRepo slots, counting the
// waits not past now of w's copy and of every copy seen lately (w's rows
// are then removed). Otherwise full.Org names an organization when one of
// w's organizations would then hold more slots than its cap of waiting
// slots (orglimits.WaitingSlots), counted the same way with each key's
// slots once per organization. The checks hold a lock per key, repository
// and organization, so two copies taking waits at once can't both pass.
func (db *DB) JoinWait(ctx context.Context, w Wait, perRepo int, now time.Time) (elsewhere bool, full Full, err error) {
	orgs, caps := waitOrgCaps(db.limits(), w.Repos)
	locks := make([]string, 0, len(w.Repos)+len(orgs)+1)
	locks = append(locks, "worker_waits/key/"+w.Nonce)
	for _, r := range w.Repos {
		locks = append(locks, "worker_waits/repo/"+r)
	}
	for _, o := range orgs {
		locks = append(locks, "worker_waits/org/"+o)
	}
	tiers := w.Tiers
	if tiers == nil {
		tiers = []string{}
	}
	b := &pgx.Batch{}
	// One implicit transaction: the locks are held until the batch ends.
	b.Queue(`SELECT count(*) FROM (SELECT pg_advisory_xact_lock(k) FROM (
		SELECT DISTINCT hashtextextended(x, 0) AS k FROM unnest($1::text[]) x ORDER BY k) t) l`, locks)
	alive := now.Add(-CopySeenWithin)
	b.Queue(`WITH other AS (
			SELECT 1 FROM worker_waits w JOIN worker_copies c ON c.copy = w.copy
			WHERE w.nonce = $1 AND w.copy <> $2 AND w.open AND w.until > $9 AND c.seen > $10 LIMIT 1),
		gone AS (
			DELETE FROM worker_waits WHERE nonce = $1 AND NOT (repo = ANY($5)) AND NOT EXISTS (SELECT 1 FROM other)),
		ins AS (
			INSERT INTO worker_waits (nonce, repo, copy, role, tiers, slots, ready, open, until)
			SELECT $1, r, $2, $3, $4, $6, $7, true, $8 FROM unnest($5::text[]) r WHERE NOT EXISTS (SELECT 1 FROM other)
			ON CONFLICT (nonce, repo) DO UPDATE SET copy = EXCLUDED.copy, role = EXCLUDED.role, tiers = EXCLUDED.tiers,
				slots = EXCLUDED.slots, ready = EXCLUDED.ready, open = true, until = EXCLUDED.until)
		SELECT EXISTS (SELECT 1 FROM other)`,
		w.Nonce, w.Copy, w.Role, tiers, w.Repos, max(w.Slots, 1), w.Ready, w.Until, now, alive)
	b.Queue(`WITH over AS (
			SELECT repo FROM worker_waits WHERE repo = ANY($3) AND until > $4
				AND (copy = $2 OR copy IN (SELECT copy FROM worker_copies WHERE seen > $6))
			GROUP BY repo HAVING sum(slots) > $5 ORDER BY repo LIMIT 1),
		del AS (
			DELETE FROM worker_waits WHERE nonce = $1 AND copy = $2 AND EXISTS (SELECT 1 FROM over))
		SELECT coalesce((SELECT repo FROM over), '')`, w.Nonce, w.Copy, w.Repos, now, perRepo, alive)
	// Each organization's slots: every key once (its largest row), over
	// the organization's repositories (kept lower-case).
	b.Queue(`WITH over AS (
			SELECT c.org FROM unnest($3::text[], $4::int[]) AS c(org, cap)
			WHERE (SELECT coalesce(sum(s), 0) FROM (
				SELECT max(slots) AS s FROM worker_waits
				WHERE split_part(repo, '/', 1) = c.org AND until > $5
					AND (copy = $2 OR copy IN (SELECT copy FROM worker_copies WHERE seen > $6))
				GROUP BY nonce) k) > c.cap
			ORDER BY c.org LIMIT 1),
		del AS (
			DELETE FROM worker_waits WHERE nonce = $1 AND copy = $2 AND EXISTS (SELECT 1 FROM over))
		SELECT coalesce((SELECT org FROM over), '')`, w.Nonce, w.Copy, orgs, caps, now, alive)
	res := db.pool.SendBatch(ctx, b)
	defer res.Close()
	var n int64
	if err := res.QueryRow().Scan(&n); err != nil {
		return false, Full{}, err
	}
	if err := res.QueryRow().Scan(&elsewhere); err != nil {
		return false, Full{}, err
	}
	if err := res.QueryRow().Scan(&full.Repo); err != nil {
		return false, Full{}, err
	}
	if err := res.QueryRow().Scan(&full.Org); err != nil {
		return false, Full{}, err
	}
	if full.Repo != "" || elsewhere {
		full.Org = ""
	}
	if elsewhere {
		full.Repo = ""
	}
	return elsewhere, full, res.Close()
}

// waitOrgCaps are the organizations of repos (lower-case, each once,
// sorted) and each one's cap of waiting slots under l.
func waitOrgCaps(l orglimits.Limits, repos []string) ([]string, []int32) {
	seen := map[string]bool{}
	var orgs []string
	for _, r := range repos {
		if o := strings.ToLower(orglimits.OrgOf(r)); o != "" && !seen[o] {
			seen[o] = true
			orgs = append(orgs, o)
		}
	}
	sort.Strings(orgs)
	caps := make([]int32, len(orgs))
	for i, o := range orgs {
		caps[i] = int32(l.Cap(o, orglimits.WaitingSlots))
	}
	if orgs == nil {
		orgs = []string{}
	}
	return orgs, caps
}

// OrgLimits are the caps per organization this server counts against
// (UseOrgLimits; the defaults when it wasn't called), for the counts kept
// outside the database.
func OrgLimits() orglimits.Limits {
	if l := serverOrgLimits.Load(); l != nil {
		return *l
	}
	return orglimits.Default()
}

// EndWait ends the wait of the key nonce on copy that JoinWait recorded
// with the end joined: its rows stay, not open, until until, carrying
// slots free slots (they still count), or go when until is zero. Rows of
// another wait of the key (a newer JoinWait, or another copy's) are left
// alone, so a late EndWait never removes them.
func (db *DB) EndWait(ctx context.Context, copy, nonce string, joined, until time.Time, slots int) error {
	if until.IsZero() {
		_, err := db.pool.Exec(ctx, `DELETE FROM worker_waits WHERE nonce = $1 AND copy = $2 AND until = $3`, nonce, copy, joined)
		return err
	}
	_, err := db.pool.Exec(ctx, `UPDATE worker_waits SET open = false, until = $4, slots = $5 WHERE nonce = $1 AND copy = $2 AND until = $3`,
		nonce, copy, joined, until, max(slots, 0))
	return err
}

// DropCopyWaits removes every wait of copy, and that it was seen (it is
// shutting down).
func (db *DB) DropCopyWaits(ctx context.Context, copy string) error {
	_, err := db.pool.Exec(ctx, `WITH seen AS (DELETE FROM worker_copies WHERE copy = $1)
		DELETE FROM worker_waits WHERE copy = $1`, copy)
	return err
}

// WaitsFor reports whether a worker whose agent is ready, with a free slot, waits for repo,
// role and tier on a copy other than copy seen within CopySeenWithin, at
// now. A wait whose key is in paused (the keys a pause holds, #41) doesn't
// count.
func (db *DB) WaitsFor(ctx context.Context, copy, repo, role, tier string, paused []string, now time.Time) (bool, error) {
	var ok bool
	if paused == nil {
		paused = []string{} // a nil slice is NULL, and NOT (x = ANY(NULL)) matches nothing
	}
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM worker_waits
		WHERE repo = lower($1) AND copy <> $2 AND role = $3 AND $4 = ANY(tiers) AND ready AND slots > 0 AND until > $5
		AND NOT (nonce = ANY($7))
		AND copy IN (SELECT copy FROM worker_copies WHERE seen > $6))`,
		repo, copy, role, tier, now, now.Add(-CopySeenWithin), paused).Scan(&ok)
	return ok, err
}

// ExpireWaits deletes the wait rows past before (copies that stopped
// without saying so) and the copies last seen before it, each at most
// maxSweep at a time, and says how many wait rows it deleted.
func (db *DB) ExpireWaits(ctx context.Context, before time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `WITH seen AS (DELETE FROM worker_copies WHERE ctid IN (
			SELECT ctid FROM worker_copies WHERE seen < $1 LIMIT $2))
		DELETE FROM worker_waits WHERE ctid IN (
		SELECT ctid FROM worker_waits WHERE until < $1 LIMIT $2)`, before, maxSweep)
	return tag.RowsAffected(), err
}

// NotifyOffer tells every copy listening that repo has a start offered to
// waiting workers: the payload is the repository's ID, read from the
// start's launcher launcherID (its lower-case name when it has none).
func (db *DB) NotifyOffer(ctx context.Context, repo, launcherID string) error {
	_, err := db.pool.Exec(ctx, `SELECT pg_notify($1, coalesce(
		(SELECT nullif(repo_id, '') FROM launchers WHERE id = $3 LIMIT 1), lower($2)))`, OfferChannel, repo, launcherID)
	return err
}

// listenBackoff is the first and the longest wait between two tries to
// connect the listener.
var listenBackoff = [2]time.Duration{time.Second, 30 * time.Second}

// ListenOffers keeps one connection to url (not through a pooler: a
// direct address) listening on OfferChannel until ctx ends: got is called
// with each payload, connected after each (re)connection, once it
// listens (so the caller reads again what it may have missed), and
// lost with why a connection failed or dropped. It tries again after 1 s,
// doubling up to 30 s, with jitter.
func ListenOffers(ctx context.Context, url string, got func(payload string), connected func(), lost func(error)) {
	Listen(ctx, url, []string{OfferChannel}, func(_, payload string) { got(payload) }, connected, lost)
}

// Listen is ListenOffers for any channels on one connection: got is
// called with each notification's channel and payload.
func Listen(ctx context.Context, url string, channels []string, got func(channel, payload string), connected func(), lost func(error)) {
	cfg, err := pgxpool.ParseConfig(url) // takes the pool_ options DATABASE_URL may carry
	if err != nil {
		lost(errors.New("the listen address isn't a valid PostgreSQL connection string"))
		return
	}
	backoff := listenBackoff
	wait := backoff[0]
	for ctx.Err() == nil {
		err := listenOnce(ctx, cfg.ConnConfig, channels, got, connected, func() { wait = backoff[0] })
		if ctx.Err() != nil {
			return
		}
		lost(err)
		t := time.NewTimer(wait/2 + time.Duration(rand.Int64N(int64(wait/2)+1)))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = min(2*wait, backoff[1])
	}
}

func listenOnce(ctx context.Context, cfg *pgx.ConnConfig, channels []string, got func(string, string), connected, reset func()) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	conn, err := pgx.ConnectConfig(cctx, cfg)
	cancel()
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	for _, ch := range channels {
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ch}.Sanitize()); err != nil {
			return err
		}
	}
	reset()
	connected()
	for {
		// Wake up now and then to check the connection is alive: a
		// connection that died silently ends here and is made again.
		wctx, cancel := context.WithTimeout(ctx, listenPing)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil:
			got(n.Channel, n.Payload)
		case ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && !conn.PgConn().IsClosed():
			pctx, pcancel := context.WithTimeout(ctx, listenPing)
			_, err := conn.Exec(pctx, "SELECT 1")
			pcancel()
			if err != nil {
				return err
			}
		default:
			return err
		}
	}
}

// listenPing is how often the listening connection is checked.
var listenPing = 30 * time.Second

// StartClaim is what Mergepace answered a claim made by a start's run
// (#3481): granted, or refused because HeldBy (an open pull request) holds
// File, or because main is broken (MainBroken), or because another
// agent's claim on task HeldClaim holds File, or because the start's task
// is held for a person (HeldPerson, #4393), or because the pace target
// was reached (HeldPace, #816). The zero value is a refusal for none of
// these reasons, which NoteStartClaim doesn't record.
type StartClaim struct {
	Granted    bool
	HeldBy     int
	File       string
	MainBroken bool
	HeldClaim  string
	HeldPerson bool
	HeldPace   bool
}

// maxHeldFile caps the file kept with a refusal (a path in a claim), and
// maxHeldClaim the task of the claim that held it (a task ref).
const (
	maxHeldFile  = 300
	maxHeldClaim = 100
)

// NoteStartClaim records c on repo's builder start startID, fixing review
// requests (rule "changes"), for task, the task that start was made for,
// when it is bound to holder (start_info's first asker): a claim of any
// other caller, for another task, or on another kind of start changes
// nothing. A granted claim clears any refusal kept and stops later ones
// from being kept: a run that got its claim counts as having tried. A
// refusal replaces the one kept before: one reason at a time, in the
// order of StartClaim's fields. A pace refusal (HeldPace, #816) is kept
// beside them instead, on fixing starts of every kind ("checks" too): it
// only says the run was told to wait, so it never replaces another
// reason. ok reports whether the start changed.
func (db *DB) NoteStartClaim(ctx context.Context, repo, startID, holder, task string, c StartClaim) (bool, error) {
	if holder == "" || startID == "" || task == "" {
		return false, nil
	}
	const match = ` WHERE lower(repo) = lower($1) AND id = $2 AND bound_to = $3 AND lower(task) = lower($4) AND role = 'builder'`
	const where = match + ` AND rule IN ('changes', 'ci_failing', 'conflict')`
	if c.Granted {
		tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET claim_granted = true, held_by = 0, held_file = '', held_main = false,
			held_claim = '', held_person = false, held_pace = false`+match+` AND rule IN ('changes', 'ci_failing', 'conflict', 'checks')
			AND (NOT claim_granted OR held_by <> 0 OR held_main OR held_claim <> '' OR held_person OR held_pace)`, repo, startID, holder, task)
		return tag.RowsAffected() > 0, err
	}
	if c.HeldPace && c.HeldBy <= 0 && !c.MainBroken && c.HeldClaim == "" && !c.HeldPerson {
		tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET held_pace = true`+match+`
			AND rule IN ('changes', 'ci_failing', 'conflict', 'checks') AND NOT claim_granted AND NOT held_pace`, repo, startID, holder, task)
		return tag.RowsAffected() > 0, err
	}
	if unsafeText(c.HeldClaim, maxHeldClaim) {
		c.HeldClaim = ""
	}
	switch {
	case c.HeldBy > 0:
		c.MainBroken, c.HeldClaim, c.HeldPerson = false, "", false
	case c.MainBroken:
		c.File, c.HeldClaim, c.HeldPerson = "", "", false
	case c.HeldClaim != "":
		c.HeldPerson = false
	case c.HeldPerson:
		c.File = ""
	default:
		return false, nil
	}
	if unsafeText(c.File, maxHeldFile) {
		c.File = ""
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET held_by = $5, held_file = $6, held_main = $7, held_claim = $8, held_person = $9`+where+`
		AND NOT claim_granted`, repo, startID, holder, task, c.HeldBy, c.File, c.MainBroken, c.HeldClaim, c.HeldPerson)
	return tag.RowsAffected() > 0, err
}

// unsafeText reports whether s, kept with a refusal, is longer than most
// bytes or carries a control character: it is then not kept.
func unsafeText(s string, most int) bool {
	return len(s) > most || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// MaxLastStarts caps LastRepoStarts.
const MaxLastStarts = 200

// LastRepoStarts returns repo's newest n starts (at most MaxLastStarts),
// newest first, through every launcher and for every rule. The watchdog
// reads them (#3950): when the last agent started, whether the last
// builders found a task, and when it last started a builder itself (its
// reason carries dispatch.WatchdogMark), so after a restart, or on another
// server copy, it doesn't start a second one too soon.
func (db *DB) LastRepoStarts(ctx context.Context, repo string, n int) ([]launcher.Start, error) {
	if n <= 0 {
		return nil, nil
	}
	n = min(n, MaxLastStarts)
	rows, err := db.pool.Query(ctx, `SELECT `+startColumns+`
		FROM launcher_starts WHERE lower(repo) = lower($1) ORDER BY at DESC, id LIMIT $2`, repo, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStart)
}

// WorkerSignEvery is how often at most a run's sign of life is saved
// (NoteWorkerSign, #1861): its worker sends one a minute.
const WorkerSignEvery = time.Minute

// NoteWorkerSign saves now as the last sign of life of repo's start
// startID, sent by its worker while the run goes on (POST
// /api/v1/work/alive, #1861), at most once WorkerSignEvery: a sign sooner
// after the saved one changes nothing. Only a start confirmed to a worker
// (sent) keeps one. saved says whether it changed.
func (db *DB) NoteWorkerSign(ctx context.Context, repo, startID string, now time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET last_sign = $3
		WHERE lower(repo) = lower($1) AND lower(id) = lower($2) AND state = 'sent'
		AND (last_sign IS NULL OR last_sign <= $4)`,
		repo, startID, now, now.Add(-WorkerSignEvery))
	return tag.RowsAffected() > 0, err
}

// WorkerSign is a run's last sign of life and the name of the computer its
// worker runs on, as the worker said it ("" when not known).
type WorkerSign struct {
	At       time.Time
	Computer string
}

// WorkerSigns returns the last sign of life of each of repo's starts in
// starts that has one, by lower-case start ID (at most maxSweep), with the
// computer its worker last waited from in repo (worker_computers). A start
// with no sign (an older worker, a run not on a worker) isn't in it.
func (db *DB) WorkerSigns(ctx context.Context, repo string, starts []string) (map[string]WorkerSign, error) {
	if len(starts) == 0 {
		return map[string]WorkerSign{}, nil
	}
	ids := make([]string, len(starts))
	for i, s := range starts {
		ids[i] = strings.ToLower(s)
	}
	rows, err := db.pool.Query(ctx, `SELECT lower(s.id), s.last_sign, coalesce((SELECT c.machine FROM worker_computers c
			WHERE c.key_id = s.holder AND c.repo = lower(s.repo) LIMIT 1), '')
		FROM launcher_starts s
		WHERE lower(s.repo) = lower($1) AND lower(s.id) = ANY($2) AND s.last_sign IS NOT NULL LIMIT $3`, repo, ids, maxSweep)
	if err != nil {
		return nil, err
	}
	got := map[string]WorkerSign{}
	var id string
	var w WorkerSign
	_, err = pgx.ForEachRow(rows, []any{&id, &w.At, &w.Computer}, func() error {
		got[id] = w
		return nil
	})
	if err != nil {
		return nil, err
	}
	return got, nil
}
