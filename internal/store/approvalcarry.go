package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/approvals"
)

// Approval carry-over decisions (#5061), one per (repository, pull
// request, approved head, new head): approvals.CarryOver reads a pair from
// the code host once and saves what it decided here.

var (
	_ approvals.CarryStore     = (*DB)(nil)
	_ approvals.CarryForgetter = (*DB)(nil)
	_ approvals.CarryForgetter = (*ApprovalRows)(nil)
)

// ApprovalCarry returns the decision saved for repo's (any case) pull
// request pr from approved to head; ok is false when there is none.
func (db *DB) ApprovalCarry(ctx context.Context, repo string, pr int, approved, head string) (c approvals.Carry, ok bool, err error) {
	var reason string
	err = db.pool.QueryRow(ctx, `SELECT carries, reason, base, base_head, saved FROM approval_carries
		WHERE repo = $1 AND pr = $2 AND approved = $3 AND head = $4`,
		strings.ToLower(repo), pr, approved, head).Scan(&c.Carries, &reason, &c.Base, &c.BaseHead, &c.Saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return approvals.Carry{}, false, nil
	}
	if err != nil {
		return approvals.Carry{}, false, err
	}
	c.Reason = approvals.CarryReason(reason)
	c.Saved = c.Saved.UTC()
	return c, true, nil
}

// SaveApprovalCarry saves c for the pair. A decision saved already with
// the same base head stands (another copy read the same facts). One with
// another base head is replaced only by a newer c (#5186): it was read
// against what the base branch was then, but a slow read that started
// before it must not put back an older base head, or the row bounces and
// each bounce costs a read. One with no base head (saved before #5110) is
// always replaced: its facts are unknown.
func (db *DB) SaveApprovalCarry(ctx context.Context, repo string, pr int, approved, head string, c approvals.Carry) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO approval_carries (repo, pr, approved, head, base, base_head, carries, reason, saved)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (repo, pr, approved, head) DO UPDATE
		SET base = EXCLUDED.base, base_head = EXCLUDED.base_head, carries = EXCLUDED.carries,
			reason = EXCLUDED.reason, saved = EXCLUDED.saved
		WHERE approval_carries.base_head IS DISTINCT FROM EXCLUDED.base_head
			AND (approval_carries.base_head = '' OR EXCLUDED.saved > approval_carries.saved)`,
		strings.ToLower(repo), pr, approved, head, c.Base, c.BaseHead, c.Carries, string(c.Reason), c.Saved.UTC())
	return err
}

// ForgetApprovalCarries deletes repo's (any case) decisions read against
// base branch base, for a forced push to it (#5101): what was on that
// branch when they were read may be gone, so the next decision reads again.
func (db *DB) ForgetApprovalCarries(ctx context.Context, repo, base string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM approval_carries WHERE repo = $1 AND base = $2`, strings.ToLower(repo), base)
	return err
}

// ForgetApprovalCarries is DB.ForgetApprovalCarries, for the approvals'
// store (approvals.Store.ForgetCarries) whose database this is.
func (r *ApprovalRows) ForgetApprovalCarries(ctx context.Context, repo, base string) error {
	return r.db.ForgetApprovalCarries(ctx, repo, base)
}

// DeleteOldApprovalCarries deletes the decisions, and what a kind's
// approval needs to stay (#1235), older than an approval is kept
// (approvals.Keep): the approval they are about is gone by then.
func (db *DB) DeleteOldApprovalCarries(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	for _, table := range []string{"approval_carries", "approval_kind_moves", "approval_kind_versions"} {
		tag, err := db.pool.Exec(ctx, `DELETE FROM `+table+` WHERE saved < $1`, now.Add(-approvals.Keep).UTC())
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

var (
	_ approvals.CarryStore     = (*ApprovalRows)(nil)
	_ approvals.NewestApprover = (*ApprovalRows)(nil)
)

// ApprovalCarry is DB.ApprovalCarry, for the approvals' store
// (approvals.Store.Carries) whose database this is.
func (r *ApprovalRows) ApprovalCarry(ctx context.Context, repo string, pr int, approved, head string) (approvals.Carry, bool, error) {
	return r.db.ApprovalCarry(ctx, repo, pr, approved, head)
}

// SaveApprovalCarry is DB.SaveApprovalCarry, for the approvals' store.
func (r *ApprovalRows) SaveApprovalCarry(ctx context.Context, repo string, pr int, approved, head string, c approvals.Carry) error {
	return r.db.SaveApprovalCarry(ctx, repo, pr, approved, head, c)
}

// newestApprovedRows is how many of a pull request's newest approvals on
// other heads NewestApproved reads: the newest that counts is among them
// unless that many newer ones don't count, and then nothing carries over
// (fail closed).
const newestApprovedRows = 50

// NewestApproved is approvals.Store.NewestApproved from the approvals
// table (#5062): the commit of repo's (any case) pull request pr's newest
// approval on base that may count, on a commit other than head, younger
// than approvals.Keep. One bounded read of the pull request's own rows.
func (r *ApprovalRows) NewestApproved(ctx context.Context, repo string, pr int, base, head string) (string, bool, error) {
	now := time.Now()
	list, err := r.earlierApprovals(ctx, repo, pr, base, head, "", now)
	if err != nil {
		return "", false, err
	}
	sha, ok := approvals.NewestOf(list, base, head, now)
	return sha, ok, nil
}

// earlierApprovals are repo's (any case) pull request pr's newest approvals
// given as kind ("" for the general reviewer) on base, on commits other
// than head, younger than approvals.Keep at now: at most newestApprovedRows.
func (r *ApprovalRows) earlierApprovals(ctx context.Context, repo string, pr int, base, head, kind string, now time.Time) ([]approvals.Approval, error) {
	rows, err := r.db.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approvals
		WHERE repo = lower($1) AND pr = $2 AND sha <> $3 AND base = $4 AND base <> '' AND at >= $5 AND lower(kind) = lower($6)
		ORDER BY at DESC, agent LIMIT `+strconv.Itoa(newestApprovedRows),
		repo, pr, head, base, now.Add(-approvals.Keep), strings.TrimSpace(kind))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanApproval)
}

var _ approvals.KindStore = (*ApprovalRows)(nil)

// NewestKindApproved is approvals.NewestOfKind from the approvals table
// (#1235).
func (r *ApprovalRows) NewestKindApproved(ctx context.Context, repo string, pr int, base, head, kind string, now time.Time) (string, bool, error) {
	list, err := r.earlierApprovals(ctx, repo, pr, base, head, kind, now)
	if err != nil {
		return "", false, err
	}
	sha, ok := approvals.NewestOfKind(list, base, head, kind, now)
	return sha, ok, nil
}

// KindMove returns what changed between ask's two commits, when it was
// saved (approvals.Store.KindMoved).
func (r *ApprovalRows) KindMove(ctx context.Context, ask approvals.KindMoveAsk) (m approvals.KindMove, ok bool, err error) {
	err = r.db.pool.QueryRow(ctx, `SELECT builds, whole, files, saved FROM approval_kind_moves
		WHERE repo = $1 AND pr = $2 AND approved = $3 AND head = $4`,
		strings.ToLower(ask.Repo), ask.PR, ask.Approved, ask.Head).Scan(&m.Builds, &m.Whole, &m.Files, &m.Saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return approvals.KindMove{}, false, nil
	}
	if err != nil {
		return approvals.KindMove{}, false, err
	}
	m.Saved = m.Saved.UTC()
	return m, true, nil
}

// SaveKindMove saves m for ask. One saved already stands: another server
// copy read the same two commits, and what changed between them never does.
func (r *ApprovalRows) SaveKindMove(ctx context.Context, ask approvals.KindMoveAsk, m approvals.KindMove) error {
	files := m.Files
	if files == nil {
		files = []string{}
	}
	_, err := r.db.pool.Exec(ctx, `INSERT INTO approval_kind_moves (repo, pr, approved, head, builds, whole, files, saved)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`,
		strings.ToLower(ask.Repo), ask.PR, ask.Approved, ask.Head, m.Builds, m.Whole, files, m.Saved.UTC())
	return err
}

// KindVersion is the version of its kind that a was given for, "" when none
// was saved.
func (r *ApprovalRows) KindVersion(ctx context.Context, a approvals.Approval) (version string, err error) {
	err = r.db.pool.QueryRow(ctx, `SELECT version FROM approval_kind_versions
		WHERE repo = $1 AND pr = $2 AND sha = $3 AND agent = $4 AND kind = $5`,
		strings.ToLower(a.Repo), a.PR, a.SHA, a.Agent, a.Kind).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return version, err
}

// SaveKindVersion saves version for a, in place of an earlier one: a took
// the place of an approval under the same name.
func (r *ApprovalRows) SaveKindVersion(ctx context.Context, a approvals.Approval, version string) error {
	_, err := r.db.pool.Exec(ctx, `INSERT INTO approval_kind_versions (repo, pr, sha, agent, kind, version, saved)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (repo, pr, sha, agent, kind) DO UPDATE
		SET version = EXCLUDED.version, saved = EXCLUDED.saved`,
		strings.ToLower(a.Repo), a.PR, a.SHA, a.Agent, a.Kind, version, a.At.UTC())
	return err
}
