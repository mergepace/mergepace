package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
)

// MaxOrgDeleteBatch caps the rows one DeleteOrgBatch deletes.
const MaxOrgDeleteBatch = 5000

// OrgDeleteBatchTime is how long one DeleteOrgBatch may take. A caller
// gives each batch a little longer (the web package's runner:
// OrgDeleteBatchTime plus its margin), so this one ends first: a batch
// that runs out of this time failed (it may be too slow every time), and
// its organization waits; one cut off because the caller's ctx ended (the
// runner's time is up, or the server is stopping) didn't fail, and goes on
// at the next start.
const OrgDeleteBatchTime = 50 * time.Second

// errOrgBatchSlow is why a batch that ran out of OrgDeleteBatchTime ended.
var errOrgBatchSlow = errors.New("the batch took too long")

// orgDeleteSecretStages are the first stages (the organization's key and
// sealed secrets, then access keys cancelled): they run before the total
// is counted, so secrets never wait for the counting.
const orgDeleteSecretStages = 8

// orgBatchOpts are DeleteOrgBatch's settings for tests; the zero value is
// the server's.
type orgBatchOpts struct {
	// countTime, when set, replaces orgDeleteCountTime.
	countTime time.Duration
	// picked, when set, is called once the batch has picked its
	// organization, inside its transaction; slow ends the batch as if it
	// ran out of OrgDeleteBatchTime (#2317), so tests cut a batch off
	// without waiting on the clock.
	picked func(slow func())
	// stageRan, when set, is called inside the batch's transaction each
	// time a stage has deleted some of its rows (or found none), with the
	// stage's index.
	stageRan func(stage int)
	// finish, when set, is called inside the batch's transaction once an
	// asked deletion has dropped the organization's own settings
	// (dropAskedOrg); an error fails the batch, so tests stop a deletion
	// on its very last step.
	finish func() error
}

// orgDeleteRetry is how long a deletion whose batch failed waits before
// it is taken again, doubled for each failure in a row up to
// orgDeleteRetryMax, so the other due deletions aren't held behind it.
const (
	orgDeleteRetry    = time.Minute
	orgDeleteRetryMax = time.Hour
)

// DeleteOrgBatch takes one batch of the first organization whose deletion
// is due (now or before), isn't waiting after a failed batch, and that no
// other server copy is working on: at most limit rows (MaxOrgDeleteBatch
// at most), in one short transaction (OrgDeleteBatchTime at most). It
// returns the organization's deletion as it is after the batch, or ok
// false when no deletion is due. Call it again, with a pause between,
// until it answers ok false: each call picks up where the last one
// stopped, on any copy.
//
// The secrets go first; then the total is counted, one stage per batch
// (Counting until then); then the rest goes, stage by stage. Once every
// stage finds nothing more of the organization's, one last pass goes over
// them all again, for rows saved while it ran, and then it is finished.
// Without the organization's code host, the stages that need it wait and
// the rest goes; at the end it answers the deletion with WaitsForHost
// (ok true, no error), and the deletion waits as after a failure until it
// is asked again with the code host, while the others go on. A batch that fails changes nothing, and its
// organization waits a minute (longer after each failure in a row, up to
// an hour) while the others go on; the error is returned with the
// organization's login in d.Org. A batch cut off because ctx ended isn't
// a failure: it goes on at the next call. On an error, only d.Org is set.
func (db *DB) DeleteOrgBatch(ctx context.Context, now time.Time, limit int) (d OrgDelete, ok bool, err error) {
	return db.deleteOrgBatch(ctx, now, limit, orgBatchOpts{})
}

// deleteOrgBatch is DeleteOrgBatch with the settings o (tests).
func (db *DB) deleteOrgBatch(ctx context.Context, now time.Time, limit int, o orgBatchOpts) (d OrgDelete, ok bool, err error) {
	limit = min(max(limit, 1), MaxOrgDeleteBatch)
	byteOrder := db.byteOrdered(ctx)
	countTime := o.countTime
	if countTime <= 0 {
		countTime = orgDeleteCountTime
	}
	tctx, tcancel := context.WithTimeoutCause(ctx, OrgDeleteBatchTime, errOrgBatchSlow)
	defer tcancel()
	// Its own cancel too, so a test can end it as too slow (o.picked).
	bctx, cancel := context.WithCancelCause(tctx)
	defer cancel(nil)
	picked := ""
	var seen orgDeleteSeen
	noHost := false
	requeued := false // a recheck queued: this copy does it once committed
	err = db.orgBatchTx(bctx, func(tx pgx.Tx) error {
		requeued = false
		var stage int
		var countStage *int
		var lastPass, totalUnknown bool
		var keys []string
		row := tx.QueryRow(bctx, `SELECT `+orgDeleteColumns+`, stage, keys, level_keys, count_stage, last_pass, total_unknown FROM org_deletes
			WHERE finished IS NULL AND due <= $1 AND (retry_after IS NULL OR retry_after <= $1)
				AND (reason = 'asked' OR started IS NOT NULL OR checked >= GREATEST(due, $2))
			ORDER BY due, org LIMIT 1 FOR UPDATE SKIP LOCKED`, now.UTC(), now.UTC().Add(-orgUninstallCheckFor))
		var started, finished, checked, retry *time.Time
		err := row.Scan(append(d.scanTo(&started, &finished, &checked, &retry),
			&stage, &keys, &d.levelKeys, &countStage, &lastPass, &totalUnknown)...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ok, picked = true, d.Org
		if o.picked != nil {
			o.picked(func() { cancel(errOrgBatchSlow) })
		}
		d.setTimes(started, finished, checked, retry)
		// A copy of the count stage: the batch moves its own on.
		seen = orgDeleteSeen{fails: d.Fails, stage: stage, done: d.Done, lastPass: lastPass}
		if countStage != nil {
			c := *countStage
			seen.countStage = &c
		}
		d.byteOrder = byteOrder
		if err := startOrgStages(bctx, tx, &d, now, started, stage == 0 && len(keys) == 0 && !lastPass); err != nil {
			return err
		}
		if started == nil {
			first := orgDeleteSecretStages
			countStage = &first
		}
		// Until the total is counted, only the secrets go.
		end := len(orgDeleteStages)
		if countStage != nil {
			end = min(end, orgDeleteSecretStages)
		}
		run, err := runOrgStages(bctx, tx, d, now, stage, keys, end, limit, o)
		if err != nil {
			return err
		}
		stage, keys, n, uncounted := run.stage, run.keys, run.n, run.uncounted
		requeued = requeued || run.requeued
		if !uncounted {
			d.Done += n
		}
		if countStage != nil && stage >= end && n == 0 {
			// One stage counted per batch, so a large organization's
			// count never holds one long transaction; a stage too slow
			// to count leaves the total unknown.
			c, known, err := orgDeleteStages[*countStage].countWithin(bctx, tx, d, countTime)
			if err != nil {
				return fmt.Errorf("counting %s: %w", orgDeleteStages[*countStage].table, err)
			}
			d.Total += c
			totalUnknown = totalUnknown || !known
			if *countStage++; *countStage >= len(orgDeleteStages) {
				// Counted: the secrets deleted, and the rest.
				countStage = nil
				d.Total += d.Done
			}
		}
		d.Counting = countStage != nil || totalUnknown
		if countStage == nil {
			d.Total = max(d.Total, d.Done)
		}
		if stage >= len(orgDeleteStages) {
			switch {
			case d.Host == "":
				// The stages that need the code host waited: not
				// finished, and it says what to do. What this batch
				// deleted and cancelled is kept (committed), and the
				// deletion waits as after a failure, then starts the
				// stages again from the first, so access keys made
				// meanwhile are cancelled too.
				noHost = true
				stage, keys = 0, nil
			case lastPass:
				d.Finished = now.UTC()
				if d.Reason == OrgDeleteAsked {
					q, err := dropAskedOrg(bctx, tx, d, o)
					if err != nil {
						return fmt.Errorf("the organization's own settings: %w", err)
					}
					requeued = requeued || q
				}
			default:
				// Once more over every stage, for rows saved meanwhile.
				stage, keys, lastPass = 0, nil, true
			}
		}
		var fin *time.Time
		if !d.Finished.IsZero() {
			fin = &d.Finished
		}
		retry = nil
		err = tx.QueryRow(bctx, `UPDATE org_deletes SET started = $2, finished = $3, stage = $4, keys = COALESCE($5::text[], '{}'), done = $6, total = $7,
			level_keys = COALESCE($8::text[], '{}'), count_stage = $9, last_pass = $10, total_unknown = $11,
			retry_after = CASE WHEN $12 THEN `+orgDeleteRetryAfter(13)+` END,
			fails = CASE WHEN $12 THEN fails + 1 ELSE 0 END, failed = false WHERE org = $1
			RETURNING fails, retry_after`,
			d.Org, d.Started, fin, stage, keys, d.Done, d.Total, d.levelKeys, countStage, lastPass, totalUnknown,
			noHost, now.UTC(), orgDeleteRetry.Seconds(), orgDeleteRetryMax.Seconds()).Scan(&d.Fails, &retry)
		// It went through, waiting for its code host or not: not failed.
		d.RetryAfter, d.Failed = time.Time{}, false
		if retry != nil {
			d.RetryAfter = *retry
		}
		return err
	})
	if err == nil && requeued {
		db.rechecksQueued()
	}
	if err == nil && noHost {
		// Committed; it waits for its code host, not a failure: the
		// caller goes on with the other due deletions.
		d.WaitsForHost = true
		return d, true, nil
	}
	if err != nil {
		return OrgDelete{Org: picked}, false, db.orgBatchFailed(ctx, bctx, err, picked, now, seen)
	}
	// Gone through: no failures in a row any more (as saved above).
	d.Fails, d.RetryAfter, d.Failed = 0, time.Time{}, false
	return d, ok, nil
}

// orgBatchRollbackWait is how long a batch's rollback may take.
const orgBatchRollbackWait = 10 * time.Second

// orgBatchTx runs fn in one transaction on ctx, and commits it when fn
// succeeds. Unlike pgx.BeginFunc, the rollback runs on a short time of its
// own, not on ctx: a batch whose caller cut it off rolls back at once and
// lets go of its deletion's row, rather than when its dropped connection
// closes, so another copy's next batch doesn't skip that organization
// (SKIP LOCKED) meanwhile.
func (db *DB) orgBatchTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// After a commit this changes nothing (pgx.ErrTxClosed).
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), orgBatchRollbackWait)
		defer cancel()
		_ = tx.Rollback(rctx)
	}()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// orgDeleteRetryAfter is the SQL for when a deletion that failed (or
// waits for its code host) is taken again: now (parameter $p) plus
// orgDeleteRetry (seconds, $p+1) doubled for each failure in a row before
// this one, up to orgDeleteRetryMax (seconds, $p+2).
func orgDeleteRetryAfter(p int) string {
	return fmt.Sprintf(`$%d::timestamptz + make_interval(secs => LEAST($%d::float8 * power(2, LEAST(fails, 20)), $%d::float8))`, p, p+1, p+2)
}

// orgDeleteSeen is what a batch read of its deletion's progress, so the
// failure it notes after its rollback applies only if no other server
// copy has moved the deletion on since (noteOrgDeleteFail).
type orgDeleteSeen struct {
	fails, stage int
	done         int64
	countStage   *int
	lastPass     bool
}

// noteOrgDeleteFail notes that a batch of org's deletion failed: it
// waits a minute, doubled for each failure in a row, up to an hour. It
// runs after the batch's rollback, so another copy may have taken the
// deletion and finished a good batch meanwhile: then it changes nothing,
// and the deletion doesn't wait for a failure already behind it.
func (db *DB) noteOrgDeleteFail(ctx context.Context, org string, now time.Time, seen orgDeleteSeen) error {
	_, err := db.pool.Exec(ctx, `UPDATE org_deletes SET fails = fails + 1, failed = true, retry_after = `+orgDeleteRetryAfter(2)+`
		WHERE org = $1 AND finished IS NULL AND fails = $5 AND stage = $6 AND done = $7
			AND count_stage IS NOT DISTINCT FROM $8::integer AND last_pass = $9`,
		org, now.UTC(), orgDeleteRetry.Seconds(), orgDeleteRetryMax.Seconds(), seen.fails, seen.stage, seen.done, seen.countStage, seen.lastPass)
	return err
}

// orgStagesRun is where one batch's stages got to (runOrgStages): the
// stage and its keys to go on from, the rows the last stage deleted (n),
// whether they don't count (uncounted), and whether a recheck of open pull
// requests was queued.
type orgStagesRun struct {
	stage     int
	keys      []string
	n         int64
	uncounted bool
	requeued  bool
}

// runOrgStages runs d's stages from stage (with its keys, if read
// already) up to, not including, end, until one deletes some rows: at most
// limit, in tx.
func runOrgStages(ctx context.Context, tx pgx.Tx, d OrgDelete, now time.Time, stage int, keys []string, end, limit int, o orgBatchOpts) (orgStagesRun, error) {
	var run orgStagesRun
	var n int64
	var err error
	for stage < end && n == 0 {
		st := orgDeleteStages[stage]
		if d.Host == "" && st.keepNoHost {
			stage, keys = stage+1, nil
			continue
		}
		if st.cancel != "" {
			if _, err := tx.Exec(ctx, st.cancel, d.Org, now.UTC(), OrgDeleteBy); err != nil {
				return run, fmt.Errorf("%s: %w", st.table, err)
			}
			stage++
			continue
		}
		fresh := false
		if st.key != "" && len(keys) == 0 {
			keys, err = st.keysOf(ctx, tx, d)
			if errors.Is(err, errOrgNoHost) {
				// Waits for the code host; the rest goes on.
				stage, keys = stage+1, nil
				continue
			}
			if err != nil {
				return run, fmt.Errorf("%s: %w", st.table, err)
			}
			if len(keys) == 0 {
				stage++
				continue
			}
			fresh = true
		}
		if st.before != nil {
			if err := st.before(ctx, tx, d); err != nil {
				return run, fmt.Errorf("%s: %w", st.table, err)
			}
		}
		if n, err = st.deleteSome(ctx, tx, d.Org, keys, limit); err != nil {
			return run, fmt.Errorf("%s: %w", st.table, err)
		}
		run.uncounted = st.uncounted
		if n > 0 && st.bump != nil {
			q, err := st.bump(ctx, tx, d)
			if err != nil {
				return run, fmt.Errorf("%s: %w", st.table, err)
			}
			run.requeued = run.requeued || q
		}
		if o.stageRan != nil {
			o.stageRan(stage)
		}
		switch {
		case n == 0 && (st.key == "" || fresh):
			// Nothing more of org's here.
			stage, keys = stage+1, nil
		case n < int64(limit):
			// Short: read the keys again, so a row saved meanwhile
			// is found, and move on once there are none.
			keys = nil
		}
	}
	run.stage, run.keys, run.n = stage, keys, n
	return run, nil
}

// dropAskedOrg removes, in the batch that finishes an asked deletion of
// d's data, what the stages leave of the organization itself (owner,
// 2026-12-25: an asked deletion leaves nothing behind, as the deletion
// after an uninstall does): its code account and, when no other code
// account is linked to its workspace, the workspace's own settings, their
// history and the workspace (dropUninstalledOrg, the uninstall's own
// code). A workspace that goes takes its roles, invite links and audit
// rows with it; a shared one keeps all of it for its other accounts. The
// server's audit keeps that it was deleted, and by whom.
//
// It reports whether it queued the recheck of open pull requests: the
// caller wakes this copy for it once the batch commits.
func dropAskedOrg(ctx context.Context, tx pgx.Tx, d OrgDelete, o orgBatchOpts) (requeued bool, err error) {
	if d.OwnerID != "" {
		if requeued, err = dropAskedAccount(ctx, tx, d); err != nil {
			return false, err
		}
	}
	if err := addAudit(ctx, tx, Who{Login: d.By}, levels.Ref{Kind: levels.Server}, "organization data deleted", orgDeletedText(d)); err != nil {
		return false, err
	}
	if o.finish != nil {
		return false, o.finish()
	}
	return requeued, nil
}

// dropAskedAccount is dropAskedOrg's step for d's code account and its
// workspace. Only when the workspace's own settings went does it tell
// every server copy and queue the organization's recheck
// (bumpLevelSettings), as any change of settings does; it reports whether
// it queued one.
func dropAskedAccount(ctx context.Context, tx pgx.Tx, d OrgDelete) (bool, error) {
	id, err := linkedWorkspace(ctx, tx, d.Host, d.OwnerID)
	if err != nil {
		return false, err
	}
	had := false
	if id != "" {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM level_settings WHERE level_kind = 'org' AND level_key = $1)`, id).Scan(&had); err != nil {
			return false, err
		}
	}
	if err := dropUninstalledOrg(ctx, tx, d.Host, d.OwnerID); err != nil {
		return false, err
	}
	if id == "" {
		return false, nil
	}
	var gone, kept bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM workspaces WHERE id::text = $1),
		EXISTS (SELECT 1 FROM level_settings WHERE level_kind = 'org' AND level_key = $1)`, id).Scan(&gone, &kept); err != nil {
		return false, err
	}
	if gone {
		if err := deleteWorkspaceRoles(ctx, tx, []string{id}); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM audit WHERE level_kind = 'org' AND level_key = $1`, id); err != nil {
			return false, err
		}
	}
	if !had || kept {
		return false, nil
	}
	return bumpLevelSettings(ctx, tx, d)
}

// orgDeletedText is the server's audit entry of an asked deletion of d's
// data that finished.
func orgDeletedText(d OrgDelete) string {
	who := "someone"
	if d.By != "" {
		who = d.By
	}
	return fmt.Sprintf("Deleted everything Mergepace kept about %s, its own settings included: %s asked for it.", d.Org, who)
}

// startOrgStages, in the batch's transaction, starts d's deletion at now
// when it hasn't started (started nil): the moves an earlier deletion
// noted go, and its level keys are read, while the launchers they're also
// found through are still there (none without the code host: the stages
// that need them wait then); the total is counted once the secrets are
// gone. One that started without its code host and was asked again with
// it (fromTop: AskOrgDelete starts the stages again) reads its level keys
// from the settings kept for them (keepNoHost).
func startOrgStages(ctx context.Context, tx pgx.Tx, d *OrgDelete, now time.Time, started *time.Time, fromTop bool) error {
	var err error
	if started != nil {
		d.Started = *started
		if d.Host != "" && len(d.levelKeys) == 0 && fromTop {
			if d.levelKeys, err = orgLevelKeysNow(ctx, tx, *d); err != nil {
				return fmt.Errorf("level keys: %w", err)
			}
		}
		return nil
	}
	d.Started = now.UTC()
	// Moves noted by an earlier deletion of the organization's data were
	// for that one: this one deletes what is under the organization's
	// names now. Under the organization's key lock first, as orgKeysStage
	// takes it later in this batch: a RenameRepo holding it shared deletes
	// its own notes, so taking the notes' rows first would deadlock with
	// it.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+orgKeyLock+`)`, d.Org); err != nil {
		return fmt.Errorf("moved repositories: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM org_delete_moves WHERE org = $1`, d.Org); err != nil {
		return fmt.Errorf("moved repositories: %w", err)
	}
	if d.Host != "" {
		if d.levelKeys, err = orgLevelKeysNow(ctx, tx, *d); err != nil {
			return fmt.Errorf("level keys: %w", err)
		}
	}
	d.Total = 0
	return nil
}

// orgBatchFailed is the error of a batch of picked's deletion that failed
// with err. Its deletion waits, so the other due deletions go first (a
// batch that ran out of its own time too, bctx's cause: it may be too
// slow every time). Not when ctx ended: the caller's time was up or the
// server is stopping, so the batch didn't fail.
func (db *DB) orgBatchFailed(ctx, bctx context.Context, err error, picked string, now time.Time, seen orgDeleteSeen) error {
	if picked == "" || ctx.Err() != nil {
		return err
	}
	if errors.Is(context.Cause(bctx), errOrgBatchSlow) {
		err = fmt.Errorf("%w (%w)", err, errOrgBatchSlow)
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if werr := db.noteOrgDeleteFail(wctx, picked, now, seen); werr != nil {
		err = errors.Join(err, fmt.Errorf("noting the failure: %w", werr))
	}
	return err
}
