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

// Kinds' change requests (#1514; docs/design/kinds/README.md,
// "Approving"), kept beside the approvals so every server copy reads the
// same holds.

var _ approvals.RequestStore = (*ApprovalRows)(nil)

const changeRequestColumns = `id, repo, pr, sha, kind, agent, findings, advice, at, couldnt_try`

// AddChangeRequest saves r. The same ID again changes nothing.
func (r *ApprovalRows) AddChangeRequest(ctx context.Context, c approvals.ChangeRequest) error {
	_, err := r.db.pool.Exec(ctx, `INSERT INTO change_requests (`+changeRequestColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (repo, id) DO NOTHING`,
		c.ID, strings.ToLower(c.Repo), c.PR, c.SHA, c.Kind, c.Agent, c.Findings, c.Advice, c.At.UTC(), c.CouldntTry)
	return err
}

// ChangeRequests are repo's (any case) requests for pull request pr,
// newest first, at most approvals.MaxRequestsPerPR.
func (r *ApprovalRows) ChangeRequests(ctx context.Context, repo string, pr int) ([]approvals.ChangeRequest, error) {
	rows, err := r.db.pool.Query(ctx, `SELECT `+changeRequestColumns+` FROM change_requests
		WHERE repo = $1 AND pr = $2 ORDER BY at DESC, id LIMIT `+strconv.Itoa(approvals.MaxRequestsPerPR),
		strings.ToLower(repo), pr)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanChangeRequest)
}

// ChangeRequestByID is repo's (any case) request with id; ok is false
// when there is none.
func (r *ApprovalRows) ChangeRequestByID(ctx context.Context, repo, id string) (approvals.ChangeRequest, bool, error) {
	rows, err := r.db.pool.Query(ctx, `SELECT `+changeRequestColumns+` FROM change_requests WHERE repo = $1 AND id = $2`,
		strings.ToLower(repo), id)
	if err != nil {
		return approvals.ChangeRequest{}, false, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanChangeRequest)
	if errors.Is(err, pgx.ErrNoRows) {
		return approvals.ChangeRequest{}, false, nil
	}
	if err != nil {
		return approvals.ChangeRequest{}, false, err
	}
	return c, true, nil
}

func scanChangeRequest(row pgx.CollectableRow) (approvals.ChangeRequest, error) {
	var c approvals.ChangeRequest
	err := row.Scan(&c.ID, &c.Repo, &c.PR, &c.SHA, &c.Kind, &c.Agent, &c.Findings, &c.Advice, &c.At, &c.CouldntTry)
	c.At = c.At.UTC()
	return c, err
}

// DeleteOldChangeRequests deletes the requests older than an approval is
// kept (approvals.Keep): the pull request they held is long decided.
func (db *DB) DeleteOldChangeRequests(ctx context.Context, now time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM change_requests WHERE at < $1`, now.Add(-approvals.Keep))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
