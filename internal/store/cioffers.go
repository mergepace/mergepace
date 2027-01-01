package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CIOffer is the launcher an admin asked Mergepace to add once the CI
// workflow file it offered and the .mergepace.yml line that turns the
// start event on have both landed on the default branch ("Add agents ›
// CI", #259). Repositories keep one per workflow file (#1623): the newest
// offer for that file.
type CIOffer struct {
	// Repo is the name it was asked for under; RepoHost and RepoID the
	// repository's stable ID then (both "" when it couldn't be read).
	Repo             string
	RepoHost, RepoID string
	// Login and AccountID are the admin who pressed the button: checked
	// again before the launcher is added, and recorded as who added it.
	Login     string
	AccountID int64
	// Workflow is the file's name in .github/workflows, FileSHA the
	// SHA-256 (hex) of the file Mergepace offered. BaseSHA is the SHA-256
	// of the file of that name already on the default branch when the
	// offer was made ("" when there was none, or it couldn't be read):
	// while it is still there, the offer waits for the new one to merge.
	Workflow, FileSHA, BaseSHA string
	// Roles and Tiers are the launchers to add: one per role and tier.
	Roles, Tiers []string
	Created      time.Time
	// Failed says why the launcher couldn't be added by itself ("" while
	// it waits for the changes to land).
	Failed string
}

// SaveCIOffer saves o as its repository's offer for o.Workflow, replacing
// an older one for that file; offers for other files stay. An offer made
// after o for the same file is kept: writing back an offer that failed can't
// replace one an admin made in the meantime. Created is kept to the microsecond, as PostgreSQL keeps it: read the
// offer back for the value TakeCIOffer and SetCIOfferFailed compare.
func (db *DB) SaveCIOffer(ctx context.Context, o CIOffer) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO ci_launcher_offers
		(repo, repo_host, repo_id, login, account_id, workflow, file_sha, roles, tiers, created_at, failed, base_sha)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT ((lower(repo)), workflow) DO UPDATE SET repo = EXCLUDED.repo, repo_host = EXCLUDED.repo_host, repo_id = EXCLUDED.repo_id, login = EXCLUDED.login,
			account_id = EXCLUDED.account_id, workflow = EXCLUDED.workflow, file_sha = EXCLUDED.file_sha,
			roles = EXCLUDED.roles, tiers = EXCLUDED.tiers, created_at = EXCLUDED.created_at, failed = EXCLUDED.failed,
			base_sha = EXCLUDED.base_sha
		WHERE ci_launcher_offers.created_at <= EXCLUDED.created_at`,
		o.Repo, o.RepoHost, o.RepoID, o.Login, o.AccountID, o.Workflow, o.FileSHA, nonNil(o.Roles), nonNil(o.Tiers), o.Created.UTC().Truncate(time.Microsecond), o.Failed, o.BaseSHA)
	return err
}

// maxCIOffers bounds the offers CIOffersOf reads for one repository.
const maxCIOffers = 100

// CIOffersOf reads repo's offers (any case of its name), oldest first, at
// most maxCIOffers of them.
func (db *DB) CIOffersOf(ctx context.Context, repo string) ([]CIOffer, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, repo_host, repo_id, login, account_id, workflow, file_sha, roles, tiers, created_at, failed, base_sha
		FROM ci_launcher_offers WHERE lower(repo) = lower($1) ORDER BY created_at, workflow LIMIT $2`, strings.TrimSpace(repo), maxCIOffers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanCIOffer)
}

// scanCIOffer reads one offer of CIOffersOf's columns.
func scanCIOffer(row pgx.CollectableRow) (CIOffer, error) {
	var o CIOffer
	cols := []any{&o.Repo, &o.RepoHost, &o.RepoID, &o.Login, &o.AccountID, &o.Workflow, &o.FileSHA, &o.Roles, &o.Tiers, &o.Created, &o.Failed, &o.BaseSHA}
	if err := row.Scan(cols...); err != nil {
		return CIOffer{}, err
	}
	o.Created = o.Created.UTC()
	return o, nil
}

// TakeCIOffer deletes repo's offer for workflow made at created, and says
// whether this call deleted it: only one server copy gets true, and only
// that one adds the launcher. A newer offer made since is left alone, and
// so are the offers for other files.
func (db *DB) TakeCIOffer(ctx context.Context, repo, workflow string, created time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM ci_launcher_offers WHERE lower(repo) = lower($1) AND workflow = $2 AND created_at = $3`,
		strings.TrimSpace(repo), workflow, created.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetCIOfferFailed records why repo's offer for workflow made at created
// couldn't be added by itself; ok is false when that offer is gone or
// replaced.
func (db *DB) SetCIOfferFailed(ctx context.Context, repo, workflow string, created time.Time, why string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE ci_launcher_offers SET failed = $4 WHERE lower(repo) = lower($1) AND workflow = $2 AND created_at = $3`,
		strings.TrimSpace(repo), workflow, created.UTC(), why)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
