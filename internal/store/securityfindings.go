package store

// Security findings (#5351, part 2 of #866; docs/design/launch/README.md,
// "A ready-made team", Security reviewer; migration
// 0161_security_findings.sql says what each column holds): what security
// reviewer runs send, kept admin-only for the Security page.
//
// The title and details are kept only as the sealed bytes the caller gives
// (secret.Sealer): nothing here opens, logs or prints them. Severity and
// files are plain, so findings can be counted.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
)

// Limits of a security finding (the design: details up to 10,000
// characters; the rest so one finding stays small).
const (
	// SecurityFindingsMax is the most findings kept per repository: past
	// it the oldest go (the newest 500 stay).
	SecurityFindingsMax = 500
	// SecurityFindingTitleMax is the longest title, in characters.
	SecurityFindingTitleMax = 200
	// SecurityFindingDetailsMax is the longest details, in characters.
	SecurityFindingDetailsMax = 10000
	// SecurityFindingFilesMax is the most files one finding names, and
	// SecurityFindingFileMax the longest file, in bytes.
	SecurityFindingFilesMax = 50
	SecurityFindingFileMax  = 300
	// securityFindingIDMax bounds a finding's ID and its start ID.
	securityFindingIDMax = 100
	// securityFindingsReadMax is the most findings one read returns.
	securityFindingsReadMax = SecurityFindingsMax
)

// SecurityFindingSeverities are the severities a finding may have, least
// severe first.
var SecurityFindingSeverities = []string{"low", "medium", "high", "critical"}

// ValidSecurityFindingSeverity says whether sev is one of
// SecurityFindingSeverities, exactly.
func ValidSecurityFindingSeverity(sev string) bool {
	return slices.Contains(SecurityFindingSeverities, sev)
}

// SecurityFindingSealID is the record ID a finding's field ("title" or
// "details") is sealed with, so a sealed field copied onto another
// finding, or onto the other field, won't open.
func SecurityFindingSealID(id, field string) string {
	return "security_finding:" + id + ":" + field
}

// SecurityFinding is one finding a security reviewer run sent.
type SecurityFinding struct {
	// ID is Mergepace's own random ID for it, unique across repositories.
	ID string
	// Repo is the repository (kept lower case).
	Repo string
	// Severity is one of SecurityFindingSeverities.
	Severity string
	// Files are the files it names (at most SecurityFindingFilesMax).
	Files []string
	// SealedTitle and SealedDetails are the title and details sealed with
	// secret.Sealer (SecurityFindingSealID) by the caller: never the text
	// in the clear.
	SealedTitle   []byte
	SealedDetails []byte
	// StartID is the security start that sent it.
	StartID string
	// At is when it was saved.
	At time.Time
}

// securityFindingsLock is the advisory lock (in a transaction) of one
// repository's findings, so the cap holds when two are saved at once.
const securityFindingsLock = `SELECT pg_advisory_xact_lock(hashtextextended('security_findings:' || $1, 0))`

// SaveSecurityFinding keeps f; past SecurityFindingsMax for its repository
// the oldest go. A finding whose title or details aren't sealed, or whose
// severity or files are out of bounds, is refused and nothing is kept.
// The error never holds the finding's text.
func (db *DB) SaveSecurityFinding(ctx context.Context, f SecurityFinding) error {
	switch {
	case f.ID == "" || len(f.ID) > securityFindingIDMax || len(f.StartID) > securityFindingIDMax:
		return errors.New("store: a security finding needs an ID of 1 to 100 bytes")
	case f.Repo == "":
		return errors.New("store: a security finding needs a repository")
	case !ValidSecurityFindingSeverity(f.Severity):
		return errors.New("store: a security finding's severity must be low, medium, high or critical")
	case len(f.Files) > SecurityFindingFilesMax:
		return errors.New("store: a security finding names too many files")
	case f.At.IsZero():
		return errors.New("store: a security finding needs the time it was saved")
	}
	for _, file := range f.Files {
		if file == "" || len(file) > SecurityFindingFileMax {
			return errors.New("store: a security finding's file must be 1 to 300 bytes")
		}
	}
	if secret.CheckSealed(f.SealedTitle) != nil || secret.CheckSealed(f.SealedDetails) != nil {
		return errors.New("store: a security finding's title and details must be sealed with secret.Sealer before saving")
	}
	files := f.Files
	if files == nil {
		files = []string{}
	}
	repo := strings.ToLower(f.Repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, securityFindingsLock, repo); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO security_findings (id, repo, severity, files, sealed_title, sealed_details, start_id, at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		f.ID, repo, f.Severity, files, f.SealedTitle, f.SealedDetails, f.StartID, f.At.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM security_findings WHERE id IN (
			SELECT id FROM security_findings WHERE repo = $1
			ORDER BY at DESC, id DESC OFFSET $2)`, repo, SecurityFindingsMax); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SecurityFindings returns repo's kept findings, newest first (at most
// SecurityFindingsMax), with their title and details still sealed.
func (db *DB) SecurityFindings(ctx context.Context, repo string) ([]SecurityFinding, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, repo, severity, files, sealed_title, sealed_details, start_id, at
		FROM security_findings WHERE repo = $1 ORDER BY at DESC, id DESC LIMIT $2`,
		strings.ToLower(repo), securityFindingsReadMax)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SecurityFinding
	for rows.Next() {
		var f SecurityFinding
		if err := rows.Scan(&f.ID, &f.Repo, &f.Severity, &f.Files, &f.SealedTitle, &f.SealedDetails, &f.StartID, &f.At); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CountSecurityFindings is how many findings SecurityFindings returns for
// repo, without reading them.
func (db *DB) CountSecurityFindings(ctx context.Context, repo string) (n int, err error) {
	err = db.pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM security_findings WHERE repo = $1 LIMIT $2) f`,
		strings.ToLower(repo), securityFindingsReadMax).Scan(&n)
	return n, err
}

// DismissSecurityFinding is Dismiss on the Security page: repo's finding
// id is gone for everyone, its sealed title and details with it (#5352).
// It returns the finding's severity, for the Recent changes line; found is
// false when repo has no such finding (dismissed already, dropped past the
// cap, or another repository's).
func (db *DB) DismissSecurityFinding(ctx context.Context, repo, id string) (severity string, found bool, err error) {
	if id == "" || len(id) > securityFindingIDMax {
		return "", false, nil
	}
	err = db.pool.QueryRow(ctx, `DELETE FROM security_findings WHERE repo = $1 AND id = $2 RETURNING severity`,
		strings.ToLower(repo), id).Scan(&severity)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return severity, true, nil
}
